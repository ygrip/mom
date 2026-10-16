// uninstall.go implements "mom uninstall" and "mom purge" (mom-6cz.2,
// MOM_IMPLEMENTATION_PLAN_v2.md §40): the inverse of install.go's hook/MCP
// registration, plus a separate, explicitly-confirmed destructive command
// for removing mom's actual data. Like install.go, every path touched here
// lives under the user's home directory or XDG dirs — never inside a
// repository.
//
// mom uninstall removes only what install.go added to
// ~/.claude/settings.json, ~/.claude.json, ~/.codex/config.toml, and the
// mom-managed agent skill files (~/.agents/skills/mom, ~/.claude/skills/mom)
// (matched by exact command+args, so a user's own unrelated hooks/MCP
// servers are left untouched) and never touches the database, journal,
// recovery directory, or daemon process. Durable memory survives an
// uninstall by construction: nothing in this command's code path
// references DBPath/JournalDir/RecoveryDir at all.
//
// mom purge is the separate, explicit, destructive command §40 asks for:
// it performs the same hook/MCP removal as uninstall, then stops the
// daemon and deletes mom's entire data and cache directories. It refuses
// to run without --yes, making no changes at all in that case, since this
// is a scriptable CLI tool rather than an interactive one an accidental
// keystroke could confirm.
package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"

	"mom/internal/agentskill"
	"mom/internal/config"
	"mom/internal/daemon"
)

// uninstallReport records what "mom uninstall" actually removed, mirroring
// installReport's shape for a symmetric status table.
type uninstallReport struct {
	claudeHooks bool
	claudeMCP   bool
	codexHooks  bool
	codexMCP    bool
	skills      []agentskill.Result
}

func newUninstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: "Remove mom's hooks and MCP registration (durable memory is untouched)",
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := runUninstall()
			if err != nil {
				return err
			}
			printUninstallReport(cmd, r)
			return nil
		},
	}
}

func newPurgeCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "purge",
		Short: "Remove mom's hooks, MCP registration, and ALL stored data",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				return fmt.Errorf("purge: refusing to delete mom's data without --yes (this removes the database, journal, and recovery files permanently)")
			}
			if _, err := runUninstall(); err != nil {
				return fmt.Errorf("purge: %w", err)
			}
			if err := runPurgeData(); err != nil {
				return fmt.Errorf("purge: %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Mom purged: hooks, MCP registration, and all stored data removed.")
			return nil
		},
	}
	c.Flags().BoolVar(&yes, "yes", false, "confirm permanent deletion of mom's stored data")
	return c
}

// runUninstall removes mom's hook/MCP entries from every agent config file
// install.go may have written to. A config file or directory that doesn't
// exist is not an error — there is simply nothing to remove for that
// agent, matching install's own presence-based detection.
func runUninstall() (uninstallReport, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return uninstallReport{}, fmt.Errorf("uninstall: resolve home directory: %w", err)
	}

	momBin, err := os.Executable()
	if err != nil {
		return uninstallReport{}, fmt.Errorf("uninstall: resolve mom executable path: %w", err)
	}

	var r uninstallReport

	claudeDir := filepath.Join(home, ".claude")
	if dirExists(claudeDir) {
		removed, err := uninstallClaudeHooks(claudeDir, momBin)
		if err != nil {
			return r, fmt.Errorf("uninstall: remove Claude hooks: %w", err)
		}
		r.claudeHooks = removed

		removed, err = uninstallClaudeMCP(home, momBin)
		if err != nil {
			return r, fmt.Errorf("uninstall: remove Claude MCP: %w", err)
		}
		r.claudeMCP = removed
	}

	codexDir := filepath.Join(home, ".codex")
	if dirExists(codexDir) {
		hooksRemoved, mcpRemoved, err := uninstallCodexConfig(codexDir, momBin)
		if err != nil {
			return r, fmt.Errorf("uninstall: remove Codex hooks and MCP: %w", err)
		}
		r.codexHooks = hooksRemoved
		r.codexMCP = mcpRemoved
	}

	// Only mom-managed skill files are removed; user-owned files at the same
	// paths are reported as a conflict and left alone.
	r.skills = uninstallSkillFunc()

	return r, nil
}

