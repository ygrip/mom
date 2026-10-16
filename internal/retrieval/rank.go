// This file (mom-bbw.11) implements the composite ranking, threshold, and
// result-limit stage from MOM_IMPLEMENTATION_PLAN_v2.md §13 (Retrieval
// Engine):
//
//	score = lexical_relevance × scope_score × confidence_score ×
//	        status_score × importance_score × recency_adjustment
//
// Search (mom-bbw.9) produces LexicalRelevance and ScopeScore (mom-bbw.10)
// produces the scope multiplier; this file adds the four remaining factors
// (confidence_score, status_score, importance_score, recency_adjustment),
// multiplies all six together, and applies §14's minimum_score threshold
// and max_memories cap.
//
// All per-memory weight tables live in this one file (confidenceWeights,
// importanceWeights, the status_score rule, and the recency window/floor
// constants) so future tuning per the issue's "keep weights in one place"
// note has a single place to look.
//
// Config note: internal/config is deliberately NOT imported here. Rank
// takes minimumScore/maxMemories as plain parameters; the caller (a later
// CLI/context-renderer task) is responsible for reading
// Config.Context.MinimumScore/MaxMemories and passing them through. This
// keeps internal/retrieval's only dependency direction as memory -> pure
// scoring, unaware config even exists.
package retrieval

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"mom/internal/memory"
)

// --- confidence_score -------------------------------------------------

// confidenceWeights maps a lower-cased Memory.Confidence value to a [0, 1]
// multiplier. Confidence is a free-text field (internal/memory's Memory doc:
// "the plan does not define a governed set of confidence values"), so this
// is a judgment call, not a spec-mandated table: "verified"/"high" collapse
// to full confidence, "medium" is a middle value, "low" is heavily
// discounted, and anything unrecognized (including empty/unset) falls back
// to confidenceDefault.
var confidenceWeights = map[string]float64{
	"verified": 1.0,
	"high":     1.0,
	"medium":   0.7,
	"low":      0.4,
}

// confidenceDefault is the confidence_score multiplier used when
// Memory.Confidence is unset or does not match any key in
// confidenceWeights. Unset is not the same signal as an explicit "medium":
// "medium" is the writer actively hedging, while unset means the writer
// never made an assertion either way, so it is scored as fully neutral
// (1.0) rather than matched to any discounted tier.
//
// mom-k5c: this used to be 0.6 (deliberately BELOW "medium"), then briefly
// 0.7 (matched to "medium", mirroring importanceDefault's convention).
// Both were still too low once ScopeScore is accounted for: a project-
// scoped memory (the common case for mom_remember/mom_search — most
// memories are scoped to the detected repo, not global) already carries a
// 0.85 scope multiplier (scope.go's scoreProject), so even the "medium"
// value gave a ceiling of only 0.85*0.7*0.85 (importanceDefault) = 0.505,
// still below the default MinimumScore of 0.55 — and mom_remember's MCP
// tool doesn't even expose a confidence parameter, so every memory
// remembered via the MCP tool hit exactly this ceiling. Scoring unset as
// fully neutral (1.0) raises the realistic project-scoped ceiling to
// 0.85*1.0*0.85 = 0.7225, clearing MinimumScore with real margin.
const confidenceDefault = 1.0

// confidenceScore returns the confidence_score factor for a memory's
// Confidence field, per confidenceWeights/confidenceDefault above. It is
// case-insensitive and trims surrounding whitespace so "Verified", "
// verified ", and "VERIFIED" all resolve the same way.
func confidenceScore(confidence sql.NullString) float64 {
	if !confidence.Valid {
		return confidenceDefault
	}
	key := strings.ToLower(strings.TrimSpace(confidence.String))
	if key == "" {
		return confidenceDefault
	}
	if w, ok := confidenceWeights[key]; ok {
		return w
	}
	return confidenceDefault
}

// --- status_score -------------------------------------------------

