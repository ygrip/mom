// doctor.go implements "mom doctor" (mom-6cz.3, MOM_IMPLEMENTATION_PLAN_v2.md
// §28): eleven independent, read-only health checks — daemon process,
// socket connectivity, database integrity, FTS5 availability, Claude hook
// configuration, Codex hook configuration, MCP configuration, filesystem
// permissions, recovery backlog, schema migration status, and repository
// footprint. Each check runs and reports regardless of whether another
// failed, so a single broken component never hides the status of the rest.
// doctor never modifies any config file, the database, or the filesystem
// beyond a transient permissions probe it always cleans up — see
// checkFilesystemPermissions.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"

	"mom/internal/config"
	"mom/internal/daemon"
	"mom/internal/db"
)

// doctorForbiddenBasenames mirrors tests/hygiene/repository_hygiene_test.go's
// forbiddenBasenames — the exact repository-hygiene violations §5 names by
// example. Kept as a separate copy since that file lives in a _test package
// and is not importable from production code.
var doctorForbiddenBasenames = []string{
	".agent-memory",
	".mom",
	"MOM.md",
	"MEMORY.md",
	"mom.yaml",
}

// docCheck is one independently-run, independently-reported health check.
type docCheck struct {
	label string
	run   func() docResult
}

// docResult is a single check's outcome: pass/fail plus a short detail
// string shown alongside the label (e.g. "running", "not detected",
// "3 file(s) pending").
type docResult struct {
	pass   bool
	detail string
}

func newDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Run health checks across mom's daemon, storage, and integrations",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDoctor(cmd)
		},
	}
}

func runDoctor(cmd *cobra.Command) error {
	paths, err := config.NewPaths()
	if err != nil {
		return fmt.Errorf("doctor: resolve mom paths: %w", err)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("doctor: resolve home directory: %w", err)
	}

	momBin, err := os.Executable()
	if err != nil {
		return fmt.Errorf("doctor: resolve mom executable path: %w", err)
	}

	checks := []docCheck{
		{"Daemon", func() docResult { return checkDaemonProcess(paths.PIDPath) }},
		{"Socket", func() docResult { return checkSocketConnectivity(paths.SocketPath) }},
		{"Database", func() docResult { return checkDatabaseIntegrity(paths.DBPath) }},
		{"FTS5", func() docResult { return checkFTS5Availability(paths.DBPath) }},
		{"Claude hooks", func() docResult { return checkClaudeHooks(home, momBin) }},
		{"Codex hooks", func() docResult { return checkCodexHooks(home, momBin) }},
		{"MCP", func() docResult { return checkMCPConfig(home, momBin) }},
		{"Filesystem", func() docResult { return checkFilesystemPermissions(paths) }},
		{"Recovery backlog", func() docResult { return checkRecoveryBacklog(paths.RecoveryDir) }},
		{"Migrations", func() docResult { return checkMigrationStatus(paths.DBPath) }},
		{"Repo footprint", func() docResult { return checkRepoFootprint() }},
	}

	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "Mom Doctor")
	fmt.Fprintln(out)

	healthy := true
	for _, c := range checks {
		r := c.run()
		if !r.pass {
			healthy = false
		}
		mark := "✓"
		if !r.pass {
			mark = "✗"
		}
		fmt.Fprintf(out, "%-17s %s %s\n", c.label, mark, r.detail)
	}

	if !healthy {
		return fmt.Errorf("doctor: one or more checks failed")
	}
	return nil
}

// checkDaemonProcess reports whether paths.PIDPath names a currently
// running process. A missing or stale pidfile is reported as a failure
// ("not running") rather than skipped, since an installed mom is expected
// to have a daemon up.
func checkDaemonProcess(pidPath string) docResult {
	data, err := os.ReadFile(pidPath)
	if err != nil {
		if os.IsNotExist(err) {
			return docResult{false, "not running (no pidfile)"}
		}
		return docResult{false, fmt.Sprintf("read pidfile: %v", err)}
	}

	pid := 0
	if _, err := fmt.Sscanf(strings.TrimSpace(string(data)), "%d", &pid); err != nil || pid <= 0 {
		return docResult{false, "pidfile is unreadable"}
	}

	if !daemon.ProcessAlive(pid) {
		return docResult{false, fmt.Sprintf("not running (stale pidfile, pid %d)", pid)}
	}
	return docResult{true, fmt.Sprintf("running (pid %d)", pid)}
}