// runPurgeData stops any running daemon (so it releases its handle on the
// database and socket) and deletes mom's entire data and cache
// directories. This is the only code path in either command that touches
// durable memory, and it only runs when the caller has already confirmed
// --yes.
func runPurgeData() error {
	paths, err := config.NewPaths()
	if err != nil {
		return fmt.Errorf("resolve mom paths: %w", err)
	}

	if err := daemon.StopDaemon(paths.PIDPath); err != nil {
		return fmt.Errorf("stop daemon: %w", err)
	}

	if err := os.RemoveAll(paths.DataDir); err != nil {
		return fmt.Errorf("remove %s: %w", paths.DataDir, err)
	}
	if err := os.RemoveAll(paths.CacheDir); err != nil {
		return fmt.Errorf("remove %s: %w", paths.CacheDir, err)
	}
	return nil
}

func printUninstallReport(cmd *cobra.Command, r uninstallReport) {
	out := cmd.OutOrStdout()
	fmt.Fprintln(out, "Mom uninstalled: hooks and MCP registration removed. Durable memory is untouched.")
	fmt.Fprintln(out)
	printRemoved(out, "Claude hooks", r.claudeHooks)
	printRemoved(out, "Codex hooks", r.codexHooks)
	printRemoved(out, "Mom MCP", r.claudeMCP || r.codexMCP)
	printSkillRemoval(out, r.skills)
}

func printRemoved(out io.Writer, label string, removed bool) {
	if removed {
		fmt.Fprintf(out, "%-13s ✓ removed\n", label)
	} else {
		fmt.Fprintf(out, "%-13s - (not found)\n", label)
	}
}

// uninstallClaudeHooks removes mom's own command entries from
// ~/.claude/settings.json's "hooks" key, leaving any other hooks a user
// configured by hand untouched. It reports whether anything was actually
// removed.
func uninstallClaudeHooks(claudeDir, momBin string) (bool, error) {
	settingsPath := filepath.Join(claudeDir, "settings.json")

	raw, err := readJSONObject(settingsPath)
	if err != nil {
		return false, err
	}

	hooksRaw, _ := raw["hooks"].(map[string]interface{})
	if hooksRaw == nil {
		return false, nil
	}

	removed := false
	for _, ev := range claudeHookEvents {
		args := []string{"hook", "claude", ev.sub}
		groups, _ := hooksRaw[ev.event].([]interface{})
		if len(groups) == 0 {
			continue
		}
		filtered, changed := filterClaudeGroups(groups, momBin, args)
		if !changed {
			continue
		}
		removed = true
		if len(filtered) == 0 {
			delete(hooksRaw, ev.event)
		} else {
			hooksRaw[ev.event] = filtered
		}
	}
	if !removed {
		return false, nil
	}

	if len(hooksRaw) == 0 {
		delete(raw, "hooks")
	} else {
		raw["hooks"] = hooksRaw
	}
	return true, writeJSONObject(settingsPath, raw)
}

// uninstallClaudeMCP removes mom's entry from ~/.claude.json's
// "mcpServers" key, but only if it still points at momBin — a user who
// repurposed the "mom" key for something else keeps their own config.
func uninstallClaudeMCP(home, momBin string) (bool, error) {
	claudeJSONPath := filepath.Join(home, ".claude.json")

	raw, err := readJSONObject(claudeJSONPath)
	if err != nil {
		return false, err
	}

	servers, _ := raw["mcpServers"].(map[string]interface{})
	if servers == nil {
		return false, nil
	}
	entry, ok := servers["mom"].(map[string]interface{})
	if !ok || !commandEntryMatches(entry, momBin, []string{"mcp"}) {
		return false, nil
	}

	delete(servers, "mom")
	if len(servers) == 0 {
		delete(raw, "mcpServers")
	} else {
		raw["mcpServers"] = servers
	}
	return true, writeJSONObject(claudeJSONPath, raw)
}

