package recovery

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mom/internal/db"
	"mom/internal/journal"
	"mom/internal/project"
)

// newTestDB opens and migrates a fresh sqlite database under t.TempDir(),
// mirroring internal/daemon's own test helper of the same name/shape.
func newTestDB(t *testing.T) *sql.DB {
	t.Helper()

	path := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(path)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", path, err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	if err := db.Migrate(sqlDB, path); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	return sqlDB
}

func testEvent(session string) RecoveryEvent {
	return RecoveryEvent{
		Type:      "prompt",
		Session:   session,
		Project:   "proj",
		Timestamp: time.Now().UTC(),
	}
}

func jsonlFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q): %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// (a) WriteEvent writes a valid, parseable JSONL file.
func TestWriteEvent_WritesValidJSONL(t *testing.T) {
	dir := t.TempDir()
	ev := testEvent("sess-1")

	if err := WriteEvent(dir, ev); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	names := jsonlFiles(t, dir)
	if len(names) != 1 {
		t.Fatalf("expected 1 recovery file, got %d: %v", len(names), names)
	}
	if filepath.Ext(names[0]) != ".jsonl" {
		t.Fatalf("expected .jsonl extension, got %q", names[0])
	}

	data, err := os.ReadFile(filepath.Join(dir, names[0]))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	scanner := bufio.NewScanner(bytes.NewReader(data))
	var lines int
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		lines++
		var got RecoveryEvent
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line is not valid JSON: %v", err)
		}
		if got.Session != ev.Session || got.Type != ev.Type || got.Project != ev.Project {
			t.Fatalf("round-tripped event mismatch: got %+v, want %+v", got, ev)
		}
	}
	if lines != 1 {
		t.Fatalf("expected exactly 1 JSON line, got %d", lines)
	}
}

// (b) Import on a tmpdir with several valid recovery files processes all
// of them, marks them imported, and deletes the source files.
func TestImport_ProcessesAllValidFiles(t *testing.T) {
	dir := t.TempDir()
	sqlDB := newTestDB(t)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if err := WriteEvent(dir, testEvent("sess")); err != nil {
			t.Fatalf("WriteEvent: %v", err)
		}
	}

	n, err := Import(ctx, sqlDB, dir)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if n != 3 {
		t.Fatalf("Import() imported = %d, want 3", n)
	}

	if names := jsonlFiles(t, dir); len(names) != 0 {
		t.Fatalf("expected recovery files to be deleted, found %v", names)
	}

	var count int
	if err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM imported_recovery_files`).Scan(&count); err != nil {
		t.Fatalf("query imported_recovery_files: %v", err)
	}
	if count != 3 {
		t.Fatalf("imported_recovery_files rows = %d, want 3", count)
	}
}

// (c) Calling Import again on the same (now-empty) directory is a clean
// no-op, proving idempotency via the file-deletion mechanism.
func TestImport_ReRunIsNoOp(t *testing.T) {
	dir := t.TempDir()
	sqlDB := newTestDB(t)
	ctx := context.Background()

	if err := WriteEvent(dir, testEvent("sess")); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}
	if _, err := Import(ctx, sqlDB, dir); err != nil {
		t.Fatalf("first Import: %v", err)
	}

	n, err := Import(ctx, sqlDB, dir)
	if err != nil {
		t.Fatalf("second Import: %v", err)
	}
	if n != 0 {
		t.Fatalf("second Import() imported = %d, want 0", n)
	}
}

// (d) A filename pre-marked in imported_recovery_files but still present
// on disk (simulating a crash between marking and deleting) is skipped
// (not double-processed) and cleaned up (deleted).
func TestImport_SkipsAndCleansUpAlreadyMarkedFile(t *testing.T) {
	dir := t.TempDir()
	sqlDB := newTestDB(t)
	ctx := context.Background()

	if err := WriteEvent(dir, testEvent("sess")); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}
	names := jsonlFiles(t, dir)
	if len(names) != 1 {
		t.Fatalf("expected 1 file, got %d", len(names))
	}
	filename := names[0]

	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO imported_recovery_files (filename) VALUES (?)`, filename,
	); err != nil {
		t.Fatalf("pre-populate imported_recovery_files: %v", err)
	}

	n, err := Import(ctx, sqlDB, dir)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if n != 0 {
		t.Fatalf("Import() imported = %d, want 0 (already-marked file should not count as newly imported)", n)
	}

	if names := jsonlFiles(t, dir); len(names) != 0 {
		t.Fatalf("expected already-marked file to be cleaned up (deleted), found %v", names)
	}

	var count int
	if err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM imported_recovery_files WHERE filename = ?`, filename).Scan(&count); err != nil {
		t.Fatalf("query imported_recovery_files: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 row for %q, got %d", filename, count)
	}
}

// (e) A file with one malformed/truncated JSON line among otherwise-valid
// lines is imported with the bad line skipped, not aborting the whole
// file.
func TestImport_SkipsMalformedLineWithoutAbortingFile(t *testing.T) {
	dir := t.TempDir()
	sqlDB := newTestDB(t)
	ctx := context.Background()

	good1, err := json.Marshal(testEvent("sess-a"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	good2, err := json.Marshal(testEvent("sess-b"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	content := string(good1) + "\n" + `{"type":"prompt","session":"truncated` + "\n" + string(good2) + "\n"
	path := filepath.Join(dir, "manual.jsonl")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	n, err := Import(ctx, sqlDB, dir)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if n != 1 {
		t.Fatalf("Import() imported = %d, want 1 (file-level import despite one bad line)", n)
	}

	if names := jsonlFiles(t, dir); len(names) != 0 {
		t.Fatalf("expected file to be imported and deleted, found %v", names)
	}
}

