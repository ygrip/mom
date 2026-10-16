package codex

import (
	"github.com/spf13/cobra"
)

// NewCommand builds "mom hook codex", the Codex hook adapter command
// tree (mom-1ck.5), mirroring internal/hooks/claude's "mom hook claude"
// tree: one sub-subcommand per lifecycle event Codex can invoke, each
// reading permissive JSON off the command's real stdin and calling the
// matching RunX function in this package.
//
// # Hook coverage and gaps (mom-1ck.5 acceptance criteria: "gaps
// documented")
//
// Codex CLI's actual global hook/plugin mechanism is not documented
// anywhere in this codebase in a way that can be verified right now —
// the same caveat internal/hooks/claude's own files flag for Claude
// Code's real wire format (see e.g. sessionstart.go's package doc
// comment there). Of Claude Code's six lifecycle hooks
// (MOM_IMPLEMENTATION_PLAN_v2.md §16: SessionStart, UserPromptSubmit,
// PostToolUse, Stop, SessionEnd, PreCompact), this package builds and
// wires an equivalent for four:
//
//   - session-start      -> RunSessionStart      (§16.1)
//   - user-prompt-submit -> RunUserPromptSubmit  (§16.2)
//   - post-tool-use      -> RunPostToolUse       (§16.3)
//   - session-end        -> RunSessionEnd        (§16.5)
//
// Two of Claude's six have no wired Codex equivalent here, and why:
//
//   - Stop (§16.4: "record turn outcome, files touched, test state,
//     unresolved failures; potentially enqueue candidate extraction").
//     Every coding CLI agent has *some* notion of a turn ending, but
//     nothing in this codebase confirms Codex exposes a distinct
//     end-of-turn lifecycle point separate from (a) the individual tool
//     calls PostToolUse already covers and (b) the eventual session end.
//     Rather than invent a turn boundary Codex may not actually surface,
//     §16.4's event constructor (AdaptTurnEnd, already present in
//     adapter.go) is left unwired to a command here until Codex's real
//     lifecycle surface is confirmed — post-tool-use and session-end
//     together still give the daemon a record of what happened during
//     the session even without a dedicated Stop hook.
//   - PreCompact (§16.6, itself hedged in the plan as "if the agent
//     supports compaction hooks"). There is no evidence available to
//     this codebase that Codex has a user-visible context-compaction
//     lifecycle event to hook at all, so AdaptCompact (already present
//     in adapter.go) is likewise left unwired here.
//
// Every daemon.Request built by the four wired RunX functions sets
// Agent: "codex" (vs. "claude") and is otherwise built identically to
// internal/hooks/claude's equivalents — same actions, same fields, the
// same fail-open-with-recovery-fallback behavior. That is what lets
// Codex sessions produce "the same internal events and the same project
// identity as Claude" (this task's acceptance criteria) with no
// Codex-specific memory format or store: project/session identity
// resolution happens entirely server-side in
// internal/daemon/dispatch.go, keyed only off Request.CWD/Session, never
// off Request.Agent.
func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "codex",
		Short: "Codex hook adapter",
	}
	cmd.AddCommand(newSessionStartCmd())
	cmd.AddCommand(newUserPromptSubmitCmd())
	cmd.AddCommand(newPostToolUseCmd())
	cmd.AddCommand(newSessionEndCmd())
	return cmd
}

// newSessionStartCmd wires "mom hook codex session-start" to
// RunSessionStart (sessionstart.go), reading Codex's assumed SessionStart
// hook JSON from the command's real stdin.
func newSessionStartCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "session-start",
		Short: "Run the SessionStart hook (register session, detect branch, recover state)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return RunSessionStart(cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
}

// newUserPromptSubmitCmd wires "mom hook codex user-prompt-submit" to
// RunUserPromptSubmit (userpromptsubmit.go), reading Codex's assumed
// UserPromptSubmit hook JSON from the command's real stdin.
func newUserPromptSubmitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "user-prompt-submit",
		Short: "Run the UserPromptSubmit hook (mandatory memory retrieval)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return RunUserPromptSubmit(cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
}

// newPostToolUseCmd wires "mom hook codex post-tool-use" to
// RunPostToolUse (posttooluse.go), reading Codex's assumed PostToolUse
// hook JSON from the command's real stdin.
func newPostToolUseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "post-tool-use",
		Short: "Run the PostToolUse hook (journal edits/commands/tests/errors/tool_failures/git)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return RunPostToolUse(cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
}

// newSessionEndCmd wires "mom hook codex session-end" to RunSessionEnd
// (sessionend.go), reading Codex's assumed SessionEnd hook JSON from the
// command's real stdin.
func newSessionEndCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "session-end",
		Short: "Run the SessionEnd hook (finalize the session)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return RunSessionEnd(cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
}
