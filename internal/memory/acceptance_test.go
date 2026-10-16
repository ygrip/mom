// acceptance_test.go covers bd issue mom-5we.4 ("Tests: lifecycle"), the
// dedicated QA/acceptance pass over MOM_IMPLEMENTATION_PLAN_v2.md §38.4
// (Core Test Plan -> Lifecycle) and §53 (Parallel-Agent Conflict Handling).
//
// §38.4 lists six invariants:
//
//  1. candidate not auto-injected
//  2. verified/active auto-injected
//  3. superseded excluded
//  4. history returns the superseded chain
//  5. invalidated memory excluded
//  6. disputed excluded (folded in from §53's "disputed knowledge is
//     excluded from normal automatic retrieval")
//
// Invariants 1, 2, and 4 are already fully proven by existing tests:
//   - TestAutomaticRetrievalEligible (lifecycle_test.go) asserts
//     AutomaticRetrievalEligible() explicitly for all seven Status values,
//     including candidate=false and verified/active=true.
//   - TestHistory_ResolvesFullChainFromEitherEnd (supersede_test.go) proves
//     History returns the full three-link chain from the head, the root,
//     and the middle link.
//
// Invariant 3 (superseded) has an existing test
// (TestList_FiltersOutSupersededHistory), but it only proves the List
// Status-filter mechanism excludes superseded links — a different
// mechanism from the AutomaticRetrievalEligible() gate that real retrieval
// logic will actually use. Invariants 5 (invalidated) and 6 (disputed) have
// pure-function coverage in TestAutomaticRetrievalEligible but no test that
// transitions a genuinely persisted memory through the real Store and
// confirms it is excluded end-to-end.
//
// The three tests below close those gaps: each persists real memories via
// Store, drives them through the real Supersede/TransitionStatus API (never
// hand-setting Status), then simulates the retrieval-eligibility gate the
// way real retrieval logic will (List everything, keep only rows where
// AutomaticRetrievalEligible() is true), and asserts on the result.
package memory

import (
	"context"
	"testing"
)

// eligibleIDs runs filter through List and returns the IDs of the results
// whose Status.AutomaticRetrievalEligible() is true — a stand-in for the
// automatic-retrieval query that mom-bbw.12 will build on top of this gate.
func eligibleIDs(t *testing.T, s *Store, filter Filter) []string {
	t.Helper()
	all, err := s.List(context.Background(), filter)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var ids []string
	for _, m := range all {
		if m.Status.AutomaticRetrievalEligible() {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// TestAcceptance_SupersededExcludedFromAutomaticRetrieval proves the
// AutomaticRetrievalEligible() gate — not just a caller-supplied List
// status filter — excludes every superseded link of a real chain built via
// Store.Supersede, leaving only the active head eligible.
func TestAcceptance_SupersededExcludedFromAutomaticRetrieval(t *testing.T) {
	s := buildChain(t) // real Supersede calls: D001 -> D018 -> D041

	for _, id := range []string{"D001", "D018"} {
		m, err := s.Get(context.Background(), id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if m.Status != StatusSuperseded {
			t.Fatalf("%s status = %q, want %q (Supersede should have set this)", id, m.Status, StatusSuperseded)
		}
		if m.Status.AutomaticRetrievalEligible() {
			t.Errorf("%s (superseded via real Supersede) is AutomaticRetrievalEligible, want false", id)
		}
	}

	got := eligibleIDs(t, s, Filter{})
	if len(got) != 1 || got[0] != "D041" {
		t.Errorf("eligible IDs after chain = %v, want [D041]", got)
	}
}

// TestAcceptance_InvalidatedExcludedFromAutomaticRetrieval proves a real
// memory transitioned to invalidated via Store.TransitionStatus is excluded
// by the AutomaticRetrievalEligible() gate, while an untouched active
// memory in the same store remains eligible.
func TestAcceptance_InvalidatedExcludedFromAutomaticRetrieval(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, chainMemory("INV1", StatusActive)); err != nil {
		t.Fatalf("Create INV1: %v", err)
	}
	if err := s.Create(ctx, chainMemory("KEEP1", StatusActive)); err != nil {
		t.Fatalf("Create KEEP1: %v", err)
	}

	if err := s.TransitionStatus(ctx, "INV1", StatusInvalidated); err != nil {
		t.Fatalf("TransitionStatus(active->invalidated): %v", err)
	}

	m, err := s.Get(ctx, "INV1")
	if err != nil {
		t.Fatalf("Get INV1: %v", err)
	}
	if m.Status != StatusInvalidated {
		t.Fatalf("INV1 status = %q, want %q", m.Status, StatusInvalidated)
	}
	if m.Status.AutomaticRetrievalEligible() {
		t.Errorf("INV1 (invalidated via real TransitionStatus) is AutomaticRetrievalEligible, want false")
	}

	got := eligibleIDs(t, s, Filter{})
	if len(got) != 1 || got[0] != "KEEP1" {
		t.Errorf("eligible IDs = %v, want [KEEP1] (INV1 must be excluded, KEEP1 must remain)", got)
	}
}

// TestAcceptance_DisputedExcludedFromAutomaticRetrieval simulates §53's
// parallel-agent conflict example: candidate A and candidate B disagree, so
// both are marked disputed via real Store.TransitionStatus. It proves both
// are excluded by the AutomaticRetrievalEligible() gate, and that a
// concurrently active, unrelated memory is unaffected.
func TestAcceptance_DisputedExcludedFromAutomaticRetrieval(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, chainMemory("CANDA", StatusCandidate)); err != nil {
		t.Fatalf("Create CANDA: %v", err)
	}
	if err := s.Create(ctx, chainMemory("CANDB", StatusCandidate)); err != nil {
		t.Fatalf("Create CANDB: %v", err)
	}
	if err := s.Create(ctx, chainMemory("UNREL1", StatusActive)); err != nil {
		t.Fatalf("Create UNREL1: %v", err)
	}

	// §53: "Mom must detect plausible conflict and mark both as
	// non-authoritative until resolved" -> candidate -> disputed.
	for _, id := range []string{"CANDA", "CANDB"} {
		if err := s.TransitionStatus(ctx, id, StatusDisputed); err != nil {
			t.Fatalf("TransitionStatus(%s, candidate->disputed): %v", id, err)
		}
	}

	for _, id := range []string{"CANDA", "CANDB"} {
		m, err := s.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if m.Status != StatusDisputed {
			t.Fatalf("%s status = %q, want %q", id, m.Status, StatusDisputed)
		}
		if m.Status.AutomaticRetrievalEligible() {
			t.Errorf("%s (disputed via real TransitionStatus) is AutomaticRetrievalEligible, want false", id)
		}
	}

	got := eligibleIDs(t, s, Filter{})
	if len(got) != 1 || got[0] != "UNREL1" {
		t.Errorf("eligible IDs = %v, want [UNREL1] (both disputed candidates must be excluded)", got)
	}
}
