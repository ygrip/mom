package events

import (
	"reflect"
	"testing"
	"time"
)

func TestEventTypeValid(t *testing.T) {
	valid := []EventType{
		EventPrompt, EventEdit, EventCommand, EventTest, EventError,
		EventToolFailure, EventGit, EventTurnEnd, EventSessionStart,
		EventSessionEnd, EventCompact,
	}
	if len(valid) != 11 {
		t.Fatalf("expected 11 event type constants, got %d", len(valid))
	}
	for _, et := range valid {
		if !et.Valid() {
			t.Errorf("EventType(%q).Valid() = false, want true", et)
		}
	}

	invalid := []EventType{"", "bogus", "Prompt", "session-start", "tool-failure"}
	for _, et := range invalid {
		if et.Valid() {
			t.Errorf("EventType(%q).Valid() = true, want false", et)
		}
	}
}

func TestNewPromptEvent(t *testing.T) {
	ts := time.Date(2026, 8, 23, 10, 0, 0, 0, time.UTC)
	ev := NewPromptEvent("ses_1", "proj_1", "fix selenium grid", ts)

	if ev.Type != EventPrompt {
		t.Errorf("Type = %q, want %q", ev.Type, EventPrompt)
	}
	if ev.SessionID != "ses_1" {
		t.Errorf("SessionID = %q, want ses_1", ev.SessionID)
	}
	if ev.ProjectID != "proj_1" {
		t.Errorf("ProjectID = %q, want proj_1", ev.ProjectID)
	}
	if !ev.Timestamp.Equal(ts) {
		t.Errorf("Timestamp = %v, want %v", ev.Timestamp, ts)
	}
	if ev.Payload["prompt"] != "fix selenium grid" {
		t.Errorf("Payload[prompt] = %v, want %q", ev.Payload["prompt"], "fix selenium grid")
	}
}

func TestNewEditEvent(t *testing.T) {
	ts := time.Now()
	files := []string{"a.go", "b.go"}
	ev := NewEditEvent("ses_1", "proj_1", files, ts)

	if ev.Type != EventEdit {
		t.Errorf("Type = %q, want %q", ev.Type, EventEdit)
	}
	got, ok := ev.Payload["files_touched"].([]string)
	if !ok {
		t.Fatalf("Payload[files_touched] is not []string: %#v", ev.Payload["files_touched"])
	}
	if !reflect.DeepEqual(got, files) {
		t.Errorf("Payload[files_touched] = %v, want %v", got, files)
	}
}

func TestNewCommandEvent(t *testing.T) {
	ts := time.Now()
	ev := NewCommandEvent("ses_1", "proj_1", "go build ./...", 0, ts)

	if ev.Type != EventCommand {
		t.Errorf("Type = %q, want %q", ev.Type, EventCommand)
	}
	if ev.Payload["command"] != "go build ./..." {
		t.Errorf("Payload[command] = %v", ev.Payload["command"])
	}
	if ev.Payload["exit_code"] != 0 {
		t.Errorf("Payload[exit_code] = %v, want 0", ev.Payload["exit_code"])
	}
}

func TestNewTestEvent(t *testing.T) {
	ts := time.Now()
	ev := NewTestEvent("ses_1", "proj_1", "mvn test", "failed", ts)

	if ev.Type != EventTest {
		t.Errorf("Type = %q, want %q", ev.Type, EventTest)
	}
	if ev.Payload["command"] != "mvn test" {
		t.Errorf("Payload[command] = %v", ev.Payload["command"])
	}
	if ev.Payload["status"] != "failed" {
		t.Errorf("Payload[status] = %v, want failed", ev.Payload["status"])
	}
}

func TestNewErrorEvent(t *testing.T) {
	ts := time.Now()
	ev := NewErrorEvent("ses_1", "proj_1", "nil pointer dereference", ts)

	if ev.Type != EventError {
		t.Errorf("Type = %q, want %q", ev.Type, EventError)
	}
	if ev.Payload["message"] != "nil pointer dereference" {
		t.Errorf("Payload[message] = %v", ev.Payload["message"])
	}
}

func TestNewToolFailureEvent(t *testing.T) {
	ts := time.Now()
	ev := NewToolFailureEvent("ses_1", "proj_1", "Bash", "command not found", ts)

	if ev.Type != EventToolFailure {
		t.Errorf("Type = %q, want %q", ev.Type, EventToolFailure)
	}
	if ev.Payload["tool"] != "Bash" {
		t.Errorf("Payload[tool] = %v", ev.Payload["tool"])
	}
	if ev.Payload["reason"] != "command not found" {
		t.Errorf("Payload[reason] = %v", ev.Payload["reason"])
	}
}

func TestNewGitEvent(t *testing.T) {
	ts := time.Now()
	ev := NewGitEvent("ses_1", "proj_1", "commit", ts)

	if ev.Type != EventGit {
		t.Errorf("Type = %q, want %q", ev.Type, EventGit)
	}
	if ev.Payload["operation"] != "commit" {
		t.Errorf("Payload[operation] = %v", ev.Payload["operation"])
	}
}

func TestNewTurnEndEvent(t *testing.T) {
	ts := time.Now()
	files := []string{"x.go"}
	failures := []string{"bash: exit 1"}
	ev := NewTurnEndEvent("ses_1", "proj_1", files, "passed", failures, ts)

	if ev.Type != EventTurnEnd {
		t.Errorf("Type = %q, want %q", ev.Type, EventTurnEnd)
	}
	got, ok := ev.Payload["files_touched"].([]string)
	if !ok || !reflect.DeepEqual(got, files) {
		t.Errorf("Payload[files_touched] = %v, want %v", ev.Payload["files_touched"], files)
	}
	if ev.Payload["test_state"] != "passed" {
		t.Errorf("Payload[test_state] = %v, want passed", ev.Payload["test_state"])
	}
	gotFailures, ok := ev.Payload["unresolved_failures"].([]string)
	if !ok || !reflect.DeepEqual(gotFailures, failures) {
		t.Errorf("Payload[unresolved_failures] = %v, want %v", ev.Payload["unresolved_failures"], failures)
	}
}

func TestNewSessionStartEvent(t *testing.T) {
	ts := time.Now()
	ev := NewSessionStartEvent("ses_1", "proj_1", "claude", "main", ts)

	if ev.Type != EventSessionStart {
		t.Errorf("Type = %q, want %q", ev.Type, EventSessionStart)
	}
	if ev.Payload["agent"] != "claude" {
		t.Errorf("Payload[agent] = %v, want claude", ev.Payload["agent"])
	}
	if ev.Payload["branch"] != "main" {
		t.Errorf("Payload[branch] = %v, want main", ev.Payload["branch"])
	}
}

func TestNewSessionEndEvent(t *testing.T) {
	ts := time.Now()
	ev := NewSessionEndEvent("ses_1", "proj_1", ts)

	if ev.Type != EventSessionEnd {
		t.Errorf("Type = %q, want %q", ev.Type, EventSessionEnd)
	}
	if len(ev.Payload) != 0 {
		t.Errorf("Payload = %v, want empty", ev.Payload)
	}
}

func TestNewCompactEvent(t *testing.T) {
	ts := time.Now()
	ev := NewCompactEvent("ses_1", "proj_1", ts)

	if ev.Type != EventCompact {
		t.Errorf("Type = %q, want %q", ev.Type, EventCompact)
	}
	if len(ev.Payload) != 0 {
		t.Errorf("Payload = %v, want empty", ev.Payload)
	}
}
