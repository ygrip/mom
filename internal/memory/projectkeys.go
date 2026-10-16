// projectkeys.go gives the Store the one thing the pure key rules in
// internal/project cannot have: knowledge of which project keys actually
// exist. Resolving a typed "project-alpha" or "sample-org/project-beta" to
// the single full key it can only mean needs that evidence, and so does
// noticing that it could mean two.
package memory

import (
	"context"
	"fmt"

	"mom/internal/project"
)

// KnownProjectKeys returns every project key mom holds evidence for, in
// ascending order: the project_id of any stored memory plus every project
// the registry has seen (a project can be registered, and have a workstream
// or session, before anyone has recorded a memory in it). local: and
// localpath: keys are included; they only ever match themselves.
func (s *Store) KnownProjectKeys(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT project_id FROM memories WHERE project_id IS NOT NULL AND project_id != ''
		UNION
		SELECT project_key FROM projects WHERE project_key != ''
		UNION
		SELECT alias_key FROM project_aliases
		UNION
		SELECT project_key FROM project_aliases
		UNION
		SELECT project_key FROM directory_projects
		ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("memory: known project keys: %w", err)
	}
	defer rows.Close()

	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("memory: known project keys: scan: %w", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: known project keys: read rows: %w", err)
	}
	return keys, nil
}

// ResolveProject resolves a caller-typed project value -- a full key, a
// remote URL, owner/repo, or a bare repo name -- onto the one project key it
// names (project.ResolveKnown), using the keys the database knows.
//
// When the value fits several known projects, ambiguous lists them and
// resolved is only the normalized typed value: the caller must refuse or
// ask rather than pick one, since sending a read or a write to the wrong
// project is the failure project isolation exists to prevent. A value that
// fits none comes back normalized and otherwise as typed; whether that is an
// error is the caller's call (a read reports "no matches" and suggests
// near-misses; a write to a brand-new project is legitimate).
func (s *Store) ResolveProject(ctx context.Context, typed string) (resolved string, ambiguous []string, err error) {
	known, err := s.KnownProjectKeys(ctx)
	if err != nil {
		return "", nil, err
	}
	typed, err = project.ResolveAlias(ctx, s.db, typed)
	if err != nil {
		return "", nil, err
	}
	resolved, ambiguous = project.ResolveKnown(typed, known)
	if len(ambiguous) == 0 {
		resolved, err = project.ResolveAlias(ctx, s.db, resolved)
		return resolved, nil, err
	}
	// Old names can share a suffix after an explicit merge. They are not
	// ambiguous if every name now redirects to the same selected project.
	seen := make(map[string]bool)
	var targets []string
	for _, key := range ambiguous {
		target, aliasErr := project.ResolveAlias(ctx, s.db, key)
		if aliasErr != nil {
			return "", nil, aliasErr
		}
		if !seen[target] {
			seen[target] = true
			targets = append(targets, target)
		}
	}
	if len(targets) == 1 {
		return targets[0], nil, nil
	}
	return resolved, targets, nil
}

// resolveHostlessProject completes m.ProjectID in place when it was written
// without a host ("sample-org/project-beta") and exactly one known
// project key can be what it means. Anything else -- a key that has a host,
// none or several candidates -- is left exactly as validated: a memory
// recorded for a project mom has never seen is legitimate, and picking among
// several would be a guess. Explicit merge aliases also apply to full keys,
// so a caller holding an old key cannot recreate a retired project.
func (s *Store) resolveHostlessProject(ctx context.Context, m *Memory) error {
	if !m.ProjectID.Valid {
		return nil
	}
	if project.IsHostless(m.ProjectID.String) {
		resolved, ambiguous, err := s.ResolveProject(ctx, m.ProjectID.String)
		if err != nil {
			return err
		}
		if len(ambiguous) == 0 {
			m.ProjectID.String = project.ResolveHostless(resolved, nil)
		}
	}
	key, err := project.ResolveAlias(ctx, s.db, m.ProjectID.String)
	if err != nil {
		return err
	}
	m.ProjectID.String = key
	return nil
}
