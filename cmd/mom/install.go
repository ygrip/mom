// install.go implements "mom install" (mom-6cz.1, MOM_IMPLEMENTATION_PLAN_v2.md
// §27): detect supported coding agents, configure their global hooks and MCP
// registration, create mom's centralized storage, start the daemon, and
// report what was done. There is deliberately no per-project initialization
// (§5): every file this command touches lives under the user's home
// directory (~/.claude, ~/.claude.json, ~/.codex, XDG dirs), never inside a
// repository.
//
// Detection is presence-based: an agent is "installed" if its global config
// directory (~/.claude or ~/.codex) already exists. An absent directory is
// not an error — install simply skips that agent, matching the acceptance
// criteria that a Claude-only or Codex-only machine installs cleanly.
//
// Hook/MCP config formats:
//
//   - Claude Code hooks live in ~/.claude/settings.json under a "hooks" key,
//     one array of matcher-group objects per event name; a group with no
//     "matcher" fires for every occurrence of that event
//     (code.claude.com/docs/en/hooks, confirmed alongside mom-1ck.8's
//     stdin/stdout contract verification). mom's own hook subcommands
//     (internal/hooks/claude.NewCommand) need no matcher since none of them
//     are tool-specific.
//   - Claude Code MCP servers available in every project ("user scope") are
//     stored under a top-level "mcpServers" key in ~/.claude.json, a
//     different file from settings.json (code.claude.com/docs/en/mcp).
//   - Codex CLI hooks live in ~/.codex/config.toml as an ARRAY of
//     matcher-group tables per event ("[[hooks.<Event>]]", not a single
//     "[hooks.<Event>]" table — an earlier version of this file guessed
//     wrong here and shipped a real bug, see mom-ief), each group holding
//     its own "hooks" array of command entries shaped
//     {type="command", command="<single shell string>"} (one combined
//     command string, not separate command+args fields) (learn.chatgpt.com/
//     docs/hooks). A "[features] hooks = true" table is written alongside
//     to make sure hooks are enabled regardless of a given Codex version's
//     default. mcp_servers.<name> keeps the same single-table-per-server
//     shape as before. Codex's own hook command tree
//     (internal/hooks/codex.NewCommand) wires 4 of Claude's 6 events — see
//     that package's doc comment for why Stop and PreCompact are not wired
//     — so only those 4 are configured here.
//
// Every write merges into whatever the target file already contains
// (preserving unrelated hooks/servers a user configured by hand) and is
// idempotent: re-running install recognizes mom's own entries by their
// command+args and does not duplicate them.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"

	"mom/internal/agentskill"
	"mom/internal/config"
	"mom/internal/daemon"
)

// hookEvent pairs a hook adapter's cobra subcommand name with the event
// name its target agent's config format expects.
type hookEvent struct {
	event string // hook-config event key (both Claude's JSON and Codex's TOML use the same names)
	sub   string // "mom hook <agent> <sub>"
}

// claudeHookEvents mirrors internal/hooks/claude.NewCommand's six
// subcommands, in the order they're wired there.
var claudeHookEvents = []hookEvent{
	{"SessionStart", "session-start"},
	{"UserPromptSubmit", "user-prompt-submit"},
	{"PostToolUse", "post-tool-use"},
	{"Stop", "stop"},
	{"SessionEnd", "session-end"},
	{"PreCompact", "pre-compact"},
}

// codexHookEvents mirrors internal/hooks/codex.NewCommand's four wired
// subcommands (Stop and PreCompact are intentionally absent there).
var codexHookEvents = []hookEvent{
	{"SessionStart", "session-start"},
	{"UserPromptSubmit", "user-prompt-submit"},
	{"PostToolUse", "post-tool-use"},
	{"SessionEnd", "session-end"},
}

// installReport records what "mom install" actually did, for the final
// status table (§27's example output).
type installReport struct {
	claudeHooks bool
	claudeMCP   bool
	codexHooks  bool
	codexMCP    bool
	daemon      bool
	database    bool
	skills      []agentskill.Result
}

// startDaemonFunc starts (or confirms already-running) the mom daemon.
// Overridable in tests so install's file-writing logic can be tested
// without spawning a real background process.
var startDaemonFunc = startDaemonProcess

func newInstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "install",
		Short: "Detect coding agents and configure mom's global hooks, MCP, and daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runInstall(cmd)
		},
	}
}

