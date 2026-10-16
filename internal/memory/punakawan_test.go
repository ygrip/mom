package memory

import (
	"context"
	"testing"
)

// TestMomReference_FormatsAndRepeats proves §57's own example format
// ("mom://decision/D041") and that the formatting is pure/stable: calling
// it twice for the same memory produces the same string.
func TestMomReference_FormatsAndRepeats(t *testing.T) {
	want := "mom://decision/D041"
	if got := MomReference(TypeDecision, "D041"); got != want {
		t.Fatalf("MomReference = %q, want %q", got, want)
	}
	if got := MomReference(TypeDecision, "D041"); got != want {
		t.Fatalf("MomReference (second call) = %q, want %q (must be stable)", got, want)
	}
}

// TestPromoteFromDelivery_PromotesCandidateToActiveWithQueryableEvidence
// proves §57's "a successful Punakawan lifecycle provides high-quality
// evidence to Mom" / "Mom candidate may be promoted": an accepted delivery
// reference promotes a linked candidate all the way to active, and the
// opaque delivery reference is the only thing recorded — no expanded
// Punakawan payload.
func TestPromoteFromDelivery_PromotesCandidateToActiveWithQueryableEvidence(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D420")
	m.Status = StatusCandidate
	m.Evidence = nil
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := s.PromoteFromDelivery(ctx, "D420", "DELIVERY-44"); err != nil {
		t.Fatalf("PromoteFromDelivery: %v", err)
	}

	after, err := s.Get(ctx, "D420")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if after.Status != StatusActive {
		t.Errorf("Status = %q, want %q", after.Status, StatusActive)
	}
	if len(after.Evidence) != 1 {
		t.Fatalf("Evidence = %v, want exactly 1 entry", after.Evidence)
	}
	const want = "accepted Punakawan delivery: DELIVERY-44"
	if after.Evidence[0] != want {
		t.Errorf("Evidence[0] = %q, want %q", after.Evidence[0], want)
	}
}

// TestPromoteFromDelivery_RejectsEmptyReference proves an empty delivery
// reference is rejected rather than silently promoting the candidate.
func TestPromoteFromDelivery_RejectsEmptyReference(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D421")
	m.Status = StatusCandidate
	m.Evidence = nil
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := s.PromoteFromDelivery(ctx, "D421", "   "); err == nil {
		t.Fatal("expected PromoteFromDelivery to reject an empty/whitespace delivery reference")
	}

	after, err := s.Get(ctx, "D421")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if after.Status != StatusCandidate {
		t.Errorf("Status = %q, want unchanged %q", after.Status, StatusCandidate)
	}
	if len(after.Evidence) != 0 {
		t.Errorf("Evidence = %v, want empty (rejected reference must not be stored)", after.Evidence)
	}
}

// TestPromoteFromDelivery_NoWorkflowRecordStored proves Mom stores no
// Punakawan workflow/process record: after promotion, the only queryable
// trace is the plain evidence string, sized to the reference itself, never
// an expanded delivery/plan/review object.
func TestPromoteFromDelivery_NoWorkflowRecordStored(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D422")
	m.Status = StatusCandidate
	m.Evidence = nil
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	const ref = "DELIVERY-44"
	if err := s.PromoteFromDelivery(ctx, "D422", ref); err != nil {
		t.Fatalf("PromoteFromDelivery: %v", err)
	}

	after, err := s.Get(ctx, "D422")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	const wantEvidence = "accepted Punakawan delivery: " + ref
	if len(after.Evidence) != 1 || len(after.Evidence[0]) != len(wantEvidence) {
		t.Fatalf("stored evidence = %v, want exactly one entry of length %d (no expanded workflow record)", after.Evidence, len(wantEvidence))
	}
}
