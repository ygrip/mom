// prune.go finds, and on request deletes, low-quality memories: knowledge
// that was retired long ago, that hurt more than it helped, that is a test
// artifact, or that merely repeats a newer memory.
//
// This is deliberately not part of Run. Run is the scheduled retention sweep
// (the daemon calls it every gc_interval_hours with nobody watching) and its
// whole contract is that it never touches a verified or superseded memory
// (see TestRun_NeverDeletesVerifiedOrSupersededMemory). Deleting durable
// knowledge is a decision someone should see before it happens, so pruning
// is its own entry point behind its own command, `mom prune`: Prune only
// reports, and nothing is removed unless the caller then passes the result to
// Delete -- `mom prune --apply`, never a timer.
//
// The criteria are fixed and deliberately few, each one something a reader can
// check against the row without judgment:
//
//   - invalidated more than PruneInvalidatedAfter ago: marked wrong, and long
//     enough has passed for anyone who wanted to look at why;
//   - superseded more than PruneSupersededAfter ago: replaced by a newer
//     memory, history older than a month;
//   - harmful_uses greater than successful_uses: it has misled more than it
//     has helped;
//   - a test or verification artifact: a global-scope memory (no project,
//     organization, component or workstream) with no body, the shape of
//     "MCP round-trip verification" rows left behind by smoke tests;
//   - an exact duplicate: the same title in the same project as a newer
//     memory, which is kept.
//
// "Ago" is measured from updated_at, which is when a memory was last
// transitioned or edited -- for an invalidated or superseded memory, when it
// was invalidated or superseded.
package gc

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"mom/internal/memory"
)

const (
	// PruneInvalidatedAfter is how long an invalidated memory is kept.
	PruneInvalidatedAfter = 14 * 24 * time.Hour
	// PruneSupersededAfter is how long a superseded memory is kept.
	PruneSupersededAfter = 30 * 24 * time.Hour
)

// PruneKind names which criterion selected a memory.
type PruneKind string

const (
	PruneInvalidated PruneKind = "invalidated"
	PruneSuperseded  PruneKind = "superseded"
	PruneHarmful     PruneKind = "harmful"
	PruneArtifact    PruneKind = "artifact"
	PruneDuplicate   PruneKind = "duplicate"
)

// PruneKinds lists every criterion, in the order reports present them.
var PruneKinds = []PruneKind{PruneInvalidated, PruneSuperseded, PruneHarmful, PruneArtifact, PruneDuplicate}

// PruneReason is one criterion a memory met, with the facts that made it
// meet it.
type PruneReason struct {
	Kind   PruneKind
	Detail string
}

// PruneCandidate is a memory Prune selected for deletion, and why. A memory
// that meets several criteria appears once, with every reason.
type PruneCandidate struct {
	ID           string
	Title        string
	Status       memory.Status
	ProjectID    string // "" for a memory with no project
	Organization string // "" for a memory with no organization
	UpdatedAt    time.Time
	Reasons      []PruneReason
}

// ReasonText joins the candidate's reasons into one line.
func (c PruneCandidate) ReasonText() string {
	parts := make([]string, len(c.Reasons))
	for i, r := range c.Reasons {
		parts[i] = r.Detail
	}
	return strings.Join(parts, "; ")
}

// Has reports whether kind is among the candidate's reasons.
func (c PruneCandidate) Has(kind PruneKind) bool {
	for _, r := range c.Reasons {
		if r.Kind == kind {
			return true
		}
	}
	return false
}

// pruneRow is the slice of a memories row the criteria read.
type pruneRow struct {
	id, title    string
	status       memory.Status
	projectID    string
	organization string
	global       bool // no project, organization, component, or workstream
	emptyBody    bool
	successful   int
	harmful      int
	createdAt    time.Time
	updatedAt    time.Time
}

