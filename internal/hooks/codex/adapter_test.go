package codex

import (
	"reflect"
	"testing"
	"time"

	"mom/internal/events"
)

var fixedTS = time.Date(2026, 8, 23, 10, 40, 0, 0, time.UTC)

func TestAdaptSessionStart(t *testing.T) {
	got := AdaptSessionStart("ses_1", "proj_1", "codex", "main", fixedTS)
	want := events.NewSessionStartEvent("ses_1", "proj_1", "codex", "main", fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptSessionStart() = %+v, want %+v", got, want)
	}
	if got.Type != events.EventSessionStart {
		t.Errorf("Type = %q, want %q", got.Type, events.EventSessionStart)
	}
}

func TestAdaptPrompt(t *testing.T) {
	got := AdaptPrompt("ses_1", "proj_1", "fix selenium grid", fixedTS)
	want := events.NewPromptEvent("ses_1", "proj_1", "fix selenium grid", fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptPrompt() = %+v, want %+v", got, want)
	}
}

func TestAdaptEdit(t *testing.T) {
	files := []string{"a.go", "b.go"}
	got := AdaptEdit("ses_1", "proj_1", files, fixedTS)
	want := events.NewEditEvent("ses_1", "proj_1", files, fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptEdit() = %+v, want %+v", got, want)
	}
}

func TestAdaptCommand(t *testing.T) {
	got := AdaptCommand("ses_1", "proj_1", "go build ./...", 1, fixedTS)
	want := events.NewCommandEvent("ses_1", "proj_1", "go build ./...", 1, fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptCommand() = %+v, want %+v", got, want)
	}
}

func TestAdaptTest(t *testing.T) {
	got := AdaptTest("ses_1", "proj_1", "mvn test", "failed", fixedTS)
	want := events.NewTestEvent("ses_1", "proj_1", "mvn test", "failed", fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptTest() = %+v, want %+v", got, want)
	}
}

func TestAdaptError(t *testing.T) {
	got := AdaptError("ses_1", "proj_1", "boom", fixedTS)
	want := events.NewErrorEvent("ses_1", "proj_1", "boom", fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptError() = %+v, want %+v", got, want)
	}
}

func TestAdaptToolFailure(t *testing.T) {
	got := AdaptToolFailure("ses_1", "proj_1", "Bash", "not found", fixedTS)
	want := events.NewToolFailureEvent("ses_1", "proj_1", "Bash", "not found", fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptToolFailure() = %+v, want %+v", got, want)
	}
}

func TestAdaptGit(t *testing.T) {
	got := AdaptGit("ses_1", "proj_1", "commit", fixedTS)
	want := events.NewGitEvent("ses_1", "proj_1", "commit", fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptGit() = %+v, want %+v", got, want)
	}
}

func TestAdaptTurnEnd(t *testing.T) {
	files := []string{"x.go"}
	failures := []string{"Bash: timeout"}
	got := AdaptTurnEnd("ses_1", "proj_1", files, "passed", failures, fixedTS)
	want := events.NewTurnEndEvent("ses_1", "proj_1", files, "passed", failures, fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptTurnEnd() = %+v, want %+v", got, want)
	}
}

func TestAdaptSessionEnd(t *testing.T) {
	got := AdaptSessionEnd("ses_1", "proj_1", fixedTS)
	want := events.NewSessionEndEvent("ses_1", "proj_1", fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptSessionEnd() = %+v, want %+v", got, want)
	}
}

func TestAdaptCompact(t *testing.T) {
	got := AdaptCompact("ses_1", "proj_1", fixedTS)
	want := events.NewCompactEvent("ses_1", "proj_1", fixedTS)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AdaptCompact() = %+v, want %+v", got, want)
	}
}
