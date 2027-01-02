#!/usr/bin/env bash
# Run explicitly in a maintenance window. No Docker socket on the control plane.
set -Eeuo pipefail
set +x
umask 077
cd "$(dirname "${BASH_SOURCE[0]}")/.."
if [[ $# != 1 || ( $1 != --upgrade-only && $1 != --allow-rollback ) ]]; then
  echo 'Usage: bash scripts/watch-updates.sh --upgrade-only|--allow-rollback' >&2
  exit 1
fi
[[ -f .env && ! -L .env ]] || { echo 'Trusted installation .env required.' >&2; exit 1; }
exec 9<.env
flock --nonblock 9 || { echo 'Another update watcher is active.' >&2; exit 1; }
pg=$(docker compose --env-file .env -f docker-compose.yml ps --quiet postgres)
[[ $pg =~ ^[a-f0-9]{12,64}$ ]] || exit 1
controller=$(docker compose --env-file .env -f docker-compose.yml ps --all --quiet control-plane)
[[ $controller =~ ^[a-f0-9]{12,64}$ ]] ||
  { echo 'Exactly one local control-plane is required.' >&2; exit 1; }
files=$(docker inspect --format '{{index .Config.Labels "com.docker.compose.project.config_files"}}' "$controller")
[[ $files == "$(pwd -P)/docker-compose.yml" ]] ||
  { echo 'Only the base docker-compose.yml deployment is supported.' >&2; exit 1; }
user=$(docker exec "$pg" printenv POSTGRES_USER)
database=$(docker exec "$pg" printenv POSTGRES_DB)
sql() {
  docker exec "$pg" psql -X -Atq -v ON_ERROR_STOP=1 -U "$user" -d "$database" -c "$1"
}
snapshot=''
allow=$1
snapshot_pattern='^[0-9]{8}T[0-9]{6}Z-[a-f0-9]{8}$'
# No requests from a previous session or restored database may run on startup.
sql "UPDATE platform_update SET heartbeat=NULL,snapshot='',status=CASE WHEN status IN ('RUNNING','QUEUED') THEN 'FAILED' ELSE status END;"
disable() { sql "UPDATE platform_update SET heartbeat=NULL,snapshot='';" || true; }
trap disable EXIT
echo "Watching this Compose installation ($allow). Stop with Ctrl+C."
while true; do
  sql "UPDATE platform_update SET heartbeat=now(),snapshot='$snapshot',
    status=CASE WHEN status='QUEUED' AND requested_at<now()-interval '2 minutes' THEN 'FAILED' ELSE status END;"
  row=$(sql "UPDATE platform_update SET status='RUNNING' WHERE status='QUEUED'
    AND requested_at BETWEEN now()-interval '2 minutes' AND now() RETURNING action,target;")
  if [[ -z $row ]]; then sleep 5; continue; fi
  state=FAILED
  # The database cannot provide commands, paths, image names or registry URLs.
  # ops.sh independently checks the running image's stable version channel.
  if [[ $row =~ ^upgrade\|([0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6})$ ]]; then
    version=${BASH_REMATCH[1]}
    output=$(mktemp)
    if bash scripts/ops.sh upgrade-image "v$version" | tee "$output"; then state=SUCCEEDED; fi
    prior=$(awk -F/ '/^Snapshot: / {print $NF}' "$output")
    rm -f -- "$output"
    if [[ $allow == --allow-rollback && $prior =~ $snapshot_pattern ]]; then snapshot=$prior; fi
  elif [[ $allow == --allow-rollback && $snapshot =~ $snapshot_pattern && $row == "rollback|$snapshot" ]]; then
    if bash scripts/ops.sh rollback "$snapshot" --confirm-restore; then
      state=SUCCEEDED
      snapshot=''
    fi
  fi
  # Rollback restores the saved RUNNING row from before the upgrade.
  sql "UPDATE platform_update SET heartbeat=now(),snapshot='$snapshot',status='$state' WHERE singleton;"
  echo "Update result: $state"
done
