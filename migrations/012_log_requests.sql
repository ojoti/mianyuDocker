BEGIN;

-- Transient mailboxes only. A server restart can safely drop outstanding reads.
CREATE UNLOGGED TABLE log_requests (
    id text PRIMARY KEY,
    node_id text NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    environment_id text NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
    token_digest bytea NOT NULL CHECK (octet_length(token_digest)=32),
    payload bytea NOT NULL,
    reply bytea,
    leased boolean NOT NULL DEFAULT false,
    deadline timestamptz NOT NULL DEFAULT clock_timestamp()+interval '12 seconds'
);
CREATE INDEX log_requests_lease_idx ON log_requests(node_id,deadline) WHERE NOT leased;

COMMIT;
