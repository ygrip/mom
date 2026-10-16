// acceptance_retrieval_test.go covers mom-5we.3 ("Tests: retrieval",
// MOM_IMPLEMENTATION_PLAN_v2.md §38.3). §38.3 lists six invariants to
// verify: FTS ranking, minimum threshold, max result limit, hard token
// budget, zero-result behavior, and summary-only automatic output.
//
// Every one of those six is already exercised by search_test.go, rank_test.go
// and exclude_test.go/render_test.go at the level of the individual function
// under test (Search, Rank, RetrieveEligible, Render respectively). What was
// missing is proof that the pieces compose correctly when chained the way a
// real caller (cmd/mom/context.go) actually uses them: Store.Create -> a real
// migrated sqlite db -> RetrieveEligible -> Render. This file adds exactly
// that end-to-end chain for the four invariants where only isolated coverage
// existed (full-pipeline ordering, hard token budget, zero-result-to-empty-
// string, and — most importantly — body text never surviving the trip from a
// real DB row into the final rendered string). It deliberately does not
// duplicate the isolated-unit coverage of minimum-threshold and max-result-
// limit, which rank_test.go/exclude_test.go already prove adequately.
package retrieval

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"mom/internal/memory"
)

// TestAcceptance_RetrieveEligible_OrdersMostRelevantFirst closes the gap
// noted in search_test.go/rank_test.go: FTS/composite ranking order is
// proven at the Search level (TestSearch_RanksMoreRelevantMemoryFirst) and at
// the Rank level (TestRank_ThresholdCapAndOrdering, though there mainly via a
// tie-break of identical inputs), but never through RetrieveEligible — the
// actual entry point real callers use. Two memories with genuinely different
// composite scores (lexical repetition, confidence, and importance all
// differ) must come back from RetrieveEligible most-relevant-first.
func TestAcceptance_RetrieveEligible_OrdersMostRelevantFirst(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	strong := rankTestMemory("R001", "beacon beacon beacon beacon beacon", "verified", "critical", now)
	if err := store.Create(ctx, strong); err != nil {
		t.Fatalf("Create(R001): %v", err)
	}

	weaker := rankTestMemory("R002", "beacon mentioned once here", "low", "low", now)
	if err := store.Create(ctx, weaker); err != nil {
		t.Fatalf("Create(R002): %v", err)
	}

	req := RequestScope{}
	cfg := RankConfig{MinimumScore: 0, MaxMemories: 10}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "beacon"}, req, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 2 {
		t.Fatalf("RetrieveEligible: want 2 results, got %d: %+v", len(ranked), ranked)
	}
	if ranked[0].Memory.ID != "R001" || ranked[1].Memory.ID != "R002" {
		t.Fatalf("RetrieveEligible: want order [R001, R002] (most relevant first), got [%s, %s]",
			ranked[0].Memory.ID, ranked[1].Memory.ID)
	}
	if ranked[0].CompositeScore <= ranked[1].CompositeScore {
		t.Fatalf("RetrieveEligible: expected strictly descending composite scores, got %v then %v",
			ranked[0].CompositeScore, ranked[1].CompositeScore)
	}
}

// TestAcceptance_FullPipeline_HardTokenBudgetRespected chains RetrieveEligible
// straight into Render with enough real, DB-backed memories that they
// collectively exceed a small hard token budget, proving the two stages
// compose correctly under the real usage pattern (cmd/mom/context.go) rather
// than only being tested against hand-built RankedResult slices in isolation
// (render_test.go's TestRender_TruncatesByDroppingWholeTrailingEntries).
func TestAcceptance_FullPipeline_HardTokenBudgetRespected(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	const n = 20
	for i := 0; i < n; i++ {
		id := "T" + strconv.Itoa(i)
		m := rankTestMemory(id, "gremlin gremlin gremlin", "verified", "critical", now)
		m.Summary = "A reasonably descriptive summary of gremlin memory number " + strconv.Itoa(i) +
			" with enough real words to cost a nontrivial number of tokens."
		if err := store.Create(ctx, m); err != nil {
			t.Fatalf("Create(%s): %v", id, err)
		}
	}

	// MaxMemories deliberately does not itself constrain the set below the
	// hard budget, so Render's own truncation is what's under test here.
	cfg := RankConfig{MinimumScore: 0, MaxMemories: n}
	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "gremlin"}, RequestScope{}, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != n {
		t.Fatalf("RetrieveEligible: want all %d memories eligible, got %d", n, len(ranked))
	}

	const hardMax = 100
	got := Render(ranked, 50, hardMax)

	if got == "" {
		t.Fatalf("Render: expected some entries to survive the hard budget, got empty string")
	}
	if tok := estimateTokens(got); tok > hardMax {
		t.Fatalf("Render: full pipeline output estimated at %d tokens, want <= hardMax %d", tok, hardMax)
	}

	// The hard budget must actually have done work: not all n entries can
	// have survived at this small a hardMax given each entry's size.
	survived := 0
	for _, rr := range ranked {
		if strings.Contains(got, renderEntry(rr)) {
			survived++
		}
	}
	if survived == 0 || survived >= n {
		t.Fatalf("Render: expected truncation to drop some but not all entries, %d of %d survived", survived, n)
	}
}

