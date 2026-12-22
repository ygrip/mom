package memory

import (
	"context"
	"path/filepath"
	"testing"

	"mom/internal/db"
)

func TestUpdateContent_KeepsStatusChangedSinceRead(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sqlDB.Close()
	if err := db.Migrate(sqlDB, path); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	store := NewStore(sqlDB)
	m := &Memory{ID: "D-1", Type: TypeDecision, Status: StatusVerified, Title: "t", Summary: "s"}
	if err := store.Create(ctx, m); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := store.TransitionStatus(ctx, m.ID, StatusInvalidated); err != nil {
		t.Fatalf("invalidate: %v", err)
	}

	m.Summary = "edited from an earlier read"
	if err := store.UpdateContent(ctx, m); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	stored, err := store.Get(ctx, m.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if stored.Status != StatusInvalidated || stored.Summary != m.Summary {
		t.Errorf("stored status %q, summary %q; want invalidated with the new summary", stored.Status, stored.Summary)
	}
}
