package memory

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
)

func memoryIn(id, projectID string) *Memory {
	m := &Memory{
		ID:      id,
		Type:    TypeDecision,
		Status:  StatusActive,
		Title:   "title " + id,
		Summary: "summary " + id,
	}
	if projectID != "" {
		m.ProjectID = sql.NullString{String: projectID, Valid: true}
	}
	return m
}

func storedProjectID(t *testing.T, s *Store, id string) string {
	t.Helper()
	got, err := s.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("Get(%s): %v", id, err)
	}
	return got.ProjectID.String
}

func TestKnownProjectKeys_UnionsMemoriesAndTheRegistry(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, memoryIn("K1", "github.com/acme/alpha")); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, memoryIn("K2", "github.com/acme/alpha")); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, memoryIn("K3", "")); err != nil { // global: no key
		t.Fatal(err)
	}
	// A project the registry has seen but that holds no memory yet.
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO projects (id, project_key, organization, remote_url, first_seen_at, last_seen_at)
		VALUES ('github.com/acme/beta', 'github.com/acme/beta', 'acme', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	got, err := s.KnownProjectKeys(ctx)
	if err != nil {
		t.Fatalf("KnownProjectKeys: %v", err)
	}
	want := []string{"github.com/acme/alpha", "github.com/acme/beta"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("KnownProjectKeys = %v, want %v", got, want)
	}
}

func TestResolveProject(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	for id, key := range map[string]string{
		"R1": "github.com/ygrip/punakawan",
		"R2": "github.com/example-team/punakawan",
		"R3": "github.com/sample-org/project-alpha",
	} {
		if err := s.Create(ctx, memoryIn(id, key)); err != nil {
			t.Fatal(err)
		}
	}

	resolved, ambiguous, err := s.ResolveProject(ctx, "project-alpha")
	if err != nil || resolved != "github.com/sample-org/project-alpha" || len(ambiguous) != 0 {
		t.Fatalf("ResolveProject(project-alpha) = (%q, %v, %v), want the unique full key", resolved, ambiguous, err)
	}

	resolved, ambiguous, err = s.ResolveProject(ctx, "punakawan")
	if err != nil {
		t.Fatal(err)
	}
	if len(ambiguous) != 2 || resolved != "punakawan" {
		t.Fatalf("ResolveProject(punakawan) = (%q, %v), want it ambiguous between two owners", resolved, ambiguous)
	}

	resolved, ambiguous, err = s.ResolveProject(ctx, "git@github.com-personal:ygrip/punakawan.git")
	if err != nil || resolved != "github.com/ygrip/punakawan" || len(ambiguous) != 0 {
		t.Fatalf("ResolveProject(ssh alias remote) = (%q, %v, %v), want github.com/ygrip/punakawan", resolved, ambiguous, err)
	}
}

