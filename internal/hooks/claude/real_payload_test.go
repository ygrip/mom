// real_payload_test.go closes mom-1ck.8: it replays byte-accurate Claude
// Code hook stdin payloads (cross-checked against
// https://code.claude.com/docs/en/hooks and independently confirmed
// examples, as opposed to this package's own permissive-assumption
// fixtures used elsewhere) through each hook, proving decode +
// end-to-end behavior against the real contract rather than mom's own
// guessed shape.
//
// Verified: SessionStart, UserPromptSubmit, and PostToolUse's assumed
// field names (session_id/cwd/prompt/tool_name/tool_input/tool_response)
// match the real contract exactly — no code change was needed for those.
// SessionEnd's real field is "reason" (clear/logout/prompt_input_exit/
// bypass_permissions_disabled/other), which this hook never reads (only
// session_id/cwd matter for its two daemon calls), so no fix needed there
// either.
//
// Stop is the one confirmed real gap: Claude Code's actual Stop payload
// is {session_id, transcript_path, cwd, hook_event_name,
// stop_hook_active} — it carries no files_touched or test_state field at
// all. stop.go's prior "ASSUMPTION" framing undersold this: those two
// fields will never be populated from a real Claude Code Stop hook, so
// RunStop always journals an EventTurnEnd with files_touched=nil and
// test_state="unknown" in production today. See stop.go's updated doc
// comment and mom-1ck.9 (which already tracks the resulting
// unresolved-failures gap; this confirms the same hook has no reliable
// files_touched/test_state source either, once a real payload shape is
// confirmed).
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

// TestRunSessionStart_RealPayload_Decodes replays a byte-accurate
// SessionStart payload (including the real "source" and "permission_mode"
// fields mom does not need) and proves it registers the session exactly
// as the permissive-fixture tests already do.
func TestRunSessionStart_RealPayload_Decodes(t *testing.T) {
	paths := setHookXDGEnv(t)
	startTestDaemon(t, paths)
	cwd := hookCWD(t)

	stdin := strings.NewReader(fmt.Sprintf(`{
		"session_id": "eb5b0174-0555-4601-804e-672d68069c89",
		"transcript_path": "/Users/x/.claude/projects/-Users-x-projects-testing/eb5b0174-0555-4601-804e-672d68069c89.jsonl",
		"cwd": %q,
		"permission_mode": "default",
		"hook_event_name": "SessionStart",
		"source": "startup"
	}`, cwd))
	var stdout, stderr bytes.Buffer

	if err := RunSessionStart(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionStart returned error on a real-shaped payload: %v", err)
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunSessionStart wrote a recovery event against a real-shaped payload and a healthy daemon")
	}
}

// TestRunUserPromptSubmit_RealPayload_EmitsContext replays a byte-accurate
// UserPromptSubmit payload (confirming the real field is literally
// "prompt", not e.g. "user_input") and proves retrieval still fires.
func TestRunUserPromptSubmit_RealPayload_EmitsContext(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)
	seedMemory(t, sqlDB, "D002", "narwhal")
	cwd := hookCWD(t)

	stdin := strings.NewReader(fmt.Sprintf(`{
		"session_id": "abc123",
		"transcript_path": "/Users/x/.claude/projects/proj/00893aaf-19fa-41d2-8238-13269b9b3ca0.jsonl",
		"cwd": %q,
		"permission_mode": "default",
		"hook_event_name": "UserPromptSubmit",
		"prompt": "narwhal"
	}`, cwd))
	var stdout, stderr bytes.Buffer

	if err := RunUserPromptSubmit(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunUserPromptSubmit returned error on a real-shaped payload: %v", err)
	}
	if !strings.Contains(stdout.String(), "D002") {
		t.Errorf("RunUserPromptSubmit did not surface seeded memory D002 for a real-shaped payload: %q", stdout.String())
	}
}

