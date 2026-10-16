// handoff.go implements the structured "handoff" view from
// MOM_IMPLEMENTATION_PLAN_v2.md §55 (Handoff Across Agents): everything a
// session switching from one coding agent to another needs, derived purely
// from durable state, with decisions referenced by id rather than by
// copying their full body text ("a view over structured state, not a
// second document store"). BuildHandoff is the single source of this view
// so that `mom handoff` (cmd/mom/handoff.go) and the future MCP mom_handoff
// tool produce identical output from the same DB handle, by construction
// rather than by convention.
package workstream

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"mom/internal/memory"
	"mom/internal/project"
)

// Handoff is the structured handoff view for one (project, branch) pair.
type Handoff struct {
	ProjectKey string
	Branch     string

	// HasActive is false when there is no active workstream for
	// (ProjectKey, Branch) — a normal state (nothing in progress on this
	// branch yet), not an error. Every field below is at its zero value
	// when HasActive is false.
	HasActive bool

	Goal        string
	Done        string   // Workstream.CurrentState, as stored
	Decisions   []string // memory ids: type=decision, status in {verified,active}, scoped to this workstream
	Outstanding string   // Workstream.NextAction, as stored
	Blocked     string   // Workstream.Blockers, as stored
}

// BuildHandoff assembles the Handoff for projectKey's active workstream on
// branch. If no active workstream exists for (projectKey, branch), it
// returns a Handoff with HasActive=false and a nil error — mirroring
// Store.FindActiveByBranch's own ErrNotFound-is-normal convention.
func BuildHandoff(ctx context.Context, db *sql.DB, projectKey, branch string) (*Handoff, error) {
	h := &Handoff{ProjectKey: projectKey, Branch: branch}

	ws, err := NewStore(db).FindActiveByBranch(ctx, projectKey, branch)
	if errors.Is(err, ErrNotFound) {
		return h, nil
	}
	if err != nil {
		return nil, fmt.Errorf("handoff: find active workstream: %w", err)
	}

	h.HasActive = true
	h.Goal = orEmpty(ws.Goal)
	h.Done = orEmpty(ws.CurrentState)
	h.Outstanding = orEmpty(ws.NextAction)
	h.Blocked = orEmpty(ws.Blockers)

	decisionType := memory.TypeDecision
	mems, err := memory.NewStore(db).List(ctx, memory.Filter{
		WorkstreamID: &ws.ID,
		Type:         &decisionType,
	})
	if err != nil {
		return nil, fmt.Errorf("handoff: list decisions: %w", err)
	}
	for _, m := range mems {
		if m.Status != memory.StatusVerified && m.Status != memory.StatusActive {
			continue
		}
		// A decision names the workstream it belongs to by id, and an id
		// identifies exactly one project's workstream -- but nothing stops a
		// memory from carrying one project's id and another's workstream
		// id, and a handoff for projectKey must never list a memory that
		// belongs to a different project. A memory with no project of its
		// own has no project to contradict.
		if m.ProjectID.Valid && m.ProjectID.String != "" && !project.KeyMatches(m.ProjectID.String, projectKey) {
			continue
		}
		h.Decisions = append(h.Decisions, m.ID)
	}

	return h, nil
}

func orEmpty(s sql.NullString) string {
	if s.Valid {
		return s.String
	}
	return ""
}

// Format renders h as the structured text from §55's example. Unlike
// Workstream.FormatContext's fixed-shape automatic-context rendering
// (§22), which always shows all three sections to keep every injection the
// same size, a handoff is a one-off human/agent-read summary: an empty
// section (no goal recorded, no decisions yet, nothing outstanding) is
// simply omitted rather than printed as "None.".
func (h *Handoff) Format() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Project: %s\n", h.ProjectKey)

	if !h.HasActive {
		b.WriteString("No active workstream.\n")
		return b.String()
	}

	fmt.Fprintf(&b, "Workstream: %s\n", h.Branch)

	if h.Goal != "" {
		b.WriteString("\nGoal:\n")
		b.WriteString(h.Goal)
		b.WriteString("\n")
	}
	if h.Done != "" {
		b.WriteString("\nDone:\n")
		b.WriteString(h.Done)
		b.WriteString("\n")
	}
	if len(h.Decisions) > 0 {
		b.WriteString("\nRelevant decisions:\n")
		for _, id := range h.Decisions {
			fmt.Fprintf(&b, "- %s\n", id)
		}
	}
	if h.Outstanding != "" {
		b.WriteString("\nOutstanding:\n")
		b.WriteString(h.Outstanding)
		b.WriteString("\n")
	}
	if h.Blocked != "" {
		b.WriteString("\nBlocked:\n")
		b.WriteString(h.Blocked)
		b.WriteString("\n")
	}

	return b.String()
}
