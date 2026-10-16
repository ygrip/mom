// sessionend.go implements Codex's SessionEnd hook equivalent
// (MOM_IMPLEMENTATION_PLAN_v2.md §16.5): finalize the session with mom's
// daemon and, if the daemon cannot be reached, fall back to §18's
// recovery journal — but never fail or block Codex from exiting either
// way (§17).
//
// # Stdin contract (ASSUMPTION — flagged for verification, same caveat as
// this package's other hooks)
//
// This assumes stdin is one JSON object:
//
//	{"session_id": "...", "cwd": "..."}
//
// parsed permissively the same way this package's other hooks are.
package codex

import (
	"context"
	"encoding/json"
	"io"

	"mom/internal/config"
	"mom/internal/daemon"
)

// sessionEndInput is a permissive parse of SessionEnd's stdin JSON — see
// this file's package doc comment for the field-set assumption.
type sessionEndInput struct {
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
}

// RunSessionEnd implements the "mom hook codex session-end" command
// body. It always returns nil: per §17, a SessionEnd hook must never
// block or fail Codex's exit regardless of mom's own health.
func RunSessionEnd(stdin io.Reader, stdout, stderr io.Writer) error {
	var in sessionEndInput
	// A malformed or empty stdin payload decodes to the zero value here
	// (the decode error is deliberately ignored, not propagated).
	_ = json.NewDecoder(stdin).Decode(&in)

	paths, err := config.NewPaths()
	if err != nil {
		return nil
	}

	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionSessionEnd,
		Agent:   "codex",
		CWD:     in.CWD,
		Session: in.SessionID,
	}

	// TryContext's ok=false is a connectivity failure only. A connected
	// daemon that answers with a protocol error (e.g. ending a session
	// that was never started) is not a recovery case: the daemon was
	// reached and had nothing to recover from.
	if _, ok := daemon.TryContext(context.Background(), paths.SocketPath, req, hookTimeout); !ok {
		writeRecoveryEvent(paths.RecoveryDir, "session_end", in.SessionID, in.CWD, nil)
	}

	return nil
}
