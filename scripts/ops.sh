#!/usr/bin/env bash
set -Eeuo pipefail
set +x
umask 077

usage() {
  printf '%s\n' 'Usage: bash scripts/ops.sh backup|upgrade|diagnose|check-update [--dry-run]' \
    '       bash scripts/ops.sh upgrade-image vX.Y.Z [--dry-run]' \
    '       bash scripts/ops.sh restore|rollback SNAPSHOT --confirm-restore [--dry-run]'
}
fail() { printf 'Error: %s\n' "$*" >&2; exit 1; }
action=${1:-help}
if (($#)); then shift; fi
source_id=
case "$action" in
  help|-h|--help) usage; exit 0 ;;
  diagnose|backup|upgrade|check-update) ;;
  upgrade-image)
    version=${1:-}
    [[ $version =~ ^v[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}$ ]] || fail 'Expected a stable vX.Y.Z tag.'
    shift ;;
  restore|rollback)
    source_id=${1:-}
    [[ $source_id =~ ^[0-9]{8}T[0-9]{6}Z-[a-f0-9]{8}$ ]] || fail 'A snapshot ID is required.'
    shift ;;
  *) usage; exit 1 ;;
esac
confirm=0
dry=0
for option in "$@"; do
  case "$option" in
    --confirm-restore) confirm=1 ;;
    --dry-run) dry=1 ;;
    *) fail "Unknown argument: $option" ;;
  esac
done
if [[ -n $source_id && $confirm != 1 ]]; then fail 'Database switch requires --confirm-restore.'; fi
if ((dry)); then
  case "$action" in
    diagnose) echo 'DRY RUN: validate Compose and inspect service and database health.' ;;
    backup) echo 'DRY RUN: take an online database snapshot.' ;;
    upgrade) echo 'DRY RUN: pin images, stop services, back up, build local source and restart.' ;;
    check-update) echo 'DRY RUN: query GitHub for the latest stable release.' ;;
    upgrade-image) echo "DRY RUN: verify and pull stable $version, pin current images, stop, back up and restart." ;;
    restore|rollback) echo "DRY RUN: validate $source_id, stage restore, back up current state, switch database, start services ($action)." ;;
  esac
  exit 0
fi

cd "$(dirname "${BASH_SOURCE[0]}")/.."
[[ -f .env && -f docker-compose.yml ]] || fail 'Missing project .env or docker-compose.yml.'
compose() { docker compose --env-file .env -f docker-compose.yml --profile agent "$@"; }
compose config --quiet
if [[ $action == check-update ]]; then
  compose exec -T control-plane /app/control-plane check-update
  exit 0
fi
if [[ $action == upgrade-image ]]; then
  check=$(compose exec -T control-plane /app/control-plane check-update)
  grep -Fxq "Update: $version" <<<"$check" || fail 'Not the latest newer stable version.'
  export CONTROL_PLANE_IMAGE="ghcr.io/ojoti/mianyudocker/control-plane:$version"
  export NODE_AGENT_IMAGE="ghcr.io/ojoti/mianyudocker/node-agent:$version"
  compose pull control-plane node-agent
fi
pg=$(compose ps --quiet postgres)
[[ $pg =~ ^[a-f0-9]{12,64}$ ]] || fail 'Exactly one running PostgreSQL container is required.'
dbexec() { docker exec "$pg" "$@"; }
dbuser=$(dbexec printenv POSTGRES_USER)
dbname=$(dbexec printenv POSTGRES_DB)
[[ $dbname =~ ^[a-z_][a-z0-9_]{0,62}$ && $dbuser =~ ^[a-zA-Z_][a-zA-Z_0-9]{0,62}$ ]] || fail 'Unsupported database or role name.'
[[ $dbname != postgres && $dbname != template0 && $dbname != template1 ]] || fail 'Expected a dedicated application database.'
dbexec pg_isready -U "$dbuser" -d "$dbname"
if [[ $action == diagnose ]]; then
  docker version --format '{{.Server.Version}}'
  docker compose version
  for service in postgres control-plane node-agent; do
    id=$(compose ps --all --quiet "$service")
    printf '%s: ' "$service"
    if [[ -n $id ]]; then
      docker inspect --format '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' "$id"
    else
      echo 'not installed'
    fi
  done
  dbexec psql -X -v ON_ERROR_STOP=1 -U "$dbuser" -d "$dbname" -Atc 'SELECT count(*) FROM public.projects'
  exit 0
fi

base="${MIANYU_BACKUP_PARENT:-$HOME}/.mianyu-backups"
[[ ! -L $base ]] || fail 'Backup directory cannot be a symbolic link.'
mkdir -p "$base"
stamp="$(date -u +%Y%m%dT%H%M%SZ)-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
dest="$base/$stamp"
filehash() { sha256sum "$1" | cut -d' ' -f1; }
envhash=$(filehash .env)
transfer="/tmp/mianyu-$stamp.dump"
previous="mianyu_before_${stamp:17}"
staging="mianyu_stage_${stamp:17}"
cleanup() { dbexec rm -f "$transfer" >/dev/null 2>&1 || true; }
trap cleanup EXIT

