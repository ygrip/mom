// prune.go implements "mom prune": listing, and with --apply deleting, the
// low-quality memories internal/gc.Prune selects. Direct-to-DB like every
// command in this package, so it works with no daemon running.
//
// It is separate from "mom gc" on purpose. gc is the retention sweep the
// daemon also runs on a timer, and it never deletes durable knowledge; prune
// does, so it is a dry run unless asked, and nothing schedules it.
package main

import (
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"mom/internal/gc"
)

const pruneLong = `List low-quality memories, and delete them with --apply.

By default this is a dry run: it prints every memory that would be deleted,
with its project and the reason, and changes nothing. Re-run with --apply to
delete exactly those memories, together with their tags, evidence and relations.

A memory is selected when it meets any of these criteria (all are checked
against the row itself, so the list is the whole story):

  invalidated   status invalidated, last changed more than 14 days ago
  superseded    status superseded, last changed more than 30 days ago
  harmful       harmful_uses is greater than successful_uses
  artifact      global scope (no project, organization, component or workstream)
                and no body: the shape of leftover test/verification memories
  duplicate     the same exact title in the same project as a newer memory; the
                newest is kept, preferring a verified or active one, and a memory
                selected for any other reason is never the one that is kept

"Last changed" is the memory's updated_at: when it was invalidated or superseded.

Deleting a superseded memory clears the supersedes link of the memory that
replaced it, which then has no earlier history. Deletion is permanent.

"mom gc" never deletes memories and is what the daemon runs on a schedule;
"mom prune" is only ever run by hand.`

// newPruneCmd builds "mom prune".
func newPruneCmd() *cobra.Command {
	var apply bool

	cmd := &cobra.Command{
		Use:   "prune",
		Short: "List (dry run) or delete (--apply) low-quality memories",
		Long:  pruneLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPrune(cmd, apply)
		},
	}
	cmd.Flags().BoolVar(&apply, "apply", false, "delete the listed memories (the default is a dry run that only lists them)")
	return cmd
}

func runPrune(cmd *cobra.Command, apply bool) error {
	ctx := cmd.Context()

	sqlDB, err := openDB()
	if err != nil {
		return fmt.Errorf("prune: %w", err)
	}
	defer sqlDB.Close()

	candidates, err := gc.Prune(ctx, sqlDB, time.Now())
	if err != nil {
		return fmt.Errorf("prune: %w", err)
	}

	out := cmd.OutOrStdout()
	if len(candidates) == 0 {
		fmt.Fprintln(out, "mom prune: nothing to prune")
		return nil
	}

	if apply {
		fmt.Fprintf(out, "mom prune: deleting %d memories\n", len(candidates))
	} else {
		fmt.Fprintf(out, "mom prune: dry run -- %d memories would be deleted (nothing changed; re-run with --apply)\n", len(candidates))
	}
	printPruneCandidates(out, candidates)
	printPruneSummary(out, candidates)

	if !apply {
		return nil
	}
	deleted, err := gc.Delete(ctx, sqlDB, candidates)
	if err != nil {
		return fmt.Errorf("prune: %w", err)
	}
	fmt.Fprintf(out, "mom prune: deleted %d memories\n", deleted)
	return nil
}

// printPruneCandidates writes one line per candidate: id, project, reason,
// then the title, which is what a reader recognizes a memory by.
func printPruneCandidates(out io.Writer, candidates []gc.PruneCandidate) {
	for _, c := range candidates {
		project := c.ProjectID
		switch {
		case project != "":
		case c.Organization != "":
			project = "(org " + c.Organization + ")"
		default:
			project = "(no project)"
		}
		fmt.Fprintf(out, "  %s  %s  [%s]  %s  %q\n", c.ID, project, c.Status, c.ReasonText(), c.Title)
	}
}

// printPruneSummary writes how many candidates each criterion selected. A
// memory meeting several criteria counts under each.
func printPruneSummary(out io.Writer, candidates []gc.PruneCandidate) {
	fmt.Fprintln(out, "by criterion:")
	for _, kind := range gc.PruneKinds {
		n := 0
		for _, c := range candidates {
			if c.Has(kind) {
				n++
			}
		}
		fmt.Fprintf(out, "  %-12s %d\n", kind, n)
	}
}
