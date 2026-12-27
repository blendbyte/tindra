-- Provisioning tokens. Such a token belongs to no project and holds manage_projects,
-- so automation can create projects without a user session. The API limits it to the
-- provisioning routes. Existing tokens keep their project and gain no permission.
ALTER TABLE api_tokens ALTER COLUMN project_id DROP NOT NULL;
ALTER TABLE api_tokens ADD COLUMN perm_manage_projects BOOLEAN NOT NULL DEFAULT FALSE;

-- A token either works inside one project or provisions projects, never both. This
-- also rules out a token without a project that would read every project's data.
ALTER TABLE api_tokens ADD CONSTRAINT api_tokens_project_or_provisioning
    CHECK ((project_id IS NOT NULL AND NOT perm_manage_projects)
        OR (project_id IS NULL AND perm_manage_projects AND NOT writable));

-- The token behind an audited action. The name is copied because revoking a token
-- deletes its row, and the log must still say who acted.
ALTER TABLE audit_log ADD COLUMN actor_token_id UUID;
ALTER TABLE audit_log ADD COLUMN actor_token_name TEXT;
