// Tests for the §51 client session model (mom-7gy.4): RegisterSession,
// Touch, and the worktree-recording guarantee. See registry_test.go for the
// original flat §12 StartSession/EndSession/GetSession tests.
package project

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"mom/internal/db"
)

func TestRegisterSession_FullFieldsRoundTrip(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewSessionStore(sqlDB)
	ctx := context.Background()

	reg := SessionRegistration{
		ID:           "ses_full",
		Agent:        "claude",
		ProjectID:    "github.com/ygrip/testara",
		Branch:       "task/selenium-grid",
		Harness:      "claude-code",
		Model:        "claude-opus",
		Worktree:     "/Users/example/sample-project",
		WorkstreamID: "selenium-grid",
	}
	if err := store.RegisterSession(ctx, reg); err != nil {
		t.Fatalf("RegisterSession: %v", err)
	}

	got, err := store.GetSession(ctx, "ses_full")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}

	if got.Agent != "claude" {
		t.Errorf("Agent = %q, want %q", got.Agent, "claude")
	}
	if got.ProjectID != "github.com/ygrip/testara" {
		t.Errorf("ProjectID = %q, want %q", got.ProjectID, "github.com/ygrip/testara")
	}
	if !got.Branch.Valid || got.Branch.String != "task/selenium-grid" {
		t.Errorf("Branch = %+v, want valid %q", got.Branch, "task/selenium-grid")
	}
	if !got.Harness.Valid || got.Harness.String != "claude-code" {
		t.Errorf("Harness = %+v, want valid %q", got.Harness, "claude-code")
	}
	if !got.Model.Valid || got.Model.String != "claude-opus" {
		t.Errorf("Model = %+v, want valid %q", got.Model, "claude-opus")
	}
	if !got.Worktree.Valid || got.Worktree.String != "/Users/example/sample-project" {
		t.Errorf("Worktree = %+v, want valid %q", got.Worktree, "/Users/example/sample-project")
	}
	if !got.WorkstreamID.Valid || got.WorkstreamID.String != "selenium-grid" {
		t.Errorf("WorkstreamID = %+v, want valid %q", got.WorkstreamID, "selenium-grid")
	}
	if got.Status != SessionStatusActive {
		t.Errorf("Status = %q, want %q", got.Status, SessionStatusActive)
	}
	if got.StartedAt.IsZero() {
		t.Error("StartedAt should be populated")
	}
	if !got.LastSeenAt.Valid {
		t.Error("LastSeenAt should be populated on registration")
	}
	if got.KnowledgeRevision.Valid {
		t.Errorf("KnowledgeRevision = %+v, want unset (no increment mechanism yet)", got.KnowledgeRevision)
	}
}

func TestRegisterSession_HarnessAndModelOptional(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewSessionStore(sqlDB)
	ctx := context.Background()

	// No Harness/Model/Worktree/WorkstreamID/Branch: only the core fields
	// required by the schema (id, agent, project_id). This proves the
	// mom-7gy.4 acceptance criteria that no harness-specific field is
	// required by the core session model.
	reg := SessionRegistration{
		ID:        "ses_bare",
		Agent:     "claude",
		ProjectID: "github.com/ygrip/testara",
	}
	if err := store.RegisterSession(ctx, reg); err != nil {
		t.Fatalf("RegisterSession with harness/model omitted: %v", err)
	}

	got, err := store.GetSession(ctx, "ses_bare")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.Harness.Valid {
		t.Errorf("Harness = %+v, want unset when omitted", got.Harness)
	}
	if got.Model.Valid {
		t.Errorf("Model = %+v, want unset when omitted", got.Model)
	}
	if got.Worktree.Valid {
		t.Errorf("Worktree = %+v, want unset when omitted", got.Worktree)
	}
	if got.WorkstreamID.Valid {
		t.Errorf("WorkstreamID = %+v, want unset when omitted", got.WorkstreamID)
	}
	if got.Branch.Valid {
		t.Errorf("Branch = %+v, want unset when omitted", got.Branch)
	}
}

func TestRegisterSession_ClaudeAndCodexShareProjectIdentity(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewSessionStore(sqlDB)
	ctx := context.Background()

	const projectID = "github.com/ygrip/testara"

	claude := SessionRegistration{
		ID:        "ses_claude",
		Agent:     "claude",
		ProjectID: projectID,
		Branch:    "task/selenium-grid",
		Harness:   "claude-code",
		Model:     "claude-opus",
	}
	codex := SessionRegistration{
		ID:        "ses_codex",
		Agent:     "codex",
		ProjectID: projectID,
		Branch:    "task/selenium-grid",
		Harness:   "codex",
		Model:     "gpt-5.6",
	}

	if err := store.RegisterSession(ctx, claude); err != nil {
		t.Fatalf("RegisterSession(claude): %v", err)
	}
	if err := store.RegisterSession(ctx, codex); err != nil {
		t.Fatalf("RegisterSession(codex): %v", err)
	}

	gotClaude, err := store.GetSession(ctx, "ses_claude")
	if err != nil {
		t.Fatalf("GetSession(claude): %v", err)
	}
	gotCodex, err := store.GetSession(ctx, "ses_codex")
	if err != nil {
		t.Fatalf("GetSession(codex): %v", err)
	}

	if gotClaude.ProjectID != projectID || gotCodex.ProjectID != projectID {
		t.Fatalf("expected both sessions to reference project %q, got claude=%q codex=%q",
			projectID, gotClaude.ProjectID, gotCodex.ProjectID)
	}
	if gotClaude.ProjectID != gotCodex.ProjectID {
		t.Errorf("claude and codex sessions have different project identity: %q != %q",
			gotClaude.ProjectID, gotCodex.ProjectID)
	}
	if gotClaude.Harness.String == gotCodex.Harness.String {
		t.Errorf("expected distinct harness values, both got %q", gotClaude.Harness.String)
	}
}

