package project

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mom/internal/db"
)

// requireGit skips the test if the git binary is unavailable.
func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
}

// runGit runs a git command in dir, failing the test on error.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=mom-test",
		"GIT_AUTHOR_EMAIL=mom-test@example.com",
		"GIT_COMMITTER_NAME=mom-test",
		"GIT_COMMITTER_EMAIL=mom-test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// newTestRepo creates a fresh git repo (no remote) with a single commit,
// under a new temp directory, and returns its path.
//
// The commit message includes dir itself, which is unique per call, so
// that two repos created back-to-back (same author/committer identity,
// same second-resolution timestamp, otherwise identical empty commit)
// still produce distinct root commit hashes instead of colliding.
func newTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "initial commit for "+dir)
	return dir
}

func TestGitFingerprint_StableAndNonEmpty(t *testing.T) {
	requireGit(t)
	dir := newTestRepo(t)

	fp1, err := GitFingerprint(dir)
	if err != nil {
		t.Fatalf("GitFingerprint(%q) returned error: %v", dir, err)
	}
	if fp1 == "" {
		t.Fatal("GitFingerprint returned empty fingerprint with no error")
	}

	fp2, err := GitFingerprint(dir)
	if err != nil {
		t.Fatalf("GitFingerprint(%q) (second call) returned error: %v", dir, err)
	}
	if fp1 != fp2 {
		t.Errorf("GitFingerprint not stable across calls: %q != %q", fp1, fp2)
	}
}

func TestGitFingerprint_DifferentReposDiffer(t *testing.T) {
	requireGit(t)
	dirA := newTestRepo(t)
	dirB := newTestRepo(t)

	fpA, err := GitFingerprint(dirA)
	if err != nil {
		t.Fatalf("GitFingerprint(dirA) error: %v", err)
	}
	fpB, err := GitFingerprint(dirB)
	if err != nil {
		t.Fatalf("GitFingerprint(dirB) error: %v", err)
	}
	if fpA == fpB {
		t.Errorf("two independently created repos got the same fingerprint %q", fpA)
	}
}

func TestGitFingerprint_NoCommitsErrors(t *testing.T) {
	requireGit(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-q")

	if _, err := GitFingerprint(dir); err == nil {
		t.Error("GitFingerprint on a repo with zero commits: expected error, got nil")
	}
}

// openTestStore creates a temp sqlite db, migrates it, and returns a
// LocalProjectStore backed by it.
func openTestStore(t *testing.T) *LocalProjectStore {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	if err := db.Migrate(sqlDB, dbPath); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}

	return NewLocalProjectStore(sqlDB)
}

func TestResolveLocalProject_SameRepoSameID(t *testing.T) {
	requireGit(t)
	store := openTestStore(t)
	dir := newTestRepo(t)
	ctx := context.Background()

	id1, err := ResolveLocalProject(ctx, store, dir)
	if err != nil {
		t.Fatalf("ResolveLocalProject (1st call) error: %v", err)
	}
	if id1 == "" {
		t.Fatal("ResolveLocalProject returned empty id with no error")
	}

	id2, err := ResolveLocalProject(ctx, store, dir)
	if err != nil {
		t.Fatalf("ResolveLocalProject (2nd call) error: %v", err)
	}
	if id1 != id2 {
		t.Errorf("resolving the same repo twice gave different ids: %q != %q", id1, id2)
	}
}