// TestAcceptance_FullPipeline_ZeroResultsChainToEmptyString chains
// RetrieveEligible's "no error, empty non-nil slice" zero-result contract
// (exclude_test.go's TestRetrieveEligible_ZeroResultsIsSuccessNotError)
// directly into Render's own empty-slice handling
// (render_test.go's TestRender_ZeroResultsIsEmptyString), proving the whole
// pipeline — not just each half in isolation — degrades to exactly "" for an
// unrelated query, never an error and never filler.
func TestAcceptance_FullPipeline_ZeroResultsChainToEmptyString(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	m := rankTestMemory("Z001", "completely unrelated subject matter", "verified", "critical", now)
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "zzznomatchzzz"}, RequestScope{}, now,
		RankConfig{MinimumScore: legacyMinimumScore, MaxMemories: 3})
	if err != nil {
		t.Fatalf("RetrieveEligible: want nil error for zero-result query, got %v", err)
	}

	got := Render(ranked, 200, 500)
	if got != "" {
		t.Fatalf("Render(RetrieveEligible(unrelated query)) = %q, want exactly empty string", got)
	}
}

// TestAcceptance_FullPipeline_BodyNeverAppearsInOutput is the definitive,
// end-to-end proof for this task's explicit acceptance criterion ("including
// that body text never appears in automatic output"): a real memory is
// created via Store.Create with a distinctive Body string that appears
// nowhere in its Title or Summary, round-tripped through a real migrated
// sqlite db, run through RetrieveEligible, and rendered via Render. The
// existing render_test.go coverage (TestRender_FormatsIDTitleSummaryNeverBody)
// proves this against a hand-built RankedResult; this test proves the same
// property holds when Body is populated by a genuine DB round trip rather
// than a struct literal.
func TestAcceptance_FullPipeline_BodyNeverAppearsInOutput(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	const secretMarker = "FROBNICATE-SECRET-MARKER-88421-DO-NOT-LEAK"

	m := rankTestMemory("B001", "narwhal deployment strategy", "verified", "critical", now)
	m.Title = "Narwhal deployment strategy"
	m.Summary = "Use blue-green rollout for the narwhal service."
	// Deliberately does NOT contain "narwhal" or any other query/title/summary
	// term, and is not reused anywhere else in this test's assertions except
	// the negative check below.
	m.Body.String = secretMarker + " contains internal rationale never meant for automatic surfacing"
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create(B001): %v", err)
	}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "narwhal"}, RequestScope{}, now,
		RankConfig{MinimumScore: 0, MaxMemories: 10})
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 1 || ranked[0].Memory.ID != "B001" {
		t.Fatalf("RetrieveEligible: want exactly [B001], got %+v", ranked)
	}
	// Sanity: confirm this is a genuine DB round trip with Body actually
	// populated (not a zero-value that would trivially pass the check below).
	if !strings.Contains(ranked[0].Memory.Body.String, secretMarker) {
		t.Fatalf("test setup invalid: expected round-tripped memory to carry the secret marker in Body, got %+v", ranked[0].Memory.Body)
	}

	got := Render(ranked, 200, 500)

	if strings.Contains(got, secretMarker) {
		t.Fatalf("Render: full pipeline output leaked Body text from a real DB row: %q", got)
	}
	if !strings.Contains(got, m.Title) || !strings.Contains(got, m.Summary) {
		t.Fatalf("Render: expected Title and Summary to appear in output, got %q", got)
	}
}
