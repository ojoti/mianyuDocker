BEGIN;

ALTER TABLE tool_backups DROP CONSTRAINT tool_backups_size_bytes_check;
ALTER TABLE tool_backups ADD CHECK (size_bytes BETWEEN 0 AND 68719476736);
ALTER TABLE tool_jobs ADD COLUMN archive_id text;
CREATE UNIQUE INDEX tool_archive_busy_idx ON tool_jobs(archive_id) WHERE finished_at IS NULL;
CREATE INDEX env_page_idx ON environments(tenant_id,project_id,created_at DESC,id DESC) WHERE deleted_at IS NULL;

CREATE TABLE console_logins (
    digest bytea PRIMARY KEY,
    purpose text NOT NULL CHECK (purpose IN ('session','otp','failure')),
    expires_at timestamptz NOT NULL
);
CREATE INDEX console_login_expiry_idx ON console_logins(expires_at);

CREATE TABLE project_brand (
    project_id text PRIMARY KEY REFERENCES projects(id),
    accent text NOT NULL,
    logo bytea NOT NULL
);

CREATE TABLE ingress_routes (
    hostname text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    environment_id text NOT NULL,
    port_name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id,project_id,environment_id) REFERENCES environments(tenant_id,project_id,id)
);
CREATE INDEX ingress_project_idx ON ingress_routes(tenant_id,project_id);

CREATE TABLE terminal_frames (
    job_id text NOT NULL REFERENCES tool_jobs(id) ON DELETE CASCADE,
    from_node boolean NOT NULL,
    seq bigint NOT NULL,
    frame bytea NOT NULL,
    PRIMARY KEY(job_id,from_node,seq)
);

ALTER TABLE tool_jobs ADD COLUMN browser_seen timestamptz;
ALTER TABLE tool_jobs ADD COLUMN browser_session bytea;
ALTER TABLE tool_jobs ADD COLUMN terminal_closed boolean NOT NULL DEFAULT false;
ALTER TABLE tool_jobs ADD COLUMN node_seq bigint NOT NULL DEFAULT 0;
ALTER TABLE tool_jobs ADD COLUMN browser_seq bigint NOT NULL DEFAULT 0;

COMMIT;
