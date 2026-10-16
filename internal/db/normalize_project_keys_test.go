// normalize_project_keys_test.go covers migration 0016, which repairs
// memories stored under a bare project key. The migration is a data fix
// rather than a schema change, so the assertions are about which rows it
// does and does not touch.
//
// The behavior matters because a bare key is not merely untidy: retrieval
// matches scope with KeyMatches(memory.project_id, request.project_id) =
// "candidate == query || HasSuffix(candidate, \"/\"+query)", so a memory
// stored as "punakawan" never matches a request for
// "github.com/acme/punakawan", scores scoreNoMatch, and is hard-excluded
// from every result.
package db

import (
	"database/sql"
	"testing"
)

// seedMemoryRow inserts a minimal valid memories row with the given id and
// scope, bypassing internal/memory so a deliberately malformed (legacy)
// project_id can be written — Store.Create would reject it today.
func seedMemoryRow(t *testing.T, sqlDB *sql.DB, id, projectID string, organization sql.NullString) {
	t.Helper()
	_, err := sqlDB.Exec(`
		INSERT INTO memories (id, type, status, project_id, organization, title, summary, created_at, updated_at)
		VALUES (?, 'decision', 'active', ?, ?, ?, ?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		id, projectID, organization, "title "+id, "summary "+id)
	if err != nil {
		t.Fatalf("seed memory %s: %v", id, err)
	}
}

func projectScope(t *testing.T, sqlDB *sql.DB, id string) (projectID string, organization sql.NullString) {
	t.Helper()
	err := sqlDB.QueryRow(`SELECT project_id, organization FROM memories WHERE id = ?`, id).
		Scan(&projectID, &organization)
	if err != nil {
		t.Fatalf("read scope for %s: %v", id, err)
	}
	return projectID, organization
}

// applyNormalizeProjectKeys runs migration 0016's SQL against an
// already-migrated database. Migrate runs every migration at once on a
// fresh database, so there is no point at which legacy rows could be
// seeded mid-sequence; replaying just this migration's statements over
// seeded rows tests exactly the behavior that matters.
func applyNormalizeProjectKeys(t *testing.T, sqlDB *sql.DB) {
	t.Helper()

	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	for _, m := range migrations {
		if m.Version != 16 {
			continue
		}
		if _, err := sqlDB.Exec(m.SQL); err != nil {
			t.Fatalf("apply migration %d (%s): %v", m.Version, m.Name, err)
		}
		return
	}
	t.Fatal("migration 16 (normalize_legacy_project_keys) not found among embedded migrations")
}

// TestNormalizeProjectKeys_RewritesUnambiguousBareKey is the core repair:
// a bare key with exactly one normalized counterpart in the database is
// merged onto it, and organization is derived from the full key.
func TestNormalizeProjectKeys_RewritesUnambiguousBareKey(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	const full = "github.com/acme/punakawan"
	seedMemoryRow(t, sqlDB, "D001", full, sql.NullString{String: "acme", Valid: true})
	seedMemoryRow(t, sqlDB, "D002", "punakawan", sql.NullString{})

	applyNormalizeProjectKeys(t, sqlDB)

	gotProject, gotOrg := projectScope(t, sqlDB, "D002")
	if gotProject != full {
		t.Errorf("bare-key memory project_id = %q, want %q", gotProject, full)
	}
	if !gotOrg.Valid || gotOrg.String != "acme" {
		t.Errorf("bare-key memory organization = %+v, want \"acme\" derived from the full key", gotOrg)
	}
}

// TestNormalizeProjectKeys_LeavesAmbiguousBareKeyAlone guards the case
// where a bare name matches several projects: merging onto one of them
// would silently reassign someone's memories to the wrong repository,
// which is worse than leaving the row as it is.
func TestNormalizeProjectKeys_LeavesAmbiguousBareKeyAlone(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	seedMemoryRow(t, sqlDB, "D001", "github.com/acme/tools", sql.NullString{String: "acme", Valid: true})
	seedMemoryRow(t, sqlDB, "D002", "github.com/other/tools", sql.NullString{String: "other", Valid: true})
	seedMemoryRow(t, sqlDB, "D003", "tools", sql.NullString{})

	applyNormalizeProjectKeys(t, sqlDB)

	if got, _ := projectScope(t, sqlDB, "D003"); got != "tools" {
		t.Errorf("ambiguous bare key was rewritten to %q; it should have been left alone", got)
	}
}

// TestNormalizeProjectKeys_LeavesOrphanBareKeyAlone covers a bare key with
// no normalized counterpart at all: there is nothing to merge onto, and
// synthesizing a host/owner would be a guess.
func TestNormalizeProjectKeys_LeavesOrphanBareKeyAlone(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	seedMemoryRow(t, sqlDB, "D001", "orphan", sql.NullString{})

	applyNormalizeProjectKeys(t, sqlDB)

	if got, _ := projectScope(t, sqlDB, "D001"); got != "orphan" {
		t.Errorf("orphan bare key was rewritten to %q; it should have been left alone", got)
	}
}

// TestNormalizeProjectKeys_LeavesLocalAndNormalizedKeysAlone proves the
// migration's WHERE clause does not touch keys that are already valid:
// local:<uuid> identities (remoteless repos) contain no "/" and would
// otherwise look bare, and normalized keys must survive untouched.
func TestNormalizeProjectKeys_LeavesLocalAndNormalizedKeysAlone(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	const local = "local:2f1c9b6e"
	const full = "github.com/acme/widgets"
	seedMemoryRow(t, sqlDB, "D001", local, sql.NullString{})
	seedMemoryRow(t, sqlDB, "D002", full, sql.NullString{String: "acme", Valid: true})

	applyNormalizeProjectKeys(t, sqlDB)

	if got, _ := projectScope(t, sqlDB, "D001"); got != local {
		t.Errorf("local: identity was rewritten to %q, want %q", got, local)
	}
	if got, _ := projectScope(t, sqlDB, "D002"); got != full {
		t.Errorf("normalized key was rewritten to %q, want %q", got, full)
	}
}

// TestNormalizeProjectKeys_PreservesUpdatedAt pins the deliberate choice
// not to bump updated_at: it drives the recency factor in ranking and
// mom_knows' newest-first order, so a repaired memory must not present as
// freshly changed.
func TestNormalizeProjectKeys_PreservesUpdatedAt(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	seedMemoryRow(t, sqlDB, "D001", "github.com/acme/punakawan", sql.NullString{String: "acme", Valid: true})
	seedMemoryRow(t, sqlDB, "D002", "punakawan", sql.NullString{})

	applyNormalizeProjectKeys(t, sqlDB)

	var updatedAt string
	if err := sqlDB.QueryRow(`SELECT updated_at FROM memories WHERE id = 'D002'`).Scan(&updatedAt); err != nil {
		t.Fatalf("read updated_at: %v", err)
	}
	if updatedAt != "2026-01-01T00:00:00Z" {
		t.Errorf("updated_at = %q, want it preserved at the seeded value", updatedAt)
	}
}
