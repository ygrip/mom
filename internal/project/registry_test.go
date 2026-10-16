package project

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"mom/internal/db"
)

// newTestDB opens a fresh migrated sqlite database in a tmpdir, closing it
// when the test ends.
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

func TestUpsertSeen_FirstSightInserts(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewProjectStore(sqlDB)
	ctx := context.Background()

	id, err := store.UpsertSeen(ctx, "github.com/ygrip/testara", "ygrip", "git@github.com:ygrip/testara.git")
	if err != nil {
		t.Fatalf("UpsertSeen: %v", err)
	}
	if id != "github.com/ygrip/testara" {
		t.Errorf("id = %q, want project_key value", id)
	}

	got, err := store.GetByKey(ctx, "github.com/ygrip/testara")
	if err != nil {
		t.Fatalf("GetByKey: %v", err)
	}
	if got.ID != id {
		t.Errorf("ID = %q, want %q", got.ID, id)
	}
	if got.Organization != "ygrip" {
		t.Errorf("Organization = %q, want %q", got.Organization, "ygrip")
	}
	if got.RemoteURL != "git@github.com:ygrip/testara.git" {
		t.Errorf("RemoteURL = %q", got.RemoteURL)
	}
	if got.FirstSeenAt.IsZero() || got.LastSeenAt.IsZero() {
		t.Fatalf("FirstSeenAt/LastSeenAt should be populated, got %+v", got)
	}
	if !got.FirstSeenAt.Equal(got.LastSeenAt) {
		t.Errorf("on first sight FirstSeenAt (%v) should equal LastSeenAt (%v)", got.FirstSeenAt, got.LastSeenAt)
	}
}

