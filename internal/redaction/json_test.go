package redaction

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedact_KeepsProseAboutCookies(t *testing.T) {
	prose := "Cookie: SameSite must be Lax"

	if got := Redact(prose); got != prose {
		t.Errorf("Redact(%q) = %q, want it unchanged", prose, got)
	}
}

func TestRedactJSON_MasksValuesAndKeepsValidJSON(t *testing.T) {
	tests := []struct {
		name    string
		command string
		secret  string
	}{
		{name: "password at end of string", command: "mysql --password=hunter2", secret: "hunter2"},
		{name: "cookie header", command: "curl -H 'Cookie: sid=abcdef123456'", secret: "abcdef123456"},
		{name: "quoted api key", command: `api_key: "abcdefgh12345678"`, secret: "abcdefgh12345678"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"command": test.command, "exit_code": 0})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}

			got, err := RedactJSON(raw)
			if err != nil {
				t.Fatalf("RedactJSON: %v", err)
			}
			if !json.Valid(got) || strings.Contains(string(got), test.secret) {
				t.Errorf("RedactJSON = %s, want valid JSON without %q", got, test.secret)
			}
		})
	}
}
