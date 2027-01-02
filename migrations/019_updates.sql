BEGIN;

-- Only the opt-in host worker announces availability, consumes requests and
-- publishes rollback candidates. This never stores executable commands.
CREATE TABLE IF NOT EXISTS platform_update (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    heartbeat timestamptz,
    requested_at timestamptz,
    request_id text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'IDLE'
        CHECK (status IN ('IDLE','QUEUED','RUNNING','SUCCEEDED','FAILED')),
    action text NOT NULL DEFAULT '' CHECK (action IN ('','upgrade','rollback')),
    target text NOT NULL DEFAULT '',
    snapshot text NOT NULL DEFAULT ''
);
INSERT INTO platform_update (singleton) VALUES (true) ON CONFLICT DO NOTHING;

COMMIT;