// (f) Events written via WriteEvent while "the daemon is down" (i.e. no
// daemon involved, simulating what a hook would do) are importable once
// Import runs — the end-to-end recovery path from §18.
func TestWriteEvent_ThenImport_EndToEnd(t *testing.T) {
	dir := t.TempDir()
	sqlDB := newTestDB(t)
	ctx := context.Background()

	// Simulate several independent hook invocations, each unable to reach
	// the daemon, each writing its own recovery file.
	events := []RecoveryEvent{
		testEvent("sess-1"),
		testEvent("sess-2"),
	}
	for _, ev := range events {
		if err := WriteEvent(dir, ev); err != nil {
			t.Fatalf("WriteEvent: %v", err)
		}
	}

	// "The daemon returns": Import runs at startup.
	n, err := Import(ctx, sqlDB, dir)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if n != len(events) {
		t.Fatalf("Import() imported = %d, want %d", n, len(events))
	}
	if names := jsonlFiles(t, dir); len(names) != 0 {
		t.Fatalf("expected all recovery files consumed, found %v", names)
	}
}

// Import on a recovery directory that does not exist at all (e.g. a fresh
// install where no hook has ever run) is a clean no-op, not an error.
func TestImport_MissingDirIsNoOp(t *testing.T) {
	sqlDB := newTestDB(t)
	ctx := context.Background()

	n, err := Import(ctx, sqlDB, filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if n != 0 {
		t.Fatalf("Import() imported = %d, want 0", n)
	}
}

// Non-".jsonl" files in the recovery directory are left untouched.
func TestImport_IgnoresNonJSONLFiles(t *testing.T) {
	dir := t.TempDir()
	sqlDB := newTestDB(t)
	ctx := context.Background()

	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	n, err := Import(ctx, sqlDB, dir)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if n != 0 {
		t.Fatalf("Import() imported = %d, want 0", n)
	}
	if names := jsonlFiles(t, dir); len(names) != 1 || names[0] != "notes.txt" {
		t.Fatalf("expected notes.txt to remain untouched, found %v", names)
	}
}

// TestImport_PersistsEventsToJournal proves mom-byt: recovery events are
// not just counted during Import, they are actually persisted, and
// queryable via internal/journal.Store afterward.
func TestImport_PersistsEventsToJournal(t *testing.T) {
	dir := t.TempDir()
	sqlDB := newTestDB(t)
	ctx := context.Background()

	ev := testEvent("sess-persist")
	ev.Payload = json.RawMessage(`{"prompt":"hello"}`)
	if err := WriteEvent(dir, ev); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	n, err := Import(ctx, sqlDB, dir)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if n != 1 {
		t.Fatalf("Import() imported = %d, want 1", n)
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(ctx, "sess-persist")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListBySession(%q) returned %d events, want 1", "sess-persist", len(got))
	}
	if string(got[0].Type) != ev.Type {
		t.Fatalf("persisted event type = %q, want %q", got[0].Type, ev.Type)
	}
	if got[0].ProjectID != ev.Project {
		t.Fatalf("persisted event project = %q, want %q", got[0].ProjectID, ev.Project)
	}
	if got[0].Payload["prompt"] != "hello" {
		t.Fatalf("persisted event payload = %+v, want prompt=hello", got[0].Payload)
	}
}

// TestImport_UnrecognizedEventTypeSkippedNotAborted proves an event whose
// "type" is not one of internal/events' recognized EventTypes is skipped
// like a malformed line, without aborting the rest of the file.
func TestImport_UnrecognizedEventTypeSkippedNotAborted(t *testing.T) {
	dir := t.TempDir()
	sqlDB := newTestDB(t)
	ctx := context.Background()

	bad := testEvent("sess-bad")
	bad.Type = "not_a_real_type"
	good := testEvent("sess-good")

	for _, ev := range []RecoveryEvent{bad, good} {
		if err := WriteEvent(dir, ev); err != nil {
			t.Fatalf("WriteEvent: %v", err)
		}
	}

	n, err := Import(ctx, sqlDB, dir)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if n != 2 {
		t.Fatalf("Import() imported = %d, want 2 (both files processed at the file level)", n)
	}

	store := journal.NewStore(sqlDB)
	got, err := store.ListBySession(ctx, "sess-good")
	if err != nil {
		t.Fatalf("ListBySession(sess-good): %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListBySession(sess-good) returned %d events, want 1", len(got))
	}

	badEvents, err := store.ListBySession(ctx, "sess-bad")
	if err != nil {
		t.Fatalf("ListBySession(sess-bad): %v", err)
	}
	if len(badEvents) != 0 {
		t.Fatalf("ListBySession(sess-bad) returned %d events, want 0 (unrecognized type should not be persisted)", len(badEvents))
	}
}

// TestWriteEvent_RedactsSecretsInPayload proves mom-8r8: a secret-bearing
// Payload is redacted (§30.1) before the recovery file is written to disk.
func TestWriteEvent_RedactsSecretsInPayload(t *testing.T) {
	dir := t.TempDir()

	const secret = "Bearer sk-abcdefghijklmnopqrstuvwx1234567890"
	ev := testEvent("sess-redact")
	ev.Payload = json.RawMessage(`{"command":"curl -H \"Authorization: ` + secret + `\" https://example.com"}`)

	if err := WriteEvent(dir, ev); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	names := jsonlFiles(t, dir)
	if len(names) != 1 {
		t.Fatalf("expected 1 recovery file, found %v", names)
	}

	raw, err := os.ReadFile(filepath.Join(dir, names[0]))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	if bytes.Contains(raw, []byte(secret)) {
		t.Fatalf("recovery file contains unredacted secret: %s", raw)
	}
	if !bytes.Contains(raw, []byte("[REDACTED]")) {
		t.Fatalf("recovery file missing redaction marker: %s", raw)
	}

	var got RecoveryEvent
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal recovery file line: %v", err)
	}
	if !json.Valid(got.Payload) {
		t.Fatalf("redacted payload is not valid JSON: %s", got.Payload)
	}
}