func TestResolveLocalProject_MovedCheckoutKeepsID(t *testing.T) {
	requireGit(t)
	store := openTestStore(t)
	ctx := context.Background()

	// Put the repo under its own parent temp dir so it can be renamed
	// (t.TempDir() itself is cleaned up by the test framework, so rename
	// a subdirectory of it rather than the TempDir root).
	parent := t.TempDir()
	origPath := filepath.Join(parent, "repo")
	if err := os.Mkdir(origPath, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	runGit(t, origPath, "init", "-q")
	runGit(t, origPath, "commit", "-q", "--allow-empty", "-m", "initial commit for "+origPath)

	id1, err := ResolveLocalProject(ctx, store, origPath)
	if err != nil {
		t.Fatalf("ResolveLocalProject (original path) error: %v", err)
	}

	movedPath := filepath.Join(parent, "repo-renamed")
	if err := os.Rename(origPath, movedPath); err != nil {
		t.Fatalf("os.Rename: %v", err)
	}

	id2, err := ResolveLocalProject(ctx, store, movedPath)
	if err != nil {
		t.Fatalf("ResolveLocalProject (moved path) error: %v", err)
	}
	if id1 != id2 {
		t.Errorf("moving the checkout changed the project id: %q != %q", id1, id2)
	}

	// Compare against GitRoot's own resolved form of movedPath (not the
	// raw path string) since GitRoot resolves symlinks (e.g. macOS's
	// /var -> /private/var), and ResolveLocalProject stores that resolved
	// form as current_root_path.
	wantRoot, err := GitRoot(movedPath)
	if err != nil {
		t.Fatalf("GitRoot(movedPath): %v", err)
	}

	row, found, err := store.FindByFingerprint(ctx, mustFingerprint(t, movedPath))
	if err != nil {
		t.Fatalf("FindByFingerprint: %v", err)
	}
	if !found {
		t.Fatal("expected local_projects row to exist after resolving moved checkout")
	}
	if row.CurrentRootPath != wantRoot {
		t.Errorf("current_root_path = %q, want %q (moved path)", row.CurrentRootPath, wantRoot)
	}
}

func mustFingerprint(t *testing.T, dir string) string {
	t.Helper()
	fp, err := GitFingerprint(dir)
	if err != nil {
		t.Fatalf("GitFingerprint(%q): %v", dir, err)
	}
	return fp
}

func TestResolveLocalProject_Worktree(t *testing.T) {
	requireGit(t)
	store := openTestStore(t)
	ctx := context.Background()

	parent := newTestRepo(t)

	parentID, err := ResolveLocalProject(ctx, store, parent)
	if err != nil {
		t.Fatalf("ResolveLocalProject(parent) error: %v", err)
	}

	worktreeDir := filepath.Join(t.TempDir(), "worktree")
	cmd := exec.Command("git", "worktree", "add", "-q", worktreeDir, "HEAD")
	cmd.Dir = parent
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("git worktree add unavailable/failed in this environment: %v\n%s", err, out)
	}

	worktreeID, err := ResolveLocalProject(ctx, store, worktreeDir)
	if err != nil {
		t.Fatalf("ResolveLocalProject(worktree) error: %v", err)
	}

	if worktreeID != parentID {
		t.Errorf("worktree resolved to a different project id: %q != %q (parent)", worktreeID, parentID)
	}
}

func TestDetectProjectKeyWithFallback_NoRemote(t *testing.T) {
	requireGit(t)
	store := openTestStore(t)
	ctx := context.Background()
	dir := newTestRepo(t)

	key, err := DetectProjectKeyWithFallback(ctx, store, dir)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback error: %v", err)
	}
	if got, want := key[:len(LocalProjectKeyPrefix)], LocalProjectKeyPrefix; got != want {
		t.Errorf("key %q does not have expected prefix %q", key, want)
	}

	// Should be idempotent/stable across calls.
	key2, err := DetectProjectKeyWithFallback(ctx, store, dir)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback (2nd call) error: %v", err)
	}
	if key != key2 {
		t.Errorf("DetectProjectKeyWithFallback not stable: %q != %q", key, key2)
	}
}

func TestDetectProjectKeyWithFallback_NonGitDirectoryUsesStablePathKey(t *testing.T) {
	store := openTestStore(t)
	dir := t.TempDir()
	ctx := context.Background()

	key1, err := DetectProjectKeyWithFallback(ctx, store, dir)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback(%q): %v", dir, err)
	}
	if !strings.HasPrefix(key1, LocalPathProjectKeyPrefix) {
		t.Errorf("key = %q, want %q prefix", key1, LocalPathProjectKeyPrefix)
	}

	key2, err := DetectProjectKeyWithFallback(ctx, store, dir)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback(%q) second call: %v", dir, err)
	}
	if key1 != key2 {
		t.Errorf("same non-Git directory resolved to different keys: %q != %q", key1, key2)
	}
}

