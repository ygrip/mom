package gc

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"testing"
	"time"

	"mom/internal/memory"
)

var pruneNow = time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)

func daysAgo(n int) time.Time { return pruneNow.AddDate(0, 0, -n) }

func seedPrune(t *testing.T, sqlDB *sql.DB, m *memory.Memory) {
	t.Helper()
	if err := memory.NewStore(sqlDB).Create(context.Background(), m); err != nil {
		t.Fatalf("seed %s: %v", m.ID, err)
	}
}

// pm is a project-scoped memory with a body, last changed at updated; each
// test tweaks only what its criterion looks at.
func pm(id string, status memory.Status, updated time.Time) *memory.Memory {
	m := newMemory(id, status, updated)
	m.ProjectID = sql.NullString{String: "github.com/acme/app", Valid: true}
	m.Body = sql.NullString{String: "a real body", Valid: true}
	return m
}

func dupMemory(id, title, project string, status memory.Status, updated time.Time) *memory.Memory {
	m := pm(id, status, updated)
	m.Title = title
	m.ProjectID = sql.NullString{String: project, Valid: true}
	return m
}

func setUses(t *testing.T, sqlDB *sql.DB, id string, successful, harmful int) {
	t.Helper()
	if _, err := sqlDB.Exec(`UPDATE memories SET successful_uses = ?, harmful_uses = ? WHERE id = ?`, successful, harmful, id); err != nil {
		t.Fatalf("set uses of %s: %v", id, err)
	}
}

