package daemon

import (
	"context"
	"strings"
	"testing"

	"mom/internal/config"
	"mom/internal/memory"
)

func TestContext_DoesNotRepeatMemoryWithinSession(t *testing.T) {
	ctx := context.Background()
	sqlDB := newTestDB(t)
	cfg := config.DefaultConfig()
	err := memory.NewStore(sqlDB).Create(ctx, &memory.Memory{
		ID: "D-wal", Type: memory.TypeDecision, Status: memory.StatusVerified,
		Title: "Use WAL mode", Summary: "SQLite runs in WAL mode",
	})
	if err != nil {
		t.Fatalf("create memory: %v", err)
	}

	ask := func(session string) string {
		resp := dispatchContext(ctx, sqlDB, &cfg, Request{Prompt: "sqlite wal mode", Session: session})
		if resp.Error != nil {
			t.Fatalf("context: %v", resp.Error.Message)
		}
		return resp.Context
	}

	steps := []struct {
		name    string
		session string
		before  func()
		want    bool
	}{
		{name: "first prompt", session: "s1", want: true},
		{name: "same session", session: "s1", want: false},
		{name: "other session", session: "s2", want: true},
		{name: "no session", session: "", want: true},
		{name: "after context reset", session: "s1", want: true, before: func() {
			dispatchSessionBlock(ctx, sqlDB, &cfg, Request{Session: "s1"})
		}},
	}
	for _, step := range steps {
		if step.before != nil {
			step.before()
		}
		got := strings.Contains(ask(step.session), "D-wal")
		if got != step.want {
			t.Errorf("%s: injected = %v, want %v", step.name, got, step.want)
		}
	}
}