func TestDetectProjectKeyWithFallback_NonGitSymlinkUsesTargetScope(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "workspace-link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("create symlink: %v", err)
	}

	targetKey, err := DetectProjectKeyWithFallback(ctx, store, target)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback(target): %v", err)
	}
	linkKey, err := DetectProjectKeyWithFallback(ctx, store, link)
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback(link): %v", err)
	}
	if linkKey != targetKey {
		t.Errorf("symlink scope = %q, want target scope %q", linkKey, targetKey)
	}
}

func TestDetectProjectKeyWithFallback_NonGitDirectoriesStayIsolated(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	keyA, err := DetectProjectKeyWithFallback(ctx, store, t.TempDir())
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback(dir A): %v", err)
	}
	keyB, err := DetectProjectKeyWithFallback(ctx, store, t.TempDir())
	if err != nil {
		t.Fatalf("DetectProjectKeyWithFallback(dir B): %v", err)
	}
	if keyA == keyB {
		t.Errorf("different non-Git directories resolved to the same key %q", keyA)
	}
}

// commitWithFixedIdentity creates a repo at dir with a single empty commit
// using a caller-supplied author/committer date, so two calls with the same
// date produce byte-for-byte identical commits (and therefore identical
// GitFingerprint values) regardless of wall-clock timing — deterministically
// reproducing the collision from mom-1bw instead of depending on both repos
// happening to be created within the same second.
func commitWithFixedIdentity(t *testing.T, dir, isoDate string) {
	t.Helper()
	runGit(t, dir, "init", "-q")
	cmd := exec.Command("git", "commit", "-q", "--allow-empty", "-m", "init")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=mom-test",
		"GIT_AUTHOR_EMAIL=mom-test@example.com",
		"GIT_COMMITTER_NAME=mom-test",
		"GIT_COMMITTER_EMAIL=mom-test@example.com",
		"GIT_AUTHOR_DATE="+isoDate,
		"GIT_COMMITTER_DATE="+isoDate,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
}

// TestResolveLocalProject_CollidingFingerprintsGetDistinctIDs proves the
// mom-1bw fix: two distinct, still-live repositories whose root commits
// hash identically (forced here via a shared fixed author/committer date,
// rather than relying on both being created within the same wall-clock
// second) must NOT be merged into one project identity.
func TestResolveLocalProject_CollidingFingerprintsGetDistinctIDs(t *testing.T) {
	requireGit(t)
	store := openTestStore(t)
	ctx := context.Background()

	const fixedDate = "2020-01-01T00:00:00+00:00"
	dirA := t.TempDir()
	dirB := t.TempDir()
	commitWithFixedIdentity(t, dirA, fixedDate)
	commitWithFixedIdentity(t, dirB, fixedDate)

	fpA := mustFingerprint(t, dirA)
	fpB := mustFingerprint(t, dirB)
	if fpA != fpB {
		t.Fatalf("test setup: expected identical fingerprints for dirA and dirB, got %q and %q", fpA, fpB)
	}

	idA, err := ResolveLocalProject(ctx, store, dirA)
	if err != nil {
		t.Fatalf("ResolveLocalProject(dirA) error: %v", err)
	}
	idB, err := ResolveLocalProject(ctx, store, dirB)
	if err != nil {
		t.Fatalf("ResolveLocalProject(dirB) error: %v", err)
	}
	if idA == idB {
		t.Fatalf("two distinct, still-live repos with colliding fingerprints resolved to the same project id %q", idA)
	}

	// Resolving each again must keep returning its own id, not the other's.
	idA2, err := ResolveLocalProject(ctx, store, dirA)
	if err != nil {
		t.Fatalf("ResolveLocalProject(dirA) 2nd call error: %v", err)
	}
	if idA2 != idA {
		t.Errorf("re-resolving dirA changed its id: %q != %q", idA2, idA)
	}
	idB2, err := ResolveLocalProject(ctx, store, dirB)
	if err != nil {
		t.Fatalf("ResolveLocalProject(dirB) 2nd call error: %v", err)
	}
	if idB2 != idB {
		t.Errorf("re-resolving dirB changed its id: %q != %q", idB2, idB)
	}
}
