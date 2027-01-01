BEGIN;

INSERT INTO tenants (id, name, status)
VALUES ('tnt_demo', 'Demo Tenant', 'ACTIVE')
ON CONFLICT (id) DO NOTHING;

INSERT INTO projects (
    id,
    tenant_id,
    name,
    status,
    quota_cpu_milli,
    quota_memory_mib,
    quota_ephemeral_disk_gib,
    quota_environments,
    default_ttl_seconds,
    default_stop_grace_period_seconds,
    labels
)
VALUES (
    'prj_demo',
    'tnt_demo',
    'Demo Project',
    'ACTIVE',
    16000,
    32768,
    500,
    20,
    86400,
    20,
    '{"purpose":"local-development"}'::jsonb
)
ON CONFLICT (id) DO NOTHING;

INSERT INTO environment_templates (
    tenant_id,
    project_id,
    id,
    version,
    name,
    description,
    status,
    image_ref,
    image_digest,
    pull_policy,
    command,
    environment,
    ports,
    parameter_schema,
    security_policy,
    health_check,
    min_cpu_milli,
    max_cpu_milli,
    default_cpu_milli,
    min_memory_mib,
    max_memory_mib,
    default_memory_mib,
    min_ephemeral_disk_gib,
    max_ephemeral_disk_gib,
    default_ephemeral_disk_gib,
    default_pids_limit,
    created_by
)
VALUES (
    'tnt_demo',
    'prj_demo',
    'tpl_nginx',
    1,
    'Nginx Alpine',
    'Development-only single-container Nginx environment.',
    'ACTIVE',
    'nginx:alpine',
    NULL,
    'IF_NOT_PRESENT',
    '[]'::jsonb,
    '{}'::jsonb,
    '[{"name":"http","containerPort":80,"protocol":"TCP","exposure":"PUBLIC"}]'::jsonb,
    '{"type":"object","additionalProperties":false}'::jsonb,
    '{"runAsNonRoot":false,"readOnlyRootFilesystem":false,"noNewPrivileges":true,"dropCapabilities":[]}'::jsonb,
    '{"type":"HTTP","portName":"http","path":"/","intervalSeconds":30,"timeoutSeconds":5,"failureThreshold":3}'::jsonb,
    100,
    2000,
    500,
    128,
    4096,
    512,
    1,
    20,
    5,
    256,
    'migration:002_seed'
)
ON CONFLICT (tenant_id, project_id, id, version) DO NOTHING;

COMMIT;