snapshot() {
  mkdir "$dest"
  if [[ $action != backup ]]; then
    for service in control-plane node-agent; do
      id=$(compose ps --all --quiet "$service")
      [[ $id =~ ^[a-f0-9]{12,64}$ ]] || fail "Missing $service container."
      image=$(docker inspect --format '{{.Image}}' "$id")
      [[ $image =~ ^sha256:[a-f0-9]{64}$ ]] || fail "Unexpected image for $service."
      docker image tag "$image" "mianyu/rollback-$service:${stamp,,}"
      printf '%s\n' "$image" >"$dest/$service.id"
    done
    restart=1
    compose stop node-agent control-plane
  fi
  dbexec pg_dump -U "$dbuser" -d "$dbname" -Fc -f "$transfer"
  dbexec pg_restore --list "$transfer" >/dev/null
  docker cp "$pg:$transfer" "$dest/database.dump"
  chmod 600 "$dest/database.dump"
  printf '%s\n' "$envhash" >"$dest/environment.sha256"
  printf '%s\n' "$dbname" >"$dest/database.name"
  filehash "$dest/database.dump" >"$dest/database.sha256"
  printf 'Snapshot: %s\n' "$dest"
}

if [[ $action == backup ]]; then snapshot; exit 0; fi
if [[ -n $source_id ]]; then
  src="$base/$source_id"
  [[ -d $src && ! -L $src ]] || fail 'No such snapshot.'
  for file in database.dump database.sha256 database.name environment.sha256; do
    [[ -f $src/$file && ! -L $src/$file ]] || fail 'Incomplete snapshot.'
  done
  [[ $(<"$src/database.name") == "$dbname" && $(<"$src/environment.sha256") == "$envhash" ]] || fail 'Database or .env differs from snapshot.'
  [[ $(filehash "$src/database.dump") == "$(<"$src/database.sha256")" ]] || fail 'Snapshot checksum mismatch.'
  if [[ $action == rollback ]]; then
    for service in control-plane node-agent; do
      tag="mianyu/rollback-$service:${source_id,,}"
      [[ -f $src/$service.id && ! -L $src/$service.id ]] || fail 'Rollback needs a pre-change snapshot with pinned images.'
      actual=$(docker image inspect --format '{{.Id}}' "$tag")
      [[ $actual == "$(<"$src/$service.id")" ]] || fail "Rollback image differs: $service."
    done
  fi
  docker cp "$src/database.dump" "$pg:$transfer"
  dbexec createdb -U "$dbuser" -T template0 "$staging"
  dbexec pg_restore --exit-on-error --single-transaction --no-owner --no-acl -U "$dbuser" -d "$staging" "$transfer"
  dbexec psql -X -v ON_ERROR_STOP=1 -U "$dbuser" -d "$staging" -Atc 'SELECT count(*) FROM public.projects' >/dev/null
  cleanup
fi

restart=0
recover() {
  cleanup
  if ((restart)); then
    printf 'Database unchanged; starting previous containers.\n' >&2
    compose start control-plane node-agent || true
  fi
}
trap recover EXIT
snapshot
if [[ $action == upgrade || $action == upgrade-image ]]; then
  if [[ $action == upgrade ]]; then compose build control-plane node-agent; fi
else
  # Reject known blockers while the original application can still be restarted.
  clear=$(dbexec psql -X -v ON_ERROR_STOP=1 -U "$dbuser" -d postgres -Atc \
    "SELECT NOT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname IN ('$dbname','$staging') AND backend_type = 'client backend')
        AND NOT EXISTS (SELECT 1 FROM pg_prepared_xacts WHERE database IN ('$dbname','$staging'))")
  [[ $clear == t ]] || fail 'Database switch blocked by an open connection or prepared transaction. No database was renamed.'
  # A connection can still race the rename. Never restart automatically if
  # the transaction outcome is uncertain.
  restart=0
  dbexec psql -X -v ON_ERROR_STOP=1 -U "$dbuser" -d postgres -c \
    "BEGIN; ALTER DATABASE \"$dbname\" RENAME TO \"$previous\"; ALTER DATABASE \"$staging\" RENAME TO \"$dbname\"; COMMIT;"
  printf 'Previous database retained as %s\n' "$previous"
  image_id=$stamp
  if [[ $action == rollback ]]; then image_id=$source_id; fi
  export CONTROL_PLANE_IMAGE="mianyu/rollback-control-plane:${image_id,,}"
  export NODE_AGENT_IMAGE="mianyu/rollback-node-agent:${image_id,,}"
fi
restart=0
compose up -d --no-deps --no-build --pull never --force-recreate --wait --wait-timeout 150 control-plane node-agent
if [[ $action == upgrade || $action == upgrade-image ]]; then
  compose exec -T control-plane /app/control-plane check-ready
fi
printf '%s completed; recovery snapshot: %s\n' "$action" "$stamp"
