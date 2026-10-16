package memory

import (
	"context"
	"errors"
	"testing"
)

// chainMemory builds a minimal, valid memory for chain-construction tests
// (History/Supersede don't exercise tags/evidence/optional fields, so
// fullMemory's extra fields would only add noise here).
func chainMemory(id string, status Status) *Memory {
	return &Memory{
		ID:      id,
		Type:    TypeDecision,
		Status:  status,
		Title:   "title " + id,
		Summary: "summary " + id,
	}
}

// buildChain creates D001 (active), then supersedes it with D018, then
// supersedes D018 with D041, leaving D041 as the active head. It returns
// the store so callers can make further assertions.
func buildChain(t *testing.T) *Store {
	t.Helper()
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, chainMemory("D001", StatusActive)); err != nil {
		t.Fatalf("Create D001: %v", err)
	}
	if _, err := s.Supersede(ctx, "D001", chainMemory("D018", StatusActive)); err != nil {
		t.Fatalf("Supersede D001 -> D018: %v", err)
	}
	if _, err := s.Supersede(ctx, "D018", chainMemory("D041", StatusActive)); err != nil {
		t.Fatalf("Supersede D018 -> D041: %v", err)
	}
	return s
}

func assertChainOrder(t *testing.T, chain []*Memory, wantIDs ...string) {
	t.Helper()
	if len(chain) != len(wantIDs) {
		t.Fatalf("chain length = %d, want %d (chain=%v)", len(chain), len(wantIDs), idsOf(chain))
	}
	for i, want := range wantIDs {
		if chain[i].ID != want {
			t.Errorf("chain[%d].ID = %q, want %q (full chain=%v)", i, chain[i].ID, want, idsOf(chain))
		}
	}
}

func idsOf(chain []*Memory) []string {
	ids := make([]string, len(chain))
	for i, m := range chain {
		ids[i] = m.ID
	}
	return ids
}

// TestSupersede_BuildsChain checks the basic mechanics: after
// D001 -> D018 -> D041, D041 is active and points back at D018, and D001
// and D018 are both superseded.
func TestSupersede_BuildsChain(t *testing.T) {
	s := buildChain(t)
	ctx := context.Background()

	d041, err := s.Get(ctx, "D041")
	if err != nil {
		t.Fatalf("Get D041: %v", err)
	}
	if d041.Status != StatusActive {
		t.Errorf("D041 status = %q, want %q", d041.Status, StatusActive)
	}
	if !d041.SupersedesID.Valid || d041.SupersedesID.String != "D018" {
		t.Errorf("D041.SupersedesID = %+v, want D018", d041.SupersedesID)
	}

	for _, id := range []string{"D001", "D018"} {
		m, err := s.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if m.Status != StatusSuperseded {
			t.Errorf("%s status = %q, want %q", id, m.Status, StatusSuperseded)
		}
	}
}

// TestHistory_ResolvesFullChainFromEitherEnd is the acceptance-criteria
// test: History from the newest link returns all three in order, and so
// does History from the oldest link — proving it walks both directions
// regardless of which id the caller passes in.
func TestHistory_ResolvesFullChainFromEitherEnd(t *testing.T) {
	s := buildChain(t)
	ctx := context.Background()

	fromHead, err := s.History(ctx, "D041")
	if err != nil {
		t.Fatalf("History(D041): %v", err)
	}
	assertChainOrder(t, fromHead, "D001", "D018", "D041")

	fromRoot, err := s.History(ctx, "D001")
	if err != nil {
		t.Fatalf("History(D001): %v", err)
	}
	assertChainOrder(t, fromRoot, "D001", "D018", "D041")

	fromMiddle, err := s.History(ctx, "D018")
	if err != nil {
		t.Fatalf("History(D018): %v", err)
	}
	assertChainOrder(t, fromMiddle, "D001", "D018", "D041")
}

