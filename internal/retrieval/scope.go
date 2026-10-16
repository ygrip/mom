// This file (mom-bbw.10) implements the scope model and scope scoring from
// MOM_IMPLEMENTATION_PLAN_v2.md §7 (Memory Scopes): memories are scoped at
// one of global/organization/project/component/workstream, ranking priority
// is component/workstream > project > organization > global, and "the wider
// the scope, the stronger relevance should need to be before automatic
// injection."
//
// ScopeLevel classifies a memory's own scope; ScopeScore turns that
// classification plus a requesting agent's current scope context into a
// bounded multiplier. Neither hard-codes a threshold or combines with
// lexical relevance — that composite (lexical × scope × confidence ×
// status × importance × recency, §13) is mom-bbw.11's job. This file only
// ships the two standalone, pure building blocks.
package retrieval

import (
	"database/sql"

	"mom/internal/memory"
	"mom/internal/project"
)

// RequestScope is the scope context an agent's current query is happening
// in: the caller's own project/organization/component/workstream, as
// opposed to Query's filter fields (which restrict what memories_fts rows
// are even searched). A zero-value field means that dimension of the
// request has no known value (e.g. an agent running outside any tracked
// component).
//
// ProjectID is either the caller's own resolved project or a project the
// caller explicitly asked for; either way it is the only project whose
// project-scoped memories are in scope. Organization widens scope only to
// memories that name an organization and no project (see ScopeScore).
type RequestScope struct {
	ProjectID    string
	Organization string
	Component    string
	WorkstreamID string

	// AllProjects is the explicit "search every project" request
	// (project.AllProjects). It lifts the project and organization
	// restriction entirely and nothing else: lifecycle status, the
	// relevance floor, and component/workstream narrowing still apply. It
	// is never inferred -- every default scope leaves it false.
	AllProjects bool
}

// Level identifies which tier of the §7 scope hierarchy a memory belongs
// to, from widest to narrowest.
type Level int

const (
	// ScopeGlobal is a memory with no project, organization, component, or
	// workstream set — it applies everywhere.
	ScopeGlobal Level = iota
	// ScopeOrganization is a memory scoped to an organization but not to
	// any particular project within it.
	ScopeOrganization
	// ScopeProject is a memory scoped to a project but not to any
	// particular component or workstream within it.
	ScopeProject
	// ScopeComponent is a memory scoped to a component (or module).
	// Per §7, component and workstream are grouped as the same, tightest
	// tier; their relative order between each other is not specified.
	ScopeComponent
	// ScopeWorkstream is a memory scoped to a workstream. Same tier as
	// ScopeComponent — see ScopeComponent's doc.
	ScopeWorkstream
)

// String returns a short, human-readable name for l, e.g. for logging.
func (l Level) String() string {
	switch l {
	case ScopeGlobal:
		return "global"
	case ScopeOrganization:
		return "organization"
	case ScopeProject:
		return "project"
	case ScopeComponent:
		return "component"
	case ScopeWorkstream:
		return "workstream"
	default:
		return "unknown"
	}
}

// ScopeLevel classifies m's own scope into one tier of the §7 hierarchy,
// based solely on which of m's scope columns are set (non-NULL/non-empty).
// It looks only at m — it does not compare against any RequestScope, so it
// says nothing about whether m matches a given request; that comparison is
// ScopeScore's job.
//
// Precedence (tightest wins when multiple columns happen to be set):
// workstream > component > project > organization > global.
func ScopeLevel(m *memory.Memory) Level {
	if scopeSet(m.WorkstreamID) {
		return ScopeWorkstream
	}
	if scopeSet(m.Component) {
		return ScopeComponent
	}
	if scopeSet(m.ProjectID) {
		return ScopeProject
	}
	if scopeSet(m.Organization) {
		return ScopeOrganization
	}
	return ScopeGlobal
}

// scopeSet reports whether a nullable scope column is both non-NULL and
// non-empty, treating an empty string the same as NULL (an unset scope).
func scopeSet(s sql.NullString) bool {
	return s.Valid && s.String != ""
}

// Scope score tiers, per §7's ranking priority: component/workstream >
// project > organization > global > (wrong-scope, excluded). Global sits
// below organization/project/component even though it always "matches"
// every request, because §7 requires wider scopes to need stronger lexical
// relevance before automatic injection — achieved in mom-bbw.11 by
// multiplying LexicalRelevance by this score, so a lower global multiplier
// forces a higher lexical score to clear the same threshold.
//
// scoreGlobal/scoreOrganization used to be 0.4/0.6. With
// importanceDefault/confidenceDefault both at 1.0 (rank.go), a memory's
// composite-score ceiling at a given scope tier is just that tier's own
// score constant times its LexicalRelevance (every other §13 factor tops
// out at 1.0), so 0.4 and 0.6 both sat at or below the default
// MinimumScore (0.55) — a global- or organization-scoped memory could
// never clear automatic retrieval no matter how strong its lexical match
// was, not just a harder-to-clear bar. Even a strong real-world lexical
// match rarely reaches LexicalRelevance's theoretical 1.0 ceiling (a
// genuinely dominant keyword match against a real corpus lands closer to
// 0.85-0.9, per search.go's normalizeBM25), so 0.68/0.75 are sized against
// that realistic ~0.85 case (0.85*0.68 ≈ 0.58, clearing 0.55 with margin),
// not just the idealized lexical=1.0 case rank_test.go's
// TestDefaultConfidenceImportanceProductClearsMinimumScore checks — while
// staying strictly below scoreProject (the §7 ordering
// TestScopeScore_OrderingStrict enforces).
const (
	scoreComponentWorkstream = 1.0
	scoreProject             = 0.85
	scoreOrganization        = 0.75
	scoreGlobal              = 0.68
	scoreNoMatch             = 0.0
)

