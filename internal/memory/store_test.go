package memory

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"mom/internal/db"
)

// newTestStore opens a fresh migrated sqlite database in a tmpdir and
// returns a Store wrapping it, closing the underlying db when the test
// ends.
func newTestStore(t *testing.T) *Store {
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

	return NewStore(sqlDB)
}

func fullMemory(id string) *Memory {
	return &Memory{
		ID:           id,
		Type:         TypeDecision,
		Status:       StatusActive,
		ProjectID:    sql.NullString{String: "github.com/ygrip/testara", Valid: true},
		Organization: sql.NullString{String: "ygrip", Valid: true},
		Component:    sql.NullString{String: "testara-ui-selenium", Valid: true},
		WorkstreamID: sql.NullString{String: "ws-1", Valid: true},
		Title:        "Remote driver selection",
		Summary:      "Resolve Selenium driver mode before constructing any local browser.",
		Body:         sql.NullString{String: "Local browser construction previously occurred too early.", Valid: true},
		Confidence:   sql.NullString{String: "verified", Valid: true},
		Importance:   sql.NullString{String: string(ImportanceHigh), Valid: true},
		SupersedesID: sql.NullString{},
		Tags:         []string{"selenium", "grid", "driver"},
		Evidence:     []string{"RemoteDriverFactoryTest"},
	}
}

func TestCreateGet_RoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	want := fullMemory("D041")
	if err := s.Create(ctx, want); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := s.Get(ctx, "D041")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if got.ID != want.ID ||
		got.Type != want.Type ||
		got.Status != want.Status ||
		got.ProjectID != want.ProjectID ||
		got.Organization != want.Organization ||
		got.Component != want.Component ||
		got.WorkstreamID != want.WorkstreamID ||
		got.Title != want.Title ||
		got.Summary != want.Summary ||
		got.Body != want.Body ||
		got.Confidence != want.Confidence ||
		got.Importance != want.Importance ||
		got.SupersedesID != want.SupersedesID {
		t.Errorf("Get() = %+v, want fields matching %+v", got, want)
	}

	if got.CreatedAt.IsZero() || got.UpdatedAt.IsZero() {
		t.Errorf("CreatedAt/UpdatedAt should be populated, got %+v / %+v", got.CreatedAt, got.UpdatedAt)
	}
	if got.LastUsedAt.Valid {
		t.Errorf("LastUsedAt should be null by default, got %+v", got.LastUsedAt)
	}
	if got.SuccessfulUses != 0 || got.HarmfulUses != 0 {
		t.Errorf("use counters should default to 0, got successful=%d harmful=%d", got.SuccessfulUses, got.HarmfulUses)
	}

	wantTags := map[string]bool{"selenium": true, "grid": true, "driver": true}
	if len(got.Tags) != len(wantTags) {
		t.Errorf("Tags = %v, want 3 tags matching %v", got.Tags, wantTags)
	}
	for _, tag := range got.Tags {
		if !wantTags[tag] {
			t.Errorf("unexpected tag %q", tag)
		}
	}

	if len(got.Evidence) != 1 || got.Evidence[0] != "RemoteDriverFactoryTest" {
		t.Errorf("Evidence = %v, want [RemoteDriverFactoryTest]", got.Evidence)
	}
}

func TestCreate_MinimalFields(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := &Memory{
		ID:      "C001",
		Type:    TypeConstraint,
		Status:  StatusCandidate,
		Title:   "t",
		Summary: "s",
	}
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create with only required fields: %v", err)
	}

	got, err := s.Get(ctx, "C001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ProjectID.Valid || got.Body.Valid || got.Importance.Valid || got.SupersedesID.Valid {
		t.Errorf("expected unset optional fields to remain null, got %+v", got)
	}
	if len(got.Tags) != 0 || len(got.Evidence) != 0 {
		t.Errorf("expected no tags/evidence, got tags=%v evidence=%v", got.Tags, got.Evidence)
	}
}

func TestCreate_InvalidType(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D999")
	m.Type = "not-a-type"

	if err := s.Create(ctx, m); err == nil {
		t.Fatal("Create with invalid type should have failed")
	}

	if _, err := s.Get(ctx, "D999"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after failed Create: err = %v, want ErrNotFound (no row should have been written)", err)
	}
}

