// support.go holds small helpers shared by sessionstart.go,
// userpromptsubmit.go, posttooluse.go, and sessionend.go: the daemon call
// timeout, best-effort git branch detection, the recovery-journal fallback
// write these hooks use when the daemon is unreachable, and the JSON
// envelope SessionStart and UserPromptSubmit write to stdout.
//
// This is a deliberate byte-for-byte behavioral mirror of
// internal/hooks/claude/support.go (same 2-second hookTimeout, same git
// branch detection edge cases, same recovery-event shape): Mom's own
// daemon request/event model is harness-neutral, so nothing about "how a
// hook talks to the daemon" should differ between Claude and Codex. The
// one intentional difference between the two packages lives in each
// RunX function, not here — every daemon.Request this package's hooks
// build sets Agent: "codex" instead of "claude" (mom-1ck.5's acceptance
// criteria).
package codex

import (
	"encoding/json"
	"io"
	"os/exec"
	"strings"
	"time"

	"mom/internal/project"
	"mom/internal/recovery"
)

// hookTimeout bounds how long a hook waits on the daemon over its Unix
// socket before treating it as unreachable and falling back to §18's
// recovery journal. See internal/hooks/claude/support.go's hookTimeout
// doc comment for the full rationale — identical here.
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

// writeRecoveryEvent best-effort records that a hook could not reach the
// daemon: a RecoveryEvent is appended under recoveryDir so the daemon can
// import it once it comes back. Per the fail-open contract,
// any failure here (including recoveryDir being empty, e.g. because
// config.NewPaths itself failed) is swallowed rather than surfaced — a
// hook has no safe channel back to the user, and must return success
// regardless.
//
// Mirrors internal/hooks/claude/support.go's function of the same name;
// see it for why payload and Project are carried rather than dropped, and
// for the EventType.Valid() constraint on eventType.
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

// hookSpecificOutput is Codex's structured hook-output envelope, confirmed
// against developers.openai.com/codex/hooks: for SessionStart and
// UserPromptSubmit, Codex accepts plain-text stdout as context, but also
// accepts (and always correctly parses) this JSON shape — the same one
// internal/hooks/claude/support.go already uses for Claude's PostToolUse.
// Only the fields mom uses are modeled.
type hookSpecificOutput struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

type hookOutput struct {
	HookSpecificOutput hookSpecificOutput `json:"hookSpecificOutput"`
}

// writeAdditionalContext emits text to stdout as context for the model,
// using the structured envelope Codex's docs confirm SessionStart and
// UserPromptSubmit both accept. Used unconditionally, even when text is ""
// (nothing to say): stdout must never be literally empty, since an
// empty-stdout success path is exactly what one Codex build was observed to
// reject outright rather than treat as a no-op. A marshal failure is
// swallowed for the usual reason: the hook's real work is already done, and
// a broken envelope must not become a broken hook.
func writeAdditionalContext(stdout io.Writer, event, text string) {
	encoded, err := json.Marshal(hookOutput{
		HookSpecificOutput: hookSpecificOutput{HookEventName: event, AdditionalContext: text},
	})
	if err != nil {
		return
	}
	_, _ = stdout.Write(append(encoded, '\n'))
}

// detectProject best-effort resolves cwd to a mom project key, returning
// "" when it cannot. Mirrors internal/hooks/claude/support.go's
// detectProject, including its deliberate use of the DB-free
// DetectProjectKey.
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
