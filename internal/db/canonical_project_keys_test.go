// canonical_project_keys_test.go covers migration 0018, which rewrites stored
// project keys to their canonical form and merges the duplicates two
// spellings of one project left behind.
//
// Like normalize_project_keys_test.go, it replays the migration's SQL over an
// already-migrated database seeded with legacy rows: Migrate applies every
// migration to a fresh database in one go, so there is no moment at which
// legacy rows could be seeded mid-sequence.
package db

import (
	"database/sql"
	"sort"
	"strings"
	"testing"
	"time"

	"mom/internal/project"
)

// at is a UTC timestamp on the given date and hour, matching the
// "YYYY-MM-DD HH:MM:SS" strings the seed helpers below write.
func at(year int, month time.Month, day, hour int) time.Time {
	return time.Date(year, month, day, hour, 0, 0, 0, time.UTC)
}

func applyCanonicalProjectKeys(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	for _, m := range migrations {
		if m.Version != 18 {
			continue
		}
		if _, err := sqlDB.Exec(m.SQL); err != nil {
			t.Fatalf("apply migration %d (%s): %v", m.Version, m.Name, err)
		}
		return
	}
	t.Fatal("migration 18 (canonical_project_keys) not found among embedded migrations")
}

func migratedDB(t *testing.T) *sql.DB {
	t.Helper()
	sqlDB, path := openTestDB(t)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return sqlDB
}

func mustExec(t *testing.T, sqlDB *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := sqlDB.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", strings.Join(strings.Fields(query), " "), err)
	}
}

func seedProjectRow(t *testing.T, sqlDB *sql.DB, key, org, remote, first, last string) {
	t.Helper()
	mustExec(t, sqlDB, `
		INSERT INTO projects (id, project_key, organization, remote_url, first_seen_at, last_seen_at)
		VALUES (?, ?, ?, ?, ?, ?)`, key, key, org, remote, first, last)
}

func seedWorkstream(t *testing.T, sqlDB *sql.DB, id, projectID, branch, status, updatedAt string) {
	t.Helper()
	mustExec(t, sqlDB, `
		INSERT INTO workstreams (id, project_id, branch, status, updated_at) VALUES (?, ?, ?, ?, ?)`,
		id, projectID, branch, status, updatedAt)
}

func column(t *testing.T, sqlDB *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := sqlDB.Query(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v sql.NullString
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v.String)
	}
	sort.Strings(out)
	return out
}

func joinedColumn(t *testing.T, sqlDB *sql.DB, query string, args ...any) string {
	t.Helper()
	return strings.Join(column(t, sqlDB, query, args...), ",")
}

func memoryProject(t *testing.T, sqlDB *sql.DB, id string) string {
	t.Helper()
	var key sql.NullString
	if err := sqlDB.QueryRow(`SELECT project_id FROM memories WHERE id = ?`, id).Scan(&key); err != nil {
		t.Fatalf("read project of %s: %v", id, err)
	}
	return key.String
}

