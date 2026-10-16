// Package project detects a project's canonical identity from its git
// remote, per MOM_IMPLEMENTATION_PLAN_v2.md §6 (Project Identity).
//
// The canonical project key is a normalized form of the "origin" remote
// URL, e.g. "github.com/ygrip/testara". SSH shorthand, HTTPS, and ssh://
// forms of the same repository all normalize to the same key, so multiple
// clones (or a moved checkout) of one repository share one identity.
//
// The "no remote configured" fallback (a local UUID-based identity, per
// §6.1) is out of scope here; see bd task mom-bbw.2.
package project

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// ErrNoRemote is returned (wrapped) when the repository has no "origin"
// remote configured. Callers that need a fallback identity (§6.1) should
// check for this with errors.Is.
var ErrNoRemote = errors.New("project: no origin remote configured")

// ErrNotGitRepository is returned (wrapped) when dir is not contained by a
// Git repository. Callers may safely use a non-Git project fallback only for
// this condition; other Git and filesystem failures remain actionable errors.
var ErrNotGitRepository = errors.New("project: not a git repository")

// GitRoot returns the absolute path to the top-level directory of the git
// repository containing dir, by shelling out to `git rev-parse
// --show-toplevel`.
func GitRoot(dir string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		if isNotGitRepository(err) {
			return "", fmt.Errorf("project: detect git root in %q: %w: %w", dir, ErrNotGitRepository, exitErr(err))
		}
		return "", fmt.Errorf("project: detect git root in %q: %w", dir, exitErr(err))
	}
	return strings.TrimSpace(string(out)), nil
}

// isNotGitRepository recognizes Git's specific diagnostic for a directory
// outside any repository. It intentionally does not treat every non-zero Git
// exit as this condition: configuration, permission, and executable failures
// must reach callers instead of silently creating a different project scope.
func isNotGitRepository(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && strings.Contains(strings.ToLower(string(ee.Stderr)), "not a git repository")
}

// OriginURL returns the URL of the "origin" remote for the git repository
// containing dir, by shelling out to `git remote get-url origin`. If no
// origin remote is configured, it returns an error wrapping ErrNoRemote.
func OriginURL(dir string) (string, error) {
	cmd := exec.Command("git", "remote", "get-url", "origin")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("project: get origin remote in %q: %w: %w", dir, ErrNoRemote, exitErr(err))
	}
	url := strings.TrimSpace(string(out))
	if url == "" {
		return "", fmt.Errorf("project: get origin remote in %q: %w", dir, ErrNoRemote)
	}
	return url, nil
}

// CurrentBranch returns the current branch name for the git repository
// containing dir, by shelling out to `git rev-parse --abbrev-ref HEAD`.
func CurrentBranch(dir string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("project: detect current branch in %q: %w", dir, exitErr(err))
	}
	return strings.TrimSpace(string(out)), nil
}

