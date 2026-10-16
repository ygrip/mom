package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ApplyOverride returns a copy of cfg with the field named by the dotted
// key (e.g. "context.max_memories", matching Config's TOML keys) set to
// value, parsed according to that field's type. Per
// MOM_IMPLEMENTATION_PLAN_v2.md §41, this is the fixed, small set of keys
// per-project overrides (see bd task mom-6cz.6, `mom project set`) are
// allowed to touch — there is no generic reflective path lookup, since the
// plan explicitly asks to "keep configuration small".
//
// An unknown key or a value that fails to parse for its field's type
// returns a clear, wrapped error rather than silently ignoring the
// override; cfg itself is returned unmodified in that case.
func ApplyOverride(cfg Config, key, value string) (Config, error) {
	switch key {
	case "context.target_tokens":
		n, err := strconv.Atoi(value)
		if err != nil {
			return cfg, fmt.Errorf("config: override %q: invalid int %q: %w", key, value, err)
		}
		cfg.Context.TargetTokens = n
	case "context.max_tokens":
		n, err := strconv.Atoi(value)
		if err != nil {
			return cfg, fmt.Errorf("config: override %q: invalid int %q: %w", key, value, err)
		}
		cfg.Context.MaxTokens = n
	case "context.max_memories":
		n, err := strconv.Atoi(value)
		if err != nil {
			return cfg, fmt.Errorf("config: override %q: invalid int %q: %w", key, value, err)
		}
		cfg.Context.MaxMemories = n
	case "context.minimum_score":
		f, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return cfg, fmt.Errorf("config: override %q: invalid float %q: %w", key, value, err)
		}
		cfg.Context.MinimumScore = f
	case "retention.events_days":
		n, err := strconv.Atoi(value)
		if err != nil {
			return cfg, fmt.Errorf("config: override %q: invalid int %q: %w", key, value, err)
		}
		cfg.Retention.EventsDays = n
	case "retention.failed_events_days":
		n, err := strconv.Atoi(value)
		if err != nil {
			return cfg, fmt.Errorf("config: override %q: invalid int %q: %w", key, value, err)
		}
		cfg.Retention.FailedEventsDays = n
	case "daemon.autostart":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return cfg, fmt.Errorf("config: override %q: invalid bool %q: %w", key, value, err)
		}
		cfg.Daemon.Autostart = b
	case "privacy.redact_secrets":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return cfg, fmt.Errorf("config: override %q: invalid bool %q: %w", key, value, err)
		}
		cfg.Privacy.RedactSecrets = b
	case "learning.auto_candidates":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return cfg, fmt.Errorf("config: override %q: invalid bool %q: %w", key, value, err)
		}
		cfg.Learning.AutoCandidates = b
	default:
		return cfg, fmt.Errorf("config: unknown override key %q (valid keys: %s)", key, strings.Join(OverridableKeys(), ", "))
	}
	return cfg, nil
}

// OverridableKeys returns the sorted set of dotted keys ApplyOverride
// accepts, for use in CLI help text and error messages.
func OverridableKeys() []string {
	keys := []string{
		"context.target_tokens",
		"context.max_tokens",
		"context.max_memories",
		"context.minimum_score",
		"retention.events_days",
		"retention.failed_events_days",
		"daemon.autostart",
		"privacy.redact_secrets",
		"learning.auto_candidates",
	}
	sort.Strings(keys)
	return keys
}
