package memory

import (
	"context"
	"testing"
)

func TestProjectMergeAliasesResolveReadsAndWrites(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	const target = "github.com/acme/selected"
	if err := s.Create(ctx, memoryIn("TARGET", target)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_aliases VALUES
		('gitlab.com/acme/old', ?), ('github.com/acme/old', ?),
		('github.com-personal/acme/legacy', ?)`, target, target, target); err != nil {
		t.Fatal(err)
	}
	for i, typed := range []string{"github.com/acme/old", "gitlab.com/acme/old", "old", "acme/old", "github.com-personal/acme/legacy", "git@github.com-personal:acme/legacy.git"} {
		resolved, ambiguous, err := s.ResolveProject(ctx, typed)
		if err != nil || resolved != target || len(ambiguous) != 0 {
			t.Fatalf("resolve %q = %q, %v, %v", typed, resolved, ambiguous, err)
		}
		// Store.Create accepts full keys or owner/repo, not bare names;
		// CLI/MCP resolve bare names before calling the store.
		if typed == "old" {
			continue
		}
		id := []string{"A", "B", "C", "D", "E", "F"}[i]
		if err := s.Create(ctx, memoryIn(id, typed)); err != nil {
			t.Fatal(err)
		}
		if got := storedProjectID(t, s, id); got != target {
			t.Fatalf("write %q recreated old project: %q", typed, got)
		}
	}
	if err := s.Create(ctx, memoryIn("OTHER", "github.com/other/old")); err != nil {
		t.Fatal(err)
	}
	if _, ambiguous, err := s.ResolveProject(ctx, "old"); err != nil || len(ambiguous) != 2 {
		t.Fatalf("unrelated project must remain ambiguous: %v, %v", ambiguous, err)
	}
}

func TestInsertMemoryRechecksMergeAliasInsideTransaction(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	m := memoryIn("IN-FLIGHT", "github.com/acme/old")
	if err := s.prepare(ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_aliases VALUES ('github.com/acme/old', 'github.com/acme/selected')`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := insertMemoryTx(ctx, tx, m); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := storedProjectID(t, s, m.ID); got != "github.com/acme/selected" {
		t.Fatalf("in-flight write recreated old scope: %q", got)
	}
}
