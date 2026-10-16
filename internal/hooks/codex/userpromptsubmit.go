// userpromptsubmit.go implements Codex's UserPromptSubmit hook equivalent —
// "the most important hook": every user prompt is routed through the
// daemon's "context" action (project/component detection, ranking, and
// hard-budget rendering all already live behind that action) before the
// agent reasons about the prompt, and the rendered "[MOM]" block is emitted
// as additional context. The fail-open policy governs every failure path
// here: an unreachable daemon, a zero-result response, and malformed stdin
// must all look the same to Codex — no content, never an error.
//
// # Stdin/stdout contract
//
// Codex's real global hook wire format is not fully documented anywhere in
// this codebase, so stdin parsing still assumes the same shape
// internal/hooks/claude/userpromptsubmit.go assumes:
//
//	{"session_id": "...", "cwd": "...", "prompt": "..."}
//
// The stdout side is confirmed against Codex's published hook docs
// (developers.openai.com/codex/hooks): for UserPromptSubmit, plain text on
// stdout is accepted as context, and so is the
// hookSpecificOutput.additionalContext JSON envelope (support.go's
// writeAdditionalContext). This hook always writes the JSON envelope,
// never plain text and never nothing: on success it carries the daemon's
// rendered "[MOM]" block, and on every no-op path (no match, daemon down,
// malformed prompt) it carries an empty additionalContext rather than zero
// bytes. Codex's own docs say exit 0 with empty stdout is treated as
// success for this event too, but a build that does not honor that is
// exactly what motivated never leaving stdout empty here.
package codex

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"mom/internal/config"
	"mom/internal/daemon"
)

// userPromptSubmitInput is a permissive parse of UserPromptSubmit's
// stdin JSON — see this file's package doc comment for the field-set
// assumption.
type userPromptSubmitInput struct {
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
	Prompt    string `json:"prompt"`
}

// RunUserPromptSubmit implements the "mom hook codex user-prompt-submit"
// command body. It always returns nil: this hook must never block or fail
// prompt submission regardless of mom's own health. Every path writes a
// valid JSON envelope to stdout — see this file's package doc comment for
// why a daemon-unreachable or zero-result outcome still writes one, with
// an empty additionalContext, rather than nothing.
func RunUserPromptSubmit(stdin io.Reader, stdout, stderr io.Writer) error {
	// additionalContext defaults to "" and is written on every return path
	// via defer — see this file's package doc comment for why an
	// empty-content envelope beats writing nothing at all.
	var additionalContext string
	defer func() { writeAdditionalContext(stdout, "UserPromptSubmit", additionalContext) }()

	var in userPromptSubmitInput
	// Malformed/empty stdin decodes to the zero value (decode error
	// deliberately ignored); an empty Prompt is handled by the early
	// return below rather than ever reaching the daemon.
	_ = json.NewDecoder(stdin).Decode(&in)

	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return nil
	}

	paths, err := config.NewPaths()
	if err != nil {
		// No socket path to even try, no recovery dir to journal to;
		// fail open.
		return nil
	}

	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionContext,
		Agent:   "codex",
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

	// A structured protocol error or a zero-result render both mean
	// "nothing to inject" — additionalContext stays "" either way.
	if resp.Error != nil || resp.Context == "" {
		return nil
	}

	additionalContext = resp.Context
	return nil
}
