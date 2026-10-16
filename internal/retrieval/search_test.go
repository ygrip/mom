package retrieval

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"mom/internal/db"
	"mom/internal/memory"
)

// newTestDB opens a fresh migrated sqlite database in a tmpdir, matching the
// pattern used by internal/memory and internal/db's own tests.
func newTestDB(t *testing.T) *sql.DB {
	t.Helper()

	path := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", path, err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	if err := db.Migrate(sqlDB, path); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	return sqlDB
}

func baseMemory(id string) *memory.Memory {
	return &memory.Memory{
		ID:      id,
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "untitled " + id,
		Summary: "no summary",
		Body:    sql.NullString{String: "no body", Valid: true},
	}
}

// TestSearch_RanksMoreRelevantMemoryFirst covers acceptance criterion (a):
// a known query returns the expected ordering, and criterion (d)'s
// "clearly more relevant scores higher" half.
func TestSearch_RanksMoreRelevantMemoryFirst(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	// D001 mentions "widget" once, only in the body.
	m1 := baseMemory("D001")
	m1.Title = "Catalog sync design"
	m1.Summary = "sync summary"
	m1.Body = sql.NullString{String: "a widget is mentioned here in passing", Valid: true}
	if err := store.Create(ctx, m1); err != nil {
		t.Fatalf("Create(D001): %v", err)
	}

	// D002 is about widgets throughout: title, summary, and body all
	// repeat the term, so it should be the clearly more relevant match.
	m2 := baseMemory("D002")
	m2.Title = "Widget widget widget"
	m2.Summary = "widget widget summary about widget handling"
	m2.Body = sql.NullString{String: "widget widget widget widget widget configuration details", Valid: true}
	if err := store.Create(ctx, m2); err != nil {
		t.Fatalf("Create(D002): %v", err)
	}

	// D003 doesn't mention widget at all, as an unrelated distractor.
	m3 := baseMemory("D003")
	m3.Title = "Unrelated topic"
	m3.Summary = "completely different subject matter"
	m3.Body = sql.NullString{String: "nothing to do with the query term", Valid: true}
	if err := store.Create(ctx, m3); err != nil {
		t.Fatalf("Create(D003): %v", err)
	}

	results, err := Search(ctx, sqlDB, Query{Text: "widget"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("Search: got %d results, want 2 (D001, D002): %+v", len(results), results)
	}
	if results[0].Memory.ID != "D002" {
		t.Fatalf("Search: got first result %q, want D002 (clearly more relevant)", results[0].Memory.ID)
	}
	if results[1].Memory.ID != "D001" {
		t.Fatalf("Search: got second result %q, want D001", results[1].Memory.ID)
	}
	if results[0].LexicalRelevance <= results[1].LexicalRelevance {
		t.Fatalf("Search: more relevant result D002 (%v) did not score higher than D001 (%v)",
			results[0].LexicalRelevance, results[1].LexicalRelevance)
	}
}

// TestSearch_QueryCoverage_BroadMatchOutranksRareSingleTermMatch is the
// regression guard for the query-coverage gap termCoverage's doc comment
// describes: pre-fix, bm25's raw per-term IDF weighting put NarrowMatch
// (matching only 1 of the query's 4 significant words, because that word
// is unique to it) ahead of BroadMatch (matching 3 of 4, but each of
// those words is also shared with several filler memories, so their IDF
// alone is weaker) -- confirmed against this package's exact bm25 column
// weights before this fix landed. Coverage-scaling must reverse that.
func TestSearch_QueryCoverage_BroadMatchOutranksRareSingleTermMatch(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	fillers := []struct{ id, title, summary, body string }{
		{"F1", "Vindalor deployment pipeline", "vindalor ci reliability", "we vindalor builds regularly"},
		{"F2", "Plutwick search overview", "plutwick project notes", "general notes about plutwick usage"},
		{"F3", "Nemzar dashboard", "nemzar reporting page", "shows various nemzar charts"},
		{"F4", "Vindalor plutwick onboarding", "plutwick onboarding vindalor docs", "vindalor the onboarding flow for plutwick"},
		{"F5", "Random topic", "totally unrelated", "nothing related here"},
		{"F6", "Nemzar and vindalor", "plutwick nemzar notes", "vindalor nemzar tracking for plutwick"},
		{"F7", "Inert filler one", "nothing here", "nothing here either"},
		{"F8", "Inert filler two", "nothing here", "nothing here either"},
	}
	for _, f := range fillers {
		m := baseMemory(f.id)
		m.Title = f.title
		m.Summary = f.summary
		m.Body = sql.NullString{String: f.body, Valid: true}
		if err := store.Create(ctx, m); err != nil {
			t.Fatalf("Create(%s): %v", f.id, err)
		}
	}

	narrow := baseMemory("NarrowMatch")
	narrow.Title = "Gronk ticket renewal"
	narrow.Summary = "auth notes"
	narrow.Body = sql.NullString{String: "unrelated body text here", Valid: true}
	if err := store.Create(ctx, narrow); err != nil {
		t.Fatalf("Create(NarrowMatch): %v", err)
	}

	broad := baseMemory("BroadMatch")
	broad.Title = "Improve vindalor plutwick nemzar accuracy"
	broad.Summary = "plutwick nemzar vindalor summary"
	broad.Body = sql.NullString{String: "we vindalor the plutwick nemzar tracking regularly, plutwick nemzar vindalor", Valid: true}
	if err := store.Create(ctx, broad); err != nil {
		t.Fatalf("Create(BroadMatch): %v", err)
	}

	for _, limit := range []int{0, 1, 2} {
		results, err := Search(ctx, sqlDB, Query{Text: "gronk vindalor plutwick nemzar", Limit: limit})
		if err != nil {
			t.Fatalf("Search(limit=%d): %v", limit, err)
		}
		if len(results) == 0 {
			t.Fatalf("Search(limit=%d): no results, want BroadMatch", limit)
		}
		if results[0].Memory.ID != "BroadMatch" {
			t.Fatalf("Search(limit=%d): first result %s, want BroadMatch ranked first "+
				"(matches 3 of 4 query words, vs. NarrowMatch's 1 of 4)", limit, results[0].Memory.ID)
		}
		if limit > 0 && len(results) != limit {
			t.Fatalf("Search(limit=%d): got %d results", limit, len(results))
		}
	}
}

// TestDistinctTermSet_DedupesCaseInsensitively proves distinctTermSet
// treats "Widget"/"widget"/"WIDGET" as one term for coverage's
// denominator, keeping the first-seen casing.
func TestDistinctTermSet_DedupesCaseInsensitively(t *testing.T) {
	got := distinctTermSet([]string{"Widget", "widget", "Gadget", "WIDGET"})
	want := []string{"Widget", "Gadget"}
	if len(got) != len(want) {
		t.Fatalf("distinctTermSet(...) = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("distinctTermSet(...) = %v, want %v", got, want)
		}
	}
}

// TestSearch_ProjectFilterExcludesOtherProjects covers acceptance criterion
// (b): filtering by ProjectID excludes another project's memory at the SQL
// level, even when both memories match the search text identically.
func TestSearch_ProjectFilterExcludesOtherProjects(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	m1 := baseMemory("D010")
	m1.ProjectID = sql.NullString{String: "github.com/acme/alpha", Valid: true}
	m1.Title = "Shared keyword alpha"
	m1.Summary = "gopherwidget appears here"
	if err := store.Create(ctx, m1); err != nil {
		t.Fatalf("Create(D010): %v", err)
	}

	m2 := baseMemory("D011")
	m2.ProjectID = sql.NullString{String: "github.com/acme/beta", Valid: true}
	m2.Title = "Shared keyword beta"
	m2.Summary = "gopherwidget appears here too"
	if err := store.Create(ctx, m2); err != nil {
		t.Fatalf("Create(D011): %v", err)
	}

	projectID := "github.com/acme/alpha"
	results, err := Search(ctx, sqlDB, Query{Text: "gopherwidget", ProjectID: &projectID})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Search: got %d results, want 1 (filtered to alpha project): %+v", len(results), results)
	}
	if results[0].Memory.ID != "D010" {
		t.Fatalf("Search: got %q, want D010", results[0].Memory.ID)
	}
}

