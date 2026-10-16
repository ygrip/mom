package recovery

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestImportHonorsProjectMergeAndDirectoryBindings(t *testing.T) {
	for _, withDirectory := range []bool{false, true} {
		name := "alias"
		if withDirectory {
			name = "directory"
		}
		t.Run(name, func(t *testing.T) {
			sqlDB := newTestDB(t)
			const target = "github.com/owner/selected"
			const old = "github.com-personal/owner/old"
			if _, err := sqlDB.Exec(`INSERT INTO project_aliases VALUES (?, ?)`, old, target); err != nil {
				t.Fatal(err)
			}
			ev := testEvent("offline-session")
			ev.Project = old
			if withDirectory {
				cwd, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := sqlDB.Exec(`INSERT INTO directory_projects VALUES (?, ?)`, cwd, target); err != nil {
					t.Fatal(err)
				}
				// The hook has a changed remote, not the chosen directory identity.
				ev.Project = "github.com/owner/changed-remote"
				ev.Payload, err = json.Marshal(map[string]string{"cwd": cwd})
				if err != nil {
					t.Fatal(err)
				}
			}
			recoveryDir := t.TempDir()
			if err := WriteEvent(recoveryDir, ev); err != nil {
				t.Fatal(err)
			}
			if _, err := Import(context.Background(), sqlDB, recoveryDir); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := sqlDB.QueryRow(`SELECT project_id FROM events WHERE session_id = 'offline-session'`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != target {
				t.Fatalf("offline event recreated old scope: %q, want %q", got, target)
			}
		})
	}
}
