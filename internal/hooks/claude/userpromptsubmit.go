// userpromptsubmit.go implements the Claude Code UserPromptSubmit hook
// (MOM_IMPLEMENTATION_PLAN_v2.md §16.2) — "the most important hook":
// every user prompt is routed through the daemon's "context" action
// (project/component detection, ranking, and hard-budget rendering all
// already live behind that action — see internal/daemon/dispatch.go's
// dispatchContext) before the agent reasons about the prompt, and the
// rendered "[MOM]" block is emitted as additional context. §17's
// fail-open policy governs every failure path here: an unreachable
// daemon, a zero-result response, and malformed stdin must all look the
// same to Claude Code — silence, never an error.
//
// # Stdin/stdout contract (CONFIRMED — mom-1ck.8)
//
// Verified against https://code.claude.com/docs/en/hooks and independently
// cross-checked real captured payloads: Claude Code invokes
// UserPromptSubmit with a JSON object on stdin including session_id,
// transcript_path, cwd, permission_mode, hook_event_name, and — the field
// that mattered most to verify — a top-level "prompt" field carrying the
// literal prompt text (not "user_input" or any other name). This hook's
// {"session_id": "...", "cwd": "...", "prompt": "..."} subset matches
// exactly, parsed permissively the same way sessionstart.go's input is
// (unknown fields ignored, missing fields left at zero value).
//
// Output is also confirmed correct: Claude Code documents plain-text
// stdout as valid for UserPromptSubmit ("Claude Code adds plain-text
// stdout as context that Claude can see and act on"), alongside an
// optional structured hookSpecificOutput envelope used only for
// allow/deny decision control this hook never needs (it never blocks a
// prompt). Plain stdout, as written here, is the correct and sufficient
// contract — no envelope change needed.
package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"mom/internal/config"
	"mom/internal/daemon"
)

// userPromptSubmitInput is a permissive parse of UserPromptSubmit's stdin
// JSON — see this file's package doc comment for the field-set
// assumption.
type userPromptSubmitInput struct {
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
	Prompt    string `json:"prompt"`
}

// RunUserPromptSubmit implements the "mom hook claude user-prompt-submit"
// command body. It always returns nil: per §17, this hook must never
// block or fail prompt submission regardless of mom's own health, and per
// this task's acceptance criteria a daemon-unreachable or zero-result
// outcome must yield empty (never malformed) stdout.
func RunUserPromptSubmit(stdin io.Reader, stdout, stderr io.Writer) error {
	var in userPromptSubmitInput
	// Malformed/empty stdin decodes to the zero value (decode error
	// deliberately ignored); an empty Prompt is handled by the early
	// return below rather than ever reaching the daemon, so a bad
	// payload can neither panic nor produce misleading output.
	_ = json.NewDecoder(stdin).Decode(&in)

	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil
	}

	paths, err := config.NewPaths()
	if err != nil {
		// No socket path to even try, no recovery dir to journal to;
		// fail open with empty stdout (§17).
		return nil
	}

	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionContext,
		Agent:   "claude",
		CWD:     in.CWD,
		Session: in.SessionID,
		Prompt:  prompt,
	}

	resp, ok := daemon.TryContext(context.Background(), paths.SocketPath, req, hookTimeout)
	if !ok {
		// Built through AdaptPrompt so the recovered event has exactly
		// the shape the daemon would have journaled itself, rather than a
		// hand-rolled payload that drifts from it.
		ev := AdaptPrompt(in.SessionID, "", prompt, time.Now())
		writeRecoveryEvent(paths.RecoveryDir, string(ev.Type), in.SessionID, in.CWD, ev.Payload)
		return nil
	}

	// A structured protocol error (e.g. dispatchContext's own
	// non-empty-prompt guard) or a zero-result render (§13.2: "no
	// relevant memory" is a success, not an error) both mean "nothing to
	// inject" — stdout stays empty either way, never an error message
	// that could confuse the harness.
	if resp.Error != nil || resp.Context == "" {
		return nil
	}

	fmt.Fprintln(stdout, resp.Context)
	return nil
}
