package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// nonexistentSocketPath returns a path within a fresh temp dir that has no
// socket file at all, so any daemon.TryContext against it fails fast with
// ok=false (connection refused / no such file) — simulating "no daemon
// running" without needing to actually start or stop a daemon.
func nonexistentSocketPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "mom.sock")
}

// decodeLines splits raw newline-delimited JSON-RPC responses and decodes
// each into a generic map, keyed by the response's "id" field (as its raw
// JSON text, e.g. "1") for easy lookup by the test.
func decodeLines(t *testing.T, raw []byte) map[string]map[string]any {
	t.Helper()
	out := make(map[string]map[string]any)
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal(line, &msg); err != nil {
			t.Fatalf("response line is not valid JSON: %v\nline: %s", err, line)
		}
		idBytes, err := json.Marshal(msg["id"])
		if err != nil {
			t.Fatalf("marshal id: %v", err)
		}
		out[string(idBytes)] = msg
	}
	return out
}

// TestInitializeHandshake feeds a real "initialize" request and asserts a
// well-formed handshake response: JSON-RPC envelope correct, a
// protocolVersion present, and serverInfo naming this server.
func TestInitializeHandshake(t *testing.T) {
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n")
	var out bytes.Buffer

	srv := NewServer(in, &out, nonexistentSocketPath(t))
	if err := srv.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	resp := decodeLines(t, out.Bytes())["1"]
	if resp == nil {
		t.Fatalf("no response for id 1, got: %s", out.String())
	}
	if resp["jsonrpc"] != "2.0" {
		t.Errorf("jsonrpc = %v, want 2.0", resp["jsonrpc"])
	}
	if resp["error"] != nil {
		t.Fatalf("initialize returned an error: %v", resp["error"])
	}
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("result is not an object: %v", resp["result"])
	}
	if pv, _ := result["protocolVersion"].(string); pv == "" {
		t.Errorf("protocolVersion missing/empty in initialize result: %v", result)
	}
	serverInfo, ok := result["serverInfo"].(map[string]any)
	if !ok {
		t.Fatalf("serverInfo missing/not an object: %v", result)
	}
	if serverInfo["name"] != "mom" {
		t.Errorf("serverInfo.name = %v, want mom", serverInfo["name"])
	}
	if _, ok := result["capabilities"].(map[string]any); !ok {
		t.Errorf("capabilities missing/not an object: %v", result)
	}
}

// TestToolsListReturnsExactlyRegisteredTools asserts tools/list returns
// exactly the registered tool set below — no more, no less.
func TestToolsListReturnsExactlyRegisteredTools(t *testing.T) {
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}` + "\n")
	var out bytes.Buffer

	srv := NewServer(in, &out, nonexistentSocketPath(t))
	if err := srv.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	resp := decodeLines(t, out.Bytes())["1"]
	if resp == nil {
		t.Fatalf("no response for id 1, got: %s", out.String())
	}
	result, ok := resp["result"].(map[string]any)
	if !ok {
		t.Fatalf("result is not an object: %v", resp["result"])
	}
	toolsRaw, ok := result["tools"].([]any)
	if !ok {
		t.Fatalf("tools is not an array: %v", result["tools"])
	}

	want := map[string]bool{
		"mom_search": true, "mom_knows": true, "mom_get": true, "mom_remember": true,
		"mom_history": true, "mom_supersede": true, "mom_handoff": true,
		"mom_invalidate": true, "mom_update": true, "mom_delete": true,
		"mom_projects": true, "mom_workstream_set": true,
	}
	got := make(map[string]bool, len(toolsRaw))
	for _, raw := range toolsRaw {
		tool, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("tool entry is not an object: %v", raw)
		}
		name, _ := tool["name"].(string)
		if name == "" {
			t.Fatalf("tool entry missing name: %v", tool)
		}
		if _, ok := tool["description"].(string); !ok {
			t.Errorf("tool %s missing description", name)
		}
		if _, ok := tool["inputSchema"]; !ok {
			t.Errorf("tool %s missing inputSchema", name)
		}
		got[name] = true
	}

	if len(got) != 12 {
		t.Fatalf("got %d distinct tools, want 12: %v", len(got), got)
	}
	for name := range want {
		if !got[name] {
			t.Errorf("missing expected tool %q", name)
		}
	}
	for name := range got {
		if !want[name] {
			t.Errorf("unexpected extra tool %q", name)
		}
	}
}

// TestToolsCallDaemonUnreachableReturnsToolErrorAndSurvives is the direct
// proof of mom-5w5.1's acceptance criterion: calling a tool with no daemon
// running returns a structured tool error (not a panic/crash), and the
// server keeps serving afterward — a second, unrelated request in the same
// run still gets a normal response.
func TestToolsCallDaemonUnreachableReturnsToolErrorAndSurvives(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_search","arguments":{"query":"selenium grid"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"mom_handoff","arguments":{"project":"proj-a"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"initialize","params":{}}`,
	}, "\n") + "\n"

	in := strings.NewReader(input)
	var out bytes.Buffer

	srv := NewServer(in, &out, nonexistentSocketPath(t))
	if err := srv.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	responses := decodeLines(t, out.Bytes())

	for _, id := range []string{"1", "2"} {
		resp := responses[id]
		if resp == nil {
			t.Fatalf("no response for id %s, got: %s", id, out.String())
		}
		if resp["error"] != nil {
			t.Fatalf("tools/call id %s returned a JSON-RPC-level error (want a tool-level error inside result): %v", id, resp["error"])
		}
		result, ok := resp["result"].(map[string]any)
		if !ok {
			t.Fatalf("id %s: result is not an object: %v", id, resp["result"])
		}
		if isErr, _ := result["isError"].(bool); !isErr {
			t.Fatalf("id %s: isError = %v, want true (daemon unreachable)", id, result["isError"])
		}
		content, ok := result["content"].([]any)
		if !ok || len(content) == 0 {
			t.Fatalf("id %s: content missing/empty: %v", id, result["content"])
		}
		block, ok := content[0].(map[string]any)
		if !ok {
			t.Fatalf("id %s: content[0] is not an object: %v", id, content[0])
		}
		text, _ := block["text"].(string)
		if !strings.Contains(text, "unreachable") {
			t.Errorf("id %s: tool error text = %q, want it to mention the daemon being unreachable", id, text)
		}
	}

	// The server loop must still be alive and answering: prove it with a
	// completely unrelated request (id 3, "initialize") processed after
	// the two tool-error calls above.
	initResp := responses["3"]
	if initResp == nil {
		t.Fatalf("no response for id 3 (initialize) after prior tool errors — server loop did not survive, got: %s", out.String())
	}
	if initResp["error"] != nil {
		t.Fatalf("post-error initialize returned an error: %v", initResp["error"])
	}
}

