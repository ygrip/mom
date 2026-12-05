// install_test.go covers mom-6cz.1 ("mom install"): detection of Claude/
// Codex config directories, idempotent hook/MCP config merging, graceful
// handling of a missing agent directory, and a clear failure on a read-only
// config directory. Most tests stub startDaemonFunc to isolate the
// file-writing logic under test from actually spawning a background
// process; TestInstall_RealDaemon_StartsAndBecomesReachable is the one
// end-to-end test that builds the real "mom" binary and proves the daemon
// genuinely starts and answers.
package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"mom/internal/agentskill"
	"mom/internal/config"
	"mom/internal/daemon"
)

// setupInstallEnv creates a fresh isolated HOME/XDG environment (no ~/.claude
// or ~/.codex yet — tests create those themselves as needed) and stubs
// startDaemonFunc to a no-op so install's file-writing logic can be tested
// without spawning a real daemon process.
func setupInstallEnv(t *testing.T) (home string) {
	t.Helper()

	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))

	orig := startDaemonFunc
	startDaemonFunc = func(config.Paths) error { return nil }
	t.Cleanup(func() { startDaemonFunc = orig })

	// Skill install keys off executables on PATH; keep it off the real
	// machine's PATH so no test depends on which agents happen to be installed.
	origSkillInstall, origSkillUninstall := installSkillFunc, uninstallSkillFunc
	installSkillFunc = func() []agentskill.Result { return agentskill.InstallWithHome(skillRunner(nil), home) }
	uninstallSkillFunc = func() []agentskill.Result { return agentskill.UninstallWithHome(home) }
	t.Cleanup(func() { installSkillFunc, uninstallSkillFunc = origSkillInstall, origSkillUninstall })

	return home
}

func runInstallCmd(t *testing.T) {
	t.Helper()
	cmd := newRootCmd()
	cmd.SetArgs([]string{"install"})
	cmd.SetOut(new(testWriter))
	cmd.SetErr(new(testWriter))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mom install: %v", err)
	}
}

// testWriter discards output; install's own report formatting isn't what
// these tests assert on.
type testWriter struct{}

func (testWriter) Write(p []byte) (int, error) { return len(p), nil }

func readJSON(t *testing.T, path string) map[string]interface{} {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return raw
}

func readTOML(t *testing.T, path string) map[string]interface{} {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var raw map[string]interface{}
	if err := toml.Unmarshal(data, &raw); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return raw
}

func TestInstall_ClaudeOnly(t *testing.T) {
	home := setupInstallEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}

	runInstallCmd(t)

	settings := readJSON(t, filepath.Join(home, ".claude", "settings.json"))
	hooks, _ := settings["hooks"].(map[string]interface{})
	if hooks == nil {
		t.Fatal("settings.json has no \"hooks\" key")
	}
	for _, ev := range claudeHookEvents {
		groups, _ := hooks[ev.event].([]interface{})
		if len(groups) != 1 {
			t.Errorf("hooks[%s]: got %d groups, want 1", ev.event, len(groups))
		}
	}

	claudeJSON := readJSON(t, filepath.Join(home, ".claude.json"))
	servers, _ := claudeJSON["mcpServers"].(map[string]interface{})
	if servers == nil || servers["mom"] == nil {
		t.Fatal(".claude.json missing mcpServers.mom")
	}

	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Errorf("codex config.toml should not exist when .codex is absent, stat err = %v", err)
	}
}

