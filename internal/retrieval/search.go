// Package retrieval implements mom's lexical retrieval engine
// (MOM_IMPLEMENTATION_PLAN_v2.md §13 Retrieval Engine): "SQLite + FTS5 +
// BM25 + metadata filters + custom weighting".
//
// This file (mom-bbw.9) covers only the first slice of that: querying the
// memories_fts virtual table (internal/db/migrations/0003_memories_fts.sql,
// mom-bbw.8) with SQLite's built-in bm25() ranking function, combined with
// parameterized metadata filters over the memories table, and normalizing
// the raw bm25 score into a bounded, monotonic 0-1 LexicalRelevance.
//
// The full composite score from §13 —
//
//	score = lexical_relevance × scope_score × confidence_score ×
//	        status_score × importance_score × recency_adjustment
//
// — including scope scoring, hard exclusions (§13.1), and zero-result
// behavior (§13.2) is deliberately out of scope here; those land in
// mom-bbw.10 and mom-bbw.11. Search returns raw lexical matches only.
package retrieval

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"mom/internal/memory"
)

// DefaultLimit is the raw query cap applied when Query.Limit is zero. It is
// a safety cap on how many rows Search pulls out of SQLite, not the final
// context-budget limit (§14 Context Budget), which is a separate, much
// smaller cap applied later by the composite ranking/selection stage.
const DefaultLimit = 50

// ClampExplicitLimit clamps an explicit, caller-supplied, already-positive
// result limit (e.g. mom_search's "limit" argument or `mom search --limit`)
// to at most DefaultLimit — the same absolute ceiling Search itself applies
// when Query.Limit is zero/unset — so an explicit limit can raise the
// result count above whatever smaller default a caller's config uses, but
// never past the ceiling Search's own safety cap already imposes.
//
// limit must be > 0: callers must validate and reject a zero or negative
// explicit limit as an invalid request themselves before calling this.
// ClampExplicitLimit does not distinguish "unset" (0) from a genuinely
// invalid non-positive value the way a caller's own validation does, so it
// does not attempt to enforce a lower bound — silently coercing a bogus
// zero/negative limit up to 1 would mask a caller bug as a quietly-different
// search instead of surfacing it as the error it is.
func ClampExplicitLimit(limit int) int {
	if limit > DefaultLimit {
		return DefaultLimit
	}
	return limit
}

// ErrEmptyText is returned by Search when Query.Text is empty (after
// trimming whitespace). A metadata-only listing already exists via
// internal/memory.Store.List, so Search deliberately does not special-case
// an empty search text into "match everything" — that would blur the line
// between "search" and "list" and silently turn off the one thing bm25
// ranking is for.
var ErrEmptyText = errors.New("retrieval: query text must not be empty")

// Query describes a single lexical search over memories_fts. Text is
// required (see ErrEmptyText); every filter field is optional, and the
// zero value (nil for pointers) means "unset" — matching internal/memory's
// Filter convention. A non-nil filter field is applied as a WHERE clause on
// the corresponding memories column, at the SQL level, so non-matching rows
// never reach Go. Every filter is an exact match except ProjectID, which
// also accepts a bare last-segment match (see Search's ProjectID handling).
type Query struct {
	Text string

	ProjectID    *string
	Organization *string
	Component    *string
	WorkstreamID *string
	Type         *memory.MemoryType
	Status       *memory.Status

	// Limit caps the number of rows returned, most-relevant first. Zero
	// means DefaultLimit.
	Limit int

	// visibleTo, when set, drops other projects' rows in SQL so they cannot
	// crowd this scope's own memories out of the bounded candidate pool.
	// ScopeScore remains the final isolation gate.
	visibleTo *RequestScope
	// eligibleOnly restricts rows to the statuses automatic retrieval uses.
	eligibleOnly bool
}

// Result pairs a matched memory with its lexical relevance to the query
// that produced it.
type Result struct {
	Memory *memory.Memory

	// LexicalRelevance is a normalized transform of SQLite's raw bm25()
	// score for this row, in the query's result set. It is bounded to
	// [0, 1) and monotonic in the underlying bm25 score: a better bm25
	// match always yields a strictly higher LexicalRelevance. It is not
	// itself a probability or a percentile — see the normalization
	// comment in Search for the exact formula and reasoning. It is also
	// scaled by query coverage — the fraction of the query's distinct
	// significant words this memory actually matched (1 for a
	// single-word query, since there is only one word to cover) — see
	// termCoverage's doc comment for why bm25's raw per-term score alone
	// is not enough.
	LexicalRelevance float64
}

