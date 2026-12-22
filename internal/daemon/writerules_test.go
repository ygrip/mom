package daemon

import (
	"context"
	"strings"
	"testing"

	"mom/internal/config"
	"mom/internal/memory"
)

func rememberRequest(summary string) Request {
	return Request{Remember: &RememberRequest{
		Type: "decision", Title: "Storage engine", Summary: summary,
		ProjectID: "github.com/sample-org/widgets", Status: "verified",
	}}
}

func TestRemember_ReturnsExistingIDForIdenticalMemory(t *testing.T) {
	ctx := context.Background()
	sqlDB := newTestDB(t)

	first := dispatchRemember(ctx, sqlDB, rememberRequest("Use SQLite"))
	again := dispatchRemember(ctx, sqlDB, rememberRequest("Use SQLite"))
	different := dispatchRemember(ctx, sqlDB, rememberRequest("Use SQLite with WAL"))

	if first.Error != nil || again.Error != nil || different.Error != nil {
		t.Fatalf("remember errors: %v %v %v", first.Error, again.Error, different.Error)
	}
	if again.MemoryID != first.MemoryID || different.MemoryID == first.MemoryID {
		t.Errorf("ids = %q, %q, %q; want only the identical write to reuse the first", first.MemoryID, again.MemoryID, different.MemoryID)
	}
}

func TestRemember_RedactsSecrets(t *testing.T) {
	ctx := context.Background()
	sqlDB := newTestDB(t)

	resp := dispatchRemember(ctx, sqlDB, rememberRequest("connect with password=hunter2"))
	if resp.Error != nil {
		t.Fatalf("remember: %v", resp.Error.Message)
	}
	stored, err := memory.NewStore(sqlDB).Get(ctx, resp.MemoryID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if strings.Contains(stored.Summary, "hunter2") {
		t.Errorf("summary stored unredacted: %q", stored.Summary)
	}
}

func TestRemember_DuplicateAddsNewEvidenceOnce(t *testing.T) {
	ctx := context.Background()
	sqlDB := newTestDB(t)

	var id string
	for _, evidence := range []string{"first run", "second run", "second run"} {
		req := rememberRequest("Use SQLite")
		req.Remember.Evidence = []string{evidence}
		resp := dispatchRemember(ctx, sqlDB, req)
		if resp.Error != nil {
			t.Fatalf("remember: %v", resp.Error.Message)
		}
		id = resp.MemoryID
	}

	stored, err := memory.NewStore(sqlDB).Get(ctx, id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(stored.Evidence) != 2 {
		t.Errorf("evidence = %q, want both distinct entries once", stored.Evidence)
	}
}

func TestSupersede_VerifiedMemoryKeepsItsProject(t *testing.T) {
	ctx := context.Background()
	sqlDB := newTestDB(t)
	old := dispatchRemember(ctx, sqlDB, rememberRequest("Use SQLite"))

	replacement := rememberRequest("Use SQLite with WAL").Remember
	replacement.ProjectID = ""
	replacement.Status = ""
	cfg := config.DefaultConfig()
	resp := Dispatch(ctx, sqlDB, &cfg, Request{
		Version: CurrentVersion, Action: ActionSupersede, MemoryID: old.MemoryID,
		CWD: t.TempDir(), Remember: replacement,
	})

	if resp.Error != nil {
		t.Fatalf("supersede: %v", resp.Error.Message)
	}
	if resp.Project != "github.com/sample-org/widgets" {
		t.Errorf("replacement project = %q, want the old memory's project", resp.Project)
	}
}

func TestSessionStart_RepeatedForSameSessionSucceeds(t *testing.T) {
	ctx := context.Background()
	sqlDB := newTestDB(t)
	cfg := config.DefaultConfig()
	req := Request{Session: "resumed", Agent: "claude", CWD: t.TempDir()}

	for _, attempt := range []string{"start", "resume"} {
		if resp := dispatchSessionStart(ctx, sqlDB, &cfg, req); resp.Error != nil {
			t.Errorf("%s: %v", attempt, resp.Error.Message)
		}
	}
}