func TestSessionStore_TouchUpdatesOnlyLastSeenAt(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewSessionStore(sqlDB)
	ctx := context.Background()

	reg := SessionRegistration{
		ID:        "ses_touch",
		Agent:     "claude",
		ProjectID: "github.com/ygrip/testara",
		Branch:    "main",
		Harness:   "claude-code",
	}
	if err := store.RegisterSession(ctx, reg); err != nil {
		t.Fatalf("RegisterSession: %v", err)
	}

	before, err := store.GetSession(ctx, "ses_touch")
	if err != nil {
		t.Fatalf("GetSession (before): %v", err)
	}

	// Ensure a measurable time delta between registration and Touch.
	time.Sleep(2 * time.Millisecond)

	if err := store.Touch(ctx, "ses_touch"); err != nil {
		t.Fatalf("Touch: %v", err)
	}

	after, err := store.GetSession(ctx, "ses_touch")
	if err != nil {
		t.Fatalf("GetSession (after): %v", err)
	}

	if !after.LastSeenAt.Valid {
		t.Fatal("LastSeenAt should be valid after Touch")
	}
	if !after.LastSeenAt.Time.After(before.LastSeenAt.Time) {
		t.Errorf("Touch did not advance LastSeenAt: before=%v after=%v", before.LastSeenAt.Time, after.LastSeenAt.Time)
	}

	// Every other field must be unchanged by Touch.
	if after.Agent != before.Agent {
		t.Errorf("Touch changed Agent: %q -> %q", before.Agent, after.Agent)
	}
	if after.ProjectID != before.ProjectID {
		t.Errorf("Touch changed ProjectID: %q -> %q", before.ProjectID, after.ProjectID)
	}
	if after.Branch != before.Branch {
		t.Errorf("Touch changed Branch: %+v -> %+v", before.Branch, after.Branch)
	}
	if after.Harness != before.Harness {
		t.Errorf("Touch changed Harness: %+v -> %+v", before.Harness, after.Harness)
	}
	if after.Status != before.Status {
		t.Errorf("Touch changed Status: %q -> %q", before.Status, after.Status)
	}
	if !after.StartedAt.Equal(before.StartedAt) {
		t.Errorf("Touch changed StartedAt: %v -> %v", before.StartedAt, after.StartedAt)
	}
}

func TestSessionStore_Touch_NotFound(t *testing.T) {
	sqlDB := newTestDB(t)
	store := NewSessionStore(sqlDB)
	ctx := context.Background()

	err := store.Touch(ctx, "does-not-exist")
	if err == nil {
		t.Fatal("expected error for touching a nonexistent session")
	}
}

// TestRegisterSession_WorktreeDistinctFromProjectIdentity is the end-to-end
// proof from the mom-7gy.4 acceptance criteria: a session registered from a
// git worktree checkout resolves project_id to the shared parent project
// (via the existing DetectProjectKeyWithFallback/ResolveLocalProject
// worktree-resolution logic), while its own `worktree` column still records
// the actual, worktree-specific path — proving the two are recorded
// distinctly rather than one masking the other.
func TestRegisterSession_WorktreeDistinctFromProjectIdentity(t *testing.T) {
	requireGit(t)

	dbPath := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Migrate(sqlDB, dbPath); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}

	localStore := NewLocalProjectStore(sqlDB)
	sessionStore := NewSessionStore(sqlDB)
	ctx := context.Background()

	parent := newTestRepo(t)

	parentProjectID, err := DetectProjectKeyWithFallback(ctx, localStore, parent)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback(parent): %v", err)
	}

	worktreeDir := filepath.Join(t.TempDir(), "worktree")
	cmd := exec.Command("git", "worktree", "add", "-q", worktreeDir, "HEAD")
	cmd.Dir = parent
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("git worktree add unavailable/failed in this environment: %v\n%s", err, out)
	}

	worktreeProjectID, err := DetectProjectKeyWithFallback(ctx, localStore, worktreeDir)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback(worktree): %v", err)
	}
	if worktreeProjectID != parentProjectID {
		t.Fatalf("worktree resolved to a different project id: %q != %q (parent)", worktreeProjectID, parentProjectID)
	}

	reg := SessionRegistration{
		ID:        "ses_worktree",
		Agent:     "claude",
		ProjectID: worktreeProjectID,
		Worktree:  worktreeDir,
		Harness:   "claude-code",
	}
	if err := sessionStore.RegisterSession(ctx, reg); err != nil {
		t.Fatalf("RegisterSession: %v", err)
	}

	got, err := sessionStore.GetSession(ctx, "ses_worktree")
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}

	if got.ProjectID != parentProjectID {
		t.Errorf("session ProjectID = %q, want shared parent project id %q", got.ProjectID, parentProjectID)
	}
	if !got.Worktree.Valid || got.Worktree.String != worktreeDir {
		t.Errorf("session Worktree = %+v, want valid %q", got.Worktree, worktreeDir)
	}
	if got.Worktree.String == got.ProjectID {
		t.Errorf("worktree path and project id should be distinct, both were %q", got.ProjectID)
	}
}