// Search runs q.Text as an FTS5 MATCH query against memories_fts, joined
// back to memories for the full row and for the metadata filters in q,
// ranked by SQLite's bm25() function, additionally scaled by query-word
// coverage (see termCoverage), and returns up to q.Limit results ordered
// most-relevant first.
//
// Every filter and the search text itself are passed as parameterized
// placeholder arguments — never string-concatenated into the SQL — and
// every filter is applied in the WHERE clause, so non-matching rows are
// excluded at the SQL level rather than fetched and discarded in Go.
//
// Search returns ErrEmptyText if q.Text is empty; see that var's doc for
// why an empty-text "list everything" mode is intentionally not supported
// here.
func Search(ctx context.Context, db *sql.DB, q Query) ([]Result, error) {
	if strings.TrimSpace(q.Text) == "" {
		return nil, ErrEmptyText
	}

	terms := capTerms(distinctTermSet(queryTerms(q.Text)))
	if len(terms) == 0 {
		return nil, nil
	}
	matchText := quoteOR(terms)

	limit := q.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	// Coverage can reverse BM25's order. Keep a bounded candidate pool
	// before reranking so a small output limit does not hide broader matches.
	candidateLimit := limit
	if len(terms) > 1 && candidateLimit < DefaultLimit {
		candidateLimit = DefaultLimit
	}

	// bm25()'s column weights follow memories_fts' column order —
	// (id, title, summary, body, tags), with id UNINDEXED and therefore
	// weightless. Unweighted bm25 treats all four indexed columns alike,
	// which lets body prose dominate purely by being longer than
	// everything else: a memory whose body happens to mention a query term
	// in passing outranks one whose title is about it. Title and summary
	// are the deliberately-written, one-line-each fields that both
	// automatic context and mom_search actually display, so they carry the
	// most weight; tags sit with summary; body still counts, just less.
	query := `
		SELECT
			m.id, m.type, m.status, m.project_id, m.organization, m.component,
			m.workstream_id, m.title, m.summary, m.body, m.confidence, m.importance,
			m.supersedes_id, m.created_at, m.updated_at, m.last_used_at,
			m.successful_uses, m.harmful_uses,
			bm25(memories_fts, 0.0, 3.0, 2.0, 1.0, 2.0) AS rank
		FROM memories_fts
		JOIN memories m ON m.id = memories_fts.id
		WHERE memories_fts MATCH ?`
	args := []any{matchText}

	if q.ProjectID != nil {
		// project_id is stored as a normalized key (host/owner/repo, or
		// local:<uuid> for remoteless repos — internal/project.ProjectKey),
		// but callers of mom_search naturally type a bare repo name (e.g.
		// "mom" instead of "github.com/sample-org/mom"). Accept either: an
		// exact match against the full key, or a match against the key's
		// trailing "/"-delimited segments (project.KeyMatches' definition).
		//
		// The suffix is compared with substr, not LIKE: a typed value is
		// caller input, and LIKE would read an "_" in a repo name such as
		// "my_repo" as "any one character" (and a "%" as anything), so a
		// filter meant for one project could match another's.
		query += " AND (m.project_id = ? OR substr(m.project_id, -(length(?) + 1)) = '/' || ?)"
		args = append(args, *q.ProjectID, *q.ProjectID, *q.ProjectID)
	}
	if q.Organization != nil {
		query += " AND m.organization = ?"
		args = append(args, *q.Organization)
	}
	if q.Component != nil {
		query += " AND m.component = ?"
		args = append(args, *q.Component)
	}
	if q.WorkstreamID != nil {
		query += " AND m.workstream_id = ?"
		args = append(args, *q.WorkstreamID)
	}
	if q.Type != nil {
		query += " AND m.type = ?"
		args = append(args, string(*q.Type))
	}
	if q.Status != nil {
		query += " AND m.status = ?"
		args = append(args, string(*q.Status))
	}

	if q.visibleTo != nil && !q.visibleTo.AllProjects {
		projectID := q.visibleTo.ProjectID
		query += " AND (COALESCE(m.project_id, '') = '' OR m.project_id = ? OR substr(m.project_id, -(length(?) + 1)) = '/' || ?)"
		args = append(args, projectID, projectID, projectID)
	}
	if q.eligibleOnly {
		query += " AND m.status IN (?, ?)"
		args = append(args, string(memory.StatusVerified), string(memory.StatusActive))
	}

	// SQLite's bm25() is more-negative-is-better (it returns a
	// non-positive score by default, since all column weights default to
	// 1.0); ORDER BY ... ASC therefore puts the most relevant row first.
	query += " ORDER BY rank ASC LIMIT ?"
	args = append(args, candidateLimit)

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("retrieval: search: %w", err)
	}
	defer rows.Close()

	// raw holds each matched memory alongside its unmodified bm25() rank, so
	// LexicalRelevance can be computed in a second pass below once we know
	// whether the small-corpus relative rescale (see relativeBM25's doc)
	// applies — that decision needs every matched row's rank up front (to
	// find the result set's best match), not just the one row currently
	// being scanned.
	type raw struct {
		m    *memory.Memory
		rank float64
	}
	var matched []raw
	for rows.Next() {
		m := &memory.Memory{}
		var typ, status string
		var rank float64
		if err := rows.Scan(
			&m.ID, &typ, &status, &m.ProjectID, &m.Organization, &m.Component,
			&m.WorkstreamID, &m.Title, &m.Summary, &m.Body, &m.Confidence,
			&m.Importance, &m.SupersedesID, &m.CreatedAt, &m.UpdatedAt,
			&m.LastUsedAt, &m.SuccessfulUses, &m.HarmfulUses, &rank,
		); err != nil {
			return nil, fmt.Errorf("retrieval: search: scan row: %w", err)
		}
		m.Type = memory.MemoryType(typ)
		m.Status = memory.Status(status)

		matched = append(matched, raw{m: m, rank: rank})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("retrieval: search: read rows: %w", err)
	}
	if len(matched) == 0 {
		return nil, nil
	}

	// isSmallCorpus decides which LexicalRelevance normalization to apply
	// below (mom-bbw.16's cold-start fix) — see relativeBM25's doc for why a
	// tiny corpus needs a different transform than normalizeBM25's absolute
	// one. This only needs to know whether the corpus has fewer than
	// smallCorpusThreshold rows, not the exact count, so it checks for the
	// existence of the threshold-th row via LIMIT 1 OFFSET rather than
	// running `SELECT COUNT(*) FROM memories_fts`: COUNT(*) against an FTS5
	// virtual table scans every row in its shadow tables (mom-2h2 — this
	// was the dominant cost of Search at 100k-memory scale, ~20ms of a
	// ~22ms call, despite the actual MATCH query touching only a handful of
	// rows for a selective term), whereas a LIMIT 1 OFFSET query lets
	// SQLite stop as soon as it has walked smallCorpusThreshold rows,
	// independent of total corpus size.
	var hasThresholdRows bool
	if err := db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM memories_fts LIMIT 1 OFFSET ?)`,
		smallCorpusThreshold-1,
	).Scan(&hasThresholdRows); err != nil {
		return nil, fmt.Errorf("retrieval: search: check corpus size: %w", err)
	}

	// coverageTerms is the query's distinct significant words. Coverage is
	// only meaningful for a multi-word query -- for a single-word query
	// every matched row trivially matched that one word already (ratio
	// would always be 1), so skip the extra queries entirely and leave
	// bm25's own term-frequency signal (e.g. TestSearch_RanksMoreRelevantMemoryFirst)
	// as the only ranking input, unchanged from before this fix.
	coverageTerms := terms
	var coverage map[string]int
	if len(coverageTerms) > 1 {
		ids := make([]string, len(matched))
		for i, r := range matched {
			ids[i] = r.m.ID
		}
		var err error
		coverage, err = termCoverage(ctx, db, coverageTerms, ids)
		if err != nil {
			return nil, fmt.Errorf("retrieval: search: %w", err)
		}
	}
	// coverageRatio scales LexicalRelevance by the fraction of the query's
	// distinct words a memory actually matched, fixing the query-coverage
	// gap described on termCoverage's doc comment. Bounded in (0, 1]: never
	// 0, since every id here already matched at least one OR'd term to
	// appear in matched at all -- so this demotes a narrow match relative
	// to a broad one without ever zeroing it out (preserving mom-y0f's
	// "extra unrelated words must not sink a match" guarantee).
	coverageRatio := func(id string) float64 {
		if len(coverageTerms) <= 1 {
			return 1
		}
		wanted := min(len(coverageTerms), maxCoverageTerms)
		return min(1, float64(coverage[id])/float64(wanted))
	}

	results := make([]Result, len(matched))
	if !hasThresholdRows {
		var xMax float64
		for _, r := range matched {
			if x := -r.rank; x > xMax {
				xMax = x
			}
		}
		for i, r := range matched {
			results[i] = Result{Memory: r.m, LexicalRelevance: relativeBM25(r.rank, xMax) * coverageRatio(r.m.ID)}
		}
	} else {
		for i, r := range matched {
			results[i] = Result{Memory: r.m, LexicalRelevance: normalizeBM25(r.rank) * coverageRatio(r.m.ID)}
		}
	}

	// The SQL row order (ORDER BY rank ASC) only matches descending
	// LexicalRelevance because normalizeBM25/relativeBM25 are monotonic
	// in the raw bm25 rank; coverageRatio is not correlated with that
	// rank order, so a coverage-scaled row can now rank higher than a
	// row that came out of SQL ahead of it. Re-sort explicitly (stable,
	// so equal-relevance rows keep their original relative SQL order) to
	// honor Search's documented "most-relevant first" contract.
	sort.SliceStable(results, func(i, j int) bool {
		return results[i].LexicalRelevance > results[j].LexicalRelevance
	})

	if len(results) > limit {
		results = results[:limit]
	}
	return results, nil
}

// stopwords is a small set of high-frequency English function words dropped
// from a query before it reaches FTS5. A real caller's query is a natural
// sentence ("check and improve this mom statistic"), not a handful of
// keywords, and these words carry essentially no distinguishing signal
// about what the caller actually wants matched — dropping them concentrates
// the query on the words that do.
var stopwords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true, "at": true,
	"be": true, "but": true, "by": true, "for": true, "from": true,
	"has": true, "have": true, "how": true, "i": true, "if": true, "in": true,
	"into": true, "is": true, "it": true, "its": true, "of": true, "on": true,
	"or": true, "our": true, "so": true, "that": true, "the": true,
	"their": true, "then": true, "there": true, "these": true, "this": true,
	"to": true, "was": true, "we": true, "were": true, "what": true,
	"when": true, "where": true, "which": true, "who": true, "will": true,
	"with": true, "you": true, "your": true,
	"also": true, "am": true, "been": true, "being": true, "can": true,
	"could": true, "did": true, "do": true, "does": true, "had": true,
	"just": true, "let": true, "me": true, "my": true, "need": true,
	"not": true, "please": true, "should": true, "them": true, "they": true,
	"would": true,
}

const (
	// maxQueryTerms bounds how many distinct words one query searches. A
	// pasted log or spec would otherwise run one coverage query per word.
	maxQueryTerms = 32
	// maxCoverageTerms is the most words a memory must match for full
	// coverage, so a long prompt does not push every memory below the
	// relevance floor.
	maxCoverageTerms = 12
)

func capTerms(terms []string) []string {
	if len(terms) > maxQueryTerms {
		return terms[:maxQueryTerms]
	}
	return terms
}

// queryTerms strips surrounding punctuation and symbols before dropping
// stopwords. Separators such as "?" must not count as unmatched query words,
// nor should "how?" evade stopword filtering. Internal punctuation stays
// intact so technical terms such as "round-trip" retain phrase semantics.
// All-stopword queries fall back to their cleaned fields; punctuation-only
// queries have no searchable terms. Casing and order are preserved.
func queryTerms(text string) []string {
	fields := strings.Fields(text)
	cleaned := make([]string, 0, len(fields))
	significant := make([]string, 0, len(fields))
	for _, field := range fields {
		f := strings.TrimFunc(field, func(r rune) bool {
			return unicode.IsPunct(r) || unicode.IsSymbol(r)
		})
		if f == "" {
			continue
		}
		cleaned = append(cleaned, f)
		if !stopwords[strings.ToLower(f)] {
			significant = append(significant, f)
		}
	}
	if len(significant) == 0 {
		significant = cleaned
	}
	return significant
}

// quoteOR quotes each term as a literal FTS5 phrase and OR-joins them, per
// sanitizeFTSQuery's doc comment (immunity to FTS5 query mini-syntax, OR
// instead of AND so extra unrelated words don't sink a match).
func quoteOR(terms []string) string {
	quoted := make([]string, len(terms))
	for i, f := range terms {
		quoted[i] = `"` + strings.ReplaceAll(f, `"`, `""`) + `"`
	}
	return strings.Join(quoted, " OR ")
}

