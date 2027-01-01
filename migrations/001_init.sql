BEGIN;

CREATE FUNCTION set_updated_at()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.updated_at := clock_timestamp();
    RETURN NEW;
END;
$$;

CREATE FUNCTION reject_audit_log_mutation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'audit_logs is append-only';
END;
$$;

CREATE TABLE tenants (
    id text PRIMARY KEY,
    name text NOT NULL,
    status text NOT NULL DEFAULT 'ACTIVE',
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT tenants_id_length CHECK (length(id) BETWEEN 1 AND 128),
    CONSTRAINT tenants_name_length CHECK (length(name) BETWEEN 1 AND 255),
    CONSTRAINT tenants_status_check CHECK (status IN ('ACTIVE', 'SUSPENDED', 'DELETED'))
);

CREATE TABLE projects (
    id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    name text NOT NULL,
    status text NOT NULL DEFAULT 'ACTIVE',
    quota_cpu_milli bigint NOT NULL,
    quota_memory_mib bigint NOT NULL,
    quota_ephemeral_disk_gib bigint NOT NULL,
    quota_environments integer NOT NULL,
    default_ttl_seconds integer NOT NULL DEFAULT 86400,
    default_stop_grace_period_seconds integer NOT NULL DEFAULT 20,
    labels jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT projects_tenant_id_id_key UNIQUE (tenant_id, id),
    CONSTRAINT projects_tenant_name_key UNIQUE (tenant_id, name),
    CONSTRAINT projects_id_length CHECK (length(id) BETWEEN 1 AND 128),
    CONSTRAINT projects_name_length CHECK (length(name) BETWEEN 1 AND 255),
    CONSTRAINT projects_status_check CHECK (status IN ('ACTIVE', 'SUSPENDED', 'DELETED')),
    CONSTRAINT projects_quota_check CHECK (
        quota_cpu_milli >= 0
        AND quota_memory_mib >= 0
        AND quota_ephemeral_disk_gib >= 0
        AND quota_environments >= 0
    ),
    CONSTRAINT projects_lifecycle_defaults_check CHECK (
        default_ttl_seconds BETWEEN 600 AND 2592000
        AND default_stop_grace_period_seconds BETWEEN 0 AND 300
    ),
    CONSTRAINT projects_labels_object_check CHECK (jsonb_typeof(labels) = 'object')
);

CREATE INDEX projects_tenant_status_idx ON projects (tenant_id, status, id);

CREATE TABLE nodes (
    id text PRIMARY KEY,
    hostname text NOT NULL UNIQUE,
    status text NOT NULL DEFAULT 'REGISTERING',
    architecture text NOT NULL,
    docker_version text,
    agent_version text,
    agent_cert_subject text UNIQUE,
    labels jsonb NOT NULL DEFAULT '{}'::jsonb,
    capabilities jsonb NOT NULL DEFAULT '{}'::jsonb,
    allocatable_cpu_milli bigint NOT NULL,
    allocatable_memory_mib bigint NOT NULL,
    allocatable_ephemeral_disk_gib bigint NOT NULL,
    allocatable_environments integer NOT NULL,
    reserved_cpu_milli bigint NOT NULL DEFAULT 0,
    reserved_memory_mib bigint NOT NULL DEFAULT 0,
    reserved_ephemeral_disk_gib bigint NOT NULL DEFAULT 0,
    reserved_environments integer NOT NULL DEFAULT 0,
    last_heartbeat_at timestamptz,
    version bigint NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT nodes_id_length CHECK (length(id) BETWEEN 1 AND 128),
    CONSTRAINT nodes_hostname_length CHECK (length(hostname) BETWEEN 1 AND 255),
    CONSTRAINT nodes_status_check CHECK (
        status IN ('REGISTERING', 'READY', 'DRAINING', 'UNREACHABLE', 'DISABLED')
    ),
    CONSTRAINT nodes_capacity_nonnegative_check CHECK (
        allocatable_cpu_milli >= 0
        AND allocatable_memory_mib >= 0
        AND allocatable_ephemeral_disk_gib >= 0
        AND allocatable_environments >= 0
        AND reserved_cpu_milli >= 0
        AND reserved_memory_mib >= 0
        AND reserved_ephemeral_disk_gib >= 0
        AND reserved_environments >= 0
    ),
    CONSTRAINT nodes_reserved_capacity_check CHECK (
        reserved_cpu_milli <= allocatable_cpu_milli
        AND reserved_memory_mib <= allocatable_memory_mib
        AND reserved_ephemeral_disk_gib <= allocatable_ephemeral_disk_gib
        AND reserved_environments <= allocatable_environments
    ),
    CONSTRAINT nodes_version_check CHECK (version >= 1),
    CONSTRAINT nodes_labels_object_check CHECK (jsonb_typeof(labels) = 'object'),
    CONSTRAINT nodes_capabilities_object_check CHECK (jsonb_typeof(capabilities) = 'object')
);

