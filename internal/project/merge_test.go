package project

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mom/internal/db"
)

const mergeSource = "github.com-personal/owner/repo"
const mergeDestination = "github.com/owner/repo"

func mergeTestDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mom.db")
	database, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := db.Migrate(database, path); err != nil {
		t.Fatal(err)
	}
	mergeExec(t, database, `INSERT INTO memories(id, type, status, project_id, title, summary, body, updated_at)
		VALUES ('M-source', 'decision', 'verified', ?, 'Original title', 'Original summary', 'Original body', '2026-01-02 03:04:05')`, mergeSource)
	mergeExec(t, database, `INSERT INTO memories(id, type, status, project_id, title, summary)
		VALUES ('M-target', 'decision', 'verified', ?, 'Target', 'Target')`, mergeDestination)
	mergeExec(t, database, `INSERT INTO memory_tags VALUES ('M-source', 'pagination')`)
	mergeExec(t, database, `INSERT INTO memory_evidence(memory_id, evidence) VALUES ('M-source', 'User decision')`)
	mergeExec(t, database, `INSERT INTO memory_relations(memory_id, related_memory_id, relation_type) VALUES ('M-source', 'M-target', 'related-to')`)
	mergeExec(t, database, `INSERT INTO projects VALUES (?, ?, 'owner', 'source-remote', '2025-01-01', '2026-01-01')`, mergeSource, mergeSource)
	mergeExec(t, database, `INSERT INTO projects VALUES (?, ?, 'owner', 'target-remote', '2025-06-01', '2026-02-01')`, mergeDestination, mergeDestination)
	mergeExec(t, database, `INSERT INTO sessions(id, agent, project_id, started_at, status) VALUES ('S1', 'pi', ?, '2026-01-01', 'active')`, mergeSource)
	mergeExec(t, database, `INSERT INTO events(id, project_id, type, payload_json, created_at) VALUES ('E1', ?, 'tool-result', '{}', '2026-01-01')`, mergeSource)
	mergeExec(t, database, `INSERT INTO workstreams(id, project_id, branch, status, updated_at) VALUES ('W-source', ?, 'main', 'active', '2026-01-01')`, mergeSource)
	mergeExec(t, database, `INSERT INTO project_config VALUES (?, 'context.max_memories', '5', '2026-01-01')`, mergeSource)
	mergeExec(t, database, `INSERT INTO directory_projects VALUES ('/checkout', ?)`, mergeSource)
	mergeExec(t, database, `INSERT INTO project_aliases VALUES ('old-host/owner/repo', ?)`, mergeSource)
	return database
}

