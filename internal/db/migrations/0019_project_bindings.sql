-- A checkout keeps its chosen identity when its remote changes. Explicit
-- project merges retain redirects so old callers cannot recreate the split.
CREATE TABLE directory_projects (
    root_path TEXT PRIMARY KEY,
    project_key TEXT NOT NULL
);
CREATE INDEX directory_projects_key ON directory_projects(project_key);
CREATE TABLE project_aliases (
    alias_key TEXT PRIMARY KEY,
    project_key TEXT NOT NULL,
    CHECK (alias_key <> project_key)
);
CREATE INDEX project_aliases_target ON project_aliases(project_key);

INSERT OR IGNORE INTO directory_projects(root_path, project_key)
    SELECT current_root_path, 'local:' || id FROM local_projects;
INSERT OR IGNORE INTO directory_projects(root_path, project_key)
    SELECT canonical_path, 'localpath:' || id FROM path_projects;
