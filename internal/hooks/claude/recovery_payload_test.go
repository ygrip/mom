// recovery_payload_test.go covers what a recovery event actually contains
// when the daemon is unreachable, as opposed to merely that one was
// written (which the per-hook *_NoDaemon_FailsOpenWithRecoveryEvent tests
// already assert).
//
// Both properties tested here were previously wrong in a way no test
// caught, because every existing assertion stopped at the file count:
//
//   - Recovery events were typed with the hook's name ("post_tool_use",
//     "stop", "pre_compact"), none of which is an internal/events
//     EventType. recovery.toEvent rejects unrecognized types, so those
//     events were counted as "unconvertible" and silently dropped at
//     import — the journal looked healthy on disk and imported to nothing.
//   - The event's payload was replaced by {"cwd": ...}, discarding the
//     tool name, the prompt text and the failure reason. Those are exactly
//     the fields candidate extraction reads, so a recovered turn could
//     never produce a candidate memory no matter what happened in it.
package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mom/internal/events"
	"mom/internal/recovery"
)

// readOneRecoveryEvent reads the single recovery event written under dir,
// failing the test if there is not exactly one file holding exactly one
// event.
func readOneRecoveryEvent(t *testing.T, dir string) recovery.RecoveryEvent {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read recovery dir %s: %v", dir, err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	if len(files) != 1 {
		t.Fatalf("found %d recovery files under %s, want exactly 1", len(files), dir)
	}

	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("read %s: %v", files[0], err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("recovery file %s holds %d lines, want exactly 1", files[0], len(lines))
	}

	var ev recovery.RecoveryEvent
	if err := json.Unmarshal([]byte(lines[0]), &ev); err != nil {
		t.Fatalf("unmarshal recovery event: %v", err)
	}
	return ev
}

// TestRecoveryEvent_TypeIsImportable proves every hook's recovery event is
// typed with a real events.EventType, so recovery.Import can convert it.
// A hook name here means the event is written, counted, and then thrown
// away on import.
func TestRecoveryEvent_TypeIsImportable(t *testing.T) {
	cases := []struct {
		name  string
		run   func(stdin *strings.Reader, stdout, stderr *bytes.Buffer) error
		stdin string
		want  events.EventType
	}{
		{
			name:  "PostToolUse",
			stdin: `{"session_id":"ses_1","cwd":"/tmp","tool_name":"Edit","tool_input":{"file_path":"main.go"}}`,
			run: func(in *strings.Reader, out, errOut *bytes.Buffer) error {
				return RunPostToolUse(in, out, errOut)
			},
			want: events.EventEdit,
		},
		{
			name:  "Stop",
			stdin: `{"session_id":"ses_1","cwd":"/tmp"}`,
			run: func(in *strings.Reader, out, errOut *bytes.Buffer) error {
				return RunStop(in, out, errOut)
			},
			want: events.EventTurnEnd,
		},
		{
			name:  "PreCompact",
			stdin: `{"session_id":"ses_1","cwd":"/tmp"}`,
			run: func(in *strings.Reader, out, errOut *bytes.Buffer) error {
				return RunPreCompact(in, out, errOut)
			},
			want: events.EventCompact,
		},
		{
			name:  "UserPromptSubmit",
			stdin: `{"session_id":"ses_1","cwd":"/tmp","prompt":"why did we drop the retry?"}`,
			run: func(in *strings.Reader, out, errOut *bytes.Buffer) error {
				return RunUserPromptSubmit(in, out, errOut)
			},
			want: events.EventPrompt,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paths := setHookXDGEnv(t) // no daemon.

			var stdout, stderr bytes.Buffer
			if err := tc.run(strings.NewReader(tc.stdin), &stdout, &stderr); err != nil {
				t.Fatalf("hook returned error: %v", err)
			}

			ev := readOneRecoveryEvent(t, paths.RecoveryDir)
			if got := events.EventType(ev.Type); got != tc.want {
				t.Errorf("recovery event type = %q, want %q", got, tc.want)
			}
			if !events.EventType(ev.Type).Valid() {
				t.Errorf("recovery event type %q is not a valid EventType, so Import will discard it", ev.Type)
			}
		})
	}
}

// TestRecoveryEvent_CarriesEventPayload proves the hook's own event fields
// survive into the journal alongside cwd, rather than being replaced by it.
func TestRecoveryEvent_CarriesEventPayload(t *testing.T) {
	paths := setHookXDGEnv(t) // no daemon.

	var stdout, stderr bytes.Buffer
	stdin := strings.NewReader(`{"session_id":"ses_1","cwd":"/tmp","prompt":"root cause was a stale cache"}`)
	if err := RunUserPromptSubmit(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunUserPromptSubmit returned error: %v", err)
	}

	ev := readOneRecoveryEvent(t, paths.RecoveryDir)

	var payload map[string]interface{}
	if err := json.Unmarshal(ev.Payload, &payload); err != nil {
		t.Fatalf("unmarshal recovery payload: %v", err)
	}
	if got := payload["prompt"]; got != "root cause was a stale cache" {
		t.Errorf("recovery payload prompt = %v, want the submitted prompt text", got)
	}
	if got := payload["cwd"]; got != "/tmp" {
		t.Errorf("recovery payload cwd = %v, want /tmp preserved alongside the event fields", got)
	}
}
