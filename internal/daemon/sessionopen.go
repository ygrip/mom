// sessionopen.go builds the "[MOM]" block a session-start hook prints
// before the agent has said anything.
//
// Every other retrieval path in mom is driven by a prompt: the agent asks
// something, and ranking decides what is relevant to it. At session start
// there is no prompt yet, so relevance has to come from structure instead
// of from lexical matching — which is precisely what makes this block
// worth building. It works when ranking cannot, and it is the first thing
// an agent sees.
//
// What goes in is chosen to be the smallest set of things an agent would
// otherwise have to ask for, and would mostly not think to:
//
//   - The project key, because everything else mom says is scoped by it,
//     and a wrong or missing key is otherwise invisible until retrieval
//     silently returns nothing.
//   - The active workstream's handoff, which is a structural lookup by
//     (project, branch) — no query and no ranking involved, so it is
//     reliable in exactly the situation where ranking has nothing to work
//     with.
//   - The project's most recently updated memories, as titles only. Recency
//     is the honest ordering with no prompt to rank against, and titles
//     alone keep the block small; anything that looks relevant can be
//     opened with mom_get.
//   - The count of candidates awaiting review, because candidates are
//     excluded from automatic retrieval and therefore have no other way of
//     ever being noticed.
//
// Everything here is best-effort, as on any hook path: a failure produces
// a shorter block, or none, never an error that reaches the agent.
package daemon

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"mom/internal/config"
	"mom/internal/memory"
	"mom/internal/retrieval"
	"mom/internal/workstream"
)

// sessionOpenMaxMemories caps how many recent memory titles the block
// lists, independently of cfg.Context.MaxMemories. That setting bounds how
// many memories answer a specific prompt, where each one is claimed to be
// relevant; this is an unranked survey, where more entries mean more noise
// rather than more help.
const sessionOpenMaxMemories = 5

// buildSessionOpenBlock renders the session-start "[MOM]" block for scope
// and branch, or "" when there is nothing worth saying. A zero-value
// return is a normal outcome (a project mom has never seen), not a
// failure, and callers treat it the same as any other empty context.
func buildSessionOpenBlock(ctx context.Context, db *sql.DB, scope retrieval.RequestScope, branch string, cfg *config.Config) string {
	if scope.ProjectID == "" {
		// With no project key there is no scope to report and nothing
		// scoped to report in it. Saying "[MOM]" and then nothing would
		// be worse than silence.
		return ""
	}

	var sections []string
	sections = append(sections, "project: "+scope.ProjectID)

	if handoff := sessionOpenHandoff(ctx, db, scope.ProjectID, branch); handoff != "" {
		sections = append(sections, handoff)
	}
	if recent := sessionOpenRecent(ctx, db, scope.ProjectID); recent != "" {
		sections = append(sections, recent)
	}
	if pending := sessionOpenCandidates(ctx, db, scope.ProjectID); pending != "" {
		sections = append(sections, pending)
	}

	// A block carrying only the project line tells the agent nothing it
	// cannot see from its own working directory.
	if len(sections) == 1 {
		return ""
	}

	block := "[MOM]\n\n" + strings.Join(sections, "\n\n")
	return truncateToTokens(block, contextMaxTokens(cfg))
}

// sessionOpenHandoff renders the active workstream handoff for branch, or
// "" when there is no active workstream (the normal state on a branch with
// nothing in flight) or no branch was detected.
func sessionOpenHandoff(ctx context.Context, db *sql.DB, projectID, branch string) string {
	if strings.TrimSpace(branch) == "" {
		return ""
	}
	h, err := workstream.BuildHandoff(ctx, db, projectID, branch)
	if err != nil || h == nil || !h.HasActive {
		return ""
	}

	// Rendered field by field rather than via Handoff.Format(), which
	// opens with its own "Project:" and "Workstream:" headers — correct
	// for `mom handoff` standing alone, duplicated here where the block
	// has already said which project this is.
	var b strings.Builder
	b.WriteString("In flight on " + branch + ":")
	for _, section := range []struct{ label, value string }{
		{"Goal", h.Goal},
		{"Done", h.Done},
		{"Next", h.Outstanding},
		{"Blocked", h.Blocked},
	} {
		if v := strings.TrimSpace(section.value); v != "" {
			b.WriteString("\n" + section.label + ": " + v)
		}
	}
	return b.String()
}

