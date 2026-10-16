package codex

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// TestRunPostToolUse_WithDaemon_ExitsCleanlyNoRecovery covers (a) for
// PostToolUse against a real, healthy daemon. As of authoring time
// internal/daemon/dispatch.go's "event" action is a stub that returns a
// "not_implemented" ProtocolError (a separate, in-flight piece of work
// per this task's own coordination note) — so this test deliberately
// does not assert real journal persistence. It asserts the behavior that
// belongs to this hook: the request was attempted against a reachable
// daemon (no recovery-journal fallback fires, since ok=false is a
// connectivity failure only — a protocol error from a connected daemon
// is not that), and the hook still returns cleanly with no error.
func TestRunPostToolUse_WithDaemon_ExitsCleanlyNoRecovery(t *testing.T) {
	paths := setHookXDGEnv(t)
	startTestDaemon(t, paths)

	stdin := strings.NewReader(fmt.Sprintf(
		`{"session_id":"ses_1","cwd":%q,"event_type":"edit","payload":{"files":["a.go"]}}`,
		hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunPostToolUse(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunPostToolUse returned error: %v", err)
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunPostToolUse wrote a recovery event despite a reachable daemon")
	}
}

// TestRunPostToolUse_NoDaemon_FailsOpenWithRecoveryEvent covers (b):
// with no daemon listening, RunPostToolUse returns nil (never blocks or
// fails a Codex tool call, §17) and records a §18 recovery event tagged
// with the event's type so it is not silently lost.
func TestRunPostToolUse_NoDaemon_FailsOpenWithRecoveryEvent(t *testing.T) {
	paths := setHookXDGEnv(t) // no daemon started.

	stdin := strings.NewReader(fmt.Sprintf(
		`{"session_id":"ses_2","cwd":%q,"event_type":"command","payload":{"command":"go test ./..."}}`,
		hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunPostToolUse(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunPostToolUse returned error with no daemon running: %v", err)
	}
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 1 {
		t.Errorf("recovery file count = %d, want exactly 1 after a daemon-unreachable PostToolUse", got)
	}
}

// TestRunPostToolUse_EmptyEventType_IsNoOp covers the "nothing
// recognizable to journal" path: an empty/missing event_type never even
// reaches the daemon, and never writes a recovery event either (there is
// nothing to recover).
func TestRunPostToolUse_EmptyEventType_IsNoOp(t *testing.T) {
	paths := setHookXDGEnv(t) // no daemon started; a daemon call would fail this test via recovery-file assertions below if attempted.

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_3","cwd":%q}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunPostToolUse(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunPostToolUse returned error: %v", err)
	}
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 0 {
		t.Errorf("recovery file count = %d, want 0 for an empty event_type (no-op)", got)
	}
}

// TestRunPostToolUse_MalformedStdin_DoesNotPanic covers (e): garbage/
// empty stdin must never panic or return an error.
func TestRunPostToolUse_MalformedStdin_DoesNotPanic(t *testing.T) {
	setHookXDGEnv(t)

	cases := []string{
		``,
		`not json at all`,
		`{"event_type": 123}`, // wrong type for event_type
		`null`,
	}
	for _, in := range cases {
		var stdout, stderr bytes.Buffer
		err := RunPostToolUse(strings.NewReader(in), &stdout, &stderr)
		if err != nil {
			t.Errorf("RunPostToolUse(%q) returned error: %v", in, err)
		}
	}
}
