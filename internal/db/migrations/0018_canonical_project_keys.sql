-- 0018_canonical_project_keys.sql: rewrite every stored project key to the
-- canonical form internal/project produces today, and merge the duplicates
-- that two spellings of one project left behind.
--
-- Retrieval isolates projects by key equality, so one repository known under
-- two keys is two projects: its memories, workstreams and sessions split
-- between them, and a lookup under one spelling misses everything filed under
-- the other. The real database held:
--
--   github.com-personal/ygrip/punakawan     vs  github.com/ygrip/punakawan
--   github.com-personal/ygrip/pi-companion  vs  github.com/ygrip/pi-companion
--   sample-org/project-beta              vs  github.com/sample-org/project-beta
--   punakawan, project-beta, jendral  (bare names, workstreams only)
--
-- Two rules, applied in this order, mirror internal/project exactly so a key
-- rewritten here is the key detection and the write path produce from now on:
--
--   1. SSH host alias (project.FoldSSHAlias). A first segment of the form
--      "<host>-<label>" on github.com, gitlab.com or bitbucket.org is the
--      same host reached through an ssh Host alias (git@github.com-personal:
--      owner/repo.git): the alias is dropped. Aliases of other hosts need the
--      user's ~/.ssh/config to resolve and so cannot be rewritten here; they
--      are left alone, as they were.
--
--   2. Host-less key (project.ResolveHostless). A key whose first segment has
--      no "." and no ":" -- "owner/repo", or a bare "repo" -- is completed
--      only when that is unambiguous:
--        * exactly one key that has a host ends in "/" || key: that key, on
--          whatever host it lives (the same unambiguous-suffix rule 0016
--          applied to bare memory keys, extended to every table);
--        * several do (a bare "punakawan" two owners share): left alone, since
--          picking one would merge two real projects;
--        * none does and the key is exactly "owner/repo": github.com/owner/repo,
--          the host nothing known contradicts;
--        * none does and it is anything else (a bare name, a longer path):
--          left alone -- there is no owner or host to complete it with.
--
-- Tables rewritten: memories.project_id, projects (id and project_key),
-- workstreams, sessions and events project_id, project_config.project_key.
-- local_projects and path_projects are not: they hold a fingerprint or a
-- filesystem path, never a remote-derived key, and the keys derived from them
-- ("local:<id>", "localpath:<id>") contain a ":" and are never rewritten.
--
-- What merging means:
--   * projects: the canonical row absorbs its aliases -- earliest first_seen_at,
--     latest last_seen_at, its own organization and remote_url where it has
--     them, otherwise the most recently seen alias's -- and the alias rows go.
--     When no canonical row exists, one is created from the aliases.
--   * workstreams: moved as-is. If merging leaves two active workstreams on
--     one project and branch, the older is marked abandoned (never deleted),
--     so the handoff for that branch has one live answer.
--   * project_config: an override already on the canonical key wins; an alias
--     override is moved only if the canonical key has no value for that
--     setting, and is otherwise dropped.
--   * memories, sessions, events: only the key changes. updated_at is left
--     alone on purpose: it drives the recency factor in ranking and
--     mom_knows' newest-first order, and a corrected row is not a changed one.
--
-- The temporary tables are dropped at the end. That DROP also makes the
-- migration runner take its pre-migration backup (destructivePattern in
-- migrate.go), which is what a migration that rewrites keys and deletes merged
-- rows should have anyway.

-- Every key currently stored anywhere.
CREATE TEMP TABLE _pk_seen (key TEXT PRIMARY KEY);
INSERT OR IGNORE INTO _pk_seen (key)
    SELECT project_id FROM memories WHERE project_id IS NOT NULL AND project_id <> ''
    UNION SELECT project_key FROM projects WHERE project_key <> ''
    UNION SELECT project_id FROM workstreams WHERE project_id <> ''
    UNION SELECT project_id FROM sessions WHERE project_id IS NOT NULL AND project_id <> ''
    UNION SELECT project_id FROM events WHERE project_id IS NOT NULL AND project_id <> ''
    UNION SELECT project_key FROM project_config WHERE project_key <> '';

