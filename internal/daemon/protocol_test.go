package daemon

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// roundTrip marshals v to JSON and unmarshals it into a fresh T, failing
// the test on any error.
func roundTrip[T any](t *testing.T, v T) T {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal: %v (payload: %s)", err, data)
	}
	return out
}

// assertCoreFields checks the fields common to every action (Request
// contains a json.RawMessage field, so it is not comparable with ==;
// these helpers compare the relevant fields directly instead).
func assertCoreFields(t *testing.T, got, want Request) {
	t.Helper()
	if got.Version != want.Version || got.Action != want.Action ||
		got.Agent != want.Agent || got.CWD != want.CWD ||
		got.Session != want.Session || got.Prompt != want.Prompt ||
		got.Branch != want.Branch {
		t.Fatalf("round trip mismatch: got %+v, want %+v", got, want)
	}
}

func TestRequestRoundTrip_Context(t *testing.T) {
	req := Request{
		Version: CurrentVersion,
		Action:  ActionContext,
		Agent:   "claude",
		CWD:     "/Users/me/project",
		Session: "ses_1",
		Prompt:  "fix selenium grid",
	}
	got := roundTrip(t, req)
	assertCoreFields(t, got, req)
}

func TestRequestRoundTrip_Event(t *testing.T) {
	req := Request{
		Version:      CurrentVersion,
		Action:       ActionEvent,
		Agent:        "codex",
		CWD:          "/repo",
		Session:      "ses_2",
		EventType:    "test",
		EventPayload: json.RawMessage(`{"command":"mvn test","status":"failed"}`),
	}
	got := roundTrip(t, req)
	if got.EventType != req.EventType {
		t.Errorf("EventType: got %q, want %q", got.EventType, req.EventType)
	}
	if string(got.EventPayload) != string(req.EventPayload) {
		t.Errorf("EventPayload: got %s, want %s", got.EventPayload, req.EventPayload)
	}
	if got.Agent != req.Agent || got.CWD != req.CWD || got.Session != req.Session {
		t.Errorf("identity fields mismatch: got %+v", got)
	}
}

func TestRequestRoundTrip_SessionStart(t *testing.T) {
	req := Request{
		Version: CurrentVersion,
		Action:  ActionSessionStart,
		Agent:   "claude",
		CWD:     "/repo",
		Session: "ses_3",
		Branch:  "task/selenium-grid",
	}
	got := roundTrip(t, req)
	assertCoreFields(t, got, req)
}

func TestRequestRoundTrip_SessionEnd(t *testing.T) {
	req := Request{
		Version: CurrentVersion,
		Action:  ActionSessionEnd,
		Agent:   "claude",
		CWD:     "/repo",
		Session: "ses_3",
		Branch:  "task/selenium-grid",
	}
	got := roundTrip(t, req)
	assertCoreFields(t, got, req)
}

