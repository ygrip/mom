package db

import (
	"database/sql"
	"testing"
)

// columnInfo mirrors one row returned by "PRAGMA table_info(<table>)".
type columnInfo struct {
	name    string
	colType string
	notNull bool
}

func tableColumns(t *testing.T, db *sql.DB, table string) map[string]columnInfo {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	defer rows.Close()

	cols := make(map[string]columnInfo)
	for rows.Next() {
		var (
			cid        int
			name       string
			colType    string
			notNull    int
			dfltValue  sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &primaryKey); err != nil {
			t.Fatalf("scan table_info row for %s: %v", table, err)
		}
		cols[name] = columnInfo{name: name, colType: colType, notNull: notNull == 1}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read table_info rows for %s: %v", table, err)
	}
	return cols
}

// TestMigrate_MemoriesSchema_HasExpectedColumns migrates a fresh database to
// head and asserts that the `memories` table has every column from
// MOM_IMPLEMENTATION_PLAN_v2.md §11/§12, field-for-field.
func TestMigrate_MemoriesSchema_HasExpectedColumns(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if !tableExists(t, sqlDB, "memories") {
		t.Fatal("memories table was not created by migration 0002_memories")
	}
	if !tableExists(t, sqlDB, "memory_tags") {
		t.Fatal("memory_tags table was not created by migration 0002_memories")
	}
	if !tableExists(t, sqlDB, "memory_evidence") {
		t.Fatal("memory_evidence table was not created by migration 0002_memories")
	}
	if !tableExists(t, sqlDB, "memory_relations") {
		t.Fatal("memory_relations table was not created by migration 0002_memories")
	}

	wantColumns := []string{
		"id", "type", "status", "project_id", "organization", "component",
		"workstream_id", "title", "summary", "body", "confidence",
		"importance", "supersedes_id", "created_at", "updated_at",
		"last_used_at", "successful_uses", "harmful_uses",
	}
	cols := tableColumns(t, sqlDB, "memories")
	for _, want := range wantColumns {
		if _, ok := cols[want]; !ok {
			t.Errorf("memories table missing expected column %q", want)
		}
	}

	if !cols["id"].notNull {
		t.Error("memories.id should be NOT NULL (it is the PRIMARY KEY)")
	}
	if !cols["title"].notNull {
		t.Error("memories.title should be NOT NULL per §11/§12")
	}
	if !cols["summary"].notNull {
		t.Error("memories.summary should be NOT NULL per §11/§12")
	}
}

// memoryTypes lists all seven durable memory types from §8.2.
var memoryTypes = []string{
	"decision",
	"constraint",
	"learning",
	"anti-pattern",
	"convention",
	"rejected-approach",
	"workstream-state",
}