// sessionOpenRecent renders the project's most recently updated
// automatic-retrieval-eligible memories as "<id> · <title>" lines.
//
// Only verified and active memories are listed: these are the same
// memories automatic context is allowed to surface, and listing anything
// else here would present unreviewed or retired claims as though they
// carried the same weight.
func sessionOpenRecent(ctx context.Context, db *sql.DB, projectID string) string {
	store := memory.NewStore(db)

	var lines []string
	for _, status := range []memory.Status{memory.StatusActive, memory.StatusVerified} {
		s := status
		page, err := store.Browse(ctx, memory.BrowseRequest{
			ProjectID: projectID,
			Status:    &s,
			Limit:     sessionOpenMaxMemories,
		})
		if err != nil {
			continue
		}
		for _, item := range page.Items {
			lines = append(lines, item.ID+" · "+item.Title)
			if len(lines) == sessionOpenMaxMemories {
				break
			}
		}
		if len(lines) == sessionOpenMaxMemories {
			break
		}
	}

	if len(lines) == 0 {
		return ""
	}
	return "Recently recorded:\n" + strings.Join(lines, "\n")
}

// sessionOpenCandidates reports how many candidate memories are waiting on
// review, or "" when there are none.
//
// This line exists because a candidate is invisible everywhere else: it
// scores 0 in ranking and so never appears in automatic context, and
// mom_search excludes it under the default status filter. Without a count
// somewhere, an unreviewed memory has no way of ever being noticed again —
// which is what let 29 candidates accumulate against 0 promotions.
func sessionOpenCandidates(ctx context.Context, db *sql.DB, projectID string) string {
	status := memory.StatusCandidate
	// Browse pages rather than counts, so this asks for one page slightly
	// larger than what it will report exactly and describes anything past
	// that as "more" instead of claiming a total it did not verify.
	const cap = 20
	page, err := memory.NewStore(db).Browse(ctx, memory.BrowseRequest{
		ProjectID: projectID,
		Status:    &status,
		Limit:     cap,
	})
	if err != nil || len(page.Items) == 0 {
		return ""
	}

	count := fmt.Sprintf("%d", len(page.Items))
	if page.NextPage != "" {
		count = fmt.Sprintf("%d+", len(page.Items))
	}
	noun := "candidate memories are"
	if len(page.Items) == 1 && page.NextPage == "" {
		noun = "candidate memory is"
	}
	return fmt.Sprintf("%s %s awaiting review and excluded from automatic recall "+
		"(`mom candidates` to review, mom_knows to browse).", count, noun)
}

// contextMaxTokens returns the configured hard ceiling for assembled
// context, falling back to the documented default when cfg is missing or
// unset so a nil config cannot produce an unbounded block.
func contextMaxTokens(cfg *config.Config) int {
	if cfg != nil && cfg.Context.MaxTokens > 0 {
		return cfg.Context.MaxTokens
	}
	return config.DefaultConfig().Context.MaxTokens
}

// truncateToTokens drops whole trailing sections until block fits within
// maxTokens, using this package's crude 4-characters-per-token
// estimateTokens — the same approximation internal/retrieval.Render uses
// for its own budget. Sections are separated by a blank line, and a
// section is never cut in half — a truncated handoff would be worse than
// an absent one.
func truncateToTokens(block string, maxTokens int) string {
	if maxTokens <= 0 || estimateTokens(block) <= maxTokens {
		return block
	}

	sections := strings.Split(block, "\n\n")
	for len(sections) > 1 {
		sections = sections[:len(sections)-1]
		candidate := strings.Join(sections, "\n\n")
		if estimateTokens(candidate) <= maxTokens {
			return candidate
		}
	}
	// Even the header plus one section does not fit; say nothing rather
	// than emit a fragment.
	return ""
}
