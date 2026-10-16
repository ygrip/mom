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

// TestRunSessionEnd_WithDaemon_JournalsEventAndFinalizesSession covers
// (a): against a real daemon, with a session already started (so the
// "session_end" action's EndSession has a row to finalize), RunSessionEnd
// both journals an EventSessionEnd and finalizes the session row, with no
// recovery event written.
func TestRunSessionEnd_WithDaemon_JournalsEventAndFinalizesSession(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)
	cwd := hookCWD(t)

	// Start the session first via the real SessionStart hook, so the
	// daemon's "session_end" action has a matching row to finalize —
	// otherwise EndSession's ErrNotFound would make this hook fall back
	// to recovery even though the event write itself succeeded.
	startStdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_1","cwd":%q}`, cwd))
	var startOut, startErrBuf bytes.Buffer
	if err := RunSessionStart(startStdin, &startOut, &startErrBuf); err != nil {
		t.Fatalf("RunSessionStart returned error: %v", err)
	}

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_1","cwd":%q}`, cwd))
	var stdout, stderr bytes.Buffer
	if err := RunSessionEnd(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionEnd returned error: %v", err)
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunSessionEnd wrote a recovery event despite a healthy daemon and an already-started session")
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(context.Background(), "ses_1")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 || got[0].Type != events.EventSessionEnd {
		t.Fatalf("ListBySession: want 1 EventSessionEnd, got %+v", got)
	}
}

// TestRunSessionEnd_NoMatchingSession_FallsBackToRecovery proves that a
// SessionEnd hook run against a daemon that has no matching session row
// (EndSession's ErrNotFound) is treated as a failure worth recovering
// from, even though the daemon was reachable and the event write itself
// succeeded — see RunSessionEnd's "attempt both, either failing recovers"
// doc comment.
func TestRunSessionEnd_NoMatchingSession_FallsBackToRecovery(t *testing.T) {
	paths := setHookXDGEnv(t)
	startTestDaemon(t, paths)
	cwd := hookCWD(t)

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_never_started","cwd":%q}`, cwd))
	var stdout, stderr bytes.Buffer
	if err := RunSessionEnd(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionEnd returned error: %v", err)
	}
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 1 {
		t.Errorf("recovery file count = %d, want exactly 1 when session_end has no matching session row", got)
	}
}

// TestRunSessionEnd_NoDaemon_FailsOpenWithRecoveryEvent covers (b): with
// no daemon listening, RunSessionEnd still returns nil (never blocks
// Claude Code's shutdown, §17) and records exactly one §18 recovery event
// (not two, despite attempting two separate daemon calls).
func TestRunSessionEnd_NoDaemon_FailsOpenWithRecoveryEvent(t *testing.T) {
	paths := setHookXDGEnv(t) // no startTestDaemon call.

	stdin := strings.NewReader(`{"session_id":"ses_2","cwd":"/tmp"}`)
	var stdout, stderr bytes.Buffer

	if err := RunSessionEnd(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionEnd returned error with no daemon running: %v", err)
	}
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 1 {
		t.Errorf("recovery file count = %d, want exactly 1 after a daemon-unreachable SessionEnd", got)
	}
}

// TestRunSessionEnd_MalformedStdin_DoesNotPanic covers (c): garbage,
// empty, or type-mismatched stdin must never panic.
func TestRunSessionEnd_MalformedStdin_DoesNotPanic(t *testing.T) {
	setHookXDGEnv(t)

	cases := []string{
		``,
		`not json at all`,
		`{"session_id": 123}`,
		`null`,
	}
	for _, in := range cases {
		var stdout, stderr bytes.Buffer
		err := RunSessionEnd(strings.NewReader(in), &stdout, &stderr)
		if err != nil {
			t.Errorf("RunSessionEnd(%q) returned error: %v", in, err)
		}
	}
}
