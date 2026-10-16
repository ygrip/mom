// candidates_test.go covers bd task mom-u2z.5 ("mom candidates", "mom
// candidate approve/reject"), exercised through the real Cobra command
// tree exactly like cli_test.go's other commands.
package main

import (
	"context"
	"strings"
	"testing"

	"mom/internal/config"
	"mom/internal/db"
	"mom/internal/memory"
)

// rememberCandidate creates a candidate memory with the given id/title and
// one evidence string, via the real "mom remember" command (whose default
// --status is already "candidate").
func rememberCandidate(t *testing.T, id, title, evidence string) {
	t.Helper()
	if _, stderr, err := runMom(t, "remember",
		"--id", id,
		"--type", "decision",
		"--title", title,
		"--summary", title+" summary",
		"--evidence", evidence,
	); err != nil {
		t.Fatalf("mom remember %q: %v (stderr=%q)", id, err, stderr)
	}
}

// getMemory opens the same DB the CLI just wrote to and fetches m by id,
// for asserting on status/evidence directly rather than re-parsing CLI
// output.
func getMemory(t *testing.T, id string) *memory.Memory {
	t.Helper()

	paths, err := config.NewPaths()
	if err != nil {
		t.Fatalf("resolve mom paths: %v", err)
	}
	sqlDB, err := db.Open(paths.DBPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer sqlDB.Close()

	store := memory.NewStore(sqlDB)
	m, err := store.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("Get(%q): %v", id, err)
	}
	return m
}

func TestCandidates_ListsScopeAndEvidence(t *testing.T) {
	setupCLIEnv(t)

	rememberCandidate(t, "cand-list-1", "candidate one", "we intentionally kept the retry loop")

	stdout, stderr, err := runMom(t, "candidates")
	if err != nil {
		t.Fatalf("mom candidates: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "cand-list-1") {
		t.Errorf("mom candidates: stdout = %q, want it to mention the candidate id", stdout)
	}
	if !strings.Contains(stdout, "candidate one") {
		t.Errorf("mom candidates: stdout = %q, want it to mention the title", stdout)
	}
	if !strings.Contains(stdout, "we intentionally kept the retry loop") {
		t.Errorf("mom candidates: stdout = %q, want it to show the evidence", stdout)
	}
	if !strings.Contains(stdout, "project") {
		t.Errorf("mom candidates: stdout = %q, want it to show a scope level (project)", stdout)
	}
}

func TestCandidates_EmptyList(t *testing.T) {
	setupCLIEnv(t)

	stdout, stderr, err := runMom(t, "candidates")
	if err != nil {
		t.Fatalf("mom candidates: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "No candidates") {
		t.Errorf("mom candidates on empty DB: stdout = %q, want a no-candidates note", stdout)
	}
}

func TestCandidateApprove_PromotesToVerifiedAndActive(t *testing.T) {
	setupCLIEnv(t)

	rememberCandidate(t, "cand-approve-1", "candidate to approve", "root cause was a stale cache")

	if _, stderr, err := runMom(t, "candidate", "approve", "cand-approve-1"); err != nil {
		t.Fatalf("mom candidate approve: %v (stderr=%q)", err, stderr)
	}

	m := getMemory(t, "cand-approve-1")
	if m.Status != memory.StatusActive {
		t.Errorf("after approve: status = %q, want %q", m.Status, memory.StatusActive)
	}
}

func TestCandidateReject_TransitionsWithoutDeletingEvidence(t *testing.T) {
	setupCLIEnv(t)

	rememberCandidate(t, "cand-reject-1", "candidate to reject", "this failed because of a flaky test")

	before := getMemory(t, "cand-reject-1")
	if len(before.Evidence) != 1 {
		t.Fatalf("seed: evidence = %v, want exactly 1 entry before reject", before.Evidence)
	}

	if _, stderr, err := runMom(t, "candidate", "reject", "cand-reject-1"); err != nil {
		t.Fatalf("mom candidate reject: %v (stderr=%q)", err, stderr)
	}

	after := getMemory(t, "cand-reject-1")
	if after.Status != memory.StatusInvalidated {
		t.Errorf("after reject: status = %q, want %q", after.Status, memory.StatusInvalidated)
	}
	if len(after.Evidence) != len(before.Evidence) {
		t.Errorf("after reject: evidence = %v, want unchanged from %v", after.Evidence, before.Evidence)
	}
}

func TestCandidateApprove_NonexistentID_FailsCleanly(t *testing.T) {
	setupCLIEnv(t)

	_, stderr, err := runMom(t, "candidate", "approve", "does-not-exist")
	if err == nil {
		t.Fatalf("mom candidate approve does-not-exist: want error, got none (stderr=%q)", stderr)
	}
}

func TestCandidateReject_NonexistentID_FailsCleanly(t *testing.T) {
	setupCLIEnv(t)

	_, stderr, err := runMom(t, "candidate", "reject", "does-not-exist")
	if err == nil {
		t.Fatalf("mom candidate reject does-not-exist: want error, got none (stderr=%q)", stderr)
	}
}

func TestCandidateApprove_AlreadyActive_FailsCleanly(t *testing.T) {
	setupCLIEnv(t)

	rememberCandidate(t, "cand-double-1", "already active candidate", "we intentionally kept it")
	if _, stderr, err := runMom(t, "candidate", "approve", "cand-double-1"); err != nil {
		t.Fatalf("mom candidate approve (first): %v (stderr=%q)", err, stderr)
	}

	// A second approve on an already-active memory has no legal
	// active->verified edge (see lifecycle.go), so it must fail cleanly
	// rather than silently corrupting status.
	if _, stderr, err := runMom(t, "candidate", "approve", "cand-double-1"); err == nil {
		t.Fatalf("mom candidate approve (second, already active): want error, got none (stderr=%q)", stderr)
	}
}
