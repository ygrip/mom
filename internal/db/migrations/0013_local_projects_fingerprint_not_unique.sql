-- 0013_local_projects_fingerprint_not_unique.sql: drop the UNIQUE
-- constraint on local_projects.git_fingerprint (bd task mom-1bw).
--
-- Two distinct remote-less repositories can legitimately produce the same
-- git_fingerprint (root commit hash) when their initial commits are
-- byte-for-byte identical — e.g. two repos created via `git init` +
-- `git commit --allow-empty -m "init"` with the same author/committer
-- identity within the same second. A root commit hash is a strong but not
-- infallible fingerprint: content-addressed hashing guarantees identical
-- content hashes identically, and an empty initial commit has very little
-- content to differ on.
--
-- With git_fingerprint no longer UNIQUE, internal/project.ResolveLocalProject
-- disambiguates same-fingerprint rows by checking whether a matched row's
-- previously recorded current_root_path is still a live, distinct git
-- repository with that same fingerprint: if so, the match is a genuine
-- collision between two coexisting repos (not a rename/move of one repo),
-- and a new row is minted instead of reusing the existing id.
--
-- SQLite has no direct "drop constraint" — the table is rebuilt without the
-- UNIQUE modifier, preserving all existing rows, then the old non-unique
-- index is recreated (a plain index, not a uniqueness constraint) so
-- fingerprint lookups stay fast.
CREATE TABLE local_projects_new (
    id                TEXT PRIMARY KEY NOT NULL,
    current_root_path TEXT NOT NULL,
    git_fingerprint   TEXT NOT NULL,
    created_at        TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO local_projects_new (id, current_root_path, git_fingerprint, created_at)
    SELECT id, current_root_path, git_fingerprint, created_at FROM local_projects;

DROP TABLE local_projects;
ALTER TABLE local_projects_new RENAME TO local_projects;

CREATE INDEX IF NOT EXISTS idx_local_projects_git_fingerprint
    ON local_projects (git_fingerprint);
