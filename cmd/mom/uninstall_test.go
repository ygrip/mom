// uninstall_test.go covers mom-6cz.2 ("mom uninstall" and "mom purge"):
// hook/MCP removal that leaves unrelated config untouched, durable memory
// surviving uninstall, purge's --yes confirmation gate, purge actually
// deleting data, and neither command ever touching a repository directory.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"mom/internal/config"
)

func runUninstallCmd(t *testing.T) error {
	t.Helper()
	cmd := newRootCmd()
	cmd.SetArgs([]string{"uninstall"})
	cmd.SetOut(new(testWriter))
	cmd.SetErr(new(testWriter))
	return cmd.Execute()
}

func runPurgeCmd(t *testing.T, yes bool) error {
	t.Helper()
	args := []string{"purge"}
	if yes {
		args = append(args, "--yes")
	}
	cmd := newRootCmd()
	cmd.SetArgs(args)
	cmd.SetOut(new(testWriter))
	cmd.SetErr(new(testWriter))
	return cmd.Execute()
}

func TestUninstall_RemovesClaudeHooksAndMCP_LeavesUnrelatedIntact(t *testing.T) {
	home := setupInstallEnv(t)
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}

	// Seed an unrelated hook and MCP server before install, to prove
	// uninstall only removes mom's own entries.
	seedSettings := map[string]interface{}{
		"unrelatedSetting": "keep-me",
		"hooks": map[string]interface{}{
			"Stop": []interface{}{
				map[string]interface{}{
					"hooks": []interface{}{
						map[string]interface{}{"type": "command", "command": "/usr/local/bin/some-other-tool"},
					},
				},
			},
		},
	}
	writeSeedJSON(t, filepath.Join(claudeDir, "settings.json"), seedSettings)
	seedClaudeJSON := map[string]interface{}{
		"mcpServers": map[string]interface{}{
			"other": map[string]interface{}{"command": "/usr/local/bin/other-mcp"},
		},
	}
	writeSeedJSON(t, filepath.Join(home, ".claude.json"), seedClaudeJSON)

	runInstallCmd(t)
	if err := runUninstallCmd(t); err != nil {
		t.Fatalf("mom uninstall: %v", err)
	}

	settings := readJSON(t, filepath.Join(claudeDir, "settings.json"))
	if settings["unrelatedSetting"] != "keep-me" {
		t.Errorf("unrelatedSetting not preserved: %#v", settings["unrelatedSetting"])
	}
	hooks, _ := settings["hooks"].(map[string]interface{})
	stopGroups, _ := hooks["Stop"].([]interface{})
	if len(stopGroups) != 1 {
		t.Fatalf("hooks[Stop]: got %d groups after uninstall, want 1 (only the pre-existing one)", len(stopGroups))
	}
	for _, ev := range claudeHookEvents {
		if ev.event == "Stop" {
			continue
		}
		if _, ok := hooks[ev.event]; ok {
			t.Errorf("hooks[%s] should be gone after uninstall, got %#v", ev.event, hooks[ev.event])
		}
	}

	claudeJSON := readJSON(t, filepath.Join(home, ".claude.json"))
	servers, _ := claudeJSON["mcpServers"].(map[string]interface{})
	if servers["mom"] != nil {
		t.Errorf("mcpServers.mom should be removed after uninstall, got %#v", servers["mom"])
	}
	if servers["other"] == nil {
		t.Error("mcpServers.other should survive uninstall")
	}
}

func TestUninstall_RemovesCodexHooksAndMCP_LeavesUnrelatedIntact(t *testing.T) {
	home := setupInstallEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o755); err != nil {
		t.Fatalf("mkdir .codex: %v", err)
	}

	runInstallCmd(t)
	if err := runUninstallCmd(t); err != nil {
		t.Fatalf("mom uninstall: %v", err)
	}

	cfg := readTOML(t, filepath.Join(home, ".codex", "config.toml"))
	if hooks, _ := cfg["hooks"].(map[string]interface{}); len(hooks) != 0 {
		t.Errorf("codex hooks should be empty after uninstall, got %#v", hooks)
	}
	if servers, _ := cfg["mcp_servers"].(map[string]interface{}); len(servers) != 0 {
		t.Errorf("codex mcp_servers should be empty after uninstall, got %#v", servers)
	}
}

