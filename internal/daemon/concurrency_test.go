// concurrency_test.go is the core deliverable for bd task mom-7gy.6
// ("Concurrency and writer coordination", MOM_IMPLEMENTATION_PLAN_v2.md
// §38.7 and §50): a stress test proving the daemon's existing design —
// one goroutine per connection, all sharing the single *sql.DB handle
// internal/db.Open configures with SetMaxOpenConns(1), WAL journaling, and
// a 5s busy_timeout — actually delivers the acceptance criteria's literal
// wording: "Parallel Claude+Codex read/write load produces no corruption
// and no lock errors surfaced to hooks; two projects and two sessions per
// project run simultaneously."
//
// Because SetMaxOpenConns(1) means Go's own database/sql connection pool
// fully serializes every query/exec against the single sqlite connection
// before SQLite's own lock manager is ever consulted, SQLITE_BUSY/
// "database is locked" should never be reachable from this daemon at all
// (contention shows up as callers queueing on Go's pool mutex, not as a
// SQLite error) — this test is the proof of that, exercised through the
// real socket/Dispatch path rather than raw SQL.
package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mom/internal/memory"
)

// rememberedMemory records one successful "remember" response so the test
// can independently verify it after all workers finish.
type rememberedMemory struct {
	projectID string
	memoryID  string
	marker    string
}

// TestServe_ConcurrentLoad drives a real Serve instance over the real
// Unix-socket client (Call/TryContext), with projectsCount projects times
// sessionsPerProject simulated agent sessions (alternating "claude" and
// "codex") all hammering it at once with a mix of "remember" (write),
// "search" and "context" (read) calls. It asserts:
//
//   - every call reaches the daemon and gets a reply within its timeout
//     (TryContext's ok=true) — the daemon does not stall or drop
//     connections under concurrent load;
//   - no Response ever carries a lock/busy-shaped error;
//   - no data is lost or corrupted: every memory id a "remember" call
//     reported as created is independently readable via
//     memory.Store.Get, tagged with the right project, and a
//     project-scoped List() sees exactly (and only) that project's
//     writes — nothing lost, nothing bled across projects.
func TestServe_ConcurrentLoad(t *testing.T) {
	sqlDB := newTestDB(t)
	cfg := testConfig()

	socketPath := filepath.Join(shortSocketDir(t), "mom.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveErr := make(chan error, 1)
	go func() { serveErr <- Serve(ctx, socketPath, sqlDB, cfg) }()
	waitForSocket(t, socketPath)

	const (
		projectsCount       = 2
		sessionsPerProject  = 2
		iterationsPerWorker = 30
		callTimeout         = 2 * time.Second
	)

	var wg sync.WaitGroup
	results := make(chan rememberedMemory, projectsCount*sessionsPerProject*iterationsPerWorker)

	for p := 0; p < projectsCount; p++ {
		projectID := fmt.Sprintf("github.com/acme/proj-%d", p)
		for s := 0; s < sessionsPerProject; s++ {
			agent := "claude"
			if s%2 == 1 {
				agent = "codex"
			}
			sessionID := fmt.Sprintf("%s-session-%d", projectID, s)

			wg.Add(1)
			go func(projectID, sessionID, agent string) {
				defer wg.Done()
				runConcurrencyWorker(t, ctx, socketPath, callTimeout, projectID, sessionID, agent, iterationsPerWorker, results)
			}(projectID, sessionID, agent)
		}
	}

	wg.Wait()
	close(results)

	byProject := map[string][]rememberedMemory{}
	for r := range results {
		byProject[r.projectID] = append(byProject[r.projectID], r)
	}

	cancel()
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("Serve returned error after shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return within 5s of context cancellation")
	}

	if len(byProject) != projectsCount {
		t.Fatalf("want successful remembers from %d projects, got %d: %+v", projectsCount, len(byProject), byProject)
	}

	store := memory.NewStore(sqlDB)
	for p := 0; p < projectsCount; p++ {
		projectID := fmt.Sprintf("github.com/acme/proj-%d", p)
		mems := byProject[projectID]
		if len(mems) == 0 {
			t.Errorf("project %q: no memories were successfully remembered", projectID)
			continue
		}

		for _, rm := range mems {
			got, err := store.Get(context.Background(), rm.memoryID)
			if err != nil {
				t.Errorf("project %q: memory %q reported success by the daemon but Store.Get failed: %v", projectID, rm.memoryID, err)
				continue
			}
			if !got.ProjectID.Valid || got.ProjectID.String != projectID {
				t.Errorf("memory %q: want project_id %q, got %+v", rm.memoryID, projectID, got.ProjectID)
			}
			if got.Title != rm.marker {
				t.Errorf("memory %q: want title %q, got %q (data corruption under concurrent writes)", rm.memoryID, rm.marker, got.Title)
			}
		}

		pid := projectID
		listed, err := store.List(context.Background(), memory.Filter{ProjectID: &pid})
		if err != nil {
			t.Fatalf("List(%q): %v", projectID, err)
		}
		if len(listed) != len(mems) {
			t.Errorf("project %q: List returned %d memories, want %d (the number of remembers this project's workers reported as successful) — writes lost or leaked across projects", projectID, len(listed), len(mems))
		}
	}
}

