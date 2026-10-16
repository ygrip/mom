package db

import (
	"database/sql"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// migrationsDir is the embedded directory of ordered SQL migration files,
// named "NNNN_description.sql" (e.g. "0001_init.sql"). Embedding them keeps
// mom a single self-contained binary with no external file dependency at
// runtime — see MOM_IMPLEMENTATION_PLAN_v2.md §29 and §42.
//
//go:embed migrations/*.sql
var migrationsDir embed.FS

// migration is a single parsed, ordered SQL migration.
type migration struct {
	Version int
	Name    string
	SQL     string
}

// migrationFilePattern matches embedded migration filenames like
// "0001_init.sql", capturing the numeric version and description.
var migrationFilePattern = regexp.MustCompile(`^(\d+)_(.+)\.sql$`)

// destructivePattern is a simple heuristic for flagging migrations that can
// lose data, so a backup can be taken before they run. It is intentionally
// coarse (text matching, not SQL parsing) — see backupBeforeDestructive.
var destructivePattern = regexp.MustCompile(`(?i)\bDROP\s+|\bALTER\s+TABLE\b`)

// loadMigrations reads and parses every embedded migration file, returning
// them sorted by version. It is a package variable rather than a plain
// function so tests can substitute a different, deliberately broken
// migration set to exercise the rollback path without touching the real
// embedded files on disk.
var loadMigrations = func() ([]migration, error) {
	return parseMigrationsFS(migrationsDir, "migrations")
}

// parseMigrationsFS reads every "*.sql" file directly under dir in fsys and
// parses it into a migration, sorted by ascending version.
func parseMigrationsFS(fsys fs.FS, dir string) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read migrations dir %q: %w", dir, err)
	}

	migrations := make([]migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		match := migrationFilePattern.FindStringSubmatch(name)
		if match == nil {
			return nil, fmt.Errorf("migration file %q does not match the required NNNN_description.sql naming", name)
		}

		version, err := strconv.Atoi(match[1])
		if err != nil {
			return nil, fmt.Errorf("migration file %q: invalid version: %w", name, err)
		}

		contents, err := fs.ReadFile(fsys, dir+"/"+name)
		if err != nil {
			return nil, fmt.Errorf("read migration file %q: %w", name, err)
		}

		migrations = append(migrations, migration{
			Version: version,
			Name:    match[2],
			SQL:     string(contents),
		})
	}

	sort.Slice(migrations, func(i, j int) bool { return migrations[i].Version < migrations[j].Version })

	for i := 1; i < len(migrations); i++ {
		if migrations[i].Version == migrations[i-1].Version {
			return nil, fmt.Errorf("duplicate migration version %d (%q and %q)",
				migrations[i].Version, migrations[i-1].Name, migrations[i].Name)
		}
	}

	return migrations, nil
}

// Migrate brings db up to the latest embedded schema version. It creates
// the schema_migrations bookkeeping table if missing, then applies every
// migration not yet recorded there, in ascending version order, each inside
// its own transaction. If a migration fails, that transaction is rolled
// back and Migrate returns an error immediately — schema_migrations is left
// at the last successfully applied version, and no later migrations are
// attempted. Running Migrate again on an already up-to-date database is a
// no-op.
//
// dbPath is the on-disk path backing db (as passed to Open); it is used
// only to make a backup copy before applying a migration that looks
// destructive (see backupBeforeDestructive). Pass "" if db is not backed by
// a real file — destructive migrations will then fail fast rather than run
// unbacked.
func Migrate(db *sql.DB, dbPath string) error {
	migrations, err := loadMigrations()
	if err != nil {
		return err
	}
	return applyMigrations(db, dbPath, migrations)
}

// applyMigrations is the testable core of Migrate: it takes an already
// parsed, ordered migration set instead of reading the embedded files,
// so tests can inject a deliberately broken migration.
func applyMigrations(db *sql.DB, dbPath string, migrations []migration) error {
	if err := ensureSchemaMigrationsTable(db); err != nil {
		return err
	}

	applied, err := appliedVersions(db)
	if err != nil {
		return err
	}

	for _, m := range migrations {
		if applied[m.Version] {
			continue
		}

		if destructivePattern.MatchString(m.SQL) {
			if err := backupBeforeDestructive(db, dbPath, m); err != nil {
				return fmt.Errorf("migration %04d_%s looks destructive: %w", m.Version, m.Name, err)
			}
		}

		if err := applyOne(db, m); err != nil {
			return fmt.Errorf("apply migration %04d_%s: %w", m.Version, m.Name, err)
		}
	}

	return nil
}

// ensureSchemaMigrationsTable creates the migration bookkeeping table if it
// does not already exist. It is a log of every applied migration (not a
// single current-version row), which is the more standard and auditable
// choice: it records when each migration ran and makes partial-apply state
// impossible to misread.
func ensureSchemaMigrationsTable(db *sql.DB) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INTEGER PRIMARY KEY,
			applied_at TIMESTAMP NOT NULL
		)
	`)
	if err != nil {
		return fmt.Errorf("create schema_migrations table: %w", err)
	}
	return nil
}

// appliedVersions returns the set of migration versions already recorded
// in schema_migrations.
func appliedVersions(db *sql.DB) (map[int]bool, error) {
	rows, err := db.Query("SELECT version FROM schema_migrations")
	if err != nil {
		return nil, fmt.Errorf("query schema_migrations: %w", err)
	}
	defer rows.Close()

	applied := make(map[int]bool)
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			return nil, fmt.Errorf("scan schema_migrations row: %w", err)
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read schema_migrations rows: %w", err)
	}

	return applied, nil
}

// applyOne runs a single migration's SQL and records it as applied, both
// inside one transaction, so a failure at either step leaves the database
// exactly as it was before the migration started.
func applyOne(db *sql.DB, m migration) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}

	if _, err := tx.Exec(m.SQL); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("execute migration sql: %w", err)
	}

	if _, err := tx.Exec(
		"INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)",
		m.Version, time.Now().UTC(),
	); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("record migration as applied: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration: %w", err)
	}

	return nil
}

// backupBeforeDestructive copies the database file at dbPath to a sibling
// "<dbPath>.backup-<version>-<unix-nano-timestamp>" file before a migration
// that looks destructive (matches destructivePattern, e.g. contains DROP or
// ALTER TABLE) is applied.
//
// Destructiveness detection here is a deliberately simple text heuristic,
// not SQL parsing — good enough to catch the schema changes mom's own
// migrations will contain, without the complexity of a real SQL analyzer.
func backupBeforeDestructive(db *sql.DB, dbPath string, m migration) error {
	if dbPath == "" {
		return fmt.Errorf("no database file path available to back up before a destructive migration")
	}

	// Ensure everything in the WAL has been merged into the main database
	// file before copying it, otherwise the backup could miss committed
	// data that only exists in the WAL/SHM files at this point.
	if _, err := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return fmt.Errorf("checkpoint WAL before backup: %w", err)
	}

	backupPath := fmt.Sprintf("%s.backup-%04d-%d", dbPath, m.Version, time.Now().UnixNano())
	if err := copyFile(dbPath, backupPath); err != nil {
		return fmt.Errorf("back up database to %q: %w", backupPath, err)
	}

	return nil
}

// copyFile copies src to dst, creating dst (or truncating it if present)
// with owner-only permissions, matching the restrictive permissions mom
// uses for its other data files.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}

	return out.Close()
}
