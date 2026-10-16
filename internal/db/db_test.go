package db

import (
	"path/filepath"
	"testing"
)

func TestOpen_WALMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mom.db")

	sqlDB, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q) returned error: %v", path, err)
	}
	defer sqlDB.Close()

	var mode string
	if err := sqlDB.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if mode != "wal" {
		t.Errorf("journal_mode = %q, want %q", mode, "wal")
	}
}

func TestOpen_FTS5Probe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mom.db")

	sqlDB, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q) returned error: %v", path, err)
	}
	defer sqlDB.Close()

	// Open already ran the FTS5 probe internally and would have returned
	// an error if unavailable. Confirm FTS5 is independently usable too.
	if _, err := sqlDB.Exec("CREATE VIRTUAL TABLE fts5_probe_check USING fts5(x)"); err != nil {
		t.Errorf("FTS5 should be available but virtual table creation failed: %v", err)
	}
}

func TestOpen_BadPath(t *testing.T) {
	// A path inside a nonexistent directory cannot be created and should
	// surface as an error, not a panic.
	path := filepath.Join(t.TempDir(), "does", "not", "exist", "mom.db")

	sqlDB, err := Open(path)
	if err == nil {
		sqlDB.Close()
		t.Fatalf("Open(%q) succeeded, want error for unwritable path", path)
	}
}