// TestCanonicalProjectKeys_FoldsSSHAliasAndMergesTheProjectRows is the real
// case: one repository known as both github.com-personal/ygrip/punakawan and
// github.com/ygrip/punakawan.
func TestCanonicalProjectKeys_FoldsSSHAliasAndMergesTheProjectRows(t *testing.T) {
	sqlDB := migratedDB(t)

	seedMemoryRow(t, sqlDB, "A1", "github.com-personal/ygrip/punakawan", sql.NullString{String: "ygrip", Valid: true})
	seedMemoryRow(t, sqlDB, "A2", "github.com/ygrip/punakawan", sql.NullString{})
	seedMemoryRow(t, sqlDB, "G1", "gitlab.com-work/team/api", sql.NullString{})
	seedMemoryRow(t, sqlDB, "B1", "bitbucket.org-work/team/web", sql.NullString{})

	// Both projects rows exist; the alias row is the older and carries the
	// original remote URL, the canonical row is the more recently seen.
	seedProjectRow(t, sqlDB, "github.com-personal/ygrip/punakawan", "ygrip", "git@github.com-personal:ygrip/punakawan.git",
		"2026-09-05 09:00:00", "2026-09-20 09:00:00")
	seedProjectRow(t, sqlDB, "github.com/ygrip/punakawan", "", "git@github.com:ygrip/punakawan.git",
		"2026-09-10 09:00:00", "2026-10-05 09:00:00")

	applyCanonicalProjectKeys(t, sqlDB)

	for id, want := range map[string]string{
		"A1": "github.com/ygrip/punakawan",
		"A2": "github.com/ygrip/punakawan",
		"G1": "gitlab.com/team/api",
		"B1": "bitbucket.org/team/web",
	} {
		if got := memoryProject(t, sqlDB, id); got != want {
			t.Errorf("memory %s project_id = %q, want %q", id, got, want)
		}
	}

	var (
		n                   int
		org, remote         string
		firstSeen, lastSeen time.Time
	)
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM projects WHERE project_key LIKE '%punakawan'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("projects rows for punakawan = %d, want the two spellings merged into 1", n)
	}
	if err := sqlDB.QueryRow(`
		SELECT organization, remote_url, first_seen_at, last_seen_at FROM projects
		 WHERE id = 'github.com/ygrip/punakawan' AND project_key = 'github.com/ygrip/punakawan'`,
	).Scan(&org, &remote, &firstSeen, &lastSeen); err != nil {
		t.Fatalf("canonical projects row: %v", err)
	}
	if want := at(2026, 9, 5, 9); !firstSeen.Equal(want) || !lastSeen.Equal(at(2026, 10, 5, 9)) {
		t.Errorf("merged seen range = [%s, %s], want [%s, %s]: the earliest first and the latest last",
			firstSeen, lastSeen, want, at(2026, 10, 5, 9))
	}
	if remote != "git@github.com:ygrip/punakawan.git" {
		t.Errorf("merged remote_url = %q, want the canonical row's own", remote)
	}
	if org != "ygrip" {
		t.Errorf("merged organization = %q, want it filled from the alias row (the canonical had none)", org)
	}
}

func TestCanonicalProjectKeys_LeavesCanonicalAndUnrelatedKeysAlone(t *testing.T) {
	sqlDB := migratedDB(t)

	untouched := map[string]string{
		"U1": "github.com/acme/api",                  // already canonical
		"U2": "my-github.com/team/repo",              // looks like an alias; is not one
		"U3": "git.example.com:2222/team/project",    // self-hosted with a port
		"U4": "local:3f9a1c2b",                       // remote-less repository
		"U5": "localpath:a7f4ff5d7955c1db794f692158", // non-Git directory
		"U6": "gitlab.mycorp.com-work/team/api",      // alias of a host only ssh config can resolve
	}
	for id, key := range untouched {
		seedMemoryRow(t, sqlDB, id, key, sql.NullString{})
	}

	applyCanonicalProjectKeys(t, sqlDB)

	for id, want := range untouched {
		if got := memoryProject(t, sqlDB, id); got != want {
			t.Errorf("memory %s project_id = %q, want it left as %q", id, got, want)
		}
	}
}

