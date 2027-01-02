BEGIN;

CREATE TABLE environment_copies (
    target_id text PRIMARY KEY REFERENCES environments(id),
    source_id text NOT NULL REFERENCES environments(id),
    backup_id text,
    migrate boolean NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    succeeded boolean,
    CHECK (target_id<>source_id)
);
CREATE UNIQUE INDEX environment_move_idx ON environment_copies(source_id) WHERE migrate AND finished_at IS NULL;
CREATE INDEX active_copy_archive ON environment_copies(backup_id) WHERE finished_at IS NULL;
ALTER TABLE tool_backups ADD COLUMN cold boolean NOT NULL DEFAULT false;
ALTER TABLE outbox_events ADD COLUMN replay_base integer NOT NULL DEFAULT 0;
COMMIT;
