package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"mom/internal/project"
)

func newProjectMergeCmd() *cobra.Command {
	var from, into string
	var apply, preferDestination bool
	cmd := &cobra.Command{
		Use:   "merge",
		Short: "Preview or apply a merge into a user-selected project",
		Long:  "Move one exact stored project key into another. Dry-run by default. --apply creates a database backup and moves records atomically; memory IDs and content are preserved. --prefer-destination explicitly discards conflicting source config and abandons conflicting source active workstreams.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := openDB()
			if err != nil {
				return err
			}
			defer db.Close()
			p, err := project.PreviewMerge(cmd.Context(), db, from, into)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Project merge: %s -> %s\n", p.From, p.Into)
			for _, count := range p.Counts {
				fmt.Fprintf(out, "%s: %d\n", count.Table, count.Rows)
			}
			for _, conflict := range p.Conflicts {
				fmt.Fprintf(out, "conflict %s %q: source=%q destination=%q\n", conflict.Kind, conflict.Key, conflict.Source, conflict.Destination)
			}
			if !apply {
				fmt.Fprintln(out, "Dry run: no records moved. Pass --apply to merge; conflicts also require --prefer-destination.")
				return nil
			}
			p, err = project.ApplyMerge(cmd.Context(), db, from, into, preferDestination)
			if err != nil {
				if p.BackupPath != "" {
					fmt.Fprintf(cmd.ErrOrStderr(), "Pre-merge backup: %s\n", p.BackupPath)
				}
				return err
			}
			fmt.Fprintf(out, "Merged into %s. Backup: %s\n", p.Into, p.BackupPath)
			return nil
		},
	}
	cmd.Flags().StringVar(&from, "from", "", "exact stored source project key (see mom project list)")
	cmd.Flags().StringVar(&into, "into", "", "canonical destination project key selected by you")
	cmd.Flags().BoolVar(&apply, "apply", false, "back up the database and apply the merge")
	cmd.Flags().BoolVar(&preferDestination, "prefer-destination", false, "keep destination config and active workstreams when conflicts exist")
	return cmd
}
