package db

import "testing"

func TestProjectBindingsMigrationPreservesExistingLocalIdentities(t *testing.T) {
	sqlDB, path := openTestDB(t)
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	var earlier []migration
	for _, m := range migrations {
		if m.Version < 19 {
			earlier = append(earlier, m)
		}
	}
	if err := applyMigrations(sqlDB, path, earlier); err != nil {
		t.Fatal(err)
	}
	mustExec(t, sqlDB, `INSERT INTO local_projects(id, current_root_path, git_fingerprint) VALUES ('git-id', '/checkout', 'fingerprint')`)
	mustExec(t, sqlDB, `INSERT INTO path_projects(id, canonical_path) VALUES ('path-id', '/notes')`)
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatal(err)
	}
	for root, want := range map[string]string{"/checkout": "local:git-id", "/notes": "localpath:path-id"} {
		var got string
		if err := sqlDB.QueryRow(`SELECT project_key FROM directory_projects WHERE root_path = ?`, root).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s bound to %s, want %s", root, got, want)
		}
	}
	if err := Migrate(sqlDB, path); err != nil {
		t.Fatalf("second migration: %v", err)
	}
}