// TestImport_BackfillsProjectFromPayloadCWD covers the legacy-journal
// path: events written before hooks recorded Project carry only their cwd,
// and importing them as global-scope makes them invisible to every
// project-scoped retrieval. The cwd here is the mom repository itself
// (this test's own working directory), so DetectProjectKey resolves it
// against a real git remote.
func TestImport_BackfillsProjectFromPayloadCWD(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	want, err := project.DetectProjectKey(cwd)
	if err != nil {
		t.Skipf("cwd %q has no detectable project key: %v", cwd, err)
	}

	dir := t.TempDir()
	sqlDB := newTestDB(t)
	ctx := context.Background()

	ev := testEvent("sess-backfill")
	ev.Project = "" // exactly what every pre-fix hook wrote.
	ev.Payload = json.RawMessage(fmt.Sprintf(`{"cwd":%q}`, cwd))
	if err := WriteEvent(dir, ev); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	if _, err := Import(ctx, sqlDB, dir); err != nil {
		t.Fatalf("Import: %v", err)
	}

	got, err := journal.NewStore(sqlDB).ListBySession(ctx, "sess-backfill")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListBySession returned %d events, want 1", len(got))
	}
	if got[0].ProjectID != want {
		t.Errorf("imported event project = %q, want %q backfilled from payload cwd", got[0].ProjectID, want)
	}
}

// TestImport_ExplicitProjectWinsOverPayloadCWD proves the backfill is a
// fallback and never an override: a hook that recorded its own project key
// keeps it, even when the payload's cwd would resolve to something else.
func TestImport_ExplicitProjectWinsOverPayloadCWD(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}

	dir := t.TempDir()
	sqlDB := newTestDB(t)
	ctx := context.Background()

	ev := testEvent("sess-explicit")
	ev.Project = "github.com/example/explicit"
	ev.Payload = json.RawMessage(fmt.Sprintf(`{"cwd":%q}`, cwd))
	if err := WriteEvent(dir, ev); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}

	if _, err := Import(ctx, sqlDB, dir); err != nil {
		t.Fatalf("Import: %v", err)
	}

	got, err := journal.NewStore(sqlDB).ListBySession(ctx, "sess-explicit")
	if err != nil {
		t.Fatalf("ListBySession: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("ListBySession returned %d events, want 1", len(got))
	}
	if got[0].ProjectID != ev.Project {
		t.Errorf("imported event project = %q, want the explicitly recorded %q", got[0].ProjectID, ev.Project)
	}
}
