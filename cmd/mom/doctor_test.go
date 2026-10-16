// doctor_test.go covers mom-6cz.3 ("mom doctor"): each of the eleven checks
// can fail independently while the others still report their own status,
// and a fully healthy install reports overall success. Most tests call the
// individual check* functions directly against an isolated HOME/XDG
// environment (config.NewPaths reads HOME/XDG_DATA_HOME/XDG_CACHE_HOME, set
// via t.Setenv, exactly as setupInstallEnv does for install_test.go) rather
// than spawning a real daemon — TestDoctor_AllHealthy_RealDaemon is the one
// end-to-end test that does.
package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mom/internal/config"
)

// setupDoctorEnv is setupInstallEnv without the startDaemonFunc stub —
// doctor never starts a daemon, so nothing needs stubbing.
func setupDoctorEnv(t *testing.T) (home string, paths config.Paths) {
	t.Helper()

	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("config.NewPaths: %v", err)
	}
	return home, paths
}

func momBinSelf(t *testing.T) string {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return bin
}

func TestDoctor_DaemonNotRunning_Fails(t *testing.T) {
	_, paths := setupDoctorEnv(t)

	r := checkDaemonProcess(paths.PIDPath)
	if r.pass {
		t.Fatalf("expected failure with no pidfile, got pass: %q", r.detail)
	}
}

func TestDoctor_SocketUnreachable_Fails(t *testing.T) {
	_, paths := setupDoctorEnv(t)

	r := checkSocketConnectivity(paths.SocketPath)
	if r.pass {
		t.Fatalf("expected failure with no daemon listening, got pass: %q", r.detail)
	}
}

func TestDoctor_DatabaseHealthy_Passes(t *testing.T) {
	_, paths := setupDoctorEnv(t)
	sqlDB, err := openDB()
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	sqlDB.Close()

	if r := checkDatabaseIntegrity(paths.DBPath); !r.pass {
		t.Errorf("checkDatabaseIntegrity: %q", r.detail)
	}
	if r := checkFTS5Availability(paths.DBPath); !r.pass {
		t.Errorf("checkFTS5Availability: %q", r.detail)
	}
	if r := checkMigrationStatus(paths.DBPath); !r.pass {
		t.Errorf("checkMigrationStatus: %q", r.detail)
	}
}