CREATE INDEX nodes_schedulable_idx
    ON nodes (status, last_heartbeat_at DESC, id)
    WHERE status = 'READY';
CREATE INDEX nodes_labels_gin_idx ON nodes USING gin (labels jsonb_path_ops);

CREATE TABLE environment_templates (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    version integer NOT NULL,
    name text NOT NULL,
    description text,
    status text NOT NULL DEFAULT 'ACTIVE',
    image_ref text NOT NULL,
    image_digest text,
    pull_policy text NOT NULL DEFAULT 'IF_NOT_PRESENT',
    command jsonb NOT NULL DEFAULT '[]'::jsonb,
    environment jsonb NOT NULL DEFAULT '{}'::jsonb,
    ports jsonb NOT NULL DEFAULT '[]'::jsonb,
    parameter_schema jsonb NOT NULL DEFAULT '{}'::jsonb,
    security_policy jsonb NOT NULL DEFAULT '{}'::jsonb,
    health_check jsonb,
    min_cpu_milli integer NOT NULL DEFAULT 100,
    max_cpu_milli integer NOT NULL DEFAULT 8000,
    default_cpu_milli integer NOT NULL DEFAULT 500,
    min_memory_mib integer NOT NULL DEFAULT 128,
    max_memory_mib integer NOT NULL DEFAULT 32768,
    default_memory_mib integer NOT NULL DEFAULT 512,
    min_ephemeral_disk_gib integer NOT NULL DEFAULT 1,
    max_ephemeral_disk_gib integer NOT NULL DEFAULT 200,
    default_ephemeral_disk_gib integer NOT NULL DEFAULT 5,
    default_pids_limit integer NOT NULL DEFAULT 256,
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, id, version),
    FOREIGN KEY (tenant_id, project_id)
        REFERENCES projects (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT environment_templates_id_length CHECK (length(id) BETWEEN 1 AND 128),
    CONSTRAINT environment_templates_version_check CHECK (version >= 1),
    CONSTRAINT environment_templates_name_length CHECK (length(name) BETWEEN 1 AND 255),
    CONSTRAINT environment_templates_status_check CHECK (status IN ('ACTIVE', 'DEPRECATED', 'DISABLED')),
    CONSTRAINT environment_templates_pull_policy_check CHECK (
        pull_policy IN ('ALWAYS', 'IF_NOT_PRESENT')
    ),
    CONSTRAINT environment_templates_digest_check CHECK (
        image_digest IS NULL OR image_digest ~ '^sha256:[0-9a-f]{64}$'
    ),
    CONSTRAINT environment_templates_resources_check CHECK (
        min_cpu_milli > 0
        AND min_cpu_milli <= default_cpu_milli
        AND default_cpu_milli <= max_cpu_milli
        AND min_memory_mib > 0
        AND min_memory_mib <= default_memory_mib
        AND default_memory_mib <= max_memory_mib
        AND min_ephemeral_disk_gib > 0
        AND min_ephemeral_disk_gib <= default_ephemeral_disk_gib
        AND default_ephemeral_disk_gib <= max_ephemeral_disk_gib
        AND default_pids_limit > 0
    ),
    CONSTRAINT environment_templates_command_array_check CHECK (jsonb_typeof(command) = 'array'),
    CONSTRAINT environment_templates_environment_object_check CHECK (jsonb_typeof(environment) = 'object'),
    CONSTRAINT environment_templates_ports_array_check CHECK (jsonb_typeof(ports) = 'array'),
    CONSTRAINT environment_templates_parameter_schema_object_check CHECK (jsonb_typeof(parameter_schema) = 'object'),
    CONSTRAINT environment_templates_security_policy_object_check CHECK (jsonb_typeof(security_policy) = 'object'),
    CONSTRAINT environment_templates_health_check_object_check CHECK (
        health_check IS NULL OR jsonb_typeof(health_check) = 'object'
    )
);

