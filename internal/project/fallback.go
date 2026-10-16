// Fallback project identity for remote-less Git repositories and non-Git
// directories.
//
// A repository without a remote has no stable URL to derive a project key
// from (see ProjectKey), so Mom instead:
//
//  1. computes a git_fingerprint for the repo that is stable across
//     renames, moves, and `git worktree add` checkouts of the same repo
//     (GitFingerprint);
//  2. looks up (or creates) a persistent local id keyed by that
//     fingerprint, recorded centrally in mom's own database
//     (LocalProjectStore, ResolveLocalProject);
//  3. never writes anything into the repository itself — the mapping
//     lives only in mom.db.
package project

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// LocalProjectKeyPrefix is prepended to a local project's generated id to
// form the project key returned by DetectProjectKeyWithFallback, e.g.
// "local:3f9a1c...". This keeps local project keys visually and
// syntactically distinct from remote-derived keys (which always have the
// shape "host/owner/repo" and never contain a colon), so the two id spaces
// can never collide and callers can tell at a glance which kind of key
// they hold.
const LocalProjectKeyPrefix = "local:"

// LocalPathProjectKeyPrefix identifies a project rooted in a non-Git
// directory. Its separate prefix prevents path-based identities from being
// confused with remote-less Git repositories.
const LocalPathProjectKeyPrefix = "localpath:"

// GitFingerprint returns a stable fingerprint for the git repository
// containing dir, derived from the hash(es) of its root commit(s) (`git
// rev-list --max-parents=0 HEAD`).
//
// The root commit hash is the right primitive here because it identifies
// the repository's *history*, not its current location on disk:
//   - renaming or moving the checkout does not change it, unlike
//     `git rev-parse --show-toplevel`, which is a path;
//   - a `git worktree add` checkout shares the same underlying object
//     database as its parent (worktrees are just alternate working
//     directories over one repo), so `git rev-list --max-parents=0 HEAD`
//     against a worktree returns the exact same root commit hash as its
//     parent, and the two naturally resolve to the same fingerprint
//     without any special-casing.
//
// A repository can (rarely) have more than one root commit, e.g. after
// `git merge --allow-unrelated-histories`. In that case every root commit
// hash is included: they are sorted (for a deterministic order independent
// of `git rev-list`'s traversal order) and joined with "+", so the
// fingerprint still identifies that exact combined history.
//
// A freshly `git init`'d repository with zero commits has no root commit
// and therefore no stable fingerprint yet; GitFingerprint returns a clear
// error in that case rather than guessing.
func GitFingerprint(dir string) (string, error) {
	cmd := exec.Command("git", "rev-list", "--max-parents=0", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("project: compute git fingerprint in %q: repository has no commits yet (no stable fingerprint is possible until the first commit): %w", dir, exitErr(err))
	}

	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	roots := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			roots = append(roots, line)
		}
	}
	if len(roots) == 0 {
		return "", fmt.Errorf("project: compute git fingerprint in %q: repository has no commits yet (no stable fingerprint is possible until the first commit)", dir)
	}

	sort.Strings(roots)
	return strings.Join(roots, "+"), nil
}

// gitCommonDir returns the absolute path to the shared git directory for
// the repository containing dir (`git rev-parse --git-common-dir`,
// resolved against dir since git may report it as a relative path).
//
// For a normal repository this is just its ".git" directory. For a
// `git worktree add` checkout it resolves to the MAIN repository's ".git"
// directory (not the worktree's own ".git" file), since worktrees share
// one underlying object database — which is exactly what makes this a
// reliable "are these two checkouts the same underlying repository?"
// signal, independent of git_fingerprint: two worktrees of one repo always
// share a git-common-dir, while two independently created repositories
// never do, even if their histories happen to hash identically.
func gitCommonDir(dir string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "--git-common-dir")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("project: detect git common dir in %q: %w", dir, exitErr(err))
	}
	commonDir := strings.TrimSpace(string(out))
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(dir, commonDir)
	}
	commonDir, err = filepath.Abs(commonDir)
	if err != nil {
		return "", fmt.Errorf("project: resolve git common dir in %q: %w", dir, err)
	}
	return commonDir, nil
}

