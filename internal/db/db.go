package db

import (
	"database/sql"
	"fmt"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

// busyTimeoutMS is how long SQLite waits on a locked database before
// returning SQLITE_BUSY, giving concurrent readers/writers (e.g. the mom
// daemon and CLI hooks) a chance to serialize instead of failing outright.
const busyTimeoutMS = 5000

// Open opens the SQLite database at path, creating the file if it does not
// already exist (the parent directory is assumed to exist — see
// internal/config for path resolution and directory creation). It enables
// WAL journaling, a busy timeout, and foreign key enforcement, and probes
// for FTS5 support, since mom's retrieval engine depends on it entirely.
//
// It does not create any application schema; that is left to the
// migration framework.
func Open(path string) (*sql.DB, error) {
	sqlDB, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite database %q: %w", path, err)
	}

	// modernc.org/sqlite driver connections are not safe for concurrent
	// use in the way multiple pooled *connections* to the same WAL file
	// would require extra care; a single connection keeps pragma state
	// (like foreign_keys) consistent across all queries.
	sqlDB.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode=WAL",
		fmt.Sprintf("PRAGMA busy_timeout=%d", busyTimeoutMS),
		"PRAGMA foreign_keys=ON",
	}
	for _, p := range pragmas {
		if _, err := sqlDB.Exec(p); err != nil {
			sqlDB.Close()
			return nil, fmt.Errorf("open sqlite database %q: set pragma %q: %w", path, p, err)
		}
	}

	if err := probeFTS5(sqlDB); err != nil {
		sqlDB.Close()
		return nil, err
	}

	return sqlDB, nil
}

// probeFTS5 verifies the SQLite build backing db has FTS5 support, since
// mom's memory retrieval is built entirely on FTS5 full-text search. It
// creates and immediately drops a scratch virtual table rather than trusting
// pragma_compile_options, since that's what actually exercises the module.
func probeFTS5(sqlDB *sql.DB) error {
	// temp. keeps the probe private to this connection: no write to the
	// database file, and no race with another process opening it.
	const probeTable = "temp._mom_fts5_probe"

	if _, err := sqlDB.Exec(fmt.Sprintf(
		"CREATE VIRTUAL TABLE IF NOT EXISTS %s USING fts5(x)", probeTable,
	)); err != nil {
		return fmt.Errorf(
			"FTS5 is not available in this SQLite build; mom's memory retrieval requires FTS5 — "+
				"rebuild/reinstall mom with a SQLite driver that includes FTS5 support: %w", err,
		)
	}

	if _, err := sqlDB.Exec(fmt.Sprintf("DROP TABLE %s", probeTable)); err != nil {
		return fmt.Errorf("drop FTS5 probe table: %w", err)
	}

	return nil
}
