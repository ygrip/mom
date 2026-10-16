package claude

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"mom/internal/events"
	"mom/internal/journal"
)

// TestRunPostToolUse_WithDaemon_JournalsEditEvent covers (a): a well-formed
// Edit tool_input, against a real daemon, results in an actual EventEdit
// row in internal/journal, readable back via ListBySession.
func TestRunPostToolUse_WithDaemon_JournalsEditEvent(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)

	stdin := strings.NewReader(fmt.Sprintf(
		`{"session_id":"ses_1","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"main.go"},"tool_response":{}}`,
		hookCWD(t),
	))
	var stdout, stderr bytes.Buffer

	if err := RunPostToolUse(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunPostToolUse returned error: %v", err)
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunPostToolUse wrote a recovery event despite a healthy daemon")
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(context.Background(), "ses_1")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListBySession: want 1 event, got %d (%+v)", len(got), got)
	}
	if got[0].Type != events.EventEdit {
		t.Fatalf("journaled event Type = %q, want %q", got[0].Type, events.EventEdit)
	}
}

// TestRunPostToolUse_WithDaemon_JournalsGitCommand covers the Bash+git
// classification branch: a "git commit ..." command is journaled as an
// EventGit, not a generic EventCommand.
func TestRunPostToolUse_WithDaemon_JournalsGitCommand(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)

	stdin := strings.NewReader(fmt.Sprintf(
		`{"session_id":"ses_git","cwd":%q,"tool_name":"Bash","tool_input":{"command":"git commit -m x"},"tool_response":{}}`,
		hookCWD(t),
	))
	var stdout, stderr bytes.Buffer

	if err := RunPostToolUse(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunPostToolUse returned error: %v", err)
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(context.Background(), "ses_git")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 || got[0].Type != events.EventGit {
		t.Fatalf("ListBySession: want 1 EventGit, got %+v", got)
	}
	if got[0].Payload["operation"] != "commit" {
		t.Errorf("EventGit payload operation = %v, want %q", got[0].Payload["operation"], "commit")
	}
}

// TestRunPostToolUse_ReadOnlyTool_NoEventNoRecovery proves the
// classification heuristic's step 5: a read-only tool with no failure
// signal is not worth journaling, so RunPostToolUse makes no daemon call
// at all — not even a recovery-event fallback, since there was never
// anything to send.
func TestRunPostToolUse_ReadOnlyTool_NoEventNoRecovery(t *testing.T) {
	paths := setHookXDGEnv(t) // no daemon running.

	stdin := strings.NewReader(`{"session_id":"ses_ro","cwd":"/tmp","tool_name":"Read","tool_input":{"file_path":"a.go"},"tool_response":{"content":"..."}}`)
	var stdout, stderr bytes.Buffer

	if err := RunPostToolUse(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunPostToolUse returned error: %v", err)
	}
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 0 {
		t.Errorf("recovery file count = %d, want 0 for a read-only tool with nothing to journal", got)
	}
}

// TestRunPostToolUse_NoDaemon_FailsOpenWithRecoveryEvent covers (b): with
// no daemon listening, a journal-worthy tool call still returns nil (never
// blocks/fails, §17) and records a §18 recovery event.
func TestRunPostToolUse_NoDaemon_FailsOpenWithRecoveryEvent(t *testing.T) {
	paths := setHookXDGEnv(t) // no startTestDaemon call.

	stdin := strings.NewReader(`{"session_id":"ses_2","cwd":"/tmp","tool_name":"Edit","tool_input":{"file_path":"main.go"}}`)
	var stdout, stderr bytes.Buffer

	if err := RunPostToolUse(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunPostToolUse returned error with no daemon running: %v", err)
	}
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 1 {
		t.Errorf("recovery file count = %d, want exactly 1 after a daemon-unreachable PostToolUse", got)
	}
}

// TestRunPostToolUse_MalformedStdin_DoesNotPanic covers (c): garbage,
// empty, or type-mismatched stdin must never panic, with or without a
// daemon present.
func TestRunPostToolUse_MalformedStdin_DoesNotPanic(t *testing.T) {
	setHookXDGEnv(t)

	cases := []string{
		``,
		`not json at all`,
		`{"tool_name": 123}`,              // wrong type for tool_name
		`{"tool_input": "not an object"}`, // wrong type for tool_input
		`{"tool_response": [1,2,3]}`,      // wrong type for tool_response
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

// TestRunPostToolUse_IsCheap covers (d): RunPostToolUse does no retrieval
// and no LLM call (§16.3) — against a real, fast local daemon, one call
// should complete without anything resembling model-call latency, as a
// proxy for "no expensive processing". The measured cost here is
// dominated by the daemon's own project-detection git subprocess calls
// (dispatchEvent's detectScope, the same helper "context"/"session_start"
// already pay this cost through) rather than by anything RunPostToolUse
// itself does, so the bound is set at a full order of magnitude below a
// real LLM call's latency (typically single-digit seconds or more) rather
// than at §19's sub-5ms single-event-write target, to stay stable across
// slower/loaded machines while still failing loudly if an expensive step
// (e.g. a retrieval or model call) were ever accidentally added here.
func TestRunPostToolUse_IsCheap(t *testing.T) {
	paths := setHookXDGEnv(t)
	startTestDaemon(t, paths)
	cwd := hookCWD(t)

	stdin := fmt.Sprintf(`{"session_id":"ses_cheap","cwd":%q,"tool_name":"Edit","tool_input":{"file_path":"main.go"}}`, cwd)

	var stdout, stderr bytes.Buffer
	start := time.Now()
	if err := RunPostToolUse(strings.NewReader(stdin), &stdout, &stderr); err != nil {
		t.Fatalf("RunPostToolUse returned error: %v", err)
	}
	elapsed := time.Since(start)

	t.Logf("RunPostToolUse elapsed: %s", elapsed)
	const bound = 2 * time.Second
	if elapsed > bound {
		t.Errorf("RunPostToolUse took %s, want under %s (proxy for 'no expensive processing')", elapsed, bound)
	}
}
