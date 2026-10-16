package daemon

import (
	"context"
	"testing"

	"mom/internal/project"
)

// TestEffectiveConfig_MergesProjectOverride proves dispatchContext/
// dispatchSearch's per-project config override wiring (§41, mom-6cz.6): a
// stored override for one project's config key changes the effective
// config for that project's requests, without touching the global cfg or
// any other project.
func TestEffectiveConfig_MergesProjectOverride(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	ctx := context.Background()

	if err := project.NewConfigOverrideStore(sqlDB).Set(ctx, "github.com/ygrip/testara", "context.max_memories", "1"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	overridden, err := effectiveConfig(ctx, sqlDB, cfg, "github.com/ygrip/testara")
	if err != nil {
		t.Fatalf("effectiveConfig(overridden project): %v", err)
	}
	if overridden.Context.MaxMemories != 1 {
		t.Fatalf("effectiveConfig(overridden project): want MaxMemories=1, got %d", overridden.Context.MaxMemories)
	}

	// A different project must see the global default, unaffected.
	other, err := effectiveConfig(ctx, sqlDB, cfg, "github.com/ygrip/other")
	if err != nil {
		t.Fatalf("effectiveConfig(other project): %v", err)
	}
	if other.Context.MaxMemories != cfg.Context.MaxMemories {
		t.Fatalf("effectiveConfig(other project): want unchanged MaxMemories=%d, got %d", cfg.Context.MaxMemories, other.Context.MaxMemories)
	}

	// The original cfg passed in must never be mutated in place.
	if cfg.Context.MaxMemories == 1 {
		t.Fatal("effectiveConfig: mutated the caller's cfg in place")
	}
}

// TestEffectiveConfig_EmptyProjectKeyReturnsUnchanged proves a request with
// no detected project (empty projectKey, e.g. no CWD sent) is unaffected by
// any stored override, and gets back the exact same cfg pointer.
func TestEffectiveConfig_EmptyProjectKeyReturnsUnchanged(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()
	ctx := context.Background()

	if err := project.NewConfigOverrideStore(sqlDB).Set(ctx, "github.com/ygrip/testara", "context.max_memories", "1"); err != nil {
		t.Fatalf("Set: %v", err)
	}

	got, err := effectiveConfig(ctx, sqlDB, cfg, "")
	if err != nil {
		t.Fatalf("effectiveConfig(\"\"): %v", err)
	}
	if got != cfg {
		t.Fatalf("effectiveConfig(\"\"): want the same cfg pointer back unchanged, got a different value %+v", got)
	}
}
