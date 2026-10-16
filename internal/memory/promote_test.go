package memory

import (
	"context"
	"testing"
)

// TestPromoteWithEvidence_CandidateBecomesVerifiedWithQueryableEvidence
// proves the shared mechanism behind §21.1/§21.3/§21.4/§21.5: a candidate
// gains the given evidence and transitions to verified in one call, and
// both are visible via a subsequent Get.
func TestPromoteWithEvidence_CandidateBecomesVerifiedWithQueryableEvidence(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D400")
	m.Status = StatusCandidate
	m.Evidence = nil
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := s.PromoteWithEvidence(ctx, "D400", "explicit user instruction: remember this"); err != nil {
		t.Fatalf("PromoteWithEvidence: %v", err)
	}

	after, err := s.Get(ctx, "D400")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if after.Status != StatusVerified {
		t.Errorf("Status = %q, want %q", after.Status, StatusVerified)
	}
	if len(after.Evidence) != 1 || after.Evidence[0] != "explicit user instruction: remember this" {
		t.Errorf("Evidence = %+v, want the promotion evidence attached and queryable", after.Evidence)
	}
}

// TestPromoteWithEvidence_IllegalTransition_LeavesEvidenceButNoPromotion
// proves that when the underlying transition is illegal (e.g. the memory
// isn't currently a candidate), the evidence is still attached — attaching
// evidence never forces a transition outside the lifecycle graph — but the
// status is left unchanged.
func TestPromoteWithEvidence_IllegalTransition_LeavesEvidenceButNoPromotion(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D401")
	m.Status = StatusSuperseded // terminal: no outgoing edges, including to verified
	m.Evidence = nil
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := s.PromoteWithEvidence(ctx, "D401", "some evidence"); err == nil {
		t.Fatal("expected PromoteWithEvidence to fail for an illegal transition")
	}

	after, err := s.Get(ctx, "D401")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if after.Status != StatusSuperseded {
		t.Errorf("Status = %q, want unchanged %q", after.Status, StatusSuperseded)
	}
	if len(after.Evidence) != 1 || after.Evidence[0] != "some evidence" {
		t.Errorf("Evidence = %+v, want the evidence attached despite the failed transition", after.Evidence)
	}
}

// TestAddEvidence_AppendsWithoutChangingStatus proves AddEvidence alone —
// with no promotion — never changes status, so "a candidate with no
// qualifying evidence stays a candidate" holds even when evidence has been
// added but PromoteWithEvidence was never called.
func TestAddEvidence_AppendsWithoutChangingStatus(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D402")
	m.Status = StatusCandidate
	m.Evidence = nil
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := s.AddEvidence(ctx, "D402", "one independent observation"); err != nil {
		t.Fatalf("AddEvidence: %v", err)
	}

	after, err := s.Get(ctx, "D402")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if after.Status != StatusCandidate {
		t.Errorf("Status = %q, want unchanged %q", after.Status, StatusCandidate)
	}
	if len(after.Evidence) != 1 || after.Evidence[0] != "one independent observation" {
		t.Errorf("Evidence = %+v, want the appended evidence", after.Evidence)
	}
}
