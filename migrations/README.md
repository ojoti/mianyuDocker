# Database migrations

The control plane applies the PostgreSQL 16 migrations in lexical order at startup. It uses a transaction, an advisory lock, and a `schema_migrations` ledger. Do not run the files manually before starting the control plane. Add new files instead of modifying previously applied migrations.

`001_init.sql` defines the schema. `002_seed.sql` inserts development data. `003_runtime.sql` adds task leases and adjusts the default template and read-only disk policy. `004_operations.sql` indexes project operation history by creation time and operation ID. After all migrations:

- tenant: `tnt_demo`
- project: `prj_demo`
- template: `tpl_nginx`, version `1`, using `nginxinc/nginx-unprivileged:alpine`, TCP port `8080`

v1.4 adds `005_fleet.sql` (agent credentials, node policies, port leases, samples, traffic and alerts), `006_commerce.sql` (catalog, customers, orders, renewals and sessions), `007_admin.sql` (templates, client policies, settings and alert delivery) and `008_tools.sql` (encrypted tool queue, volume backup inventory and schedules). On upgrade, nine extra templates are disabled until an administrator reviews and enables them.

v2 adds `010_commerce_services.sql` (partners, order changes and usage), `011_workspace.sql` (shared console sessions, branding, routes and PTY frames), `012_log_requests.sql` (cross-replica log mailbox), `013_transfers.sql` (copy tracking, cold backups and replay counters), `014_backup_policy.sql` (opt-in retention and verification), and `019_updates.sql` (host update queue). Numbers need not be contiguous. Pre-upgrade backups are never assumed to be cold; create a new stopped snapshot before moving data.

RC2 adds `020_cold_backups.sql` (bind cold evidence to one uninterrupted stop; older archives remain restorable but ineligible for migration) and `021_portal_limits.sql` (one shared minute counter per tenant, project and customer). Drain active work and stop all old replicas and agents before upgrading.

The development image uses a mutable tag. Nginx runs as UID/GID 101. The Agent itself runs as 65532:65532 with Docker socket access. Workloads drop all capabilities and use a read-only root with bounded tmpfs unless a writable-layer quota was requested. Pin reviewed image digests before production use.

## Transaction rules

- Create an `environments` row and its revision `1` row in `environment_specs` in one transaction. The deferred `environments_current_spec_fk` validates the pair at commit.
- Update an environment by inserting the next immutable `environment_specs` row, updating `environments.revision`, and writing the operation/event Outbox record in one transaction.
- Acquire project and node capacity while creating a `resource_reservations` row in the same transaction. A `HELD` reservation may expire only before the node accepts the command; an `ACTIVE` reservation remains until deletion completes.
- Increment `environments.resource_version` for every externally visible mutation. Store the same value in `environment_events.resource_version` and webhook payloads so consumers can reject out-of-order events.
- Claim queued operations and Outbox rows with `FOR UPDATE SKIP LOCKED`, a bounded lease, and an attempt limit. Executors must remain idempotent because delivery is at least once.
- Complete an idempotency record in the same transaction that persists the accepted response. Do not store request bodies or secret plaintext in idempotency, event, audit, or error fields.

## Security and maintenance

Composite foreign keys prevent records from linking resources across tenants or projects, but they do not replace API object authorization. Row-level security is not enabled because the runtime database role and session tenant mechanism are deployment-specific; add and test RLS policies before allowing any tenant-aware client to connect directly to PostgreSQL.

`audit_logs` is append-only through a trigger. The database owner can still disable triggers, so production immutability also requires a restricted application role, backups, retention policy, and preferably external audit export.

There is no destructive down migration. Review [snapshot, restore and rollback procedures](../docs/ops.md) before upgrading. PostgreSQL snapshots do not capture the Agent backup volume, environment data volumes, or remote S3 objects.
