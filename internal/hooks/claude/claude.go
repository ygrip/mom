package claude

import (
	"github.com/spf13/cobra"
)

// NewCommand builds "mom hook claude", the Claude Code hook adapter
// command tree. Each lifecycle event Claude Code can invoke gets its own
// sub-subcommand (mom-1ck.2: session-start, user-prompt-submit; mom-1ck.4:
// post-tool-use, stop, session-end, pre-compact) rather than dispatching
// on an argument, matching how a Claude Code hooks config in settings.json
// names one full command per event.
func NewCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "claude",
		Short: "Claude Code hook adapter",
	}
	cmd.AddCommand(newSessionStartCmd())
	cmd.AddCommand(newUserPromptSubmitCmd())
	cmd.AddCommand(newPostToolUseCmd())
	cmd.AddCommand(newStopCmd())
	cmd.AddCommand(newSessionEndCmd())
	cmd.AddCommand(newPreCompactCmd())
	return cmd
}

// newSessionStartCmd wires "mom hook claude session-start" to
// RunSessionStart (sessionstart.go), reading Claude Code's SessionStart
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

// newUserPromptSubmitCmd wires "mom hook claude user-prompt-submit" to
// RunUserPromptSubmit (userpromptsubmit.go), reading Claude Code's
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

// newPostToolUseCmd wires "mom hook claude post-tool-use" to
// RunPostToolUse (posttooluse.go), reading Claude Code's PostToolUse hook
// JSON from the command's real stdin.
func newPostToolUseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "post-tool-use",
		Short: "Run the PostToolUse hook (cheap structured journaling of tool activity)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return RunPostToolUse(cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
}

// newStopCmd wires "mom hook claude stop" to RunStop (stop.go), reading
// Claude Code's Stop hook JSON from the command's real stdin.
func newStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Run the Stop hook (record turn outcome: files touched, test state)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return RunStop(cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
}

// newSessionEndCmd wires "mom hook claude session-end" to RunSessionEnd
// (sessionend.go), reading Claude Code's SessionEnd hook JSON from the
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

// newPreCompactCmd wires "mom hook claude pre-compact" to RunPreCompact
// (precompact.go), reading Claude Code's PreCompact hook JSON from the
// command's real stdin.
func newPreCompactCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pre-compact",
		Short: "Run the PreCompact hook (record that compaction occurred)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return RunPreCompact(cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
}
