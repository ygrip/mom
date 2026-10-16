package retrieval

import (
	"context"
	"testing"
	"time"

	"mom/internal/memory"
)

// TestRetrieveEligibleSnapshot_MatchesGetRevision proves
// RetrieveEligibleSnapshot's returned revision matches
// memory.GetRevision's value at call time, and that the results returned
// alongside it are identical to what plain RetrieveEligible would return.
func TestRetrieveEligibleSnapshot_MatchesGetRevision(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	m := rankTestMemory("D001", "flywheel flywheel flywheel", "verified", "critical", now)
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := memory.BumpRevision(ctx, sqlDB); err != nil {
		t.Fatalf("BumpRevision: %v", err)
	}
	if err := memory.BumpRevision(ctx, sqlDB); err != nil {
		t.Fatalf("BumpRevision: %v", err)
	}

	wantRevision, err := memory.GetRevision(ctx, sqlDB)
	if err != nil {
		t.Fatalf("GetRevision: %v", err)
	}

	results, revision, err := RetrieveEligibleSnapshot(ctx, sqlDB, Query{Text: "flywheel"}, RequestScope{}, now, hardExcludeCfg)
	if err != nil {
		t.Fatalf("RetrieveEligibleSnapshot: %v", err)
	}
	if revision != wantRevision {
		t.Fatalf("RetrieveEligibleSnapshot revision = %d, want %d (GetRevision at call time)", revision, wantRevision)
	}

	plain, err := RetrieveEligible(ctx, sqlDB, Query{Text: "flywheel"}, RequestScope{}, now, hardExcludeCfg)
	if err != nil {
		t.Fatalf("RetrieveEligible: %v", err)
	}
	if len(results) != len(plain) {
		t.Fatalf("RetrieveEligibleSnapshot results len = %d, want %d (same as RetrieveEligible)", len(results), len(plain))
	}
	for i := range results {
		if results[i].Memory.ID != plain[i].Memory.ID {
			t.Fatalf("RetrieveEligibleSnapshot result[%d].ID = %q, want %q", i, results[i].Memory.ID, plain[i].Memory.ID)
		}
	}
}

// TestRetrieveEligibleSnapshot_ConsistentUnderConcurrentBump simulates §52's
// worked example: a concurrent verified-knowledge write (a revision bump)
// happening "between" a snapshot's revision capture and its result use.
// RetrieveEligibleSnapshot reads the revision BEFORE running the retrieval
// query (see snapshot.go's doc comment on why that ordering is the safer of
// the two), so this test proves the pairing stays internally consistent: a
// bump that lands after RetrieveEligibleSnapshot has already captured its
// revision must never retroactively change that captured value, and the
// next call must observe the bumped revision, never a lower one.
func TestRetrieveEligibleSnapshot_ConsistentUnderConcurrentBump(t *testing.T) {
	sqlDB := newTestDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()
	now := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)

	m := rankTestMemory("D001", "gearbox gearbox gearbox", "verified", "critical", now)
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	_, firstRevision, err := RetrieveEligibleSnapshot(ctx, sqlDB, Query{Text: "gearbox"}, RequestScope{}, now, hardExcludeCfg)
	if err != nil {
		t.Fatalf("RetrieveEligibleSnapshot (first): %v", err)
	}
	if firstRevision != 0 {
		t.Fatalf("first snapshot revision = %d, want 0", firstRevision)
	}

	// Simulate a concurrent verified-knowledge write landing "mid-turn",
	// after the first snapshot was already captured.
	if err := memory.BumpRevision(ctx, sqlDB); err != nil {
		t.Fatalf("BumpRevision: %v", err)
	}

	// The already-captured first snapshot's revision must not retroactively
	// change (it's a plain returned int64, not a live view — this asserts
	// the value itself, proving there's nothing to "change").
	if firstRevision != 0 {
		t.Fatalf("first snapshot revision mutated after concurrent bump: got %d, want 0", firstRevision)
	}

	// The next turn's retrieval must see the new revision — never the same
	// or lower.
	_, secondRevision, err := RetrieveEligibleSnapshot(ctx, sqlDB, Query{Text: "gearbox"}, RequestScope{}, now, hardExcludeCfg)
	if err != nil {
		t.Fatalf("RetrieveEligibleSnapshot (second): %v", err)
	}
	if secondRevision != 1 {
		t.Fatalf("second snapshot revision = %d, want 1", secondRevision)
	}
	if secondRevision < firstRevision {
		t.Fatalf("revision decreased: first=%d second=%d", firstRevision, secondRevision)
	}
}
