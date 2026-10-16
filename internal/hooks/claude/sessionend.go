// sessionend.go implements the Claude Code SessionEnd hook
// (MOM_IMPLEMENTATION_PLAN_v2.md §16.5): finalize the session two
// independent ways — journal an EventSessionEnd via the daemon's "event"
// action (AdaptSessionEnd), and finalize the session row itself via the
// daemon's existing "session_end" action (a thin wrapper over
// internal/project.SessionStore.EndSession, already implemented by
// mom-7gy.2/mom-1ck.2's dispatchSessionEnd — this file reuses it rather
// than reimplementing session finalization). Both are attempted
// regardless of whether the other succeeds; if either fails, §18's
// recovery journal records it. §17's fail-open policy still governs: this
// hook always returns nil, and can never block Claude Code from ending
// the session.
//
// Full metadata-flush/workstream-state-save/candidate-processing-queue
// responsibilities §16.5 also lists are out of scope for this task (no
// such mechanism exists yet to call into, and inventing one would mean
// touching internal/project or internal/events, both off limits here);
// this file covers exactly the two daemon calls described above.
//
// # Stdin/stdout contract (CONFIRMED — mom-1ck.8)
//
// Verified against https://code.claude.com/docs/en/hooks: Claude Code
// invokes SessionEnd with session_id, hook_event_name, cwd, and a
// "reason" field ("clear"/"logout"/"prompt_input_exit"/
// "bypass_permissions_disabled"/"other") this hook does not need — only
// session_id/cwd matter for its two daemon calls. This hook's
// {"session_id": "...", "cwd": "..."} subset matches exactly, parsed
// permissively the same way sessionstart.go's input is.
package claude

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"mom/internal/config"
	"mom/internal/daemon"
)

// sessionEndInput is a permissive parse of SessionEnd's stdin JSON — see
// this file's package doc comment for the field-set assumption.
type sessionEndInput struct {
	SessionID string `json:"session_id"`
	CWD       string `json:"cwd"`
}

// RunSessionEnd implements the "mom hook claude session-end" command
// body. It always returns nil: per §17, this hook must never block or
// fail Claude Code's shutdown regardless of mom's own health.
func RunSessionEnd(stdin io.Reader, stdout, stderr io.Writer) error {
	var in sessionEndInput
	// A malformed or empty stdin payload decodes to the zero value here
	// (the decode error is deliberately ignored, not propagated); an
	// empty Session/CWD is still handled safely by both calls below.
	_ = json.NewDecoder(stdin).Decode(&in)

	paths, err := config.NewPaths()
	if err != nil {
		// Nowhere left to even record a recovery event; fail open (§17).
		return nil
	}

	ev := AdaptSessionEnd(in.SessionID, "", time.Now())
	eventOK := sendEvent(paths, ev, "claude", in.CWD, in.SessionID)

	finalizeReq := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionSessionEnd,
		Agent:   "claude",
		CWD:     in.CWD,
		Session: in.SessionID,
	}
	// Mirrors sendEvent's own "reached AND accepted" success criterion:
	// TryContext's ok is connectivity-only, so a reached-but-rejected
	// session_end (e.g. no matching session row, per
	// internal/project.SessionStore.EndSession's ErrNotFound) also counts
	// as a failure worth recovering from.
	finalizeResp, finalizeOK := daemon.TryContext(context.Background(), paths.SocketPath, finalizeReq, hookTimeout)
	sessionEndOK := finalizeOK && finalizeResp.Error == nil

	if !eventOK || !sessionEndOK {
		writeRecoveryEvent(paths.RecoveryDir, string(ev.Type), in.SessionID, in.CWD, ev.Payload)
	}
	return nil
}
