// project.go wires "mom project set"/"mom project unset": per-project config
// overrides, stored centrally in mom's own DB rather than in any file inside
// the project's repository (MOM_IMPLEMENTATION_PLAN_v2.md §41); and
// "mom project list": every distinct project mom holds memory for
// (internal/memory.Store.ListProjects), so an agent knows what --project
// value to pass "mom search"/"mom context" for a project other than the
// current one.
package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"mom/internal/memory"
	"mom/internal/project"
)

// newProjectCmd builds the "mom project" command group.
func newProjectCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "project",
		Short: "Manage per-project config overrides",
	}
	cmd.AddCommand(newProjectListCmd(), newProjectSetCmd(), newProjectUnsetCmd(), newProjectMergeCmd())
	return cmd
}

// newProjectListCmd builds "mom project list": every distinct project mom
// holds memory for, most recently active first — the --project values
// "mom search"/"mom context" accept to query a project other than the
// current one.
func newProjectListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List every distinct project mom holds memory for",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			projects, err := memory.NewStore(sqlDB).ListProjects(ctx)
			if err != nil {
				return fmt.Errorf("project list: %w", err)
			}

			if len(projects) == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "mom: no projects seen yet (no memory has a project scope set)")
				return nil
			}

			out := cmd.OutOrStdout()
			for _, p := range projects {
				fmt.Fprintf(out, "%s", p.ProjectID)
				if p.Organization != "" {
					fmt.Fprintf(out, "  (%s)", p.Organization)
				}
				fmt.Fprintf(out, "  %d memories, last activity %s\n",
					p.MemoryCount, p.LastActivity.UTC().Format(time.RFC3339))
			}
			return nil
		},
	}
}

// newProjectSetCmd builds "mom project set <project_key> <key> <value>",
// e.g. "mom project set github.com/ygrip/testara context.max_memories 2".
func newProjectSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <project_key> <key> <value>",
		Short: "Set a per-project config override",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			projectKey, key, value := args[0], args[1], args[2]

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			store := project.NewConfigOverrideStore(sqlDB)
			if err := store.Set(ctx, projectKey, key, value); err != nil {
				return err
			}

			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s = %s\n", projectKey, key, value)
			return nil
		},
	}
}

// newProjectUnsetCmd builds "mom project unset <project_key> <key>",
// reverting that project back to the global config value for key.
func newProjectUnsetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "unset <project_key> <key>",
		Short: "Remove a per-project config override, falling back to global config",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			projectKey, key := args[0], args[1]

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			store := project.NewConfigOverrideStore(sqlDB)
			if err := store.Unset(ctx, projectKey, key); err != nil {
				return err
			}

			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s reverted to global config\n", projectKey, key)
			return nil
		},
	}
}
