package mcp

import (
	"fmt"

	"github.com/spf13/cobra"

	"mom/internal/config"
	"mom/internal/daemon"
)

// NewCommand wires "mom mcp": resolve the standard mom paths (for the
// daemon's Unix socket), then run the stdio MCP server (server.go) against
// the command's real stdin/stdout until EOF or the command's context is
// canceled.
func NewCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Run the mom MCP server over stdio",
		RunE: func(cmd *cobra.Command, args []string) error {
			paths, err := config.NewPaths()
			if err != nil {
				return fmt.Errorf("mcp: resolve mom paths: %w", err)
			}

			srv := NewServer(cmd.InOrStdin(), cmd.OutOrStdout(), paths.SocketPath)
			srv.ensureDaemon = func() {
				cfg, err := config.LoadDefault()
				if err != nil {
					defaults := config.DefaultConfig()
					cfg = &defaults
				}
				daemon.EnsureRunning(paths, cfg)
			}
			return srv.Run(cmd.Context())
		},
	}
}