// newLocalProjectID generates a new random id for a local_projects row: 16
// bytes (128 bits) of crypto/rand entropy, hex-encoded. This is internal-
// only bookkeeping (never exposed outside mom's own database and derived
// project keys), so a dependency-free random hex string is used instead of
// pulling in a UUID library for something this small.
func newLocalProjectID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("project: generate local project id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// LocalProjectStore persists the git_fingerprint -> local project id
// mapping (the `local_projects` table from migration 0004) in mom's own
// database. It never touches the repository being identified.
type LocalProjectStore struct {
	db *sql.DB
}

// NewLocalProjectStore wraps db (already migrated to at least version
// 0004) for local project lookups.
func NewLocalProjectStore(db *sql.DB) *LocalProjectStore {
	return &LocalProjectStore{db: db}
}

// localProject is one row of the local_projects table.
type localProject struct {
	ID              string
	CurrentRootPath string
	GitFingerprint  string
}

// FindByFingerprint looks up a local_projects row for fingerprint. found is
// false (with a zero-value error) if no row matches. git_fingerprint is not
// unique (see FindAllByFingerprint), so when more than one row matches this
// returns an arbitrary one of them; callers that need to disambiguate
// same-fingerprint rows (e.g. ResolveLocalProject) must use
// FindAllByFingerprint instead.
func (s *LocalProjectStore) FindByFingerprint(ctx context.Context, fingerprint string) (row localProject, found bool, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT id, current_root_path, git_fingerprint FROM local_projects WHERE git_fingerprint = ?`,
		fingerprint,
	).Scan(&row.ID, &row.CurrentRootPath, &row.GitFingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return localProject{}, false, nil
	}
	if err != nil {
		return localProject{}, false, fmt.Errorf("project: look up local project by fingerprint: %w", err)
	}
	return row, true, nil
}

// FindAllByFingerprint returns every local_projects row matching
// fingerprint. Two distinct remote-less repositories can (rarely) share a
// fingerprint when their root commits are byte-for-byte identical (see
// mom-1bw), so ResolveLocalProject must consider every candidate row, not
// just the first match, to correctly disambiguate a genuine collision
// (two coexisting distinct repos) from a legitimate rename/move/worktree
// of one repo.
func (s *LocalProjectStore) FindAllByFingerprint(ctx context.Context, fingerprint string) ([]localProject, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, current_root_path, git_fingerprint FROM local_projects WHERE git_fingerprint = ?`,
		fingerprint,
	)
	if err != nil {
		return nil, fmt.Errorf("project: look up local projects by fingerprint: %w", err)
	}
	defer rows.Close()

	var matches []localProject
	for rows.Next() {
		var row localProject
		if err := rows.Scan(&row.ID, &row.CurrentRootPath, &row.GitFingerprint); err != nil {
			return nil, fmt.Errorf("project: scan local project row: %w", err)
		}
		matches = append(matches, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("project: iterate local project rows: %w", err)
	}
	return matches, nil
}

// Create inserts a new local_projects row.
func (s *LocalProjectStore) Create(ctx context.Context, id, rootPath, fingerprint string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO local_projects (id, current_root_path, git_fingerprint) VALUES (?, ?, ?)`,
		id, rootPath, fingerprint,
	)
	if err != nil {
		return fmt.Errorf("project: create local project: %w", err)
	}
	return nil
}

// UpdatePath updates the current_root_path recorded for the local project
// id, used when the same repository (same git_fingerprint) is resolved
// again from a different path, i.e. the checkout was renamed or moved.
func (s *LocalProjectStore) UpdatePath(ctx context.Context, id, rootPath string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE local_projects SET current_root_path = ? WHERE id = ?`,
		rootPath, id,
	)
	if err != nil {
		return fmt.Errorf("project: update local project path: %w", err)
	}
	return nil
}

// ResolvePathProject resolves a persistent project id for a non-Git
// directory. The canonical directory path is intentionally its identity:
// separate directories cannot share memories, while a symlink and its target
// resolve to one scope. Moving a directory creates a new scope by design.
func ResolvePathProject(ctx context.Context, store *LocalProjectStore, dir string) (string, error) {
	canonicalPath, err := canonicalDirectoryPath(dir)
	if err != nil {
		return "", err
	}

	var id string
	err = store.db.QueryRowContext(ctx,
		`SELECT id FROM path_projects WHERE canonical_path = ?`, canonicalPath,
	).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("project: look up path project: %w", err)
	}

	id, err = newLocalProjectID()
	if err != nil {
		return "", err
	}
	if _, err := store.db.ExecContext(ctx,
		`INSERT INTO path_projects (id, canonical_path) VALUES (?, ?) ON CONFLICT(canonical_path) DO NOTHING`,
		id, canonicalPath,
	); err != nil {
		return "", fmt.Errorf("project: create path project: %w", err)
	}
	if err := store.db.QueryRowContext(ctx,
		`SELECT id FROM path_projects WHERE canonical_path = ?`, canonicalPath,
	).Scan(&id); err != nil {
		return "", fmt.Errorf("project: confirm path project: %w", err)
	}
	return id, nil
}

func canonicalDirectoryPath(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("project: resolve path project working directory: %w", err)
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("project: resolve path project %q: %w", dir, err)
	}
	canonicalPath, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("project: resolve path project %q: %w", dir, err)
	}
	info, err := os.Stat(canonicalPath)
	if err != nil {
		return "", fmt.Errorf("project: stat path project %q: %w", canonicalPath, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("project: path project %q is not a directory", canonicalPath)
	}
	return canonicalPath, nil
}