func TestInstall_CodexOnly(t *testing.T) {
	home := setupInstallEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}

	runInstallCmd(t)

	cfg := readTOML(t, filepath.Join(home, ".codex", "config.toml"))
	hooks, _ := cfg["hooks"].(map[string]interface{})
	if hooks == nil {
		t.Fatal("config.toml has no \"hooks\" key")
	}
	for _, ev := range codexHookEvents {
		groups := asInterfaceSlice(hooks[ev.event])
		if len(groups) != 1 {
			t.Fatalf("hooks[%s]: got %d groups, want 1", ev.event, len(groups))
		}
		group, ok := groups[0].(map[string]interface{})
		if !ok {
			t.Fatalf("hooks[%s][0] is not a table: %#v", ev.event, groups[0])
		}
		entries := asInterfaceSlice(group["hooks"])
		if len(entries) != 1 {
			t.Fatalf("hooks[%s][0].hooks: got %d entries, want 1", ev.event, len(entries))
		}
		entry, ok := entries[0].(map[string]interface{})
		if !ok {
			t.Fatalf("hooks[%s][0].hooks[0] is not a table: %#v", ev.event, entries[0])
		}
		if entry["type"] != "command" {
			t.Errorf("hooks[%s][0].hooks[0].type = %#v, want \"command\"", ev.event, entry["type"])
		}
		cmd, _ := entry["command"].(string)
		if cmd == "" {
			t.Errorf("hooks[%s][0].hooks[0].command is empty", ev.event)
		}
		if _, hasArgs := entry["args"]; hasArgs {
			t.Errorf("hooks[%s][0].hooks[0] has an \"args\" field, Codex expects a single combined \"command\" string", ev.event)
		}
	}
	if features, _ := cfg["features"].(map[string]interface{}); features["hooks"] != true {
		t.Errorf("config.toml features.hooks = %#v, want true", features["hooks"])
	}
	servers, _ := cfg["mcp_servers"].(map[string]interface{})
	if servers == nil || servers["mom"] == nil {
		t.Fatal("config.toml missing mcp_servers.mom")
	}

	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Errorf("claude settings.json should not exist when .claude is absent, stat err = %v", err)
	}
}

// TestInstall_CodexHooks_MatchRealSchema round-trips installCodexConfig's
// output through the same toml library Codex CLI's own config loader uses,
// proving hooks.<Event> is a sequence (array of tables) rather than a single
// table — the exact shape mismatch that produced mom-ief's real
// "invalid type: map, expected a sequence in `hooks`" error.
func TestInstall_CodexHooks_MatchRealSchema(t *testing.T) {
	home := setupInstallEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}
	runInstallCmd(t)

	data, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}

	var decoded struct {
		Hooks map[string][]struct {
			Matcher string `toml:"matcher"`
			Hooks   []struct {
				Type    string `toml:"type"`
				Command string `toml:"command"`
			} `toml:"hooks"`
		} `toml:"hooks"`
		Features struct {
			Hooks bool `toml:"hooks"`
		} `toml:"features"`
	}
	if err := toml.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("config.toml does not decode against Codex's real schema (hooks.<Event> as []struct): %v", err)
	}

	if !decoded.Features.Hooks {
		t.Error("features.hooks should be true")
	}
	for _, ev := range codexHookEvents {
		groups := decoded.Hooks[ev.event]
		if len(groups) != 1 {
			t.Fatalf("hooks.%s: got %d groups, want 1", ev.event, len(groups))
		}
		if len(groups[0].Hooks) != 1 {
			t.Fatalf("hooks.%s[0].hooks: got %d entries, want 1", ev.event, len(groups[0].Hooks))
		}
		entry := groups[0].Hooks[0]
		if entry.Type != "command" {
			t.Errorf("hooks.%s[0].hooks[0].type = %q, want \"command\"", ev.event, entry.Type)
		}
		if entry.Command == "" {
			t.Errorf("hooks.%s[0].hooks[0].command is empty", ev.event)
		}
	}
}

func TestInstall_Both(t *testing.T) {
	home := setupInstallEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}

	runInstallCmd(t)

	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); err != nil {
		t.Errorf("claude settings.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); err != nil {
		t.Errorf("codex config.toml: %v", err)
	}
}

// TestInstall_MissingAgentDirs_NoFailure proves install succeeds (storage +
// daemon only) when neither agent's config directory exists.
func TestInstall_MissingAgentDirs_NoFailure(t *testing.T) {
	setupInstallEnv(t)
	runInstallCmd(t) // fails the test via t.Fatalf if RunE returns an error
}

