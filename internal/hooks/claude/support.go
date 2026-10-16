// support.go holds small helpers shared across this package's hooks: the
// daemon call timeout, best-effort git branch detection, the §18
// recovery-journal fallback write used when the daemon is unreachable, and
// (as of mom-1ck.4) sendEvent — the one place that turns an
// internal/events.Event into a daemon "event" Request, shared by
// posttooluse.go, stop.go, sessionend.go, and precompact.go.
package claude

import (
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"strings"
	"time"

	"mom/internal/config"
	"mom/internal/daemon"
	"mom/internal/events"
	"mom/internal/project"
	"mom/internal/recovery"
)

// hookTimeout bounds how long a hook waits on the daemon over its Unix
// socket before treating it as unreachable and falling back to §18's
// recovery journal. Mirrors internal/mcp's defaultDaemonTimeout: a hook
// runs synchronously inline with the agent's turn, so it must never be
// allowed to hang — a couple of seconds is generous for a same-host round
// trip while still keeping the hook itself fast (§17).
const hookTimeout = 2 * time.Second

// detectBranch best-effort resolves the current git branch for cwd via
// `git rev-parse --abbrev-ref HEAD`. Any failure (cwd empty, not a git
// repo, git not installed, detached HEAD, ...) yields an empty string
// rather than an error: branch is optional metadata for session_start
// (internal/project.SessionStore.StartSession already tolerates an empty
// branch), never worth failing or blocking a hook over.
func detectBranch(cwd string) string {
	if strings.TrimSpace(cwd) == "" {
		return ""
	}
	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	branch := strings.TrimSpace(string(out))
	if branch == "" || branch == "HEAD" {
		// Detached HEAD: --abbrev-ref reports the literal string "HEAD",
		// which is not a usable branch name.
		return ""
	}
	return branch
}

// daemonUnavailableNotice is the single line RunSessionStart prints when
// the daemon is down and autostart could not bring it up. It is worded to
// be actionable rather than alarming: an agent reading it should know that
// recall is off for this session and that `mom doctor` explains why, not
// treat it as an error to work around.
const daemonUnavailableNotice = "[MOM] memory unavailable: daemon is not running and could not be started (run `mom doctor`)"

// writeRecoveryEvent best-effort records that a hook could not reach the
// daemon: a RecoveryEvent is appended under recoveryDir so the daemon can
// import it once it comes back. Per the fail-open contract,
// any failure here (including recoveryDir being empty, e.g. because
// config.NewPaths itself failed) is swallowed rather than surfaced — a
// hook has no safe channel back to the user, and must return success
// regardless.
//
// eventType must be an internal/events.EventType value, not a hook name.
// Callers pass string(ev.Type) for exactly this reason: recovery.toEvent
// rejects anything EventType.Valid() does not recognize, and a rejected
// event is counted as "unconvertible" and dropped on import. Passing hook
// names here previously discarded 92% of the journal on import —
// "post_tool_use" (1,528 events), "stop" (98) and "pre_compact" are not
// event types; the real ones are "edit"/"command"/"test"/"tool_failure",
// "turn_end" and "compact".
//
// payload carries the event's own fields — the tool name, the prompt
// text, the failure reason — and is merged with the hook's cwd rather
// than replacing it. Passing nil is legitimate for events that genuinely
// have no payload beyond their scope (session_start).
//
// Two details here exist because their absence was a real data-loss bug:
//
//   - The payload used to be dropped entirely: every recovery event was
//     written as {"cwd": ...} regardless of what the hook actually saw.
//     1,528 post_tool_use events were journaled that way with no tool
//     name and no arguments, which makes them useless for anything but
//     reconstructing a timeline — candidate extraction reads exactly the
//     fields that were being discarded.
//   - Project was never set, so every imported event landed with
//     project_id = "" and was invisible to project-scoped retrieval.
//     Detecting it here (in the hook, which knows the cwd) is the only
//     place it can be done accurately; the daemon reconstructs project
//     from the live request's cwd, but an imported recovery event has no
//     live request to reconstruct from.
func writeRecoveryEvent(recoveryDir, eventType, session, cwd string, payload map[string]interface{}) {
	if recoveryDir == "" {
		return
	}

	merged := make(map[string]interface{}, len(payload)+1)
	for k, v := range payload {
		merged[k] = v
	}
	if cwd != "" {
		merged["cwd"] = cwd
	}

	encoded, err := json.Marshal(merged)
	if err != nil {
		// An unmarshalable payload must not cost us the event itself:
		// fall back to recording scope only, which is strictly better
		// than dropping the write.
		encoded, err = json.Marshal(map[string]interface{}{"cwd": cwd})
		if err != nil {
			return
		}
	}

	_ = recovery.WriteEvent(recoveryDir, recovery.RecoveryEvent{
		Type:      eventType,
		Session:   session,
		Project:   detectProject(cwd),
		Timestamp: time.Now().UTC(),
		Payload:   encoded,
	})
}