func TestCanonicalProjectKeys_ResolvesHostlessKeysOnlyWhenUnambiguous(t *testing.T) {
	sqlDB := migratedDB(t)

	// Known projects with a host.
	seedMemoryRow(t, sqlDB, "K1", "github.com/sample-org/project-beta", sql.NullString{})
	seedMemoryRow(t, sqlDB, "K2", "github.com/sample-org/jendral", sql.NullString{})
	seedMemoryRow(t, sqlDB, "K3", "github.com/ygrip/punakawan", sql.NullString{})
	seedMemoryRow(t, sqlDB, "K4", "github.com/example-team/punakawan", sql.NullString{})
	seedMemoryRow(t, sqlDB, "K5", "gitlab.com/team/widgets", sql.NullString{})
	// Known only through an alias: the alias must be folded before it can
	// vouch for a host-less key.
	seedMemoryRow(t, sqlDB, "K6", "github.com-personal/ygrip/raksara", sql.NullString{})
	// Two hosts know the same owner/repo.
	seedMemoryRow(t, sqlDB, "K7", "github.com/acme/twice", sql.NullString{})
	seedMemoryRow(t, sqlDB, "K8", "gitlab.com/acme/twice", sql.NullString{})

	// Host-less keys.
	seedMemoryRow(t, sqlDB, "H1", "sample-org/project-beta", sql.NullString{}) // owner/repo, one match
	seedMemoryRow(t, sqlDB, "H2", "jendral", sql.NullString{})                    // bare, one match
	seedMemoryRow(t, sqlDB, "H3", "punakawan", sql.NullString{})                  // bare, two owners: ambiguous
	seedMemoryRow(t, sqlDB, "H4", "ygrip/punakawan", sql.NullString{})            // owner/repo disambiguates
	seedMemoryRow(t, sqlDB, "H5", "team/widgets", sql.NullString{})               // matches a non-github host
	seedMemoryRow(t, sqlDB, "H6", "acme/never-seen", sql.NullString{})            // no match: github.com, nothing contradicts it
	seedMemoryRow(t, sqlDB, "H7", "ygrip/raksara", sql.NullString{})              // resolved through a folded alias
	seedMemoryRow(t, sqlDB, "H8", "test-cases", sql.NullString{})                 // bare, no match: no owner to invent
	seedMemoryRow(t, sqlDB, "H9", "acme/twice", sql.NullString{})                 // two hosts know it: ambiguous
	seedMemoryRow(t, sqlDB, "HA", "group/sub/never-seen", sql.NullString{})       // longer host-less path: not guessed

	applyCanonicalProjectKeys(t, sqlDB)

	for id, want := range map[string]string{
		"H1": "github.com/sample-org/project-beta",
		"H2": "github.com/sample-org/jendral",
		"H3": "punakawan",
		"H4": "github.com/ygrip/punakawan",
		"H5": "gitlab.com/team/widgets",
		"H6": "github.com/acme/never-seen",
		"H7": "github.com/ygrip/raksara",
		"H8": "test-cases",
		"H9": "acme/twice",
		"HA": "group/sub/never-seen",
		"K6": "github.com/ygrip/raksara",
	} {
		if got := memoryProject(t, sqlDB, id); got != want {
			t.Errorf("memory %s project_id = %q, want %q", id, got, want)
		}
	}
}

func TestCanonicalProjectKeys_RenamesAnAliasProjectRowWhenNoCanonicalRowExists(t *testing.T) {
	sqlDB := migratedDB(t)
	seedProjectRow(t, sqlDB, "github.com-personal/ygrip/pi-jar", "ygrip", "git@github.com-personal:ygrip/pi-jar.git",
		"2026-09-23 11:00:00", "2026-10-04 11:00:00")
	// Two aliases of one repository and no canonical row: one row results.
	seedProjectRow(t, sqlDB, "github.com-personal/ygrip/testara", "ygrip", "git@github.com-personal:ygrip/testara.git",
		"2026-09-25 15:00:00", "2026-09-26 12:00:00")
	seedProjectRow(t, sqlDB, "github.com-work/ygrip/testara", "", "",
		"2026-09-01 08:00:00", "2026-09-30 08:00:00")

	applyCanonicalProjectKeys(t, sqlDB)

	if got := joinedColumn(t, sqlDB, `SELECT project_key FROM projects`); got != "github.com/ygrip/pi-jar,github.com/ygrip/testara" {
		t.Fatalf("projects = [%s], want exactly the two canonical rows", got)
	}
	var (
		id, remote  string
		first, last time.Time
	)
	if err := sqlDB.QueryRow(`SELECT id, remote_url, first_seen_at, last_seen_at FROM projects WHERE project_key = 'github.com/ygrip/pi-jar'`).
		Scan(&id, &remote, &first, &last); err != nil {
		t.Fatal(err)
	}
	if id != "github.com/ygrip/pi-jar" {
		t.Errorf("renamed row id = %q, want it to follow project_key", id)
	}
	if remote != "git@github.com-personal:ygrip/pi-jar.git" {
		t.Errorf("renamed row lost its remote_url: %q", remote)
	}
	if err := sqlDB.QueryRow(`SELECT remote_url, first_seen_at, last_seen_at FROM projects WHERE project_key = 'github.com/ygrip/testara'`).
		Scan(&remote, &first, &last); err != nil {
		t.Fatal(err)
	}
	if !first.Equal(at(2026, 9, 1, 8)) || !last.Equal(at(2026, 9, 30, 8)) {
		t.Errorf("two merged aliases' seen range = [%s, %s], want [%s, %s]", first, last, at(2026, 9, 1, 8), at(2026, 9, 30, 8))
	}
	if remote != "git@github.com-personal:ygrip/testara.git" {
		t.Errorf("merged remote_url = %q, want the non-empty one", remote)
	}
}