func pruneIDs(cs []PruneCandidate) string {
	ids := make([]string, len(cs))
	for i, c := range cs {
		ids[i] = c.ID
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

func find(cs []PruneCandidate, id string) *PruneCandidate {
	for i := range cs {
		if cs[i].ID == id {
			return &cs[i]
		}
	}
	return nil
}

func countRows(t *testing.T, sqlDB *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := sqlDB.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestPrune_SelectsExactlyTheDocumentedCriteria(t *testing.T) {
	sqlDB := newTestSQLDB(t)

	seedPrune(t, sqlDB, pm("INV-OLD", memory.StatusInvalidated, daysAgo(20)))
	seedPrune(t, sqlDB, pm("INV-NEW", memory.StatusInvalidated, daysAgo(5)))
	seedPrune(t, sqlDB, pm("INV-EDGE", memory.StatusInvalidated, daysAgo(14))) // exactly 14 days is not "more than"
	seedPrune(t, sqlDB, pm("SUP-OLD", memory.StatusSuperseded, daysAgo(40)))
	seedPrune(t, sqlDB, pm("SUP-NEW", memory.StatusSuperseded, daysAgo(10)))
	seedPrune(t, sqlDB, pm("ACTIVE-ANCIENT", memory.StatusActive, daysAgo(400))) // age alone never prunes live knowledge
	seedPrune(t, sqlDB, pm("HARM", memory.StatusActive, daysAgo(1)))
	seedPrune(t, sqlDB, pm("EQUAL", memory.StatusActive, daysAgo(1)))

	seedPrune(t, sqlDB, newMemory("ART-GLOBAL", memory.StatusVerified, daysAgo(1))) // no project, org, or body
	withBody := newMemory("GLOBAL-BODY", memory.StatusVerified, daysAgo(1))
	withBody.Body = sql.NullString{String: "real content", Valid: true}
	seedPrune(t, sqlDB, withBody)
	orgOnly := newMemory("ORG-NOBODY", memory.StatusVerified, daysAgo(1))
	orgOnly.Organization = sql.NullString{String: "acme", Valid: true}
	seedPrune(t, sqlDB, orgOnly)
	projNoBody := pm("PROJ-NOBODY", memory.StatusVerified, daysAgo(1))
	projNoBody.Body = sql.NullString{}
	seedPrune(t, sqlDB, projNoBody)

	setUses(t, sqlDB, "HARM", 1, 3)
	setUses(t, sqlDB, "EQUAL", 2, 2)

	got, err := Prune(context.Background(), sqlDB, pruneNow)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if want := "ART-GLOBAL,HARM,INV-OLD,SUP-OLD"; pruneIDs(got) != want {
		t.Fatalf("candidates = [%s], want [%s]", pruneIDs(got), want)
	}
	for id, kind := range map[string]PruneKind{
		"INV-OLD": PruneInvalidated, "SUP-OLD": PruneSuperseded, "HARM": PruneHarmful, "ART-GLOBAL": PruneArtifact,
	} {
		c := find(got, id)
		if c == nil || !c.Has(kind) || len(c.Reasons) != 1 {
			t.Errorf("%s: reasons = %+v, want exactly [%s]", id, c, kind)
		}
	}

	// A dry run changes nothing.
	if n := countRows(t, sqlDB, `SELECT COUNT(*) FROM memories`); n != 12 {
		t.Fatalf("Prune changed the database: %d memories remain, want 12", n)
	}
}

func TestPrune_MemoryMeetingSeveralCriteriaIsListedOnceWithEveryReason(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	seedPrune(t, sqlDB, pm("BOTH", memory.StatusInvalidated, daysAgo(30)))
	setUses(t, sqlDB, "BOTH", 0, 2)

	got, err := Prune(context.Background(), sqlDB, pruneNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].Has(PruneInvalidated) || !got[0].Has(PruneHarmful) {
		t.Fatalf("candidates = %+v, want BOTH once, as invalidated and harmful", got)
	}
	if text := got[0].ReasonText(); !strings.Contains(text, "invalidated") || !strings.Contains(text, "harmful_uses 2 exceeds successful_uses 0") {
		t.Errorf("ReasonText = %q, want both reasons", text)
	}
}

func TestPrune_DuplicateTitlesKeepTheNewest_AndNeverCostKnowledge(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	const a, b = "github.com/acme/app", "github.com/acme/other"

	// Plain duplicate: the older goes, the newer stays.
	seedPrune(t, sqlDB, dupMemory("D-OLD", "Use WAL mode", a, memory.StatusActive, daysAgo(10)))
	seedPrune(t, sqlDB, dupMemory("D-NEW", "Use WAL mode", a, memory.StatusActive, daysAgo(2)))
	// Same title in another project, and a title differing only in case, are not duplicates.
	seedPrune(t, sqlDB, dupMemory("D-OTHER", "Use WAL mode", b, memory.StatusActive, daysAgo(30)))
	seedPrune(t, sqlDB, dupMemory("D-CASE", "Use wal mode", a, memory.StatusActive, daysAgo(30)))
	// A newer candidate does not displace an older verified memory.
	seedPrune(t, sqlDB, dupMemory("V-OLD", "Retry with backoff", a, memory.StatusVerified, daysAgo(30)))
	seedPrune(t, sqlDB, dupMemory("V-CAND", "Retry with backoff", a, memory.StatusCandidate, daysAgo(1)))
	// The newest twin is condemned for its own reasons, so it cannot be the
	// one that spares the older: that would delete both.
	seedPrune(t, sqlDB, dupMemory("K-NEW", "Pin the driver", a, memory.StatusActive, daysAgo(1)))
	seedPrune(t, sqlDB, dupMemory("K-OLD", "Pin the driver", a, memory.StatusActive, daysAgo(9)))
	setUses(t, sqlDB, "K-NEW", 0, 2)
	// A retired twin is the age criteria's business, not a reason to delete a live one.
	seedPrune(t, sqlDB, dupMemory("R-INV", "Drop the cache", a, memory.StatusInvalidated, daysAgo(3)))
	seedPrune(t, sqlDB, dupMemory("R-ACT", "Drop the cache", a, memory.StatusActive, daysAgo(20)))

	got, err := Prune(context.Background(), sqlDB, pruneNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := "D-OLD,K-NEW,V-CAND"; pruneIDs(got) != want {
		t.Fatalf("candidates = [%s], want [%s]", pruneIDs(got), want)
	}
	if c := find(got, "D-OLD"); !c.Has(PruneDuplicate) || !strings.Contains(c.ReasonText(), "D-NEW") {
		t.Errorf("D-OLD reasons = %q, want a duplicate of D-NEW", c.ReasonText())
	}
	if c := find(got, "V-CAND"); !c.Has(PruneDuplicate) || !strings.Contains(c.ReasonText(), "V-OLD") {
		t.Errorf("V-CAND reasons = %q, want a duplicate of the verified V-OLD", c.ReasonText())
	}
	if c := find(got, "K-NEW"); !c.Has(PruneHarmful) || c.Has(PruneDuplicate) {
		t.Errorf("K-NEW reasons = %q, want harmful only", c.ReasonText())
	}
}

func TestDelete_RemovesTheMemoryAndEverythingHangingOffIt(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	ctx := context.Background()

	doomed := pm("GONE", memory.StatusInvalidated, daysAgo(30))
	doomed.Tags = []string{"stale"}
	doomed.Evidence = []string{"it was wrong"}
	seedPrune(t, sqlDB, doomed)

	successor := pm("HEIR", memory.StatusActive, daysAgo(1))
	successor.SupersedesID = sql.NullString{String: "GONE", Valid: true}
	successor.Tags = []string{"current"}
	successor.Evidence = []string{"it is right"}
	seedPrune(t, sqlDB, successor)

	bystander := pm("STAYS", memory.StatusActive, daysAgo(1))
	bystander.Tags = []string{"keep"}
	bystander.Evidence = []string{"keep"}
	seedPrune(t, sqlDB, bystander)

	for _, rel := range [][2]string{{"HEIR", "GONE"}, {"GONE", "STAYS"}, {"HEIR", "STAYS"}} {
		if _, err := sqlDB.Exec(`INSERT INTO memory_relations (memory_id, related_memory_id, relation_type) VALUES (?, ?, 'related')`, rel[0], rel[1]); err != nil {
			t.Fatalf("seed relation: %v", err)
		}
	}

	candidates, err := Prune(ctx, sqlDB, pruneNow)
	if err != nil {
		t.Fatal(err)
	}
	if pruneIDs(candidates) != "GONE" {
		t.Fatalf("candidates = [%s], want [GONE]", pruneIDs(candidates))
	}

	deleted, err := Delete(ctx, sqlDB, candidates)
	if err != nil || deleted != 1 {
		t.Fatalf("Delete = (%d, %v), want (1, nil)", deleted, err)
	}

	for what, query := range map[string]string{
		"memory row":   `SELECT COUNT(*) FROM memories WHERE id = 'GONE'`,
		"tags":         `SELECT COUNT(*) FROM memory_tags WHERE memory_id = 'GONE'`,
		"evidence":     `SELECT COUNT(*) FROM memory_evidence WHERE memory_id = 'GONE'`,
		"relations":    `SELECT COUNT(*) FROM memory_relations WHERE memory_id = 'GONE' OR related_memory_id = 'GONE'`,
		"search index": `SELECT COUNT(*) FROM memories_fts WHERE id = 'GONE'`,
	} {
		if n := countRows(t, sqlDB, query); n != 0 {
			t.Errorf("%s: %d row(s) of the deleted memory remain", what, n)
		}
	}
	if n := countRows(t, sqlDB, `SELECT COUNT(*) FROM memories WHERE id = 'HEIR' AND supersedes_id IS NULL`); n != 1 {
		t.Error("the successor must survive with its supersedes link cleared")
	}
	for _, id := range []string{"HEIR", "STAYS"} {
		if n := countRows(t, sqlDB, `SELECT COUNT(*) FROM memories_fts WHERE id = ?`, id); n != 1 {
			t.Errorf("%s lost its search index row (%d)", id, n)
		}
		if n := countRows(t, sqlDB, `SELECT COUNT(*) FROM memory_tags WHERE memory_id = ?`, id); n != 1 {
			t.Errorf("%s lost its tags (%d)", id, n)
		}
		if n := countRows(t, sqlDB, `SELECT COUNT(*) FROM memory_evidence WHERE memory_id = ?`, id); n != 1 {
			t.Errorf("%s lost its evidence (%d)", id, n)
		}
	}
	if n := countRows(t, sqlDB, `SELECT COUNT(*) FROM memory_relations`); n != 1 {
		t.Errorf("relations left = %d, want only HEIR->STAYS", n)
	}

	if n, err := Delete(ctx, sqlDB, nil); n != 0 || err != nil {
		t.Errorf("Delete(nothing) = (%d, %v), want (0, nil)", n, err)
	}
}

// TestRun_NeverPrunes pins the split: the scheduled retention sweep must not
// delete what Prune would select.
func TestRun_NeverPrunes(t *testing.T) {
	sqlDB := newTestSQLDB(t)
	seedPrune(t, sqlDB, pm("INV-OLD", memory.StatusInvalidated, daysAgo(400)))
	seedPrune(t, sqlDB, newMemory("ART-GLOBAL", memory.StatusVerified, daysAgo(400)))

	if _, err := Run(context.Background(), sqlDB, Options{EventsDays: 30, FailedEventsDays: 90, CandidateExpiryDays: 30}, pruneNow); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if n := countRows(t, sqlDB, `SELECT COUNT(*) FROM memories`); n != 2 {
		t.Fatalf("the scheduled gc sweep deleted memories (%d left of 2)", n)
	}
}
