// tools_isolation_test.go covers the project-isolation contract as the agent
// meets it: stated in the tool descriptions an agent reads before it calls
// anything, and honored by the real tools against a real daemon.
package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"mom/internal/memory"
	"mom/internal/project"
)

// toolSchemas decodes tools/list into name -> (description, properties).
func toolSchemas(t *testing.T) map[string]struct {
	description string
	properties  map[string]map[string]any
} {
	t.Helper()
	srv := NewServer(strings.NewReader(""), nil, nonexistentSocketPath(t))
	out := map[string]struct {
		description string
		properties  map[string]map[string]any
	}{}
	for _, name := range srv.toolOrder {
		def := srv.tools[name].def
		var schema struct {
			Properties map[string]map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
			t.Fatalf("%s: input schema is not JSON: %v", name, err)
		}
		out[name] = struct {
			description string
			properties  map[string]map[string]any
		}{def.Description, schema.Properties}
	}
	return out
}

func TestToolDescriptions_StateProjectIsolation(t *testing.T) {
	tools := toolSchemas(t)

	search := tools["mom_search"]
	for _, want := range []string{"project-isolated", "never another project's", "same organization", `"*"`} {
		if !strings.Contains(search.description, want) {
			t.Errorf("mom_search description does not say %q:\n%s", want, search.description)
		}
	}
	searchProject, _ := search.properties["project"]["description"].(string)
	for _, want := range []string{"isolated to that one project", `"*"`, "the only way to read across"} {
		if !strings.Contains(searchProject, want) {
			t.Errorf("mom_search project argument does not say %q:\n%s", want, searchProject)
		}
	}

	knows := tools["mom_knows"]
	if !strings.Contains(knows.description, "project-scoped") {
		t.Errorf("mom_knows description does not say browsing is project-scoped:\n%s", knows.description)
	}
	knowsProject, _ := knows.properties["project"]["description"].(string)
	if !strings.Contains(knowsProject, `"*" is not accepted`) {
		t.Errorf(`mom_knows project argument does not say "*" is refused:`+"\n%s", knowsProject)
	}

	handoffProject, _ := tools["mom_handoff"].properties["project"]["description"].(string)
	if !strings.Contains(handoffProject, "one project only") {
		t.Errorf("mom_handoff project argument does not say it is one project only:\n%s", handoffProject)
	}
}

func seedTwoProjects(t *testing.T, sqlDB *sql.DB) {
	t.Helper()
	store := memory.NewStore(sqlDB)
	for id, key := range map[string]string{
		"MI-ALPHA": "github.com/acme/alpha",
		"MI-BETA":  "github.com/acme/beta",
	} {
		if err := store.Create(context.Background(), &memory.Memory{
			ID: id, Type: memory.TypeDecision, Status: memory.StatusVerified,
			ProjectID:    sql.NullString{String: key, Valid: true},
			Organization: sql.NullString{String: "acme", Valid: true},
			Component:    sql.NullString{String: "core", Valid: true},
			Title:        "pelican pelican", Summary: "pelican pelican summary",
		}); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
}

func TestMomSearch_ProjectIsolationAndStar(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)
	seedTwoProjects(t, sqlDB)

	call := func(args string) string {
		t.Helper()
		result := runOne(t, socketPath,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":`+args+`}}`)
		if isErr, _ := result["isError"].(bool); isErr {
			t.Fatalf("mom_search %s returned a tool error: %s", args, firstContentText(t, result))
		}
		return firstContentText(t, result)
	}

	// Naming one project reads that project only, even though the other
	// shares its organization and its component name.
	alpha := call(`{"query":"pelican","project":"github.com/acme/alpha"}`)
	if !strings.Contains(alpha, "MI-ALPHA") || strings.Contains(alpha, "MI-BETA") {
		t.Errorf("search project=alpha = %q, want alpha's memory only", alpha)
	}

	// "*" is the explicit all-projects value.
	all := call(`{"query":"pelican","project":"` + project.AllProjects + `"}`)
	if !strings.Contains(all, "MI-ALPHA") || !strings.Contains(all, "MI-BETA") {
		t.Errorf(`search project="*" = %q, want both projects' memories`, all)
	}

	// With "*" and nothing matching, the message says what was searched.
	none := call(`{"query":"zzznothingmatches","project":"*"}`)
	if !strings.Contains(none, "no matches found across all projects") {
		t.Errorf(`search project="*" with no match = %q, want it to say all projects were searched`, none)
	}
}

func TestMomKnowsAndHandoff_RefuseAllProjects(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)
	seedTwoProjects(t, sqlDB)

	for _, tool := range []string{"mom_knows", "mom_handoff"} {
		result := runOne(t, socketPath,
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":{"project":"*"}}}`)
		if isErr, _ := result["isError"].(bool); !isErr {
			t.Errorf(`%s project="*" should be a tool error, got %q`, tool, firstContentText(t, result))
			continue
		}
		if text := firstContentText(t, result); !strings.Contains(text, "only supported by search") {
			t.Errorf(`%s project="*" error = %q, want it to point at mom_search`, tool, text)
		}
	}
}

func TestMomSearch_AmbiguousBareProjectNamesTheCandidates(t *testing.T) {
	socketPath, sqlDB := startTestDaemon(t)
	store := memory.NewStore(sqlDB)
	for id, key := range map[string]string{"AB-1": "github.com/ygrip/punakawan", "AB-2": "github.com/example-team/punakawan"} {
		if err := store.Create(context.Background(), &memory.Memory{
			ID: id, Type: memory.TypeDecision, Status: memory.StatusVerified,
			ProjectID: sql.NullString{String: key, Valid: true},
			Title:     "gremlin", Summary: "gremlin summary",
		}); err != nil {
			t.Fatal(err)
		}
	}

	result := runOne(t, socketPath,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{"query":"gremlin","project":"punakawan"}}}`)
	text := firstContentText(t, result)
	if isErr, _ := result["isError"].(bool); !isErr {
		t.Fatalf("an ambiguous project should be a tool error, got %q", text)
	}
	for _, key := range []string{"github.com/ygrip/punakawan", "github.com/example-team/punakawan"} {
		if !strings.Contains(text, key) {
			t.Errorf("error %q does not name candidate %s", text, key)
		}
	}
}
