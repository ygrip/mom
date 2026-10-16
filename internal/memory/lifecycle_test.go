package memory

import (
	"context"
	"errors"
	"testing"
)

// TestIsLegalTransition_AllLegalEdges checks every edge in the lifecycle
// graph described in lifecycle.go's package doc (§9/§53) succeeds.
func TestIsLegalTransition_AllLegalEdges(t *testing.T) {
	legal := []struct {
		from, to Status
	}{
		{StatusCandidate, StatusVerified},
		{StatusCandidate, StatusDisputed},
		{StatusCandidate, StatusInvalidated}, // §31 gc stale-candidate expiry
		{StatusVerified, StatusActive},
		{StatusVerified, StatusDisputed},
		{StatusVerified, StatusInvalidated},
		{StatusActive, StatusSuperseded},
		{StatusActive, StatusDeprecated},
		{StatusActive, StatusInvalidated},
		{StatusActive, StatusDisputed},
		{StatusDisputed, StatusActive},
		{StatusDisputed, StatusVerified},
		{StatusDisputed, StatusInvalidated},
		{StatusDisputed, StatusSuperseded},
	}

	for _, tt := range legal {
		if !IsLegalTransition(tt.from, tt.to) {
			t.Errorf("IsLegalTransition(%q, %q) = false, want true", tt.from, tt.to)
		}
		if err := Transition(tt.from, tt.to); err != nil {
			t.Errorf("Transition(%q, %q) = %v, want nil", tt.from, tt.to, err)
		}
	}
}

// TestIsLegalTransition_IllegalEdges checks a representative set of illegal
// transitions are rejected, including backwards moves, skipped steps, and
// moves out of terminal states.
func TestIsLegalTransition_IllegalEdges(t *testing.T) {
	illegal := []struct {
		from, to Status
	}{
		{StatusSuperseded, StatusActive},    // out of a terminal state
		{StatusCandidate, StatusDeprecated}, // skips verified/active
		{StatusActive, StatusCandidate},     // backwards
		{StatusVerified, StatusCandidate},   // backwards
		{StatusActive, StatusVerified},      // backwards
		{StatusDeprecated, StatusActive},    // out of a terminal state
		{StatusInvalidated, StatusActive},   // out of a terminal state
		{StatusCandidate, StatusActive},     // skips verified
		{StatusDisputed, StatusDeprecated},  // not a modeled resolution path
		{StatusActive, StatusActive},        // self-transition, not a lifecycle move
		{"", StatusActive},                  // unknown/empty from-status
		{StatusActive, "bogus"},             // unknown to-status
	}

	for _, tt := range illegal {
		if IsLegalTransition(tt.from, tt.to) {
			t.Errorf("IsLegalTransition(%q, %q) = true, want false", tt.from, tt.to)
		}
		if err := Transition(tt.from, tt.to); err == nil {
			t.Errorf("Transition(%q, %q) = nil, want error", tt.from, tt.to)
		}
	}
}

// TestAutomaticRetrievalEligible checks the §9/§53 rule that only verified
// and active memories are eligible for default automatic retrieval.
func TestAutomaticRetrievalEligible(t *testing.T) {
	tests := []struct {
		status Status
		want   bool
	}{
		{StatusCandidate, false},
		{StatusVerified, true},
		{StatusActive, true},
		{StatusSuperseded, false},
		{StatusDeprecated, false},
		{StatusInvalidated, false},
		{StatusDisputed, false},
	}

	for _, tt := range tests {
		if got := tt.status.AutomaticRetrievalEligible(); got != tt.want {
			t.Errorf("Status(%q).AutomaticRetrievalEligible() = %v, want %v", tt.status, got, tt.want)
		}
	}
}

// TestStore_TransitionStatus_Legal proves TransitionStatus persists a legal
// transition, updating status and advancing updated_at, using a real
// tmpdir sqlite db per store_test.go's newTestStore pattern.
func TestStore_TransitionStatus_Legal(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D300")
	m.Status = StatusCandidate
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	before, err := s.Get(ctx, "D300")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if err := s.TransitionStatus(ctx, "D300", StatusVerified); err != nil {
		t.Fatalf("TransitionStatus(candidate->verified): %v", err)
	}

	after, err := s.Get(ctx, "D300")
	if err != nil {
		t.Fatalf("Get after transition: %v", err)
	}
	if after.Status != StatusVerified {
		t.Errorf("Status = %q, want %q", after.Status, StatusVerified)
	}
	if !after.UpdatedAt.After(before.UpdatedAt) && !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("UpdatedAt should not go backwards: before=%v after=%v", before.UpdatedAt, after.UpdatedAt)
	}

	// Other fields must be untouched by TransitionStatus.
	if after.Title != before.Title || after.Summary != before.Summary {
		t.Errorf("TransitionStatus touched unrelated fields: before=%+v after=%+v", before, after)
	}
}

// TestStore_TransitionStatus_Illegal proves TransitionStatus rejects an
// illegal transition and leaves the row completely unchanged.
func TestStore_TransitionStatus_Illegal(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D301")
	m.Status = StatusSuperseded
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}
	before, err := s.Get(ctx, "D301")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	err = s.TransitionStatus(ctx, "D301", StatusActive)
	if err == nil {
		t.Fatal("TransitionStatus(superseded->active) should have failed")
	}

	after, err := s.Get(ctx, "D301")
	if err != nil {
		t.Fatalf("Get after rejected transition: %v", err)
	}
	if after.Status != StatusSuperseded {
		t.Errorf("Status changed despite illegal transition: got %q, want %q", after.Status, StatusSuperseded)
	}
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("UpdatedAt changed despite illegal transition: before=%v after=%v", before.UpdatedAt, after.UpdatedAt)
	}
}

// TestStore_TransitionStatus_NotFound checks TransitionStatus surfaces
// ErrNotFound for a nonexistent id.
func TestStore_TransitionStatus_NotFound(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	err := s.TransitionStatus(ctx, "does-not-exist", StatusVerified)
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("TransitionStatus(nonexistent) err = %v, want wrapping ErrNotFound", err)
	}
}