// sanitizeFTSQuery turns free-text search input into a literal FTS5 MATCH
// argument, immune to FTS5's own query mini-syntax (AND/OR/NOT, "phrase"
// quoting, column:term filters, *, -, parens, etc.). Without this, a plain
// query containing a mid-word hyphen — e.g. "round-trip" — is parsed by
// FTS5 as "round AND NOT trip" ("SQL logic error: no such column: trip" on
// a real search), and any other special character can misbehave the same
// way.
//
// Terms are OR'd together, not AND'd: a full sentence is very unlikely to
// have every single one of its words present in any one stored memory, so
// requiring all of them (FTS5's default bareword-sequence behavior) means
// one word absent from a memory's text sinks an otherwise strong match
// entirely -- confirmed live: "live e2e proof after mom-q6m" matched a
// memory at a strong score, but adding two unrelated trailing words to that
// same query ("live e2e proof after mom-q6m fix today") dropped the match
// to zero, though every one of the original words still matched perfectly.
// OR'ing terms instead lets a partial-but-strong overlap through; bm25's
// per-term scoring plus the composite score's MinimumScore threshold
// (rank.go) still rank and filter the result, so this does not turn into
// "anything sharing one word matches" -- a single common word matched
// alone still needs to clear the same score threshold to survive.
// stopwords are dropped first so they never get to compete as OR terms;
// see its own doc comment.
//
// Each surviving token is wrapped in double quotes, which makes FTS5 treat
// its entire contents as a literal phrase; an embedded double quote is
// escaped by doubling it, the same convention FTS5's own quoted strings use
// (mirroring how SQL string literals double an embedded single quote).
func sanitizeFTSQuery(text string) string {
	return quoteOR(queryTerms(text))
}

