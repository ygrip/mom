package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallReplacesEntriesFromAnotherMomPath(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		install func(dir, momBin string) error
	}{
		{name: "claude", file: "settings.json", install: installClaudeHooks},
		{name: "codex", file: "config.toml", install: installCodexConfig},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := test.install(dir, "/old/location/mom"); err != nil {
				t.Fatalf("first install: %v", err)
			}
			if err := test.install(dir, "/new/location/mom"); err != nil {
				t.Fatalf("second install: %v", err)
			}

			data, err := os.ReadFile(filepath.Join(dir, test.file))
			if err != nil {
				t.Fatalf("read config: %v", err)
			}
			if strings.Contains(string(data), "/old/location/mom") {
				t.Errorf("stale mom entries remain:\n%s", data)
			}
			if !strings.Contains(string(data), "/new/location/mom") {
				t.Errorf("new mom entries missing:\n%s", data)
			}
		})
	}
}

func TestInstallKeepsHooksOfOtherPrograms(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	existing := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/usr/bin/other","args":["hook","claude","stop"]}]}]}}`
	if err := os.WriteFile(path, []byte(existing), 0o600); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	if err := installClaudeHooks(dir, "/new/location/mom"); err != nil {
		t.Fatalf("install: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if !strings.Contains(string(data), "/usr/bin/other") {
		t.Errorf("unrelated hook was removed:\n%s", data)
	}
}