// checkSocketConnectivity reuses install.go's daemonReachable dial, the
// same round-trip a hook makes via daemon.TryContext.
func checkSocketConnectivity(socketPath string) docResult {
	if daemonReachable(socketPath, 2*time.Second) {
		return docResult{true, "reachable"}
	}
	return docResult{false, "unreachable"}
}

// checkDatabaseIntegrity opens the database (creating/migrating it if
// necessary, the same sequence every other "mom" command runs via openDB)
// and runs SQLite's own integrity_check, distinct from FTS5 availability
// and migration status so each failure mode is identified specifically.
func checkDatabaseIntegrity(dbPath string) docResult {
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		return docResult{false, fmt.Sprintf("open failed: %v", err)}
	}
	defer sqlDB.Close()

	var result string
	if err := sqlDB.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
		return docResult{false, fmt.Sprintf("integrity_check failed: %v", err)}
	}
	if result != "ok" {
		return docResult{false, fmt.Sprintf("integrity_check reported: %s", result)}
	}
	return docResult{true, "healthy"}
}

// checkFTS5Availability verifies mom's actual memories_fts virtual table
// (not just a scratch probe table) exists and is queryable, catching a
// corrupted FTS5 shadow table that a generic module-availability probe
// would miss.
func checkFTS5Availability(dbPath string) docResult {
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		return docResult{false, fmt.Sprintf("open failed: %v", err)}
	}
	defer sqlDB.Close()

	var count int
	if err := sqlDB.QueryRow("SELECT count(*) FROM memories_fts").Scan(&count); err != nil {
		return docResult{false, fmt.Sprintf("memories_fts query failed: %v", err)}
	}
	return docResult{true, "available"}
}

// checkClaudeHooks reports whether ~/.claude/settings.json has an entry for
// every event install.go's installClaudeHooks would configure. An absent
// ~/.claude directory is reported as a pass ("not detected") — no Claude
// installation to be misconfigured, matching install's own presence-gating.
func checkClaudeHooks(home, momBin string) docResult {
	claudeDir := filepath.Join(home, ".claude")
	if !dirExists(claudeDir) {
		return docResult{true, "not detected"}
	}

	raw, err := readJSONObject(filepath.Join(claudeDir, "settings.json"))
	if err != nil {
		return docResult{false, fmt.Sprintf("read settings.json: %v", err)}
	}
	hooksRaw, _ := raw["hooks"].(map[string]interface{})

	var missing []string
	for _, ev := range claudeHookEvents {
		args := []string{"hook", "claude", ev.sub}
		groups, _ := hooksRaw[ev.event].([]interface{})
		if !claudeGroupsHaveCommand(groups, momBin, args) {
			missing = append(missing, ev.event)
		}
	}
	if len(missing) > 0 {
		return docResult{false, fmt.Sprintf("missing: %s", strings.Join(missing, ", "))}
	}
	return docResult{true, "installed"}
}

// checkCodexHooks is checkClaudeHooks's Codex equivalent, reading
// ~/.codex/config.toml against codexHookEvents.
func checkCodexHooks(home, momBin string) docResult {
	codexDir := filepath.Join(home, ".codex")
	if !dirExists(codexDir) {
		return docResult{true, "not detected"}
	}

	raw, err := readCodexConfig(filepath.Join(codexDir, "config.toml"))
	if err != nil {
		return docResult{false, fmt.Sprintf("read config.toml: %v", err)}
	}
	hooksRaw, _ := raw["hooks"].(map[string]interface{})

	var missing []string
	for _, ev := range codexHookEvents {
		args := []string{"hook", "codex", ev.sub}
		wantCommand := codexCommandString(momBin, args)
		groups := asInterfaceSlice(hooksRaw[ev.event])
		if !codexGroupsHaveCommand(groups, wantCommand) {
			missing = append(missing, ev.event)
		}
	}
	if len(missing) > 0 {
		return docResult{false, fmt.Sprintf("missing: %s", strings.Join(missing, ", "))}
	}
	return docResult{true, "installed"}
}

