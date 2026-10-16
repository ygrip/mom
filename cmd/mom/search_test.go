// search_test.go covers "mom search"'s mom-jko zero-result hint: a default
// (--status=latest) search that finds nothing should say so plainly when
// there really is nothing, but hint at a broader --status=all match when
// one exists (e.g. a memory still sitting in candidate status right after
// "mom remember", whose default --status defaults to candidate).
package main

import (
	"strings"
	"testing"
)

func TestSearch_NoMatches_PlainMessage(t *testing.T) {
	setupCLIEnv(t)

	_, stderr, err := runMom(t, "search", "zzznomatchingtermzzz")
	if err != nil {
		t.Fatalf("mom search: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stderr, "no matches found") {
		t.Errorf("mom search with no match at all: stderr = %q, want a plain \"no matches found\"", stderr)
	}
	if strings.Contains(stderr, "candidate/superseded") {
		t.Errorf("mom search with no match at all: stderr = %q, must not hint at broader matches that don't exist", stderr)
	}
}

func TestSearch_NoMatchesUnderLatest_HintsAtBroaderMatch(t *testing.T) {
	setupCLIEnv(t)

	rememberCandidate(t, "search-hint-1", "wombat migration plan", "kept for later")

	// The memory above is candidate-status (mom remember's default), so
	// the default --status=latest search finds nothing even though the
	// text is an exact match.
	stdout, stderr, err := runMom(t, "search", "wombat")
	if err != nil {
		t.Fatalf("mom search: %v (stderr=%q)", err, stderr)
	}
	if stdout != "" {
		t.Errorf("mom search (latest, no eligible match): stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "1 candidate/superseded memory") {
		t.Errorf("mom search (latest, candidate-only match): stderr = %q, want a broader-match hint mentioning 1 match", stderr)
	}
	if !strings.Contains(stderr, "--status=all") {
		t.Errorf("mom search (latest, candidate-only match): stderr = %q, want it to suggest --status=all", stderr)
	}

	// Widening the filter explicitly must actually surface the memory.
	stdout, stderr, err = runMom(t, "search", "wombat", "--status=all")
	if err != nil {
		t.Fatalf("mom search --status=all: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stdout, "search-hint-1") {
		t.Errorf("mom search --status=all: stdout = %q, want it to list search-hint-1", stdout)
	}
}

func TestSearch_ExplicitNonLatestStatus_NoMatches_NoHint(t *testing.T) {
	setupCLIEnv(t)

	// An explicit, already-broad status filter that itself finds nothing
	// must not claim a broader match exists — it already looked.
	_, stderr, err := runMom(t, "search", "zzznomatchingtermzzz", "--status=all")
	if err != nil {
		t.Fatalf("mom search --status=all: %v (stderr=%q)", err, stderr)
	}
	if !strings.Contains(stderr, "no matches found") || strings.Contains(stderr, "candidate/superseded") {
		t.Errorf("mom search --status=all with no match: stderr = %q, want a plain no-matches message", stderr)
	}
}

// TestSearch_LimitFlagOverridesDefault proves mom-pyg: `mom search --limit`
// actually changes the final number of results returned, not just the SQL
// candidate-fetch cap — internal/config.DefaultConfig's MaxMemories (5)
// would otherwise silently truncate every search to 5 regardless of what
// --limit asked for.
func TestSearch_LimitFlagOverridesDefault(t *testing.T) {
	setupCLIEnv(t)
	lowerMinimumScoreThreshold(t)

	const total = 15
	ids := make([]string, total)
	for i := 0; i < total; i++ {
		id := "search-limit-" + string(rune('a'+i))
		ids[i] = id
		if _, stderr, err := runMom(t, "remember",
			"--id", id,
			"--type", "decision",
			"--title", "alternator alternator",
			"--summary", "alternator alternator summary",
			"--status", "verified",
		); err != nil {
			t.Fatalf("mom remember %q: %v (stderr=%q)", id, err, stderr)
		}
	}

	countMatches := func(text string) int {
		n := 0
		for _, id := range ids {
			if strings.Contains(text, id) {
				n++
			}
		}
		return n
	}

	withLimit, stderr, err := runMom(t, "search", "alternator", "--limit", "15")
	if err != nil {
		t.Fatalf("mom search --limit=15: %v (stderr=%q)", err, stderr)
	}
	if got := countMatches(withLimit); got != total {
		t.Errorf("mom search --limit=15: want all %d seeded ids, got %d in:\n%s", total, got, withLimit)
	}

	withoutLimit, stderr, err := runMom(t, "search", "alternator")
	if err != nil {
		t.Fatalf("mom search (no --limit): %v (stderr=%q)", err, stderr)
	}
	if got := countMatches(withoutLimit); got != 5 {
		t.Errorf("mom search (no --limit): want the configured default (5) ids, got %d in:\n%s", got, withoutLimit)
	}

	if _, _, err := runMom(t, "search", "alternator", "--limit", "-1"); err == nil {
		t.Error("mom search --limit=-1: want an error, got none")
	}
}
