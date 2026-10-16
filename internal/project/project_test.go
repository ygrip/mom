package project

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestProjectKey_EquivalentForms(t *testing.T) {
	// The three canonical forms from MOM_IMPLEMENTATION_PLAN_v2.md §6 must
	// all normalize to the same project key.
	urls := []string{
		"git@github.com:ygrip/testara.git",
		"https://github.com/ygrip/testara.git",
		"ssh://git@github.com/ygrip/testara.git",
	}

	const want = "github.com/ygrip/testara"

	for _, u := range urls {
		got, err := ProjectKey(u)
		if err != nil {
			t.Fatalf("ProjectKey(%q) returned error: %v", u, err)
		}
		if got != want {
			t.Errorf("ProjectKey(%q) = %q, want %q", u, got, want)
		}
	}
}

func TestProjectKey_EdgeCases(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "https without .git suffix",
			in:   "https://github.com/ygrip/testara",
			want: "github.com/ygrip/testara",
		},
		{
			name: "trailing slash",
			in:   "https://github.com/ygrip/testara/",
			want: "github.com/ygrip/testara",
		},
		{
			name: "trailing slash and .git",
			in:   "https://github.com/ygrip/testara.git/",
			want: "github.com/ygrip/testara",
		},
		{
			name: "mixed case host and path",
			in:   "https://GitHub.com/YGrip/Testara.git",
			want: "github.com/ygrip/testara",
		},
		{
			name: "mixed case ssh shorthand",
			in:   "Git@GitHub.com:YGrip/Testara.git",
			want: "github.com/ygrip/testara",
		},
		{
			name: "non-github host: gitlab",
			in:   "git@gitlab.com:some-group/some-repo.git",
			want: "gitlab.com/some-group/some-repo",
		},
		{
			name: "self-hosted host with port, https",
			in:   "https://git.example.com:8443/team/project.git",
			want: "git.example.com:8443/team/project",
		},
		{
			name: "self-hosted host with port, ssh://",
			in:   "ssh://git@git.example.com:2222/team/project.git",
			want: "git.example.com:2222/team/project",
		},
		{
			name: "no scheme, no userinfo, plain host/path (rare but tolerate)",
			in:   "github.com/ygrip/testara.git",
			want: "github.com/ygrip/testara",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ProjectKey(c.in)
			if err != nil {
				t.Fatalf("ProjectKey(%q) returned error: %v", c.in, err)
			}
			if got != c.want {
				t.Errorf("ProjectKey(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestProjectKey_Empty(t *testing.T) {
	if _, err := ProjectKey(""); err == nil {
		t.Error("ProjectKey(\"\") expected error, got nil")
	}
	if _, err := ProjectKey("   "); err == nil {
		t.Error("ProjectKey(\"   \") expected error, got nil")
	}
}

func TestOrganization(t *testing.T) {
	cases := []struct {
		key  string
		want string
	}{
		{"github.com/ygrip/testara", "ygrip"},
		{"gitlab.com/some-group/some-repo", "some-group"},
		{"git.example.com:8443/team/project", "team"},
		{"github.com", ""},
		{"", ""},
	}

	for _, c := range cases {
		if got := Organization(c.key); got != c.want {
			t.Errorf("Organization(%q) = %q, want %q", c.key, got, c.want)
		}
	}
}

// TestDetectProjectKey_Integration is a sanity check that DetectProjectKey
// works end-to-end against this actual repo checkout. It is skipped if the
// git binary is unavailable, and it treats "no origin remote configured"
// as an expected/skippable outcome rather than a failure, since the
// remote-less fallback (§6.1) is implemented separately (bd task
// mom-bbw.2).
func TestDetectProjectKey_Integration(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}

	key, err := DetectProjectKey(".")
	if err != nil {
		if errors.Is(err, ErrNoRemote) {
			t.Skipf("no origin remote configured for this checkout: %v", err)
		}
		t.Fatalf("DetectProjectKey(\".\") returned unexpected error: %v", err)
	}

	if key == "" {
		t.Error("DetectProjectKey(\".\") returned empty key with no error")
	}
}

// TestDetectProjectKey_SameRepoMultipleCheckouts covers
// MOM_IMPLEMENTATION_PLAN_v2.md §38.1's "same repo in multiple local
// directories" case end-to-end: two entirely separate local checkouts
// (distinct `git init`, distinct working trees, no shared history) that
// happen to have the same "origin" remote URL configured must resolve to
// the same project key via DetectProjectKey. This is expected to hold
// trivially since ProjectKey is a pure function of the normalized remote
// URL, but it is proven here via real git commands rather than just by
// calling ProjectKey twice on the same string.
func TestDetectProjectKey_SameRepoMultipleCheckouts(t *testing.T) {
	requireGit(t)

	const remoteURL = "git@github.com:ygrip/testara.git"

	dirA := t.TempDir()
	runGit(t, dirA, "init", "-q")
	runGit(t, dirA, "remote", "add", "origin", remoteURL)

	dirB := t.TempDir()
	runGit(t, dirB, "init", "-q")
	runGit(t, dirB, "remote", "add", "origin", remoteURL)

	keyA, err := DetectProjectKey(dirA)
	if err != nil {
		t.Fatalf("DetectProjectKey(dirA) error: %v", err)
	}
	keyB, err := DetectProjectKey(dirB)
	if err != nil {
		t.Fatalf("DetectProjectKey(dirB) error: %v", err)
	}

	const want = "github.com/ygrip/testara"
	if keyA != want {
		t.Errorf("DetectProjectKey(dirA) = %q, want %q", keyA, want)
	}
	if keyA != keyB {
		t.Errorf("two separate checkouts of the same remote resolved to different keys: %q != %q", keyA, keyB)
	}
}

// TestDetectProjectKey_RenamedCheckoutWithRemote covers §38.1's "renamed
// local checkout" case for the remote-derived identity path specifically
// (as opposed to the no-remote fallback path already covered by
// TestResolveLocalProject_MovedCheckoutKeepsID in fallback_test.go). Since
// DetectProjectKey's project key is derived solely from the "origin" remote
// URL and never from the checkout's path, renaming/moving the checkout
// directory must not change the resolved key. This is proven end-to-end
// with a real git repo and a real os.Rename rather than just relying on the
// fact that ProjectKey never looks at a path.
func TestDetectProjectKey_RenamedCheckoutWithRemote(t *testing.T) {
	requireGit(t)

	const remoteURL = "https://github.com/ygrip/testara.git"

	parent := t.TempDir()
	origPath := filepath.Join(parent, "repo")
	if err := os.Mkdir(origPath, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	runGit(t, origPath, "init", "-q")
	runGit(t, origPath, "remote", "add", "origin", remoteURL)

	keyBefore, err := DetectProjectKey(origPath)
	if err != nil {
		t.Fatalf("DetectProjectKey(origPath) error: %v", err)
	}

	movedPath := filepath.Join(parent, "repo-renamed")
	if err := os.Rename(origPath, movedPath); err != nil {
		t.Fatalf("os.Rename: %v", err)
	}

	keyAfter, err := DetectProjectKey(movedPath)
	if err != nil {
		t.Fatalf("DetectProjectKey(movedPath) error: %v", err)
	}

	if keyBefore != keyAfter {
		t.Errorf("renaming the checkout changed the project key: %q != %q", keyBefore, keyAfter)
	}
	const want = "github.com/ygrip/testara"
	if keyAfter != want {
		t.Errorf("DetectProjectKey(movedPath) = %q, want %q", keyAfter, want)
	}
}