// exitErr unwraps *exec.ExitError to include stderr in the error message
// when available, falling back to the original error otherwise.
func exitErr(err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		return fmt.Errorf("%s: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return err
}

// ProjectKey normalizes a git remote URL into a canonical project key of
// the form "host/owner/repo", per MOM_IMPLEMENTATION_PLAN_v2.md §6.
//
// All of the following normalize to "github.com/ygrip/testara":
//
//	git@github.com:ygrip/testara.git   (SSH shorthand)
//	https://github.com/ygrip/testara.git
//	ssh://git@github.com/ygrip/testara.git
//
// Normalization rules:
//   - strip the protocol scheme (https://, ssh://, git://) or SSH
//     shorthand user@host: prefix;
//   - strip any embedded userinfo (e.g. "git@");
//   - strip a trailing ".git" suffix;
//   - strip a trailing "/";
//   - lowercase the entire key (host and path), since git hosting
//     providers treat repository paths case-insensitively in practice
//     and a consistent case avoids duplicate project keys for
//     differently-cased clones of the same remote;
//   - fold an SSH host alias of a well-known host onto the real host
//     (FoldSSHAlias): git@github.com-personal:ygrip/testara.git and
//     git@github.com:ygrip/testara.git are one repository, and so one key.
func ProjectKey(remoteURL string) (string, error) {
	key, err := remoteProjectKey(remoteURL)
	return FoldSSHAlias(key), err
}

// remoteProjectKey preserves an SSH alias spelling so explicit merge redirects
// can be consulted before normal host normalization discards that spelling.
func remoteProjectKey(remoteURL string) (string, error) {
	url := strings.TrimSpace(remoteURL)
	if url == "" {
		return "", errors.New("project: empty remote URL")
	}

	rest := url

	// Strip protocol scheme forms: scheme://[user@]host/path
	if idx := strings.Index(rest, "://"); idx != -1 {
		rest = rest[idx+len("://"):]
		// Strip userinfo (e.g. "git@") if present.
		if at := strings.Index(rest, "@"); at != -1 {
			rest = rest[at+1:]
		}
	} else if at := strings.Index(rest, "@"); at != -1 && strings.Contains(rest, ":") {
		// SCP-like SSH shorthand: user@host:path (no scheme).
		rest = rest[at+1:]
		if colon := strings.Index(rest, ":"); colon != -1 {
			rest = rest[:colon] + "/" + rest[colon+1:]
		}
	}

	rest = strings.TrimSuffix(rest, "/")
	rest = strings.TrimSuffix(rest, ".git")
	rest = strings.TrimSuffix(rest, "/")

	rest = strings.ToLower(rest)

	if rest == "" || !strings.Contains(rest, "/") {
		return "", fmt.Errorf("project: could not normalize remote URL %q", remoteURL)
	}

	return rest, nil
}

// ValidateProjectID checks that id (an explicit, caller-supplied project
// scope — not one detected from cwd) is a recognizable project identity:
// either a git remote URL in any form ProjectKey normalizes ("host/owner/
// repo", "git@host:owner/repo.git", "https://host/owner/repo.git", ...),
// or an existing local fallback key (`local:` or `localpath:`; see
// fallback.go). These are the only shapes DetectProjectKeyWithFallback
// produces, so anything else (a bare word, a typo) is rejected
// outright with an actionable error rather than silently accepted — a
// typo in a hand-typed project id otherwise forks a brand-new,
// permanently separate project bucket with nothing to notice it happened.
//
// On success it returns the value that should actually be stored:
// ProjectKey's normalized form for a git URL, or id unchanged for a
// local fallback key — so differently-formatted URLs for the same
// repository ("git@github.com:Acme/Widgets.git" and
// "https://github.com/acme/widgets") always collapse to the one identical
// key, exactly like a cwd-detected project id already does.
func ValidateProjectID(id string) (string, error) {
	if strings.HasPrefix(id, LocalProjectKeyPrefix) || strings.HasPrefix(id, LocalPathProjectKeyPrefix) {
		return id, nil
	}

	key, err := ProjectKey(id)
	if err != nil {
		return "", fmt.Errorf(
			"%q is not a valid project id: it must be a git remote URL, e.g. %q, %q, or %q "+
				"-- if this project has no git remote, omit the project scope to auto-detect a local id, "+
				"or copy an exact existing key from `mom project list`",
			id, "github.com/owner/repo", "git@github.com:owner/repo.git", "https://github.com/owner/repo.git",
		)
	}
	return key, nil
}

// Organization derives the "organization" (or owner) segment from a
// normalized project key, e.g. "ygrip" from "github.com/ygrip/testara".
//
// It assumes a two-level "host/owner/repo" style path, which covers
// github.com, gitlab.com, and similarly-shaped hosts. For paths with a
// different shape (e.g. nested GitLab subgroups), it returns the first
// path segment after the host.
func Organization(projectKey string) string {
	parts := strings.Split(projectKey, "/")
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}

// DetectProjectKey composes git-root detection, origin remote lookup, and
// normalization to produce the canonical project key for the repository
// containing dir. If dir is empty, git is invoked in the current working
// directory.
//
// On top of ProjectKey's pure normalization it resolves any SSH host alias
// the user's ~/.ssh/config maps to a real HostName (ResolveSSHAlias), so a
// clone made through an alias of an unfamiliar host still shares one
// identity with the same repository cloned any other way.
//
// If no origin remote is configured, the returned error wraps ErrNoRemote;
// callers needing a fallback identity should handle that case separately
// (see bd task mom-bbw.2).
func DetectProjectKey(dir string) (string, error) {
	root, err := GitRoot(dir)
	if err != nil {
		return "", err
	}

	remote, err := OriginURL(root)
	if err != nil {
		return "", err
	}

	key, err := ProjectKey(remote)
	if err != nil {
		return "", err
	}

	return ResolveSSHAlias(key), nil
}