// TestMalformedInputDoesNotCrashServerLoop feeds invalid JSON followed by a
// valid request in the same stream and asserts the loop survives and still
// answers the valid one.
func TestMalformedInputDoesNotCrashServerLoop(t *testing.T) {
	input := strings.Join([]string{
		`not json at all {{{`,
		`{"jsonrpc":"2.0","id":"not-quite-valid"`, // truncated JSON object
		`{"jsonrpc":"2.0","id":7,"method":"tools/list","params":{}}`,
	}, "\n") + "\n"

	in := strings.NewReader(input)
	var out bytes.Buffer

	srv := NewServer(in, &out, nonexistentSocketPath(t))
	if err := srv.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	responses := decodeLines(t, out.Bytes())

	// Both malformed lines should have produced a JSON-RPC parse error
	// response with id null, which decodeLines keys as the JSON text
	// "null" — collapsing both into one entry is fine, the point is that
	// at least one error response was emitted rather than the process
	// dying silently.
	if resp, ok := responses["null"]; ok {
		if resp["error"] == nil {
			t.Errorf("expected an error response for malformed input, got: %v", resp)
		}
	}

	valid := responses["7"]
	if valid == nil {
		t.Fatalf("no response for id 7 after malformed input — server loop did not survive, got: %s", out.String())
	}
	if valid["error"] != nil {
		t.Fatalf("tools/list after malformed input returned an error: %v", valid["error"])
	}
	result, ok := valid["result"].(map[string]any)
	if !ok {
		t.Fatalf("id 7: result is not an object: %v", valid["result"])
	}
	if tools, ok := result["tools"].([]any); !ok || len(tools) != 12 {
		t.Fatalf("id 7: tools/list after malformed input = %v, want 12 tools", result["tools"])
	}
}

// TestUnknownToolNameIsAJSONRPCError asserts calling a tool name that
// isn't one of the six registered tools is rejected as a JSON-RPC-level
// invalid-params error, not routed to any handler.
func TestUnknownToolNameIsAJSONRPCError(t *testing.T) {
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mom_does_not_exist","arguments":{}}}` + "\n")
	var out bytes.Buffer

	srv := NewServer(in, &out, nonexistentSocketPath(t))
	if err := srv.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	resp := decodeLines(t, out.Bytes())["1"]
	if resp == nil {
		t.Fatalf("no response for id 1, got: %s", out.String())
	}
	if resp["error"] == nil {
		t.Fatalf("expected a JSON-RPC error for an unknown tool name, got: %v", resp)
	}
}

// TestNotificationGetsNoResponse asserts a request with no "id" (a
// JSON-RPC notification, e.g. MCP's "notifications/initialized") produces
// no output at all, while a following real request still gets answered.
func TestNotificationGetsNoResponse(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`,
	}, "\n") + "\n"

	in := strings.NewReader(input)
	var out bytes.Buffer

	srv := NewServer(in, &out, nonexistentSocketPath(t))
	if err := srv.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	lines := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n"))
	if len(lines) != 1 {
		t.Fatalf("got %d output lines, want exactly 1 (notification must not be answered): %s", len(lines), out.String())
	}
}
