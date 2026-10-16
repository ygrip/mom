package retrieval

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"

	"mom/internal/memory"
)

// legacyMinimumScore is the MinimumScore default mom shipped before the
// threshold was lowered to 0.25 (see internal/config.DefaultConfig for
// why). Tests below keep asserting against this higher bar deliberately:
// "this result clears 0.55" is strictly stronger than what today's
// default demands, so it stays a meaningful statement about the ranking
// math rather than a restatement of whatever the config currently says.
// This package does not import internal/config, per its existing
// convention of pinning the numbers it reasons about.
const legacyMinimumScore = 0.55

// currentMinimumScore mirrors internal/config.DefaultConfig's present
// MinimumScore, for the tests that assert what today's default actually
// admits rather than what the stricter legacy bar did.
const currentMinimumScore = 0.25

// --- pure factor function tests -----------------------------------------

func TestConfidenceScore(t *testing.T) {
	cases := []struct {
		name string
		in   sql.NullString
		want float64
	}{
		{"unset", sql.NullString{}, confidenceDefault},
		{"empty string", sql.NullString{String: "", Valid: true}, confidenceDefault},
		{"verified", sql.NullString{String: "verified", Valid: true}, 1.0},
		{"high", sql.NullString{String: "high", Valid: true}, 1.0},
		{"mixed case", sql.NullString{String: "Verified", Valid: true}, 1.0},
		{"whitespace", sql.NullString{String: "  high  ", Valid: true}, 1.0},
		{"medium", sql.NullString{String: "medium", Valid: true}, 0.7},
		{"low", sql.NullString{String: "low", Valid: true}, 0.4},
		{"unknown", sql.NullString{String: "maybe", Valid: true}, confidenceDefault},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := confidenceScore(c.in); got != c.want {
				t.Errorf("confidenceScore(%+v) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

// TestDefaultConfidenceImportanceProductClearsMinimumScore is a regression
// guard: confidenceDefault, importanceDefault, and every scope tier's score
// constant (scope.go) are independently-tuned constants, but a memory
// created without an explicit confidence or importance (the common case —
// mom_remember's MCP tool does not expose either parameter) can only ever
// reach a CompositeScore up to tierScore*confidenceDefault*importanceDefault,
// since every other §13 factor (lexical_relevance, status_score,
// recency_adjustment) is capped at 1.0 — scope_score itself is NOT capped
// at 1.0 for anything but a component/workstream-scoped memory (scope.go).
// That product must clear the MinimumScore bar of 0.55 (
// internal/config's DefaultConfig value, hardcoded here per this package's
// existing convention of not importing internal/config) with real margin —
// not a razor-thin pass — for EVERY scope tier, or a default-metadata
// memory at that tier becomes structurally invisible to automatic
// retrieval and default-filter search, regardless of how relevant it is
// (this was true of scoreGlobal/scoreOrganization until fixed — a global-
// or organization-scoped memory could never clear the threshold at all, no
// matter the lexical match). This guard fails loudly if any of these
// constants is ever tuned again without checking the others.
func TestDefaultConfidenceImportanceProductClearsMinimumScore(t *testing.T) {
	const minMargin = 0.03 // require more than a coin-flip-thin pass

	tiers := []struct {
		name  string
		score float64
	}{
		{"component/workstream", scoreComponentWorkstream},
		{"project", scoreProject},
		{"organization", scoreOrganization},
		{"global", scoreGlobal},
	}
	for _, tier := range tiers {
		t.Run(tier.name, func(t *testing.T) {
			ceiling := tier.score * confidenceDefault * importanceDefault
			if ceiling < legacyMinimumScore+minMargin {
				t.Fatalf("%s scope(%v) * confidenceDefault(%v) * importanceDefault(%v) = %v, want >= %v "+
					"(MinimumScore %v + margin %v) — a default-metadata memory at this scope tier would be "+
					"structurally unable to clear the default retrieval threshold",
					tier.name, tier.score, confidenceDefault, importanceDefault, ceiling, legacyMinimumScore+minMargin,
					legacyMinimumScore, minMargin)
			}
		})
	}
}

func TestStatusScore(t *testing.T) {
	cases := []struct {
		status memory.Status
		want   float64
	}{
		{memory.StatusVerified, 1.0},
		{memory.StatusActive, 1.0},
		{memory.StatusCandidate, 0.0},
		{memory.StatusSuperseded, 0.0},
		{memory.StatusDeprecated, 0.0},
		{memory.StatusInvalidated, 0.0},
		{memory.StatusDisputed, 0.0},
	}
	for _, c := range cases {
		t.Run(string(c.status), func(t *testing.T) {
			if got := statusScore(c.status); got != c.want {
				t.Errorf("statusScore(%q) = %v, want %v", c.status, got, c.want)
			}
		})
	}
}

func TestImportanceScore(t *testing.T) {
	cases := []struct {
		name string
		in   sql.NullString
		want float64
	}{
		{"unset", sql.NullString{}, importanceDefault},
		{"low", sql.NullString{String: "low", Valid: true}, 0.7},
		{"medium", sql.NullString{String: "medium", Valid: true}, 0.85},
		{"high", sql.NullString{String: "high", Valid: true}, 1.0},
		{"critical", sql.NullString{String: "critical", Valid: true}, 1.15},
		{"unrecognized", sql.NullString{String: "urgent", Valid: true}, importanceDefault},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := importanceScore(c.in); got != c.want {
				t.Errorf("importanceScore(%+v) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

func TestRecencyAdjustment(t *testing.T) {
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		t    time.Time
		want float64
	}{
		{"exactly now", now, 1.0},
		{"in the future", now.Add(24 * time.Hour), 1.0},
		{"very old (beyond window)", now.Add(-365 * 24 * time.Hour), recencyFloor},
		{"exactly at window edge", now.Add(-recencyWindow), recencyFloor},
		{"zero time (never used)", time.Time{}, recencyFloor},
		{"halfway through window", now.Add(-recencyWindow / 2), 1.0 - 0.5*(1.0-recencyFloor)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := recencyAdjustment(c.t, now)
			if diff := got - c.want; diff > 1e-9 || diff < -1e-9 {
				t.Errorf("recencyAdjustment(%v, %v) = %v, want %v", c.t, now, got, c.want)
			}
		})
	}

	t.Run("monotonic decay", func(t *testing.T) {
		fresh := recencyAdjustment(now.Add(-1*time.Hour), now)
		stale := recencyAdjustment(now.Add(-30*24*time.Hour), now)
		ancient := recencyAdjustment(now.Add(-89*24*time.Hour), now)
		if !(fresh > stale && stale > ancient && ancient >= recencyFloor) {
			t.Errorf("recencyAdjustment not monotonically decaying: fresh=%v stale=%v ancient=%v", fresh, stale, ancient)
		}
	})
}

func TestRecencyAdjustmentFor(t *testing.T) {
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)
	updatedAt := now.Add(-365 * 24 * time.Hour) // old
	lastUsedAt := now                           // fresh

	m := &memory.Memory{UpdatedAt: updatedAt}

	// No LastUsedAt set: falls back to UpdatedAt (old -> floor).
	if got := recencyAdjustmentFor(m, now); got != recencyFloor {
		t.Errorf("recencyAdjustmentFor (no LastUsedAt) = %v, want floor %v", got, recencyFloor)
	}

	// LastUsedAt set and fresh: should win over the old UpdatedAt.
	m.LastUsedAt = sql.NullTime{Time: lastUsedAt, Valid: true}
	if got := recencyAdjustmentFor(m, now); got != 1.0 {
		t.Errorf("recencyAdjustmentFor (fresh LastUsedAt) = %v, want 1.0", got)
	}
}

// --- integration-style Rank tests ----------------------------------------

// rankTestMemory builds a memory with fields set so its composite score is
// easy to reason about: verified/active status (statusScore=1), given
// confidence/importance labels, and LastUsedAt set to "now" (recency=1),
// scoped globally (so ScopeScore is the fixed 0.4 global weight regardless
// of req) unless overridden by the caller after construction.
func rankTestMemory(id, title, confidence, importance string, now time.Time) *memory.Memory {
	m := &memory.Memory{
		ID:         id,
		Type:       memory.TypeDecision,
		Status:     memory.StatusActive,
		Title:      title,
		Summary:    title + " summary",
		Body:       sql.NullString{String: title + " body text repeated " + title, Valid: true},
		Confidence: sql.NullString{String: confidence, Valid: confidence != ""},
		Importance: sql.NullString{String: importance, Valid: importance != ""},
		LastUsedAt: sql.NullTime{Time: now, Valid: true},
	}
	return m
}

func TestRank_ThresholdCapAndOrdering(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	// High-scoring memory: verified confidence, critical importance, all
	// terms repeated heavily for strong lexical relevance.
	high := rankTestMemory("D001", "widget widget widget", "verified", "critical", now)
	if err := store.Create(ctx, high); err != nil {
		t.Fatalf("Create(D001): %v", err)
	}

	// Medium-scoring memory: same lexical content, but low confidence and
	// low importance drag its composite score down below "high" but still
	// above threshold.
	medium := rankTestMemory("D002", "widget widget widget", "low", "low", now)
	if err := store.Create(ctx, medium); err != nil {
		t.Fatalf("Create(D002): %v", err)
	}

	// Barely-relevant memory: mentions "widget" only once among unrelated
	// text, and low confidence/importance — should land below minimum_score
	// and be dropped entirely.
	low := rankTestMemory("D003", "unrelated topic", "low", "low", now)
	low.Body = sql.NullString{String: "widget mentioned once in passing among unrelated filler text here", Valid: true}
	if err := store.Create(ctx, low); err != nil {
		t.Fatalf("Create(D003): %v", err)
	}

	// A fourth memory, also high-scoring, to exercise MaxMemories capping.
	high2 := rankTestMemory("D004", "widget widget widget", "verified", "critical", now)
	if err := store.Create(ctx, high2); err != nil {
		t.Fatalf("Create(D004): %v", err)
	}

	req := RequestScope{}

	// With only 4 documents in this tiny corpus, and "widget" appearing in
	// 3 of them, bm25's IDF component (and therefore LexicalRelevance and
	// every composite score) is on a very small absolute scale — not
	// comparable to a hand-picked constant like 0.05. Rather than hardcode
	// a magic MinimumScore tied to this exact bm25 arithmetic, compute the
	// real composite scores via the same score() helper Rank uses
	// internally, and derive MinimumScore as the midpoint between the
	// lowest-scoring memory we want dropped (D003) and the next lowest we
	// want kept (D002) — this stays correct even if normalization/weights
	// change, since it only assumes the intended relative ordering holds.
	raw, err := Search(ctx, sqlDB, Query{Text: "widget"})
	if err != nil {
		t.Fatalf("Search (for threshold calibration): %v", err)
	}
	scoreByID := map[string]float64{}
	for _, r := range raw {
		scoreByID[r.Memory.ID] = score(r, req, now).CompositeScore
	}
	if scoreByID["D003"] >= scoreByID["D002"] {
		t.Fatalf("test setup invalid: expected D003's composite score (%v) < D002's (%v)",
			scoreByID["D003"], scoreByID["D002"])
	}
	minimumScore := (scoreByID["D003"] + scoreByID["D002"]) / 2

	cfg := RankConfig{MinimumScore: minimumScore, MaxMemories: 2}

	ranked, err := Rank(ctx, sqlDB, Query{Text: "widget"}, req, now, cfg)
	if err != nil {
		t.Fatalf("Rank: %v", err)
	}

	// D003 should be excluded (below minimum_score).
	for _, rr := range ranked {
		if rr.Memory.ID == "D003" {
			t.Fatalf("Rank: D003 should have been dropped below MinimumScore, got score %v", rr.CompositeScore)
		}
	}

	// Result count must never exceed MaxMemories.
	if len(ranked) > cfg.MaxMemories {
		t.Fatalf("Rank: got %d results, want at most MaxMemories=%d", len(ranked), cfg.MaxMemories)
	}
	if len(ranked) != cfg.MaxMemories {
		t.Fatalf("Rank: got %d results, want exactly %d (D001 and D004 both qualify)", len(ranked), cfg.MaxMemories)
	}

	// Descending order by CompositeScore.
	for i := 1; i < len(ranked); i++ {
		if ranked[i-1].CompositeScore < ranked[i].CompositeScore {
			t.Fatalf("Rank: results not sorted descending: [%d]=%v < [%d]=%v",
				i-1, ranked[i-1].CompositeScore, i, ranked[i].CompositeScore)
		}
	}

	// D001 and D004 have identical inputs, so this also exercises the tie
	// break: ascending by Memory.ID.
	if ranked[0].Memory.ID != "D001" || ranked[1].Memory.ID != "D004" {
		t.Fatalf("Rank: got order %q, %q; want D001, D004 (tie-break by ascending id)",
			ranked[0].Memory.ID, ranked[1].Memory.ID)
	}
}

func TestRank_Determinism(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	for _, id := range []string{"D001", "D002", "D003"} {
		m := rankTestMemory(id, "widget widget widget", "medium", "medium", now)
		if err := store.Create(ctx, m); err != nil {
			t.Fatalf("Create(%s): %v", id, err)
		}
	}

	cfg := RankConfig{MinimumScore: 0.0, MaxMemories: 10}
	req := RequestScope{}
	q := Query{Text: "widget"}

	first, err := Rank(ctx, sqlDB, q, req, now, cfg)
	if err != nil {
		t.Fatalf("Rank (first): %v", err)
	}
	second, err := Rank(ctx, sqlDB, q, req, now, cfg)
	if err != nil {
		t.Fatalf("Rank (second): %v", err)
	}

	if !reflect.DeepEqual(first, second) {
		t.Fatalf("Rank is not deterministic: first=%+v second=%+v", first, second)
	}
}

func TestRank_CandidateStatusHardExcluded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	// Otherwise-perfect memory: strong lexical match, verified confidence,
	// critical importance, fresh recency, global scope (always matches) —
	// but status is "candidate", which must hard-exclude it via
	// statusScore=0 regardless of every other factor.
	m := rankTestMemory("D001", "widget widget widget widget widget", "verified", "critical", now)
	m.Status = memory.StatusCandidate
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create(D001): %v", err)
	}

	// Use a realistic positive MinimumScore (the plan's own default is
	// 0.55, mom's pre-0.25 default): a composite score of
	// exactly 0 is excluded by "< MinimumScore" for any MinimumScore > 0,
	// which covers every non-degenerate config. A MinimumScore of exactly
	// 0 would technically let a 0 score through (0 is not < 0), so this
	// test deliberately does not use that edge case — the hard-exclusion
	// guarantee mom-bbw.12 relies on is that statusScore forces
	// CompositeScore to the lowest possible value (0), not that Rank's
	// threshold comparison operator is inclusive.
	cfg := RankConfig{MinimumScore: 0.01, MaxMemories: 10}
	req := RequestScope{}

	ranked, err := Rank(ctx, sqlDB, Query{Text: "widget"}, req, now, cfg)
	if err != nil {
		t.Fatalf("Rank: %v", err)
	}

	if len(ranked) != 0 {
		t.Fatalf("Rank: candidate-status memory should be hard-excluded despite perfect other factors, got %d results: %+v", len(ranked), ranked)
	}

	// Directly confirm the mechanism: statusScore is 0 for candidate, so
	// CompositeScore is forced to 0 regardless of every other factor.
	if got := statusScore(memory.StatusCandidate); got != 0.0 {
		t.Fatalf("statusScore(candidate) = %v, want 0.0", got)
	}
}
