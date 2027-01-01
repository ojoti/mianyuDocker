BEGIN;

-- Zero means a read-only root filesystem with bounded tmpfs, not a promise
-- that the engine can apply a writable-layer quota.
ALTER TABLE environments DROP CONSTRAINT environments_resources_check,
    ADD CONSTRAINT environments_resources_check CHECK (
        cpu_milli > 0 AND memory_mib > 0 AND ephemeral_disk_gib >= 0 AND pids_limit > 0
    );
ALTER TABLE resource_reservations DROP CONSTRAINT resource_reservations_resources_check,
    ADD CONSTRAINT resource_reservations_resources_check CHECK (
        cpu_milli > 0 AND memory_mib > 0 AND ephemeral_disk_gib >= 0
    );

ALTER TABLE operations ADD COLUMN lease_token text,
    ADD COLUMN grace_seconds integer CHECK (grace_seconds BETWEEN 1 AND 300);
CREATE UNIQUE INDEX operations_single_active ON operations(environment_id)
    WHERE status IN ('QUEUED', 'RUNNING');

UPDATE environment_templates
SET image_ref = 'nginxinc/nginx-unprivileged:alpine',
    name = 'Nginx (non-root)',
    ports = '[{"name":"http","containerPort":8080,"protocol":"TCP","exposure":"PROJECT"}]',
    security_policy = '{"runAsNonRoot":true,"readOnlyRootFilesystem":true}',
    parameter_schema = '{"allowedEnv":["APP_ENV","TZ"]}',
    health_check = '{"type":"HTTP","portName":"http","path":"/","intervalSeconds":3,"timeoutSeconds":2,"failureThreshold":5}'
WHERE tenant_id = 'tnt_demo' AND project_id = 'prj_demo' AND id = 'tpl_nginx'
    AND version = 1 AND created_by = 'migration:002_seed' AND image_ref = 'nginx:alpine';

COMMIT;
