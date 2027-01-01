BEGIN;

-- A registration is not an authorization. Only the configured local ID and
-- explicitly enrolled agents may receive workloads.
CREATE TABLE fleet_nodes (
    id text PRIMARY KEY,
    token_hash bytea UNIQUE,
    region text NOT NULL DEFAULT '',
    node_group text NOT NULL DEFAULT '',
    line text NOT NULL DEFAULT '',
    cpu_percent integer NOT NULL DEFAULT 100 CHECK (cpu_percent BETWEEN 100 AND 400),
    memory_percent integer NOT NULL DEFAULT 100 CHECK (memory_percent BETWEEN 100 AND 200),
    port_start integer NOT NULL DEFAULT 0,
    port_end integer NOT NULL DEFAULT 0,
    maintenance boolean NOT NULL DEFAULT false,
    enabled boolean NOT NULL DEFAULT true,
    auto_repair boolean NOT NULL DEFAULT true,
    CHECK ((port_start=0 AND port_end=0) OR (port_start BETWEEN 1024 AND 65535 AND port_end BETWEEN port_start AND 65535)),
    CHECK (token_hash IS NULL OR octet_length(token_hash)=32)
);

ALTER TABLE nodes ADD COLUMN physical_cpu_milli bigint, ADD COLUMN physical_memory_mib bigint;
UPDATE nodes SET physical_cpu_milli=allocatable_cpu_milli,physical_memory_mib=allocatable_memory_mib;

CREATE TABLE fleet_port_leases (
    node_id text NOT NULL REFERENCES nodes(id),
    host_port integer NOT NULL CHECK (host_port BETWEEN 1024 AND 65535),
    environment_id text NOT NULL REFERENCES environments(id),
    port_name text NOT NULL,
    pending_release boolean NOT NULL DEFAULT false,
    PRIMARY KEY (node_id, host_port)
);
CREATE UNIQUE INDEX fleet_active_port_idx ON fleet_port_leases(environment_id,port_name) WHERE NOT pending_release;
CREATE INDEX fleet_ports_env_idx ON fleet_port_leases(environment_id);

CREATE FUNCTION fleet_release_old_ports() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.observed_revision=NEW.revision AND NEW.observed_revision>OLD.observed_revision THEN
        DELETE FROM fleet_port_leases WHERE environment_id=NEW.id AND pending_release;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER fleet_confirm_ports AFTER UPDATE OF observed_revision ON environments
    FOR EACH ROW EXECUTE FUNCTION fleet_release_old_ports();

CREATE TABLE fleet_alerts (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    node_id text NOT NULL REFERENCES nodes(id),
    environment_id text REFERENCES environments(id),
    code text NOT NULL,
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX fleet_alerts_time_idx ON fleet_alerts(occurred_at DESC);
CREATE INDEX fleet_alerts_environment_idx ON fleet_alerts(environment_id,occurred_at DESC);

CREATE FUNCTION fleet_offline_alert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status='UNREACHABLE' AND OLD.status<>'UNREACHABLE' THEN
        INSERT INTO fleet_alerts(node_id,code) VALUES(NEW.id,'NODE_OFFLINE');
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER fleet_node_offline AFTER UPDATE OF status ON nodes
    FOR EACH ROW EXECUTE FUNCTION fleet_offline_alert();

CREATE TABLE fleet_samples (
    environment_id text NOT NULL REFERENCES environments(id),
    collected_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    container_id text NOT NULL,
    state text NOT NULL,
    cpu_percent double precision NOT NULL,
    memory_bytes bigint NOT NULL,
    disk_bytes bigint,
    rx_bytes bigint NOT NULL,
    tx_bytes bigint NOT NULL,
    rx_bps bigint NOT NULL,
    tx_bps bigint NOT NULL,
    PRIMARY KEY (environment_id,collected_at)
);
CREATE INDEX fleet_samples_time_idx ON fleet_samples(collected_at);

CREATE TABLE environment_traffic (
    environment_id text NOT NULL REFERENCES environments(id),
    month date NOT NULL,
    rx_bytes bigint NOT NULL DEFAULT 0,
    tx_bytes bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (environment_id,month)
);

COMMIT;
