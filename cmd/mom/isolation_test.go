// isolation_test.go covers project isolation through the CLI commands, which
// read the database directly (no daemon): `mom context`, `mom search`, and
// `mom knows` for the project detected from the working directory, for an
// explicitly named project, and for "*".
//
// The scenario is the one seen live: standing in github.com/sample-org/project-alpha,
// `mom context` injected a convention recorded in
// github.com/sample-org/project-beta -- same organization -- because the
// memory carried a component and so fell back to an organization match.
package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"mom/internal/memory"
)

const (
	cliShareHub  = "github.com/sample-org/project-alpha"
	cliAffiliate = "github.com/sample-org/project-beta"
)

// setupShareHubEnv is setupCLIEnv with the working directory's origin remote
// set to project-alpha, reached through an ssh host alias on purpose: the project
// key detection must fold it onto the real host.
func setupShareHubEnv(t *testing.T) {
	t.Helper()
	setupCLIEnv(t)
	runGit(t, ".", "remote", "add", "origin", "git@github.com-personal:sample-org/project-alpha.git")
}

// seedIsolationMemories stores five equally relevant active memories that
// differ only in scope (see internal/daemon/isolation_test.go).
func seedIsolationMemories(t *testing.T) {
	t.Helper()
	sqlDB, err := openDB()
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer sqlDB.Close()

	store := memory.NewStore(sqlDB)
	add := func(id, projectID, org, component string) {
		t.Helper()
		m := &memory.Memory{
			ID: id, Type: memory.TypeConvention, Status: memory.StatusActive,
			Title: "sonar convention", Summary: "sonar convention summary for " + id,
		}
		if projectID != "" {
			m.ProjectID = sql.NullString{String: projectID, Valid: true}
		}
		if org != "" {
			m.Organization = sql.NullString{String: org, Valid: true}
		}
		if component != "" {
			m.Component = sql.NullString{String: component, Valid: true}
		}
		if err := store.Create(context.Background(), m); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	add("IS-LEAK", cliAffiliate, "sample-org", "project-beta-helper")
	add("IS-OTHER", cliAffiliate, "sample-org", "")
	add("IS-OWN", cliShareHub, "sample-org", "")
	add("IS-ORG", "", "sample-org", "")
	add("IS-GLOBAL", "", "", "")
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	stdout, stderr, err := runMom(t, args...)
	if err != nil {
		t.Fatalf("mom %s: %v (stderr=%q)", strings.Join(args, " "), err, stderr)
	}
	return stdout
}

func assertMentions(t *testing.T, what, output string, present, absent []string) {
	t.Helper()
	for _, id := range present {
		if !strings.Contains(output, id) {
			t.Errorf("%s: output is missing %s:\n%s", what, id, output)
		}
	}
	for _, id := range absent {
		if strings.Contains(output, id) {
			t.Errorf("%s: output contains %s, which is out of scope:\n%s", what, id, output)
		}
	}
}

func TestContextAndSearch_AreProjectIsolated(t *testing.T) {
	setupShareHubEnv(t)
	seedIsolationMemories(t)

	own := []string{"IS-OWN", "IS-ORG", "IS-GLOBAL"}
	foreign := []string{"IS-LEAK", "IS-OTHER"}

	assertMentions(t, "mom context", mustRun(t, "context", "sonar", "convention"), own, foreign)
	assertMentions(t, "mom search", mustRun(t, "search", "sonar", "convention"), own, foreign)
	assertMentions(t, "mom search --status=all", mustRun(t, "search", "--status=all", "sonar", "convention"), own, foreign)

	// --explain prints the score breakdown per memory id; the leaked memory
	// must not have been scored into the result at all.
	assertMentions(t, "mom context --explain", mustRun(t, "context", "--explain", "sonar", "convention"), own, foreign)
}

func TestContextAndSearch_ExplicitProjectIsThatProjectOnly(t *testing.T) {
	setupShareHubEnv(t)
	seedIsolationMemories(t)

	foreign := []string{"IS-LEAK", "IS-OTHER"}
	own := []string{"IS-OWN", "IS-ORG", "IS-GLOBAL"}

	for _, typed := range []string{"project-beta", "sample-org/project-beta", cliAffiliate} {
		assertMentions(t, "mom search --project "+typed,
			mustRun(t, "search", "--project", typed, "sonar", "convention"), foreign, own)
		assertMentions(t, "mom context --project "+typed,
			mustRun(t, "context", "--project", typed, "sonar", "convention"), foreign, own)
	}
}

func TestContextAndSearch_StarIsExplicitAllProjects(t *testing.T) {
	setupShareHubEnv(t)
	seedIsolationMemories(t)

	everything := []string{"IS-LEAK", "IS-OTHER", "IS-OWN", "IS-ORG", "IS-GLOBAL"}
	assertMentions(t, "mom search --project '*'",
		mustRun(t, "search", "--project", "*", "sonar", "convention"), everything, nil)
	assertMentions(t, "mom context --project '*'",
		mustRun(t, "context", "--project", "*", "sonar", "convention"), everything, nil)
}

func TestSearch_AmbiguousProjectIsRefusedWithCandidates(t *testing.T) {
	setupShareHubEnv(t)
	sqlDB, err := openDB()
	if err != nil {
		t.Fatal(err)
	}
	store := memory.NewStore(sqlDB)
	for id, key := range map[string]string{"AM-1": "github.com/ygrip/punakawan", "AM-2": "github.com/example-team/punakawan"} {
		if err := store.Create(context.Background(), &memory.Memory{
			ID: id, Type: memory.TypeDecision, Status: memory.StatusActive,
			ProjectID: sql.NullString{String: key, Valid: true},
			Title:     "gremlin", Summary: "gremlin summary",
		}); err != nil {
			t.Fatal(err)
		}
	}
	sqlDB.Close()

	for _, cmdName := range []string{"search", "context", "knows"} {
		args := []string{cmdName, "--project", "punakawan"}
		if cmdName != "knows" {
			args = append(args, "gremlin")
		}
		_, _, err := runMom(t, args...)
		if err == nil {
			t.Errorf("mom %s --project punakawan succeeded; an ambiguous project must be refused", cmdName)
			continue
		}
		for _, key := range []string{"github.com/ygrip/punakawan", "github.com/example-team/punakawan"} {
			if !strings.Contains(err.Error(), key) {
				t.Errorf("mom %s error %q does not name candidate %s", cmdName, err, key)
			}
		}
	}
}

func TestKnows_IsProjectScopedAndRefusesStar(t *testing.T) {
	setupShareHubEnv(t)
	seedIsolationMemories(t)

	assertMentions(t, "mom knows", mustRun(t, "knows", "--limit", "50"),
		[]string{"IS-OWN"}, []string{"IS-LEAK", "IS-OTHER", "IS-ORG", "IS-GLOBAL"})
	assertMentions(t, "mom knows --project project-beta",
		mustRun(t, "knows", "--limit", "50", "--project", "project-beta"),
		[]string{"IS-LEAK", "IS-OTHER"}, []string{"IS-OWN", "IS-ORG", "IS-GLOBAL"})

	_, _, err := runMom(t, "knows", "--project", "*")
	if err == nil || !strings.Contains(err.Error(), "only supported by search") {
		t.Fatalf(`mom knows --project '*' = %v, want it refused and pointed at search`, err)
	}
}

// TestRemember_RejectsAMemoryWithNoSummary is the write-path guard: cobra's
// required-flag check accepts --summary "" (the flag was set), so the store
// has to be the one to say no.
func TestRemember_RejectsAMemoryWithNoSummary(t *testing.T) {
	setupShareHubEnv(t)

	_, _, err := runMom(t, "remember", "--type", "learning", "--title", "an empty memory", "--summary", "")
	if err == nil || !strings.Contains(err.Error(), "summary is required") {
		t.Fatalf(`mom remember --summary "" = %v, want a "summary is required" error`, err)
	}
	if out := mustRun(t, "search", "--status=all", "empty", "memory"); strings.TrimSpace(out) != "" {
		t.Fatalf("a rejected remember left a row behind: %q", out)
	}
}
