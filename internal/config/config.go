package config

import (
	"errors"
	"fmt"
	"os"

	"github.com/BurntSushi/toml"
)

// Config holds mom's global configuration, loaded from the TOML file at
// Paths.ConfigPath. See MOM_IMPLEMENTATION_PLAN_v2.md §41. There is no
// per-project override here — project-specific settings live in mom's
// central DB (a separate feature).
type Config struct {
	Context   ContextConfig   `toml:"context"`
	Retention RetentionConfig `toml:"retention"`
	Daemon    DaemonConfig    `toml:"daemon"`
	Privacy   PrivacyConfig   `toml:"privacy"`
	Learning  LearningConfig  `toml:"learning"`
	Logging   LoggingConfig   `toml:"logging"`
}

// ContextConfig controls how much context mom assembles and surfaces.
type ContextConfig struct {
	// TargetTokens is the preferred size, in tokens, of assembled context.
	TargetTokens int `toml:"target_tokens"`
	// MaxTokens is the hard cap, in tokens, on assembled context.
	MaxTokens int `toml:"max_tokens"`
	// MaxMemories is the maximum number of memories surfaced at once.
	MaxMemories int `toml:"max_memories"`
	// MinimumScore is the minimum relevance score a memory must meet to
	// be surfaced.
	MinimumScore float64 `toml:"minimum_score"`
}

// RetentionConfig controls how long mom keeps recorded events and
// unreviewed candidate memories (§31).
type RetentionConfig struct {
	// EventsDays is how many days successful events are retained.
	EventsDays int `toml:"events_days"`
	// FailedEventsDays is how many days failed events are retained.
	FailedEventsDays int `toml:"failed_events_days"`
	// CandidateExpiryDays is how many days an unreviewed candidate memory
	// is kept before `mom gc` expires it (transitions it to invalidated).
	// §31 says only "candidates until reviewed/expired", with no specific
	// duration, so this reuses EventsDays' 30-day default as a reasonable
	// "unreviewed for about a month" window rather than inventing an
	// unrelated number.
	CandidateExpiryDays int `toml:"candidate_expiry_days"`
}

// DaemonConfig controls the mom background daemon.
type DaemonConfig struct {
	// Autostart controls whether the daemon is started automatically.
	Autostart bool `toml:"autostart"`
	// GCIntervalHours is how often the daemon runs an internal/gc sweep on
	// its own, in hours. 0 disables periodic gc entirely; the manual
	// `mom gc` CLI command still works regardless of this setting.
	GCIntervalHours int `toml:"gc_interval_hours"`
}

// PrivacyConfig controls privacy-related behavior.
type PrivacyConfig struct {
	// RedactSecrets controls whether secrets are redacted before storage.
	RedactSecrets bool `toml:"redact_secrets"`
}

// LearningConfig controls mom's learning behavior.
type LearningConfig struct {
	// AutoCandidates controls whether learning candidates are generated
	// automatically.
	AutoCandidates bool `toml:"auto_candidates"`
}

// LoggingConfig controls mom's optional structured logs (§32). Mom stays a
// diagnostic, not an observability platform: logging is off by default and
// only ever written under Paths.DataDir/logs when explicitly enabled.
type LoggingConfig struct {
	// Enabled controls whether structured logs are written at all.
	Enabled bool `toml:"enabled"`
}

// DefaultConfig returns mom's documented default configuration (see
// MOM_IMPLEMENTATION_PLAN_v2.md §41). It is used as the base that any
// config.toml on disk is overlaid onto.
//
// # Why MinimumScore is low
//
// The composite score is a product of six factors, so every factor that
// is not 1.0 multiplies the bar upward. Against the original 0.55, a
// plain project-scoped memory (scope 0.85, everything else neutral) had
// to reach a lexical relevance of 0.647, and a global-scope one 0.809 —
// which is why a global memory could not surface at all in practice.
//
// It is worth being precise about how much this value was actually
// responsible for, because it is easy to over-credit. Live usage showed a
// 67.4% zero-result rate, but measurement afterwards attributed most of
// that to three other things: the daemon not running at all, project keys
// stored un-normalized so scope matching hard-excluded them, and
// unweighted bm25 letting body prose drown out titles. On a ten-query
// sample against the real corpus with those fixed, the threshold change
// itself accounted for one additional query returning results. It is a
// real improvement and it removes a bar that a correct match could fail,
// but it was not the main cause.
//
// The threshold is also not what keeps weak memories out of the context
// block: MaxMemories is, by taking only the best few after ranking, and
// the composite still orders them. What a floor is for is refusing to
// surface something with essentially no relationship to the prompt.
// Genuine hard exclusions do not depend on this value at all — they
// produce a composite of exactly 0 via statusScore/ScopeScore, and
// RetrieveEligible drops those however MinimumScore is configured.
//
// MaxMemories and MaxTokens rise with it, since the cap is now doing the
// filtering: five entries of about two lines each still sits well inside
// a prompt budget, and Render enforces MaxTokens as a hard ceiling by
// dropping whole trailing entries.
func DefaultConfig() Config {
	return Config{
		Context: ContextConfig{
			TargetTokens: 200,
			MaxTokens:    800,
			MaxMemories:  5,
			MinimumScore: 0.25,
		},
		Retention: RetentionConfig{
			EventsDays:          30,
			FailedEventsDays:    90,
			CandidateExpiryDays: 30,
		},
		Daemon: DaemonConfig{
			Autostart:       true,
			GCIntervalHours: 24,
		},
		Privacy: PrivacyConfig{
			RedactSecrets: true,
		},
		Learning: LearningConfig{
			AutoCandidates: false,
		},
		Logging: LoggingConfig{
			Enabled: false,
		},
	}
}

// Load reads the TOML config file at path and overlays it onto
// DefaultConfig. A missing file is not an error: it yields pure defaults.
// Fields absent from the file keep their default values rather than
// being zeroed out. A malformed file returns a clear, wrapped error.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()

	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return &cfg, nil
	} else if err != nil {
		return nil, fmt.Errorf("stat config %s: %w", path, err)
	}

	if _, err := toml.DecodeFile(path, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}

	return &cfg, nil
}

// LoadDefault loads mom's global config from its standard location
// (Paths.ConfigPath), resolved via ResolvePaths.
func LoadDefault() (*Config, error) {
	paths, err := ResolvePaths()
	if err != nil {
		return nil, fmt.Errorf("resolve paths: %w", err)
	}
	return Load(paths.ConfigPath)
}