func TestDoctor_DatabaseCorrupt_Fails(t *testing.T) {
	_, paths := setupDoctorEnv(t)
	if err := os.MkdirAll(filepath.Dir(paths.DBPath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(paths.DBPath, []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatalf("write garbage db: %v", err)
	}

	if r := checkDatabaseIntegrity(paths.DBPath); r.pass {
		t.Fatal("expected checkDatabaseIntegrity to fail against a corrupt file")
	}
}

func TestDoctor_MissingAgentDirs_ReportsNotDetected(t *testing.T) {
	home, _ := setupDoctorEnv(t)
	bin := momBinSelf(t)

	if r := checkClaudeHooks(home, bin); !r.pass || r.detail != "not detected" {
		t.Errorf("checkClaudeHooks: got pass=%v detail=%q, want pass=true detail=\"not detected\"", r.pass, r.detail)
	}
	if r := checkCodexHooks(home, bin); !r.pass || r.detail != "not detected" {
		t.Errorf("checkCodexHooks: got pass=%v detail=%q, want pass=true detail=\"not detected\"", r.pass, r.detail)
	}
	if r := checkMCPConfig(home, bin); !r.pass || r.detail != "not detected" {
		t.Errorf("checkMCPConfig: got pass=%v detail=%q, want pass=true detail=\"not detected\"", r.pass, r.detail)
	}
}

func TestDoctor_ClaudeHooksMissing_Fails(t *testing.T) {
	home, _ := setupDoctorEnv(t)
	bin := momBinSelf(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}

	r := checkClaudeHooks(home, bin)
	if r.pass {
		t.Fatal("expected failure: .claude exists but settings.json has no mom hooks")
	}
	for _, ev := range claudeHookEvents {
		if !strings.Contains(r.detail, ev.event) {
			t.Errorf("checkClaudeHooks detail %q missing event %q", r.detail, ev.event)
		}
	}
}

func TestDoctor_CodexHooksMissing_Fails(t *testing.T) {
	home, _ := setupDoctorEnv(t)
	bin := momBinSelf(t)
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}

	r := checkCodexHooks(home, bin)
	if r.pass {
		t.Fatal("expected failure: .codex exists but config.toml has no mom hooks")
	}
}

func TestDoctor_MCPConfigured_Passes(t *testing.T) {
	home, _ := setupDoctorEnv(t)
	bin := momBinSelf(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	if err := installClaudeMCP(home, bin); err != nil {
		t.Fatalf("installClaudeMCP: %v", err)
	}

	if r := checkMCPConfig(home, bin); !r.pass {
		t.Errorf("checkMCPConfig: expected pass, got %q", r.detail)
	}
}

func TestDoctor_FilesystemWritable_Passes(t *testing.T) {
	_, paths := setupDoctorEnv(t)
	if r := checkFilesystemPermissions(paths); !r.pass {
		t.Errorf("checkFilesystemPermissions: %q", r.detail)
	}
	// The probe file must not be left behind.
	if _, err := os.Stat(filepath.Join(paths.DataDir, ".mom-doctor-probe")); !os.IsNotExist(err) {
		t.Errorf("doctor left its probe file behind in %s: stat err = %v", paths.DataDir, err)
	}
}

func TestDoctor_ReadOnlyDataDir_Fails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: permission bits do not block writes")
	}
	_, paths := setupDoctorEnv(t)
	// setupDoctorEnv's config.NewPaths already created DataDir at 0700;
	// chmod it read-only rather than MkdirAll, which is a no-op on an
	// already-existing directory.
	if err := os.Chmod(paths.DataDir, 0o500); err != nil {
		t.Fatalf("chmod DataDir read-only: %v", err)
	}
	t.Cleanup(func() { os.Chmod(paths.DataDir, 0o700) }) // let t.TempDir() clean up

	if r := checkFilesystemPermissions(paths); r.pass {
		t.Fatal("expected failure against a read-only DataDir")
	}
}

func TestDoctor_RecoveryBacklogEmpty_Passes(t *testing.T) {
	_, paths := setupDoctorEnv(t)
	if r := checkRecoveryBacklog(paths.RecoveryDir); !r.pass || r.detail != "0" {
		t.Errorf("checkRecoveryBacklog: got pass=%v detail=%q, want pass=true detail=\"0\"", r.pass, r.detail)
	}
}

