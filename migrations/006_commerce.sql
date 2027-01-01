BEGIN;

CREATE TABLE commerce_products (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    spec jsonb NOT NULL,
    archived boolean NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id),
    CHECK (spec->>'productId'=id)
);

CREATE TABLE commerce_customers (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    name text NOT NULL,
    enabled boolean NOT NULL,
    quota jsonb NOT NULL,
    archived boolean NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id)
);

CREATE TABLE commerce_orders (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    customer_id text NOT NULL,
    product_id text NOT NULL,
    product jsonb NOT NULL,
    environment_id text NOT NULL UNIQUE,
    resume_when_active boolean NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,customer_id) REFERENCES commerce_customers(tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,product_id) REFERENCES commerce_products(tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,environment_id) REFERENCES environments(tenant_id,project_id,id),
    CHECK (product->>'productId'=product_id)
);
CREATE INDEX commerce_customer_orders ON commerce_orders(tenant_id,project_id,customer_id,id);

CREATE TABLE commerce_renewals (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    order_id text NOT NULL,
    idempotency_key text NOT NULL,
    days integer NOT NULL CHECK (days BETWEEN 1 AND 3650),
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id,project_id,order_id,idempotency_key),
    FOREIGN KEY (tenant_id,project_id,order_id) REFERENCES commerce_orders(tenant_id,project_id,id)
);

CREATE TABLE commerce_access (
    digest bytea PRIMARY KEY CHECK (octet_length(digest)=32),
    ticket boolean NOT NULL,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    customer_id text NOT NULL,
    expires_at timestamptz NOT NULL,
    FOREIGN KEY (tenant_id,project_id,customer_id) REFERENCES commerce_customers(tenant_id,project_id,id)
);
CREATE INDEX commerce_access_expiry ON commerce_access(expires_at);
CREATE INDEX commerce_access_customer ON commerce_access(tenant_id,project_id,customer_id);

-- One live policy for the HTTP guard, portal and lifecycle worker. Product
-- changes never alter the contract of an already provisioned environment.
CREATE VIEW commerce_status AS
SELECT co.*, e.name, e.node_id, e.phase, e.desired_state, e.endpoints, e.created_at, e.expires_at,
       e.expires_at+(co.product->>'graceDays')::integer*interval '1 day' AS purge_at,
       COALESCE(t.rx_bytes,0) AS rx_bytes, COALESCE(t.tx_bytes,0) AS tx_bytes,
       CASE WHEN e.desired_state='DELETED' THEN 'CLOSED'
            WHEN e.expires_at<=now() THEN 'EXPIRED'
            WHEN NOT c.enabled OR p.status<>'ACTIVE' OR a.status<>'ACTIVE' THEN 'DISABLED'
            WHEN (co.product->>'trafficGiB')::bigint>0 AND
                 t.rx_bytes::numeric+t.tx_bytes >= (co.product->>'trafficGiB')::numeric*1073741824
                 THEN 'TRAFFIC'
            ELSE '' END AS suspension
FROM commerce_orders co
JOIN commerce_customers c ON (co.tenant_id,co.project_id,co.customer_id)=(c.tenant_id,c.project_id,c.id)
JOIN environments e ON e.id=co.environment_id
JOIN projects p ON (p.tenant_id,p.id)=(co.tenant_id,co.project_id)
JOIN tenants a ON a.id=co.tenant_id
LEFT JOIN environment_traffic t ON t.environment_id=e.id AND t.month=date_trunc('month',now() AT TIME ZONE 'UTC')::date;

COMMIT;