// TestCreate_WorkstreamStateType_Rejected proves Store.Create refuses to
// create a brand-new memory of type workstream-state (mom-akp): that type
// is still Valid (existing rows must keep working) but is no longer
// Creatable, since mom_workstream_set -- not mom_remember/mom_supersede --
// is the intended writer for that kind of data.
func TestCreate_WorkstreamStateType_Rejected(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("W001")
	m.Type = TypeWorkstreamState

	if err := s.Create(ctx, m); err == nil {
		t.Fatal("Create with type workstream-state should have failed")
	}

	if _, err := s.Get(ctx, "W001"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after failed Create: err = %v, want ErrNotFound (no row should have been written)", err)
	}
}

// TestGetList_PreExistingWorkstreamStateRow_StillReadable is the critical
// read-path regression guard for mom-akp: it seeds a workstream-state row
// directly via a raw SQL insert -- mirroring internal/daemon/lock_test.go's
// and internal/db/memories_schema_test.go's direct-insert pattern -- to
// bypass Store.Create's now-stricter Creatable() gate exactly the way a row
// written before this change (or by any other path) would already exist,
// then asserts Store.Get and Store.List (with a Type filter) still return
// it untouched. Read/filter paths must never apply the write-side
// Creatable() gate.
func TestGetList_PreExistingWorkstreamStateRow_StillReadable(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if _, err := s.db.Exec(
		`INSERT INTO memories (id, type, status, title, summary) VALUES (?, ?, ?, ?, ?)`,
		"W900", string(TypeWorkstreamState), string(StatusActive),
		"Pre-existing workstream-state row", "seeded directly, bypassing Create",
	); err != nil {
		t.Fatalf("seed pre-existing workstream-state row: %v", err)
	}

	got, err := s.Get(ctx, "W900")
	if err != nil {
		t.Fatalf("Get(W900): %v", err)
	}
	if got.Type != TypeWorkstreamState {
		t.Errorf("Get(W900).Type = %q, want %q", got.Type, TypeWorkstreamState)
	}
	if got.Title != "Pre-existing workstream-state row" {
		t.Errorf("Get(W900).Title = %q, want the seeded title", got.Title)
	}

	typeFilter := TypeWorkstreamState
	results, err := s.List(ctx, Filter{Type: &typeFilter})
	if err != nil {
		t.Fatalf("List(Filter{Type: workstream-state}): %v", err)
	}
	found := false
	for _, r := range results {
		if r.ID == "W900" {
			found = true
		}
	}
	if !found {
		t.Errorf("List(Filter{Type: workstream-state}) = %v, want it to include W900", results)
	}
}

func TestCreate_InvalidStatus(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D998")
	m.Status = "not-a-status"

	if err := s.Create(ctx, m); err == nil {
		t.Fatal("Create with invalid status should have failed")
	}
	if _, err := s.Get(ctx, "D998"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after failed Create: err = %v, want ErrNotFound", err)
	}
}

func TestCreate_InvalidImportance(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D997")
	m.Importance = sql.NullString{String: "urgent", Valid: true}

	if err := s.Create(ctx, m); err == nil {
		t.Fatal("Create with invalid importance should have failed")
	}
	if _, err := s.Get(ctx, "D997"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after failed Create: err = %v, want ErrNotFound", err)
	}
}

func TestGet_NotFound(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	_, err := s.Get(ctx, "does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(nonexistent) err = %v, want wrapping ErrNotFound", err)
	}
}