func TestDoctor_RecoveryBacklogNonEmpty_Fails(t *testing.T) {
	_, paths := setupDoctorEnv(t)
	if err := os.MkdirAll(paths.RecoveryDir, 0o700); err != nil {
		t.Fatalf("mkdir recovery dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(paths.RecoveryDir, "pending.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write recovery file: %v", err)
	}

	r := checkRecoveryBacklog(paths.RecoveryDir)
	if r.pass {
		t.Fatal("expected failure with a pending recovery file")
	}
	if !strings.Contains(r.detail, "1") {
		t.Errorf("checkRecoveryBacklog detail = %q, want it to mention the 1 pending file", r.detail)
	}

	// checkRecoveryBacklog must never invoke recovery.Import: the file
	// should still be sitting there afterward.
	if _, err := os.Stat(filepath.Join(paths.RecoveryDir, "pending.jsonl")); err != nil {
		t.Errorf("recovery file was removed by a read-only check: %v", err)
	}
}

func TestDoctor_RepoFootprint_NoRepo_Passes(t *testing.T) {
	dir := t.TempDir()
	restore := chdirT(t, dir)
	defer restore()

	if r := checkRepoFootprint(); !r.pass {
		t.Errorf("checkRepoFootprint outside any repo: got fail %q", r.detail)
	}
}

func TestDoctor_RepoFootprint_CleanRepo_Passes(t *testing.T) {
	requireGitDoctor(t)
	repo := initGitRepoDoctor(t)
	restore := chdirT(t, repo)
	defer restore()

	if r := checkRepoFootprint(); !r.pass {
		t.Errorf("checkRepoFootprint in a clean repo: got fail %q", r.detail)
	}
}

func TestDoctor_RepoFootprint_ForbiddenFile_Fails(t *testing.T) {
	requireGitDoctor(t)
	repo := initGitRepoDoctor(t)
	restore := chdirT(t, repo)
	defer restore()

	if err := os.WriteFile(filepath.Join(repo, "MOM.md"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write MOM.md: %v", err)
	}

	r := checkRepoFootprint()
	if r.pass {
		t.Fatal("expected failure with MOM.md present at repo root")
	}
	if !strings.Contains(r.detail, "MOM.md") {
		t.Errorf("checkRepoFootprint detail = %q, want it to name MOM.md", r.detail)
	}
}

func requireGitDoctor(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
}

func initGitRepoDoctor(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return dir
}

func chdirT(t *testing.T, dir string) func() {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir %s: %v", dir, err)
	}
	return func() { os.Chdir(orig) }
}

// TestDoctor_MultipleFailures_AllReportedIndependently proves the top-level
// "mom doctor" command runs every check even when several fail, rather than
// stopping at the first failure — the core of the acceptance criteria.
func TestDoctor_MultipleFailures_AllReportedIndependently(t *testing.T) {
	home, paths := setupDoctorEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	if err := os.MkdirAll(paths.RecoveryDir, 0o700); err != nil {
		t.Fatalf("mkdir recovery dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(paths.RecoveryDir, "pending.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write recovery file: %v", err)
	}

	cmd := newRootCmd()
	cmd.SetArgs([]string{"doctor"})
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected mom doctor to exit with an error given multiple failing checks")
	}

	report := out.String()
	// Daemon, socket, Claude hooks, and recovery backlog should all be
	// failing here, independently — and every other check must still have
	// printed its own line rather than the run stopping early.
	for _, label := range []string{"Daemon", "Socket", "Claude hooks", "Codex hooks", "MCP", "Filesystem", "Recovery backlog", "Migrations", "FTS5", "Database", "Repo footprint"} {
		if !strings.Contains(report, label) {
			t.Errorf("doctor output missing expected check line %q:\n%s", label, report)
		}
	}
}

// TestDoctor_AllHealthy_RealDaemon is the one end-to-end test in this file:
// it builds the real "mom" binary, runs "mom install" against both agent
// directories present, then runs "mom doctor" and confirms every check
// passes and the process exits 0.
func TestDoctor_AllHealthy_RealDaemon(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a real binary; skipped in -short")
	}

	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "mom")
	build := exec.Command("go", "build", "-o", binPath, "./cmd/mom")
	build.Dir = repoRoot(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build mom: %v\n%s", err, out)
	}

	// Short-prefixed temp dir, not t.TempDir(): see
	// TestInstall_RealDaemon_StartsAndBecomesReachable's comment on the
	// sockaddr_un length limit (mom-6cz.1's report, tracked as mom-d1t).
	home, err := os.MkdirTemp("", "mom-it-")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	env := append(filterEnv(os.Environ(), "HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"),
		"HOME="+home,
		"XDG_DATA_HOME="+filepath.Join(home, "data"),
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"),
	)

	for _, dir := range []string{".claude", ".codex"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	install := exec.Command(binPath, "install")
	install.Env = env
	if out, err := install.CombinedOutput(); err != nil {
		t.Fatalf("mom install: %v\n%s", err, out)
	}

	paths, err := resolvePathsWithEnv(home)
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	t.Cleanup(func() { killDaemon(t, paths.PIDPath) })

	doctor := exec.Command(binPath, "doctor")
	doctor.Env = env
	out, err := doctor.CombinedOutput()
	if err != nil {
		t.Fatalf("mom doctor: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "✗") {
		t.Errorf("mom doctor reported a failing check on a freshly installed system:\n%s", out)
	}
}