func TestRequestRoundTrip_Remember(t *testing.T) {
	req := Request{
		Version: CurrentVersion,
		Action:  ActionRemember,
		Agent:   "claude",
		CWD:     "/repo",
		Session: "ses_4",
		Remember: &RememberRequest{
			Type:         "decision",
			Title:        "Use remote WebDriver selection",
			Summary:      "Selected remote driver over local for grid stability.",
			Body:         "Long form rationale.",
			ProjectID:    "github.com/ygrip/testara",
			Organization: "ygrip",
			Component:    "selenium",
			WorkstreamID: "selenium-grid",
			Evidence:     []string{"D041", "commit abc123"},
		},
	}
	got := roundTrip(t, req)
	if got.Remember == nil {
		t.Fatalf("Remember: got nil after round trip")
	}
	gotR, wantR := got.Remember, req.Remember
	if gotR.Type != wantR.Type || gotR.Title != wantR.Title || gotR.Summary != wantR.Summary ||
		gotR.Body != wantR.Body || gotR.ProjectID != wantR.ProjectID ||
		gotR.Organization != wantR.Organization || gotR.Component != wantR.Component ||
		gotR.WorkstreamID != wantR.WorkstreamID || !equalStrings(gotR.Evidence, wantR.Evidence) {
		t.Fatalf("Remember mismatch: got %+v, want %+v", gotR, wantR)
	}
	if got.Agent != req.Agent || got.CWD != req.CWD || got.Session != req.Session {
		t.Errorf("identity fields mismatch: got %+v", got)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRequestRoundTrip_Search(t *testing.T) {
	project := "github.com/ygrip/testara"
	limit := 5
	req := Request{
		Version: CurrentVersion,
		Action:  ActionSearch,
		Agent:   "claude",
		CWD:     "/repo",
		Session: "ses_5",
		Prompt:  "selenium grid",
		Search: &SearchRequest{
			ProjectID: &project,
			Limit:     &limit,
		},
	}
	got := roundTrip(t, req)
	if got.Search == nil {
		t.Fatalf("Search: got nil after round trip")
	}
	if got.Search.ProjectID == nil || *got.Search.ProjectID != project {
		t.Errorf("Search.ProjectID: got %+v, want %q", got.Search.ProjectID, project)
	}
	if got.Search.Limit == nil || *got.Search.Limit != limit {
		t.Errorf("Search.Limit: got %+v, want %d", got.Search.Limit, limit)
	}
	if got.Prompt != req.Prompt {
		t.Errorf("Prompt: got %q, want %q", got.Prompt, req.Prompt)
	}
}

func TestRequestRoundTrip_Revision(t *testing.T) {
	req := Request{
		Version: CurrentVersion,
		Action:  ActionRevision,
		Agent:   "claude",
		CWD:     "/repo",
		Session: "ses_6",
	}
	got := roundTrip(t, req)
	assertCoreFields(t, got, req)
}

// TestUnmarshalIgnoresUnknownFields proves (rather than assumes) that
// decoding a JSON payload with extra, unrecognized fields into a Request
// succeeds and simply drops them, which is what gives the protocol forward
// compatibility (§43 acceptance criteria).
func TestUnmarshalIgnoresUnknownFields(t *testing.T) {
	payload := []byte(`{
		"version": 1,
		"action": "context",
		"agent": "claude",
		"cwd": "/repo",
		"session": "ses_1",
		"prompt": "fix selenium grid",
		"from_the_future_field": "should be ignored",
		"nested_unknown": {"a": 1, "b": [1,2,3]},
		"another_extra": 42
	}`)

	var req Request
	if err := json.Unmarshal(payload, &req); err != nil {
		t.Fatalf("unmarshal with unknown fields should succeed, got error: %v", err)
	}

	if req.Version != 1 || req.Action != ActionContext || req.Agent != "claude" ||
		req.CWD != "/repo" || req.Session != "ses_1" || req.Prompt != "fix selenium grid" {
		t.Fatalf("known fields not populated correctly: %+v", req)
	}
}

func TestValidateRequest_AcceptsAllKnownActions(t *testing.T) {
	actions := []string{
		ActionContext, ActionEvent, ActionSessionStart, ActionSessionEnd,
		ActionRemember, ActionSearch, ActionRevision,
		ActionInvalidate, ActionUpdate, ActionDelete,
	}
	for _, action := range actions {
		req := Request{Version: CurrentVersion, Action: action}
		if err := ValidateRequest(req); err != nil {
			t.Errorf("ValidateRequest(%q): unexpected error: %v", action, err)
		}
	}
}

func TestValidateRequest_RejectsUnknownAction(t *testing.T) {
	req := Request{Version: CurrentVersion, Action: "self_destruct"}
	err := ValidateRequest(req)
	if err == nil {
		t.Fatalf("ValidateRequest: expected error for unknown action, got nil")
	}
	var protoErr *ProtocolError
	if !errors.As(err, &protoErr) {
		t.Fatalf("ValidateRequest: expected *ProtocolError, got %T: %v", err, err)
	}
	if protoErr.Code != ErrCodeUnknownAction {
		t.Errorf("Code: got %q, want %q", protoErr.Code, ErrCodeUnknownAction)
	}
}

func TestValidateRequest_RejectsUnsupportedVersion(t *testing.T) {
	req := Request{Version: CurrentVersion + 1, Action: ActionContext}
	err := ValidateRequest(req)
	if err == nil {
		t.Fatalf("ValidateRequest: expected error for unsupported version, got nil")
	}
	var protoErr *ProtocolError
	if !errors.As(err, &protoErr) {
		t.Fatalf("ValidateRequest: expected *ProtocolError, got %T: %v", err, err)
	}
	if protoErr.Code != ErrCodeUnsupportedVersion {
		t.Errorf("Code: got %q, want %q", protoErr.Code, ErrCodeUnsupportedVersion)
	}
}

func TestResponseWithError_RoundTrip(t *testing.T) {
	resp := NewErrorResponse(ErrCodeUnknownAction, `unknown action "self_destruct"`)
	got := roundTrip(t, resp)
	if got.Error == nil {
		t.Fatalf("Error: got nil after round trip")
	}
	if *got.Error != *resp.Error {
		t.Fatalf("Error mismatch: got %+v, want %+v", *got.Error, *resp.Error)
	}
}

// TestResponseWithoutError_OmitsErrorField confirms that Response.Error
// (a *ProtocolError) is genuinely omitted from the encoded JSON when nil,
// rather than encoded as `"error":null`. omitempty on a pointer field
// treats nil as empty, but this is verified explicitly rather than
// assumed, since omitempty behaves differently for some other types
// (e.g. it does not omit a non-nil pointer to a zero value).
func TestResponseWithoutError_OmitsErrorField(t *testing.T) {
	resp := Response{
		Context:  "[MOM]\nD041 ...",
		Memories: []string{"D041"},
		Tokens:   74,
	}
	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(data), "error") {
		t.Fatalf("expected no \"error\" key in JSON when Error is nil, got: %s", data)
	}

	got := roundTrip(t, resp)
	if got.Error != nil {
		t.Fatalf("Error: got %+v after round trip, want nil", got.Error)
	}
}

func TestKnowsProtocolRoundTripAndValidation(t *testing.T) {
	project, status, limit := "github.com/ygrip/mom", "active", 7
	req := Request{
		Version: CurrentVersion, Action: ActionKnows,
		Knows: &KnowsRequest{ProjectID: &project, Status: &status, Limit: &limit},
	}
	got := roundTrip(t, req)
	if got.Knows == nil || *got.Knows.ProjectID != project || *got.Knows.Status != status || *got.Knows.Limit != limit {
		t.Fatalf("Knows round trip = %+v, want %+v", got.Knows, req.Knows)
	}
	resp := roundTrip(t, Response{
		Knowledge: []KnowledgeResult{{ID: "M1", Title: "Title", Status: "active"}},
		NextPage:  "next", PreviousPage: "previous",
	})
	if len(resp.Knowledge) != 1 || resp.Knowledge[0].ID != "M1" || resp.NextPage != "next" || resp.PreviousPage != "previous" {
		t.Fatalf("Response round trip = %+v", resp)
	}
	if err := ValidateRequest(Request{Version: CurrentVersion, Action: ActionKnows}); err != nil {
		t.Fatalf("ValidateRequest(ActionKnows): %v", err)
	}
}