func TestCanonicalProjectKeys_RewritesWorkstreamsSessionsAndEvents(t *testing.T) {
	sqlDB := migratedDB(t)
	const alias = "github.com-personal/ygrip/punakawan"
	const canonical = "github.com/ygrip/punakawan"
	seedMemoryRow(t, sqlDB, "M1", canonical, sql.NullString{})

	seedWorkstream(t, sqlDB, "W1", alias, "main", "completed", "2026-09-08 08:00:00")
	seedWorkstream(t, sqlDB, "W2", "punakawan", "main", "completed", "2026-09-08 09:00:00") // ambiguous below
	seedWorkstream(t, sqlDB, "W3", "github.com-personal/ygrip/raksara", "main", "active", "2026-10-08 01:00:00")
	seedMemoryRow(t, sqlDB, "M2", "github.com/ygrip/raksara", sql.NullString{})
	seedMemoryRow(t, sqlDB, "M3", "github.com/example-team/punakawan", sql.NullString{})

	mustExec(t, sqlDB, `INSERT INTO sessions (id, agent, project_id, started_at, status) VALUES ('S1', 'claude', ?, '2026-10-01 00:00:00', 'ended')`, alias)
	mustExec(t, sqlDB, `INSERT INTO events (id, project_id, type, payload_json, created_at) VALUES ('E1', ?, 'prompt', '{}', '2026-10-01 00:00:00')`, alias)
	mustExec(t, sqlDB, `INSERT INTO events (id, project_id, type, payload_json, created_at) VALUES ('E2', NULL, 'prompt', '{}', '2026-10-01 00:00:00')`)

	applyCanonicalProjectKeys(t, sqlDB)

	if got := joinedColumn(t, sqlDB, `SELECT project_id FROM workstreams`); got != "github.com/ygrip/punakawan,github.com/ygrip/raksara,punakawan" {
		t.Errorf("workstream keys = [%s]; the alias is rewritten and the ambiguous bare name is left", got)
	}
	if got := joinedColumn(t, sqlDB, `SELECT project_id FROM sessions`); got != canonical {
		t.Errorf("session project_id = [%s], want %s", got, canonical)
	}
	if got := joinedColumn(t, sqlDB, `SELECT project_id FROM events WHERE id = 'E1'`); got != canonical {
		t.Errorf("event project_id = [%s], want %s", got, canonical)
	}
	var nullEvent int
	if err := sqlDB.QueryRow(`SELECT COUNT(*) FROM events WHERE id = 'E2' AND project_id IS NULL`).Scan(&nullEvent); err != nil || nullEvent != 1 {
		t.Errorf("an event with no project must stay NULL (count=%d err=%v)", nullEvent, err)
	}
}

