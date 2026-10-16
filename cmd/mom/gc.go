// gc.go implements "mom gc" (mom-6cz.5, MOM_IMPLEMENTATION_PLAN_v2.md
// §31): running one internal/gc.Run retention sweep against the standard
// on-disk database, direct-to-DB like every other command in this
// package, so it works with no daemon running. Retention windows come
// from the global config only — gc sweeps events/candidates across every
// project at once, so a single project's per-project override
// (mom-6cz.6's `mom project set`) would not have a well-defined meaning
// here.
package main

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"mom/internal/config"
	"mom/internal/gc"
)

func newGCCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "gc",
		Short: "Remove expired events, orphan rows, and stale candidates",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runGC(cmd)
		},
	}
}

func runGC(cmd *cobra.Command) error {
	paths, err := config.NewPaths()
	if err != nil {
		return fmt.Errorf("gc: resolve mom paths: %w", err)
	}

	cfg, err := config.Load(paths.ConfigPath)
	if err != nil {
		return fmt.Errorf("gc: load config: %w", err)
	}

	sqlDB, err := openDB()
	if err != nil {
		return fmt.Errorf("gc: %w", err)
	}
	defer sqlDB.Close()

	result, err := gc.Run(cmd.Context(), sqlDB, gc.Options{
		EventsDays:          cfg.Retention.EventsDays,
		FailedEventsDays:    cfg.Retention.FailedEventsDays,
		CandidateExpiryDays: cfg.Retention.CandidateExpiryDays,
		RecoveryDir:         paths.RecoveryDir,
	}, time.Now())
	if err != nil {
		return fmt.Errorf("gc: %w", err)
	}

	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "mom gc")
	fmt.Fprintf(out, "  events deleted:            %d\n", result.EventsDeleted)
	fmt.Fprintf(out, "  orphan tags deleted:       %d\n", result.OrphanTagsDeleted)
	fmt.Fprintf(out, "  orphan evidence deleted:   %d\n", result.OrphanEvidenceDeleted)
	fmt.Fprintf(out, "  orphan relations deleted:  %d\n", result.OrphanRelationsDeleted)
	fmt.Fprintf(out, "  candidates expired:        %d\n", result.CandidatesExpired)
	fmt.Fprintf(out, "  recovery files imported:   %d\n", result.RecoveryFilesImported)
	fmt.Fprintf(out, "  recovery backlog remaining: %d\n", result.RecoveryFilesOnDiskAfter)
	return nil
}
