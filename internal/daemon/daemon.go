package daemon

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"mom/internal/config"
	"mom/internal/db"
	"mom/internal/gc"
	"mom/internal/recovery"
)

// NewCommand builds "mom daemon" (§19): resolve mom's standard paths,
// claim the daemon's PID file (refusing to start if another instance is
// already running — see AcquirePIDFile), open and migrate the database
// (the same sequence "mom upgrade", cmd/mom/cli.go, runs standalone), load
// the global config, and serve the daemon protocol (Serve) over the Unix
// domain socket at Paths.SocketPath until interrupted by SIGINT/SIGTERM,
// then shut down cleanly.
func NewCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "daemon",
		Short: "Run the mom background daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			paths, err := config.NewPaths()
			if err != nil {
				return fmt.Errorf("resolve mom paths: %w", err)
			}

			release, err := AcquirePIDFile(paths.PIDPath)
			if err != nil {
				return err
			}
			defer release()

			sqlDB, err := db.Open(paths.DBPath)
			if err != nil {
				return fmt.Errorf("open database: %w", err)
			}
			defer sqlDB.Close()

			if err := db.Migrate(sqlDB, paths.DBPath); err != nil {
				return fmt.Errorf("migrate database: %w", err)
			}

			cfg, err := config.LoadDefault()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			ctx, cancel := context.WithCancel(cmd.Context())
			defer cancel()

			// Import any recovery journal files left behind by hooks that
			// couldn't reach a prior daemon instance, concurrently with
			// serving rather than before it.
			//
			// Recovery import is a best-effort backfill, not a
			// precondition for normal operation, and running it inline
			// made it one in the way that matters: the daemon did not
			// listen until every pending file was imported. A backlog of
			// ~2,000 files — which is what a week of hooks against a dead
			// daemon produces — kept the socket unavailable for seconds,
			// so a client polling for startup concluded the daemon had
			// failed while it was in fact working correctly. The larger
			// the backlog, the longer mom stayed unreachable, which is
			// exactly backwards.
			//
			// Doing it in the background is safe: each file imports in its
			// own short transaction, so requests interleave with the
			// backfill instead of queuing behind all of it, and an event
			// that arrives before its own recovery file is imported is
			// journaled normally either way. A failure is logged rather
			// than fatal, as before.
			go func() {
				if n, err := recovery.Import(ctx, sqlDB, paths.RecoveryDir); err != nil {
					fmt.Fprintf(cmd.OutOrStdout(), "daemon: recovery import failed: %v\n", err)
				} else if n > 0 {
					fmt.Fprintf(cmd.OutOrStdout(), "daemon: imported %d recovery file(s)\n", n)
				}
			}()

			// Run gc.Run on its own schedule so retention (expired
			// events/candidates) doesn't depend on someone remembering to
			// run `mom gc` by hand. RecoveryDir is left unset here: the
			// recovery-import goroutine above already handles that once at
			// startup, and re-running it every gc tick would just repeat
			// that work. This goroutine shares ctx with the rest of the
			// daemon, so it stops on the same shutdown signal with no
			// extra wiring.
			if cfg.Daemon.GCIntervalHours > 0 {
				ticker := time.NewTicker(time.Duration(cfg.Daemon.GCIntervalHours) * time.Hour)
				go func() {
					defer ticker.Stop()
					runPeriodicGC(ctx, sqlDB, gc.Options{
						EventsDays:          cfg.Retention.EventsDays,
						FailedEventsDays:    cfg.Retention.FailedEventsDays,
						CandidateExpiryDays: cfg.Retention.CandidateExpiryDays,
					}, ticker.C, cmd.OutOrStdout())
				}()
			}

			sigCh := make(chan os.Signal, 1)
			signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
			defer signal.Stop(sigCh)
			go func() {
				select {
				case <-sigCh:
					cancel()
				case <-ctx.Done():
				}
			}()

			fmt.Fprintf(cmd.OutOrStdout(), "daemon: serving on %s\n", paths.SocketPath)
			return Serve(ctx, paths.SocketPath, sqlDB, cfg)
		},
	}
}