// distinctTermSet case-insensitively dedupes terms (queryTerms' output),
// preserving first-seen casing and order. Coverage is a fraction of the
// query's DISTINCT significant words: a repeated word ("widget widget
// widget") must not inflate the denominator and make full coverage
// artificially hard to reach.
func distinctTermSet(terms []string) []string {
	seen := make(map[string]bool, len(terms))
	out := make([]string, 0, len(terms))
	for _, t := range terms {
		key := strings.ToLower(t)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
	}
	return out
}

// termCoverage reports, for each id in ids, how many of the distinct
// terms actually matched that memory's indexed text -- one MATCH query
// per term, scoped to ids via "id IN (...)" so it only re-examines rows
// Search already selected rather than rescanning the whole corpus. Each
// term is quoted exactly as quoteOR quotes it, so this runs the FTS5
// query text through the same tokenizer/porter-stemming pipeline as the
// original OR match, keeping coverage counting consistent with what
// actually matched.
//
// This exists to fix a query-coverage gap in bm25 ranking: bm25 weighs
// each OR'd term only by that term's own inverse document frequency, so a
// memory matching a single rare query word can outscore one matching most
// of the query's words, even though the broader match is the more
// relevant one for a multi-word query (reproduced against this package's
// exact bm25 weights in TestSearch_QueryCoverage_BroadMatchOutranksRareSingleTermMatch).
// Search applies the result as a LexicalRelevance multiplier -- see the
// coverageRatio closure in Search.
func termCoverage(ctx context.Context, db *sql.DB, terms []string, ids []string) (map[string]int, error) {
	coverage := make(map[string]int, len(ids))
	placeholders := make([]string, len(ids))
	for i := range ids {
		placeholders[i] = "?"
	}
	idList := strings.Join(placeholders, ",")

	for _, term := range terms {
		args := make([]any, 0, len(ids)+1)
		args = append(args, `"`+strings.ReplaceAll(term, `"`, `""`)+`"`)
		for _, id := range ids {
			args = append(args, id)
		}
		rows, err := db.QueryContext(ctx,
			"SELECT id FROM memories_fts WHERE memories_fts MATCH ? AND id IN ("+idList+")",
			args...)
		if err != nil {
			return nil, fmt.Errorf("term coverage: match %q: %w", term, err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("term coverage: scan: %w", err)
			}
			coverage[id]++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("term coverage: read rows: %w", err)
		}
		rows.Close()
	}
	return coverage, nil
}