// TestSearch_TypeAndStatusFilters covers acceptance criterion (c): Type and
// Status filters exclude non-matching memories at the SQL level.
func TestSearch_TypeAndStatusFilters(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	decision := baseMemory("D020")
	decision.Type = memory.TypeDecision
	decision.Status = memory.StatusActive
	decision.Title = "Filterterm decision memory"
	if err := store.Create(ctx, decision); err != nil {
		t.Fatalf("Create(D020): %v", err)
	}

	learning := baseMemory("D021")
	learning.Type = memory.TypeLearning
	learning.Status = memory.StatusCandidate
	learning.Title = "Filterterm learning memory"
	if err := store.Create(ctx, learning); err != nil {
		t.Fatalf("Create(D021): %v", err)
	}

	// Filter by Type only.
	decType := memory.TypeDecision
	results, err := Search(ctx, sqlDB, Query{Text: "filterterm", Type: &decType})
	if err != nil {
		t.Fatalf("Search (type filter): %v", err)
	}
	if len(results) != 1 || results[0].Memory.ID != "D020" {
		t.Fatalf("Search (type filter): got %+v, want only D020", results)
	}

	// Filter by Status only.
	candStatus := memory.StatusCandidate
	results, err = Search(ctx, sqlDB, Query{Text: "filterterm", Status: &candStatus})
	if err != nil {
		t.Fatalf("Search (status filter): %v", err)
	}
	if len(results) != 1 || results[0].Memory.ID != "D021" {
		t.Fatalf("Search (status filter): got %+v, want only D021", results)
	}
}