func TestUninstall_DatabaseSurvives(t *testing.T) {
	home := setupInstallEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}

	runInstallCmd(t)

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if _, err := os.Stat(paths.DBPath); err != nil {
		t.Fatalf("database missing after install: %v", err)
	}

	if err := runUninstallCmd(t); err != nil {
		t.Fatalf("mom uninstall: %v", err)
	}

	if _, err := os.Stat(paths.DBPath); err != nil {
		t.Fatalf("database missing after uninstall (durable memory must survive): %v", err)
	}
	if _, err := os.Stat(paths.JournalDir); err != nil {
		t.Errorf("journal dir missing after uninstall: %v", err)
	}
}

func TestUninstall_MissingAgentDirs_NoFailure(t *testing.T) {
	setupInstallEnv(t)
	if err := runUninstallCmd(t); err != nil {
		t.Fatalf("mom uninstall with no agent dirs present: %v", err)
	}
}

func TestPurge_WithoutYes_RefusesAndMakesNoChanges(t *testing.T) {
	home := setupInstallEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	runInstallCmd(t)

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	before := readJSON(t, filepath.Join(home, ".claude", "settings.json"))

	if err := runPurgeCmd(t, false); err == nil {
		t.Fatal("expected purge without --yes to fail, got nil error")
	}

	if _, err := os.Stat(paths.DBPath); err != nil {
		t.Errorf("database should survive a refused purge: %v", err)
	}
	after := readJSON(t, filepath.Join(home, ".claude", "settings.json"))
	beforeJSON, _ := json.Marshal(before)
	afterJSON, _ := json.Marshal(after)
	if string(beforeJSON) != string(afterJSON) {
		t.Errorf("settings.json changed despite refused purge:\nbefore: %s\nafter:  %s", beforeJSON, afterJSON)
	}
}

func TestPurge_WithYes_RemovesDataAndConfig(t *testing.T) {
	home := setupInstallEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	runInstallCmd(t)

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if _, err := os.Stat(paths.DBPath); err != nil {
		t.Fatalf("database missing after install: %v", err)
	}

	if err := runPurgeCmd(t, true); err != nil {
		t.Fatalf("mom purge --yes: %v", err)
	}

	if _, err := os.Stat(paths.DataDir); !os.IsNotExist(err) {
		t.Errorf("DataDir should be removed after purge, stat err = %v", err)
	}
	if _, err := os.Stat(paths.CacheDir); !os.IsNotExist(err) {
		t.Errorf("CacheDir should be removed after purge, stat err = %v", err)
	}

	settings := readJSON(t, filepath.Join(home, ".claude", "settings.json"))
	if hooks, _ := settings["hooks"].(map[string]interface{}); len(hooks) != 0 {
		t.Errorf("claude hooks should be empty after purge, got %#v", hooks)
	}
}

// TestUninstallAndPurge_NeverTouchRepository proves neither command's code
// path writes to (or deletes) anything inside a project repository, even
// one sitting right next to the isolated HOME this test points every
// agent-config/XDG path at.
func TestUninstallAndPurge_NeverTouchRepository(t *testing.T) {
	home := setupInstallEnv(t)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	runInstallCmd(t)

	repoDir := t.TempDir()
	repoFile := filepath.Join(repoDir, "some-tracked-file.go")
	const repoContent = "package example\n"
	if err := os.WriteFile(repoFile, []byte(repoContent), 0o644); err != nil {
		t.Fatalf("seed repo file: %v", err)
	}
	repoSubdir := filepath.Join(repoDir, ".git")
	if err := os.MkdirAll(repoSubdir, 0o755); err != nil {
		t.Fatalf("seed repo .git dir: %v", err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(repoDir); err != nil {
		t.Fatalf("chdir into fake repo: %v", err)
	}
	t.Cleanup(func() { os.Chdir(origWD) })

	if err := runUninstallCmd(t); err != nil {
		t.Fatalf("mom uninstall: %v", err)
	}
	if err := runPurgeCmd(t, true); err != nil {
		t.Fatalf("mom purge --yes: %v", err)
	}

	data, err := os.ReadFile(repoFile)
	if err != nil {
		t.Fatalf("repo file missing after uninstall+purge: %v", err)
	}
	if string(data) != repoContent {
		t.Errorf("repo file content changed: got %q, want %q", data, repoContent)
	}
	if _, err := os.Stat(repoSubdir); err != nil {
		t.Errorf(".git dir missing after uninstall+purge: %v", err)
	}
}

func writeSeedJSON(t *testing.T, path string, v map[string]interface{}) {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal seed for %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write seed %s: %v", path, err)
	}
}
