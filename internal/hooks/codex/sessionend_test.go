package codex

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"mom/internal/project"
)

// startSession seeds an active session row directly via
// project.SessionStore, so RunSessionEnd has something real to finalize.
func startSession(t *testing.T, sqlDB *sql.DB, id, cwd string) {
	t.Helper()
	if err := project.NewSessionStore(sqlDB).StartSession(context.Background(), id, "codex", "", ""); err != nil {
		t.Fatalf("seed StartSession(%q): %v", id, err)
	}
}

// TestRunSessionEnd_WithDaemon_EndsSessionServerSide covers (a): against
// a real daemon, RunSessionEnd finalizes a previously started session —
// verified independently via project.SessionStore.GetSession, the same
// DB-inspection technique this package's SessionStart test uses.
func TestRunSessionEnd_WithDaemon_EndsSessionServerSide(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)
	startSession(t, sqlDB, "ses_1", hookCWD(t))

	stdin := strings.NewReader(`{"session_id":"ses_1","cwd":"/tmp"}`)
	var stdout, stderr bytes.Buffer

	if err := RunSessionEnd(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionEnd returned error: %v", err)
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunSessionEnd wrote a recovery event despite a healthy daemon")
	}

	sess, err := project.NewSessionStore(sqlDB).GetSession(context.Background(), "ses_1")
	if err != nil {
		t.Fatalf("GetSession(ses_1): %v", err)
	}
	if sess.Status != project.SessionStatusEnded {
		t.Errorf("session Status = %q, want %q", sess.Status, project.SessionStatusEnded)
	}
}

// TestRunSessionEnd_NoDaemon_FailsOpenWithRecoveryEvent covers (b): with
// no daemon listening, RunSessionEnd returns nil (§17) and records a §18
// recovery event.
func TestRunSessionEnd_NoDaemon_FailsOpenWithRecoveryEvent(t *testing.T) {
	paths := setHookXDGEnv(t) // no daemon started.

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_2","cwd":%q}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunSessionEnd(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionEnd returned error with no daemon running: %v", err)
	}
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 1 {
		t.Errorf("recovery file count = %d, want exactly 1 after a daemon-unreachable SessionEnd", got)
	}
}

// TestRunSessionEnd_MalformedStdin_DoesNotPanic covers (e): garbage/
// empty stdin must never panic or return an error.
func TestRunSessionEnd_MalformedStdin_DoesNotPanic(t *testing.T) {
	setHookXDGEnv(t)

	cases := []string{
		``,
		`not json at all`,
		`{"session_id": 123}`, // wrong type for session_id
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