// TestSearch_RelevanceBounded covers the [0,1) bound half of acceptance
// criterion (d) across a slightly larger, mixed-relevance result set.
func TestSearch_RelevanceBounded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	for i, body := range []string{
		"boundedterm appears once",
		"boundedterm boundedterm boundedterm appears many times here",
		"boundedterm shows up a couple boundedterm times",
	} {
		m := baseMemory("D03" + string(rune('0'+i)))
		m.Body = sql.NullString{String: body, Valid: true}
		if err := store.Create(ctx, m); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}

	results, err := Search(ctx, sqlDB, Query{Text: "boundedterm"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("Search: got %d results, want 3", len(results))
	}
	for _, r := range results {
		if r.LexicalRelevance < 0 || r.LexicalRelevance >= 1 {
			t.Fatalf("Search: LexicalRelevance %v for %q out of [0,1) bounds", r.LexicalRelevance, r.Memory.ID)
		}
	}
}

// TestSearch_EmptyTextReturnsError covers acceptance criterion (e).
func TestSearch_EmptyTextReturnsError(t *testing.T) {
	sqlDB := newTestDB(t)

	_, err := Search(context.Background(), sqlDB, Query{Text: ""})
	if !errors.Is(err, ErrEmptyText) {
		t.Fatalf("Search(empty text): got err %v, want ErrEmptyText", err)
	}

	_, err = Search(context.Background(), sqlDB, Query{Text: "   "})
	if !errors.Is(err, ErrEmptyText) {
		t.Fatalf("Search(whitespace-only text): got err %v, want ErrEmptyText", err)
	}
}

// TestSearch_SpecialCharacterQueriesDoNotError covers mom-y0f: a free-text
// query containing FTS5 special-syntax characters (mid-word hyphen, colon,
// embedded double quote) must match literally instead of erroring or being
// reinterpreted as FTS5 query operators.
func TestSearch_SpecialCharacterQueriesDoNotError(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	m := baseMemory("D050")
	m.Title = `MCP round-trip verification`
	m.Summary = `config: value and a "quoted" term`
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create(D050): %v", err)
	}

	cases := []struct {
		name string
		text string
	}{
		{"hyphenated word", "round-trip"},
		{"embedded colon", "config: value"},
		{"embedded double quote", `a "quoted" term`},
		{"exact reproduction case", "MCP round-trip verification"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			results, err := Search(ctx, sqlDB, Query{Text: c.text})
			if err != nil {
				t.Fatalf("Search(%q): unexpected error: %v", c.text, err)
			}
			if len(results) != 1 || results[0].Memory.ID != "D050" {
				t.Fatalf("Search(%q): got %+v, want exactly D050", c.text, results)
			}
		})
	}
}

