BEGIN;

-- A single bounded counter per customer, shared across control-plane replicas.
CREATE TABLE commerce_portal_limits (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    customer_id text NOT NULL,
    minute_start timestamptz NOT NULL,
    request_count integer NOT NULL CHECK (request_count > 0),
    PRIMARY KEY (tenant_id,project_id,customer_id),
    FOREIGN KEY (tenant_id,project_id,customer_id)
        REFERENCES commerce_customers(tenant_id,project_id,id) ON DELETE CASCADE
);

COMMIT;
