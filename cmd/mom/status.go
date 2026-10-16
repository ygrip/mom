// status.go implements "mom status" (mom-6cz.4, MOM_IMPLEMENTATION_PLAN_v2.md
// §32): a local, no-external-service overview of mom's storage plus the
// diagnostic counters recorded in internal/metrics. Like every other
// command in this package it goes direct-to-DB via openDB, so it runs with
// no daemon up — the daemon-running check below is informational only, not
// a dependency.
//
// Mom stays "a diagnostic, not an observability platform" (§32): a metric
// with no recorded observations yet is reported as "not yet recorded"
// rather than a fabricated zero, and structured logging under
// Paths.DataDir/logs stays off unless the operator opts in via
// config.toml's [logging] enabled = true.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"mom/internal/config"
	"mom/internal/daemon"
	"mom/internal/memory"
	"mom/internal/metrics"
)

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show mom's storage overview and locally tracked metrics",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runStatus(cmd)
		},
	}
}

func runStatus(cmd *cobra.Command) error {
	paths, err := config.NewPaths()
	if err != nil {
		return fmt.Errorf("status: resolve mom paths: %w", err)
	}

	sqlDB, err := openDB()
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}
	defer sqlDB.Close()

	ctx := cmd.Context()

	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "mom status")
	fmt.Fprintln(out)

	fmt.Fprintln(out, "Overview:")
	printCount(out, ctx, sqlDB, "  projects", `SELECT COUNT(*) FROM projects`)
	printCount(out, ctx, sqlDB, "  sessions", `SELECT COUNT(*) FROM sessions`)
	for _, status := range []memory.Status{
		memory.StatusCandidate, memory.StatusVerified, memory.StatusActive,
		memory.StatusSuperseded, memory.StatusDeprecated,
		memory.StatusInvalidated, memory.StatusDisputed,
	} {
		printCount(out, ctx, sqlDB, fmt.Sprintf("  memories (%s)", status),
			`SELECT COUNT(*) FROM memories WHERE status = ?`, string(status))
	}
	fmt.Fprintf(out, "  daemon running: %t\n", daemonRunning(paths))

	backlog, backlogErr := recoveryBacklogCount(paths.RecoveryDir)
	imported, importedErr := countRows(ctx, sqlDB, `SELECT COUNT(*) FROM imported_recovery_files`)

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Metrics (local only):")

	recorded, err := metrics.Load(ctx, sqlDB)
	if err != nil {
		return fmt.Errorf("status: load metrics: %w", err)
	}
	printMean(out, recorded, "retrieval_latency_ms", "  retrieval latency", "ms")
	printCounter(out, recorded, "result_count", "  memory results returned (total, all context requests)")
	printCounter(out, recorded, "context_tokens_injected", "  context tokens injected (total)")
	printZeroResultRate(out, recorded)
	printCounter(out, recorded, "candidate_promotions", "  candidate→verified/active promotions (total)")

	// "recovery writes" (this file's own writeRecoveryEvent fallback,
	// internal/hooks/{claude,codex}/support.go) fire whenever a hook cannot
	// reach the daemon over its socket — not on every kind of hook failure —
	// so both counts below are always identical (imported+backlog is just
	// every recovery file ever written, split into what's since been
	// re-ingested vs. still pending); reported as one line instead of two
	// to avoid implying they're independently-measured numbers.
	if importedErr == nil && backlogErr == nil {
		fmt.Fprintf(out, "  daemon-unreachable recovery writes: %d total (%d imported, %d pending)\n", imported+backlog, imported, backlog)
	} else {
		fmt.Fprintln(out, "  daemon-unreachable recovery writes: not yet recorded")
	}

	fmt.Fprintln(out)
	cfg, err := config.Load(paths.ConfigPath)
	if err != nil {
		return fmt.Errorf("status: load config: %w", err)
	}
	if cfg.Logging.Enabled {
		fmt.Fprintf(out, "Structured logs: enabled, %s\n", filepath.Join(paths.DataDir, "logs"))
	} else {
		fmt.Fprintln(out, "Structured logs: disabled (enable via config.toml's [logging] enabled = true)")
	}

	return nil
}

// printCount runs a `SELECT COUNT(*) ...` query (optionally parameterized)
// and prints "label: N", or "label: unavailable (err)" if the query fails —
// status never aborts entirely because one count query had a problem.
func printCount(out interface{ Write([]byte) (int, error) }, ctx context.Context, sqlDB *sql.DB, label, query string, args ...any) {
	n, err := countRows(ctx, sqlDB, query, args...)
	if err != nil {
		fmt.Fprintf(out, "%s: unavailable (%v)\n", label, err)
		return
	}
	fmt.Fprintf(out, "%s: %d\n", label, n)
}

func countRows(ctx context.Context, sqlDB *sql.DB, query string, args ...any) (int64, error) {
	var n int64
	if err := sqlDB.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// printCounter prints a plain observation count for name, or "not yet
// recorded" if metrics.Load never saw that name (i.e. it has never been
// observed) — never a fabricated zero.
func printCounter(out interface{ Write([]byte) (int, error) }, recorded map[string]metrics.Metric, name, label string) {
	m, ok := recorded[name]
	if !ok {
		fmt.Fprintf(out, "%s: not yet recorded\n", label)
		return
	}
	fmt.Fprintf(out, "%s: %d\n", label, m.Count)
}

// printMean prints the running mean of name's recorded observations, or
// "not yet recorded" if none exist.
func printMean(out interface{ Write([]byte) (int, error) }, recorded map[string]metrics.Metric, name, label, unit string) {
	m, ok := recorded[name]
	if !ok || m.Count == 0 {
		fmt.Fprintf(out, "%s: not yet recorded\n", label)
		return
	}
	fmt.Fprintf(out, "%s: %.1f%s (mean of %d)\n", label, m.Mean(), unit, m.Count)
}

// printZeroResultRate reports zero_result_count as a fraction of
// context_requests, or "not yet recorded" if no context request has ever
// been served.
func printZeroResultRate(out interface{ Write([]byte) (int, error) }, recorded map[string]metrics.Metric) {
	total, ok := recorded["context_requests"]
	if !ok || total.Count == 0 {
		fmt.Fprintln(out, "  zero-result rate: not yet recorded")
		return
	}
	zero := recorded["zero_result_count"]
	rate := 100 * float64(zero.Count) / float64(total.Count)
	fmt.Fprintf(out, "  zero-result rate: %.1f%% (%d of %d context requests returned no memory)\n", rate, zero.Count, total.Count)
}

// daemonRunning reports whether paths.PIDPath names a currently-running
// process, using the same liveness probe the daemon itself uses to guard
// against a second instance.
func daemonRunning(paths config.Paths) bool {
	data, err := os.ReadFile(paths.PIDPath)
	if err != nil {
		return false
	}
	var pid int
	if _, err := fmt.Sscanf(string(data), "%d", &pid); err != nil {
		return false
	}
	return daemon.ProcessAlive(pid)
}

// recoveryBacklogCount counts *.jsonl files currently pending import in
// dir, mirroring doctor.go's recovery-backlog check. A missing directory
// (nothing has ever been written) counts as zero, not an error.
func recoveryBacklogCount(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var n int64
	for _, e := range entries {
		if !e.IsDir() && filepath.Ext(e.Name()) == ".jsonl" {
			n++
		}
	}
	return n, nil
}
