BEGIN;

CREATE TABLE commerce_partners (
    tenant_id text NOT NULL UNIQUE,
    project_id text PRIMARY KEY,
    client_id text UNIQUE REFERENCES api_clients(id) ON DELETE SET NULL,
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id)
);

ALTER TABLE commerce_orders
    ADD COLUMN frozen boolean NOT NULL DEFAULT false,
    ADD COLUMN pending_product jsonb,
    ADD COLUMN pending_revision bigint,
    ADD CONSTRAINT pending_contract CHECK ((pending_product IS NULL)=(pending_revision IS NULL));

-- An adjustment is a business receipt. Replaying it must never grant a second pack.
CREATE TABLE commerce_adjustments (
    environment_id text NOT NULL REFERENCES commerce_orders(environment_id),
    idempotency_key text NOT NULL,
    change jsonb NOT NULL,
    receipt jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(environment_id,idempotency_key)
);

CREATE TABLE commerce_allowances (
    environment_id text NOT NULL REFERENCES commerce_orders(environment_id),
    month date NOT NULL,
    extra_gib bigint NOT NULL DEFAULT 0 CHECK(extra_gib BETWEEN 0 AND 1000000000),
    reset_rx bigint NOT NULL DEFAULT 0,
    reset_tx bigint NOT NULL DEFAULT 0,
    PRIMARY KEY(environment_id,month)
);

CREATE TABLE commerce_notices (
    environment_id text NOT NULL REFERENCES commerce_orders(environment_id),
    code text NOT NULL,
    period timestamptz NOT NULL,
    PRIMARY KEY(environment_id,code,period)
);

CREATE TABLE environment_hourly_usage (
    environment_id text NOT NULL REFERENCES environments(id),
    hour_start timestamptz NOT NULL,
    samples int NOT NULL,
    cpu_sum double precision NOT NULL,
    memory_sum numeric NOT NULL,
    disk_sum numeric NOT NULL,
    disk_samples int NOT NULL,
    rx_bytes bigint NOT NULL,
    tx_bytes bigint NOT NULL,
    PRIMARY KEY(environment_id,hour_start)
);

CREATE OR REPLACE VIEW commerce_status AS
SELECT co.tenant_id,co.project_id,co.id,co.customer_id,co.product_id,co.product,co.environment_id,co.resume_when_active,
       e.name,e.node_id,e.phase,e.desired_state,e.endpoints,e.created_at,e.expires_at,
       e.expires_at+(co.product->>'graceDays')::integer*interval '1 day' AS purge_at,
       m.rx AS rx_bytes,m.tx AS tx_bytes,
       CASE WHEN e.desired_state='DELETED' THEN 'CLOSED'
            WHEN e.expires_at<=now() THEN 'EXPIRED'
            WHEN NOT c.enabled OR p.status<>'ACTIVE' OR a.status<>'ACTIVE' THEN 'DISABLED'
            WHEN co.frozen THEN 'FROZEN'
            WHEN m.limit_gib>0 AND m.rx::numeric+m.tx>=m.limit_gib*1073741824 THEN 'TRAFFIC'
            ELSE '' END AS suspension,
       co.frozen,co.pending_product,co.pending_revision,COALESCE(b.extra_gib,0) AS extra_gib,
       m.limit_gib,e.revision
FROM commerce_orders co
JOIN commerce_customers c ON (co.tenant_id,co.project_id,co.customer_id)=(c.tenant_id,c.project_id,c.id)
JOIN environments e ON e.id=co.environment_id
JOIN projects p ON (p.tenant_id,p.id)=(co.tenant_id,co.project_id)
JOIN tenants a ON a.id=co.tenant_id
LEFT JOIN environment_traffic t ON t.environment_id=e.id AND t.month=date_trunc('month',now() AT TIME ZONE 'UTC')::date
LEFT JOIN commerce_allowances b ON b.environment_id=e.id AND b.month=date_trunc('month',now() AT TIME ZONE 'UTC')::date
CROSS JOIN LATERAL (
    SELECT greatest(0,COALESCE(t.rx_bytes,0)-COALESCE(b.reset_rx,0)) AS rx,
           greatest(0,COALESCE(t.tx_bytes,0)-COALESCE(b.reset_tx,0)) AS tx,
           CASE WHEN (co.product->>'trafficGiB')::bigint>0
                THEN (co.product->>'trafficGiB')::bigint+COALESCE(b.extra_gib,0) ELSE 0 END AS limit_gib
) m;

-- Publish the new contract only after the exact resize operation succeeds.
-- A failed operation keeps the old contract and can be retried.
CREATE FUNCTION commerce_confirm_resize() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    UPDATE commerce_orders SET product=pending_product, product_id=pending_product->>'productId',
        pending_revision=NULL,pending_product=NULL
    WHERE environment_id=NEW.environment_id AND pending_revision=NEW.target_revision;
    RETURN NEW;
END;
$$;
CREATE TRIGGER commerce_resize_success AFTER UPDATE OF status ON operations
    FOR EACH ROW WHEN (NEW.operation_type='UPDATE_ENVIRONMENT' AND NEW.status='SUCCEEDED')
    EXECUTE FUNCTION commerce_confirm_resize();

COMMIT;
