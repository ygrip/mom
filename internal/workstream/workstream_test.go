package workstream

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mom/internal/db"
)

// newTestDB opens a fresh migrated sqlite database in a tmpdir, closing it
// when the test ends. Mirrors internal/project/registry_test.go's
// newTestDB.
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

func TestCreateGet_RoundTripsEveryField(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()

	w := &Workstream{
		ProjectID:    "github.com/ygrip/testara",
		Branch:       sql.NullString{String: "feature/grid", Valid: true},
		Goal:         sql.NullString{String: "Enable remote Selenium execution", Valid: true},
		CurrentState: sql.NullString{String: "remote config loads correctly", Valid: true},
		NextAction:   sql.NullString{String: "verify RemoteWebDriver creation path", Valid: true},
		Blockers:     sql.NullString{String: "none", Valid: true},
		Status:       StatusActive,
	}

	if err := store.Create(ctx, w); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if w.ID == "" {
		t.Fatalf("Create should populate a generated ID")
	}

	got, err := store.Get(ctx, w.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != w.ID {
		t.Errorf("ID = %q, want %q", got.ID, w.ID)
	}
	if got.ProjectID != w.ProjectID {
		t.Errorf("ProjectID = %q, want %q", got.ProjectID, w.ProjectID)
	}
	if got.Branch != w.Branch {
		t.Errorf("Branch = %+v, want %+v", got.Branch, w.Branch)
	}
	if got.Goal != w.Goal {
		t.Errorf("Goal = %+v, want %+v", got.Goal, w.Goal)
	}
	if got.CurrentState != w.CurrentState {
		t.Errorf("CurrentState = %+v, want %+v", got.CurrentState, w.CurrentState)
	}
	if got.NextAction != w.NextAction {
		t.Errorf("NextAction = %+v, want %+v", got.NextAction, w.NextAction)
	}
	if got.Blockers != w.Blockers {
		t.Errorf("Blockers = %+v, want %+v", got.Blockers, w.Blockers)
	}
	if got.Status != StatusActive {
		t.Errorf("Status = %q, want %q", got.Status, StatusActive)
	}
	if got.UpdatedAt.IsZero() {
		t.Errorf("UpdatedAt should be populated")
	}
}

func TestCreate_GeneratesIDWhenUnset(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()

	w1 := &Workstream{ProjectID: "proj-a", Status: StatusActive}
	w2 := &Workstream{ProjectID: "proj-a", Status: StatusActive}

	if err := store.Create(ctx, w1); err != nil {
		t.Fatalf("Create w1: %v", err)
	}
	if err := store.Create(ctx, w2); err != nil {
		t.Fatalf("Create w2: %v", err)
	}
	if w1.ID == "" || w2.ID == "" {
		t.Fatalf("generated IDs should not be empty: w1=%q w2=%q", w1.ID, w2.ID)
	}
	if w1.ID == w2.ID {
		t.Errorf("generated IDs should be unique, both got %q", w1.ID)
	}
}

func TestUpdate_ChangesOnlyIntendedFieldsAndBumpsUpdatedAt(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()

	w := &Workstream{
		ProjectID: "github.com/ygrip/testara",
		Branch:    sql.NullString{String: "main", Valid: true},
		Goal:      sql.NullString{String: "original goal", Valid: true},
		Status:    StatusActive,
	}
	if err := store.Create(ctx, w); err != nil {
		t.Fatalf("Create: %v", err)
	}

	before, err := store.Get(ctx, w.ID)
	if err != nil {
		t.Fatalf("Get (before): %v", err)
	}

	// Sleep briefly so updated_at is observably different after Update,
	// matching internal/memory/store_test.go's timestamp-bump pattern.
	time.Sleep(10 * time.Millisecond)

	update := &Workstream{
		ID:           w.ID,
		Goal:         sql.NullString{String: "updated goal", Valid: true},
		CurrentState: sql.NullString{String: "made progress", Valid: true},
		NextAction:   sql.NullString{String: "ship it", Valid: true},
		Blockers:     sql.NullString{String: "waiting on review", Valid: true},
		Status:       StatusCompleted,
	}
	if err := store.Update(ctx, update); err != nil {
		t.Fatalf("Update: %v", err)
	}

	after, err := store.Get(ctx, w.ID)
	if err != nil {
		t.Fatalf("Get (after): %v", err)
	}

	// Unrelated fields (id, project_id, branch) unchanged.
	if after.ID != before.ID {
		t.Errorf("ID changed: before=%q after=%q", before.ID, after.ID)
	}
	if after.ProjectID != before.ProjectID {
		t.Errorf("ProjectID changed: before=%q after=%q", before.ProjectID, after.ProjectID)
	}
	if after.Branch != before.Branch {
		t.Errorf("Branch changed: before=%+v after=%+v", before.Branch, after.Branch)
	}

	// Intended fields changed.
	if after.Goal.String != "updated goal" {
		t.Errorf("Goal = %q, want %q", after.Goal.String, "updated goal")
	}
	if after.CurrentState.String != "made progress" {
		t.Errorf("CurrentState = %q, want %q", after.CurrentState.String, "made progress")
	}
	if after.NextAction.String != "ship it" {
		t.Errorf("NextAction = %q, want %q", after.NextAction.String, "ship it")
	}
	if after.Blockers.String != "waiting on review" {
		t.Errorf("Blockers = %q, want %q", after.Blockers.String, "waiting on review")
	}
	if after.Status != StatusCompleted {
		t.Errorf("Status = %q, want %q", after.Status, StatusCompleted)
	}

	// updated_at strictly increases.
	if !after.UpdatedAt.After(before.UpdatedAt) {
		t.Errorf("UpdatedAt should strictly advance: before=%v after=%v", before.UpdatedAt, after.UpdatedAt)
	}
}

func TestUpdateGet_NotFound(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()

	_, err := store.Get(ctx, "does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(nonexistent) err = %v, want wrapping ErrNotFound", err)
	}

	err = store.Update(ctx, &Workstream{ID: "does-not-exist", Status: StatusActive})
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("Update(nonexistent) err = %v, want wrapping ErrNotFound", err)
	}
}

