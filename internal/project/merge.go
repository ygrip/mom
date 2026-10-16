package project

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MergeCount describes rows that will move without changing their identifiers.
type MergeCount struct {
	Table string
	Rows  int
}

// MergeConflict requires an explicit choice to preserve the destination value.
type MergeConflict struct {
	Kind        string
	Key         string
	Source      string
	Destination string
}

// MergePreview is also returned after applying a merge. BackupPath is populated
// only for an applied merge; the backup contains the pre-merge database.
type MergePreview struct {
	From, Into string
	Counts     []MergeCount
	Conflicts  []MergeConflict
	BackupPath string
}

type mergeReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

var mergeScopes = []struct{ table, column string }{
	{"memories", "project_id"},
	{"sessions", "project_id"},
	{"events", "project_id"},
	{"workstreams", "project_id"},
	{"projects", "project_key"},
	{"project_config", "project_key"},
	{"directory_projects", "project_key"},
	{"project_aliases", "project_key"},
}

// PreviewMerge uses exact stored source keys, including legacy spellings that
// ordinary project resolution intentionally normalizes away. It never writes.
func PreviewMerge(ctx context.Context, db *sql.DB, from, into string) (MergePreview, error) {
	return previewMerge(ctx, db, from, into)
}

func previewMerge(ctx context.Context, q mergeReader, from, into string) (MergePreview, error) {
	p := MergePreview{From: from, Into: into}
	if strings.TrimSpace(from) == "" || from != strings.TrimSpace(from) {
		return p, fmt.Errorf("project merge: --from must be an exact non-empty stored key")
	}
	canonical, err := ValidateProjectID(into)
	if err != nil || canonical != into || IsHostless(into) ||
		(!strings.HasPrefix(into, LocalProjectKeyPrefix) && !strings.HasPrefix(into, LocalPathProjectKeyPrefix) && strings.Count(into, "/") < 2) {
		return p, fmt.Errorf("project merge: --into must be a canonical full project key")
	}
	if from == into {
		return p, fmt.Errorf("project merge: source and destination must differ")
	}
	var aliasTarget string
	err = q.QueryRowContext(ctx, `SELECT project_key FROM project_aliases WHERE alias_key = ?`, into).Scan(&aliasTarget)
	if err == nil {
		return p, fmt.Errorf("project merge: destination %q is an alias of %q; select its final project key", into, aliasTarget)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return p, fmt.Errorf("project merge: inspect destination alias: %w", err)
	}
	total := 0
	for _, scope := range mergeScopes {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+scope.table+` WHERE `+scope.column+` = ?`, from).Scan(&n); err != nil {
			return p, fmt.Errorf("project merge: count %s: %w", scope.table, err)
		}
		p.Counts = append(p.Counts, MergeCount{Table: scope.table, Rows: n})
		total += n
	}
	if total == 0 {
		return p, fmt.Errorf("project merge: unknown source project %q", from)
	}
	if strings.HasPrefix(into, LocalProjectKeyPrefix) || strings.HasPrefix(into, LocalPathProjectKeyPrefix) {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM (
			SELECT project_key FROM projects UNION SELECT project_id FROM memories
			UNION SELECT project_key FROM directory_projects
			UNION SELECT 'local:' || id FROM local_projects
			UNION SELECT 'localpath:' || id FROM path_projects
		) WHERE project_key = ?`, into).Scan(&n); err != nil {
			return p, fmt.Errorf("project merge: inspect local destination: %w", err)
		}
		if n == 0 {
			return p, fmt.Errorf("project merge: unknown local destination %q", into)
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT s.config_key, s.config_value, d.config_value
		FROM project_config s JOIN project_config d ON d.config_key = s.config_key
		WHERE s.project_key = ? AND d.project_key = ? AND s.config_value <> d.config_value
		ORDER BY s.config_key`, from, into)
	if err != nil {
		return p, fmt.Errorf("project merge: inspect config conflicts: %w", err)
	}
	for rows.Next() {
		c := MergeConflict{Kind: "config"}
		if err := rows.Scan(&c.Key, &c.Source, &c.Destination); err != nil {
			rows.Close()
			return p, err
		}
		p.Conflicts = append(p.Conflicts, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return p, err
	}
	rows, err = q.QueryContext(ctx, `SELECT s.id, COALESCE(s.branch, '(no branch)'), d.id
		FROM workstreams s JOIN workstreams d ON d.branch IS s.branch
		WHERE s.project_id = ? AND d.project_id = ? AND s.status = 'active' AND d.status = 'active'
		ORDER BY s.id, d.id`, from, into)
	if err != nil {
		return p, fmt.Errorf("project merge: inspect workstream conflicts: %w", err)
	}
	for rows.Next() {
		c := MergeConflict{Kind: "workstream"}
		if err := rows.Scan(&c.Source, &c.Key, &c.Destination); err != nil {
			rows.Close()
			return p, err
		}
		p.Conflicts = append(p.Conflicts, c)
	}
	err = rows.Err()
	rows.Close()
	return p, err
}

