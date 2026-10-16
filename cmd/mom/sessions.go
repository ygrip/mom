// sessions.go wires "mom sessions" (mom-bbw.14) and "mom workstreams"
// (mom-bbw.14), both listing real data for the current project.
//
//   - "mom sessions" lists every session for the current project via the
//     internal/project.SessionStore.List query added by mom-zd5 (the
//     original mom-bbw.14 stub predates that method).
//   - "mom workstreams" lists every workstream for the current project via
//     internal/workstream.Store.List, which has existed since mom-7gy.8 —
//     the original mom-bbw.14 stub predates the workstreams table itself
//     and was never revisited once it landed.
package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"mom/internal/project"
	"mom/internal/workstream"
)

// newSessionsCmd builds "mom sessions": list sessions for the current
// project, most recently started first.
func newSessionsCmd() *cobra.Command {
	var dirFlag string

	cmd := &cobra.Command{
		Use:   "sessions",
		Short: "List recorded sessions",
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

			store := project.NewSessionStore(sqlDB)
			sessions, err := store.List(ctx, projectKey)
			if err != nil {
				return fmt.Errorf("list sessions: %w", err)
			}

			out := cmd.OutOrStdout()
			if len(sessions) == 0 {
				fmt.Fprintln(out, "No sessions recorded for this project.")
				return nil
			}

			for _, s := range sessions {
				branch := "(no branch)"
				if s.Branch.Valid && s.Branch.String != "" {
					branch = s.Branch.String
				}
				ended := "(active)"
				if s.EndedAt.Valid {
					ended = s.EndedAt.Time.Format("2006-01-02 15:04:05")
				}
				fmt.Fprintf(out, "%s  [%s]  %s  agent=%s  branch=%s  started=%s  ended=%s\n",
					s.ID, s.Status, s.ProjectID, s.Agent, branch,
					s.StartedAt.Format("2006-01-02 15:04:05"), ended)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&dirFlag, "dir", "", "run as if invoked from this directory instead of the current working directory")
	return cmd
}

// newWorkstreamsCmd builds "mom workstreams": list workstreams for the
// current project, most recently updated first.
func newWorkstreamsCmd() *cobra.Command {
	var dirFlag string

	cmd := &cobra.Command{
		Use:   "workstreams",
		Short: "List workstreams",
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

			store := workstream.NewStore(sqlDB)
			list, err := store.List(ctx, projectKey)
			if err != nil {
				return fmt.Errorf("list workstreams: %w", err)
			}

			out := cmd.OutOrStdout()
			if len(list) == 0 {
				fmt.Fprintln(out, "No workstreams for this project.")
				return nil
			}

			for _, w := range list {
				branch := "(no branch)"
				if w.Branch.Valid && w.Branch.String != "" {
					branch = w.Branch.String
				}
				goal := "(no goal set)"
				if w.Goal.Valid && w.Goal.String != "" {
					goal = w.Goal.String
				}
				fmt.Fprintf(out, "%s  [%s]  branch=%s  goal=%s\n", w.ID, w.Status, branch, goal)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&dirFlag, "dir", "", "run as if invoked from this directory instead of the current working directory")
	return cmd
}
