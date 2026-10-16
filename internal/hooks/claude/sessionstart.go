// sessionstart.go implements the Claude Code SessionStart hook
// (MOM_IMPLEMENTATION_PLAN_v2.md §16.1): register the session with mom's
// daemon (agent, project, branch) and, if the daemon cannot be reached,
// fall back to §18's recovery journal — but never fail or block Claude
// Code from starting either way (§17's "hook must execute" vs. "Mom must
// succeed" distinction).
//
// # Stdin/stdout contract (CONFIRMED — mom-1ck.8)
//
// Verified against https://code.claude.com/docs/en/hooks: Claude Code
// invokes SessionStart with a JSON object on stdin including
// session_id, transcript_path, cwd, permission_mode, hook_event_name,
// and source ("startup"/"resume"/"clear"/"compact"/"fork"). This hook's
// {"session_id": "...", "cwd": "..."} subset matches exactly — no field
// rename needed. Parsing remains deliberately permissive: unknown fields
// (transcript_path, source, permission_mode, ...) are ignored and
// missing fields decode to their zero value, so this hook tolerates the
// full real shape without needing every field.
//
// # Autostart and the one line this hook is allowed to print
//
// SessionStart is where mom starts its own daemon (config.DaemonConfig.
// Autostart) — once per session is the cheap place to do it, and
// every later hook in the session then finds a live socket. See
// internal/daemon/autostart.go for why the attempt is rate-limited.
//
// # What this hook prints
//
// Claude Code injects SessionStart stdout as context, and this hook uses
// that in two ways.
//
// On the success path it prints the daemon's session-open "[MOM]" block
// when there is one: the project key, the active workstream handoff, the
// project's most recent memories, and any candidates awaiting review.
// Session start is the one moment where retrieval cannot rank anything —
// there is no prompt yet — so this block is assembled structurally
// instead, and it is the first thing the agent sees. mom's hooks are
// otherwise held to "no significant model-visible output"; this is a
// deliberate departure,
// because a memory system that waits to be asked is one that mostly does
// not get asked.
//
// When the daemon is down and could not be started, it prints a single
// line saying so. That exists because the alternative was demonstrated in
// practice — mom's daemon stopped and, with fail-open silence on every
// hook, nothing surfaced it for a week while 1,799 events piled up
// unimported in the recovery journal. A dead memory system that says
// nothing is indistinguishable from a memory system with nothing to say,
// and that ambiguity is worth one line to remove.
package claude

import (
	"context"
	"encoding/json"
	"fmt"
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

// RunSessionStart implements the "mom hook claude session-start" command
// body. It always returns nil: per §17, a SessionStart hook must never
// block or fail Claude Code's startup regardless of mom's own health.
func RunSessionStart(stdin io.Reader, stdout, stderr io.Writer) error {
	var in sessionStartInput
	// A malformed or empty stdin payload decodes to the zero value here
	// (the decode error is deliberately ignored, not propagated): an
	// empty Session/CWD is still handled safely below. project/config/
	// daemon are all left untouched by a bad payload; nothing here can
	// panic on a nil or garbage stdin.
	_ = json.NewDecoder(stdin).Decode(&in)

	paths, err := config.NewPaths()
	if err != nil {
		// Nowhere left to even record a recovery event; fail open and
		// let Claude Code continue regardless (§17).
		return nil
	}

	// A config that will not load must not stop the daemon from starting:
	// autostart defaults to true, so falling back to the defaults here
	// keeps a corrupt config.toml from silently disabling memory entirely.
	cfg, err := config.LoadDefault()
	if err != nil {
		defaults := config.DefaultConfig()
		cfg = &defaults
	}

	if !daemon.EnsureRunning(paths, cfg) {
		// The only model-visible output this hook ever produces — see the
		// package doc for why this one case earns it.
		fmt.Fprintln(stdout, daemonUnavailableNotice)
		writeRecoveryEvent(paths.RecoveryDir, "session_start", in.SessionID, in.CWD, nil)
		return nil
	}

	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionSessionStart,
		Agent:   "claude",
		CWD:     in.CWD,
		Session: in.SessionID,
		Branch:  detectBranch(in.CWD),
	}

	// TryContext's ok=false is a connectivity failure only (no daemon
	// listening, refused, or timed out) — see its doc comment — which is
	// exactly the condition under which §18's recovery journal applies.
	// ok=true with a protocol-level Response.Error (e.g. an empty
	// Session the daemon rejects) means the daemon was reached and had
	// nothing to recover from; there is nothing further this hook can or
	// should do about that.
	resp, ok := daemon.TryContext(context.Background(), paths.SocketPath, req, hookTimeout)
	if !ok {
		writeRecoveryEvent(paths.RecoveryDir, "session_start", in.SessionID, in.CWD, nil)
		return nil
	}

	// The session-open block, built by the daemon's
	// buildSessionOpenBlock. An empty Context is the normal outcome for a
	// project mom has nothing on file for, and a structured Response.Error
	// means the daemon was reached but declined the request — neither is
	// worth saying anything about, so both stay silent.
	if resp.Error == nil && resp.Context != "" {
		fmt.Fprintln(stdout, resp.Context)
	}

	return nil
}