// statusScore returns the status_score factor for a memory's lifecycle
// status. Per §13.1 ("Hard exclusions": superseded, deprecated, invalidated,
// candidate must never reach automatic retrieval) and §9 ("Default
// automatic retrieval should include only: verified + active"), any status
// that is not eligible for automatic retrieval scores exactly 0 — a hard
// exclusion, not a discount, since it is one factor in a product: 0 here
// zeroes the whole composite score regardless of how high every other
// factor is. mom-bbw.12 ("Hard exclusions") formalizes exclusion as its own
// concern, but this multiplier is the actual mechanism it relies on, so it
// is implemented correctly (not approximated) here.
func statusScore(status memory.Status) float64 {
	if status.AutomaticRetrievalEligible() {
		return 1.0
	}
	return 0.0
}

// --- importance_score -------------------------------------------------

// importanceWeights maps an Importance value to its importance_score
// multiplier. §26's `mom context --explain` example shows an
// "importance: 1.10" factor in a score breakdown, i.e. importance is
// allowed to boost a score above 1.0, not just discount it — mirrored here
// by giving "critical" a >1.0 weight so a critical memory can outrank an
// otherwise-identical high-importance one.
var importanceWeights = map[memory.Importance]float64{
	memory.ImportanceLow:      0.7,
	memory.ImportanceMedium:   0.85,
	memory.ImportanceHigh:     1.0,
	memory.ImportanceCritical: 1.15,
}

// importanceDefault is the importance_score multiplier used when
// Memory.Importance is unset or not a recognized Importance value.
//
// This used to be 0.85 (matched to "medium"), mirroring confidenceDefault's
// old convention — and inherited the same flaw confidenceDefault's doc
// above describes: unset is not the same signal as an explicit "medium",
// so discounting it is wrong on its own, and it also compounds with
// scoreGlobal/scoreOrganization (scope.go) to put those tiers' ceiling
// below MinimumScore even for a perfect lexical match (an organization- or
// global-scoped memory with no stated importance — the common case, since
// mom_remember's MCP tool doesn't expose an importance parameter either —
// could never clear automatic retrieval at all, regardless of relevance).
// Scoring unset as fully neutral (1.0), matching confidenceDefault, fixes
// both: a memory with no stated importance is treated as unremarkable, not
// penalized.
const importanceDefault = 1.0

// importanceScore returns the importance_score factor for a memory's
// Importance field.
func importanceScore(importance sql.NullString) float64 {
	if !importance.Valid {
		return importanceDefault
	}
	imp := memory.Importance(strings.ToLower(strings.TrimSpace(importance.String)))
	if !imp.Valid() {
		return importanceDefault
	}
	return importanceWeights[imp]
}

// --- recency_adjustment -------------------------------------------------

// recencyWindow is the age, from "now", at which recency_adjustment bottoms
// out at recencyFloor. §13/§14 do not name a specific window or a config
// field for it, so a reasonable fixed value (90 days) is hardcoded here,
// matching this file's doc note that tuning constants live in one place.
const recencyWindow = 90 * 24 * time.Hour

// recencyFloor is the minimum recency_adjustment value, applied to a memory
// that was last touched at or before recencyWindow ago. It is a floor, not
// a hard exclusion (unlike statusScore) — an old-but-otherwise-excellent
// memory can still surface, just deprioritized relative to a fresher one.
const recencyFloor = 0.7

// recencyAdjustment returns the recency_adjustment factor for a timestamp
// t as of reference time now, via simple linear decay: 1.0 at age <= 0,
// decaying linearly down to recencyFloor at age >= recencyWindow, and
// clamped to recencyFloor beyond that (including for a zero/future t,
// treated as "as old as possible" — see recencyAdjustmentFor for how a
// missing timestamp is handled). now is an explicit parameter rather than
// time.Now() so callers/tests get fully deterministic, reproducible scores
// for a fixed reference time.
func recencyAdjustment(t time.Time, now time.Time) float64 {
	age := now.Sub(t)
	if age <= 0 {
		return 1.0
	}
	if age >= recencyWindow {
		return recencyFloor
	}
	frac := float64(age) / float64(recencyWindow)
	return 1.0 - frac*(1.0-recencyFloor)
}