func TestUpsertSeen_LaterSightOnlyBumpsLastSeen(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewProjectStore(sqlDB)
	ctx := context.Background()

	if _, err := store.UpsertSeen(ctx, "github.com/ygrip/testara", "ygrip", "git@github.com:ygrip/testara.git"); err != nil {
		t.Fatalf("UpsertSeen (first): %v", err)
	}
	first, err := store.GetByKey(ctx, "github.com/ygrip/testara")
	if err != nil {
		t.Fatalf("GetByKey (after first sight): %v", err)
	}
	firstSeenAt := first.FirstSeenAt

	// Second sight, some time later, with the same identifying info.
	if _, err := store.UpsertSeen(ctx, "github.com/ygrip/testara", "ygrip", "git@github.com:ygrip/testara.git"); err != nil {
		t.Fatalf("UpsertSeen (second): %v", err)
	}
	second, err := store.GetByKey(ctx, "github.com/ygrip/testara")
	if err != nil {
		t.Fatalf("GetByKey (after second sight): %v", err)
	}

	if !second.FirstSeenAt.Equal(firstSeenAt) {
		t.Errorf("FirstSeenAt changed on second sight: got %v, want unchanged %v", second.FirstSeenAt, firstSeenAt)
	}
	if second.LastSeenAt.Before(second.FirstSeenAt) {
		t.Errorf("LastSeenAt (%v) should not be before FirstSeenAt (%v)", second.LastSeenAt, second.FirstSeenAt)
	}

	// Confirm only one row exists (upsert, not a duplicate insert).
	var count int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM projects WHERE project_key = ?`, "github.com/ygrip/testara").Scan(&count); err != nil {
		t.Fatalf("count query: %v", err)
	}
	if count != 1 {
		t.Errorf("row count = %d, want 1", count)
	}
}

func TestUpsertSeen_EmptyFieldsDoNotBlankExisting(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewProjectStore(sqlDB)
	ctx := context.Background()

	if _, err := store.UpsertSeen(ctx, "github.com/ygrip/testara", "ygrip", "git@github.com:ygrip/testara.git"); err != nil {
		t.Fatalf("UpsertSeen (first): %v", err)
	}
	// A later sight with no organization/remote info should not blank out
	// what was previously recorded.
	if _, err := store.UpsertSeen(ctx, "github.com/ygrip/testara", "", ""); err != nil {
		t.Fatalf("UpsertSeen (second, empty fields): %v", err)
	}

	got, err := store.GetByKey(ctx, "github.com/ygrip/testara")
	if err != nil {
		t.Fatalf("GetByKey: %v", err)
	}
	if got.Organization != "ygrip" {
		t.Errorf("Organization = %q, want unchanged %q", got.Organization, "ygrip")
	}
	if got.RemoteURL != "git@github.com:ygrip/testara.git" {
		t.Errorf("RemoteURL = %q, want unchanged", got.RemoteURL)
	}
}

func TestGetByKey_NotFound(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewProjectStore(sqlDB)
	ctx := context.Background()

	_, err := store.GetByKey(ctx, "github.com/nobody/nothing")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("GetByKey on missing project: err = %v, want wrapping ErrNotFound", err)
	}
}

func TestSession_StartGetEnd(t *testing.T) {
	sqlDB := newTestDB(t)
	projects := NewProjectStore(sqlDB)
	sessions := NewSessionStore(sqlDB)
	ctx := context.Background()

	projectID, err := projects.UpsertSeen(ctx, "github.com/ygrip/testara", "ygrip", "")
	if err != nil {
		t.Fatalf("UpsertSeen: %v", err)
	}

	if err := sessions.StartSession(ctx, "sess-1", "claude", projectID, "main"); err != nil {
		t.Fatalf("StartSession: %v", err)
	}

	got, err := sessions.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.ID != "sess-1" {
		t.Errorf("ID = %q, want %q", got.ID, "sess-1")
	}
	if got.Agent != "claude" {
		t.Errorf("Agent = %q, want %q", got.Agent, "claude")
	}
	if got.ProjectID != projectID {
		t.Errorf("ProjectID = %q, want %q", got.ProjectID, projectID)
	}
	if !got.Branch.Valid || got.Branch.String != "main" {
		t.Errorf("Branch = %+v, want valid %q", got.Branch, "main")
	}
	if got.StartedAt.IsZero() {
		t.Errorf("StartedAt should be populated")
	}
	if got.EndedAt.Valid {
		t.Errorf("EndedAt should be NULL for an active session, got %+v", got.EndedAt)
	}
	if got.Status != SessionStatusActive {
		t.Errorf("Status = %q, want %q", got.Status, SessionStatusActive)
	}

	if err := sessions.EndSession(ctx, "sess-1"); err != nil {
		t.Fatalf("EndSession: %v", err)
	}

	ended, err := sessions.GetSession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("GetSession (after end): %v", err)
	}
	if !ended.EndedAt.Valid {
		t.Errorf("EndedAt should be set after EndSession")
	}
	if ended.Status != SessionStatusEnded {
		t.Errorf("Status = %q, want %q", ended.Status, SessionStatusEnded)
	}
}

func TestSessionStore_List(t *testing.T) {
	sqlDB := newTestDB(t)
	sessions := NewSessionStore(sqlDB)
	ctx := context.Background()

	if err := sessions.StartSession(ctx, "sess-a1", "claude", "proj-a", "main"); err != nil {
		t.Fatalf("StartSession(sess-a1): %v", err)
	}
	if err := sessions.StartSession(ctx, "sess-a2", "codex", "proj-a", "feature"); err != nil {
		t.Fatalf("StartSession(sess-a2): %v", err)
	}
	if err := sessions.StartSession(ctx, "sess-b1", "claude", "proj-b", "main"); err != nil {
		t.Fatalf("StartSession(sess-b1): %v", err)
	}

	gotA, err := sessions.List(ctx, "proj-a")
	if err != nil {
		t.Fatalf("List(proj-a): %v", err)
	}
	if len(gotA) != 2 {
		t.Fatalf("List(proj-a) = %d sessions, want 2", len(gotA))
	}
	for _, s := range gotA {
		if s.ProjectID != "proj-a" {
			t.Errorf("List(proj-a) returned session %q with ProjectID = %q, want proj-a", s.ID, s.ProjectID)
		}
	}

	gotB, err := sessions.List(ctx, "proj-b")
	if err != nil {
		t.Fatalf("List(proj-b): %v", err)
	}
	if len(gotB) != 1 || gotB[0].ID != "sess-b1" {
		t.Fatalf("List(proj-b) = %+v, want exactly [sess-b1]", gotB)
	}

	gotNone, err := sessions.List(ctx, "proj-nonexistent")
	if err != nil {
		t.Fatalf("List(proj-nonexistent): %v", err)
	}
	if gotNone == nil || len(gotNone) != 0 {
		t.Errorf("List(proj-nonexistent) = %+v, want empty non-nil slice", gotNone)
	}
}

func TestEndSession_NotFound(t *testing.T) {
	sqlDB := newTestDB(t)
	sessions := NewSessionStore(sqlDB)
	ctx := context.Background()

	err := sessions.EndSession(ctx, "does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("EndSession on missing session: err = %v, want wrapping ErrNotFound", err)
	}
}

func TestGetSession_NotFound(t *testing.T) {
	sqlDB := newTestDB(t)
	sessions := NewSessionStore(sqlDB)
	ctx := context.Background()

	_, err := sessions.GetSession(ctx, "does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("GetSession on missing session: err = %v, want wrapping ErrNotFound", err)
	}
}

func TestSession_NoBranch(t *testing.T) {
	sqlDB := newTestDB(t)
	projects := NewProjectStore(sqlDB)
	sessions := NewSessionStore(sqlDB)
	ctx := context.Background()

	projectID, err := projects.UpsertSeen(ctx, "github.com/ygrip/testara", "ygrip", "")
	if err != nil {
		t.Fatalf("UpsertSeen: %v", err)
	}

	if err := sessions.StartSession(ctx, "sess-2", "codex", projectID, ""); err != nil {
		t.Fatalf("StartSession: %v", err)
	}

	got, err := sessions.GetSession(ctx, "sess-2")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.Branch.Valid {
		t.Errorf("Branch should be NULL when not supplied, got %+v", got.Branch)
	}
}
