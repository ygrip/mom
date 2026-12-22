package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"mom/internal/config"
	"mom/internal/db"
)

// cliCommands returns every top-level "mom" subcommand implemented in this
// package. mom-bbw.14 (Core CLI commands) wires context/search/get/remember/
// history/supersede/sessions/workstreams to the real, direct-to-DB
// implementations in context.go/search.go/memory.go/sessions.go; invalidate/
// update/delete are implemented in lifecycle.go; install is implemented in
// install.go (mom-6cz.1); uninstall/purge are implemented in uninstall.go
// (mom-6cz.2); doctor is implemented in doctor.go (mom-6cz.3); status is
// implemented in status.go (mom-6cz.4); gc is implemented in gc.go
// (mom-6cz.5); prune (the explicit, dry-run-by-default deletion of
// low-quality memories gc deliberately never does) is implemented in
// prune.go; handoff is implemented in handoff.go (mom-n2k.2);
// candidates/candidate are implemented in candidates.go (mom-u2z.5).
func cliCommands() []*cobra.Command {
	return []*cobra.Command{
		newContextCmd(),
		newSearchCmd(),
		newKnowsCmd(),
		newGetCmd(),
		newRememberCmd(),
		newHistoryCmd(),
		newSupersedeCmd(),
		newInvalidateCmd(),
		newUpdateCmd(),
		newDeleteCmd(),
		newSessionsCmd(),
		newWorkstreamsCmd(),
		newUpgradeCmd(),
		newInstallCmd(),
		newUninstallCmd(),
		newSkillCmd(),
		newPurgeCmd(),
		newDoctorCmd(),
		newProjectCmd(),
		newStatusCmd(),
		newGCCmd(),
		newPruneCmd(),
		newHandoffCmd(),
		newCandidatesCmd(),
		newCandidateCmd(),
		newVersionCmd(),
	}
}

// newUpgradeCmd wires "mom upgrade": open the on-disk database at its
// standard XDG location and bring its schema up to head. This is the same
// migration path a daemon startup would run automatically (see
// internal/daemon.NewCommand), just invokable directly and without a
// running daemon — e.g. for offline upgrades or scripting.
func newUpgradeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "upgrade",
		Short: "Apply any pending database schema migrations",
		RunE: func(cmd *cobra.Command, args []string) error {
			paths, err := config.NewPaths()
			if err != nil {
				return fmt.Errorf("resolve mom paths: %w", err)
			}

			sqlDB, err := db.Open(paths.DBPath)
			if err != nil {
				return fmt.Errorf("open database: %w", err)
			}
			defer sqlDB.Close()

			if err := db.Migrate(sqlDB, paths.DBPath); err != nil {
				return fmt.Errorf("migrate database: %w", err)
			}

			fmt.Println("upgrade: database schema is up to date")
			return nil
		},
	}
}
