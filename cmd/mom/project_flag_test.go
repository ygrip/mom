// project_flag_test.go covers "mom search"/"mom context"'s --project flag:
// querying a project other than the one detected from the current working
// directory, and "mom project list" surfacing that other project.
package main

import (
	"strings"
	"testing"
)

// rememberActiveMemoryForProject records one active/verified/critical
// memory explicitly scoped to projectKey (via "mom remember --project"),
// regardless of the current working directory's own detected project —
// mirroring rememberActiveMemory's (project_test.go) recipe for reliably
// clearing the real production MinimumScore.
func rememberActiveMemoryForProject(t *testing.T, id, projectKey, term string) {
	t.Helper()
	if _, stderr, err := runMom(t, "remember",
		"--id", id,
		"--type", "decision",
		"--title", term+" "+term,
		"--summary", term+" "+term+" summary",
		"--project", projectKey,
		"--status", "active",
		"--confidence", "verified",
		"--importance", "critical",
	); err != nil {
		t.Fatalf("mom remember %s: unexpected error: %v (stderr=%q)", id, err, stderr)
	}
}

// TestSearch_ProjectFlag_QueriesOtherProject proves --project overrides the
// cwd-detected project for "mom search": a memory scoped to a project other
// than the current one is invisible to a plain search, but found once
// --project names it.
func TestSearch_ProjectFlag_QueriesOtherProject(t *testing.T) {
	setupCLIEnv(t)
	const otherProject = "github.com/acme/other-repo"

	rememberActiveMemoryForProject(t, "D700", otherProject, "kraken tentacle")

	plain, stderr, err := runMom(t, "search", "kraken", "tentacle")
	if err != nil {
		t.Fatalf("mom search (no --project): unexpected error: %v (stderr=%q)", err, stderr)
	}
	if strings.Contains(plain, "D700") {
		t.Fatalf("mom search (no --project): stdout = %q, must not find a memory scoped to a different project", plain)
	}

	overridden, stderr, err := runMom(t, "search", "--project", otherProject, "kraken", "tentacle")
	if err != nil {
		t.Fatalf("mom search --project %s: unexpected error: %v (stderr=%q)", otherProject, err, stderr)
	}
	if !strings.Contains(overridden, "D700") {
		t.Fatalf("mom search --project %s: stdout = %q, want it to find D700", otherProject, overridden)
	}
}

// TestContext_ProjectFlag_QueriesOtherProject is TestSearch_ProjectFlag_
// QueriesOtherProject's counterpart for "mom context".
func TestContext_ProjectFlag_QueriesOtherProject(t *testing.T) {
	setupCLIEnv(t)
	const otherProject = "github.com/acme/other-repo"

	rememberActiveMemoryForProject(t, "D701", otherProject, "narwhal tusk")

	_, stderr, err := runMom(t, "context", "narwhal", "tusk")
	if err != nil {
		t.Fatalf("mom context (no --project): unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stderr, "no relevant memory context found") {
		t.Fatalf("mom context (no --project): stderr = %q, want a zero-result note (different project)", stderr)
	}

	stdout, stderr, err := runMom(t, "context", "--project", otherProject, "narwhal", "tusk")
	if err != nil {
		t.Fatalf("mom context --project %s: unexpected error: %v (stderr=%q)", otherProject, err, stderr)
	}
	if !strings.Contains(stdout, "D701") {
		t.Fatalf("mom context --project %s: stdout = %q, want it to include D701", otherProject, stdout)
	}
}

// TestSearch_ProjectFlag_SuggestsCloseMatchOnTypo proves "mom search
// --project <typo>" suggests the closest real project key instead of just
// reporting no matches, when --project is a near-miss of an existing one.
func TestSearch_ProjectFlag_SuggestsCloseMatchOnTypo(t *testing.T) {
	setupCLIEnv(t)
	const realProject = "github.com/acme/punakawan"

	rememberActiveMemoryForProject(t, "D710", realProject, "gremlin goblin")

	_, stderr, err := runMom(t, "search", "--project", "punokawan", "gremlin", "goblin")
	if err != nil {
		t.Fatalf("mom search --project punokawan: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stderr, "did you mean") || !strings.Contains(stderr, realProject) {
		t.Fatalf("mom search --project punokawan: stderr = %q, want a \"did you mean %s\" hint", stderr, realProject)
	}
}

// TestContext_ProjectFlag_SuggestsCloseMatchOnTypo is
// TestSearch_ProjectFlag_SuggestsCloseMatchOnTypo's counterpart for "mom
// context".
func TestContext_ProjectFlag_SuggestsCloseMatchOnTypo(t *testing.T) {
	setupCLIEnv(t)
	const realProject = "github.com/acme/punakawan"

	rememberActiveMemoryForProject(t, "D711", realProject, "sprocket widget")

	_, stderr, err := runMom(t, "context", "--project", "punokawan", "sprocket", "widget")
	if err != nil {
		t.Fatalf("mom context --project punokawan: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stderr, "did you mean") || !strings.Contains(stderr, realProject) {
		t.Fatalf("mom context --project punokawan: stderr = %q, want a \"did you mean %s\" hint", stderr, realProject)
	}
}

// TestProjectList_ReflectsMemoryScopes proves "mom project list" surfaces
// every distinct project_id found among stored memories, including one
// remembered under an explicit --project unrelated to the cwd-detected
// project.
func TestProjectList_ReflectsMemoryScopes(t *testing.T) {
	setupCLIEnv(t)
	const otherProject = "github.com/acme/other-repo"

	rememberActiveMemoryForProject(t, "D702", otherProject, "octopus ink")

	stdout, stderr, err := runMom(t, "project", "list")
	if err != nil {
		t.Fatalf("mom project list: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, otherProject) {
		t.Fatalf("mom project list: stdout = %q, want it to include %q", stdout, otherProject)
	}
}