// ApplyMerge takes a SQLite snapshot, then revalidates and moves all scope data
// in one transaction. Conflicting source config is discarded and conflicting
// source workstreams abandoned only when preferDestination is explicit.
func ApplyMerge(ctx context.Context, db *sql.DB, from, into string, preferDestination bool) (MergePreview, error) {
	p, err := PreviewMerge(ctx, db, from, into)
	if err != nil {
		return p, err
	}
	if len(p.Conflicts) != 0 && !preferDestination {
		return p, fmt.Errorf("project merge: %d conflicts; review preview and pass --prefer-destination to keep destination config and active workstreams", len(p.Conflicts))
	}
	backup, err := backupForMerge(ctx, db)
	if err != nil {
		return p, err
	}
	p.BackupPath = backup
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	validated, err := previewMerge(ctx, tx, from, into)
	if err != nil {
		return p, err
	}
	validated.BackupPath = backup
	p = validated
	if len(p.Conflicts) != 0 && !preferDestination {
		return p, fmt.Errorf("project merge: conflicts appeared after preview; no changes applied")
	}
	exec := func(query string, args ...any) error {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("project merge: %w", err)
		}
		return nil
	}
	if preferDestination {
		if err := exec(`UPDATE workstreams SET status = 'abandoned'
			WHERE project_id = ? AND status = 'active' AND EXISTS (
			SELECT 1 FROM workstreams d WHERE d.project_id = ? AND d.status = 'active' AND d.branch IS workstreams.branch)`, from, into); err != nil {
			return p, err
		}
	}
	// Destination metadata wins; source fills missing fields and extends history.
	if err := exec(`INSERT INTO projects (id, project_key, organization, remote_url, first_seen_at, last_seen_at)
		SELECT ?, ?, organization, remote_url, first_seen_at, last_seen_at FROM projects WHERE project_key = ?
		ON CONFLICT(project_key) DO UPDATE SET
		first_seen_at = MIN(projects.first_seen_at, excluded.first_seen_at),
		last_seen_at = MAX(projects.last_seen_at, excluded.last_seen_at),
		organization = COALESCE(NULLIF(projects.organization, ''), excluded.organization),
		remote_url = COALESCE(NULLIF(projects.remote_url, ''), excluded.remote_url)`, into, into, from); err != nil {
		return p, err
	}
	if err := exec(`DELETE FROM projects WHERE project_key = ?`, from); err != nil {
		return p, err
	}
	if err := exec(`INSERT INTO project_config(project_key, config_key, config_value, updated_at)
		SELECT ?, config_key, config_value, updated_at FROM project_config WHERE project_key = ?
		ON CONFLICT(project_key, config_key) DO NOTHING`, into, from); err != nil {
		return p, err
	}
	if err := exec(`DELETE FROM project_config WHERE project_key = ?`, from); err != nil {
		return p, err
	}
	for _, scope := range mergeScopes {
		if scope.table == "projects" || scope.table == "project_config" {
			continue
		}
		if err := exec(`UPDATE `+scope.table+` SET `+scope.column+` = ? WHERE `+scope.column+` = ?`, into, from); err != nil {
			return p, err
		}
	}
	if err := exec(`INSERT INTO project_aliases(alias_key, project_key) VALUES (?, ?)
		ON CONFLICT(alias_key) DO UPDATE SET project_key = excluded.project_key`, from, into); err != nil {
		return p, err
	}
	if err := tx.Commit(); err != nil {
		return p, fmt.Errorf("project merge: commit: %w", err)
	}
	return p, nil
}

func backupForMerge(ctx context.Context, db *sql.DB) (string, error) {
	rows, err := db.QueryContext(ctx, `PRAGMA database_list`)
	if err != nil {
		return "", fmt.Errorf("project merge: locate database for backup: %w", err)
	}
	var path string
	for rows.Next() {
		var sequence int
		var name, filename string
		if err := rows.Scan(&sequence, &name, &filename); err != nil {
			rows.Close()
			return "", err
		}
		if name == "main" {
			path = filename
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", fmt.Errorf("project merge: applying requires a file-backed database for backup")
	}
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".backup-merge-*")
	if err != nil {
		return "", fmt.Errorf("project merge: create backup: %w", err)
	}
	backup := file.Name()
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("project merge: close backup: %w", err)
	}
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, backup); err != nil {
		if removeErr := os.Remove(backup); removeErr != nil {
			return "", fmt.Errorf("project merge: backup failed: %v; removing incomplete backup failed: %w", err, removeErr)
		}
		return "", fmt.Errorf("project merge: backup failed: %w", err)
	}
	return backup, nil
}
