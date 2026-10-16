package project

import (
	"context"
	"testing"

	"mom/internal/config"
)

func TestConfigOverrideStore_SetThenEffective(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewConfigOverrideStore(sqlDB)
	ctx := context.Background()
	base := config.DefaultConfig()

	if err := store.Set(ctx, "github.com/ygrip/testara", "context.max_memories", "1"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	effective, err := store.Effective(ctx, "github.com/ygrip/testara", base)
	if err != nil {
		t.Fatalf("Effective: %v", err)
	}
	if effective.Context.MaxMemories != 1 {
		t.Fatalf("Effective: want MaxMemories=1, got %d", effective.Context.MaxMemories)
	}
	// Every other field must be untouched.
	if effective.Context.MinimumScore != base.Context.MinimumScore {
		t.Fatalf("Effective: want MinimumScore unchanged (%v), got %v", base.Context.MinimumScore, effective.Context.MinimumScore)
	}
}

func TestConfigOverrideStore_EffectiveScopedToProject(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewConfigOverrideStore(sqlDB)
	ctx := context.Background()
	base := config.DefaultConfig()

	if err := store.Set(ctx, "github.com/ygrip/testara", "context.max_memories", "1"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	// A different project must see the global default, unaffected.
	other, err := store.Effective(ctx, "github.com/ygrip/other", base)
	if err != nil {
		t.Fatalf("Effective(other): %v", err)
	}
	if other.Context.MaxMemories != base.Context.MaxMemories {
		t.Fatalf("Effective(other): want unchanged MaxMemories=%d, got %d", base.Context.MaxMemories, other.Context.MaxMemories)
	}

	// An empty project key ("no project detected") must also see the
	// global default unaffected.
	none, err := store.Effective(ctx, "", base)
	if err != nil {
		t.Fatalf("Effective(\"\"): %v", err)
	}
	if none.Context.MaxMemories != base.Context.MaxMemories {
		t.Fatalf("Effective(\"\"): want unchanged MaxMemories=%d, got %d", base.Context.MaxMemories, none.Context.MaxMemories)
	}
}

func TestConfigOverrideStore_Unset_FallsBackToGlobal(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewConfigOverrideStore(sqlDB)
	ctx := context.Background()
	base := config.DefaultConfig()
	projectKey := "github.com/ygrip/testara"

	if err := store.Set(ctx, projectKey, "context.max_memories", "1"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := store.Unset(ctx, projectKey, "context.max_memories"); err != nil {
		t.Fatalf("Unset: %v", err)
	}

	effective, err := store.Effective(ctx, projectKey, base)
	if err != nil {
		t.Fatalf("Effective: %v", err)
	}
	if effective.Context.MaxMemories != base.Context.MaxMemories {
		t.Fatalf("Effective after Unset: want global default %d, got %d", base.Context.MaxMemories, effective.Context.MaxMemories)
	}

	// Unsetting a key with no existing override is a no-op, not an error.
	if err := store.Unset(ctx, projectKey, "context.max_memories"); err != nil {
		t.Fatalf("Unset (already unset): %v", err)
	}
}

func TestConfigOverrideStore_Set_RejectsInvalidKeyAndValue(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewConfigOverrideStore(sqlDB)
	ctx := context.Background()
	projectKey := "github.com/ygrip/testara"

	if err := store.Set(ctx, projectKey, "context.does_not_exist", "1"); err == nil {
		t.Fatal("Set: want error for unknown key, got nil")
	}
	if err := store.Set(ctx, projectKey, "context.max_memories", "not-a-number"); err == nil {
		t.Fatal("Set: want error for invalid int value, got nil")
	}

	// Neither rejected call should have written anything.
	overrides, err := store.List(ctx, projectKey)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(overrides) != 0 {
		t.Fatalf("List: want no overrides after rejected Set calls, got %+v", overrides)
	}
}

func TestConfigOverrideStore_Set_OverwritesExisting(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewConfigOverrideStore(sqlDB)
	ctx := context.Background()
	projectKey := "github.com/ygrip/testara"

	if err := store.Set(ctx, projectKey, "context.max_memories", "1"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := store.Set(ctx, projectKey, "context.max_memories", "5"); err != nil {
		t.Fatalf("Set (overwrite): %v", err)
	}

	overrides, err := store.List(ctx, projectKey)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if overrides["context.max_memories"] != "5" {
		t.Fatalf("List: want overwritten value \"5\", got %+v", overrides)
	}
}
