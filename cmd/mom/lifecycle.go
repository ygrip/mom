// lifecycle.go implements "mom invalidate", "mom update", and "mom delete":
// direct correction/removal commands over an existing memory, thin Cobra
// wrappers over internal/memory.Store, mirroring cmd/mom/memory.go's own
// style for "mom remember"/"mom supersede".
//
// These three intentionally do NOT create a new memory the way remember/
// supersede do: invalidate and update both operate in place on the memory
// named by their <id> argument, and delete removes it outright. Use
// "mom supersede" instead when a newer memory should replace an old one
// (the append-only, audit-trail-preserving path); these commands are for
// correcting a mistake in the record itself.
package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"mom/internal/memory"
)

// newInvalidateCmd builds "mom invalidate <id>": marks a memory wrong (not
// merely out of date — use "mom supersede" for that) via
// internal/memory.Store.InvalidateWithReason, which enforces the lifecycle
// graph (internal/memory/lifecycle.go) the same way "mom candidate reject"
// (cmd/mom/candidates.go) and internal/gc's stale-candidate expiry already
// do for their own callers.
func newInvalidateCmd() *cobra.Command {
	var reason string

	cmd := &cobra.Command{
		Use:   "invalidate <id>",
		Short: "Mark a memory as invalid (wrong, not just out of date)",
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
			if err := store.InvalidateWithReason(ctx, id, reason); err != nil {
				return fmt.Errorf("invalidate %q: %w", id, err)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "%s: invalidated\n", id)
			return nil
		},
	}

	cmd.Flags().StringVar(&reason, "reason", "", "optional explanation, recorded as evidence before invalidating")
	return cmd
}

// newUpdateCmd builds "mom update <id>": corrects the content of an
// existing memory in place (title/summary/body/importance/confidence/
// component/workstream) without touching its lifecycle status, scope, or
// supersession chain — internal/memory.Store.Update, loaded from the
// current row first so only explicitly-passed flags change anything (a
// flag's zero value must never silently overwrite a field the caller did
// not mean to touch, hence checking cmd.Flags().Changed rather than the
// flag variable itself). Use "mom invalidate"/"mom supersede" for a
// lifecycle move instead.
func newUpdateCmd() *cobra.Command {
	var (
		title, summary, body, importance, confidence, component, workstream string
	)

	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Correct the content of an existing memory",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			id := args[0]

			changed := cmd.Flags().Changed
			if !changed("title") && !changed("summary") && !changed("body") &&
				!changed("importance") && !changed("confidence") &&
				!changed("component") && !changed("workstream") {
				return fmt.Errorf("update %q: at least one of --title/--summary/--body/--importance/--confidence/--component/--workstream is required", id)
			}

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			store := memory.NewStore(sqlDB)
			m, err := store.Get(ctx, id)
			if err != nil {
				return fmt.Errorf("update %q: %w", id, err)
			}

			if changed("title") {
				m.Title = title
			}
			if changed("summary") {
				m.Summary = summary
			}
			if changed("body") {
				m.Body = nullString(body)
			}
			if changed("importance") {
				m.Importance = nullString(strings.ToLower(strings.TrimSpace(importance)))
			}
			if changed("confidence") {
				m.Confidence = nullString(confidence)
			}
			if changed("component") {
				m.Component = nullString(component)
			}
			if changed("workstream") {
				m.WorkstreamID = nullString(workstream)
			}

			if err := store.UpdateContent(ctx, m); err != nil {
				return fmt.Errorf("update %q: %w", id, err)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "%s: updated\n", id)
			return nil
		},
	}

	cmd.Flags().StringVar(&title, "title", "", "corrected title")
	cmd.Flags().StringVar(&summary, "summary", "", "corrected one-line summary")
	cmd.Flags().StringVar(&body, "body", "", "corrected full body text")
	cmd.Flags().StringVar(&importance, "importance", "", "corrected importance: low, medium, high, critical")
	cmd.Flags().StringVar(&confidence, "confidence", "", "corrected free-text confidence label")
	cmd.Flags().StringVar(&component, "component", "", "corrected component scope")
	cmd.Flags().StringVar(&workstream, "workstream", "", "corrected workstream scope")
	return cmd
}

// newDeleteCmd builds "mom delete <id>": permanently removes a memory via
// internal/memory.Store.Delete — an escape hatch outside mom's normal
// never-hard-delete lifecycle (see Store.Delete's doc comment and
// internal/gc's package doc), for a memory that should never have existed
// at all. Refuses to run without --yes, mirroring "mom purge"'s own
// confirmation gate (cmd/mom/uninstall.go) for an irreversible operation.
func newDeleteCmd() *cobra.Command {
	var yes bool

	cmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Permanently delete a memory (irreversible)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			id := args[0]

			if !yes {
				return fmt.Errorf("delete %q: refusing to delete without --yes (this permanently removes the memory and its tags/evidence; use \"mom invalidate\" for a recoverable correction)", id)
			}

			sqlDB, err := openDB()
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			store := memory.NewStore(sqlDB)
			if err := store.Delete(ctx, id); err != nil {
				return fmt.Errorf("delete %q: %w", id, err)
			}

			fmt.Fprintf(cmd.OutOrStdout(), "%s: deleted\n", id)
			return nil
		},
	}

	cmd.Flags().BoolVar(&yes, "yes", false, "confirm permanent deletion of this memory")
	return cmd
}
