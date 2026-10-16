// bench_test.go covers mom-5we.11 ("Performance benchmarks",
// MOM_IMPLEMENTATION_PLAN_v2.md §19/§39)'s "project detection" stage.
//
// Unlike the other §39 stages, project detection has no meaningful
// memory-count axis to scale — DetectProjectKey shells out to `git
// rev-parse`/`git remote get-url` against exactly one repository regardless
// of how many memories Mom has stored, so this benchmark is not
// parameterized by corpus size (100/1k/10k/100k), just measured as-is: the
// per-call cost of the two `git` subprocess invocations DetectProjectKey
// makes.
//
// Run:
//
//	go test ./internal/project/... -bench=. -benchmem -run=^$
package project

import (
	"os"
	"os/exec"
	"testing"
)

// requireGitB/runGitB mirror requireGit/runGit (fallback_test.go) for
// *testing.B, whose TempDir/Skip/Fatalf are not assignable to the
// *testing.T parameter those helpers declare.
func requireGitB(b *testing.B) {
	b.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		b.Skip("git binary not available")
	}
}

func runGitB(b *testing.B, dir string, args ...string) {
	b.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=mom-bench",
		"GIT_AUTHOR_EMAIL=mom-bench@example.com",
		"GIT_COMMITTER_NAME=mom-bench",
		"GIT_COMMITTER_EMAIL=mom-bench@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		b.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// BenchmarkDetectProjectKey measures DetectProjectKey's per-call cost
// against a real git repository with an origin remote configured.
func BenchmarkDetectProjectKey(b *testing.B) {
	requireGitB(b)

	dir := b.TempDir()
	runGitB(b, dir, "init", "-q")
	runGitB(b, dir, "remote", "add", "origin", "git@github.com:ygrip/testara.git")

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := DetectProjectKey(dir); err != nil {
			b.Fatalf("DetectProjectKey: %v", err)
		}
	}
}
