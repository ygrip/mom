// handoff.go wires "mom handoff" (mom-n2k.2, MOM_IMPLEMENTATION_PLAN_v2.md
// §55): a structured summary of the current project's active workstream,
// derived purely from stored state (no transcript pasting required to move
// from one coding agent to another). Direct-to-DB like every other command
// in this package — no daemon required. The actual view is built by
// internal/workstream.BuildHandoff, shared with the future MCP mom_handoff
// tool so both surfaces render identical output from the same state.
package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"mom/internal/project"
	"mom/internal/workstream"
)

// newHandoffCmd builds "mom handoff".
func newHandoffCmd() *cobra.Command {
	var dirFlag string

	cmd := &cobra.Command{
		Use:   "handoff",
		Short: "Print a structured handoff summary for the current project and branch",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			projectKey, err := currentProjectKey(ctx, sqlDB, dirFlag)
			if err != nil {
				return err
			}

			dir := dirFlag
			if dir == "" {
				dir, err = os.Getwd()
				if err != nil {
					return fmt.Errorf("resolve working directory: %w", err)
				}
			}
			// Best-effort: a non-git directory (or detached HEAD) has no branch,
			// and that is a legitimate state, not a failure -- it yields a
			// project-only handoff ("no active workstream"), mirroring
			// workstreamset.go's identical treatment of project.CurrentBranch.
			branch, _ := project.CurrentBranch(dir)

			h, err := workstream.BuildHandoff(ctx, sqlDB, projectKey, branch)
			if err != nil {
				return fmt.Errorf("build handoff: %w", err)
			}

			fmt.Fprint(cmd.OutOrStdout(), h.Format())
			return nil
		},
	}

	cmd.Flags().StringVar(&dirFlag, "dir", "", "run as if invoked from this directory instead of the current working directory")
	return cmd
}
