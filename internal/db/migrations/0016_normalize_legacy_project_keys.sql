-- 0016_normalize_legacy_project_keys.sql: repair memories stored under a
-- bare project key (e.g. "punakawan") rather than the normalized
-- host/owner/repo key internal/project.ProjectKey produces.
--
-- Why this is a correctness fix and not cosmetics: retrieval matches a
-- memory's scope with internal/project.KeyMatches, which is
--
--     candidate == query || strings.HasSuffix(candidate, "/"+query)
--
-- called as KeyMatches(memory.project_id, request.project_id). The stored
-- value is the candidate and the request's full key is the query, so a
-- memory stored as "punakawan" against a request for
-- "github.com/acme/punakawan" matches neither branch. ScopeScore then
-- returns scoreNoMatch (0.0), which makes the whole composite 0 — a hard
-- exclusion. Such memories are invisible to automatic context and to
-- mom_search alike, no matter how well they match lexically, and nothing
-- surfaces that they are being skipped.
--
-- These rows predate write-time normalization (ValidateProjectID, now
-- enforced for every Create/Supersede in internal/memory/store.go), so no
-- new ones can appear; this repairs the ones already on disk.
--
-- Only unambiguous cases are touched: a bare key is rewritten only when
-- exactly one distinct normalized key in this database ends with
-- "/" || bare. A bare key with no normalized counterpart is left alone
-- (there is nothing to merge it onto, and inventing a host/owner would be
-- a guess), and so is one matching several (merging onto the wrong
-- project would be worse than leaving it unscoped-but-honest).
--
-- updated_at is deliberately not touched: these rows are being corrected,
-- not modified, and updated_at drives the recency factor in ranking as
-- well as mom_knows' newest-first ordering. Bumping it would misreport
-- every repaired memory as freshly changed.

UPDATE memories
   SET project_id = (
           SELECT m2.project_id
             FROM memories AS m2
            WHERE m2.project_id LIKE '%/' || memories.project_id
            LIMIT 1
       ),
       organization = (
           SELECT
               -- Organization is the second "/"-delimited segment of the
               -- key (internal/project.Organization). With the host
               -- stripped, that is everything up to the next "/".
               substr(
                   substr(m2.project_id, instr(m2.project_id, '/') + 1),
                   1,
                   instr(substr(m2.project_id, instr(m2.project_id, '/') + 1), '/') - 1
               )
             FROM memories AS m2
            WHERE m2.project_id LIKE '%/' || memories.project_id
            LIMIT 1
       )
 WHERE project_id IS NOT NULL
   AND project_id <> ''
   AND project_id NOT LIKE '%/%'
   AND project_id NOT LIKE 'local:%'
   AND (
        SELECT COUNT(DISTINCT m2.project_id)
          FROM memories AS m2
         WHERE m2.project_id LIKE '%/' || memories.project_id
       ) = 1;