func TestUpdate_ChangesOnlyIntendedFields(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	orig := fullMemory("D100")
	if err := s.Create(ctx, orig); err != nil {
		t.Fatalf("Create: %v", err)
	}
	before, err := s.Get(ctx, "D100")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	update := &Memory{
		ID:           "D100",
		Title:        "New title",
		Summary:      "New summary",
		Body:         sql.NullString{String: "New body", Valid: true},
		Status:       StatusDeprecated,
		Importance:   sql.NullString{String: string(ImportanceLow), Valid: true},
		Confidence:   sql.NullString{String: "tentative", Valid: true},
		WorkstreamID: sql.NullString{String: "ws-2", Valid: true},
		Component:    sql.NullString{String: "new-component", Valid: true},
	}
	// Sleep briefly so updated_at is observably different from created_at.
	time.Sleep(10 * time.Millisecond)
	if err := s.Update(ctx, update); err != nil {
		t.Fatalf("Update: %v", err)
	}

	after, err := s.Get(ctx, "D100")
	if err != nil {
		t.Fatalf("Get after update: %v", err)
	}

	if after.Title != "New title" || after.Summary != "New summary" ||
		after.Body.String != "New body" || after.Status != StatusDeprecated ||
		after.Importance.String != string(ImportanceLow) ||
		after.Confidence.String != "tentative" ||
		after.WorkstreamID.String != "ws-2" || after.Component.String != "new-component" {
		t.Errorf("Update did not apply expected fields: %+v", after)
	}

	// Untouched fields must be preserved.
	if after.ID != before.ID || after.Type != before.Type ||
		after.ProjectID != before.ProjectID || after.Organization != before.Organization ||
		after.SupersedesID != before.SupersedesID || !after.CreatedAt.Equal(before.CreatedAt) {
		t.Errorf("Update touched fields it should not have: before=%+v after=%+v", before, after)
	}

	if !after.UpdatedAt.After(before.UpdatedAt) {
		t.Errorf("UpdatedAt should advance: before=%v after=%v", before.UpdatedAt, after.UpdatedAt)
	}

	// Tags/evidence from Create must survive an Update that doesn't touch them.
	if len(after.Tags) != 3 {
		t.Errorf("Update should not remove tags, got %v", after.Tags)
	}
}

func TestUpdate_NotFound(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := &Memory{
		ID:      "does-not-exist",
		Status:  StatusActive,
		Title:   "t",
		Summary: "s",
	}
	if err := s.Update(ctx, m); !errors.Is(err, ErrNotFound) {
		t.Errorf("Update(nonexistent) err = %v, want wrapping ErrNotFound", err)
	}
}

func TestUpdate_InvalidStatus(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	orig := fullMemory("D200")
	if err := s.Create(ctx, orig); err != nil {
		t.Fatalf("Create: %v", err)
	}

	m := &Memory{ID: "D200", Status: "bogus", Title: "t", Summary: "s"}
	if err := s.Update(ctx, m); err == nil {
		t.Fatal("Update with invalid status should have failed")
	}

	got, err := s.Get(ctx, "D200")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != StatusActive {
		t.Errorf("failed Update should not have changed status, got %q", got.Status)
	}
}

func TestList_FilterCombinations(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	seed := []*Memory{
		{ID: "A1", Type: TypeDecision, Status: StatusActive,
			ProjectID: sql.NullString{String: "github.com/acme/proj-a", Valid: true}, Title: "t", Summary: "s"},
		{ID: "A2", Type: TypeConstraint, Status: StatusActive,
			ProjectID: sql.NullString{String: "github.com/acme/proj-a", Valid: true}, Title: "t", Summary: "s"},
		{ID: "B1", Type: TypeDecision, Status: StatusDeprecated,
			ProjectID: sql.NullString{String: "github.com/acme/proj-b", Valid: true}, Title: "t", Summary: "s"},
		{ID: "B2", Type: TypeDecision, Status: StatusActive,
			ProjectID: sql.NullString{String: "github.com/acme/proj-b", Valid: true}, Title: "t", Summary: "s"},
	}
	for _, m := range seed {
		if err := s.Create(ctx, m); err != nil {
			t.Fatalf("Create(%s): %v", m.ID, err)
		}
	}

	strPtr := func(s string) *string { return &s }
	typePtr := func(t MemoryType) *MemoryType { return &t }
	statusPtr := func(st Status) *Status { return &st }

	tests := []struct {
		name   string
		filter Filter
		want   []string
	}{
		{"no filter", Filter{}, []string{"A1", "A2", "B1", "B2"}},
		{"by project", Filter{ProjectID: strPtr("github.com/acme/proj-a")}, []string{"A1", "A2"}},
		{"by status", Filter{Status: statusPtr(StatusActive)}, []string{"A1", "A2", "B2"}},
		{"by type", Filter{Type: typePtr(TypeConstraint)}, []string{"A2"}},
		{"combined project+status", Filter{ProjectID: strPtr("github.com/acme/proj-b"), Status: statusPtr(StatusActive)}, []string{"B2"}},
		{"combined type+status, no match", Filter{Type: typePtr(TypeConstraint), Status: statusPtr(StatusDeprecated)}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.List(ctx, tt.filter)
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			var gotIDs []string
			for _, m := range got {
				gotIDs = append(gotIDs, m.ID)
			}
			if len(gotIDs) != len(tt.want) {
				t.Fatalf("List(%+v) = %v, want %v", tt.filter, gotIDs, tt.want)
			}
			for i, id := range tt.want {
				if gotIDs[i] != id {
					t.Errorf("List(%+v) = %v, want %v", tt.filter, gotIDs, tt.want)
					break
				}
			}
		})
	}
}