func mergeExec(t *testing.T, database *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := database.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func mergeScalar(t *testing.T, database *sql.DB, query string, args ...any) string {
	t.Helper()
	var got string
	if err := database.QueryRow(query, args...).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestProjectMergePreviewDoesNotMutate(t *testing.T) {
	database := mergeTestDB(t)
	p, err := PreviewMerge(context.Background(), database, mergeSource, mergeDestination)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Counts) != len(mergeScopes) || len(p.Conflicts) != 0 || p.BackupPath != "" {
		t.Fatalf("unexpected preview: %+v", p)
	}
	if got := mergeScalar(t, database, `SELECT project_id FROM memories WHERE id = 'M-source'`); got != mergeSource {
		t.Fatalf("preview moved source to %q", got)
	}
	if got := mergeScalar(t, database, `SELECT COUNT(*) FROM project_aliases WHERE alias_key = ?`, mergeSource); got != "0" {
		t.Fatal("preview created redirect")
	}
}

func TestProjectMergeApplyPreservesKnowledgeAndRedirects(t *testing.T) {
	database := mergeTestDB(t)
	p, err := ApplyMerge(context.Background(), database, mergeSource, mergeDestination, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.BackupPath); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	backup, err := db.Open(p.BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer backup.Close()
	if got := mergeScalar(t, backup, `SELECT project_id FROM memories WHERE id = 'M-source'`); got != mergeSource {
		t.Fatalf("backup lost pre-merge scope: %q", got)
	}
	if got := mergeScalar(t, database, `SELECT project_id || '|' || title || '|' || summary || '|' || body || '|' || strftime('%Y-%m-%d %H:%M:%S', updated_at) FROM memories WHERE id = 'M-source'`); got != mergeDestination+"|Original title|Original summary|Original body|2026-01-02 03:04:05" {
		t.Fatalf("memory changed: %q", got)
	}
	for _, table := range []string{"memory_tags", "memory_evidence", "memory_relations"} {
		if got := mergeScalar(t, database, `SELECT COUNT(*) FROM `+table+` WHERE memory_id = 'M-source'`); got != "1" {
			t.Fatalf("%s attachments lost", table)
		}
	}
	for _, scope := range mergeScopes {
		if got := mergeScalar(t, database, `SELECT COUNT(*) FROM `+scope.table+` WHERE `+scope.column+` = ?`, mergeSource); got != "0" {
			t.Fatalf("%s still contains source scope", scope.table)
		}
	}
	if got := mergeScalar(t, database, `SELECT remote_url FROM projects WHERE project_key = ?`, mergeDestination); got != "target-remote" {
		t.Fatalf("destination metadata overwritten: %q", got)
	}
	if got := mergeScalar(t, database, `SELECT COUNT(*) FROM memories`); got != "2" {
		t.Fatalf("memory count changed: %s", got)
	}
	for _, alias := range []string{mergeSource, "old-host/owner/repo"} {
		got, err := ResolveAlias(context.Background(), database, alias)
		if err != nil || got != mergeDestination {
			t.Fatalf("redirect %q: %q, %v", alias, got, err)
		}
	}
}

func TestProjectMergeConflictsRequireDestinationPreference(t *testing.T) {
	database := mergeTestDB(t)
	mergeExec(t, database, `INSERT INTO project_config VALUES (?, 'context.max_memories', '3', '2026-01-01')`, mergeDestination)
	mergeExec(t, database, `INSERT INTO workstreams(id, project_id, branch, status, updated_at) VALUES ('W-target', ?, 'main', 'active', '2026-01-01')`, mergeDestination)
	p, err := PreviewMerge(context.Background(), database, mergeSource, mergeDestination)
	if err != nil || len(p.Conflicts) != 2 {
		t.Fatalf("preview conflicts: %+v, %v", p.Conflicts, err)
	}
	if _, err := ApplyMerge(context.Background(), database, mergeSource, mergeDestination, false); err == nil {
		t.Fatal("expected conflict refusal")
	}
	if got := mergeScalar(t, database, `SELECT status FROM workstreams WHERE id = 'W-source'`); got != "active" {
		t.Fatal("failed apply changed source status")
	}
	if _, err := ApplyMerge(context.Background(), database, mergeSource, mergeDestination, true); err != nil {
		t.Fatal(err)
	}
	if got := mergeScalar(t, database, `SELECT config_value FROM project_config WHERE project_key = ?`, mergeDestination); got != "3" {
		t.Fatalf("destination config changed: %q", got)
	}
	if got := mergeScalar(t, database, `SELECT status FROM workstreams WHERE id = 'W-source'`); got != "abandoned" {
		t.Fatalf("source conflict status: %q", got)
	}
	if got := mergeScalar(t, database, `SELECT status FROM workstreams WHERE id = 'W-target'`); got != "active" {
		t.Fatalf("target conflict status: %q", got)
	}
}

func TestProjectMergeRollsBackOnWriteFailure(t *testing.T) {
	database := mergeTestDB(t)
	mergeExec(t, database, `CREATE TRIGGER fail_merge BEFORE UPDATE OF project_id ON events BEGIN SELECT RAISE(ABORT, 'injected merge failure'); END`)
	p, err := ApplyMerge(context.Background(), database, mergeSource, mergeDestination, false)
	if err == nil || !strings.Contains(err.Error(), "injected merge failure") {
		t.Fatalf("expected injected failure, got %v", err)
	}
	if p.BackupPath == "" {
		t.Fatal("failed merge omitted backup")
	}
	for _, query := range []string{`SELECT project_id FROM memories WHERE id = 'M-source'`, `SELECT project_id FROM sessions WHERE id = 'S1'`} {
		if got := mergeScalar(t, database, query); got != mergeSource {
			t.Fatalf("partial merge persisted: %q", got)
		}
	}
	if got := mergeScalar(t, database, `SELECT COUNT(*) FROM projects WHERE project_key = ?`, mergeSource); got != "1" {
		t.Fatal("source registry deletion persisted")
	}
}

func TestProjectMergeValidatesExactKeysAndAliasCycles(t *testing.T) {
	database := mergeTestDB(t)
	for _, tc := range []struct{ from, into string }{
		{"", mergeDestination}, {"unknown", mergeDestination}, {mergeSource, mergeSource},
		{mergeSource, "repo"}, {mergeSource, "git@github.com:owner/repo.git"}, {mergeSource, "local:unknown"},
	} {
		if _, err := PreviewMerge(context.Background(), database, tc.from, tc.into); err == nil {
			t.Errorf("accepted %q -> %q", tc.from, tc.into)
		}
	}
	mergeExec(t, database, `INSERT INTO project_aliases VALUES ('github.com/owner/alias', ?)`, mergeSource)
	if _, err := PreviewMerge(context.Background(), database, mergeSource, "github.com/owner/alias"); err == nil {
		t.Fatal("accepted destination alias cycle")
	}
}

func TestProjectMergeIntoNewDestination(t *testing.T) {
	database := mergeTestDB(t)
	const destination = "github.com/owner/selected"
	if _, err := ApplyMerge(context.Background(), database, mergeSource, destination, false); err != nil {
		t.Fatal(err)
	}
	if got := mergeScalar(t, database, `SELECT project_key FROM projects WHERE project_key = ?`, destination); got != destination {
		t.Fatalf("missing new registry row: %q", got)
	}
	if got := mergeScalar(t, database, `SELECT project_id FROM memories WHERE id = 'M-target'`); got != mergeDestination {
		t.Fatal("unselected project moved")
	}
}