func TestFindActiveByBranch_FindsActiveWorkstream(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()

	w := &Workstream{
		ProjectID: "proj-a",
		Branch:    sql.NullString{String: "feature/grid", Valid: true},
		Goal:      sql.NullString{String: "grid support", Valid: true},
		Status:    StatusActive,
	}
	if err := store.Create(ctx, w); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := store.FindActiveByBranch(ctx, "proj-a", "feature/grid")
	if err != nil {
		t.Fatalf("FindActiveByBranch: %v", err)
	}
	if got.ID != w.ID {
		t.Errorf("ID = %q, want %q", got.ID, w.ID)
	}
}

func TestFindActiveByBranch_NoActiveWorkstream(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()

	// No workstream at all for this (project, branch).
	_, err := store.FindActiveByBranch(ctx, "proj-a", "feature/grid")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("FindActiveByBranch (no rows) err = %v, want wrapping ErrNotFound", err)
	}

	// A workstream exists for the exact (project, branch) pair, but is not
	// active — proves status filtering actually works.
	w := &Workstream{
		ProjectID: "proj-a",
		Branch:    sql.NullString{String: "feature/grid", Valid: true},
		Status:    StatusCompleted,
	}
	if err := store.Create(ctx, w); err != nil {
		t.Fatalf("Create: %v", err)
	}

	_, err = store.FindActiveByBranch(ctx, "proj-a", "feature/grid")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("FindActiveByBranch (completed only) err = %v, want wrapping ErrNotFound", err)
	}
}

func TestFindActiveByBranch_DistinguishesBranchWithinProject(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()

	main := &Workstream{ProjectID: "proj-a", Branch: sql.NullString{String: "main", Valid: true}, Status: StatusActive}
	feature := &Workstream{ProjectID: "proj-a", Branch: sql.NullString{String: "feature/grid", Valid: true}, Status: StatusActive}
	if err := store.Create(ctx, main); err != nil {
		t.Fatalf("Create main: %v", err)
	}
	if err := store.Create(ctx, feature); err != nil {
		t.Fatalf("Create feature: %v", err)
	}

	got, err := store.FindActiveByBranch(ctx, "proj-a", "feature/grid")
	if err != nil {
		t.Fatalf("FindActiveByBranch: %v", err)
	}
	if got.ID != feature.ID {
		t.Errorf("ID = %q, want feature workstream %q (got main's %q instead)", got.ID, feature.ID, main.ID)
	}
}

