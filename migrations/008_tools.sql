BEGIN;

CREATE TABLE tool_jobs (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    actor text NOT NULL,
    node_id text NOT NULL REFERENCES nodes(id),
    environment_id text,
    revision bigint NOT NULL,
    kind text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash bytea NOT NULL,
    request_cipher bytea,
    result_cipher bytea,
    status text NOT NULL DEFAULT 'QUEUED' CHECK (status IN ('QUEUED','RUNNING','SUCCEEDED','FAILED')),
    error_code text,
    lease_token text,
    created_at timestamptz NOT NULL DEFAULT now(),
    deadline timestamptz NOT NULL DEFAULT (now()+interval '3 minutes'),
    finished_at timestamptz,
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id),
    FOREIGN KEY (tenant_id,project_id,environment_id) REFERENCES environments(tenant_id,project_id,id),
    UNIQUE (tenant_id,project_id,actor,idempotency_key)
);
CREATE INDEX tool_queue_idx ON tool_jobs(node_id,created_at) WHERE status='QUEUED';
CREATE INDEX tool_deadline_idx ON tool_jobs(deadline) WHERE finished_at IS NULL;
CREATE INDEX tool_finished_idx ON tool_jobs(finished_at) WHERE finished_at IS NOT NULL;
CREATE UNIQUE INDEX tool_environment_busy_idx ON tool_jobs(environment_id) WHERE status='RUNNING';

CREATE TABLE tool_backups (
    id text PRIMARY KEY CHECK (id ~ '^bak_[0-9a-f]{32}$'),
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    environment_id text NOT NULL,
    node_id text NOT NULL REFERENCES nodes(id),
    volume_path text NOT NULL,
    digest text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    size_bytes bigint NOT NULL CHECK (size_bytes BETWEEN 0 AND 1073741824),
    remote boolean NOT NULL,
    scheduled boolean NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    restored_at timestamptz,
    FOREIGN KEY (tenant_id,project_id,environment_id) REFERENCES environments(tenant_id,project_id,id)
);
CREATE INDEX tool_backups_env_idx ON tool_backups(environment_id,created_at DESC);

CREATE TABLE tool_schedules (
    environment_id text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    every_hours integer NOT NULL CHECK (every_hours BETWEEN 1 AND 720),
    remote boolean NOT NULL,
    next_run timestamptz NOT NULL,
    FOREIGN KEY (tenant_id,project_id,environment_id) REFERENCES environments(tenant_id,project_id,id)
);
CREATE INDEX tool_next_run_idx ON tool_schedules(next_run);

COMMIT;