// normalizeBM25 maps a raw SQLite bm25() score onto a bounded, monotonic
// [0, 1) relevance value, higher meaning more relevant.
//
// SQLite's bm25 is <= 0 by convention (more negative = better match), so we
// first negate it into x = -rank, a non-negative "match strength" (defensively
// clamped at 0 in case a pathological weighting ever produced a positive
// rank). x is unbounded above, so it is squashed into [0, 1) via x / (1 + x):
// this is strictly increasing in x (so a better bm25 match always yields a
// strictly higher LexicalRelevance — monotonic), always in [0, 1) for x >= 0
// (bounded), and needs only the single row's own score — no second pass over
// the result set to find a min/max, which would make one row's score depend
// on which other rows happened to be in the same query.
func normalizeBM25(rank float64) float64 {
	x := -rank
	if x < 0 {
		x = 0
	}
	return x / (1 + x)
}

// smallCorpusThreshold is the total memories_fts row count below which
// Search switches LexicalRelevance from normalizeBM25's absolute transform
// to relativeBM25's per-query relative one (mom-bbw.16).
//
// SQLite's bm25() weights each term by inverse document frequency: a term
// that appears in most/all of the corpus's documents contributes almost no
// IDF signal, so its bm25 magnitude — and therefore normalizeBM25's output —
// collapses toward zero. That is correct, standard IR math for a large
// corpus (a term matching "everything" really is undiscriminating), but for
// a brand-new install with only its first few remembered things, an exact,
// obviously-relevant keyword match can and does appear in most/all of the
// (tiny) corpus purely because there is so little else indexed yet — not
// because the match is actually weak. normalizeBM25 cannot tell those two
// situations apart from a single row's rank alone, so a genuinely strong
// match ends up with a LexicalRelevance near 0 and never clears
// RankConfig.MinimumScore, and `mom context`/`mom search` return nothing
// even for the one thing the user just told it to remember.
//
// 10 is small enough that a real, actively-used memory store crosses it
// almost immediately (this only affects the earliest cold-start queries),
// while still covering every corpus size where FTS5's IDF component is
// realistically dominated by "there just aren't many documents yet" rather
// than genuine term ubiquity across an established corpus.
const smallCorpusThreshold = 10

