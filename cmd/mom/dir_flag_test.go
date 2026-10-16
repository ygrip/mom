// dir_flag_test.go covers "mom search"/"mom remember"'s --dir flag: running
// project detection against an explicit directory instead of the process's
// own current working directory, the CLI-side fix for the MCP server's
// long-lived-process cwd mismatch (see internal/mcp/tools_cwd_scope_test.go).
package main

import (
	"strings"
	"testing"
)

// TestSearch_DirFlag_QueriesOtherDirsProject proves --dir makes project
// detection run against the named directory rather than the test process's
// own cwd: a memory remembered via "mom remember --dir <otherRepo>" is
// invisible to a plain search (different, cwd-detected local project) but
// found once "mom search --dir <otherRepo>" names that same directory.
func TestSearch_DirFlag_QueriesOtherDirsProject(t *testing.T) {
	setupCLIEnv(t)

	otherRepoDir := t.TempDir()
	runGit(t, otherRepoDir, "init")
	runGit(t, otherRepoDir, "-c", "user.email=mom-test@example.com", "-c", "user.name=mom-test",
		"commit", "--allow-empty", "-m", "init")

	if _, stderr, err := runMom(t, "remember",
		"--dir", otherRepoDir,
		"--id", "D720",
		"--type", "decision",
		"--title", "walrus tusk armor",
		"--summary", "walrus tusk armor summary",
		"--status", "active",
		"--confidence", "verified",
		"--importance", "critical",
	); err != nil {
		t.Fatalf("mom remember --dir %s: unexpected error: %v (stderr=%q)", otherRepoDir, err, stderr)
	}

	plain, stderr, err := runMom(t, "search", "walrus", "tusk")
	if err != nil {
		t.Fatalf("mom search (no --dir): unexpected error: %v (stderr=%q)", err, stderr)
	}
	if strings.Contains(plain, "D720") {
		t.Fatalf("mom search (no --dir): stdout = %q, must not find a memory scoped to a different directory's project", plain)
	}

	overridden, stderr, err := runMom(t, "search", "--dir", otherRepoDir, "walrus", "tusk")
	if err != nil {
		t.Fatalf("mom search --dir %s: unexpected error: %v (stderr=%q)", otherRepoDir, err, stderr)
	}
	if !strings.Contains(overridden, "D720") {
		t.Fatalf("mom search --dir %s: stdout = %q, want it to find D720", otherRepoDir, overridden)
	}
}