func TestActiveHead_ReturnsNewestLink(t *testing.T) {
	s := buildChain(t)
	ctx := context.Background()

	for _, id := range []string{"D001", "D018", "D041"} {
		head, err := s.ActiveHead(ctx, id)
		if err != nil {
			t.Fatalf("ActiveHead(%s): %v", id, err)
		}
		if head.ID != "D041" {
			t.Errorf("ActiveHead(%s) = %q, want D041", id, head.ID)
		}
	}
}

// TestList_FiltersOutSupersededHistory confirms that filtering List by
// Status: active naturally excludes the superseded links of a chain,
// leaving only the head — the existing AutomaticRetrievalEligible/List
// exclusion logic needs no changes for this.
func TestList_FiltersOutSupersededHistory(t *testing.T) {
	s := buildChain(t)
	ctx := context.Background()

	active := StatusActive
	results, err := s.List(ctx, Filter{Status: &active})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	assertChainOrder(t, results, "D041")
}

// TestSupersede_RejectsNonActiveOld covers both a candidate (never active)
// and an already-superseded old memory, asserting the new row is never
// created and the old row is left untouched in either case.
func TestSupersede_RejectsNonActiveOld(t *testing.T) {
	ctx := context.Background()

	t.Run("candidate", func(t *testing.T) {
		s := newTestStore(t)
		if err := s.Create(ctx, chainMemory("C001", StatusCandidate)); err != nil {
			t.Fatalf("Create C001: %v", err)
		}

		if _, err := s.Supersede(ctx, "C001", chainMemory("C002", StatusActive)); err == nil {
			t.Fatal("Supersede on candidate old memory: want error, got nil")
		}

		if _, err := s.Get(ctx, "C002"); !isNotFound(err) {
			t.Errorf("Get C002 after rejected Supersede: want ErrNotFound, got %v", err)
		}
		old, err := s.Get(ctx, "C001")
		if err != nil {
			t.Fatalf("Get C001: %v", err)
		}
		if old.Status != StatusCandidate {
			t.Errorf("C001 status = %q, want unchanged %q", old.Status, StatusCandidate)
		}
	})

	t.Run("already superseded", func(t *testing.T) {
		s := buildChain(t) // D001 is already superseded

		if _, err := s.Supersede(ctx, "D001", chainMemory("D999", StatusActive)); err == nil {
			t.Fatal("Supersede on already-superseded old memory: want error, got nil")
		}

		if _, err := s.Get(ctx, "D999"); !isNotFound(err) {
			t.Errorf("Get D999 after rejected Supersede: want ErrNotFound, got %v", err)
		}
		old, err := s.Get(ctx, "D001")
		if err != nil {
			t.Fatalf("Get D001: %v", err)
		}
		if old.Status != StatusSuperseded {
			t.Errorf("D001 status = %q, want unchanged %q", old.Status, StatusSuperseded)
		}
	})
}

func isNotFound(err error) bool {
	return err != nil && errors.Is(err, ErrNotFound)
}

// TestHistory_RejectsCycle manually constructs a corrupted two-node cycle
// (bypassing Supersede, which cannot produce one) and asserts History
// returns an error instead of looping forever.
func TestHistory_RejectsCycle(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// Insert both memories first with no supersedes_id (the column
	// references memories(id), so neither row can point at the other
	// until both exist), then wire the cycle up with direct UPDATEs.
	if err := s.Create(ctx, chainMemory("X001", StatusActive)); err != nil {
		t.Fatalf("Create X001: %v", err)
	}
	if err := s.Create(ctx, chainMemory("X002", StatusSuperseded)); err != nil {
		t.Fatalf("Create X002: %v", err)
	}

	if _, err := s.db.ExecContext(ctx,
		`UPDATE memories SET supersedes_id = 'X002' WHERE id = 'X001'`,
	); err != nil {
		t.Fatalf("wire X001 -> X002: %v", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE memories SET supersedes_id = 'X001' WHERE id = 'X002'`,
	); err != nil {
		t.Fatalf("wire X002 -> X001: %v", err)
	}

	if _, err := s.History(ctx, "X001"); err == nil {
		t.Fatal("History on cyclic chain: want error, got nil")
	}
}