CREATE INDEX environment_templates_project_active_idx
    ON environment_templates (tenant_id, project_id, id, version DESC)
    WHERE status = 'ACTIVE';

CREATE TABLE environments (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    client_reference_id text,
    name text NOT NULL,
    description text,
    template_id text,
    template_version integer,
    desired_state text NOT NULL DEFAULT 'RUNNING',
    phase text NOT NULL DEFAULT 'PENDING',
    revision bigint NOT NULL DEFAULT 1,
    observed_revision bigint NOT NULL DEFAULT 0,
    resource_version bigint NOT NULL DEFAULT 1,
    node_id text REFERENCES nodes (id) ON DELETE RESTRICT,
    cpu_milli integer NOT NULL,
    memory_mib integer NOT NULL,
    ephemeral_disk_gib integer NOT NULL,
    pids_limit integer NOT NULL,
    stop_grace_period_seconds integer NOT NULL DEFAULT 20,
    expires_at timestamptz NOT NULL,
    labels jsonb NOT NULL DEFAULT '{}'::jsonb,
    endpoints jsonb NOT NULL DEFAULT '[]'::jsonb,
    status_reason text,
    status_message text,
    started_at timestamptz,
    stopped_at timestamptz,
    deleted_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT environments_tenant_project_id_key UNIQUE (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id)
        REFERENCES projects (tenant_id, id) ON DELETE RESTRICT,
    FOREIGN KEY (tenant_id, project_id, template_id, template_version)
        REFERENCES environment_templates (tenant_id, project_id, id, version) ON DELETE RESTRICT,
    CONSTRAINT environments_id_length CHECK (length(id) BETWEEN 1 AND 128),
    CONSTRAINT environments_client_reference_length CHECK (
        client_reference_id IS NULL OR length(client_reference_id) BETWEEN 1 AND 255
    ),
    CONSTRAINT environments_name_length CHECK (length(name) BETWEEN 1 AND 63),
    CONSTRAINT environments_template_pair_check CHECK (
        (template_id IS NULL AND template_version IS NULL)
        OR (template_id IS NOT NULL AND template_version IS NOT NULL)
    ),
    CONSTRAINT environments_desired_state_check CHECK (
        desired_state IN ('RUNNING', 'STOPPED', 'DELETED')
    ),
    CONSTRAINT environments_phase_check CHECK (
        phase IN (
            'PENDING', 'SCHEDULING', 'PULLING_IMAGE', 'PROVISIONING',
            'RUNNING', 'STOPPING', 'STOPPED', 'UPDATING', 'EXPIRING',
            'FAILED', 'DELETING', 'DELETED'
        )
    ),
    CONSTRAINT environments_revision_check CHECK (
        revision >= 1 AND observed_revision BETWEEN 0 AND revision AND resource_version >= 1
    ),
    CONSTRAINT environments_resources_check CHECK (
        cpu_milli > 0
        AND memory_mib > 0
        AND ephemeral_disk_gib > 0
        AND pids_limit > 0
    ),
    CONSTRAINT environments_stop_grace_check CHECK (stop_grace_period_seconds BETWEEN 0 AND 300),
    CONSTRAINT environments_expiry_check CHECK (expires_at > created_at),
    CONSTRAINT environments_labels_object_check CHECK (jsonb_typeof(labels) = 'object'),
    CONSTRAINT environments_endpoints_array_check CHECK (jsonb_typeof(endpoints) = 'array')
);

