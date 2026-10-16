// context_explain_test.go covers bd task mom-bbw.15 "mom context --explain":
// it proves the debug breakdown's printed factors are exactly the ones that
// produced the printed CompositeScore (the issue's acceptance criterion
// "breakdown factors multiply to the reported final score"), end to end
// through the real CLI, and that the output format is stable/parseable.
package main

import (
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"mom/internal/config"
)

// lowerMinimumScoreThreshold writes a config.toml with minimum_score = 0
// into the current (test-scoped) XDG data dir, overriding the default 0.55
// floor (internal/config.DefaultConfig). This test seeds only a single
// memory into an otherwise-empty corpus, so SQLite's bm25() IDF term is
// naturally tiny (a term that appears in "all" documents statistically
// looks uninformative) and the resulting LexicalRelevance would otherwise
// sit far below the default floor and get dropped before ever reaching
// --explain's output — a corpus-size artifact of BM25, unrelated to
// whether --explain itself works. Setting minimum_score to 0 removes that
// confound so the test can focus purely on the explain output format and
// the multiply-check.
func lowerMinimumScoreThreshold(t *testing.T) {
	t.Helper()

	paths, err := config.ResolvePaths()
	if err != nil {
		t.Fatalf("config.ResolvePaths: %v", err)
	}
	if err := os.MkdirAll(paths.DataDir, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", paths.DataDir, err)
	}
	const toml = "[context]\nminimum_score = 0.0\n"
	if err := os.WriteFile(paths.ConfigPath, []byte(toml), 0o600); err != nil {
		t.Fatalf("write %q: %v", paths.ConfigPath, err)
	}
}

// TestContext_Explain_FactorsMultiplyToScore seeds a memory via "remember",
// runs "mom context --explain <query>" against it, and parses the printed
// block to confirm lexical x scope x confidence x status x importance x
// recency equals the printed score (within a small floating-point epsilon).
func TestContext_Explain_FactorsMultiplyToScore(t *testing.T) {
	setupCLIEnv(t)
	lowerMinimumScoreThreshold(t)

	stdout, stderr, err := runMom(t, "remember",
		"--id", "D041",
		"--type", "decision",
		"--title", "Use RemoteWebDriver for Selenium grid",
		"--summary", "Remote driver selection for Selenium grid work",
		"--status", "active",
		"--confidence", "verified",
		"--importance", "high",
	)
	if err != nil {
		t.Fatalf("mom remember: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if got := strings.TrimSpace(stdout); got != "D041" {
		t.Fatalf("mom remember: stdout = %q, want %q", got, "D041")
	}

	stdout, stderr, err = runMom(t, "context", "--explain", "selenium", "grid")
	if err != nil {
		t.Fatalf("mom context --explain: unexpected error: %v (stderr=%q)", err, stderr)
	}

	blocks := parseExplainOutput(t, stdout)
	if len(blocks) == 0 {
		t.Fatalf("mom context --explain: got no parsed blocks, stdout:\n%s", stdout)
	}

	found := false
	for _, b := range blocks {
		if b.id != "D041" {
			continue
		}
		found = true

		product := b.lexical * b.scope * b.confidence * b.status * b.importance * b.recency
		const epsilon = 1e-6
		if math.Abs(product-b.score) > epsilon {
			t.Errorf("D041: factors %.4f x %.4f x %.4f x %.4f x %.4f x %.4f = %.6f, want score %.4f",
				b.lexical, b.scope, b.confidence, b.status, b.importance, b.recency, product, b.score)
		}
	}
	if !found {
		t.Fatalf("mom context --explain: D041 block not found, stdout:\n%s", stdout)
	}
}

// TestContext_Explain_EmptyDB_ReturnsCleanly proves --explain follows the
// same zero-result convention as plain "mom context": clean stdout, a note
// on stderr, no error.
func TestContext_Explain_EmptyDB_ReturnsCleanly(t *testing.T) {
	setupCLIEnv(t)

	stdout, stderr, err := runMom(t, "context", "--explain", "fix", "the", "selenium", "grid")
	if err != nil {
		t.Fatalf("mom context --explain: unexpected error: %v (stderr=%q)", err, stderr)
	}
	if stdout != "" {
		t.Errorf("mom context --explain on empty DB: stdout = %q, want empty", stdout)
	}
	if stderr == "" {
		t.Errorf("mom context --explain on empty DB: stderr = %q, want a no-results note", stderr)
	}
}

type explainBlock struct {
	id                                                      string
	score                                                   float64
	lexical, scope, confidence, status, importance, recency float64
}

// parseExplainOutput parses the fixed "mom context --explain" format:
//
//	<ID>
//	score: <n>
//	  lexical:    <n>
//	  scope:      <n>
//	  confidence: <n>
//	  status:     <n>
//	  importance: <n>
//	  recency:    <n>
//
// with blank lines separating blocks.
func parseExplainOutput(t *testing.T, out string) []explainBlock {
	t.Helper()

	var blocks []explainBlock
	var cur *explainBlock

	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		switch {
		case !strings.Contains(trimmed, ":"):
			if cur != nil {
				blocks = append(blocks, *cur)
			}
			cur = &explainBlock{id: trimmed}
		case strings.HasPrefix(trimmed, "score:"):
			cur.score = parseFloatField(t, trimmed, "score:")
		case strings.HasPrefix(trimmed, "lexical:"):
			cur.lexical = parseFloatField(t, trimmed, "lexical:")
		case strings.HasPrefix(trimmed, "scope:"):
			cur.scope = parseFloatField(t, trimmed, "scope:")
		case strings.HasPrefix(trimmed, "confidence:"):
			cur.confidence = parseFloatField(t, trimmed, "confidence:")
		case strings.HasPrefix(trimmed, "status:"):
			cur.status = parseFloatField(t, trimmed, "status:")
		case strings.HasPrefix(trimmed, "importance:"):
			cur.importance = parseFloatField(t, trimmed, "importance:")
		case strings.HasPrefix(trimmed, "recency:"):
			cur.recency = parseFloatField(t, trimmed, "recency:")
		default:
			t.Fatalf("parseExplainOutput: unrecognized line %q", line)
		}
	}
	if cur != nil {
		blocks = append(blocks, *cur)
	}
	return blocks
}

func parseFloatField(t *testing.T, line, prefix string) float64 {
	t.Helper()
	val := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	f, err := strconv.ParseFloat(val, 64)
	if err != nil {
		t.Fatalf("parseFloatField: cannot parse %q as float: %v", line, err)
	}
	return f
}
