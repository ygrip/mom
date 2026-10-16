package main

import (
	"strings"
	"testing"
)

func TestKnows_DefaultsFiltersAndPagination(t *testing.T) {
	setupCLIEnv(t)
	for i, status := range []string{"candidate", "verified", "active", "superseded", "deprecated", "invalidated"} {
		id := "M" + string(rune('1'+i))
		if _, stderr, err := runMom(t, "remember", "--id", id, "--type", "learning", "--title", "Title "+id, "--summary", "Summary "+id, "--status", status); err != nil {
			t.Fatalf("remember %s: %v (stderr=%s)", id, err, stderr)
		}
	}
	stdout, stderr, err := runMom(t, "knows")
	if err != nil {
		t.Fatalf("mom knows: %v (stderr=%q)", err, stderr)
	}
	if strings.Count(stdout, "[") != 5 || !strings.Contains(stdout, "next_page: ") {
		t.Fatalf("mom knows output = %q", stdout)
	}
	next := tokenLine(t, stdout, "next_page: ")
	second, stderr, err := runMom(t, "knows", "--page-token", next)
	if err != nil || strings.Count(second, "[") != 1 || !strings.Contains(second, "previous_page: ") {
		t.Fatalf("mom knows next = %q, err=%v, stderr=%q", second, err, stderr)
	}
	previous := tokenLine(t, second, "previous_page: ")
	back, stderr, err := runMom(t, "knows", "--page-token", previous)
	if err != nil || back != stdout {
		t.Fatalf("mom knows previous = %q, want %q; err=%v stderr=%q", back, stdout, err, stderr)
	}
	filtered, stderr, err := runMom(t, "knows", "--status", "candidate")
	if err != nil || strings.Count(filtered, "[") != 1 || !strings.Contains(filtered, "[candidate]") {
		t.Fatalf("mom knows status = %q, err=%v stderr=%q", filtered, err, stderr)
	}
	if _, _, err := runMom(t, "knows", "--status", "bogus"); err == nil {
		t.Fatal("mom knows invalid status: want error")
	}
	if _, _, err := runMom(t, "knows", "--page-token", next, "--limit", "5"); err == nil {
		t.Fatal("mom knows conflicting flags: want error")
	}
}

func TestKnows_EmptyPrintsSuccessMessage(t *testing.T) {
	setupCLIEnv(t)
	stdout, stderr, err := runMom(t, "knows")
	if err != nil || stderr != "" || stdout != "No memories found.\n" {
		t.Fatalf("mom knows empty = stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
}

func tokenLine(t *testing.T, output, prefix string) string {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, prefix) {
			return strings.TrimPrefix(line, prefix)
		}
	}
	t.Fatalf("missing %q in %q", prefix, output)
	return ""
}