// ScopeScore returns a bounded [0, 1] multiplier reflecting how well m's
// scope fits the requesting context req, per §7's ranking priority
// (component/workstream > project > organization > global) combined with
// exact-match exclusion: a memory outside the caller's scope scores 0
// (fully excluded, not merely deprioritized).
//
// Project isolation is the rule this function exists to enforce, in three
// parts:
//
//   - A memory that names a project is in scope only for that project. It is
//     never reachable through its organization, however it was narrowed
//     (project, component, or workstream): an organization is a property
//     of who owns a project, not a license to read every sibling project's
//     memory. Two repositories in one organization have unrelated
//     conventions, constraints and gotchas, and surfacing one in the other
//     is worse than surfacing nothing.
//   - Organization scope applies only to a memory that names an organization
//     and no project.
//   - Global scope applies only to a memory that names neither.
//
// Only RequestScope.AllProjects, which a caller must ask for by name,
// relaxes this.
//
// A component/workstream-scoped memory narrows within that same boundary.
// When req names a component/workstream it must match; when req names none
// the memory still scores as the project (or organization) memory it is,
// because component is a narrowing added ON TOP of project (§7's own
// example scope, "project: ..., component: testara-agent"), not an
// independent axis a request must separately opt into: nothing in ordinary
// automatic-context/search ever populates RequestScope.Component/
// WorkstreamID (no code path derives "current component" from anything),
// so treating an absent req.Component/WorkstreamID as a hard exclusion
// made every component/workstream-scoped memory permanently unreachable by
// ordinary project-level retrieval -- confirmed live: three memories scoped
// to project "punokawan" + a real component all failed even an exact-title
// keyword search scoped to that same project. A component/workstream
// memory with neither a project nor an organization has no such boundary to
// fall back on, so it is reachable only by naming its component/workstream.
func ScopeScore(m *memory.Memory, req RequestScope) float64 {
	switch ScopeLevel(m) {
	case ScopeWorkstream:
		if req.WorkstreamID == "" {
			return projectOrgFallbackScore(m, req)
		}
		if m.WorkstreamID.String == req.WorkstreamID && withinCallerScope(m, req) {
			return scoreComponentWorkstream
		}
		return scoreNoMatch
	case ScopeComponent:
		if req.Component == "" {
			return projectOrgFallbackScore(m, req)
		}
		if m.Component.String == req.Component && withinCallerScope(m, req) {
			return scoreComponentWorkstream
		}
		return scoreNoMatch
	case ScopeProject:
		if projectMatches(m, req) {
			return scoreProject
		}
		return scoreNoMatch
	case ScopeOrganization:
		if organizationMatches(m, req) {
			return scoreOrganization
		}
		return scoreNoMatch
	default: // ScopeGlobal
		return scoreGlobal
	}
}

// projectMatches reports whether m's project is the project req is scoped
// to (or req asks for every project). A memory with no project never
// matches here.
func projectMatches(m *memory.Memory, req RequestScope) bool {
	if !scopeSet(m.ProjectID) {
		return false
	}
	if req.AllProjects {
		return true
	}
	return req.ProjectID != "" && project.KeyMatches(m.ProjectID.String, req.ProjectID)
}

// organizationMatches reports whether m's organization is the one req is
// scoped to (or req asks for every project). A memory with no organization
// never matches here.
func organizationMatches(m *memory.Memory, req RequestScope) bool {
	if !scopeSet(m.Organization) {
		return false
	}
	if req.AllProjects {
		return true
	}
	return req.Organization != "" && m.Organization.String == req.Organization
}

// projectOrgFallbackScore scores a component/workstream-scoped memory m by
// the project or organization it is narrowed within -- used by ScopeScore
// when req doesn't name a component/workstream at all, so there is nothing
// to hard-exclude against; see ScopeScore's doc comment.
//
// The project and the organization are alternatives, not fallbacks for each
// other: a memory that names a project is judged on that project alone. An
// organization match only counts for a memory with no project of its own.
func projectOrgFallbackScore(m *memory.Memory, req RequestScope) float64 {
	switch {
	case scopeSet(m.ProjectID):
		if projectMatches(m, req) {
			return scoreProject
		}
	case scopeSet(m.Organization):
		if organizationMatches(m, req) {
			return scoreOrganization
		}
	}
	return scoreNoMatch
}

// withinCallerScope reports whether m's own project/organization boundary
// contains the caller. It gates an exact component/workstream match: the
// same component name in someone else's project is not the caller's
// component. A memory with neither a project nor an organization has no
// boundary, so it is within every caller's scope.
func withinCallerScope(m *memory.Memory, req RequestScope) bool {
	switch {
	case scopeSet(m.ProjectID):
		return projectMatches(m, req)
	case scopeSet(m.Organization):
		return organizationMatches(m, req)
	default:
		return true
	}
}