// runConcurrencyWorker simulates one agent session against the real
// daemon socket for the duration of TestServe_ConcurrentLoad: a
// session_start, then a repeating round-robin mix of remember/search/
// context calls, then a session_end. It is safe to run many of these
// concurrently: it shares no mutable state with any other worker except
// the results channel, which provides its own synchronization.
func runConcurrencyWorker(t *testing.T, ctx context.Context, socketPath string, timeout time.Duration, projectID, sessionID, agent string, iterations int, results chan<- rememberedMemory) {
	t.Helper()

	call := func(req Request) Response {
		resp, ok := TryContext(ctx, socketPath, req, timeout)
		if !ok {
			t.Errorf("session %q: action %q: daemon unreachable or timed out under load (ok=false)", sessionID, req.Action)
			return Response{}
		}
		if resp.Error != nil {
			msg := strings.ToLower(resp.Error.Message)
			if strings.Contains(msg, "locked") || strings.Contains(msg, "busy") {
				t.Errorf("session %q: action %q: lock-contention error surfaced to client: %+v", sessionID, req.Action, *resp.Error)
			} else {
				t.Errorf("session %q: action %q: unexpected error response: %+v", sessionID, req.Action, *resp.Error)
			}
		}
		return resp
	}

	call(Request{
		Version: CurrentVersion,
		Action:  ActionSessionStart,
		Session: sessionID,
		Agent:   agent,
		Branch:  "concurrency-test",
	})

	limit := 200
	for i := 0; i < iterations; i++ {
		switch i % 3 {
		case 0:
			marker := fmt.Sprintf("concurrencyprobe-%s-%d", sessionID, i)
			resp := call(Request{
				Version: CurrentVersion,
				Action:  ActionRemember,
				Session: sessionID,
				Agent:   agent,
				Remember: &RememberRequest{
					Type:      "learning",
					Title:     marker,
					Summary:   marker + " summary",
					ProjectID: projectID,
				},
			})
			if resp.MemoryID != "" {
				results <- rememberedMemory{projectID: projectID, memoryID: resp.MemoryID, marker: marker}
			}
		case 1:
			call(Request{
				Version: CurrentVersion,
				Action:  ActionSearch,
				Session: sessionID,
				Agent:   agent,
				Prompt:  "concurrencyprobe",
				Search: &SearchRequest{
					ProjectID: &projectID,
					Limit:     &limit,
				},
			})
		case 2:
			call(Request{
				Version: CurrentVersion,
				Action:  ActionContext,
				Session: sessionID,
				Agent:   agent,
				Prompt:  "concurrencyprobe",
			})
		}
	}

	call(Request{
		Version: CurrentVersion,
		Action:  ActionSessionEnd,
		Session: sessionID,
	})
}
