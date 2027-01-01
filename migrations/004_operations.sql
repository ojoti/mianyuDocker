BEGIN;

CREATE INDEX operations_project_history_idx
    ON operations (tenant_id, project_id, created_at DESC, id DESC);

COMMIT;