CREATE UNIQUE INDEX environments_project_name_live_key
    ON environments (tenant_id, project_id, name)
    WHERE deleted_at IS NULL;
CREATE INDEX environments_project_phase_idx
    ON environments (tenant_id, project_id, phase, created_at DESC, id);
CREATE INDEX environments_client_reference_idx
    ON environments (tenant_id, project_id, client_reference_id, created_at DESC)
    WHERE client_reference_id IS NOT NULL;
CREATE INDEX environments_node_active_idx
    ON environments (node_id, phase, id)
    WHERE node_id IS NOT NULL AND phase <> 'DELETED';
CREATE INDEX environments_expiry_idx
    ON environments (expires_at, id)
    WHERE phase NOT IN ('DELETING', 'DELETED');
CREATE INDEX environments_labels_gin_idx ON environments USING gin (labels jsonb_path_ops);

CREATE TABLE environment_specs (
    environment_id text NOT NULL,
    revision bigint NOT NULL,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    spec jsonb NOT NULL,
    spec_sha256 text NOT NULL,
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (environment_id, revision),
    FOREIGN KEY (tenant_id, project_id, environment_id)
        REFERENCES environments (tenant_id, project_id, id) ON DELETE RESTRICT,
    CONSTRAINT environment_specs_revision_check CHECK (revision >= 1),
    CONSTRAINT environment_specs_spec_object_check CHECK (jsonb_typeof(spec) = 'object'),
    CONSTRAINT environment_specs_sha256_check CHECK (spec_sha256 ~ '^[0-9a-f]{64}$')
);

ALTER TABLE environments
    ADD CONSTRAINT environments_current_spec_fk
    FOREIGN KEY (id, revision)
    REFERENCES environment_specs (environment_id, revision)
    DEFERRABLE INITIALLY DEFERRED;

CREATE INDEX environment_specs_tenant_project_idx
    ON environment_specs (tenant_id, project_id, environment_id, revision DESC);

CREATE TABLE resource_reservations (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    environment_id text NOT NULL,
    node_id text NOT NULL REFERENCES nodes (id) ON DELETE RESTRICT,
    state text NOT NULL DEFAULT 'HELD',
    cpu_milli integer NOT NULL,
    memory_mib integer NOT NULL,
    ephemeral_disk_gib integer NOT NULL,
    lease_expires_at timestamptz,
    accepted_at timestamptz,
    released_at timestamptz,
    release_reason text,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (tenant_id, project_id)
        REFERENCES projects (tenant_id, id) ON DELETE RESTRICT,
    FOREIGN KEY (tenant_id, project_id, environment_id)
        REFERENCES environments (tenant_id, project_id, id) ON DELETE RESTRICT,
    CONSTRAINT resource_reservations_state_check CHECK (
        state IN ('HELD', 'ACTIVE', 'RELEASED', 'EXPIRED')
    ),
    CONSTRAINT resource_reservations_resources_check CHECK (
        cpu_milli > 0 AND memory_mib > 0 AND ephemeral_disk_gib > 0
    ),
    CONSTRAINT resource_reservations_held_lease_check CHECK (
        state <> 'HELD' OR lease_expires_at IS NOT NULL
    ),
    CONSTRAINT resource_reservations_release_check CHECK (
        (state IN ('HELD', 'ACTIVE') AND released_at IS NULL)
        OR (state IN ('RELEASED', 'EXPIRED') AND released_at IS NOT NULL)
    )
);

CREATE UNIQUE INDEX resource_reservations_environment_active_key
    ON resource_reservations (environment_id)
    WHERE state IN ('HELD', 'ACTIVE');
CREATE INDEX resource_reservations_project_active_idx
    ON resource_reservations (tenant_id, project_id, state)
    WHERE state IN ('HELD', 'ACTIVE');
CREATE INDEX resource_reservations_node_active_idx
    ON resource_reservations (node_id, state)
    WHERE state IN ('HELD', 'ACTIVE');
