package main

import (
	"os"

	"github.com/spf13/cobra"

	"mom/internal/daemon"
	"mom/internal/hooks/claude"
	"mom/internal/hooks/codex"
	"mom/internal/mcp"
	"mom/internal/version"
)

func main() {
	if err := newRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:     "mom",
		Short:   "Mom — local-first memory for coding agents",
		Version: version.String(),
	}

	root.AddCommand(daemon.NewCommand())
	root.AddCommand(newHookCmd())
	root.AddCommand(mcp.NewCommand())
	for _, cmd := range cliCommands() {
		root.AddCommand(cmd)
	}

	return root
}

func newHookCmd() *cobra.Command {
	hookCmd := &cobra.Command{
		Use:   "hook",
		Short: "Run a coding-agent lifecycle hook adapter",
	}
	hookCmd.AddCommand(claude.NewCommand())
	hookCmd.AddCommand(codex.NewCommand())
	return hookCmd
}
