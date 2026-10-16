package codex

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"mom/internal/project"
)

// TestRunSessionStart_WithDaemon_EmitsEmptyContextEnvelope covers (a):
// against a real running daemon, a well-formed SessionStart payload is
// processed without error, writes the empty-content JSON envelope (this
// hook has nothing to say, but must still write valid JSON, never zero
// bytes), and registers the session server-side with Agent "codex"
// (proving project identity/session registration works identically to
// Claude's hook, differing only in the recorded agent).
func TestRunSessionStart_WithDaemon_EmitsEmptyContextEnvelope(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_1","cwd":%q}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunSessionStart(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionStart returned error: %v", err)
	}
	assertEmptyContextEnvelope(t, stdout.Bytes(), "SessionStart")
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunSessionStart wrote a recovery event despite a healthy daemon")
	}

	sess, err := project.NewSessionStore(sqlDB).GetSession(context.Background(), "ses_1")
	if err != nil {
		t.Fatalf("GetSession(ses_1): %v", err)
	}
	if sess.Agent != "codex" {
		t.Errorf("registered session Agent = %q, want %q", sess.Agent, "codex")
	}
}

// TestRunSessionStart_NoDaemon_FailsOpenWithRecoveryEvent covers (b): with
// no daemon listening at all, RunSessionStart still returns nil (never
// blocks/fails Codex's startup) and records a recovery event so the
// session start is not silently lost — while still writing the same
// empty-content JSON envelope as the healthy-daemon path.
func TestRunSessionStart_NoDaemon_FailsOpenWithRecoveryEvent(t *testing.T) {
	paths := setHookXDGEnv(t) // no startTestDaemon call: socket never exists.

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_2","cwd":%q}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunSessionStart(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionStart returned error with no daemon running: %v", err)
	}
	assertEmptyContextEnvelope(t, stdout.Bytes(), "SessionStart")
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 1 {
		t.Errorf("recovery file count = %d, want exactly 1 after a daemon-unreachable SessionStart", got)
	}
}

// TestRunSessionStart_MalformedStdin_DoesNotPanic covers (e) for
// SessionStart: garbage/empty stdin must never panic or return an error.
func TestRunSessionStart_MalformedStdin_DoesNotPanic(t *testing.T) {
	setHookXDGEnv(t)

	cases := []string{
		``,
		`not json at all`,
		`{"session_id": 123}`, // wrong type for session_id
		`null`,
	}
	for _, in := range cases {
		var stdout, stderr bytes.Buffer
		err := RunSessionStart(strings.NewReader(in), &stdout, &stderr)
		if err != nil {
			t.Errorf("RunSessionStart(%q) returned error: %v", in, err)
		}
		assertEmptyContextEnvelope(t, stdout.Bytes(), "SessionStart")
	}
}
