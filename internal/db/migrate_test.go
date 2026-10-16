package db

import (
	"database/sql"
	"path/filepath"
	"testing"
	"testing/fstest"
)

// openTestDB opens a fresh sqlite file under a t.TempDir() via the real
// Open, returning both the *sql.DB and the backing file path (needed by
// Migrate for its backup-before-destructive step).
func openTestDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	return sqlDB, path
}

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var got string
	err := db.QueryRow(
		"SELECT name FROM sqlite_master WHERE type='table' AND name=?", name,
	).Scan(&got)
	if err == sql.ErrNoRows {
		return false
	}
	if err != nil {
		t.Fatalf("check table %q exists: %v", name, err)
	}
	return got == name
}

func TestMigrate_FreshDBMigratesToHead(t *testing.T) {
	sqlDB, path := openTestDB(t)

	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if !tableExists(t, sqlDB, "schema_migrations") {
		t.Fatal("schema_migrations table was not created")
	}
	if !tableExists(t, sqlDB, "schema_meta") {
		t.Fatal("schema_meta table was not created by migration 0001_init")
	}

	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}

	var count int
	if err := sqlDB.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatalf("count schema_migrations rows: %v", err)
	}
	if count != len(migrations) {
		t.Fatalf("schema_migrations has %d rows, want %d (one per embedded migration)", count, len(migrations))
	}

	for _, m := range migrations {
		var version int
		if err := sqlDB.QueryRow(
			"SELECT version FROM schema_migrations WHERE version = ?", m.Version,
		).Scan(&version); err != nil {
			t.Errorf("migration version %d not recorded in schema_migrations: %v", m.Version, err)
		}
	}
}

func TestMigrate_RerunIsNoop(t *testing.T) {
	sqlDB, path := openTestDB(t)

	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}

	var before int
	if err := sqlDB.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&before); err != nil {
		t.Fatalf("count schema_migrations rows: %v", err)
	}

	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("second Migrate (should be a no-op): %v", err)
	}

	var after int
	if err := sqlDB.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&after); err != nil {
		t.Fatalf("count schema_migrations rows after rerun: %v", err)
	}
	if after != before {
		t.Fatalf("schema_migrations row count changed on rerun: before=%d after=%d (want no duplicate rows)", before, after)
	}
}

func TestApplyMigrations_FailedMigrationRollsBack(t *testing.T) {
	sqlDB, path := openTestDB(t)

	good := migration{Version: 1, Name: "init", SQL: "CREATE TABLE schema_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)"}
	bad := migration{Version: 2, Name: "broken", SQL: "THIS IS NOT VALID SQL;"}
	migrations := []migration{good, bad}

	err := applyMigrations(sqlDB, path, migrations)
	if err == nil {
		t.Fatal("applyMigrations with a broken migration should have returned an error")
	}

	// The good migration (version 1) must have committed...
	var version int
	if scanErr := sqlDB.QueryRow("SELECT version FROM schema_migrations WHERE version = 1").Scan(&version); scanErr != nil {
		t.Fatalf("expected version 1 to be recorded as applied: %v", scanErr)
	}
	// ...but the broken one (version 2) must not have been recorded, and its
	// transaction must have left no partial side effects.
	noRowErr := sqlDB.QueryRow("SELECT version FROM schema_migrations WHERE version = 2").Scan(&version)
	if noRowErr != sql.ErrNoRows {
		t.Fatalf("version 2 should not be recorded after rollback, got err=%v", noRowErr)
	}

	var maxVersion int
	if err := sqlDB.QueryRow("SELECT MAX(version) FROM schema_migrations").Scan(&maxVersion); err != nil {
		t.Fatalf("query max applied version: %v", err)
	}
	if maxVersion != 1 {
		t.Fatalf("schema version left at %d, want 1 (last successfully applied)", maxVersion)
	}

	// Re-running with only the good migration set must remain a clean no-op.
	if err := applyMigrations(sqlDB, path, []migration{good}); err != nil {
		t.Fatalf("re-running with the fixed migration set should succeed: %v", err)
	}
}

func TestApplyMigrations_DestructiveMigrationBacksUpFirst(t *testing.T) {
	sqlDB, path := openTestDB(t)

	seed := migration{Version: 1, Name: "seed", SQL: "CREATE TABLE widgets (id INTEGER PRIMARY KEY, name TEXT)"}
	if err := applyMigrations(sqlDB, path, []migration{seed}); err != nil {
		t.Fatalf("seed migration: %v", err)
	}

	destructive := migration{Version: 2, Name: "drop_widgets", SQL: "DROP TABLE widgets"}
	if err := applyMigrations(sqlDB, path, []migration{seed, destructive}); err != nil {
		t.Fatalf("destructive migration: %v", err)
	}

	matches, err := filepath.Glob(path + ".backup-*")
	if err != nil {
		t.Fatalf("glob for backup files: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("got %d backup files matching %q, want exactly 1: %v", len(matches), path+".backup-*", matches)
	}

	if tableExists(t, sqlDB, "widgets") {
		t.Fatal("widgets table should have been dropped by the destructive migration")
	}
}

func TestApplyMigrations_DestructiveWithoutPathFails(t *testing.T) {
	sqlDB, _ := openTestDB(t)

	destructive := migration{Version: 1, Name: "drop_nothing", SQL: "DROP TABLE IF EXISTS nonexistent"}
	if err := applyMigrations(sqlDB, "", []migration{destructive}); err == nil {
		t.Fatal("expected an error when a destructive migration runs without a known db file path to back up")
	}

	var count int
	if err := sqlDB.QueryRow("SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatalf("count schema_migrations rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("schema_migrations should have no rows after the aborted destructive migration, got %d", count)
	}
}

func TestParseMigrationsFS_RejectsBadFilenames(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/not-a-migration.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
	}
	if _, err := parseMigrationsFS(fsys, "migrations"); err == nil {
		t.Fatal("expected an error for a migration file that doesn't match NNNN_description.sql")
	}
}

func TestParseMigrationsFS_RejectsDuplicateVersions(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/0001_a.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
		"migrations/0001_b.sql": &fstest.MapFile{Data: []byte("SELECT 1;")},
	}
	if _, err := parseMigrationsFS(fsys, "migrations"); err == nil {
		t.Fatal("expected an error for duplicate migration versions")
	}
}

func TestLoadMigrations_EmbeddedSetIsWellFormed(t *testing.T) {
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	if len(migrations) == 0 {
		t.Fatal("expected at least one embedded migration")
	}
	if migrations[0].Version != 1 {
		t.Fatalf("first migration version = %d, want 1", migrations[0].Version)
	}
}
