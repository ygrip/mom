// exclude.go implements mom-bbw.12 ("Hard exclusions and zero-result
// behavior", MOM_IMPLEMENTATION_PLAN_v2.md §13.1/§13.2) on top of Rank
// (mom-bbw.11).
//
// §13.1 lists the classes that must never reach automatic retrieval:
// superseded, deprecated, invalidated, candidate, disputed, wrong project,
// wrong component where scope is strict, and below-minimum relevance. Every
// one of these is already mechanically enforced inside Rank's composite
// score:
//
//   - superseded/deprecated/invalidated/candidate/disputed all make
//     statusScore return 0 (only verified/active are
//     memory.Status.AutomaticRetrievalEligible), which zeroes the whole
//     product since the composite is a multiplication of factors.
//   - wrong project/organization/component/workstream all make ScopeScore
//     return 0 (scoreNoMatch) for a memory whose scope column is set but
//     does not match the requesting RequestScope — same zeroing effect.
//   - below-minimum relevance is Rank's own `CompositeScore < cfg.MinimumScore`
//     threshold.
//
// The one gap: Rank's threshold check is `< cfg.MinimumScore`, so a
// CompositeScore of exactly 0 (every hard-exclusion case above) is only
// actually dropped when MinimumScore > 0. In practice the plan's default is
// 0.55 (never 0), but a hard exclusion should not depend on a caller never
// misconfiguring MinimumScore down to 0. RetrieveEligible adds that
// defense-in-depth: after Rank runs, it drops any result whose
// CompositeScore is exactly 0, unconditionally, regardless of what
// MinimumScore was set to. This single check subsumes every §13.1 hard-
// exclusion class (they all reduce to a zeroed factor in the product) while
// leaving genuine "below minimum relevance but nonzero" filtering to Rank's
// existing threshold, which callers still configure via cfg.MinimumScore.
package retrieval

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"mom/internal/memory"
)

// RetrieveEligible is the retrieval entry point real call sites should use
// (a later task wires the CLI/context-renderer through this rather than
// calling Rank directly): it runs Rank and then applies the §13.1
// defense-in-depth hard-exclusion gate described above.
//
// Per §13.2 ("If nothing exceeds the relevance threshold: return no memory
// context... Never fill the budget merely because space exists"), zero
// eligible results is a success, not an error: RetrieveEligible always
// returns a non-nil, possibly-empty []RankedResult and a nil error in that
// case — callers should treat "no error and len(result) == 0" as "no memory
// context to render," never retry, pad, or surface it as a failure.
func RetrieveEligible(ctx context.Context, db *sql.DB, q Query, req RequestScope, now time.Time, cfg RankConfig) ([]RankedResult, error) {
	q.visibleTo = &req
	q.eligibleOnly = true
	ranked, err := Rank(ctx, db, q, req, now, cfg)
	if err != nil {
		return nil, fmt.Errorf("retrieval: retrieve eligible: %w", err)
	}

	eligible := make([]RankedResult, 0, len(ranked))
	for _, rr := range ranked {
		// Defense-in-depth: a CompositeScore of exactly 0 means at least one
		// factor in the §13 product was 0 — statusScore (non-eligible
		// lifecycle status) or ScopeScore (wrong project/organization/
		// component/workstream). Both are §13.1 hard exclusions and must
		// never surface, independent of cfg.MinimumScore.
		if rr.CompositeScore == 0 {
			continue
		}
		eligible = append(eligible, rr)
	}

	return eligible, nil
}

// StatusFilter selects how wide an explicit search (mom-5w5.6, §25.1 "an
// explicit, deeper search than automatic context") reaches into the
// lifecycle statuses this file's RetrieveEligible otherwise hard-excludes.
// The empty string and StatusFilterLatest both mean "unchanged automatic-
// retrieval behavior" — RetrieveEligible itself.
type StatusFilter string

