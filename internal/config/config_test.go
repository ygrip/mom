package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultConfig_GCIntervalHours(t *testing.T) {
	got := DefaultConfig().Daemon.GCIntervalHours
	if got != 24 {
		t.Errorf("DefaultConfig().Daemon.GCIntervalHours = %d, want 24", got)
	}
}

func TestLoad_MissingFileReturnsDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	want := DefaultConfig()
	if *cfg != want {
		t.Errorf("Load() = %+v, want defaults %+v", *cfg, want)
	}
}

func TestLoad_PartialFileOverridesOnlySpecifiedFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	contents := `
[context]
max_memories = 7

[daemon]
autostart = false
`
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	want := DefaultConfig()
	want.Context.MaxMemories = 7
	want.Daemon.Autostart = false

	if *cfg != want {
		t.Errorf("Load() = %+v, want %+v", *cfg, want)
	}
}

func TestLoad_MalformedFileReturnsClearError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("this is not [valid toml"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(path)
	if err == nil {
		t.Fatalf("Load() error = nil, want error for malformed TOML")
	}
	if cfg != nil {
		t.Errorf("Load() cfg = %+v, want nil on error", cfg)
	}
}
