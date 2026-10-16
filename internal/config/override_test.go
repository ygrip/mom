package config

import "testing"

func TestApplyOverride_AllKeys(t *testing.T) {
	cases := []struct {
		key   string
		value string
		check func(c Config) bool
	}{
		{"context.target_tokens", "111", func(c Config) bool { return c.Context.TargetTokens == 111 }},
		{"context.max_tokens", "222", func(c Config) bool { return c.Context.MaxTokens == 222 }},
		{"context.max_memories", "7", func(c Config) bool { return c.Context.MaxMemories == 7 }},
		{"context.minimum_score", "0.9", func(c Config) bool { return c.Context.MinimumScore == 0.9 }},
		{"retention.events_days", "14", func(c Config) bool { return c.Retention.EventsDays == 14 }},
		{"retention.failed_events_days", "45", func(c Config) bool { return c.Retention.FailedEventsDays == 45 }},
		{"daemon.autostart", "false", func(c Config) bool { return c.Daemon.Autostart == false }},
		{"privacy.redact_secrets", "false", func(c Config) bool { return c.Privacy.RedactSecrets == false }},
		{"learning.auto_candidates", "true", func(c Config) bool { return c.Learning.AutoCandidates == true }},
	}

	for _, tc := range cases {
		got, err := ApplyOverride(DefaultConfig(), tc.key, tc.value)
		if err != nil {
			t.Fatalf("ApplyOverride(%q, %q): unexpected error: %v", tc.key, tc.value, err)
		}
		if !tc.check(got) {
			t.Fatalf("ApplyOverride(%q, %q): field not set as expected, got %+v", tc.key, tc.value, got)
		}
	}
}

func TestApplyOverride_UnknownKey(t *testing.T) {
	_, err := ApplyOverride(DefaultConfig(), "context.does_not_exist", "1")
	if err == nil {
		t.Fatal("ApplyOverride: want error for unknown key, got nil")
	}
}

func TestApplyOverride_InvalidValueForType(t *testing.T) {
	cases := []struct{ key, value string }{
		{"context.max_memories", "not-a-number"},
		{"context.minimum_score", "not-a-float"},
		{"daemon.autostart", "not-a-bool"},
	}
	for _, tc := range cases {
		if _, err := ApplyOverride(DefaultConfig(), tc.key, tc.value); err == nil {
			t.Fatalf("ApplyOverride(%q, %q): want error for invalid value, got nil", tc.key, tc.value)
		}
	}
}

func TestApplyOverride_OnlyTouchesTargetField(t *testing.T) {
	base := DefaultConfig()
	got, err := ApplyOverride(base, "context.max_memories", "1")
	if err != nil {
		t.Fatalf("ApplyOverride: %v", err)
	}
	got.Context.MaxMemories = base.Context.MaxMemories // reset the one field we intentionally changed
	if got != base {
		t.Fatalf("ApplyOverride: unexpected side effect on other fields: got %+v, want %+v", got, base)
	}
}
