package memory

import (
	"context"
	"sync"
	"testing"
)

// TestGetRevision_StartsAtZero proves a freshly migrated db's knowledge
// revision starts at 0 (0007_knowledge_revision.sql's seed row).
func TestGetRevision_StartsAtZero(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	rev, err := GetRevision(ctx, s.db)
	if err != nil {
		t.Fatalf("GetRevision: %v", err)
	}
	if rev != 0 {
		t.Fatalf("GetRevision on a fresh db = %d, want 0", rev)
	}
}

// TestCreate_CandidateDoesNotBumpRevision proves plain Create of a new
// candidate memory does not bump the revision: a candidate is not yet
// verified knowledge, and is not eligible for automatic retrieval, so
// nothing an automatic retrieval would observe has changed.
func TestCreate_CandidateDoesNotBumpRevision(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := chainMemory("D001", StatusCandidate)
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	rev, err := GetRevision(ctx, s.db)
	if err != nil {
		t.Fatalf("GetRevision: %v", err)
	}
	if rev != 0 {
		t.Fatalf("GetRevision after Create(candidate) = %d, want 0 (unchanged)", rev)
	}
}

// TestTransitionStatus_ToVerifiedOrActiveBumpsRevision proves
// TransitionStatus bumps the revision exactly once per legal transition
// into verified or active, and does not bump on a transition into a
// non-eligible status.
func TestTransitionStatus_ToVerifiedOrActiveBumpsRevision(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, chainMemory("D001", StatusCandidate)); err != nil {
		t.Fatalf("Create: %v", err)
	}

	// candidate -> verified: eligible, should bump.
	if err := s.TransitionStatus(ctx, "D001", StatusVerified); err != nil {
		t.Fatalf("TransitionStatus(verified): %v", err)
	}
	assertRevision(t, ctx, s, 1)

	// verified -> active: eligible, should bump again.
	if err := s.TransitionStatus(ctx, "D001", StatusActive); err != nil {
		t.Fatalf("TransitionStatus(active): %v", err)
	}
	assertRevision(t, ctx, s, 2)

	// active -> deprecated: not verified/active, should NOT bump.
	if err := s.TransitionStatus(ctx, "D001", StatusDeprecated); err != nil {
		t.Fatalf("TransitionStatus(deprecated): %v", err)
	}
	assertRevision(t, ctx, s, 2)
}

// TestUpdate_VerifiedStatusBumpsRevision proves Update bumps the revision
// when the memory's post-update status is verified or active, and does not
// bump when it's a still-candidate memory being edited.
func TestUpdate_VerifiedStatusBumpsRevision(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	candidate := chainMemory("D001", StatusCandidate)
	if err := s.Create(ctx, candidate); err != nil {
		t.Fatalf("Create: %v", err)
	}
	candidate.Title = "edited candidate title"
	if err := s.Update(ctx, candidate); err != nil {
		t.Fatalf("Update(candidate): %v", err)
	}
	assertRevision(t, ctx, s, 0)

	verified := chainMemory("D002", StatusVerified)
	if err := s.Create(ctx, verified); err != nil {
		t.Fatalf("Create: %v", err)
	}
	verified.Title = "edited verified title"
	if err := s.Update(ctx, verified); err != nil {
		t.Fatalf("Update(verified): %v", err)
	}
	assertRevision(t, ctx, s, 1)
}

// TestSupersede_BumpsRevision proves Supersede always bumps the revision,
// since it is only ever called on a currently-active memory and always
// changes what is currently active.
func TestSupersede_BumpsRevision(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, chainMemory("D001", StatusActive)); err != nil {
		t.Fatalf("Create: %v", err)
	}
	assertRevision(t, ctx, s, 0)

	if _, err := s.Supersede(ctx, "D001", chainMemory("D002", StatusActive)); err != nil {
		t.Fatalf("Supersede: %v", err)
	}
	assertRevision(t, ctx, s, 1)
}

// TestBumpRevision_ConcurrentIncrementsAreNotLost proves the UPDATE-based
// increment (revision = revision + 1 WHERE id = 1) does not lose writes
// under concurrency: many goroutines each bump the revision exactly once,
// and the final value must equal the number of bumps, relying on SQLite's
// writer serialization plus internal/db.Open's busy_timeout to make
// concurrent callers wait rather than race.
func TestBumpRevision_ConcurrentIncrementsAreNotLost(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	const n = 25
	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := BumpRevision(ctx, s.db); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("BumpRevision: %v", err)
	}

	assertRevision(t, ctx, s, n)
}

// assertRevision is a small helper asserting GetRevision(ctx, s.db) equals
// want, used throughout this file to keep each test's assertions terse.
func assertRevision(t *testing.T, ctx context.Context, s *Store, want int64) {
	t.Helper()
	got, err := GetRevision(ctx, s.db)
	if err != nil {
		t.Fatalf("GetRevision: %v", err)
	}
	if got != want {
		t.Fatalf("GetRevision = %d, want %d", got, want)
	}
}