// TestCreate_ResolvesHostlessProjectAgainstKnownKeys is how the real
// database came to hold both "sample-org/project-beta" and
// "github.com/sample-org/project-beta": a memory recorded with an
// owner/repo project id, no host. The host is completed from the one known
// project it can mean, from github.com when nothing known says otherwise,
// and not at all when two known projects could be meant.
func TestCreate_ResolvesHostlessProjectAgainstKnownKeys(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.Create(ctx, memoryIn("H0", "github.com/sample-org/project-beta")); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, memoryIn("H1", "sample-org/project-beta")); err != nil {
		t.Fatalf("Create(host-less): %v", err)
	}
	if got, want := storedProjectID(t, s, "H1"), "github.com/sample-org/project-beta"; got != want {
		t.Errorf("host-less project id stored as %q, want it resolved to %q", got, want)
	}

	// A project mom has never seen: github.com, the host nothing known
	// contradicts. Left host-less, the repository would be a second project
	// the moment it is detected from its remote.
	if err := s.Create(ctx, memoryIn("H2", "acme/brand-new")); err != nil {
		t.Fatal(err)
	}
	if got, want := storedProjectID(t, s, "H2"), "github.com/acme/brand-new"; got != want {
		t.Errorf("unknown owner/repo stored as %q, want %q", got, want)
	}

	// Evidence on another host beats the github.com default.
	if err := s.Create(ctx, memoryIn("H2b", "gitlab.com/team/widgets")); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, memoryIn("H2c", "team/widgets")); err != nil {
		t.Fatal(err)
	}
	if got, want := storedProjectID(t, s, "H2c"), "gitlab.com/team/widgets"; got != want {
		t.Errorf("owner/repo known on gitlab.com stored as %q, want %q", got, want)
	}

	// Two hosts know the same owner/repo: ambiguous, so left as typed rather
	// than guessed onto one of them.
	for id, key := range map[string]string{"H3": "github.com/ygrip/widgets", "H4": "gitlab.com/ygrip/widgets"} {
		if err := s.Create(ctx, memoryIn(id, key)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Create(ctx, memoryIn("H5", "ygrip/widgets")); err != nil {
		t.Fatal(err)
	}
	if got := storedProjectID(t, s, "H5"); got != "ygrip/widgets" {
		t.Errorf("ambiguous host-less project id stored as %q, want it left as typed", got)
	}
}

func TestCreate_FoldsSSHAliasInProjectID(t *testing.T) {
	s := newTestStore(t)
	if err := s.Create(context.Background(), memoryIn("A1", "github.com-personal/ygrip/punakawan")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got, want := storedProjectID(t, s, "A1"), "github.com/ygrip/punakawan"; got != want {
		t.Errorf("ssh-alias project id stored as %q, want %q", got, want)
	}
}

func TestSupersede_ResolvesHostlessProjectToo(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if err := s.Create(ctx, memoryIn("S0", "github.com/sample-org/project-beta")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Supersede(ctx, "S0", memoryIn("S1", "sample-org/project-beta")); err != nil {
		t.Fatalf("Supersede: %v", err)
	}
	if got, want := storedProjectID(t, s, "S1"), "github.com/sample-org/project-beta"; got != want {
		t.Errorf("superseding memory's project id stored as %q, want %q", got, want)
	}
}

// --- blank content ----------------------------------------------------------

func TestCreate_RejectsBlankTitleOrSummary(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	cases := []struct {
		name, title, summary, wantErr string
	}{
		{"empty summary", "A real title", "", "summary is required"},
		{"whitespace summary", "A real title", "  \t\n", "summary is required"},
		{"empty title", "", "A real summary", "title is required"},
		{"whitespace title", "   ", "A real summary", "title is required"},
		{"both empty", "", "", "title is required"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := memoryIn("B-"+strings.ReplaceAll(c.name, " ", "-"), "")
			m.Title, m.Summary = c.title, c.summary
			err := s.Create(ctx, m)
			if err == nil {
				t.Fatal("Create accepted a memory with no content, want an error")
			}
			if !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("Create error = %q, want it to mention %q", err, c.wantErr)
			}
			if _, getErr := s.Get(ctx, m.ID); getErr == nil {
				t.Fatal("a rejected memory was nevertheless written")
			}
		})
	}
}

func TestSupersede_RejectsBlankSummaryAndLeavesTheOldMemoryActive(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if err := s.Create(ctx, memoryIn("SB0", "")); err != nil {
		t.Fatal(err)
	}

	replacement := memoryIn("SB1", "")
	replacement.Summary = " "
	if _, err := s.Supersede(ctx, "SB0", replacement); err == nil {
		t.Fatal("Supersede accepted a replacement with a blank summary")
	}
	old, err := s.Get(ctx, "SB0")
	if err != nil {
		t.Fatal(err)
	}
	if old.Status != StatusActive {
		t.Fatalf("a rejected supersession changed the old memory's status to %q", old.Status)
	}
}

func TestUpdate_CannotBlankAMemory(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if err := s.Create(ctx, memoryIn("U1", "")); err != nil {
		t.Fatal(err)
	}

	m, err := s.Get(ctx, "U1")
	if err != nil {
		t.Fatal(err)
	}
	m.Summary = "   "
	if err := s.Update(ctx, m); err == nil || !strings.Contains(err.Error(), "summary is required") {
		t.Fatalf("Update with a blank summary: err = %v, want a summary-is-required error", err)
	}
	got, err := s.Get(ctx, "U1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Summary != "summary U1" {
		t.Fatalf("a rejected update still changed the summary to %q", got.Summary)
	}
}
