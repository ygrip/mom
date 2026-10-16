// lifecycle_test.go covers "mom invalidate", "mom update", and "mom
// delete" the same pragmatic, integration-style way cli_test.go covers
// remember/get/history/supersede: real Cobra command tree, real throwaway
// git repo + HOME, no daemon. setupCLIEnv/runMom/runGit are shared helpers
// defined in cli_test.go.
package main

import (
	"strings"
	"testing"
)

// TestInvalidate_RoundTrip proves "mom invalidate" transitions a memory to
// invalidated and records the given --reason as evidence.
func TestInvalidate_RoundTrip(t *testing.T) {
	setupCLIEnv(t)

	_, stderr, err := runMom(t, "remember",
		"--id", "D700",
		"--type", "decision",
		"--title", "Wrong decision",
		"--summary", "Turned out to be wrong",
		"--status", "active",
	)
	if err != nil {
		t.Fatalf("mom remember: unexpected error: %v (stderr=%q)", err, stderr)
	}

	stdout, stderr, err := runMom(t, "invalidate", "D700", "--reason", "proven wrong by later testing")
	if err != nil {
		t.Fatalf("mom invalidate: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "invalidated") {
		t.Errorf("mom invalidate: stdout = %q, want it to mention invalidated", stdout)
	}

	stdout, stderr, err = runMom(t, "get", "D700")
	if err != nil {
		t.Fatalf("mom get D700: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "status:     invalidated") {
		t.Errorf("mom get D700: want status invalidated, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "proven wrong by later testing") {
		t.Errorf("mom get D700: want the invalidation reason in evidence, got:\n%s", stdout)
	}
}

// TestInvalidate_IllegalTransition_ReturnsError proves invalidating a
// memory whose current status has no legal edge to invalidated (e.g. an
// already-superseded one) returns a real error and leaves the status
// unchanged.
func TestInvalidate_IllegalTransition_ReturnsError(t *testing.T) {
	setupCLIEnv(t)

	_, stderr, err := runMom(t, "remember",
		"--id", "D701",
		"--type", "decision",
		"--title", "Already superseded",
		"--summary", "Terminal status",
		"--status", "superseded",
	)
	if err != nil {
		t.Fatalf("mom remember: unexpected error: %v (stderr=%q)", err, stderr)
	}

	_, _, err = runMom(t, "invalidate", "D701")
	if err == nil {
		t.Fatal("mom invalidate on a superseded memory: want error, got nil")
	}

	stdout, _, err := runMom(t, "get", "D701")
	if err != nil {
		t.Fatalf("mom get D701: unexpected error: %v", err)
	}
	if !strings.Contains(stdout, "status:     superseded") {
		t.Errorf("mom get D701: status should remain superseded, got:\n%s", stdout)
	}
}

// TestUpdate_ChangesOnlyGivenFields proves "mom update" only changes the
// flags explicitly passed, leaving everything else (including status)
// untouched.
func TestUpdate_ChangesOnlyGivenFields(t *testing.T) {
	setupCLIEnv(t)

	_, stderr, err := runMom(t, "remember",
		"--id", "D702",
		"--type", "decision",
		"--title", "Old title",
		"--summary", "Old summary",
		"--status", "active",
	)
	if err != nil {
		t.Fatalf("mom remember: unexpected error: %v (stderr=%q)", err, stderr)
	}

	stdout, stderr, err := runMom(t, "update", "D702", "--title", "New title")
	if err != nil {
		t.Fatalf("mom update: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "updated") {
		t.Errorf("mom update: stdout = %q, want it to mention updated", stdout)
	}

	stdout, _, err = runMom(t, "get", "D702")
	if err != nil {
		t.Fatalf("mom get D702: unexpected error: %v", err)
	}
	if !strings.Contains(stdout, "title:      New title") {
		t.Errorf("mom get D702: want new title, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "summary:    Old summary") {
		t.Errorf("mom get D702: want summary unchanged, got:\n%s", stdout)
	}
	if !strings.Contains(stdout, "status:     active") {
		t.Errorf("mom get D702: want status unchanged, got:\n%s", stdout)
	}
}

// TestUpdate_NoFlags_ReturnsError proves "mom update <id>" with no
// correction flags is rejected rather than silently doing nothing.
func TestUpdate_NoFlags_ReturnsError(t *testing.T) {
	setupCLIEnv(t)

	_, stderr, err := runMom(t, "remember",
		"--id", "D703",
		"--type", "decision",
		"--title", "t",
		"--summary", "s",
	)
	if err != nil {
		t.Fatalf("mom remember: unexpected error: %v (stderr=%q)", err, stderr)
	}

	_, _, err = runMom(t, "update", "D703")
	if err == nil {
		t.Fatal("mom update with no flags: want error, got nil")
	}
}

// TestDelete_RequiresYes_ReturnsError proves "mom delete <id>" without
// --yes refuses and leaves the memory in place.
func TestDelete_RequiresYes_ReturnsError(t *testing.T) {
	setupCLIEnv(t)

	_, stderr, err := runMom(t, "remember",
		"--id", "D704",
		"--type", "decision",
		"--title", "t",
		"--summary", "s",
	)
	if err != nil {
		t.Fatalf("mom remember: unexpected error: %v (stderr=%q)", err, stderr)
	}

	_, _, err = runMom(t, "delete", "D704")
	if err == nil {
		t.Fatal("mom delete without --yes: want error, got nil")
	}

	_, _, err = runMom(t, "get", "D704")
	if err != nil {
		t.Fatalf("mom get D704 after refused delete: want it to still exist, got error: %v", err)
	}
}

// TestDelete_RemovesMemory proves "mom delete <id> --yes" permanently
// removes the memory.
func TestDelete_RemovesMemory(t *testing.T) {
	setupCLIEnv(t)

	_, stderr, err := runMom(t, "remember",
		"--id", "D705",
		"--type", "decision",
		"--title", "Mistake",
		"--summary", "Should never have been created",
	)
	if err != nil {
		t.Fatalf("mom remember: unexpected error: %v (stderr=%q)", err, stderr)
	}

	stdout, stderr, err := runMom(t, "delete", "D705", "--yes")
	if err != nil {
		t.Fatalf("mom delete --yes: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "deleted") {
		t.Errorf("mom delete: stdout = %q, want it to mention deleted", stdout)
	}

	_, _, err = runMom(t, "get", "D705")
	if err == nil {
		t.Fatal("mom get D705 after delete: want error (not found), got nil")
	}
}
