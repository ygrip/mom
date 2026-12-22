package main

// hookentries.go recognizes mom's own hook entries in agent config files,
// including entries written by a mom binary at a different path. Without
// this, installing from a second location leaves the old entries in place and
// every hook fires twice, injecting the same context twice.

import (
	"path/filepath"
	"strings"
)

// entryMatcher reports whether one hook entry should be removed.
type entryMatcher func(entry map[string]interface{}) bool

// isMomExecutable reports whether command is momBin or any other mom binary.
func isMomExecutable(command, momBin string) bool {
	if command == momBin {
		return true
	}
	name := filepath.Base(command)
	return name == "mom" || name == "mom.exe"
}

// claudeEntryIsMom matches a Claude hook entry that runs any mom binary with args.
func claudeEntryIsMom(momBin string, args []string) entryMatcher {
	return func(entry map[string]interface{}) bool {
		command, _ := entry["command"].(string)
		return isMomExecutable(command, momBin) && commandEntryMatches(entry, command, args)
	}
}

// claudeEntryIsStaleMom matches mom entries that point at a binary other than momBin.
func claudeEntryIsStaleMom(momBin string, args []string) entryMatcher {
	isMom := claudeEntryIsMom(momBin, args)
	return func(entry map[string]interface{}) bool {
		return isMom(entry) && entry["command"] != momBin
	}
}

// codexEntryIsMom matches a Codex hook entry that runs any mom binary with args.
func codexEntryIsMom(momBin string, args []string) entryMatcher {
	quotedArgs := make([]string, 0, len(args))
	for _, arg := range args {
		quotedArgs = append(quotedArgs, shellQuote(arg))
	}
	suffix := " " + strings.Join(quotedArgs, " ")

	return func(entry map[string]interface{}) bool {
		command, _ := entry["command"].(string)
		quotedBin, found := strings.CutSuffix(command, suffix)
		if !found {
			return false
		}
		return isMomExecutable(shellUnquote(quotedBin), momBin)
	}
}

// codexEntryIsStaleMom matches mom entries that point at a binary other than momBin.
func codexEntryIsStaleMom(momBin string, args []string) entryMatcher {
	isMom := codexEntryIsMom(momBin, args)
	wantCommand := codexCommandString(momBin, args)
	return func(entry map[string]interface{}) bool {
		return isMom(entry) && entry["command"] != wantCommand
	}
}

// shellUnquote reverses shellQuote.
func shellUnquote(s string) string {
	s = strings.TrimPrefix(s, "'")
	s = strings.TrimSuffix(s, "'")
	return strings.ReplaceAll(s, `'\''`, "'")
}

// filterGroups returns groups with every matching entry removed from each
// group's "hooks" array, dropping any group left with no entries. changed
// reports whether anything was removed.
func filterGroups(groups []interface{}, matches entryMatcher) (out []interface{}, changed bool) {
	for _, g := range groups {
		group, ok := g.(map[string]interface{})
		if !ok {
			out = append(out, g)
			continue
		}
		entries := asInterfaceSlice(group["hooks"])
		filtered := filterEntries(entries, matches)
		if len(filtered) == len(entries) {
			out = append(out, g)
			continue
		}
		changed = true
		if len(filtered) == 0 {
			continue // the group held nothing but mom's entry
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

// filterEntries returns entries with every matching one removed.
func filterEntries(entries []interface{}, matches entryMatcher) []interface{} {
	out := make([]interface{}, 0, len(entries))
	for _, e := range entries {
		entry, ok := e.(map[string]interface{})
		if ok && matches(entry) {
			continue
		}
		out = append(out, e)
	}
	return out
}
