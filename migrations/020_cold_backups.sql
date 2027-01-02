BEGIN;

-- Bind a backup to one uninterrupted stop, from lease through migration.
ALTER TABLE tool_jobs ADD COLUMN backup_stopped_at timestamptz;
ALTER TABLE tool_backups ADD COLUMN source_stopped_at timestamptz;

-- Older control planes inferred cold solely from phase at report time.
UPDATE tool_backups SET cold=false WHERE cold;
ALTER TABLE tool_backups ADD CONSTRAINT backup_cold_evidence
    CHECK (cold=(source_stopped_at IS NOT NULL));

CREATE VIEW current_cold_backups AS
SELECT b.id FROM tool_backups b JOIN environments e ON e.id=b.environment_id
WHERE b.cold AND b.source_stopped_at=e.stopped_at AND b.node_id=e.node_id
    AND e.phase='STOPPED' AND e.desired_state='STOPPED' AND e.observed_revision=e.revision;

COMMIT;
