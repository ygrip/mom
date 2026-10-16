package retrieval

import (
	"database/sql"
	"testing"

	"mom/internal/memory"
)

func ns(v string) sql.NullString {
	if v == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: v, Valid: true}
}

func TestScopeLevel(t *testing.T) {
	tests := []struct {
		name string
		m    *memory.Memory
		want Level
	}{
		{
			name: "no fields set is global",
			m:    &memory.Memory{},
			want: ScopeGlobal,
		},
		{
			name: "empty-string fields treated as unset, global",
			m: &memory.Memory{
				ProjectID:    ns(""),
				Organization: ns(""),
				Component:    ns(""),
				WorkstreamID: ns(""),
			},
			want: ScopeGlobal,
		},
		{
			name: "organization only",
			m:    &memory.Memory{Organization: ns("ygrip")},
			want: ScopeOrganization,
		},
		{
			name: "project set, no component/workstream",
			m: &memory.Memory{
				Organization: ns("ygrip"),
				ProjectID:    ns("testara"),
			},
			want: ScopeProject,
		},
		{
			name: "component set",
			m: &memory.Memory{
				ProjectID: ns("testara"),
				Component: ns("testara-agent"),
			},
			want: ScopeComponent,
		},
		{
			name: "workstream set takes precedence over component",
			m: &memory.Memory{
				ProjectID:    ns("testara"),
				Component:    ns("testara-agent"),
				WorkstreamID: ns("ws-1"),
			},
			want: ScopeWorkstream,
		},
		{
			name: "workstream set alone",
			m:    &memory.Memory{WorkstreamID: ns("ws-1")},
			want: ScopeWorkstream,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ScopeLevel(tt.m); got != tt.want {
				t.Errorf("ScopeLevel() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestScopeScore_ComponentOutranksProject(t *testing.T) {
	req := RequestScope{ProjectID: "testara", Component: "testara-agent"}

	component := &memory.Memory{ProjectID: ns("testara"), Component: ns("testara-agent")}
	project := &memory.Memory{ProjectID: ns("testara")}

	cScore := ScopeScore(component, req)
	pScore := ScopeScore(project, req)

	if !(cScore > pScore) {
		t.Fatalf("expected component score (%v) > project score (%v)", cScore, pScore)
	}
}

func TestScopeScore_WorkstreamOutranksProject(t *testing.T) {
	req := RequestScope{ProjectID: "testara", WorkstreamID: "ws-1"}

	workstream := &memory.Memory{ProjectID: ns("testara"), WorkstreamID: ns("ws-1")}
	project := &memory.Memory{ProjectID: ns("testara")}

	if !(ScopeScore(workstream, req) > ScopeScore(project, req)) {
		t.Fatalf("expected workstream score > project score")
	}
}

func TestScopeScore_GlobalLowerThanMatchingProject(t *testing.T) {
	req := RequestScope{ProjectID: "testara"}

	global := &memory.Memory{}
	project := &memory.Memory{ProjectID: ns("testara")}

	gScore := ScopeScore(global, req)
	pScore := ScopeScore(project, req)

	if !(gScore < pScore) {
		t.Fatalf("expected global score (%v) < matching project score (%v)", gScore, pScore)
	}
	if gScore <= 0 {
		t.Fatalf("expected global score > 0 (global always matches), got %v", gScore)
	}
}

func TestScopeScore_WrongProjectExcluded(t *testing.T) {
	req := RequestScope{ProjectID: "testara"}
	m := &memory.Memory{ProjectID: ns("other-project")}

	if got := ScopeScore(m, req); got != 0 {
		t.Fatalf("expected wrong-project memory to score 0, got %v", got)
	}
}

func TestScopeScore_WrongComponentExcluded(t *testing.T) {
	req := RequestScope{ProjectID: "testara", Component: "testara-agent"}
	m := &memory.Memory{ProjectID: ns("testara"), Component: ns("other-component")}

	if got := ScopeScore(m, req); got != 0 {
		t.Fatalf("expected wrong-component memory to score 0, got %v", got)
	}
}

// TestScopeScore_ComponentScoped_RequestWithNoComponent_FallsBackToProject
// is the regression guard for a real production failure: a component/
// workstream-scoped memory must still be visible to an ordinary
// project-level request that never names a component at all (nothing in
// automatic context/search derives "current component" from anything, so
// req.Component is empty for virtually every real request) -- confirmed
// live, three memories scoped to a real project + component all failed
// even an exact-title keyword search scoped to that same project, because
// the pre-fix code treated an unset req.Component as "wrong component"
// (score 0) rather than "caller isn't asking about components."
func TestScopeScore_ComponentScoped_RequestWithNoComponent_FallsBackToProject(t *testing.T) {
	req := RequestScope{ProjectID: "testara"}
	m := &memory.Memory{ProjectID: ns("testara"), Component: ns("testara-agent")}

	if got := ScopeScore(m, req); got != scoreProject {
		t.Fatalf("component-scoped memory with matching project, no component in request: got %v, want scoreProject (%v)", got, scoreProject)
	}
}

// TestScopeScore_WorkstreamScoped_RequestWithNoWorkstream_FallsBackToProject
// is TestScopeScore_ComponentScoped_RequestWithNoComponent_FallsBackToProject's
// counterpart for workstream scope.
func TestScopeScore_WorkstreamScoped_RequestWithNoWorkstream_FallsBackToProject(t *testing.T) {
	req := RequestScope{ProjectID: "testara"}
	m := &memory.Memory{ProjectID: ns("testara"), WorkstreamID: ns("ws-1")}

	if got := ScopeScore(m, req); got != scoreProject {
		t.Fatalf("workstream-scoped memory with matching project, no workstream in request: got %v, want scoreProject (%v)", got, scoreProject)
	}
}

// TestScopeScore_ComponentScoped_RequestWithNoComponent_WrongProjectExcluded
// proves the fallback in the two tests above is still a real project match,
// not "any component-scoped memory always scores something": a
// component-scoped memory whose own project does NOT match req's project
// must still score 0 even when req names no component.
func TestScopeScore_ComponentScoped_RequestWithNoComponent_WrongProjectExcluded(t *testing.T) {
	req := RequestScope{ProjectID: "testara"}
	m := &memory.Memory{ProjectID: ns("someone-elses-project"), Component: ns("testara-agent")}

	if got := ScopeScore(m, req); got != 0 {
		t.Fatalf("component-scoped memory, wrong project, no component in request: got %v, want 0", got)
	}
}

func TestScopeScore_WrongWorkstreamExcluded(t *testing.T) {
	req := RequestScope{WorkstreamID: "ws-1"}
	m := &memory.Memory{WorkstreamID: ns("ws-2")}

	if got := ScopeScore(m, req); got != 0 {
		t.Fatalf("expected wrong-workstream memory to score 0, got %v", got)
	}
}

func TestScopeScore_WrongOrganizationExcluded(t *testing.T) {
	req := RequestScope{Organization: "ygrip"}
	m := &memory.Memory{Organization: ns("other-org")}

	if got := ScopeScore(m, req); got != 0 {
		t.Fatalf("expected wrong-organization memory to score 0, got %v", got)
	}
}

func TestScopeScore_ProjectScopedWithEmptyRequestExcluded(t *testing.T) {
	// A project-scoped memory should not match a request with no project
	// context at all (empty string request field means "unknown", not "any").
	req := RequestScope{}
	m := &memory.Memory{ProjectID: ns("testara")}

	if got := ScopeScore(m, req); got != 0 {
		t.Fatalf("expected project-scoped memory with no request project to score 0, got %v", got)
	}
}

func TestScopeScore_GlobalAlwaysBaselineRegardlessOfRequest(t *testing.T) {
	m := &memory.Memory{}

	cases := []RequestScope{
		{},
		{ProjectID: "testara"},
		{ProjectID: "testara", Component: "testara-agent"},
		{Organization: "ygrip", ProjectID: "testara", Component: "c", WorkstreamID: "ws-1"},
	}

	var baseline float64 = -1
	for i, req := range cases {
		got := ScopeScore(m, req)
		if baseline == -1 {
			baseline = got
		} else if got != baseline {
			t.Fatalf("case %d: global score %v != baseline %v", i, got, baseline)
		}
	}
	if baseline != scoreGlobal {
		t.Fatalf("expected global baseline score %v, got %v", scoreGlobal, baseline)
	}
}

func TestScopeScore_OrderingStrict(t *testing.T) {
	req := RequestScope{
		Organization: "ygrip",
		ProjectID:    "testara",
		Component:    "testara-agent",
		WorkstreamID: "ws-1",
	}

	component := ScopeScore(&memory.Memory{ProjectID: ns("testara"), Component: ns("testara-agent")}, req)
	workstream := ScopeScore(&memory.Memory{ProjectID: ns("testara"), WorkstreamID: ns("ws-1")}, req)
	project := ScopeScore(&memory.Memory{ProjectID: ns("testara")}, req)
	organization := ScopeScore(&memory.Memory{Organization: ns("ygrip")}, req)
	global := ScopeScore(&memory.Memory{}, req)
	wrongScope := ScopeScore(&memory.Memory{ProjectID: ns("someone-elses-project")}, req)

	// component and workstream are equal-priority, tightest tier.
	if component != workstream {
		t.Fatalf("expected component (%v) == workstream (%v)", component, workstream)
	}
	if !(component > project && project > organization && organization > global && global > wrongScope) {
		t.Fatalf("scope ordering violated: component=%v project=%v organization=%v global=%v wrongScope=%v",
			component, project, organization, global, wrongScope)
	}
	if wrongScope != 0 {
		t.Fatalf("expected wrong-scope score of 0, got %v", wrongScope)
	}
}

// --- project isolation ------------------------------------------------------
//
// The failure these pin was live: a convention recorded in
// github.com/sample-org/project-beta (organization sample-org, component
// project-beta-helper) was injected into github.com/sample-org/project-alpha
// at scope 0.75 -- scoreOrganization -- purely because both projects belong
// to sample-org. ScopeScore reached that score through
// projectOrgFallbackScore, which fell through from a failed project match
// to an organization match for any component/workstream-scoped memory.

const (
	isoOwnProject   = "github.com/sample-org/project-alpha"
	isoOtherProject = "github.com/sample-org/project-beta"
	isoOrg          = "sample-org"
)

func TestScopeScore_OtherProjectSameOrganization_NeverInScope(t *testing.T) {
	req := RequestScope{ProjectID: isoOwnProject, Organization: isoOrg}

	cases := []struct {
		name string
		m    *memory.Memory
	}{
		{
			"project-scoped",
			&memory.Memory{ProjectID: ns(isoOtherProject), Organization: ns(isoOrg)},
		},
		{
			"component-scoped (the reproduced leak)",
			&memory.Memory{ProjectID: ns(isoOtherProject), Organization: ns(isoOrg), Component: ns("project-beta-helper")},
		},
		{
			"workstream-scoped",
			&memory.Memory{ProjectID: ns(isoOtherProject), Organization: ns(isoOrg), WorkstreamID: ns("ws-9")},
		},
		{
			"component- and workstream-scoped",
			&memory.Memory{ProjectID: ns(isoOtherProject), Organization: ns(isoOrg), Component: ns("c"), WorkstreamID: ns("ws-9")},
		},
		{
			"component-scoped without an organization of its own",
			&memory.Memory{ProjectID: ns(isoOtherProject), Component: ns("c")},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := ScopeScore(tt.m, req); got != scoreNoMatch {
				t.Fatalf("a memory of %s scored %v for a request in %s (same organization), want %v: "+
					"an organization must not reach into sibling projects", isoOtherProject, got, isoOwnProject, scoreNoMatch)
			}
		})
	}
}

func TestScopeScore_OrganizationMemoryWithoutProject_InScopeForThatOrganization(t *testing.T) {
	req := RequestScope{ProjectID: isoOwnProject, Organization: isoOrg}

	plain := &memory.Memory{Organization: ns(isoOrg)}
	if got := ScopeScore(plain, req); got != scoreOrganization {
		t.Errorf("organization-only memory in its own organization scored %v, want %v", got, scoreOrganization)
	}

	// Narrowed by component and asked about no component: still the
	// organization's memory.
	narrowed := &memory.Memory{Organization: ns(isoOrg), Component: ns("platform-tooling")}
	if got := ScopeScore(narrowed, req); got != scoreOrganization {
		t.Errorf("component-narrowed organization memory scored %v, want %v", got, scoreOrganization)
	}

	foreign := &memory.Memory{Organization: ns("someone-else")}
	if got := ScopeScore(foreign, req); got != scoreNoMatch {
		t.Errorf("another organization's memory scored %v, want %v", got, scoreNoMatch)
	}
}

func TestScopeScore_GlobalMemoryOnlyForMemoryWithNeitherProjectNorOrganization(t *testing.T) {
	req := RequestScope{ProjectID: isoOwnProject, Organization: isoOrg}

	if got := ScopeScore(&memory.Memory{}, req); got != scoreGlobal {
		t.Errorf("global memory scored %v, want %v", got, scoreGlobal)
	}

	// A memory naming a project is never "global" because the request's
	// project differs: it is simply out of scope.
	if got := ScopeScore(&memory.Memory{ProjectID: ns(isoOtherProject)}, req); got != scoreNoMatch {
		t.Errorf("other project's memory scored %v, want %v", got, scoreNoMatch)
	}
}

func TestScopeScore_ExplicitlyRequestedProject_IsThatProjectOnly(t *testing.T) {
	// The caller sits in project-alpha but asked for project-beta.
	req := RequestScope{ProjectID: isoOtherProject, Organization: isoOrg}

	wanted := []*memory.Memory{
		{ProjectID: ns(isoOtherProject), Organization: ns(isoOrg)},
		{ProjectID: ns(isoOtherProject), Organization: ns(isoOrg), Component: ns("project-beta-helper")},
		{ProjectID: ns(isoOtherProject), WorkstreamID: ns("ws-9")},
	}
	for i, m := range wanted {
		if got := ScopeScore(m, req); got != scoreProject {
			t.Errorf("requested project's memory #%d scored %v, want %v", i, got, scoreProject)
		}
	}

	own := &memory.Memory{ProjectID: ns(isoOwnProject), Organization: ns(isoOrg), Component: ns("project-alpha-api")}
	if got := ScopeScore(own, req); got != scoreNoMatch {
		t.Errorf("the caller's own project's memory scored %v for a request that named another project, want %v", got, scoreNoMatch)
	}
}

// TestScopeScore_ComponentNameDoesNotCrossProjects covers the sibling hole
// to the organization leak: an exact component match used to be accepted
// without looking at the memory's project, so any project's memory with a
// component called "api" answered a request naming component "api" in a
// different project.
func TestScopeScore_ComponentNameDoesNotCrossProjects(t *testing.T) {
	req := RequestScope{ProjectID: isoOwnProject, Organization: isoOrg, Component: "api", WorkstreamID: "ws-1"}

	sameProject := &memory.Memory{ProjectID: ns(isoOwnProject), Component: ns("api")}
	if got := ScopeScore(sameProject, req); got != scoreComponentWorkstream {
		t.Errorf("same project, same component scored %v, want %v", got, scoreComponentWorkstream)
	}

	otherProject := &memory.Memory{ProjectID: ns(isoOtherProject), Organization: ns(isoOrg), Component: ns("api")}
	if got := ScopeScore(otherProject, req); got != scoreNoMatch {
		t.Errorf("other project's memory with the same component name scored %v, want %v", got, scoreNoMatch)
	}

	otherWorkstream := &memory.Memory{ProjectID: ns(isoOtherProject), WorkstreamID: ns("ws-1")}
	if got := ScopeScore(otherWorkstream, req); got != scoreNoMatch {
		t.Errorf("other project's memory with the same workstream id scored %v, want %v", got, scoreNoMatch)
	}

	otherOrg := &memory.Memory{Organization: ns("someone-else"), Component: ns("api")}
	if got := ScopeScore(otherOrg, req); got != scoreNoMatch {
		t.Errorf("other organization's memory with the same component name scored %v, want %v", got, scoreNoMatch)
	}

	// A component-scoped memory with no project/organization boundary is
	// reachable by naming its component, as before.
	unbounded := &memory.Memory{Component: ns("api")}
	if got := ScopeScore(unbounded, req); got != scoreComponentWorkstream {
		t.Errorf("boundary-less component memory scored %v for the matching component, want %v", got, scoreComponentWorkstream)
	}
	if got := ScopeScore(unbounded, RequestScope{ProjectID: isoOwnProject}); got != scoreNoMatch {
		t.Errorf("boundary-less component memory scored %v for a request naming no component, want %v", got, scoreNoMatch)
	}
}

func TestScopeScore_AllProjects_LiftsOnlyTheProjectBoundary(t *testing.T) {
	req := RequestScope{AllProjects: true}

	reachable := []*memory.Memory{
		{ProjectID: ns(isoOtherProject)},
		{ProjectID: ns(isoOwnProject), Component: ns("c")},
		{ProjectID: ns(isoOtherProject), WorkstreamID: ns("ws-9")},
		{Organization: ns("someone-else")},
		{},
	}
	for i, m := range reachable {
		if got := ScopeScore(m, req); got == scoreNoMatch {
			t.Errorf("memory #%d (%+v) is out of scope under AllProjects, want in scope", i, m)
		}
	}

	// The tier ordering survives: project > organization > global.
	project := ScopeScore(&memory.Memory{ProjectID: ns(isoOtherProject)}, req)
	organization := ScopeScore(&memory.Memory{Organization: ns("someone-else")}, req)
	global := ScopeScore(&memory.Memory{}, req)
	if !(project > organization && organization > global) {
		t.Errorf("AllProjects broke tier ordering: project=%v organization=%v global=%v", project, organization, global)
	}

	// A request that names a component still excludes a different one.
	named := RequestScope{AllProjects: true, Component: "api"}
	if got := ScopeScore(&memory.Memory{ProjectID: ns(isoOtherProject), Component: ns("web")}, named); got != scoreNoMatch {
		t.Errorf("AllProjects still must not match a different component, got %v", got)
	}
}

// TestScopeScore_AllProjectsIsNeverImplicit pins that the zero RequestScope
// -- what every default code path builds -- does not read across projects.
func TestScopeScore_AllProjectsIsNeverImplicit(t *testing.T) {
	if got := ScopeScore(&memory.Memory{ProjectID: ns(isoOtherProject)}, RequestScope{}); got != scoreNoMatch {
		t.Fatalf("a zero RequestScope reached another project's memory (score %v)", got)
	}
	if got := ScopeScore(&memory.Memory{Organization: ns(isoOrg)}, RequestScope{}); got != scoreNoMatch {
		t.Fatalf("a zero RequestScope reached an organization's memory (score %v)", got)
	}
}
