package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"mom/internal/memory"
	"mom/internal/project"
)

type knowsFlags struct {
	project   string
	status    string
	limit     int
	pageToken string
	dir       string
}

// newKnowsCmd builds "mom knows", a direct-to-DB browsable listing of every
// lifecycle status in a project.
func newKnowsCmd() *cobra.Command {
	var flags knowsFlags
	cmd := &cobra.Command{
		Use:   "knows",
		Short: "Browse stored memories",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			pageTokenSet := cmd.Flags().Changed("page-token")
			if pageTokenSet && (cmd.Flags().Changed("project") || cmd.Flags().Changed("status") || cmd.Flags().Changed("limit")) {
				return fmt.Errorf("knows: --page-token cannot be combined with --project, --status, or --limit")
			}
			if pageTokenSet && strings.TrimSpace(flags.pageToken) == "" {
				return fmt.Errorf("knows: --page-token cannot be empty")
			}

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			store := memory.NewStore(sqlDB)
			request := memory.BrowseRequest{}
			explicitProject := cmd.Flags().Changed("project")
			if pageTokenSet {
				request.PageToken = flags.pageToken
			} else {
				projectID := flags.project
				if !explicitProject {
					projectID, err = currentProjectKey(ctx, sqlDB, flags.dir)
					if err != nil {
						return err
					}
				} else {
					if strings.TrimSpace(projectID) == project.AllProjects {
						return fmt.Errorf(`knows: browses one project at a time; "*" (all projects) is only supported by search`)
					}
					projectID, _, err = resolveProjectFlag(ctx, sqlDB, projectID)
					if err != nil {
						return fmt.Errorf("knows: %w", err)
					}
				}
				if flags.status != "all" {
					status := memory.Status(flags.status)
					if !status.Valid() {
						return fmt.Errorf("knows: unknown --status %q", flags.status)
					}
					request.Status = &status
				}
				if flags.limit <= 0 {
					return fmt.Errorf("knows: --limit must be positive")
				}
				request.ProjectID = projectID
				request.Limit = flags.limit
			}

			page, err := store.Browse(ctx, request)
			if err != nil {
				return fmt.Errorf("knows: %w", err)
			}
			if len(page.Items) == 0 {
				if explicitProject && !pageTokenSet {
					if note, ok := projectSuggestionNote(ctx, sqlDB, request.ProjectID); ok {
						fmt.Fprintln(cmd.ErrOrStderr(), note)
					}
				}
				fmt.Fprintln(cmd.OutOrStdout(), "No memories found.")
				return nil
			}

			out := cmd.OutOrStdout()
			for _, item := range page.Items {
				fmt.Fprintf(out, "%s  %s  [%s]\n", item.ID, item.Title, item.Status)
			}
			if page.NextPage != "" {
				fmt.Fprintf(out, "next_page: %s\n", page.NextPage)
			}
			if page.PreviousPage != "" {
				fmt.Fprintf(out, "previous_page: %s\n", page.PreviousPage)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&flags.project, "project", "", "browse this project (and only it) instead of the current project; \"*\" is not accepted")
	cmd.Flags().StringVar(&flags.status, "status", "all", "lifecycle status: all (default), candidate, verified, active, superseded, deprecated, invalidated, or disputed")
	cmd.Flags().IntVar(&flags.limit, "limit", 5, "maximum memories per page")
	cmd.Flags().StringVar(&flags.pageToken, "page-token", "", "opaque page token from a prior mom knows response")
	cmd.Flags().StringVar(&flags.dir, "dir", "", "run as if invoked from this directory instead of the current working directory")
	return cmd
}