// relativeBM25 maps rank onto a bounded, monotonic [0, 1) relevance value
// the same way normalizeBM25 does, except relative to xMax — the strongest
// (most negative) raw bm25 rank in the same query's result set — rather
// than to a fixed absolute transform. It is used in place of normalizeBM25
// only when Search's corpusSize is below smallCorpusThreshold (see that
// constant's doc for why): bm25's raw magnitude still correctly reflects
// each row's RELATIVE relevance within a tiny corpus (a document repeating
// the query term five times still out-scores one mentioning it once) even
// though the corpus is too small for bm25's absolute IDF-driven scale to
// mean anything on its own, so rescaling every row against the best match
// in the same result set restores a meaningful [0, 1) spread instead of
// leaving every row pinned near 0.
//
// xMax is passed in (rather than recomputed here) because it must be the
// same value for every row in one Search call — each row's relevance is
// relative to the single best match in that call's result set, not to
// itself.
//
// The denominator is inflated by a small relative fraction (rather than
// dividing by xMax directly) so the best-matching row's own relevance stays
// strictly below 1 — preserving LexicalRelevance's documented [0, 1) bound
// — regardless of xMax's absolute scale; using a fixed absolute epsilon
// instead would reintroduce exactly the scale-sensitivity this function
// exists to avoid, at the tiny magnitudes a small corpus actually produces.
// xMax <= 0 (every matched row had a non-negative rank, so nothing to scale
// against) returns 0 for every row.
const relativeBM25EpsilonFraction = 1e-6

func relativeBM25(rank, xMax float64) float64 {
	if xMax <= 0 {
		return 0
	}
	x := -rank
	if x < 0 {
		x = 0
	}
	return x / (xMax * (1 + relativeBM25EpsilonFraction))
}
