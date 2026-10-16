// threshold_regression_test.go pins the two retrieval outcomes that the
// pre-0.25 MinimumScore made unreachable, both of which were filed as bugs
// against live usage rather than found by reading the code:
//
//   - A global-scope memory could never surface through automatic context
//     no matter how well it matched, because scope 0.68 caps the composite
//     below what a 0.55 bar accepts for any realistic lexical relevance.
//   - The wider symptom that made mom feel broken: 67.4% of live context
//     requests returned nothing at all, because a product of six factors
//     against a 0.55 bar rejects ordinary project-scoped matches.
//
// Both assert reachability, not a specific score, so they stay meaningful
// if the composite's factors are retuned later.
package retrieval

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"mom/internal/memory"
)

// TestRetrieveEligible_GlobalScopeMemoryIsReachable pins the first of
// those. A global-scope memory (no project, organization,
// component or workstream) with a strong lexical match must be able to
// reach automatic context. Under the old default it could not: global
// scope scores 0.68 and importance tops out at 1.15, so the composite
// ceiling is 0.782, requiring a normalized bm25 above 0.703 — which real
// queries do not produce.
func TestRetrieveEligible_GlobalScopeMemoryIsReachable(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 9, 7, 0, 0, 0, 0, time.UTC)

	// Deliberately global: every scope column left unset.
	m := rankTestMemory("L001", "Round trip verification before merge", "", "", now)
	m.Summary = "Always verify a round trip against the real socket before merging transport changes."
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create(L001): %v", err)
	}

	// A request scoped to some project, as every real request is — the
	// global memory has to survive the scope discount, not dodge it.
	req := RequestScope{ProjectID: "acme/checkout"}
	cfg := RankConfig{MinimumScore: currentMinimumScore, MaxMemories: 5}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "round trip verification"}, req, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 1 || ranked[0].Memory.ID != "L001" {
		t.Fatalf("a strongly-matching global-scope memory did not surface: got %+v", ranked)
	}
	if got := ranked[0].ScopeScore; got != scoreGlobal {
		t.Errorf("ScopeScore = %v, want the global tier %v — the discount should still apply, "+
			"the memory should just no longer be unreachable because of it", got, scoreGlobal)
	}
}

// TestRetrieveEligible_OrdinaryProjectMatchIsNotSuppressed covers the
// common case behind the 67.4% zero-result rate: a project-scoped memory
// with no confidence or importance labels — the shape mom_remember
// produces when an agent fills in only the required fields — matching an
// ordinary multi-word prompt. Nothing about this is exotic, and it must
// not come back empty.
func TestRetrieveEligible_OrdinaryProjectMatchIsNotSuppressed(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 9, 7, 0, 0, 0, 0, time.UTC)

	m := rankTestMemory("D001", "Retry webhooks with exponential backoff", "", "", now)
	m.Summary = "Webhook delivery retries use exponential backoff, capped at five attempts."
	m.ProjectID = sql.NullString{String: "acme/checkout", Valid: true}
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create(D001): %v", err)
	}

	// Filler so the corpus is not small enough to take relativeBM25's
	// cold-start path, which would make this pass for the wrong reason.
	for i := 0; i < 12; i++ {
		f := rankTestMemory("F"+string(rune('A'+i)), "Unrelated note about deployment topology", "", "", now)
		f.ProjectID = sql.NullString{String: "acme/checkout", Valid: true}
		if err := store.Create(ctx, f); err != nil {
			t.Fatalf("Create filler %d: %v", i, err)
		}
	}

	req := RequestScope{ProjectID: "acme/checkout"}
	cfg := RankConfig{MinimumScore: currentMinimumScore, MaxMemories: 5}

	ranked, err := RetrieveEligible(ctx, sqlDB,
		Query{Text: "how should webhook retries be handled"}, req, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) == 0 {
		t.Fatal("an ordinary project-scoped match returned zero results — the symptom the " +
			"threshold change was meant to fix")
	}
	if ranked[0].Memory.ID != "D001" {
		t.Errorf("top result = %q, want D001 ranked first", ranked[0].Memory.ID)
	}
}
