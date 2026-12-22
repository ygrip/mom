// sessionstart.go implements Codex's SessionStart hook equivalent: register
// the session with mom's daemon (agent, project, branch) and, if the
// daemon cannot be reached, fall back to the recovery journal — but never
// fail or block Codex from starting either way.
//
// # Stdin/stdout contract
//
// Codex's real global hook wire format is not fully documented anywhere in
// this codebase, so stdin parsing still assumes the same shape
// internal/hooks/claude/sessionstart.go assumes for Claude Code, since
// mom's internal request/event model is harness-neutral anyway:
//
//	{"session_id": "...", "cwd": "..."}
//
// Parsing is deliberately permissive: unknown fields are ignored and
// missing fields decode to their zero value.
//
// The stdout side is confirmed against Codex's published hook docs
// (developers.openai.com/codex/hooks): SessionStart accepts plain text or
// the hookSpecificOutput.additionalContext JSON envelope (support.go's
// writeAdditionalContext). This hook always writes that envelope — carrying
// the daemon's session-open block when there is one, empty otherwise — never
// plain text, and never zero bytes.
package codex

import (
	"context"
	"encoding/json"
	"io"

	"mom/internal/config"
	"mom/internal/daemon"
)

// sessionStartInput is a permissive parse of SessionStart's stdin JSON —
// see this file's package doc comment for the field-set assumption.
type sessionStartInput struct {
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
}

// RunSessionStart implements the "mom hook codex session-start" command
// body. It always returns nil: a SessionStart hook must never block or
// fail Codex's startup regardless of mom's own health. Every path writes
// the JSON envelope — see this file's package doc comment for why that
// beats writing nothing.
func RunSessionStart(stdin io.Reader, stdout, stderr io.Writer) error {
	sessionBlock := ""
	defer func() { writeAdditionalContext(stdout, "SessionStart", sessionBlock) }()

	var in sessionStartInput
	// A malformed or empty stdin payload decodes to the zero value here
	// (the decode error is deliberately ignored, not propagated): an
	// empty Session/CWD is still handled safely below.
	_ = json.NewDecoder(stdin).Decode(&in)

	paths, err := config.NewPaths()
	if err != nil {
		// Nowhere left to even record a recovery event; fail open and
		// let Codex continue regardless.
		return nil
	}

	// Start the daemon if it is not running, same as the Claude twin.
	// Unlike that twin, a failure here carries no failure notice: Claude's
	// notice exists specifically because Claude Code injects SessionStart
	// stdout as literal context text, which this hook's JSON envelope does
	// not attempt to replicate. A failed start still leaves the
	// recovery-journal path below intact.
	cfg, err := config.LoadDefault()
	if err != nil {
		defaults := config.DefaultConfig()
		cfg = &defaults
	}
	daemon.EnsureRunning(paths, cfg)

	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionSessionStart,
		Agent:   "codex",
		CWD:     in.CWD,
		Session: in.SessionID,
		Branch:  detectBranch(in.CWD),
	}

	// TryContext's ok=false is a connectivity failure only — see
	// internal/hooks/claude/sessionstart.go's identical comment for the
	// full reasoning, which applies here unchanged.
	resp, ok := daemon.TryContext(context.Background(), paths.SocketPath, req, hookTimeout)
	if !ok {
		writeRecoveryEvent(paths.RecoveryDir, "session_start", in.SessionID, in.CWD, nil)
		return nil
	}
	if resp.Error == nil {
		sessionBlock = resp.Context
	}

	return nil
}