// Prune returns every memory that meets a prune criterion as of now, sorted
// by project then id. It reads only; see the package documentation for what
// each criterion means. An empty, non-nil result means there is nothing to
// prune.
func Prune(ctx context.Context, sqlDB *sql.DB, now time.Time) ([]PruneCandidate, error) {
	rows, err := loadPruneRows(ctx, sqlDB)
	if err != nil {
		return nil, err
	}

	found := map[string]*PruneCandidate{}
	flag := func(r pruneRow, reason PruneReason) {
		c := found[r.id]
		if c == nil {
			c = &PruneCandidate{
				ID: r.id, Title: r.title, Status: r.status,
				ProjectID: r.projectID, Organization: r.organization, UpdatedAt: r.updatedAt,
			}
			found[r.id] = c
		}
		c.Reasons = append(c.Reasons, reason)
	}

	for _, r := range rows {
		age := now.Sub(r.updatedAt)
		switch {
		case r.status == memory.StatusInvalidated && age > PruneInvalidatedAfter:
			flag(r, PruneReason{PruneInvalidated, fmt.Sprintf(
				"invalidated more than %d days ago (last changed %s)", days(PruneInvalidatedAfter), r.updatedAt.UTC().Format("2006-01-02"))})
		case r.status == memory.StatusSuperseded && age > PruneSupersededAfter:
			flag(r, PruneReason{PruneSuperseded, fmt.Sprintf(
				"superseded more than %d days ago (last changed %s)", days(PruneSupersededAfter), r.updatedAt.UTC().Format("2006-01-02"))})
		}
		if r.harmful > r.successful {
			flag(r, PruneReason{PruneHarmful, fmt.Sprintf(
				"harmful_uses %d exceeds successful_uses %d", r.harmful, r.successful)})
		}
		if r.global && r.emptyBody {
			flag(r, PruneReason{PruneArtifact, "global-scope memory with no body (test/verification artifact)"})
		}
	}

	// Duplicates are judged only among memories nothing else has condemned
	// and that are not already retired: a memory slated for deletion for its
	// own reasons must not be the "newest" that spares its older twin, or
	// both would go and the knowledge with them; and an invalidated or
	// superseded twin is the age criteria's business, not a reason to
	// delete a live one.
	groups := map[string][]pruneRow{}
	for _, r := range rows {
		if found[r.id] != nil || r.status == memory.StatusInvalidated || r.status == memory.StatusSuperseded {
			continue
		}
		key := r.projectID + "\x00" + r.title
		if r.projectID == "" {
			key = "org:" + r.organization + "\x00" + r.title
		}
		groups[key] = append(groups[key], r)
	}
	for _, group := range groups {
		if len(group) < 2 {
			continue
		}
		sort.Slice(group, func(i, j int) bool { return keeps(group[i], group[j]) })
		keeper := group[0]
		for _, r := range group[1:] {
			flag(r, PruneReason{PruneDuplicate, fmt.Sprintf(
				"exact duplicate title of %s (the newest is kept)", keeper.id)})
		}
	}

	out := make([]PruneCandidate, 0, len(found))
	for _, c := range found {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProjectID != out[j].ProjectID {
			return out[i].ProjectID < out[j].ProjectID
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// keeps reports whether a should be kept in preference to b when they are
// duplicates: a verified or active memory over one automatic retrieval would
// not show, then the more recently updated, then the more recently created,
// then the greater id so the choice never depends on row order.
func keeps(a, b pruneRow) bool {
	if ea, eb := a.status.AutomaticRetrievalEligible(), b.status.AutomaticRetrievalEligible(); ea != eb {
		return ea
	}
	if !a.updatedAt.Equal(b.updatedAt) {
		return a.updatedAt.After(b.updatedAt)
	}
	if !a.createdAt.Equal(b.createdAt) {
		return a.createdAt.After(b.createdAt)
	}
	return a.id > b.id
}

// Delete permanently removes the given candidates, with their tags, evidence
// and relations, and returns how many memories were deleted. All of them go
// in one transaction or none do. It is the only thing in this package that
// deletes a memory.
func Delete(ctx context.Context, sqlDB *sql.DB, candidates []PruneCandidate) (int, error) {
	ids := make([]string, len(candidates))
	for i, c := range candidates {
		ids[i] = c.ID
	}
	n, err := memory.NewStore(sqlDB).DeleteMany(ctx, ids)
	if err != nil {
		return 0, fmt.Errorf("gc: prune: %w", err)
	}
	return n, nil
}

func loadPruneRows(ctx context.Context, sqlDB *sql.DB) ([]pruneRow, error) {
	result, err := sqlDB.QueryContext(ctx, `
		SELECT id, title, status, project_id, organization, component, workstream_id,
		       body, successful_uses, harmful_uses, created_at, updated_at
		  FROM memories`)
	if err != nil {
		return nil, fmt.Errorf("gc: prune: list memories: %w", err)
	}
	defer result.Close()

	var rows []pruneRow
	for result.Next() {
		var (
			r                                 pruneRow
			status                            string
			project, org, component, workstrm sql.NullString
			body                              sql.NullString
		)
		if err := result.Scan(&r.id, &r.title, &status, &project, &org, &component, &workstrm,
			&body, &r.successful, &r.harmful, &r.createdAt, &r.updatedAt); err != nil {
			return nil, fmt.Errorf("gc: prune: scan memory: %w", err)
		}
		r.status = memory.Status(status)
		r.projectID, r.organization = strings.TrimSpace(project.String), strings.TrimSpace(org.String)
		r.global = r.projectID == "" && r.organization == "" &&
			strings.TrimSpace(component.String) == "" && strings.TrimSpace(workstrm.String) == ""
		r.emptyBody = strings.TrimSpace(body.String) == ""
		rows = append(rows, r)
	}
	if err := result.Err(); err != nil {
		return nil, fmt.Errorf("gc: prune: read memories: %w", err)
	}
	return rows, nil
}

func days(d time.Duration) int { return int(d / (24 * time.Hour)) }