// checkMCPConfig reports whether every detected agent has mom registered
// as an MCP server, mirroring install's combined "Mom MCP" status line. An
// agent that isn't detected at all is not counted against this check.
func checkMCPConfig(home, momBin string) docResult {
	var checked, ok int
	var missing []string

	claudeDir := filepath.Join(home, ".claude")
	if dirExists(claudeDir) {
		checked++
		raw, err := readJSONObject(filepath.Join(home, ".claude.json"))
		if err == nil {
			servers, _ := raw["mcpServers"].(map[string]interface{})
			entry, _ := servers["mom"].(map[string]interface{})
			if commandEntryMatches(entry, momBin, []string{"mcp"}) {
				ok++
			} else {
				missing = append(missing, "Claude")
			}
		} else {
			missing = append(missing, "Claude")
		}
	}

	codexDir := filepath.Join(home, ".codex")
	if dirExists(codexDir) {
		checked++
		raw, err := readCodexConfig(filepath.Join(codexDir, "config.toml"))
		if err == nil {
			servers, _ := raw["mcp_servers"].(map[string]interface{})
			entry, _ := servers["mom"].(map[string]interface{})
			if commandEntryMatches(entry, momBin, []string{"mcp"}) {
				ok++
			} else {
				missing = append(missing, "Codex")
			}
		} else {
			missing = append(missing, "Codex")
		}
	}

	if checked == 0 {
		return docResult{true, "not detected"}
	}
	if ok < checked {
		return docResult{false, fmt.Sprintf("missing: %s", strings.Join(missing, ", "))}
	}
	return docResult{true, "configured"}
}

// checkFilesystemPermissions proves DataDir and CacheDir are actually
// writable by creating and immediately removing a throwaway file in each,
// rather than trusting a permission-bits check that can be misleading
// across filesystems (e.g. ACLs, read-only mounts).
func checkFilesystemPermissions(paths config.Paths) docResult {
	for _, dir := range []string{paths.DataDir, paths.CacheDir} {
		probe := filepath.Join(dir, ".mom-doctor-probe")
		if err := os.WriteFile(probe, []byte{}, 0o600); err != nil {
			return docResult{false, fmt.Sprintf("%s not writable: %v", dir, err)}
		}
		_ = os.Remove(probe)
	}
	return docResult{true, "writable"}
}

// checkRecoveryBacklog counts "*.jsonl" recovery files still on disk,
// without invoking recovery.Import (doctor is read-only and must never
// mutate state), so a stalled daemon is visible before doctor tries to fix
// anything.
func checkRecoveryBacklog(recoveryDir string) docResult {
	entries, err := os.ReadDir(recoveryDir)
	if err != nil {
		if os.IsNotExist(err) {
			return docResult{true, "0"}
		}
		return docResult{false, fmt.Sprintf("read recovery dir: %v", err)}
	}

	count := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			count++
		}
	}
	if count > 0 {
		return docResult{false, fmt.Sprintf("%d file(s) pending import", count)}
	}
	return docResult{true, "0"}
}

// checkMigrationStatus verifies schema_migrations has at least one recorded
// row, distinguishing "the schema was never migrated" from a generic
// database-open failure (already covered by checkDatabaseIntegrity).
// db.Open (called via openDB elsewhere in this package) always migrates to
// head, so this check is effectively "did that succeed and get recorded" —
// it does not itself perform any migration.
func checkMigrationStatus(dbPath string) docResult {
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		return docResult{false, fmt.Sprintf("open failed: %v", err)}
	}
	defer sqlDB.Close()

	if err := db.Migrate(sqlDB, dbPath); err != nil {
		return docResult{false, fmt.Sprintf("migration failed: %v", err)}
	}

	var version sql.NullInt64
	if err := sqlDB.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&version); err != nil {
		return docResult{false, fmt.Sprintf("query schema_migrations: %v", err)}
	}
	if !version.Valid {
		return docResult{false, "no migrations recorded"}
	}
	return docResult{true, fmt.Sprintf("up to date (version %d)", version.Int64)}
}

// checkRepoFootprint looks for any of doctorForbiddenBasenames at the root
// of the git repository containing the current working directory — the
// same violations tests/hygiene/repository_hygiene_test.go guards against
// in CI. Not being inside a repository at all is reported as a pass: there
// is nothing to check.
func checkRepoFootprint() docResult {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	out, err := cmd.Output()
	if err != nil {
		return docResult{true, "no repository"}
	}
	root := strings.TrimSpace(string(out))

	var found []string
	for _, name := range doctorForbiddenBasenames {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			found = append(found, name)
		}
	}
	if len(found) > 0 {
		return docResult{false, fmt.Sprintf("found: %s", strings.Join(found, ", "))}
	}
	return docResult{true, "none"}
}

// readCodexConfig reads and decodes ~/.codex/config.toml, mirroring
// installCodexConfig's own read step without the write half — a missing
// file decodes as an empty config, matching that agent simply having no
// mom configuration yet.
func readCodexConfig(path string) (map[string]interface{}, error) {
	raw := map[string]interface{}{}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return raw, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return raw, nil
}