// recencyAdjustmentFor picks the more semantically relevant recency signal
// for a memory — LastUsedAt when set (per §11's schema intent: a memory
// that was actually consulted recently is "fresher" than one only edited),
// falling back to UpdatedAt otherwise — and applies recencyAdjustment.
func recencyAdjustmentFor(m *memory.Memory, now time.Time) float64 {
	if m.LastUsedAt.Valid {
		return recencyAdjustment(m.LastUsedAt.Time, now)
	}
	return recencyAdjustment(m.UpdatedAt, now)
}

// --- composite ranking -------------------------------------------------

// RankConfig carries the two §14 Context Budget knobs Rank needs:
// MinimumScore (the relevance floor below which a result is dropped, §13.1/
// §13.2) and MaxMemories (the result-count cap, §14). It intentionally
// mirrors internal/config.Config.Context's MinimumScore/MaxMemories fields
// without importing internal/config itself — the caller (a later CLI/
// context-renderer task) reads the real config and maps its values into a
// RankConfig, keeping this package's only dependency on memory's pure
// types.
type RankConfig struct {
	// MinimumScore is the minimum CompositeScore a result must reach to be
	// kept; anything strictly below it is dropped (§13.1 "below minimum
	// relevance", §13.2 zero-result behavior).
	MinimumScore float64

	// MaxMemories caps the number of results Rank returns, most-relevant
	// first. A value <= 0 means "no cap" (Go's zero value should not
	// silently mean "return nothing").
	MaxMemories int
}

// RankedResult is one Search result carried through the full §13 composite
// score, with every individual factor broken out (not just the final
// CompositeScore) so a later consumer — e.g. mom-bbw.15's
// `mom context --explain` — can render a factor-by-factor breakdown without
// recomputing anything.
type RankedResult struct {
	Result

	CompositeScore float64

	ScopeScore        float64
	ConfidenceScore   float64
	StatusScore       float64
	ImportanceScore   float64
	RecencyAdjustment float64
}

// score computes the §13 composite: lexical_relevance × scope_score ×
// confidence_score × status_score × importance_score × recency_adjustment.
func score(r Result, req RequestScope, now time.Time) RankedResult {
	m := r.Memory
	rr := RankedResult{
		Result:            r,
		ScopeScore:        ScopeScore(m, req),
		ConfidenceScore:   confidenceScore(m.Confidence),
		StatusScore:       statusScore(m.Status),
		ImportanceScore:   importanceScore(m.Importance),
		RecencyAdjustment: recencyAdjustmentFor(m, now),
	}
	rr.CompositeScore = r.LexicalRelevance * rr.ScopeScore * rr.ConfidenceScore *
		rr.StatusScore * rr.ImportanceScore * rr.RecencyAdjustment
	return rr
}

// Rank runs q against Search, scores every result with the §13 composite
// formula (using now as the recency reference time), drops results whose
// CompositeScore is below cfg.MinimumScore, sorts the remainder descending
// by CompositeScore (ties broken by ascending Memory.ID for a fully
// deterministic, reproducible order — §13's acceptance criterion), and
// truncates to at most cfg.MaxMemories results.
func Rank(ctx context.Context, db *sql.DB, q Query, req RequestScope, now time.Time, cfg RankConfig) ([]RankedResult, error) {
	results, err := Search(ctx, db, q)
	if err != nil {
		return nil, fmt.Errorf("retrieval: rank: %w", err)
	}

	ranked := make([]RankedResult, 0, len(results))
	for _, r := range results {
		rr := score(r, req, now)
		if rr.CompositeScore < cfg.MinimumScore {
			continue
		}
		ranked = append(ranked, rr)
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].CompositeScore != ranked[j].CompositeScore {
			return ranked[i].CompositeScore > ranked[j].CompositeScore
		}
		return ranked[i].Memory.ID < ranked[j].Memory.ID
	})

	if cfg.MaxMemories > 0 && len(ranked) > cfg.MaxMemories {
		ranked = ranked[:cfg.MaxMemories]
	}

	return ranked, nil
}
