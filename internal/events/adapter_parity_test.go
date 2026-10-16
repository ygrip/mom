// This file proves mom-1ck.1's acceptance criterion directly: "Claude and
// Codex adapters emit byte-identical internal events for equivalent
// activity; adding a harness requires no core change." It lives in an
// external test package (events_test) so it can import both
// internal/hooks/claude and internal/hooks/codex without creating an
// import cycle with the non-test internal/events package, which neither
// hook package's non-test code imports back.
package events_test

import (
	"reflect"
	"testing"
	"time"

	"mom/internal/hooks/claude"
	"mom/internal/hooks/codex"
)

var parityTS = time.Date(2026, 8, 23, 10, 40, 0, 0, time.UTC)

func TestAdapterParity_SessionStart(t *testing.T) {
	c := claude.AdaptSessionStart("ses_1", "proj_1", "claude", "main", parityTS)
	x := codex.AdaptSessionStart("ses_1", "proj_1", "claude", "main", parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptSessionStart() = %+v, codex.AdaptSessionStart() = %+v, want equal", c, x)
	}
}

func TestAdapterParity_Prompt(t *testing.T) {
	c := claude.AdaptPrompt("ses_1", "proj_1", "fix selenium grid", parityTS)
	x := codex.AdaptPrompt("ses_1", "proj_1", "fix selenium grid", parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptPrompt() = %+v, codex.AdaptPrompt() = %+v, want equal", c, x)
	}
}

func TestAdapterParity_Edit(t *testing.T) {
	files := []string{"a.go", "b.go"}
	c := claude.AdaptEdit("ses_1", "proj_1", files, parityTS)
	x := codex.AdaptEdit("ses_1", "proj_1", files, parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptEdit() = %+v, codex.AdaptEdit() = %+v, want equal", c, x)
	}
}

func TestAdapterParity_Command(t *testing.T) {
	c := claude.AdaptCommand("ses_1", "proj_1", "go build ./...", 0, parityTS)
	x := codex.AdaptCommand("ses_1", "proj_1", "go build ./...", 0, parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptCommand() = %+v, codex.AdaptCommand() = %+v, want equal", c, x)
	}
}

func TestAdapterParity_Test(t *testing.T) {
	c := claude.AdaptTest("ses_1", "proj_1", "mvn test", "failed", parityTS)
	x := codex.AdaptTest("ses_1", "proj_1", "mvn test", "failed", parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptTest() = %+v, codex.AdaptTest() = %+v, want equal", c, x)
	}
}

func TestAdapterParity_Error(t *testing.T) {
	c := claude.AdaptError("ses_1", "proj_1", "boom", parityTS)
	x := codex.AdaptError("ses_1", "proj_1", "boom", parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptError() = %+v, codex.AdaptError() = %+v, want equal", c, x)
	}
}

func TestAdapterParity_ToolFailure(t *testing.T) {
	c := claude.AdaptToolFailure("ses_1", "proj_1", "Bash", "not found", parityTS)
	x := codex.AdaptToolFailure("ses_1", "proj_1", "Bash", "not found", parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptToolFailure() = %+v, codex.AdaptToolFailure() = %+v, want equal", c, x)
	}
}

func TestAdapterParity_Git(t *testing.T) {
	c := claude.AdaptGit("ses_1", "proj_1", "commit", parityTS)
	x := codex.AdaptGit("ses_1", "proj_1", "commit", parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptGit() = %+v, codex.AdaptGit() = %+v, want equal", c, x)
	}
}

func TestAdapterParity_TurnEnd(t *testing.T) {
	files := []string{"x.go"}
	failures := []string{"Bash: timeout"}
	c := claude.AdaptTurnEnd("ses_1", "proj_1", files, "passed", failures, parityTS)
	x := codex.AdaptTurnEnd("ses_1", "proj_1", files, "passed", failures, parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptTurnEnd() = %+v, codex.AdaptTurnEnd() = %+v, want equal", c, x)
	}
}

func TestAdapterParity_SessionEnd(t *testing.T) {
	c := claude.AdaptSessionEnd("ses_1", "proj_1", parityTS)
	x := codex.AdaptSessionEnd("ses_1", "proj_1", parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptSessionEnd() = %+v, codex.AdaptSessionEnd() = %+v, want equal", c, x)
	}
}

func TestAdapterParity_Compact(t *testing.T) {
	c := claude.AdaptCompact("ses_1", "proj_1", parityTS)
	x := codex.AdaptCompact("ses_1", "proj_1", parityTS)
	if !reflect.DeepEqual(c, x) {
		t.Errorf("claude.AdaptCompact() = %+v, codex.AdaptCompact() = %+v, want equal", c, x)
	}
}
