package main

import (
	"strings"
	"testing"
)

func TestProjectMergeCLIRequiresApply(t *testing.T) {
	setupCLIEnv(t)
	database, err := openDB()
	if err != nil {
		t.Fatal(err)
	}
	const source = "github.com-personal/owner/repo"
	const destination = "github.com/owner/repo"
	if _, err := database.Exec(`INSERT INTO memories(id, type, status, project_id, title, summary)
		VALUES ('D-merge-cli', 'decision', 'verified', ?, 'Keep this decision', 'Keep this decision')`, source); err != nil {
		database.Close()
		t.Fatal(err)
	}
	database.Close()
	out, stderr, err := runMom(t, "project", "merge", "--from", source, "--into", destination)
	if err != nil {
		t.Fatalf("preview: %v (%s)", err, stderr)
	}
	if !strings.Contains(out, "Dry run: no records moved") || !strings.Contains(out, "memories: 1") {
		t.Fatalf("unexpected preview: %s", out)
	}
	out, _, err = runMom(t, "get", "D-merge-cli")
	if err != nil || !strings.Contains(out, source) {
		t.Fatalf("preview modified memory: %s (%v)", out, err)
	}
	out, stderr, err = runMom(t, "project", "merge", "--from", source, "--into", destination, "--apply")
	if err != nil {
		t.Fatalf("apply: %v (%s)", err, stderr)
	}
	if !strings.Contains(out, "Merged into "+destination) || !strings.Contains(out, "Backup:") {
		t.Fatalf("unexpected apply: %s", out)
	}
	out, _, err = runMom(t, "get", "D-merge-cli")
	if err != nil || !strings.Contains(out, destination) || strings.Contains(out, source) {
		t.Fatalf("memory not migrated: %s (%v)", out, err)
	}
}

func TestProjectMergeCLIRejectsMissingSelection(t *testing.T) {
	setupCLIEnv(t)
	if _, _, err := runMom(t, "project", "merge"); err == nil {
		t.Fatal("expected explicit project selection")
	}
}