func runInstall(cmd *cobra.Command) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("install: resolve home directory: %w", err)
	}

	momBin, err := os.Executable()
	if err != nil {
		return fmt.Errorf("install: resolve mom executable path: %w", err)
	}

	var report installReport

	claudeDir := filepath.Join(home, ".claude")
	if dirExists(claudeDir) {
		if err := installClaudeHooks(claudeDir, momBin); err != nil {
			return fmt.Errorf("install: configure Claude hooks: %w", err)
		}
		report.claudeHooks = true

		if err := installClaudeMCP(home, momBin); err != nil {
			return fmt.Errorf("install: configure Claude MCP: %w", err)
		}
		report.claudeMCP = true
	}

	codexDir := filepath.Join(home, ".codex")
	if dirExists(codexDir) {
		if err := installCodexConfig(codexDir, momBin); err != nil {
			return fmt.Errorf("install: configure Codex hooks and MCP: %w", err)
		}
		report.codexHooks = true
		report.codexMCP = true
	}

	// The agent skill is an add-on to hooks+MCP: a conflict or warning is
	// shown in the report but does not abort the install.
	report.skills = installSkillFunc()

	// openDB (common.go) resolves paths, creates every centralized storage
	// directory (config.NewPaths), and migrates the database — validating
	// storage and the database in one step before the daemon takes over
	// its own handle on the same file.
	sqlDB, err := openDB()
	if err != nil {
		return fmt.Errorf("install: create centralized storage: %w", err)
	}
	sqlDB.Close()
	report.database = true

	paths, err := config.NewPaths()
	if err != nil {
		return fmt.Errorf("install: resolve mom paths: %w", err)
	}
	if err := startDaemonFunc(paths); err != nil {
		return fmt.Errorf("install: start daemon: %w", err)
	}
	report.daemon = true

	printInstallReport(cmd, report)
	return nil
}

func printInstallReport(cmd *cobra.Command, r installReport) {
	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "Mom installed.")
	fmt.Fprintln(out)
	if r.claudeHooks {
		fmt.Fprintln(out, "Claude hooks   ✓")
	} else {
		fmt.Fprintln(out, "Claude hooks   - (not detected)")
	}
	if r.codexHooks {
		fmt.Fprintln(out, "Codex hooks    ✓")
	} else {
		fmt.Fprintln(out, "Codex hooks    - (not detected)")
	}
	printSkillReport(out, r.skills)
	if r.daemon {
		fmt.Fprintln(out, "Mom daemon     ✓")
	}
	if r.claudeMCP || r.codexMCP {
		fmt.Fprintln(out, "Mom MCP        ✓")
	} else {
		fmt.Fprintln(out, "Mom MCP        - (not detected)")
	}
	if r.database {
		fmt.Fprintln(out, "Database       ✓")
	}
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// installClaudeHooks merges mom's hook commands into
// ~/.claude/settings.json's "hooks" key, adding one matcher group per event
// mom doesn't already have an entry for. Existing content (other hooks,
// other settings.json keys) is preserved untouched.
func installClaudeHooks(claudeDir, momBin string) error {
	settingsPath := filepath.Join(claudeDir, "settings.json")

	raw, err := readJSONObject(settingsPath)
	if err != nil {
		return err
	}

	hooksRaw, _ := raw["hooks"].(map[string]interface{})
	if hooksRaw == nil {
		hooksRaw = map[string]interface{}{}
	}

	for _, ev := range claudeHookEvents {
		args := []string{"hook", "claude", ev.sub}
		groups, _ := hooksRaw[ev.event].([]interface{})
		groups, _ = filterGroups(groups, claudeEntryIsStaleMom(momBin, args))
		if !claudeGroupsHaveCommand(groups, momBin, args) {
			groups = append(groups, map[string]interface{}{
				"hooks": []interface{}{
					map[string]interface{}{
						"type":    "command",
						"command": momBin,
						"args":    stringsToInterfaces(args),
					},
				},
			})
		}
		hooksRaw[ev.event] = groups
	}
	raw["hooks"] = hooksRaw

	return writeJSONObject(settingsPath, raw)
}

// installClaudeMCP registers mom as a user-scope MCP server in
// ~/.claude.json's top-level "mcpServers" key, available in every project.
func installClaudeMCP(home, momBin string) error {
	claudeJSONPath := filepath.Join(home, ".claude.json")

	raw, err := readJSONObject(claudeJSONPath)
	if err != nil {
		return err
	}

	servers, _ := raw["mcpServers"].(map[string]interface{})
	if servers == nil {
		servers = map[string]interface{}{}
	}
	servers["mom"] = map[string]interface{}{
		"command": momBin,
		"args":    stringsToInterfaces([]string{"mcp"}),
	}
	raw["mcpServers"] = servers

	return writeJSONObject(claudeJSONPath, raw)
}

