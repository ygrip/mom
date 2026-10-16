package memory

import (
	"context"
	"errors"
	"testing"
)

func TestInvalidateWithReason_Legal(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D400")
	m.Status = StatusActive
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := s.InvalidateWithReason(ctx, "D400", "turned out to be wrong: driver was already thread-safe"); err != nil {
		t.Fatalf("InvalidateWithReason: %v", err)
	}

	got, err := s.Get(ctx, "D400")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != StatusInvalidated {
		t.Errorf("Status = %q, want %q", got.Status, StatusInvalidated)
	}

	foundReason := false
	for _, e := range got.Evidence {
		if e == "turned out to be wrong: driver was already thread-safe" {
			foundReason = true
		}
	}
	if !foundReason {
		t.Errorf("Evidence = %v, want it to include the invalidation reason", got.Evidence)
	}
}

func TestInvalidateWithReason_VerifiedDirectly(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D403")
	m.Status = StatusVerified
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := s.InvalidateWithReason(ctx, "D403", ""); err != nil {
		t.Fatalf("InvalidateWithReason(verified->invalidated): %v", err)
	}

	got, err := s.Get(ctx, "D403")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != StatusInvalidated {
		t.Errorf("Status = %q, want %q", got.Status, StatusInvalidated)
	}
}

func TestInvalidateWithReason_NoReason_NoEvidenceAdded(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D401")
	m.Status = StatusActive
	m.Evidence = nil
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := s.InvalidateWithReason(ctx, "D401", ""); err != nil {
		t.Fatalf("InvalidateWithReason: %v", err)
	}

	got, err := s.Get(ctx, "D401")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != StatusInvalidated {
		t.Errorf("Status = %q, want %q", got.Status, StatusInvalidated)
	}
	if len(got.Evidence) != 0 {
		t.Errorf("Evidence = %v, want empty when no reason given", got.Evidence)
	}
}

func TestInvalidateWithReason_IllegalFromTerminal(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D402")
	m.Status = StatusSuperseded
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	err := s.InvalidateWithReason(ctx, "D402", "trying to invalidate a terminal status")
	if err == nil {
		t.Fatal("InvalidateWithReason from superseded should have failed")
	}

	got, err := s.Get(ctx, "D402")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != StatusSuperseded {
		t.Errorf("Status changed despite illegal transition: got %q, want %q", got.Status, StatusSuperseded)
	}
}

func TestInvalidateWithReason_NotFound(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	err := s.InvalidateWithReason(ctx, "does-not-exist", "")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("InvalidateWithReason(nonexistent) err = %v, want wrapping ErrNotFound", err)
	}
}
