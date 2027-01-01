BEGIN;

ALTER TABLE operations DROP CONSTRAINT operations_type_check,
    ADD CONSTRAINT operations_type_check CHECK(operation_type IN (
        'CREATE_ENVIRONMENT','UPDATE_ENVIRONMENT','STOP_ENVIRONMENT',
        'START_ENVIRONMENT','RESTART_ENVIRONMENT','DELETE_ENVIRONMENT',
        'REINSTALL_ENVIRONMENT','PORTS_ENVIRONMENT'));

CREATE TABLE api_clients (
    id text PRIMARY KEY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    secret_hash text NOT NULL CHECK(length(secret_hash)=64),
    scopes text[] NOT NULL CHECK(cardinality(scopes)>0),
    cidrs text[] NOT NULL DEFAULT '{}',
    rpm integer NOT NULL CHECK(rpm BETWEEN 1 AND 60000),
    enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id),
    UNIQUE(tenant_id,project_id,name)
);

CREATE TABLE platform_settings (
    project_id text PRIMARY KEY REFERENCES projects(id),
    notify_email boolean NOT NULL DEFAULT false,
    notify_wecom boolean NOT NULL DEFAULT false,
    notify_dingtalk boolean NOT NULL DEFAULT false,
    display_name text NOT NULL DEFAULT 'mianyuDocker',
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE alert_notifications (
    alert_id bigint NOT NULL REFERENCES fleet_alerts(id) ON DELETE CASCADE,
    project_id text NOT NULL REFERENCES projects(id),
    channel text NOT NULL,
    delivered_at timestamptz,
    attempts integer NOT NULL DEFAULT 0,
    next_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(alert_id,project_id,channel)
);
CREATE INDEX alert_notifications_pending ON alert_notifications(next_at) WHERE delivered_at IS NULL AND attempts<6;

CREATE FUNCTION queue_alert_notifications() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO alert_notifications(alert_id,project_id,channel)
    SELECT NEW.id,s.project_id,channel FROM platform_settings s
    CROSS JOIN LATERAL (VALUES ('email',s.notify_email),('wecom',s.notify_wecom),('dingtalk',s.notify_dingtalk)) ch(channel,enabled)
    WHERE enabled AND (NEW.environment_id IS NULL OR EXISTS(
        SELECT 1 FROM environments WHERE id=NEW.environment_id AND project_id=s.project_id));
    RETURN NEW;
END;
$$;
CREATE TRIGGER queue_fleet_alert AFTER INSERT ON fleet_alerts FOR EACH ROW EXECUTE FUNCTION queue_alert_notifications();

-- The default Nginx template remains the first active template on upgrade.
-- Administrators opt in to new images after reviewing them on their nodes.
INSERT INTO environment_templates(tenant_id,project_id,id,version,name,status,
    image_ref,command,ports,security_policy,parameter_schema,created_by)
SELECT 'tnt_demo','prj_demo',t.id,1,t.title,'DISABLED',t.image,t.cmd::jsonb,
    CASE WHEN t.port=0 THEN '[]'::jsonb ELSE jsonb_build_array(jsonb_build_object(
      'name',t.portname,'containerPort',t.port,'protocol','TCP','exposure','PROJECT')) END,
    jsonb_build_object('runAs',t.uid,'volumePath',t.mount,'runAsNonRoot',true),
    '{"allowedEnv":["TZ"]}'::jsonb,'migration:007_admin'
FROM (VALUES
    ('tpl_ubuntu','Ubuntu 24.04','ubuntu:24.04','["sleep","infinity"]',0,'','1000:1000','/home/ubuntu'),
    ('tpl_debian','Debian 12','debian:bookworm-slim','["sleep","infinity"]',0,'','1000:1000',''),
    ('tpl_python','Python 3.12','python:3.12-slim','["python","-m","http.server","8080","--directory","/tmp"]',8080,'http','1000:1000',''),
    ('tpl_node','Node.js 22','node:22-alpine','["node","-e","setInterval(()=>{},3600000)"]',0,'','1000:1000','/home/node'),
    ('tpl_java','Java 21','eclipse-temurin:21-jre','["sleep","infinity"]',0,'','1000:1000',''),
    ('tpl_php','PHP 8.3','php:8.3-cli','["php","-S","0.0.0.0:8080","-t","/tmp"]',8080,'http','33:33',''),
    ('tpl_redis','Redis 7','redis:7-alpine','["redis-server","--bind","127.0.0.1","--protected-mode","yes"]',0,'','999:1000','/data'),
    ('tpl_mysql','MySQL 8.4','mysql:8.4','[]',3306,'mysql','999:999','/var/lib/mysql'),
    ('tpl_postgres','PostgreSQL 16','postgres:16-bookworm','[]',5432,'postgres','999:999','/var/lib/postgresql/data')
) AS t(id,title,image,cmd,port,portname,uid,mount)
WHERE EXISTS(SELECT 1 FROM projects WHERE tenant_id='tnt_demo' AND id='prj_demo')
ON CONFLICT DO NOTHING;

COMMIT;