// ResolveLocalProject resolves the persistent local project id for the
// remote-less git repository containing dir, per §6.1: it computes the
// git root and git fingerprint for dir, then looks up or creates the
// corresponding local_projects row.
//
//   - Same repo, same path, resolved again: returns the same id (a plain
//     lookup by fingerprint).
//   - Same repo, moved/renamed to a new path: still returns the same id
//     (the fingerprint is unchanged), and updates current_root_path to the
//     new location.
//   - A `git worktree add` checkout of the repo: resolves to the SAME id
//     as its parent, since it reports the same root commit fingerprint
//     (see GitFingerprint).
//   - A repo never seen before: generates a new id, inserts a row, and
//     returns it.
//   - A different, still-live repository whose root commit happens to hash
//     identically to an already-known repo's (see mom-1bw — a root commit
//     hash is content-addressed, so two repos with byte-for-byte identical
//     initial commits legitimately collide): generates a new id for it
//     rather than reusing the unrelated repo's, since git_fingerprint alone
//     is not always a unique key (see FindAllByFingerprint).
//
// It never writes anything into the repository itself; all state lives in
// store's backing database.
func ResolveLocalProject(ctx context.Context, store *LocalProjectStore, dir string) (id string, err error) {
	root, err := GitRoot(dir)
	if err != nil {
		return "", err
	}

	fingerprint, err := GitFingerprint(root)
	if err != nil {
		return "", err
	}

	commonDir, err := gitCommonDir(root)
	if err != nil {
		return "", err
	}

	candidates, err := store.FindAllByFingerprint(ctx, fingerprint)
	if err != nil {
		return "", err
	}

	for _, row := range candidates {
		if row.CurrentRootPath == root {
			// Already recorded at this exact path.
			return row.ID, nil
		}

		oldCommonDir, oldErr := gitCommonDir(row.CurrentRootPath)
		switch {
		case oldErr != nil:
			// row.CurrentRootPath no longer exists, or is no longer a git
			// repository — this row's repository was renamed or moved away
			// from there. Claim it.
			if err := store.UpdatePath(ctx, row.ID, root); err != nil {
				return "", err
			}
			return row.ID, nil
		case oldCommonDir == commonDir:
			// row.CurrentRootPath is a still-live repository sharing dir's
			// git-common-dir: a worktree of the same repo (or some other
			// alias path onto it), not a distinct project. Leave
			// current_root_path as-is — it already points at a live,
			// legitimate location for this repository.
			return row.ID, nil
		default:
			// row.CurrentRootPath is a still-live, genuinely DISTINCT
			// repository that happens to share dir's fingerprint (see
			// mom-1bw). Not a match — keep looking at other candidates, or
			// fall through to minting a new row. Reusing this unrelated
			// repo's id would silently merge two distinct projects' memory.
		}
	}

	newID, err := newLocalProjectID()
	if err != nil {
		return "", err
	}

	if err := store.Create(ctx, newID, root, fingerprint); err != nil {
		return "", err
	}

	return newID, nil
}

// DetectProjectKeyWithFallback reuses a directory's persistent project binding
// before inspecting its remote. On first use, remote-less repositories resolve
// to "local:<id>" and non-Git directories to "localpath:<id>". Adding or changing
// a remote never silently forks an already bound directory's memory.
//
// This is a separate function rather than a change to DetectProjectKey's
// signature so existing callers of the simpler, DB-independent
// DetectProjectKey(dir string) (string, error) are unaffected.
func DetectProjectKeyWithFallback(ctx context.Context, store *LocalProjectStore, dir string) (string, error) {
	root, err := canonicalDirectoryPath(dir)
	if err != nil {
		return "", err
	}
	// An existing path identity also survives initializing Git in that directory.
	if key, found, err := store.directoryProject(ctx, root); err != nil || found {
		return key, err
	}
	gitRoot, err := GitRoot(root)
	if errors.Is(err, ErrNotGitRepository) {
		id, err := ResolvePathProject(ctx, store, dir)
		if err != nil {
			return "", err
		}
		return store.bindDirectory(ctx, root, LocalPathProjectKeyPrefix+id)
	}
	if err != nil {
		return "", err
	}
	root, err = canonicalDirectoryPath(gitRoot)
	if err != nil {
		return "", err
	}
	if key, found, err := store.directoryProject(ctx, root); err != nil || found {
		return key, err
	}
	remote, err := OriginURL(root)
	if err == nil {
		// Resolve the original remote before normalization erases a legacy
		// SSH-alias source selected in an earlier explicit project merge.
		key, err := remoteProjectKey(remote)
		if err != nil {
			return "", err
		}
		key, err = ResolveAlias(ctx, store.db, key)
		if err != nil {
			return "", err
		}
		return store.bindDirectory(ctx, root, ResolveSSHAlias(key))
	}
	if !errors.Is(err, ErrNoRemote) {
		return "", err
	}

	id, err := ResolveLocalProject(ctx, store, dir)
	if err != nil {
		return "", err
	}
	return store.bindDirectory(ctx, root, LocalProjectKeyPrefix+id)
}
