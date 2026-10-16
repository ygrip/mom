package project

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"mom/internal/db"
)

func TestDirectoryBindingSurvivesRemoteChanges(t *testing.T) {
	requireGit(t)
	dir := newTestRepo(t)
	dbPath := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if err := db.Migrate(sqlDB, dbPath); err != nil {
		t.Fatal(err)
	}
	store := NewLocalProjectStore(sqlDB)
	ctx := context.Background()
	runGit(t, dir, "remote", "add", "origin", "git@github.com:owner/original.git")
	first, err := DetectProjectKeyWithFallback(ctx, store, dir)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "remote", "set-url", "origin", "git@github.com:owner/renamed.git")
	subdir := filepath.Join(dir, "src")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	got, err := DetectProjectKeyWithFallback(ctx, store, subdir)
	if err != nil || got != first {
		t.Fatalf("changed remote: got %q, %v; want %q", got, err, first)
	}
	runGit(t, dir, "remote", "remove", "origin")
	got, err = DetectProjectKeyWithFallback(ctx, store, dir)
	if err != nil || got != first {
		t.Fatalf("removed remote: got %q, %v; want %q", got, err, first)
	}
	other := newTestRepo(t)
	runGit(t, other, "remote", "add", "origin", "git@github.com:owner/other.git")
	got, err = DetectProjectKeyWithFallback(ctx, store, other)
	if err != nil || got == first {
		t.Fatalf("separate directory: got %q, %v", got, err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO project_aliases VALUES ('github.com-personal/owner/legacy', 'github.com/owner/selected')`); err != nil {
		t.Fatal(err)
	}
	clone := newTestRepo(t)
	runGit(t, clone, "remote", "add", "origin", "git@github.com-personal:owner/legacy.git")
	got, err = DetectProjectKeyWithFallback(ctx, store, clone)
	if err != nil || got != "github.com/owner/selected" {
		t.Fatalf("legacy remote in new checkout: got %q, %v", got, err)
	}
}

func TestDirectoryBindingSurvivesAddingGitAndRemote(t *testing.T) {
	requireGit(t)
	dir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if err := db.Migrate(sqlDB, dbPath); err != nil {
		t.Fatal(err)
	}
	store := NewLocalProjectStore(sqlDB)
	ctx := context.Background()
	first, err := DetectProjectKeyWithFallback(ctx, store, dir)
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "remote", "add", "origin", "https://github.com/owner/new.git")
	got, err := DetectProjectKeyWithFallback(ctx, store, dir)
	if err != nil || got != first {
		t.Fatalf("initialized repo: got %q, %v; want %q", got, err, first)
	}
	if _, err := sqlDB.Exec(`INSERT INTO project_aliases VALUES (?, ?)`, first, "github.com/owner/selected"); err != nil {
		t.Fatal(err)
	}
	got, err = DetectProjectKeyWithFallback(ctx, store, dir)
	if err != nil || got != "github.com/owner/selected" {
		t.Fatalf("merged binding: got %q, %v", got, err)
	}
}

func TestResolveAliasRejectsCycle(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mom.db")
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if err := db.Migrate(sqlDB, dbPath); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlDB.Exec(`INSERT INTO project_aliases VALUES ('a', 'b'), ('b', 'a')`); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveAlias(context.Background(), sqlDB, "a"); err == nil {
		t.Fatal("expected alias cycle error")
	}
}