func TestFindActiveByBranch_DistinguishesProjectWithSameBranch(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()

	projA := &Workstream{ProjectID: "proj-a", Branch: sql.NullString{String: "main", Valid: true}, Status: StatusActive}
	projB := &Workstream{ProjectID: "proj-b", Branch: sql.NullString{String: "main", Valid: true}, Status: StatusActive}
	if err := store.Create(ctx, projA); err != nil {
		t.Fatalf("Create projA: %v", err)
	}
	if err := store.Create(ctx, projB); err != nil {
		t.Fatalf("Create projB: %v", err)
	}

	got, err := store.FindActiveByBranch(ctx, "proj-b", "main")
	if err != nil {
		t.Fatalf("FindActiveByBranch: %v", err)
	}
	if got.ID != projB.ID {
		t.Errorf("ID = %q, want proj-b's workstream %q (got proj-a's %q instead)", got.ID, projB.ID, projA.ID)
	}
}

func TestList_ReturnsAllStatusesOrEmpty(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewStore(sqlDB)
	ctx := context.Background()

	empty, err := store.List(ctx, "proj-with-none")
	if err != nil {
		t.Fatalf("List (empty): %v", err)
	}
	if empty == nil {
		t.Errorf("List should return a non-nil empty slice, got nil")
	}
	if len(empty) != 0 {
		t.Errorf("List (empty project) = %d results, want 0", len(empty))
	}

	active := &Workstream{ProjectID: "proj-a", Branch: sql.NullString{String: "main", Valid: true}, Status: StatusActive}
	completed := &Workstream{ProjectID: "proj-a", Branch: sql.NullString{String: "old", Valid: true}, Status: StatusCompleted}
	abandoned := &Workstream{ProjectID: "proj-a", Branch: sql.NullString{String: "dead", Valid: true}, Status: StatusAbandoned}
	other := &Workstream{ProjectID: "proj-other", Status: StatusActive}

	for _, w := range []*Workstream{active, completed, abandoned, other} {
		if err := store.Create(ctx, w); err != nil {
			t.Fatalf("Create %+v: %v", w, err)
		}
	}

	got, err := store.List(ctx, "proj-a")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("List (proj-a) = %d results, want 3", len(got))
	}

	ids := map[string]bool{}
	for _, w := range got {
		ids[w.ID] = true
		if w.ProjectID != "proj-a" {
			t.Errorf("List returned workstream from wrong project: %+v", w)
		}
	}
	for _, want := range []*Workstream{active, completed, abandoned} {
		if !ids[want.ID] {
			t.Errorf("List (proj-a) missing workstream %q (status %q)", want.ID, want.Status)
		}
	}
	if ids[other.ID] {
		t.Errorf("List (proj-a) should not include proj-other's workstream %q", other.ID)
	}
}

func TestFormatContext_AllFieldsSet(t *testing.T) {
	w := &Workstream{
		CurrentState: sql.NullString{String: "Remote Selenium Grid support.", Valid: true},
		NextAction:   sql.NullString{String: "Verify RemoteWebDriver creation path.", Valid: true},
		Blockers:     sql.NullString{String: "Waiting on infra ticket #42.", Valid: true},
	}

	want := "Current work:\nRemote Selenium Grid support.\n\n" +
		"Next:\nVerify RemoteWebDriver creation path.\n\n" +
		"Blocked:\nWaiting on infra ticket #42."
	if got := w.FormatContext(); got != want {
		t.Errorf("FormatContext() = %q, want %q", got, want)
	}
}

func TestFormatContext_UnsetFieldsRenderNone(t *testing.T) {
	w := &Workstream{}

	want := "Current work:\nNone.\n\nNext:\nNone.\n\nBlocked:\nNone."
	if got := w.FormatContext(); got != want {
		t.Errorf("FormatContext() = %q, want %q", got, want)
	}
}
