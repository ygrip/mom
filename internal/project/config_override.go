// config_override.go implements per-project config overrides (bd task
// mom-6cz.6), backed by the `project_config` table from
// internal/db/migrations/0011_project_config.sql, per
// MOM_IMPLEMENTATION_PLAN_v2.md §41: "Project-specific configuration should
// remain in mom's central DB rather than project files" — never a file
// inside the project's own repository.
package project

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"mom/internal/config"
)

// ConfigOverrideStore provides per-project config override storage over a
// *sql.DB opened and migrated via internal/db (db.Open + db.Migrate).
type ConfigOverrideStore struct {
	db *sql.DB
}

// NewConfigOverrideStore wraps db in a ConfigOverrideStore. db is expected
// to already have the project_config schema applied (see internal/db.Migrate).
func NewConfigOverrideStore(db *sql.DB) *ConfigOverrideStore {
	return &ConfigOverrideStore{db: db}
}

// Set stores an override of key to value for projectKey (e.g.
// "context.max_memories" -> "2"), replacing any existing override of that
// key for that project. key/value are validated by attempting
// config.ApplyOverride against a zero-value Config before writing anything,
// so an unknown key or a value that fails to parse for its field's type is
// rejected with a clear error and no partial write occurs.
func (s *ConfigOverrideStore) Set(ctx context.Context, projectKey, key, value string) error {
	if projectKey == "" {
		return errors.New("project: set config override: empty project key")
	}
	if _, err := config.ApplyOverride(config.Config{}, key, value); err != nil {
		return fmt.Errorf("project: set config override: %w", err)
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO project_config (project_key, config_key, config_value, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(project_key, config_key) DO UPDATE SET
			config_value = excluded.config_value,
			updated_at = excluded.updated_at`,
		projectKey, key, value, time.Now().UTC(),
	)
	if err != nil {
		return fmt.Errorf("project: set config override %s=%q for %q: %w", key, value, projectKey, err)
	}
	return nil
}

// Unset removes any override of key for projectKey, so that project falls
// back to the global config for that key. Unsetting a key with no existing
// override is not an error — it is already in the desired (unset) state.
func (s *ConfigOverrideStore) Unset(ctx context.Context, projectKey, key string) error {
	if projectKey == "" {
		return errors.New("project: unset config override: empty project key")
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM project_config WHERE project_key = ? AND config_key = ?`,
		projectKey, key,
	)
	if err != nil {
		return fmt.Errorf("project: unset config override %s for %q: %w", key, projectKey, err)
	}
	return nil
}

// List returns every stored override for projectKey, keyed by config key.
// A project with no overrides returns an empty (non-nil) map.
func (s *ConfigOverrideStore) List(ctx context.Context, projectKey string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT config_key, config_value FROM project_config WHERE project_key = ?`,
		projectKey,
	)
	if err != nil {
		return nil, fmt.Errorf("project: list config overrides for %q: %w", projectKey, err)
	}
	defer rows.Close()

	overrides := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("project: list config overrides for %q: %w", projectKey, err)
		}
		overrides[k] = v
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("project: list config overrides for %q: %w", projectKey, err)
	}
	return overrides, nil
}

// Effective returns a copy of base with every stored override for
// projectKey applied on top of it (via config.ApplyOverride), so callers
// get the config that should actually govern retrieval/behavior for that
// project. A project with no overrides returns base unchanged. An empty
// projectKey is treated as "no project" and also returns base unchanged,
// since there is nothing to look up.
func (s *ConfigOverrideStore) Effective(ctx context.Context, projectKey string, base config.Config) (config.Config, error) {
	if projectKey == "" {
		return base, nil
	}

	overrides, err := s.List(ctx, projectKey)
	if err != nil {
		return config.Config{}, err
	}

	cfg := base
	for key, value := range overrides {
		cfg, err = config.ApplyOverride(cfg, key, value)
		if err != nil {
			return config.Config{}, fmt.Errorf("project: apply stored override %s=%q for %q: %w", key, value, projectKey, err)
		}
	}
	return cfg, nil
}