func TestListProjects_GroupsByProjectExcludesGlobal(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	seed := []*Memory{
		{ID: "P1", Type: TypeDecision, Status: StatusActive,
			ProjectID:    sql.NullString{String: "github.com/acme/proj-a", Valid: true},
			Organization: sql.NullString{String: "acme", Valid: true},
			Title:        "t", Summary: "s"},
		{ID: "P2", Type: TypeDecision, Status: StatusVerified,
			ProjectID: sql.NullString{String: "github.com/acme/proj-a", Valid: true},
			Title:     "t", Summary: "s"},
		{ID: "P3", Type: TypeDecision, Status: StatusCandidate,
			ProjectID: sql.NullString{String: "github.com/acme/proj-b", Valid: true},
			Title:     "t", Summary: "s"},
		// No project_id at all: global scope, must not appear as its own
		// "project".
		{ID: "P4", Type: TypeDecision, Status: StatusActive, Title: "t", Summary: "s"},
	}
	for _, m := range seed {
		if err := s.Create(ctx, m); err != nil {
			t.Fatalf("Create(%s): %v", m.ID, err)
		}
	}

	got, err := s.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}

	byID := map[string]ProjectSummary{}
	for _, p := range got {
		byID[p.ProjectID] = p
	}
	if len(byID) != 2 {
		t.Fatalf("ListProjects = %+v, want exactly 2 distinct projects (proj-a, proj-b)", got)
	}
	if p := byID["github.com/acme/proj-a"]; p.MemoryCount != 2 || p.Organization != "acme" {
		t.Errorf("proj-a = %+v, want MemoryCount=2 Organization=acme", p)
	}
	if p := byID["github.com/acme/proj-b"]; p.MemoryCount != 1 {
		t.Errorf("proj-b = %+v, want MemoryCount=1", p)
	}
	if _, ok := byID[""]; ok {
		t.Errorf("ListProjects included a global (no project_id) row: %+v", got)
	}
}

func TestListProjects_EmptyWhenNoMemoriesScoped(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	got, err := s.ListProjects(ctx)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("ListProjects on empty store = %+v, want empty", got)
	}
}

func TestDelete_RemovesMemoryAndCascades(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	m := fullMemory("D500")
	if err := s.Create(ctx, m); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := s.Delete(ctx, "D500"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if _, err := s.Get(ctx, "D500"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete: err = %v, want ErrNotFound", err)
	}

	var tagCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_tags WHERE memory_id = ?`, "D500").Scan(&tagCount); err != nil {
		t.Fatalf("count tags: %v", err)
	}
	if tagCount != 0 {
		t.Errorf("memory_tags rows survived Delete: %d, want 0", tagCount)
	}

	var evidenceCount int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_evidence WHERE memory_id = ?`, "D500").Scan(&evidenceCount); err != nil {
		t.Fatalf("count evidence: %v", err)
	}
	if evidenceCount != 0 {
		t.Errorf("memory_evidence rows survived Delete: %d, want 0", evidenceCount)
	}
}

func TestDelete_SetsNullOnChildSupersedesID(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	old := &Memory{ID: "D501", Type: TypeDecision, Status: StatusActive, Title: "t", Summary: "s"}
	if err := s.Create(ctx, old); err != nil {
		t.Fatalf("Create old: %v", err)
	}
	replacement := &Memory{ID: "D502", Type: TypeDecision, Status: StatusActive, Title: "t2", Summary: "s2"}
	if _, err := s.Supersede(ctx, "D501", replacement); err != nil {
		t.Fatalf("Supersede: %v", err)
	}

	if err := s.Delete(ctx, "D501"); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	child, err := s.Get(ctx, "D502")
	if err != nil {
		t.Fatalf("Get(D502): %v", err)
	}
	if child.SupersedesID.Valid {
		t.Errorf("SupersedesID = %+v after deleting the memory it pointed at, want NULL", child.SupersedesID)
	}
}

func TestDelete_NotFound(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	err := s.Delete(ctx, "does-not-exist")
	if !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete(nonexistent) err = %v, want wrapping ErrNotFound", err)
	}
}
