package memory

import (
	"context"
	"testing"
)

// TestMarkDisputed_BothSidesBecomeDisputedWithAuditableReason proves §53's
// core requirement: a detected conflict marks BOTH sides disputed, never
// just one, and the reason is queryable evidence afterward on both.
func TestMarkDisputed_BothSidesBecomeDisputedWithAuditableReason(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	a := fullMemory("D500")
	a.Status = StatusCandidate
	a.Evidence = nil
	b := fullMemory("D501")
	b.Status = StatusCandidate
	b.Evidence = nil
	if err := s.Create(ctx, a); err != nil {
		t.Fatalf("Create a: %v", err)
	}
	if err := s.Create(ctx, b); err != nil {
		t.Fatalf("Create b: %v", err)
	}

	if err := s.MarkDisputed(ctx, "D500", "D501", "conflicts with D501 (opposite conclusion)"); err != nil {
		t.Fatalf("MarkDisputed: %v", err)
	}

	for _, id := range []string{"D500", "D501"} {
		got, err := s.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get(%s): %v", id, err)
		}
		if got.Status != StatusDisputed {
			t.Fatalf("%s status = %q, want %q", id, got.Status, StatusDisputed)
		}
		found := false
		for _, e := range got.Evidence {
			if e == "disputed: conflicts with D501 (opposite conclusion)" {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s evidence = %v, want a 'disputed: ...' entry", id, got.Evidence)
		}
	}
}

// TestResolveDispute_WinnerPromotedLoserInvalidated_EvidencePreserved proves
// resolution leaves an auditable history on both sides and never deletes
// prior evidence.
func TestResolveDispute_WinnerPromotedLoserInvalidated_EvidencePreserved(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	winner := fullMemory("D510")
	winner.Status = StatusCandidate
	winner.Evidence = []string{"original signal"}
	loser := fullMemory("D511")
	loser.Status = StatusCandidate
	loser.Evidence = []string{"original conflicting signal"}
	if err := s.Create(ctx, winner); err != nil {
		t.Fatalf("Create winner: %v", err)
	}
	if err := s.Create(ctx, loser); err != nil {
		t.Fatalf("Create loser: %v", err)
	}
	if err := s.MarkDisputed(ctx, "D510", "D511", "conflicts with D511"); err != nil {
		t.Fatalf("MarkDisputed: %v", err)
	}

	if err := s.ResolveDispute(ctx, "D510", StatusVerified, "D511", "test evidence: D510's approach passed the regression suite"); err != nil {
		t.Fatalf("ResolveDispute: %v", err)
	}

	gotWinner, err := s.Get(ctx, "D510")
	if err != nil {
		t.Fatalf("Get winner: %v", err)
	}
	if gotWinner.Status != StatusVerified {
		t.Fatalf("winner status = %q, want %q", gotWinner.Status, StatusVerified)
	}
	if len(gotWinner.Evidence) != 3 { // original signal + disputed: ... + dispute resolved: ...
		t.Fatalf("winner evidence = %v, want 3 entries (original + dispute + resolution)", gotWinner.Evidence)
	}

	gotLoser, err := s.Get(ctx, "D511")
	if err != nil {
		t.Fatalf("Get loser: %v", err)
	}
	if gotLoser.Status != StatusInvalidated {
		t.Fatalf("loser status = %q, want %q", gotLoser.Status, StatusInvalidated)
	}
	if len(gotLoser.Evidence) != 3 { // original conflicting signal + disputed: ... + dispute lost to ...
		t.Fatalf("loser evidence = %v, want 3 entries (original + dispute + loss note), evidence not preserved", gotLoser.Evidence)
	}
	foundLossNote := false
	for _, e := range gotLoser.Evidence {
		if e == "dispute lost to D510: test evidence: D510's approach passed the regression suite" {
			foundLossNote = true
		}
	}
	if !foundLossNote {
		t.Fatalf("loser evidence = %v, want a 'dispute lost to D510: ...' entry", gotLoser.Evidence)
	}
}

// TestMarkDisputed_ExcludedFromAutomaticRetrievalEligibility proves §53's
// "disputed knowledge is excluded from normal automatic retrieval" at the
// lifecycle-rule level (internal/retrieval's exclusion is a separate,
// already-covered layer built on top of this same rule).
func TestMarkDisputed_ExcludedFromAutomaticRetrievalEligibility(t *testing.T) {
	if StatusDisputed.AutomaticRetrievalEligible() {
		t.Fatalf("StatusDisputed.AutomaticRetrievalEligible() = true, want false")
	}
}
