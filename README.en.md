# mianyuDocker

[简体中文](README.md) · [Deployment](DEPLOYMENT.md) · [OpenAPI](api/openapi.yaml) · [Finance integration](docs/integration-finance.md) · [SDKs](sdk/README.md)

Provision Docker environments from approved templates through a web console or an OAuth API. A Go control plane schedules work and records quota reservations in PostgreSQL. Agents, not the control plane, access the Docker Engine. The management UI is in Chinese. This source tree is a release candidate; use a test host before production.

## Finance-system integration

This project is the container-cloud execution layer for [ojoti/mianyu-idc](https://github.com/ojoti/mianyu-idc). The finance system owns customers, billing, payment confirmation and order state; mianyuDocker owns environment orchestration, node Agents, resource quotas and runtime results.

- The finance system can use the OAuth commerce API to pass CPU, memory, disk, volume, port, traffic and lifetime settings, then open, renew, resize, freeze, unfreeze, stop, start or remove environments.
- It can also manage existing worker Agents directly through the registration, heartbeat, task-claim, report and status contract. The original control-plane-plus-Agent mode remains available.
- Use the [finance integration contract](docs/integration-finance.md), [commerce API guide](docs/commerce.md) and [fleet guide](docs/fleet.md) together. Never expose Docker socket access, client secrets or OAuth tokens to a browser.

## Try without real workloads

With Docker, Compose, Bash and OpenSSL installed, run `bash scripts/demo.sh start`. Visit `http://127.0.0.1:18081/` as `admin` with `DEMO_PASSWORD` from `tmp/mianyu-demo/.env`. The simulator has no Docker socket. It does not run images, open terminals or expose real endpoints. `bash scripts/demo.sh stop` discards its temporary database.

## Install from source

On a dedicated Ubuntu or Debian host, from the repository root:

```bash
sudo bash install.sh --smoke-test
```

On Windows, run `install.cmd -SmokeTest` using Docker Desktop in Linux container mode. Docker installation may require interactive approval, virtualization or a reboot. `--prepare-only` / `-PrepareOnly` creates `.env` without installing software. `--check` / `-Check` checks existing dependencies, storage and the configured port without starting services.

Open `http://127.0.0.1:8080/`. Sign in as `admin` with `CONSOLE_PASSWORD` from `.env`. Protect that file. Machine clients use separate `API_CLIENT_ID` and `API_CLIENT_SECRET` values; never embed these in a browser. The smoke test creates, stops, starts, restarts and deletes a temporary non-root Nginx environment. The installer verifies a host-side HTTP 200 against its access log.

For a published release with public GHCR packages, use `--image-version vX.Y.Z` instead of building. To build an offline package from the committed revision, run `bash scripts/package.sh --offline-local` on a dedicated connected build machine. Verify its SHA-256, extract it on a matching host with Docker and Compose, then use `bash install.sh --offline --smoke-test`. The bundle includes the platform, PostgreSQL and default Nginx image only.

## API

Exchange form-encoded `grant_type=client_credentials`, `client_id` and `client_secret` at `POST /oauth2/token`. Send the returned bearer token and a unique, persisted `Idempotency-Key` with `POST /api/v1/projects/prj_demo/environments`:

```json
{
  "name": "dev-web",
  "templateId": "tpl_nginx",
  "resources": {
    "requests": {"cpuMilli": 500, "memoryMiB": 512},
    "limits": {"cpuMilli": 500, "memoryMiB": 512, "pids": 256}
  },
  "lifecycle": {"ttlSeconds": 3600}
}
```

`202` means queued, not ready. Poll `GET /api/v1/operations/{operationId}` until `SUCCEEDED`, `FAILED` or `CANCELED`; read the endpoint from `GET /api/v1/environments/{environmentId}`. For a paid provisioning workflow, use the [order API](docs/commerce.md) instead. Payment and identity verification remain your responsibility.

## Operations

Use dedicated trusted workers. Docker socket access is equivalent to administrative access to the host. This is not a sandbox for hostile workloads. Keep the internal API private, terminate TLS at a trusted proxy, enable MFA and restrict each client’s scope and network. Back up the platform database, application volumes, keys and configuration separately. Review the [operations guide](docs/ops.md) before enabling updates, rolling back or scaling the control plane.

Run `go test ./...` for unit tests. Set `TEST_DATABASE_URL` to an isolated PostgreSQL test database to enable the integration suite. Docker end-to-end verification runs separately in CI.

Apache License 2.0. See [LICENSE](LICENSE) and the notices bundled under `internal/api/web/` for third-party components.
