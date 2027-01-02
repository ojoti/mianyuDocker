BEGIN;

ALTER TABLE tool_schedules ADD COLUMN keep_last integer NOT NULL DEFAULT 0 CHECK (keep_last BETWEEN 0 AND 99);
ALTER TABLE tool_backups ADD COLUMN verified_at timestamptz;
CREATE INDEX backup_job_history ON tool_jobs(tenant_id,project_id,created_at DESC)
    WHERE kind IN ('BACKUP','RESTORE','DROP_BACKUP','VERIFY_BACKUP');
CREATE INDEX backup_retention_idx ON tool_backups(environment_id,remote,created_at DESC,id DESC) WHERE scheduled;
CREATE INDEX env_expiry_page_idx ON environments(tenant_id,project_id,expires_at,id) WHERE deleted_at IS NULL;

COMMIT;
