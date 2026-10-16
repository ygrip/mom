// candidates.go implements "mom candidates", "mom candidate approve", and
// "mom candidate reject" (mom-u2z.5, MOM_IMPLEMENTATION_PLAN_v2.md
// §21.5/§26): the manual review surface over candidate memories created by
// internal/candidate's boundary extraction (mom-u2z.1) and promoted
// automatically by some of the five §21 paths (mom-u2z.2), leaving the
// rest to a human.
//
// Approve promotes candidate -> verified -> active via the same
// memory.Store.TransitionStatus every other promotion path uses (no new
// lifecycle logic). Reject transitions candidate -> invalidated (the
// existing terminal status this package's lifecycle.go doc reuses for
// "rejected" outcomes — see internal/memory/lifecycle.go's package doc)
// and never touches memory_evidence: TransitionStatus only updates the
// memories row, so evidence attached to a rejected candidate remains
// queryable via Store.Get exactly as it was before rejection.
package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"mom/internal/memory"
	"mom/internal/retrieval"
)

// newCandidatesCmd builds "mom candidates": list candidate memories for the
// current project, showing scope and evidence for review.
func newCandidatesCmd() *cobra.Command {
	var dirFlag string

	cmd := &cobra.Command{
		Use:   "candidates",
		Short: "List candidate memories awaiting review",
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

			store := memory.NewStore(sqlDB)
			candidateStatus := memory.StatusCandidate
			list, err := store.List(ctx, memory.Filter{
				ProjectID: &projectKey,
				Status:    &candidateStatus,
			})
			if err != nil {
				return fmt.Errorf("list candidates: %w", err)
			}

			out := cmd.OutOrStdout()
			if len(list) == 0 {
				fmt.Fprintln(out, "No candidates awaiting review.")
				return nil
			}

			for _, m := range list {
				full, err := store.Get(ctx, m.ID)
				if err != nil {
					return fmt.Errorf("get candidate %q: %w", m.ID, err)
				}

				fmt.Fprintf(out, "%s  [%s]  %s\n", full.ID, retrieval.ScopeLevel(full), full.Title)
				if full.Summary != "" {
					fmt.Fprintf(out, "    summary: %s\n", full.Summary)
				}
				if len(full.Evidence) == 0 {
					fmt.Fprintln(out, "    evidence: (none)")
				} else {
					fmt.Fprintln(out, "    evidence:")
					for _, ev := range full.Evidence {
						fmt.Fprintf(out, "      - %s\n", ev)
					}
				}
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&dirFlag, "dir", "", "run as if invoked from this directory instead of the current working directory")
	return cmd
}

// newCandidateCmd builds the "mom candidate" command group: approve/reject
// actions on a single candidate by id.
func newCandidateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "candidate",
		Short: "Approve or reject a candidate memory",
	}
	cmd.AddCommand(newCandidateApproveCmd(), newCandidateRejectCmd())
	return cmd
}

// newCandidateApproveCmd builds "mom candidate approve <id>": promotes the
// candidate to verified, then to active, recording the approval itself as
// an evidence row (§21.5 "manual review" is one of the five promotion
// paths mom-u2z.2's PromoteWithEvidence serves).
func newCandidateApproveCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "approve <id>",
		Short: "Approve a candidate: promotes it to verified and active",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			id := args[0]

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			store := memory.NewStore(sqlDB)

			if _, err := store.Get(ctx, id); err != nil {
				return fmt.Errorf("approve %q: %w", id, err)
			}

			if err := store.PromoteWithEvidence(ctx, id, "approved via manual review (mom candidate approve)"); err != nil {
				return fmt.Errorf("approve %q: %w", id, err)
			}
			if err := store.TransitionStatus(ctx, id, memory.StatusActive); err != nil {
				return fmt.Errorf("approve %q: promote to active: %w", id, err)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "%s: approved (verified, active)\n", id)
			return nil
		},
	}
}

// newCandidateRejectCmd builds "mom candidate reject <id>": transitions the
// candidate to invalidated without touching its evidence rows.
func newCandidateRejectCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reject <id>",
		Short: "Reject a candidate: records the rejection without deleting evidence",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			id := args[0]

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			store := memory.NewStore(sqlDB)

			if _, err := store.Get(ctx, id); err != nil {
				return fmt.Errorf("reject %q: %w", id, err)
			}

			if err := store.TransitionStatus(ctx, id, memory.StatusInvalidated); err != nil {
				return fmt.Errorf("reject %q: %w", id, err)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "%s: rejected\n", id)
			return nil
		},
	}
}