func TestCanonicalProjectKeys_MergedDuplicateActiveWorkstreamsKeepOneLive(t *testing.T) {
	sqlDB := migratedDB(t)
	const alias = "github.com-personal/ygrip/punakawan"
	const canonical = "github.com/ygrip/punakawan"
	seedMemoryRow(t, sqlDB, "M1", canonical, sql.NullString{})

	// Same repository, same branch, both active, under the two spellings.
	seedWorkstream(t, sqlDB, "OLD", alias, "main", "active", "2026-09-08 08:00:00")
	seedWorkstream(t, sqlDB, "NEW", canonical, "main", "active", "2026-09-09 08:00:00")
	// A different branch's workstream is a different workstream.
	seedWorkstream(t, sqlDB, "OTHER-BRANCH", alias, "feature/x", "active", "2026-09-01 08:00:00")
	// An unrelated active workstream that this migration does not touch.
	seedWorkstream(t, sqlDB, "BYSTANDER-1", "github.com/acme/api", "main", "active", "2026-09-01 08:00:00")
	seedWorkstream(t, sqlDB, "BYSTANDER-2", "github.com/acme/api", "main", "active", "2026-09-02 08:00:00")

	applyCanonicalProjectKeys(t, sqlDB)

	status := func(id string) string {
		return joinedColumn(t, sqlDB, `SELECT status FROM workstreams WHERE id = ?`, id)
	}
	if got := status("OLD"); got != "abandoned" {
		t.Errorf("the older of two merged active workstreams has status %q, want abandoned", got)
	}
	if got := status("NEW"); got != "active" {
		t.Errorf("the newer of two merged active workstreams has status %q, want active", got)
	}
	if got := status("OTHER-BRANCH"); got != "active" {
		t.Errorf("an active workstream on another branch has status %q, want it untouched", got)
	}
	if status("BYSTANDER-1") != "active" || status("BYSTANDER-2") != "active" {
		t.Errorf("workstreams of a project this migration did not rewrite must not be touched")
	}
	if got := joinedColumn(t, sqlDB, `SELECT COUNT(*) FROM workstreams WHERE id = 'OLD'`); got != "1" {
		t.Error("a merged workstream must be abandoned, never deleted")
	}
}

func TestCanonicalProjectKeys_ProjectConfigCanonicalWinsAndNeverCollides(t *testing.T) {
	sqlDB := migratedDB(t)
	const alias1 = "github.com-personal/ygrip/punakawan"
	const alias2 = "github.com-work/ygrip/punakawan"
	const canonical = "github.com/ygrip/punakawan"
	seedMemoryRow(t, sqlDB, "M1", canonical, sql.NullString{})
	cfg := func(key, name, value string) {
		mustExec(t, sqlDB, `INSERT INTO project_config (project_key, config_key, config_value, updated_at) VALUES (?, ?, ?, '2026-10-01 00:00:00')`, key, name, value)
	}
	cfg(canonical, "context.max_memories", "2") // canonical has its own: must win
	cfg(alias1, "context.max_memories", "9")    // dropped
	cfg(alias1, "context.minimum_score", "0.4") // canonical has none: moved
	cfg(alias2, "context.minimum_score", "0.7") // collides with the one just moved: must not abort

	applyCanonicalProjectKeys(t, sqlDB)

	if got := joinedColumn(t, sqlDB, `SELECT project_key FROM project_config GROUP BY project_key`); got != canonical {
		t.Fatalf("project_config keys = [%s], want everything on %s", got, canonical)
	}
	if got := joinedColumn(t, sqlDB, `SELECT config_value FROM project_config WHERE config_key = 'context.max_memories'`); got != "2" {
		t.Errorf("context.max_memories = [%s], want the canonical key's own value 2", got)
	}
	if got := joinedColumn(t, sqlDB, `SELECT COUNT(*) FROM project_config WHERE config_key = 'context.minimum_score'`); got != "1" {
		t.Errorf("context.minimum_score rows = [%s], want exactly one survivor", got)
	}
}