// TestRunPostToolUse_RealPayload_JournalsEdit replays a byte-accurate
// PostToolUse payload for an Edit tool call (confirming "tool_response",
// not "tool_result", is the real field name) and proves it journals an
// EventEdit.
func TestRunPostToolUse_RealPayload_JournalsEdit(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)
	cwd := hookCWD(t)

	stdin := strings.NewReader(fmt.Sprintf(`{
		"session_id": "abc-123",
		"transcript_path": "/path/to/transcript.jsonl",
		"cwd": %q,
		"hook_event_name": "PostToolUse",
		"tool_name": "Edit",
		"tool_input": {
			"file_path": "/path/to/your/project/src/index.ts",
			"old_string": "foo",
			"new_string": "bar"
		},
		"tool_response": {
			"filePath": "/path/to/your/project/src/index.ts",
			"success": true
		}
	}`, cwd))
	var stdout, stderr bytes.Buffer

	if err := RunPostToolUse(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunPostToolUse returned error on a real-shaped payload: %v", err)
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunPostToolUse wrote a recovery event against a real-shaped payload and a healthy daemon")
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(context.Background(), "abc-123")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 || got[0].Type != events.EventEdit {
		t.Fatalf("ListBySession: want 1 EventEdit from a real-shaped Edit payload, got %+v", got)
	}
}

// TestRunStop_RealPayload_NoFilesTouchedOrTestStateField proves the
// confirmed gap: a byte-accurate Stop payload (session_id,
// transcript_path, cwd, hook_event_name, stop_hook_active — no
// files_touched or test_state field at all, since Claude Code never
// sends one) still journals safely, always defaulting test_state to
// "unknown" and files_touched to none. This is the real production
// behavior today, not a test-only edge case.
func TestRunStop_RealPayload_NoFilesTouchedOrTestStateField(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)
	cwd := hookCWD(t)

	stdin := strings.NewReader(fmt.Sprintf(`{
		"session_id": "eb5b0174-0555-4601-804e-672d68069c89",
		"transcript_path": "/Users/x/.claude/projects/-Users-x-projects-testing/eb5b0174-0555-4601-804e-672d68069c89.jsonl",
		"cwd": %q,
		"hook_event_name": "Stop",
		"stop_hook_active": false
	}`, cwd))
	var stdout, stderr bytes.Buffer

	if err := RunStop(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunStop returned error on a real-shaped payload: %v", err)
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunStop wrote a recovery event against a real-shaped payload and a healthy daemon")
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(context.Background(), "eb5b0174-0555-4601-804e-672d68069c89")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 || got[0].Type != events.EventTurnEnd {
		t.Fatalf("ListBySession: want 1 EventTurnEnd, got %+v", got)
	}
	if got[0].Payload["test_state"] != "unknown" {
		t.Errorf("EventTurnEnd payload test_state = %v, want %q (real Stop payloads carry no test_state field)", got[0].Payload["test_state"], "unknown")
	}
}

// TestRunSessionEnd_RealPayload_Decodes replays a byte-accurate
// SessionEnd payload (confirming the real field is "reason", which this
// hook does not read) and proves both daemon calls still succeed.
func TestRunSessionEnd_RealPayload_Decodes(t *testing.T) {
	paths := setHookXDGEnv(t)
	startTestDaemon(t, paths)
	cwd := hookCWD(t)

	startStdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_real","cwd":%q}`, cwd))
	var startOut, startErrBuf bytes.Buffer
	if err := RunSessionStart(startStdin, &startOut, &startErrBuf); err != nil {
		t.Fatalf("RunSessionStart returned error: %v", err)
	}

	stdin := strings.NewReader(fmt.Sprintf(`{
		"session_id": "ses_real",
		"hook_event_name": "SessionEnd",
		"reason": "clear",
		"cwd": %q
	}`, cwd))
	var stdout, stderr bytes.Buffer

	if err := RunSessionEnd(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunSessionEnd returned error on a real-shaped payload: %v", err)
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunSessionEnd wrote a recovery event against a real-shaped payload and a healthy daemon")
	}
}