// TestInstall_Idempotent proves a second install run neither duplicates
// mom's own hook/MCP entries nor disturbs unrelated content a user (or
// another tool) already put in the same files.
func TestInstall_Idempotent(t *testing.T) {
	home := setupInstallEnv(t)
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}

	// Seed settings.json with an unrelated hook and an unrelated top-level
	// key, to prove install merges rather than overwrites.
	seed := map[string]interface{}{
		"unrelatedSetting": "keep-me",
		"hooks": map[string]interface{}{
			"Stop": []interface{}{
				map[string]interface{}{
					"hooks": []interface{}{
						map[string]interface{}{
							"type":    "command",
							"command": "/usr/local/bin/some-other-tool",
						},
					},
				},
			},
		},
	}
	data, err := json.Marshal(seed)
	if err != nil {
		t.Fatalf("marshal seed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), data, 0o600); err != nil {
		t.Fatalf("write seed settings.json: %v", err)
	}

	runInstallCmd(t)
	runInstallCmd(t)

	settings := readJSON(t, filepath.Join(claudeDir, "settings.json"))
	if settings["unrelatedSetting"] != "keep-me" {
		t.Errorf("unrelatedSetting not preserved: %#v", settings["unrelatedSetting"])
	}
	hooks, _ := settings["hooks"].(map[string]interface{})
	stopGroups, _ := hooks["Stop"].([]interface{})
	if len(stopGroups) != 2 {
		t.Fatalf("hooks[Stop]: got %d groups after 2 installs, want 2 (1 pre-existing + 1 mom's, not duplicated)", len(stopGroups))
	}
	for _, ev := range claudeHookEvents {
		groups, _ := hooks[ev.event].([]interface{})
		momGroups := 0
		for _, g := range groups {
			group, _ := g.(map[string]interface{})
			entries, _ := group["hooks"].([]interface{})
			if entriesHaveCommand(entries, mustExecutable(t), []string{"hook", "claude", ev.sub}) {
				momGroups++
			}
		}
		if momGroups != 1 {
			t.Errorf("hooks[%s]: found mom's own entry %d times after 2 installs, want 1", ev.event, momGroups)
		}
	}

	cfg := readTOML(t, filepath.Join(home, ".codex", "config.toml"))
	codexHooks, _ := cfg["hooks"].(map[string]interface{})
	for _, ev := range codexHookEvents {
		groups := asInterfaceSlice(codexHooks[ev.event])
		if len(groups) != 1 {
			t.Errorf("codex hooks[%s]: got %d groups after 2 installs, want 1 (not duplicated)", ev.event, len(groups))
		}
	}
}

func mustExecutable(t *testing.T) string {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return bin
}

// TestInstall_ReadOnlyClaudeDir_ClearError proves a read-only ~/.claude
// fails install with a clear, wrapped error rather than a panic or a
// cryptic low-level message.
func TestInstall_ReadOnlyClaudeDir_ClearError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits only")
	}
	home := setupInstallEnv(t)
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	if err := os.Chmod(claudeDir, 0o500); err != nil {
		t.Fatalf("chmod .claude read-only: %v", err)
	}
	t.Cleanup(func() { os.Chmod(claudeDir, 0o755) }) // let t.TempDir() clean up

	cmd := newRootCmd()
	cmd.SetArgs([]string{"install"})
	cmd.SetOut(new(testWriter))
	cmd.SetErr(new(testWriter))
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected install to fail on a read-only Claude config dir, got nil error")
	}
	if !strings.Contains(err.Error(), "configure Claude hooks") {
		t.Errorf("error should clearly name the failing step, got: %v", err)
	}
}