// TestCanonicalProjectKeys_ChangesNothingElse pins what a corrected row must
// not lose: its updated_at (which drives recency ranking and mom_knows order),
// its searchability, and every other column.
func TestCanonicalProjectKeys_ChangesNothingElse(t *testing.T) {
	sqlDB := migratedDB(t)
	seedMemoryRow(t, sqlDB, "P1", "github.com-personal/ygrip/punakawan", sql.NullString{String: "ygrip", Valid: true})
	seedMemoryRow(t, sqlDB, "P2", "github.com/ygrip/punakawan", sql.NullString{})

	applyCanonicalProjectKeys(t, sqlDB)

	var created, updated, title, org string
	if err := sqlDB.QueryRow(`SELECT created_at, updated_at, title, organization FROM memories WHERE id = 'P1'`).Scan(&created, &updated, &title, &org); err != nil {
		t.Fatal(err)
	}
	if created != "2026-01-01T00:00:00Z" || updated != "2026-01-01T00:00:00Z" || title != "title P1" || org != "ygrip" {
		t.Errorf("row changed beyond its key: created=%q updated=%q title=%q org=%q", created, updated, title, org)
	}
	if got := joinedColumn(t, sqlDB, `SELECT id FROM memories_fts WHERE memories_fts MATCH 'title'`); got != "P1,P2" {
		t.Errorf("full-text index after the rewrite finds [%s], want both memories", got)
	}
}

func TestCanonicalProjectKeys_IsIdempotentAndHarmlessOnAnEmptyDatabase(t *testing.T) {
	empty := migratedDB(t)
	applyCanonicalProjectKeys(t, empty) // nothing to rewrite: must not error

	sqlDB := migratedDB(t)
	seedMemoryRow(t, sqlDB, "I1", "github.com-personal/ygrip/punakawan", sql.NullString{})
	seedMemoryRow(t, sqlDB, "I2", "sample-org/project-beta", sql.NullString{})
	seedMemoryRow(t, sqlDB, "I3", "github.com/sample-org/project-beta", sql.NullString{})
	applyCanonicalProjectKeys(t, sqlDB)
	first := joinedColumn(t, sqlDB, `SELECT id || '=' || project_id FROM memories`)
	applyCanonicalProjectKeys(t, sqlDB)
	if second := joinedColumn(t, sqlDB, `SELECT id || '=' || project_id FROM memories`); second != first {
		t.Fatalf("a second application changed rows:\nfirst:  %s\nsecond: %s", first, second)
	}
	if got := joinedColumn(t, sqlDB, `SELECT name FROM sqlite_temp_master`); got != "" {
		t.Errorf("migration left temp objects behind: [%s]", got)
	}
}

// TestCanonicalProjectKeys_SQLMatchesTheGoRules holds the migration to the
// rules the runtime uses (project.FoldSSHAlias and project.ResolveHostless):
// a stored key must become exactly the key the write path would produce for
// it today.
func TestCanonicalProjectKeys_SQLMatchesTheGoRules(t *testing.T) {
	keys := []string{
		"github.com-personal/ygrip/punakawan",
		"github.com/ygrip/punakawan",
		"github.com-work/sample-org/mom",
		"GitHub.com-Personal/Team/Repo",
		"gitlab.com-work/team/api",
		"bitbucket.org-x/team/web",
		"github.com-/team/repo", // empty alias: not an alias
		"gitlab.com/team/widgets",
		"github.com/sample-org/project-beta",
		"sample-org/project-beta",
		"project-beta",
		"widgets",
		"team/widgets",
		"punakawan",
		"ygrip/punakawan",
		"github.com/example-team/punakawan",
		"nobody/knows-me",
		"Nobody/Knows-Me-Either",
		"group/sub/never-seen",
		"github.com/acme/twice",
		"gitlab.com/acme/twice",
		"acme/twice",
		"localhost/team/thing",
		"git.example.com:2222/team/project",
		"local:3f9a1c2b",
		"localpath:abc123",
	}

	sqlDB := migratedDB(t)
	for i, key := range keys {
		seedMemoryRow(t, sqlDB, "P"+string(rune('A'+i)), key, sql.NullString{})
	}
	applyCanonicalProjectKeys(t, sqlDB)

	// The Go side: fold every key, then resolve host-less ones against the
	// folded keys that have a host.
	folded := make([]string, len(keys))
	for i, k := range keys {
		folded[i] = project.FoldSSHAlias(k)
	}
	for i, key := range keys {
		want := project.ResolveHostless(folded[i], folded)
		if got := memoryProject(t, sqlDB, "P"+string(rune('A'+i))); got != want {
			t.Errorf("key %q: migration produced %q, Go rules produce %q", key, got, want)
		}
	}
}
