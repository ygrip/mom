package claude

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"mom/internal/events"
	"mom/internal/journal"
)

// TestRunPreCompact_WithDaemon_JournalsCompactEvent covers (a): a
// well-formed PreCompact payload, against a real daemon, results in an
// actual EventCompact row in internal/journal.
func TestRunPreCompact_WithDaemon_JournalsCompactEvent(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_1","cwd":%q}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunPreCompact(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunPreCompact returned error: %v", err)
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunPreCompact wrote a recovery event despite a healthy daemon")
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(context.Background(), "ses_1")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 || got[0].Type != events.EventCompact {
		t.Fatalf("ListBySession: want 1 EventCompact, got %+v", got)
	}
}

// TestRunPreCompact_NoDaemon_FailsOpenWithRecoveryEvent covers (b): with
// no daemon listening, RunPreCompact still returns nil (never blocks
// compaction, §17) and records a §18 recovery event.
func TestRunPreCompact_NoDaemon_FailsOpenWithRecoveryEvent(t *testing.T) {
	paths := setHookXDGEnv(t) // no startTestDaemon call.

	stdin := strings.NewReader(`{"session_id":"ses_2","cwd":"/tmp"}`)
	var stdout, stderr bytes.Buffer

	if err := RunPreCompact(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunPreCompact returned error with no daemon running: %v", err)
	}
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 1 {
		t.Errorf("recovery file count = %d, want exactly 1 after a daemon-unreachable PreCompact", got)
	}
}

// TestRunPreCompact_MalformedStdin_DoesNotPanic covers (c): garbage,
// empty, or type-mismatched stdin must never panic.
func TestRunPreCompact_MalformedStdin_DoesNotPanic(t *testing.T) {
	setHookXDGEnv(t)

	cases := []string{
		``,
		`not json at all`,
		`{"session_id": 123}`,
		`null`,
	}
	for _, in := range cases {
		var stdout, stderr bytes.Buffer
		err := RunPreCompact(strings.NewReader(in), &stdout, &stderr)
		if err != nil {
			t.Errorf("RunPreCompact(%q) returned error: %v", in, err)
		}
	}
}