-- Rule 1: fold SSH host aliases of the well-known hosts.
CREATE TEMP TABLE _pk_step (old TEXT PRIMARY KEY, new TEXT NOT NULL);
INSERT INTO _pk_step (old, new) SELECT key, key FROM _pk_seen;

UPDATE _pk_step
   SET new = 'github.com' || substr(old, instr(old, '/'))
 WHERE instr(old, '/') > 1
   AND substr(old, 1, instr(old, '/') - 1) LIKE 'github.com-_%';

UPDATE _pk_step
   SET new = 'gitlab.com' || substr(old, instr(old, '/'))
 WHERE instr(old, '/') > 1
   AND substr(old, 1, instr(old, '/') - 1) LIKE 'gitlab.com-_%';

UPDATE _pk_step
   SET new = 'bitbucket.org' || substr(old, instr(old, '/'))
 WHERE instr(old, '/') > 1
   AND substr(old, 1, instr(old, '/') - 1) LIKE 'bitbucket.org-_%';

-- Rule 2: complete host-less keys against the (folded) keys that have a host.
-- A key is host-less when its first segment contains neither "." nor ":".
CREATE TEMP TABLE _pk_full (key TEXT PRIMARY KEY);
INSERT OR IGNORE INTO _pk_full (key)
    SELECT new FROM _pk_step
     WHERE instr(CASE WHEN instr(new, '/') > 0 THEN substr(new, 1, instr(new, '/') - 1) ELSE new END, '.') > 0
        OR instr(CASE WHEN instr(new, '/') > 0 THEN substr(new, 1, instr(new, '/') - 1) ELSE new END, ':') > 0;

CREATE TEMP TABLE _pk_hostless (key TEXT PRIMARY KEY, target TEXT);
INSERT OR IGNORE INTO _pk_hostless (key, target)
    SELECT h.key,
           CASE
               WHEN (SELECT COUNT(*) FROM _pk_full f
                      WHERE substr(lower(f.key), -(length(h.key) + 1)) = '/' || lower(h.key)) = 1
               THEN (SELECT f.key FROM _pk_full f
                      WHERE substr(lower(f.key), -(length(h.key) + 1)) = '/' || lower(h.key))
               WHEN (SELECT COUNT(*) FROM _pk_full f
                      WHERE substr(lower(f.key), -(length(h.key) + 1)) = '/' || lower(h.key)) = 0
                AND length(h.key) - length(replace(h.key, '/', '')) = 1
               THEN 'github.com/' || lower(h.key)
           END
      FROM (SELECT DISTINCT new AS key FROM _pk_step
             WHERE new <> ''
               AND instr(CASE WHEN instr(new, '/') > 0 THEN substr(new, 1, instr(new, '/') - 1) ELSE new END, '.') = 0
               AND instr(CASE WHEN instr(new, '/') > 0 THEN substr(new, 1, instr(new, '/') - 1) ELSE new END, ':') = 0) h;

-- Every key that changes, and what it becomes. A canonical key is never itself
-- rewritten, so this is a single hop (no chains).
CREATE TEMP TABLE _pk_map (old TEXT PRIMARY KEY, new TEXT NOT NULL);
INSERT INTO _pk_map (old, new)
    SELECT s.old, COALESCE(h.target, s.new)
      FROM _pk_step s LEFT JOIN _pk_hostless h ON h.key = s.new
     WHERE COALESCE(h.target, s.new) <> s.old;