CREATE INDEX resource_reservations_expiring_idx
    ON resource_reservations (lease_expires_at, id)
    WHERE state = 'HELD';

CREATE TABLE operations (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    environment_id text NOT NULL,
    retried_operation_id text,
    operation_type text NOT NULL,
    status text NOT NULL DEFAULT 'QUEUED',
    progress smallint NOT NULL DEFAULT 0,
    target_revision bigint NOT NULL,
    request_id text,
    error_code text,
    error_message text,
    error_details jsonb,
    error_retryable boolean NOT NULL DEFAULT false,
    result jsonb,
    attempt_count integer NOT NULL DEFAULT 0,
    available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    lease_owner text,
    lease_expires_at timestamptz,
    started_at timestamptz,
    finished_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT operations_tenant_project_environment_id_key
        UNIQUE (tenant_id, project_id, environment_id, id),
    CONSTRAINT operations_tenant_id_id_key UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, project_id, environment_id)
        REFERENCES environments (tenant_id, project_id, id) ON DELETE RESTRICT,
    FOREIGN KEY (tenant_id, project_id, environment_id, retried_operation_id)
        REFERENCES operations (tenant_id, project_id, environment_id, id) ON DELETE RESTRICT,
    CONSTRAINT operations_id_length CHECK (length(id) BETWEEN 1 AND 128),
    CONSTRAINT operations_type_check CHECK (
        operation_type IN (
            'CREATE_ENVIRONMENT', 'UPDATE_ENVIRONMENT', 'START_ENVIRONMENT',
            'STOP_ENVIRONMENT', 'RESTART_ENVIRONMENT', 'DELETE_ENVIRONMENT'
        )
    ),
    CONSTRAINT operations_status_check CHECK (
        status IN ('QUEUED', 'RUNNING', 'SUCCEEDED', 'FAILED', 'CANCELED')
    ),
    CONSTRAINT operations_progress_check CHECK (progress BETWEEN 0 AND 100),
    CONSTRAINT operations_revision_check CHECK (target_revision >= 1),
    CONSTRAINT operations_attempt_check CHECK (attempt_count >= 0),
    CONSTRAINT operations_error_details_object_check CHECK (
        error_details IS NULL OR jsonb_typeof(error_details) = 'object'
    ),
    CONSTRAINT operations_result_object_check CHECK (
        result IS NULL OR jsonb_typeof(result) = 'object'
    ),
    CONSTRAINT operations_finished_check CHECK (
        (status IN ('SUCCEEDED', 'FAILED', 'CANCELED') AND finished_at IS NOT NULL)
        OR (status IN ('QUEUED', 'RUNNING') AND finished_at IS NULL)
    ),
    CONSTRAINT operations_time_order_check CHECK (
        (started_at IS NULL OR started_at >= created_at)
        AND (finished_at IS NULL OR finished_at >= created_at)
    )
);

CREATE INDEX operations_queue_idx
    ON operations (available_at, created_at, id)
    WHERE status = 'QUEUED';
CREATE INDEX operations_lease_idx
    ON operations (lease_expires_at, id)
    WHERE status = 'RUNNING';
CREATE INDEX operations_environment_idx
    ON operations (tenant_id, project_id, environment_id, created_at DESC, id);
CREATE INDEX operations_retried_operation_idx
    ON operations (retried_operation_id)
    WHERE retried_operation_id IS NOT NULL;