// uninstallCodexConfig removes mom's hook entries and MCP server
// registration from ~/.codex/config.toml, preserving any other content.
func uninstallCodexConfig(codexDir, momBin string) (hooksRemoved, mcpRemoved bool, err error) {
	configPath := filepath.Join(codexDir, "config.toml")

	raw := map[string]interface{}{}
	data, readErr := os.ReadFile(configPath)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("read %s: %w", configPath, readErr)
	}
	if err := toml.Unmarshal(data, &raw); err != nil {
		return false, false, fmt.Errorf("parse %s: %w", configPath, err)
	}

	changed := false

	hooksRaw, _ := raw["hooks"].(map[string]interface{})
	if hooksRaw != nil {
		for _, ev := range codexHookEvents {
			args := []string{"hook", "codex", ev.sub}
			wantCommand := codexCommandString(momBin, args)
			groups := asInterfaceSlice(hooksRaw[ev.event])
			if len(groups) == 0 {
				continue
			}
			filtered, groupsChanged := filterCodexGroups(groups, wantCommand)
			if !groupsChanged {
				continue
			}
			changed = true
			hooksRemoved = true
			if len(filtered) == 0 {
				delete(hooksRaw, ev.event)
			} else {
				hooksRaw[ev.event] = filtered
			}
		}
		if len(hooksRaw) == 0 {
			delete(raw, "hooks")
		} else {
			raw["hooks"] = hooksRaw
		}
	}

	servers, _ := raw["mcp_servers"].(map[string]interface{})
	if servers != nil {
		if entry, ok := servers["mom"].(map[string]interface{}); ok && commandEntryMatches(entry, momBin, []string{"mcp"}) {
			delete(servers, "mom")
			changed = true
			mcpRemoved = true
			if len(servers) == 0 {
				delete(raw, "mcp_servers")
			} else {
				raw["mcp_servers"] = servers
			}
		}
	}

	if !changed {
		return false, false, nil
	}

	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(raw); err != nil {
		return false, false, fmt.Errorf("encode %s: %w", configPath, err)
	}
	return hooksRemoved, mcpRemoved, writeFileAtomic(configPath, buf.Bytes())
}

// filterClaudeGroups returns groups with momBin+args removed from each
// group's "hooks" array, dropping any group left with no entries at all.
// changed reports whether anything was actually removed.
func filterClaudeGroups(groups []interface{}, command string, args []string) (out []interface{}, changed bool) {
	for _, g := range groups {
		group, ok := g.(map[string]interface{})
		if !ok {
			out = append(out, g)
			continue
		}
		entries, _ := group["hooks"].([]interface{})
		filtered := filterEntries(entries, command, args)
		if len(filtered) == len(entries) {
			out = append(out, g)
			continue
		}
		changed = true
		if len(filtered) == 0 {
			continue // drop the whole group: it had nothing but mom's entry
		}
		newGroup := map[string]interface{}{}
		for k, v := range group {
			newGroup[k] = v
		}
		newGroup["hooks"] = filtered
		out = append(out, newGroup)
	}
	return out, changed
}

// filterCodexGroups is filterClaudeGroups' Codex equivalent: groups is
// Codex's per-event array of matcher-group tables, and a match is by the
// single combined "command" string rather than separate command+args
// fields.
func filterCodexGroups(groups []interface{}, wantCommand string) (out []interface{}, changed bool) {
	for _, g := range groups {
		group, ok := g.(map[string]interface{})
		if !ok {
			out = append(out, g)
			continue
		}
		entries := asInterfaceSlice(group["hooks"])
		filtered := codexFilterEntries(entries, wantCommand)
		if len(filtered) == len(entries) {
			out = append(out, g)
			continue
		}
		changed = true
		if len(filtered) == 0 {
			continue // drop the whole group: it had nothing but mom's entry
		}
		newGroup := map[string]interface{}{}
		for k, v := range group {
			newGroup[k] = v
		}
		newGroup["hooks"] = filtered
		out = append(out, newGroup)
	}
	return out, changed
}

func codexFilterEntries(entries []interface{}, wantCommand string) []interface{} {
	out := make([]interface{}, 0, len(entries))
	for _, e := range entries {
		entry, ok := e.(map[string]interface{})
		if ok && codexEntryMatches(entry, wantCommand) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// filterEntries returns entries with any exact command+args match removed.
func filterEntries(entries []interface{}, command string, args []string) []interface{} {
	out := make([]interface{}, 0, len(entries))
	for _, e := range entries {
		entry, ok := e.(map[string]interface{})
		if ok && commandEntryMatches(entry, command, args) {
			continue
		}
		out = append(out, e)
	}
	return out
}