-- projects: fold the alias rows into their canonical row.
CREATE TEMP TABLE _pk_projects (
    new           TEXT PRIMARY KEY,
    first_seen_at TIMESTAMP NOT NULL,
    last_seen_at  TIMESTAMP NOT NULL,
    organization  TEXT,
    remote_url    TEXT
);
INSERT INTO _pk_projects (new, first_seen_at, last_seen_at, organization, remote_url)
    SELECT m.new, MIN(p.first_seen_at), MAX(p.last_seen_at),
           (SELECT p2.organization FROM _pk_map m2 JOIN projects p2 ON p2.project_key = m2.old
             WHERE m2.new = m.new AND p2.organization IS NOT NULL AND p2.organization <> ''
             ORDER BY p2.last_seen_at DESC LIMIT 1),
           (SELECT p2.remote_url FROM _pk_map m2 JOIN projects p2 ON p2.project_key = m2.old
             WHERE m2.new = m.new AND p2.remote_url IS NOT NULL AND p2.remote_url <> ''
             ORDER BY p2.last_seen_at DESC LIMIT 1)
      FROM _pk_map m JOIN projects p ON p.project_key = m.old
     GROUP BY m.new;

INSERT OR IGNORE INTO projects (id, project_key, organization, remote_url, first_seen_at, last_seen_at)
    SELECT new, new, organization, remote_url, first_seen_at, last_seen_at FROM _pk_projects;

UPDATE projects
   SET first_seen_at = MIN(first_seen_at, (SELECT a.first_seen_at FROM _pk_projects a WHERE a.new = projects.project_key)),
       last_seen_at  = MAX(last_seen_at,  (SELECT a.last_seen_at  FROM _pk_projects a WHERE a.new = projects.project_key)),
       organization  = COALESCE(NULLIF(organization, ''), (SELECT a.organization FROM _pk_projects a WHERE a.new = projects.project_key)),
       remote_url    = COALESCE(NULLIF(remote_url, ''),   (SELECT a.remote_url   FROM _pk_projects a WHERE a.new = projects.project_key))
 WHERE project_key IN (SELECT new FROM _pk_projects);

DELETE FROM projects WHERE project_key IN (SELECT old FROM _pk_map);

-- project_config: PRIMARY KEY (project_key, config_key). UPDATE OR IGNORE skips
-- a row whose destination already holds that setting, and the DELETE then
-- drops what was skipped, so the canonical key's value (or, between aliases,
-- the first one moved) is the one that survives.
UPDATE OR IGNORE project_config
   SET project_key = (SELECT new FROM _pk_map WHERE old = project_config.project_key)
 WHERE project_key IN (SELECT old FROM _pk_map);
DELETE FROM project_config WHERE project_key IN (SELECT old FROM _pk_map);

-- Everything else only changes its key.
UPDATE memories
   SET project_id = (SELECT new FROM _pk_map WHERE old = memories.project_id)
 WHERE project_id IN (SELECT old FROM _pk_map);

UPDATE workstreams
   SET project_id = (SELECT new FROM _pk_map WHERE old = workstreams.project_id)
 WHERE project_id IN (SELECT old FROM _pk_map);

UPDATE sessions
   SET project_id = (SELECT new FROM _pk_map WHERE old = sessions.project_id)
 WHERE project_id IN (SELECT old FROM _pk_map);

UPDATE events
   SET project_id = (SELECT new FROM _pk_map WHERE old = events.project_id)
 WHERE project_id IN (SELECT old FROM _pk_map);

-- Merging can leave two active workstreams on one project and branch; keep the
-- most recently updated one live.
UPDATE workstreams
   SET status = 'abandoned'
 WHERE status = 'active'
   AND project_id IN (SELECT new FROM _pk_map)
   AND EXISTS (
       SELECT 1 FROM workstreams newer
        WHERE newer.project_id = workstreams.project_id
          AND newer.branch IS workstreams.branch
          AND newer.status = 'active'
          AND (newer.updated_at > workstreams.updated_at
               OR (newer.updated_at = workstreams.updated_at AND newer.id > workstreams.id))
   );

DROP TABLE _pk_projects;
DROP TABLE _pk_map;
DROP TABLE _pk_hostless;
DROP TABLE _pk_full;
DROP TABLE _pk_step;
DROP TABLE _pk_seen;
