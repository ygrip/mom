// common.go holds the small pieces of plumbing shared by every "mom"
// subcommand in this package: opening the database (direct-to-DB, no
// daemon involved — mom-bbw.14 requires every command here to work without
// one running), and detecting the current project. Kept in one place so
// each command file only has to focus on its own behavior.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"

	"mom/internal/config"
	"mom/internal/db"
	"mom/internal/memory"
	"mom/internal/project"
)

// openDB resolves mom's standard on-disk paths (internal/config.NewPaths),
// opens the database there, and migrates it to the latest schema — the same
// sequence "mom upgrade" runs standalone (see newUpgradeCmd) and a daemon
// would run on boot. Every command in this package uses this instead of
// talking to a daemon, so each one works with no daemon running.
//
// Callers must close the returned *sql.DB, e.g. via defer.
func openDB() (*sql.DB, error) {
	paths, err := config.NewPaths()
	if err != nil {
		return nil, fmt.Errorf("resolve mom paths: %w", err)
	}

	sqlDB, err := db.Open(paths.DBPath)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	if err := db.Migrate(sqlDB, paths.DBPath); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}

	return sqlDB, nil
}

// currentProjectKey detects the canonical project key (or, for a repository
// with no configured "origin" remote, the "local:<id>" fallback key — see
// internal/project.DetectProjectKeyWithFallback) for the git repository
// containing dir, or the current working directory if dir is empty. sqlDB
// backs the fallback path's local-project registry.
func currentProjectKey(ctx context.Context, sqlDB *sql.DB, dir string) (string, error) {
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve working directory: %w", err)
		}
	}

	store := project.NewLocalProjectStore(sqlDB)
	key, err := project.DetectProjectKeyWithFallback(ctx, store, dir)
	if err != nil {
		return "", fmt.Errorf("detect current project: %w", err)
	}
	return key, nil
}

// resolveProjectFlag resolves a --project value the user typed onto the one
// stored project key it can mean (memory.Store.ResolveProject): a bare repo
// name, owner/repo, a remote URL, or a full key all land on the same
// project. all is true for project.AllProjects ("*"), the explicit
// every-project value, in which case key is empty.
//
// A value that fits several known projects is an error naming them, never a
// quiet pick: reading or writing the wrong project is exactly what project
// isolation exists to prevent. A value that fits none comes back normalized;
// each command then reports "nothing found" in its own terms.
func resolveProjectFlag(ctx context.Context, sqlDB *sql.DB, typed string) (key string, all bool, err error) {
	typed = strings.TrimSpace(typed)
	if typed == project.AllProjects {
		return "", true, nil
	}
	resolved, ambiguous, err := memory.NewStore(sqlDB).ResolveProject(ctx, typed)
	if err != nil {
		return "", false, err
	}
	if len(ambiguous) > 0 {
		return "", false, fmt.Errorf(
			"project %q is ambiguous: it matches %s -- pass the full key (see `mom project list`)",
			typed, strings.Join(ambiguous, ", "))
	}
	return resolved, false, nil
}

// projectSuggestionNote returns a one-line "did you mean" hint when
// projectFlag was explicitly supplied but matches no project mom currently
// holds memory for -- most likely a typo, the read-side counterpart to
// internal/project.ValidateProjectID's write-side rejection -- and at
// least one existing project key is a plausible near-miss. ok is false
// whenever projectFlag is empty, already matches a known project,
// ListProjects itself failed, or nothing is close enough to suggest;
// callers should fall back to their normal zero-result message in every
// such case.
func projectSuggestionNote(ctx context.Context, sqlDB *sql.DB, projectFlag string) (note string, ok bool) {
	if projectFlag == "" {
		return "", false
	}
	projects, err := memory.NewStore(sqlDB).ListProjects(ctx)
	if err != nil {
		return "", false
	}
	keys := make([]string, len(projects))
	for i, p := range projects {
		keys[i] = p.ProjectID
		if project.KeyMatches(p.ProjectID, projectFlag) {
			return "", false
		}
	}
	suggestions := project.SuggestProjectKeys(projectFlag, keys)
	if len(suggestions) == 0 {
		return "", false
	}
	return fmt.Sprintf("mom: %q does not match any known project -- did you mean %s? (see `mom project list`)",
		projectFlag, strings.Join(suggestions, ", ")), true
}