const (
	// StatusFilterLatest reproduces RetrieveEligible exactly: verified/
	// active only, scope- and MinimumScore-gated, ranked by the full §13
	// composite score. This is the default when no filter is supplied.
	StatusFilterLatest StatusFilter = "latest"
	// StatusFilterAll returns every lifecycle status (including candidate,
	// superseded, disputed, deprecated, invalidated), scope-filtered but
	// not status- or threshold-gated.
	StatusFilterAll StatusFilter = "all"
	// StatusFilterCandidate returns only memory.StatusCandidate rows.
	StatusFilterCandidate StatusFilter = "candidate"
	// StatusFilterSuperseded returns only memory.StatusSuperseded rows.
	StatusFilterSuperseded StatusFilter = "superseded"
)

// ValidStatusFilter reports whether s (case-sensitive, as received from a
// protocol/CLI layer) is a recognized StatusFilter value, treating "" the
// same as StatusFilterLatest.
func ValidStatusFilter(s string) bool {
	switch StatusFilter(s) {
	case "", StatusFilterLatest, StatusFilterAll, StatusFilterCandidate, StatusFilterSuperseded:
		return true
	default:
		return false
	}
}

// SearchWithStatus runs an explicit search whose breadth is controlled by
// statusFilter, per §25.1/§3.3: automatic retrieval (RetrieveEligible) only
// ever surfaces verified/active memories, but an agent explicitly searching
// should be able to reach candidate and superseded ones too.
//
//   - "" / StatusFilterLatest: identical to RetrieveEligible — the default,
//     so existing callers see no behavior change.
//   - StatusFilterCandidate / StatusFilterSuperseded: only memories in that
//     exact lifecycle status. Still scope-filtered (a memory scoped to a
//     different project/organization/component/workstream is still
//     excluded, per §7) but deliberately NOT run through Rank's composite
//     score — statusScore (rank.go) hard-zeroes every non-eligible status
//     by design, so a candidate/superseded memory would always score 0 and
//     vanish if it were. Results are instead ordered by raw
//     LexicalRelevance, which Search already returns most-relevant-first.
//   - StatusFilterAll: every lifecycle status, same scope-filtering and
//     lexical-relevance ordering as above.
//
// The returned RankedResult's CompositeScore is the full §13 composite for
// "latest", and bare LexicalRelevance (ScopeScore is still broken out, but
// confidence/status/importance/recency are left at their zero value) for
// every other filter — callers already treat CompositeScore as "the score
// to display", so this keeps that contract without pretending a
// deliberately-unscored result went through the full composite.
func SearchWithStatus(ctx context.Context, db *sql.DB, q Query, req RequestScope, now time.Time, cfg RankConfig, statusFilter StatusFilter) ([]RankedResult, error) {
	switch statusFilter {
	case "", StatusFilterLatest:
		return RetrieveEligible(ctx, db, q, req, now, cfg)
	case StatusFilterCandidate:
		st := memory.StatusCandidate
		q.Status = &st
	case StatusFilterSuperseded:
		st := memory.StatusSuperseded
		q.Status = &st
	case StatusFilterAll:
		// No status filter at the SQL level: every status is returned.
	default:
		return nil, fmt.Errorf("retrieval: search with status: unknown status filter %q", statusFilter)
	}

	q.visibleTo = &req
	results, err := Search(ctx, db, q)
	if err != nil {
		return nil, fmt.Errorf("retrieval: search with status: %w", err)
	}

	ranked := make([]RankedResult, 0, len(results))
	for _, r := range results {
		scopeScore := ScopeScore(r.Memory, req)
		if scopeScore == 0 {
			continue
		}
		ranked = append(ranked, RankedResult{
			Result:         r,
			CompositeScore: r.LexicalRelevance,
			ScopeScore:     scopeScore,
		})
	}

	if cfg.MaxMemories > 0 && len(ranked) > cfg.MaxMemories {
		ranked = ranked[:cfg.MaxMemories]
	}

	return ranked, nil
}
