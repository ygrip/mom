package recovery

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mom/internal/db"
)

func TestImport_OversizedFileDoesNotBlockLaterFiles(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer sqlDB.Close()
	if err := db.Migrate(sqlDB, dbPath); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	oversized := filepath.Join(dir, "1-oversized.jsonl")
	if err := os.WriteFile(oversized, []byte(strings.Repeat("x", 2*1024*1024)), 0o600); err != nil {
		t.Fatalf("seed oversized file: %v", err)
	}
	if err := WriteEvent(dir, RecoveryEvent{Type: "session_start", Session: "s1"}); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	imported, err := Import(context.Background(), sqlDB, dir)

	if imported != 1 || err == nil {
		t.Errorf("Import = %d, %v; want 1 imported and the oversized file reported", imported, err)
	}
	if _, err := os.Stat(oversized + ".bad"); err != nil {
		t.Errorf("oversized file was not quarantined: %v", err)
	}
}