// installCodexConfig merges mom's hook commands and MCP server registration
// into ~/.codex/config.toml, preserving any existing content.
func installCodexConfig(codexDir, momBin string) error {
	configPath := filepath.Join(codexDir, "config.toml")

	raw := map[string]interface{}{}
	if data, err := os.ReadFile(configPath); err == nil {
		if err := toml.Unmarshal(data, &raw); err != nil {
			return fmt.Errorf("parse %s: %w", configPath, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", configPath, err)
	}

	hooksRaw, _ := raw["hooks"].(map[string]interface{})
	if hooksRaw == nil {
		hooksRaw = map[string]interface{}{}
	}
	for _, ev := range codexHookEvents {
		args := []string{"hook", "codex", ev.sub}
		wantCommand := codexCommandString(momBin, args)
		groups := asInterfaceSlice(hooksRaw[ev.event])
		groups, _ = filterGroups(groups, codexEntryIsStaleMom(momBin, args))
		if !codexGroupsHaveCommand(groups, wantCommand) {
			groups = append(groups, map[string]interface{}{
				"hooks": []interface{}{
					map[string]interface{}{
						"type":    "command",
						"command": wantCommand,
					},
				},
			})
		}
		hooksRaw[ev.event] = groups
	}
	raw["hooks"] = hooksRaw

	features, _ := raw["features"].(map[string]interface{})
	if features == nil {
		features = map[string]interface{}{}
	}
	features["hooks"] = true
	raw["features"] = features

	servers, _ := raw["mcp_servers"].(map[string]interface{})
	if servers == nil {
		servers = map[string]interface{}{}
	}
	servers["mom"] = map[string]interface{}{
		"command": momBin,
		"args":    stringsToInterfaces([]string{"mcp"}),
	}
	raw["mcp_servers"] = servers

	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(raw); err != nil {
		return fmt.Errorf("encode %s: %w", configPath, err)
	}
	return writeFileAtomic(configPath, buf.Bytes())
}

// claudeGroupsHaveCommand reports whether groups (settings.json's per-event
// array of matcher-group objects) already contains a command entry for
// momBin+args, one level deeper than entriesHaveCommand since each group
// wraps its own "hooks" array.
func claudeGroupsHaveCommand(groups []interface{}, command string, args []string) bool {
	for _, g := range groups {
		group, ok := g.(map[string]interface{})
		if !ok {
			continue
		}
		entries, _ := group["hooks"].([]interface{})
		if entriesHaveCommand(entries, command, args) {
			return true
		}
	}
	return false
}

// entriesHaveCommand reports whether entries (a flat array of command
// objects, as used directly by Codex's per-event hooks array) already
// contains one matching command+args exactly.
func entriesHaveCommand(entries []interface{}, command string, args []string) bool {
	for _, e := range entries {
		entry, ok := e.(map[string]interface{})
		if !ok {
			continue
		}
		if commandEntryMatches(entry, command, args) {
			return true
		}
	}
	return false
}

func commandEntryMatches(entry map[string]interface{}, command string, args []string) bool {
	cmd, _ := entry["command"].(string)
	if cmd != command {
		return false
	}
	rawArgs, _ := entry["args"].([]interface{})
	if len(rawArgs) != len(args) {
		return false
	}
	for i, want := range args {
		got, ok := rawArgs[i].(string)
		if !ok || got != want {
			return false
		}
	}
	return true
}

// codexCommandString combines momBin and args into the single shell command
// string Codex's hook entry "command" field expects (unlike Claude's, which
// keeps command and args as separate fields). Each part is single-quoted,
// with embedded single quotes escaped as '\”, so a path or arg containing
// spaces is passed through as one argument rather than being split by the
// shell Codex invokes it with.
func codexCommandString(momBin string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, shellQuote(momBin))
	for _, a := range args {
		parts = append(parts, shellQuote(a))
	}
	return strings.Join(parts, " ")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// codexGroupsHaveCommand is codexHookEvents' equivalent of
// claudeGroupsHaveCommand: groups is Codex's per-event array of matcher-group
// tables (each with its own "hooks" array), and a match is by the single
// combined "command" string rather than separate command+args fields.
func codexGroupsHaveCommand(groups []interface{}, wantCommand string) bool {
	for _, g := range groups {
		group, ok := g.(map[string]interface{})
		if !ok {
			continue
		}
		entries := asInterfaceSlice(group["hooks"])
		if codexEntriesHaveCommand(entries, wantCommand) {
			return true
		}
	}
	return false
}

func codexEntriesHaveCommand(entries []interface{}, wantCommand string) bool {
	for _, e := range entries {
		entry, ok := e.(map[string]interface{})
		if !ok {
			continue
		}
		if codexEntryMatches(entry, wantCommand) {
			return true
		}
	}
	return false
}

// codexEntryMatches reports whether entry is a {type="command", command=...}
// object matching wantCommand exactly.
func codexEntryMatches(entry map[string]interface{}, wantCommand string) bool {
	cmd, _ := entry["command"].(string)
	return cmd == wantCommand
}

// asInterfaceSlice normalizes v into []interface{}, handling both the
// []interface{} shape a value built from scratch in Go has and the
// []map[string]interface{} shape BurntSushi's TOML decoder produces for an
// array of tables ([[...]]) decoded into interface{} — config.toml's
// "hooks.<Event>.hooks" arrays hit exactly this case on every re-read.
func asInterfaceSlice(v interface{}) []interface{} {
	switch vv := v.(type) {
	case []interface{}:
		return vv
	case []map[string]interface{}:
		out := make([]interface{}, len(vv))
		for i, m := range vv {
			out[i] = m
		}
		return out
	default:
		return nil
	}
}

func stringsToInterfaces(ss []string) []interface{} {
	out := make([]interface{}, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// readJSONObject reads and decodes a JSON object file, returning an empty
// object if the file does not exist yet.
func readJSONObject(path string) (map[string]interface{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]interface{}{}, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	raw := map[string]interface{}{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return raw, nil
}

func writeJSONObject(path string, raw map[string]interface{}) error {
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	data = append(data, '\n')
	return writeFileAtomic(path, data)
}

// writeFileAtomic writes data to a temp file in path's directory and
// renames it into place, so a reader (or another mom install run) never
// observes a partially-written config file. The target's own permissions
// (0600) protect config that may reference mom's own binary path but never
// carries secrets itself.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".mom-install-*")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op once the rename below succeeds

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write %s: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmpPath, err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("chmod %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmpPath, path, err)
	}
	return nil
}

// startDaemonProcess restarts a running daemon so an installation or upgrade
// uses the installed executable, then waits until the daemon is reachable.
func startDaemonProcess(paths config.Paths) error {
	if daemonReachable(paths.SocketPath, 2*time.Second) {
		pidData, err := os.ReadFile(paths.PIDPath)
		if err != nil {
			return fmt.Errorf("cannot restart reachable daemon without its pidfile: %w", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
		if err != nil || pid <= 0 || !daemon.ProcessAlive(pid) {
			return fmt.Errorf("cannot restart reachable daemon: invalid or stale pidfile %s", paths.PIDPath)
		}
		if err := daemon.StopDaemon(paths.PIDPath); err != nil {
			return fmt.Errorf("stop existing daemon: %w", err)
		}
	}

	// A service manager may have restarted the daemon already.
	if daemonReachable(paths.SocketPath, 300*time.Millisecond) {
		return nil
	}

	momBin, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve mom executable: %w", err)
	}

	if runtime.GOOS == "darwin" && restartLaunchAgent(momBin, runLaunchctl) {
		return awaitDaemon(paths, launchAgentStartupBudget)
	}

	logPath := filepath.Join(paths.CacheDir, "daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open daemon log %s: %w", logPath, err)
	}
	defer logFile.Close()

	cmd := exec.Command(momBin, "daemon")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	// Detach the daemon into its own session so it outlives this
	// short-lived install command instead of being killed alongside it.
	daemon.DetachChild(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon process: %w", err)
	}
	return awaitDaemon(paths, spawnStartupBudget)
}

// spawnStartupBudget is how long a directly spawned daemon gets to answer.
const spawnStartupBudget = 5 * time.Second

// awaitDaemon waits until a just-started daemon answers.
func awaitDaemon(paths config.Paths, startupBudget time.Duration) error {
	deadline := time.Now().Add(startupBudget)
	for time.Now().Before(deadline) {
		if daemonReachable(paths.SocketPath, 300*time.Millisecond) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not become reachable at %s within %s", paths.SocketPath, startupBudget)
}

func daemonReachable(socketPath string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, ok := daemon.TryContext(ctx, socketPath, daemon.Request{Version: daemon.CurrentVersion, Action: "revision"}, timeout)
	return ok
}
