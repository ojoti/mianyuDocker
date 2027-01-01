#!/usr/bin/env bash
set -Eeuo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
ENV_FILE="$ROOT_DIR/.env"
PURGE=0

usage() {
  cat <<'EOF'
Usage: scripts/uninstall.sh [--purge]

Without --purge, containers and networks are removed while PostgreSQL data,
agent backups and .env credentials are retained. --purge also deletes the
database and agent backup volumes (including initial database passwords),
local application images, and .env. This cannot be undone.
EOF
}

while (($# > 0)); do
  case "$1" in
    --purge) PURGE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) printf 'ERROR: unknown option: %s\n' "$1" >&2; exit 1 ;;
  esac
done

command -v docker >/dev/null 2>&1 || { printf 'ERROR: docker is not installed\n' >&2; exit 1; }
docker compose version >/dev/null 2>&1 || { printf 'ERROR: Docker Compose v2 is required\n' >&2; exit 1; }

cd "$ROOT_DIR"
COMPOSE=(docker compose --profile agent)
if [[ -f "$ENV_FILE" ]]; then
  COMPOSE=(docker compose --env-file "$ENV_FILE" --profile agent)
fi

control_image=""
agent_image=""
if [[ -f "$ENV_FILE" ]]; then
  control_image="$(awk -F= '$1 == "CONTROL_PLANE_IMAGE" { print substr($0, index($0, "=") + 1); exit }' "$ENV_FILE" | tr -d '\r')"
  agent_image="$(awk -F= '$1 == "NODE_AGENT_IMAGE" { print substr($0, index($0, "=") + 1); exit }' "$ENV_FILE" | tr -d '\r')"
fi

DOWN_ARGS=(down --remove-orphans)
if ((PURGE == 1)); then
  printf 'WARNING: Removing PostgreSQL data, local backups, initial database passwords and .env.\n' >&2
  DOWN_ARGS+=(--volumes)
fi
"${COMPOSE[@]}" "${DOWN_ARGS[@]}"

if ((PURGE == 1)); then
  [[ -n "$control_image" ]] && docker image rm "$control_image" >/dev/null 2>&1 || true
  [[ -n "$agent_image" ]] && docker image rm "$agent_image" >/dev/null 2>&1 || true
  rm -f -- "$ENV_FILE"
  printf 'Purged containers, network, PostgreSQL and agent backup volumes, and .env. Requested application image removal.\n'
else
  printf 'Removed containers and network. PostgreSQL data, agent backups and .env were retained.\n'
fi
