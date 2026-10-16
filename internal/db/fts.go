// fts.go provides a full-rebuild path for the memories_fts virtual table
// created by internal/db/migrations/0003_memories_fts.sql (mom-bbw.8).
//
// The migration's triggers keep memories_fts in sync incrementally on every
// insert/update/delete of memories or memory_tags. RebuildFTS instead
// recomputes the whole index from scratch from the base tables, for cases
// where the index is suspected to have drifted (e.g. it was populated by a
// different code path, or the triggers were bypassed).
package db

import (
	"database/sql"
	"fmt"
)

// RebuildFTS truncates memories_fts and repopulates it from a full scan of
// memories, joined with a GROUP_CONCAT aggregate of each memory's tags from
// memory_tags — the same computation the migration's triggers perform
// incrementally. A correct incremental sync and a fresh RebuildFTS therefore
// always produce identical memories_fts contents.
//
// The truncate and repopulate happen in a single transaction, so a failure
// partway through leaves the existing index untouched rather than partially
// rebuilt.
func RebuildFTS(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("rebuild FTS: begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM memories_fts`); err != nil {
		return fmt.Errorf("rebuild FTS: truncate memories_fts: %w", err)
	}

	if _, err := tx.Exec(`
		INSERT INTO memories_fts (id, title, summary, body, tags)
		SELECT
			m.id, m.title, m.summary, m.body,
			COALESCE((SELECT GROUP_CONCAT(tag, ' ') FROM memory_tags WHERE memory_id = m.id), '')
		FROM memories m
	`); err != nil {
		return fmt.Errorf("rebuild FTS: repopulate memories_fts: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("rebuild FTS: commit: %w", err)
	}
	return nil
}
