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

// TestRunStop_WithDaemon_JournalsTurnEndEvent covers (a): a well-formed
// Stop payload, against a real daemon, results in an actual EventTurnEnd
// row in internal/journal.
func TestRunStop_WithDaemon_JournalsTurnEndEvent(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)

	stdin := strings.NewReader(fmt.Sprintf(
		`{"session_id":"ses_1","cwd":%q,"files_touched":["a.go","b.go"],"test_state":"passed"}`,
		hookCWD(t),
	))
	var stdout, stderr bytes.Buffer

	if err := RunStop(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunStop returned error: %v", err)
	}
	if recoveryFileCount(t, paths.RecoveryDir) != 0 {
		t.Errorf("RunStop wrote a recovery event despite a healthy daemon")
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(context.Background(), "ses_1")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListBySession: want 1 event, got %d (%+v)", len(got), got)
	}
	if got[0].Type != events.EventTurnEnd {
		t.Fatalf("journaled event Type = %q, want %q", got[0].Type, events.EventTurnEnd)
	}
	if got[0].Payload["test_state"] != "passed" {
		t.Errorf("EventTurnEnd payload test_state = %v, want %q", got[0].Payload["test_state"], "passed")
	}
}

// TestRunStop_MissingTestState_DefaultsToUnknown proves a Stop payload
// with no test_state still journals a valid event, defaulted to "unknown"
// rather than left empty.
func TestRunStop_MissingTestState_DefaultsToUnknown(t *testing.T) {
	paths := setHookXDGEnv(t)
	sqlDB := startTestDaemon(t, paths)

	stdin := strings.NewReader(fmt.Sprintf(`{"session_id":"ses_unk","cwd":%q}`, hookCWD(t)))
	var stdout, stderr bytes.Buffer

	if err := RunStop(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunStop returned error: %v", err)
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(context.Background(), "ses_unk")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 || got[0].Payload["test_state"] != "unknown" {
		t.Fatalf("ListBySession: want 1 event with test_state=unknown, got %+v", got)
	}
}

// TestRunStop_NoDaemon_FailsOpenWithRecoveryEvent covers (b): with no
// daemon listening, RunStop still returns nil (never blocks the turn from
// ending, §17) and records a §18 recovery event.
func TestRunStop_NoDaemon_FailsOpenWithRecoveryEvent(t *testing.T) {
	paths := setHookXDGEnv(t) // no startTestDaemon call.

	stdin := strings.NewReader(`{"session_id":"ses_2","cwd":"/tmp"}`)
	var stdout, stderr bytes.Buffer

	if err := RunStop(stdin, &stdout, &stderr); err != nil {
		t.Fatalf("RunStop returned error with no daemon running: %v", err)
	}
	if got := recoveryFileCount(t, paths.RecoveryDir); got != 1 {
		t.Errorf("recovery file count = %d, want exactly 1 after a daemon-unreachable Stop", got)
	}
}

// TestRunStop_MalformedStdin_DoesNotPanic covers (c): garbage, empty, or
// type-mismatched stdin must never panic.
func TestRunStop_MalformedStdin_DoesNotPanic(t *testing.T) {
	setHookXDGEnv(t)

	cases := []string{
		``,
		`not json at all`,
		`{"files_touched": "not an array"}`,
		`{"test_state": 123}`,
		`null`,
	}
	for _, in := range cases {
		var stdout, stderr bytes.Buffer
		err := RunStop(strings.NewReader(in), &stdout, &stderr)
		if err != nil {
			t.Errorf("RunStop(%q) returned error: %v", in, err)
		}
	}
}