// TestSearch_PlainMultiWordQueryUnaffected is a non-regression check: a
// normal, special-character-free multi-word query still matches and ranks
// exactly as before sanitizeFTSQuery was introduced.
func TestSearch_PlainMultiWordQueryUnaffected(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	m := baseMemory("D051")
	m.Title = "database migration plan"
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create(D051): %v", err)
	}

	results, err := Search(ctx, sqlDB, Query{Text: "database migration"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 1 || results[0].Memory.ID != "D051" {
		t.Fatalf("Search: got %+v, want exactly D051", results)
	}
}

// TestSearch_NaturalSentenceQuery_ExtraWordsDoNotSinkMatch is the
// regression guard for the "100% zero-result rate on real conversational
// prompts" failure: a natural sentence carries extra words with no
// relation to what a memory actually says, and those extra words must not
// prevent an otherwise strong match (FTS5's default bareword-sequence
// behavior is AND, so pre-fix, one unrelated word was enough to sink an
// otherwise-perfect match entirely -- confirmed live before this fix).
func TestSearch_NaturalSentenceQuery_ExtraWordsDoNotSinkMatch(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	m := baseMemory("D060")
	m.Title = "live e2e proof after mom-q6m"
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create(D060): %v", err)
	}

	exact, err := Search(ctx, sqlDB, Query{Text: "live e2e proof after mom-q6m"})
	if err != nil {
		t.Fatalf("Search (exact phrase): %v", err)
	}
	if len(exact) != 1 || exact[0].Memory.ID != "D060" {
		t.Fatalf("Search (exact phrase) = %+v, want exactly D060", exact)
	}

	sentence, err := Search(ctx, sqlDB, Query{Text: "live e2e proof after mom-q6m fix today"})
	if err != nil {
		t.Fatalf("Search (extra trailing words): %v", err)
	}
	if len(sentence) != 1 || sentence[0].Memory.ID != "D060" {
		t.Fatalf("Search (extra trailing words) = %+v, want the same match D060 to survive", sentence)
	}
}

// TestSanitizeFTSQuery_AllStopwords_FallsBackToUnfiltered proves a query
// consisting entirely of stopwords still produces a usable (non-empty) FTS5
// MATCH argument rather than an empty string, which FTS5 would reject.
func TestSanitizeFTSQuery_AllStopwords_FallsBackToUnfiltered(t *testing.T) {
	got := sanitizeFTSQuery("the of and")
	if got == "" {
		t.Fatal("sanitizeFTSQuery(all stopwords) = \"\", want a non-empty fallback")
	}
}

// TestSearch_PorterStemmingMatchesInflectedForms proves 0014's tokenize =
// 'porter unicode61' actually stems: a memory containing "running" surfaces
// for a query of "run", and a memory containing the base form surfaces for
// a query using an inflected form -- proving the benefit applies to both
// indexed content and query text (FTS5 tokenizes MATCH query text through
// the same tokenizer pipeline as indexed content).
func TestSearch_PorterStemmingMatchesInflectedForms(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	m1 := baseMemory("D070")
	m1.Title = "Nightly job stops running unexpectedly"
	m1.Summary = "investigate why the job keeps running"
	if err := store.Create(ctx, m1); err != nil {
		t.Fatalf("Create(D070): %v", err)
	}

	results, err := Search(ctx, sqlDB, Query{Text: "run"})
	if err != nil {
		t.Fatalf("Search(run): %v", err)
	}
	if len(results) != 1 || results[0].Memory.ID != "D070" {
		t.Fatalf("Search(run): got %+v, want exactly D070 (porter stemming: run -> running)", results)
	}

	m2 := baseMemory("D071")
	m2.Title = "Run the migration before deploying"
	if err := store.Create(ctx, m2); err != nil {
		t.Fatalf("Create(D071): %v", err)
	}

	results2, err := Search(ctx, sqlDB, Query{Text: "running"})
	if err != nil {
		t.Fatalf("Search(running): %v", err)
	}
	if len(results2) != 2 {
		t.Fatalf("Search(running): got %d results, want 2 (D070, D071 via stemming)", len(results2))
	}
}

// TestSearch_LimitApplied confirms Query.Limit caps the number of returned
// rows even when more rows match.
func TestSearch_LimitApplied(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		m := baseMemory("D04" + string(rune('0'+i)))
		m.Title = "limitterm memory " + string(rune('0'+i))
		if err := store.Create(ctx, m); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}

	results, err := Search(ctx, sqlDB, Query{Text: "limitterm", Limit: 2})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("Search: got %d results, want 2 (Limit applied)", len(results))
	}
}

// TestClampExplicitLimit covers ClampExplicitLimit's documented behavior: an
// already-positive explicit limit passes through unchanged up to
// DefaultLimit, and anything above DefaultLimit is clamped down to it.
func TestClampExplicitLimit(t *testing.T) {
	tests := []struct {
		limit int
		want  int
	}{
		{limit: 5, want: 5},
		{limit: DefaultLimit, want: DefaultLimit},
		{limit: DefaultLimit + 1, want: DefaultLimit},
		{limit: 100000, want: DefaultLimit},
	}
	for _, tt := range tests {
		if got := ClampExplicitLimit(tt.limit); got != tt.want {
			t.Errorf("ClampExplicitLimit(%d) = %d, want %d", tt.limit, got, tt.want)
		}
	}
}
