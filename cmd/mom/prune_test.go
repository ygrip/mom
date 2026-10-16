package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"mom/internal/memory"
)

// TestPrune_DryRunListsAndChangesNothing_ApplyDeletes covers the command end
// to end: the default is a dry run that prints id, project and reason for
// each candidate and deletes nothing; --apply deletes exactly those.
func TestPrune_DryRunListsAndChangesNothing_ApplyDeletes(t *testing.T) {
	setupCLIEnv(t)

	sqlDB, err := openDB()
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	old := time.Now().AddDate(0, 0, -60)
	store := memory.NewStore(sqlDB)
	for id, status := range map[string]memory.Status{"PR-OLD": memory.StatusInvalidated, "PR-KEEP": memory.StatusActive} {
		if err := store.Create(context.Background(), &memory.Memory{
			ID: id, Type: memory.TypeLearning, Status: status,
			ProjectID: sql.NullString{String: "github.com/acme/app", Valid: true},
			Title:     "title " + id, Summary: "summary " + id,
			CreatedAt: old, UpdatedAt: old,
			Body: sql.NullString{String: "body", Valid: true},
		}); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	sqlDB.Close()

	dry := mustRun(t, "prune")
	assertMentions(t, "mom prune (dry run)", dry,
		[]string{"dry run", "nothing changed", "PR-OLD", "github.com/acme/app", "invalidated more than 14 days ago", "--apply"},
		[]string{"PR-KEEP"})
	assertMentions(t, "mom knows after a dry run",
		mustRun(t, "knows", "--project", "github.com/acme/app", "--limit", "10"), []string{"PR-OLD", "PR-KEEP"}, nil)

	applied := mustRun(t, "prune", "--apply")
	assertMentions(t, "mom prune --apply", applied, []string{"deleting 1 memories", "PR-OLD", "deleted 1 memories"}, []string{"PR-KEEP"})
	assertMentions(t, "mom knows after --apply",
		mustRun(t, "knows", "--project", "github.com/acme/app", "--limit", "10"), []string{"PR-KEEP"}, []string{"PR-OLD"})

	if again := mustRun(t, "prune"); !strings.Contains(again, "nothing to prune") {
		t.Fatalf("mom prune after --apply = %q, want it to report nothing to prune", again)
	}
}