func insertMemory(t *testing.T, db *sql.DB, id, memType, status string) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO memories (id, type, status, title, summary) VALUES (?, ?, ?, ?, ?)`,
		id, memType, status, "title for "+id, "summary for "+id,
	)
	if err != nil {
		t.Fatalf("insert memory %q (type=%s, status=%s): %v", id, memType, status, err)
	}
}

// TestMigrate_MemoriesSchema_AllTypesAccepted inserts one memory per §8.2
// type and asserts none are rejected by the `type` CHECK constraint.
func TestMigrate_MemoriesSchema_AllTypesAccepted(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	for i, memType := range memoryTypes {
		id := memTypeTestID(i)
		insertMemory(t, sqlDB, id, memType, "active")
	}

	var count int
	if err := sqlDB.QueryRow("SELECT COUNT(*) FROM memories").Scan(&count); err != nil {
		t.Fatalf("count memories: %v", err)
	}
	if count != len(memoryTypes) {
		t.Fatalf("memories row count = %d, want %d", count, len(memoryTypes))
	}
}

func memTypeTestID(i int) string {
	return "T" + string(rune('0'+i))
}

// TestMigrate_MemoriesSchema_DisputedStatusAccepted asserts the `disputed`
// status (from §53's contradiction handling, not explicitly listed in the
// §9 lifecycle diagram) is accepted by the `status` CHECK constraint.
func TestMigrate_MemoriesSchema_DisputedStatusAccepted(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	insertMemory(t, sqlDB, "D900", "decision", "disputed")

	var status string
	if err := sqlDB.QueryRow("SELECT status FROM memories WHERE id = ?", "D900").Scan(&status); err != nil {
		t.Fatalf("query inserted disputed memory: %v", err)
	}
	if status != "disputed" {
		t.Fatalf("status = %q, want %q", status, "disputed")
	}
}

// TestMigrate_MemoriesSchema_InvalidTypeRejected asserts the `type` CHECK
// constraint rejects a type outside the §8.2 list.
func TestMigrate_MemoriesSchema_InvalidTypeRejected(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	_, err := sqlDB.Exec(
		`INSERT INTO memories (id, type, status, title, summary) VALUES (?, ?, ?, ?, ?)`,
		"X001", "not-a-real-type", "active", "t", "s",
	)
	if err == nil {
		t.Fatal("expected an error inserting a memory with an invalid type")
	}
}

// TestMigrate_MemoriesSchema_TagsAndEvidenceRoundTrip inserts a memory plus
// tags and evidence rows and asserts they join back to the memory by id.
func TestMigrate_MemoriesSchema_TagsAndEvidenceRoundTrip(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	insertMemory(t, sqlDB, "D041", "decision", "active")

	tags := []string{"selenium", "grid", "driver"}
	for _, tag := range tags {
		if _, err := sqlDB.Exec(
			`INSERT INTO memory_tags (memory_id, tag) VALUES (?, ?)`, "D041", tag,
		); err != nil {
			t.Fatalf("insert memory_tags row (tag=%s): %v", tag, err)
		}
	}

	if _, err := sqlDB.Exec(
		`INSERT INTO memory_evidence (memory_id, evidence) VALUES (?, ?)`,
		"D041", "RemoteDriverFactoryTest",
	); err != nil {
		t.Fatalf("insert memory_evidence row: %v", err)
	}

	var tagCount int
	if err := sqlDB.QueryRow(
		`SELECT COUNT(*) FROM memory_tags JOIN memories ON memories.id = memory_tags.memory_id WHERE memories.id = ?`,
		"D041",
	).Scan(&tagCount); err != nil {
		t.Fatalf("join memory_tags to memories: %v", err)
	}
	if tagCount != len(tags) {
		t.Fatalf("joined tag count = %d, want %d", tagCount, len(tags))
	}

	var evidence string
	if err := sqlDB.QueryRow(
		`SELECT memory_evidence.evidence FROM memory_evidence JOIN memories ON memories.id = memory_evidence.memory_id WHERE memories.id = ?`,
		"D041",
	).Scan(&evidence); err != nil {
		t.Fatalf("join memory_evidence to memories: %v", err)
	}
	if evidence != "RemoteDriverFactoryTest" {
		t.Fatalf("joined evidence = %q, want %q", evidence, "RemoteDriverFactoryTest")
	}
}

// TestMigrate_MemoriesSchema_TagsForeignKeyEnforced asserts that, because
// Open enables PRAGMA foreign_keys=ON, a memory_tags row referencing a
// nonexistent memory_id is rejected rather than silently allowed.
func TestMigrate_MemoriesSchema_TagsForeignKeyEnforced(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	_, err := sqlDB.Exec(
		`INSERT INTO memory_tags (memory_id, tag) VALUES (?, ?)`, "NOPE", "orphan",
	)
	if err == nil {
		t.Fatal("expected a foreign key violation inserting a tag for a nonexistent memory_id")
	}
}

// TestMigrate_MemoriesSchema_SupersedesAndRelations exercises supersedes_id
// and memory_relations, both of which reference memories(id).
func TestMigrate_MemoriesSchema_SupersedesAndRelations(t *testing.T) {
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	insertMemory(t, sqlDB, "D018", "decision", "superseded")
	insertMemory(t, sqlDB, "D041", "decision", "active")

	if _, err := sqlDB.Exec(
		`UPDATE memories SET supersedes_id = ? WHERE id = ?`, "D018", "D041",
	); err != nil {
		t.Fatalf("set supersedes_id: %v", err)
	}

	if _, err := sqlDB.Exec(
		`INSERT INTO memory_relations (memory_id, related_memory_id, relation_type) VALUES (?, ?, ?)`,
		"D041", "D018", "related-to",
	); err != nil {
		t.Fatalf("insert memory_relations row: %v", err)
	}

	var supersedes string
	if err := sqlDB.QueryRow(
		`SELECT supersedes_id FROM memories WHERE id = ?`, "D041",
	).Scan(&supersedes); err != nil {
		t.Fatalf("query supersedes_id: %v", err)
	}
	if supersedes != "D018" {
		t.Fatalf("supersedes_id = %q, want %q", supersedes, "D018")
	}
}
