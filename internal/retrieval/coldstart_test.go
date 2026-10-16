// coldstart_test.go covers mom-bbw.16 ("Cold-start: weak BM25 IDF on tiny
// corpora sinks LexicalRelevance below default threshold"): on a brand-new
// installation with only its first one or two remembered things, FTS5's
// bm25() IDF component collapses toward zero for a term that appears in
// most/all of the (tiny) corpus, so even an exact, obviously-relevant
// keyword match ended up with a LexicalRelevance near 0 — well below the
// then-default minimum_score (0.55) — and `mom context`/`mom search` returned
// nothing. search.go's relativeBM25 (used in place of normalizeBM25 when
// the total memories_fts row count is below smallCorpusThreshold) fixes
// this by scoring each row relative to the best match in the same query's
// result set rather than against a fixed absolute transform.
//
// This test would fail against the pre-fix normalizeBM25-only formula: a
// single-document corpus's exact match normalizes to a LexicalRelevance on
// the order of 1e-6 there (confirmed via a throwaway experiment against
// this package's own newTestDB/Store.Create/bm25() plumbing), which cannot
// clear a MinimumScore of 0.55 at any realistic combination of the other
// composite factors.
package retrieval

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"mom/internal/memory"
)

// TestRetrieveEligible_ColdStartExactMatchClearsDefaultThreshold is the
// mom-bbw.16 regression test: a tiny (2-memory) corpus, an exact keyword
// match against a MinimumScore of 0.55 (mom's pre-0.25 default, kept
// here as the stricter bar — see legacyMinimumScore in rank_test.go),
// must return a non-empty
// result — not be silently suppressed purely because the corpus is small.
func TestRetrieveEligible_ColdStartExactMatchClearsDefaultThreshold(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	// Mirrors a realistic first-two-remembered-things installation: both
	// automatic-retrieval-eligible (active), scoped to the same project the
	// request will run in, with the confidence/importance labels a
	// deliberate `mom remember --status active --confidence verified
	// --importance high` call would produce (matching the exact repro
	// invocation the bd issue was filed from).
	m1 := rankTestMemory("CS001", "Use Redis for session cache", "verified", "high", now)
	m1.Summary = "Decided to use Redis for session cache due to latency requirements"
	m1.ProjectID = sql.NullString{String: "acme/checkout", Valid: true}
	if err := store.Create(ctx, m1); err != nil {
		t.Fatalf("Create(CS001): %v", err)
	}

	m2 := rankTestMemory("CS002", "Use Postgres for the orders table", "verified", "high", now)
	m2.Summary = "Decided to use Postgres for the orders table for transactional guarantees"
	m2.ProjectID = sql.NullString{String: "acme/checkout", Valid: true}
	if err := store.Create(ctx, m2); err != nil {
		t.Fatalf("Create(CS002): %v", err)
	}

	req := RequestScope{ProjectID: "acme/checkout"}
	cfg := RankConfig{MinimumScore: legacyMinimumScore, MaxMemories: 3}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "redis"}, req, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 1 || ranked[0].Memory.ID != "CS001" {
		t.Fatalf("RetrieveEligible: cold-start exact match for %q should have cleared the default "+
			"minimum_score (%v) in a tiny 2-memory corpus, got %+v", "redis", legacyMinimumScore, ranked)
	}
	if ranked[0].CompositeScore < legacyMinimumScore {
		t.Fatalf("RetrieveEligible: returned result's CompositeScore %v is below MinimumScore %v",
			ranked[0].CompositeScore, legacyMinimumScore)
	}
}

// TestRetrieveEligible_DefaultMetadataMemoryClearsDefaultThreshold is the
// mom-k5c regression test: a memory created the way mom_remember (MCP) or a
// plain `mom remember` actually does it in the common case — no explicit
// confidence, no explicit importance, just status/title/summary — must
// still surface under the default status=latest / automatic-retrieval path
// for an exact keyword match. Before mom-k5c's fix, confidenceDefault(0.6)
// * importanceDefault(0.85) = 0.51 was a hard mathematical ceiling below
// the default MinimumScore (0.55), so this exact scenario (reproduced live
// via mcp_remember + mcp_search) returned zero results under the default
// filter despite `status=all` finding it at score 1.00.
func TestRetrieveEligible_DefaultMetadataMemoryClearsDefaultThreshold(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	// No confidence, no importance — exactly what mom_remember/mom remember
	// produce when the caller doesn't set either.
	m := rankTestMemory("K5C001", "MCP round-trip verification", "", "", now)
	m.Summary = "Verified mom_remember/mom_search MCP tools work end to end"
	m.ProjectID = sql.NullString{String: "sample-org/mom", Valid: true}
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create(K5C001): %v", err)
	}

	req := RequestScope{ProjectID: "sample-org/mom"}
	cfg := RankConfig{MinimumScore: legacyMinimumScore, MaxMemories: 3}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "verification"}, req, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(ranked) != 1 || ranked[0].Memory.ID != "K5C001" {
		t.Fatalf("RetrieveEligible: a default-metadata memory's exact keyword match should "+
			"clear the default MinimumScore (%v), got %+v", legacyMinimumScore, ranked)
	}
	if ranked[0].ConfidenceScore != confidenceDefault || ranked[0].ImportanceScore != importanceDefault {
		t.Fatalf("RetrieveEligible: expected default confidence/importance factors (%v, %v), got (%v, %v)",
			confidenceDefault, importanceDefault, ranked[0].ConfidenceScore, ranked[0].ImportanceScore)
	}
}

// TestRetrieveEligible_ColdStartIrrelevantQueryStillExcluded is the
// invariant that must not regress while fixing cold start: in that same
// tiny corpus, a query sharing no terms at all with anything indexed must
// still come back empty at the default MinimumScore — the fix must not
// turn into a general loosening of relevance filtering. (A zero-token-
// overlap query never even reaches LexicalRelevance scoring — FTS5's MATCH
// clause excludes non-matching rows at the SQL level — so this also proves
// relativeBM25's small-corpus rescale doesn't somehow manufacture a match
// out of nothing.)
func TestRetrieveEligible_ColdStartIrrelevantQueryStillExcluded(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	m1 := rankTestMemory("CS010", "Use Redis for session cache", "verified", "high", now)
	m1.ProjectID = sql.NullString{String: "acme/checkout", Valid: true}
	if err := store.Create(ctx, m1); err != nil {
		t.Fatalf("Create(CS010): %v", err)
	}

	m2 := rankTestMemory("CS011", "Use Postgres for the orders table", "verified", "high", now)
	m2.ProjectID = sql.NullString{String: "acme/checkout", Valid: true}
	if err := store.Create(ctx, m2); err != nil {
		t.Fatalf("Create(CS011): %v", err)
	}

	req := RequestScope{ProjectID: "acme/checkout"}
	cfg := RankConfig{MinimumScore: legacyMinimumScore, MaxMemories: 3}

	ranked, err := RetrieveEligible(ctx, sqlDB, Query{Text: "zzznomatchingtermzzz"}, req, now, cfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: want nil error for a zero-overlap query, got %v", err)
	}
	if len(ranked) != 0 {
		t.Fatalf("RetrieveEligible: a genuinely irrelevant query in a tiny corpus must still be excluded, got %+v", ranked)
	}
}