// detectProject best-effort resolves cwd to a mom project key, returning
// "" when it cannot. Like detectBranch, this is optional metadata: a
// recovery event with no project is still worth journaling, so no failure
// here is worth propagating.
//
// This deliberately uses the git-remote-only DetectProjectKey rather than
// DetectProjectKeyWithFallback, which the daemon uses: the fallback path
// mints and stores a local: identity and therefore needs a database
// handle. A hook must stay cheap and DB-free, so a remoteless repository
// simply journals without a project here — exactly the behavior that
// existed before, and no worse.
func detectProject(cwd string) string {
	if strings.TrimSpace(cwd) == "" {
		return ""
	}
	key, err := project.DetectProjectKey(cwd)
	if err != nil {
		return ""
	}
	return key
}

// sendEvent marshals ev.Payload and sends it to the daemon as an "event"
// action Request (§8.1/§43), scoped by cwd/session (the daemon itself
// reconstructs project_id from cwd — see internal/daemon/dispatch.go's
// dispatchEvent — so ev.ProjectID, set by callers via the AdaptX
// constructors, does not need to travel over the wire and is discarded
// here). It reports true only when the daemon was actually reached AND
// accepted the event: a connectivity failure (TryContext's ok=false) and a
// reached-but-rejected event (a non-nil Response.Error, e.g. an invalid
// event type) both count as failure, so a caller can fall back to §18's
// recovery journal in either case exactly like sessionstart.go/
// userpromptsubmit.go already do for their own daemon calls.
func sendEvent(paths config.Paths, ev events.Event, agent, cwd, session string) bool {
	_, ok := sendEventResp(paths, ev, agent, cwd, session)
	return ok
}

// sendEventResp is sendEvent with the daemon's Response returned rather
// than discarded, for the one caller that acts on a field in it
// (posttooluse.go, which surfaces Response.Nudge). The Response is only
// meaningful when ok is true.
func sendEventResp(paths config.Paths, ev events.Event, agent, cwd, session string) (daemon.Response, bool) {
	payload, err := json.Marshal(ev.Payload)
	if err != nil {
		return daemon.Response{}, false
	}

	req := daemon.Request{
		Version:      daemon.CurrentVersion,
		Action:       daemon.ActionEvent,
		Agent:        agent,
		CWD:          cwd,
		Session:      session,
		EventType:    string(ev.Type),
		EventPayload: payload,
	}

	resp, ok := daemon.TryContext(context.Background(), paths.SocketPath, req, hookTimeout)
	if !ok {
		return daemon.Response{}, false
	}
	return resp, resp.Error == nil
}

// hookSpecificOutput is Claude Code's structured hook-output envelope. Only
// the fields mom uses are modeled.
type hookSpecificOutput struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

type hookOutput struct {
	HookSpecificOutput hookSpecificOutput `json:"hookSpecificOutput"`
}

// writeAdditionalContext emits text to stdout as context for the model,
// using the structured envelope Claude Code expects.
//
// PostToolUse, unlike SessionStart and UserPromptSubmit, does not treat
// bare stdout as context — it needs hookSpecificOutput.additionalContext —
// so this cannot be a plain Fprintln. A marshal failure is swallowed for
// the usual reason: the hook's real work is already done, and a
// broken envelope must not become a broken hook.
func writeAdditionalContext(stdout io.Writer, event, text string) {
	encoded, err := json.Marshal(hookOutput{
		HookSpecificOutput: hookSpecificOutput{HookEventName: event, AdditionalContext: text},
	})
	if err != nil {
		return
	}
	_, _ = stdout.Write(append(encoded, '\n'))
}

// sessionOpenBlock asks the daemon for the [MOM] block it builds for a
// session opening on cwd, returning "" when there is nothing to say or the
// daemon cannot be reached.
//
// This uses the read-only "session_block" action rather than
// "session_start". They return the same block, but session_start also
// INSERTs a sessions row, and SessionStore.StartSession is a plain INSERT
// — calling it twice for one session violates the primary key and fails.
// A caller that already has a session and just wants the block again
// (PreCompact) needs the half without the write.
func sessionOpenBlock(paths config.Paths, session, cwd string) string {
	req := daemon.Request{
		Version: daemon.CurrentVersion,
		Action:  daemon.ActionSessionBlock,
		Agent:   "claude",
		CWD:     cwd,
		Session: session,
		Branch:  detectBranch(cwd),
	}
	resp, ok := daemon.TryContext(context.Background(), paths.SocketPath, req, hookTimeout)
	if !ok || resp.Error != nil {
		return ""
	}
	return resp.Context
}
