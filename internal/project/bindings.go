package project

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
)

type aliasReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// ResolveAlias follows only explicit user-approved project merges. It never
// guesses that similarly named projects on different hosts belong together.
func ResolveAlias(ctx context.Context, db aliasReader, key string) (string, error) {
	seen := make(map[string]bool)
	for {
		if seen[key] {
			return "", fmt.Errorf("project: alias cycle at %q", key)
		}
		seen[key] = true
		var target string
		err := db.QueryRowContext(ctx, `SELECT project_key FROM project_aliases WHERE alias_key = ?`, key).Scan(&target)
		if errors.Is(err, sql.ErrNoRows) {
			// Check exact legacy keys, then URL-normalized spellings, and
			// only then fold hosts. Folding first loses approved redirects.
			if remote, normalizeErr := remoteProjectKey(key); normalizeErr == nil && remote != key {
				key = remote
				continue
			}
			folded := FoldSSHAlias(key)
			if folded != key {
				key = folded
				continue
			}
			return key, nil
		}
		if err != nil {
			return "", fmt.Errorf("project: resolve alias %q: %w", key, err)
		}
		key = target
	}
}

// LookupDirectoryProject consults existing bindings without minting an identity.
// Recovery imports use it to honor directory selections made while offline.
func LookupDirectoryProject(ctx context.Context, db *sql.DB, dir string) (string, bool, error) {
	root, err := canonicalDirectoryPath(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	store := NewLocalProjectStore(db)
	if key, found, err := store.directoryProject(ctx, root); err != nil || found {
		return key, found, err
	}
	gitRoot, err := GitRoot(root)
	if errors.Is(err, ErrNotGitRepository) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	root, err = canonicalDirectoryPath(gitRoot)
	if err != nil {
		return "", false, err
	}
	return store.directoryProject(ctx, root)
}

func (s *LocalProjectStore) directoryProject(ctx context.Context, root string) (string, bool, error) {
	var key string
	err := s.db.QueryRowContext(ctx, `SELECT project_key FROM directory_projects WHERE root_path = ?`, root).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("project: look up directory binding: %w", err)
	}
	key, err = ResolveAlias(ctx, s.db, key)
	return key, true, err
}

func (s *LocalProjectStore) bindDirectory(ctx context.Context, root, key string) (string, error) {
	key, err := ResolveAlias(ctx, s.db, key)
	if err != nil {
		return "", err
	}
	// First writer wins, including concurrent detection with different remotes.
	if _, err := s.db.ExecContext(ctx, `INSERT INTO directory_projects(root_path, project_key) VALUES (?, ?) ON CONFLICT(root_path) DO NOTHING`, root, key); err != nil {
		return "", fmt.Errorf("project: bind directory: %w", err)
	}
	bound, _, err := s.directoryProject(ctx, root)
	return bound, err
}