CREATE TABLE idempotency_records (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    http_method text NOT NULL,
    normalized_path text NOT NULL,
    idempotency_key text NOT NULL,
    request_sha256 text NOT NULL,
    state text NOT NULL DEFAULT 'IN_PROGRESS',
    response_status integer,
    response_headers jsonb,
    response_body jsonb,
    operation_id text,
    completed_at timestamptz,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (tenant_id, http_method, normalized_path, idempotency_key),
    FOREIGN KEY (tenant_id, operation_id)
        REFERENCES operations (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT idempotency_records_method_check CHECK (
        http_method IN ('POST', 'PUT', 'PATCH', 'DELETE')
    ),
    CONSTRAINT idempotency_records_path_length CHECK (length(normalized_path) BETWEEN 1 AND 2048),
    CONSTRAINT idempotency_records_key_length CHECK (length(idempotency_key) BETWEEN 1 AND 128),
    CONSTRAINT idempotency_records_sha256_check CHECK (request_sha256 ~ '^[0-9a-f]{64}$'),
    CONSTRAINT idempotency_records_state_check CHECK (state IN ('IN_PROGRESS', 'COMPLETED')),
    CONSTRAINT idempotency_records_response_status_check CHECK (
        response_status IS NULL OR response_status BETWEEN 100 AND 599
    ),
    CONSTRAINT idempotency_records_headers_object_check CHECK (
        response_headers IS NULL OR jsonb_typeof(response_headers) = 'object'
    ),
    CONSTRAINT idempotency_records_completion_check CHECK (
        (state = 'IN_PROGRESS' AND completed_at IS NULL AND response_status IS NULL)
        OR (state = 'COMPLETED' AND completed_at IS NOT NULL AND response_status IS NOT NULL)
    ),
    CONSTRAINT idempotency_records_expiry_check CHECK (expires_at > created_at)
);

CREATE INDEX idempotency_records_expiry_idx ON idempotency_records (expires_at, id);
CREATE INDEX idempotency_records_operation_idx
    ON idempotency_records (operation_id)
    WHERE operation_id IS NOT NULL;

CREATE TABLE environment_events (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    environment_id text NOT NULL,
    operation_id text,
    event_type text NOT NULL,
    resource_version bigint NOT NULL,
    previous_phase text,
    current_phase text,
    reason text,
    payload jsonb NOT NULL DEFAULT '{}'::jsonb,
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (tenant_id, project_id, environment_id)
        REFERENCES environments (tenant_id, project_id, id) ON DELETE RESTRICT,
    FOREIGN KEY (tenant_id, project_id, environment_id, operation_id)
        REFERENCES operations (tenant_id, project_id, environment_id, id) ON DELETE RESTRICT,
    CONSTRAINT environment_events_id_length CHECK (length(id) BETWEEN 1 AND 128),
    CONSTRAINT environment_events_type_length CHECK (length(event_type) BETWEEN 1 AND 128),
    CONSTRAINT environment_events_resource_version_check CHECK (resource_version >= 1),
    CONSTRAINT environment_events_payload_object_check CHECK (jsonb_typeof(payload) = 'object'),
    CONSTRAINT environment_events_phase_check CHECK (
        (previous_phase IS NULL OR previous_phase IN (
            'PENDING', 'SCHEDULING', 'PULLING_IMAGE', 'PROVISIONING',
            'RUNNING', 'STOPPING', 'STOPPED', 'UPDATING', 'EXPIRING',
            'FAILED', 'DELETING', 'DELETED'
        ))
        AND (current_phase IS NULL OR current_phase IN (
            'PENDING', 'SCHEDULING', 'PULLING_IMAGE', 'PROVISIONING',
            'RUNNING', 'STOPPING', 'STOPPED', 'UPDATING', 'EXPIRING',
            'FAILED', 'DELETING', 'DELETED'
        ))
    ),
    UNIQUE (environment_id, resource_version)
);

CREATE INDEX environment_events_environment_time_idx
    ON environment_events (tenant_id, project_id, environment_id, occurred_at DESC, id);
CREATE INDEX environment_events_operation_idx
    ON environment_events (operation_id)
    WHERE operation_id IS NOT NULL;

CREATE TABLE outbox_events (
    id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    project_id text,
    aggregate_type text NOT NULL,
    aggregate_id text NOT NULL,
    event_type text NOT NULL,
    resource_version bigint,
    payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'PENDING',
    delivery_attempts integer NOT NULL DEFAULT 0,
    available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    locked_by text,
    lock_expires_at timestamptz,
    published_at timestamptz,
    last_error text,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT outbox_events_tenant_project_id_key UNIQUE (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id)
        REFERENCES projects (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT outbox_events_project_tenant_check CHECK (project_id IS NULL OR tenant_id IS NOT NULL),
    CONSTRAINT outbox_events_aggregate_type_length CHECK (length(aggregate_type) BETWEEN 1 AND 64),
    CONSTRAINT outbox_events_aggregate_id_length CHECK (length(aggregate_id) BETWEEN 1 AND 128),
    CONSTRAINT outbox_events_event_type_length CHECK (length(event_type) BETWEEN 1 AND 128),
    CONSTRAINT outbox_events_resource_version_check CHECK (
        resource_version IS NULL OR resource_version >= 1
    ),
    CONSTRAINT outbox_events_payload_object_check CHECK (jsonb_typeof(payload) = 'object'),
    CONSTRAINT outbox_events_status_check CHECK (
        status IN ('PENDING', 'DISPATCHING', 'PUBLISHED', 'DEAD')
    ),
    CONSTRAINT outbox_events_attempts_check CHECK (delivery_attempts >= 0),
    CONSTRAINT outbox_events_published_check CHECK (
        (status = 'PUBLISHED' AND published_at IS NOT NULL)
        OR (status <> 'PUBLISHED' AND published_at IS NULL)
    )
);

CREATE INDEX outbox_events_ready_idx
    ON outbox_events (available_at, created_at, id)
    WHERE status IN ('PENDING', 'DISPATCHING');
CREATE INDEX outbox_events_lock_idx
    ON outbox_events (lock_expires_at, id)
    WHERE status = 'DISPATCHING';
CREATE INDEX outbox_events_aggregate_idx
    ON outbox_events (aggregate_type, aggregate_id, resource_version);

CREATE TABLE webhooks (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    endpoint_url text NOT NULL,
    secret_ref text NOT NULL,
    subscribed_events text[] NOT NULL DEFAULT ARRAY[]::text[],
    status text NOT NULL DEFAULT 'ACTIVE',
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (tenant_id, project_id)
        REFERENCES projects (tenant_id, id) ON DELETE RESTRICT,
    UNIQUE (tenant_id, project_id, name),
    UNIQUE (tenant_id, project_id, id),
    CONSTRAINT webhooks_id_length CHECK (length(id) BETWEEN 1 AND 128),
    CONSTRAINT webhooks_name_length CHECK (length(name) BETWEEN 1 AND 255),
    CONSTRAINT webhooks_url_length CHECK (length(endpoint_url) BETWEEN 1 AND 2048),
    CONSTRAINT webhooks_secret_ref_length CHECK (length(secret_ref) BETWEEN 1 AND 512),
    CONSTRAINT webhooks_status_check CHECK (status IN ('ACTIVE', 'DISABLED'))
);

CREATE INDEX webhooks_project_active_idx
    ON webhooks (tenant_id, project_id, id)
    WHERE status = 'ACTIVE';

ALTER TABLE environments
    ADD COLUMN webhook_id text,
    ADD CONSTRAINT environments_webhook_fk
        FOREIGN KEY (tenant_id, project_id, webhook_id)
        REFERENCES webhooks (tenant_id, project_id, id) ON DELETE RESTRICT;

CREATE INDEX environments_webhook_idx
    ON environments (tenant_id, project_id, webhook_id)
    WHERE webhook_id IS NOT NULL;

CREATE TABLE webhook_deliveries (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    outbox_event_id text NOT NULL,
    webhook_id text NOT NULL,
    attempt integer NOT NULL,
    status text NOT NULL DEFAULT 'PENDING',
    response_status integer,
    response_excerpt text,
    error_message text,
    started_at timestamptz,
    finished_at timestamptz,
    next_attempt_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (outbox_event_id, webhook_id, attempt),
    FOREIGN KEY (tenant_id, project_id, outbox_event_id)
        REFERENCES outbox_events (tenant_id, project_id, id) ON DELETE RESTRICT,
    FOREIGN KEY (tenant_id, project_id, webhook_id)
        REFERENCES webhooks (tenant_id, project_id, id) ON DELETE RESTRICT,
    CONSTRAINT webhook_deliveries_attempt_check CHECK (attempt >= 1),
    CONSTRAINT webhook_deliveries_status_check CHECK (
        status IN ('PENDING', 'SENDING', 'SUCCEEDED', 'FAILED', 'ABANDONED')
    ),
    CONSTRAINT webhook_deliveries_response_status_check CHECK (
        response_status IS NULL OR response_status BETWEEN 100 AND 599
    ),
    CONSTRAINT webhook_deliveries_time_order_check CHECK (
        (started_at IS NULL OR started_at >= created_at)
        AND (finished_at IS NULL OR finished_at >= created_at)
    )
);

CREATE INDEX webhook_deliveries_retry_idx
    ON webhook_deliveries (next_attempt_at, id)
    WHERE status IN ('PENDING', 'FAILED');
CREATE INDEX webhook_deliveries_event_idx
    ON webhook_deliveries (outbox_event_id, webhook_id, attempt DESC);

CREATE TABLE audit_logs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id text REFERENCES tenants (id) ON DELETE RESTRICT,
    project_id text,
    actor_type text NOT NULL,
    actor_id text NOT NULL,
    action text NOT NULL,
    resource_type text NOT NULL,
    resource_id text,
    request_id text,
    source_ip inet,
    user_agent text,
    before_data jsonb,
    after_data jsonb,
    metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
    occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (tenant_id, project_id)
        REFERENCES projects (tenant_id, id) ON DELETE RESTRICT,
    CONSTRAINT audit_logs_project_tenant_check CHECK (project_id IS NULL OR tenant_id IS NOT NULL),
    CONSTRAINT audit_logs_actor_type_length CHECK (length(actor_type) BETWEEN 1 AND 64),
    CONSTRAINT audit_logs_actor_id_length CHECK (length(actor_id) BETWEEN 1 AND 255),
    CONSTRAINT audit_logs_action_length CHECK (length(action) BETWEEN 1 AND 128),
    CONSTRAINT audit_logs_resource_type_length CHECK (length(resource_type) BETWEEN 1 AND 64),
    CONSTRAINT audit_logs_before_object_check CHECK (
        before_data IS NULL OR jsonb_typeof(before_data) = 'object'
    ),
    CONSTRAINT audit_logs_after_object_check CHECK (
        after_data IS NULL OR jsonb_typeof(after_data) = 'object'
    ),
    CONSTRAINT audit_logs_metadata_object_check CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE INDEX audit_logs_tenant_time_idx
    ON audit_logs (tenant_id, occurred_at DESC, id DESC);
CREATE INDEX audit_logs_project_time_idx
    ON audit_logs (tenant_id, project_id, occurred_at DESC, id DESC)
    WHERE project_id IS NOT NULL;
CREATE INDEX audit_logs_resource_idx
    ON audit_logs (resource_type, resource_id, occurred_at DESC)
    WHERE resource_id IS NOT NULL;
CREATE INDEX audit_logs_request_idx
    ON audit_logs (request_id)
    WHERE request_id IS NOT NULL;

CREATE TRIGGER tenants_set_updated_at
BEFORE UPDATE ON tenants
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TRIGGER projects_set_updated_at
BEFORE UPDATE ON projects
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TRIGGER nodes_set_updated_at
BEFORE UPDATE ON nodes
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TRIGGER environment_templates_set_updated_at
BEFORE UPDATE ON environment_templates
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TRIGGER environments_set_updated_at
BEFORE UPDATE ON environments
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TRIGGER resource_reservations_set_updated_at
BEFORE UPDATE ON resource_reservations
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TRIGGER operations_set_updated_at
BEFORE UPDATE ON operations
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TRIGGER webhooks_set_updated_at
BEFORE UPDATE ON webhooks
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TRIGGER audit_logs_append_only
BEFORE UPDATE OR DELETE ON audit_logs
FOR EACH ROW EXECUTE FUNCTION reject_audit_log_mutation();

COMMIT;