// TestInstall_RealDaemonLifecycle exercises installation, reinstallation and
// MCP autostart using a real binary and an isolated HOME/XDG environment.
func TestInstall_RealDaemonLifecycle(t *testing.T) {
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

	// A short-prefixed temp dir, not t.TempDir(): that helper names the
	// directory after the full test function name, and this test's name is
	// long enough that the resulting mom.sock path exceeds macOS/Linux's
	// ~104-byte sockaddr_un limit, causing the daemon's Listen to fail in a
	// way that looks identical to "never started" from install's side (see
	// mom-6cz.1's report — this is a real, if narrow, production
	// constraint: any XDG_CACHE_HOME long enough to push CacheDir/mom.sock
	// past that limit breaks daemon startup the same way).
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

	install := exec.Command(binPath, "install")
	install.Env = env
	if out, err := install.CombinedOutput(); err != nil {
		logData, _ := os.ReadFile(filepath.Join(home, "cache", "mom", "daemon.log"))
		t.Fatalf("mom install: %v\n%s\n--- daemon.log ---\n%s", err, out, logData)
	}

	paths, err := resolvePathsWithEnv(home)
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	t.Cleanup(func() { killDaemon(t, paths.PIDPath) })

	if !daemonReachable(paths.SocketPath, 2*time.Second) {
		t.Fatalf("daemon at %s not reachable after install", paths.SocketPath)
	}

	originalPID, err := os.ReadFile(paths.PIDPath)
	if err != nil {
		t.Fatalf("read original daemon pid: %v", err)
	}
	reinstall := exec.Command(binPath, "install")
	reinstall.Env = env
	if out, err := reinstall.CombinedOutput(); err != nil {
		t.Fatalf("mom reinstall: %v\n%s", err, out)
	}
	newPID, err := os.ReadFile(paths.PIDPath)
	if err != nil {
		t.Fatalf("read restarted daemon pid: %v", err)
	}
	if string(originalPID) == string(newPID) {
		t.Fatalf("reinstall kept the old daemon pid %s", originalPID)
	}
	if !daemonReachable(paths.SocketPath, 2*time.Second) {
		t.Fatal("daemon not reachable after reinstall")
	}

	if err := daemon.StopDaemon(paths.PIDPath); err != nil {
		t.Fatalf("stop daemon before MCP test: %v", err)
	}
	mcp := exec.Command(binPath, "mcp")
	mcp.Env = env
	mcp.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_projects","arguments":{}}}` + "\n")
	if out, err := mcp.CombinedOutput(); err != nil || strings.Contains(string(out), "daemon unreachable") {
		t.Fatalf("MCP call after daemon stopped: %v\n%s", err, out)
	}
	if !daemonReachable(paths.SocketPath, 2*time.Second) {
		t.Fatal("MCP call did not start the daemon")
	}

	if err := daemon.StopDaemon(paths.PIDPath); err != nil {
		t.Fatalf("stop daemon before disabled-autostart test: %v", err)
	}
	if err := os.WriteFile(paths.ConfigPath, []byte("[daemon]\nautostart = false\n"), 0o600); err != nil {
		t.Fatalf("disable autostart: %v", err)
	}
	mcpDisabled := exec.Command(binPath, "mcp")
	mcpDisabled.Env = env
	mcpDisabled.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_projects","arguments":{}}}` + "\n")
	out, err := mcpDisabled.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "daemon unreachable") {
		t.Fatalf("MCP call with autostart disabled: %v\n%s", err, out)
	}
	if daemonReachable(paths.SocketPath, 300*time.Millisecond) {
		t.Fatal("MCP call started daemon with autostart disabled")
	}
}

// resolvePathsWithEnv computes config.Paths as they'd resolve for a process
// with the given HOME (and the matching XDG env vars TestInstall_RealDaemon
// set for the subprocess), without needing to mutate this test process's
// own environment.
func resolvePathsWithEnv(home string) (config.Paths, error) {
	dataDir := filepath.Join(home, "data", "mom")
	cacheDir := filepath.Join(home, "cache", "mom")
	return config.Paths{
		DataDir:     dataDir,
		DBPath:      filepath.Join(dataDir, "mom.db"),
		JournalDir:  filepath.Join(dataDir, "journal"),
		RecoveryDir: filepath.Join(dataDir, "recovery"),
		ConfigPath:  filepath.Join(dataDir, "config.toml"),
		CacheDir:    cacheDir,
		SocketPath:  filepath.Join(cacheDir, "mom.sock"),
		PIDPath:     filepath.Join(cacheDir, "mom.pid"),
	}, nil
}

func killDaemon(t *testing.T, pidPath string) {
	t.Helper()
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return // never started, or already exited and cleaned up its own pidfile
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return
	}
	_ = daemon.TerminateProcess(pid)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !daemon.ProcessAlive(pid) {
			return // exited
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("daemon pid %d did not exit within 5s of a terminate request", pid)
	_ = daemon.KillProcess(pid)
}

// filterEnv drops any entry in env whose key is in drop. Duplicate keys in
// a child process's environment resolve to whichever occurrence the C
// library's getenv() finds first (typically the earliest), so simply
// appending overrides to os.Environ() is not reliable when the parent
// process already has that variable set — the override must replace, not
// just follow, the original.
func filterEnv(env []string, drop ...string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key := strings.SplitN(kv, "=", 2)[0]
		keep := true
		for _, d := range drop {
			if key == d {
				keep = false
				break
			}
		}
		if keep {
			out = append(out, kv)
		}
	}
	return out
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	// cmd/mom -> repo root is two levels up.
	return filepath.Join(wd, "..", "..")
}
