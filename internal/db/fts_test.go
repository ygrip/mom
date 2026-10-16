package db_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sort"
	"testing"

	"mom/internal/db"
	"mom/internal/memory"
)

// openMigratedDB opens a fresh sqlite file under t.TempDir() and applies all
// embedded migrations, returning the ready-to-use *sql.DB.
func openMigratedDB(t *testing.T) *sql.DB {
	t.Helper()

	path := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	if err := db.Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return sqlDB
}

// ftsMatch runs the raw `memories_fts MATCH` query described by mom-bbw.8's
// test plan (a standalone test helper, not a permanent query API — that is
// mom-bbw.9's job) and returns the matching memory ids, sorted for
// deterministic comparison.
func ftsMatch(t *testing.T, sqlDB *sql.DB, query string) []string {
	t.Helper()

	rows, err := sqlDB.Query(`SELECT id FROM memories_fts WHERE memories_fts MATCH ?`, query)
	if err != nil {
		t.Fatalf("ftsMatch(%q): %v", query, err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("ftsMatch(%q): scan: %v", query, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("ftsMatch(%q): rows: %v", query, err)
	}
	sort.Strings(ids)
	return ids
}

func newMemory(id string, tags []string) *memory.Memory {
	return &memory.Memory{
		ID:      id,
		Type:    memory.TypeDecision,
		Status:  memory.StatusActive,
		Title:   "Widget Catalog " + id,
		Summary: "summary about catalogsync for " + id,
		Body:    sql.NullString{String: "body mentions bodyword" + id + " in detail", Valid: true},
		Tags:    tags,
	}
}

// TestFTS_InsertUpdateDeleteRebuild covers mom-bbw.8's acceptance criteria
// end-to-end: insert/update/delete of a memory is reflected in memories_fts
// immediately, and RebuildFTS produces identical results to the incremental
// trigger-based sync.
func TestFTS_InsertUpdateDeleteRebuild(t *testing.T) {
	sqlDB := openMigratedDB(t)
	store := memory.NewStore(sqlDB)
	ctx := context.Background()

	// (a) Insert a memory (title/summary/body via Store.Create) and confirm
	// a matching FTS query finds it by a word from each of title, summary,
	// and body.
	m1 := newMemory("D001", nil)
	if err := store.Create(ctx, m1); err != nil {
		t.Fatalf("Create(D001): %v", err)
	}

	if got := ftsMatch(t, sqlDB, "catalogsync"); len(got) != 1 || got[0] != "D001" {
		t.Fatalf("match on summary word: got %v, want [D001]", got)
	}
	if got := ftsMatch(t, sqlDB, "bodywordD001"); len(got) != 1 || got[0] != "D001" {
		t.Fatalf("match on body word: got %v, want [D001]", got)
	}
	if got := ftsMatch(t, sqlDB, "Widget"); len(got) != 1 || got[0] != "D001" {
		t.Fatalf("match on title word: got %v, want [D001]", got)
	}

	// (b) Add a tag and confirm FTS then matches that tag word too.
	// First via Store.Create with Tags populated on a second memory...
	m2 := newMemory("D002", []string{"backendservice", "urgentflag"})
	if err := store.Create(ctx, m2); err != nil {
		t.Fatalf("Create(D002): %v", err)
	}
	if got := ftsMatch(t, sqlDB, "urgentflag"); len(got) != 1 || got[0] != "D002" {
		t.Fatalf("match on tag from Create: got %v, want [D002]", got)
	}

	// ...and via a direct memory_tags insert after the fact, against a
	// memory created with no tags, to exercise the memory_tags AFTER INSERT
	// trigger directly.
	if _, err := sqlDB.Exec(`INSERT INTO memory_tags (memory_id, tag) VALUES (?, ?)`, "D001", "latertag"); err != nil {
		t.Fatalf("insert memory_tags: %v", err)
	}
	if got := ftsMatch(t, sqlDB, "latertag"); len(got) != 1 || got[0] != "D001" {
		t.Fatalf("match on tag added after creation: got %v, want [D001]", got)
	}

	// (c) Update the memory's title and confirm the OLD title word no
	// longer matches while the NEW one does.
	got, err := store.Get(ctx, "D002")
	if err != nil {
		t.Fatalf("Get(D002): %v", err)
	}
	got.Title = "Renamed Gadget List"
	if err := store.Update(ctx, got); err != nil {
		t.Fatalf("Update(D002): %v", err)
	}
	if matches := ftsMatch(t, sqlDB, "Widget"); contains(matches, "D002") {
		t.Fatalf("old title word %q still matches D002 after rename: %v", "Widget", matches)
	}
	if matches := ftsMatch(t, sqlDB, "Gadget"); !contains(matches, "D002") {
		t.Fatalf("new title word %q does not match D002 after rename: %v", "Gadget", matches)
	}
	// The tag inserted before the rename must have survived the
	// delete+reinsert done by the memories AFTER UPDATE trigger.
	if matches := ftsMatch(t, sqlDB, "urgentflag"); !contains(matches, "D002") {
		t.Fatalf("tag lost across title update: %v", matches)
	}

	// Add a third memory that will be deleted, so the rebuild comparison
	// below has a delete in its history too.
	m3 := newMemory("D003", []string{"totombedeleted"})
	if err := store.Create(ctx, m3); err != nil {
		t.Fatalf("Create(D003): %v", err)
	}
	if got := ftsMatch(t, sqlDB, "totombedeleted"); !contains(got, "D003") {
		t.Fatalf("D003 not indexed before delete: %v", got)
	}

	// (d) Delete the memory and confirm it's gone from memories_fts.
	if _, err := sqlDB.Exec(`DELETE FROM memories WHERE id = ?`, "D003"); err != nil {
		t.Fatalf("delete D003: %v", err)
	}
	if got := ftsMatch(t, sqlDB, "totombedeleted"); len(got) != 0 {
		t.Fatalf("D003 still present in memories_fts after delete: %v", got)
	}
	var ftsCount, tagCount int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM memories_fts WHERE id = ?`, "D003").Scan(&ftsCount); err != nil {
		t.Fatalf("count memories_fts for D003: %v", err)
	}
	if ftsCount != 0 {
		t.Fatalf("memories_fts row for deleted memory D003 still exists")
	}
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM memory_tags WHERE memory_id = ?`, "D003").Scan(&tagCount); err != nil {
		t.Fatalf("count memory_tags for D003: %v", err)
	}
	if tagCount != 0 {
		t.Fatalf("memory_tags rows for deleted memory D003 still exist (cascade delete trigger should be a no-op, not an error, but rows should be gone)")
	}

	// (e) Call RebuildFTS after the above batch of inserts/updates/deletes
	// and confirm the rebuilt index returns the exact same match set as
	// before rebuilding for a few sample queries.
	sampleQueries := []string{"catalogsync", "bodywordD001", "Gadget", "urgentflag", "latertag", "totombedeleted", "backendservice"}
	before := make(map[string][]string, len(sampleQueries))
	for _, q := range sampleQueries {
		before[q] = ftsMatch(t, sqlDB, q)
	}

	if err := db.RebuildFTS(sqlDB); err != nil {
		t.Fatalf("RebuildFTS: %v", err)
	}

	for _, q := range sampleQueries {
		after := ftsMatch(t, sqlDB, q)
		if !equalStrings(before[q], after) {
			t.Fatalf("RebuildFTS changed match set for %q: before=%v after=%v", q, before[q], after)
		}
	}
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
