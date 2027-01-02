#!/usr/bin/env bash
# Exercise the deployment scripts in isolation without a Docker daemon.
set -Eeuo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
temp_root=$(cd "${TMPDIR:-/tmp}" && pwd -P)
stage=$(mktemp -d "$temp_root/mianyu-ops-XXXXXXXX")
cleanup() {
  cd "$temp_root"
  [[ ! -L $stage && $stage == "$temp_root"/mianyu-ops-???????? && $(cd "$stage" && pwd -P) == "$stage" ]] || return 1
  rm -rf -- "$stage"
}
trap cleanup EXIT
mkdir "$stage/scripts"
cp scripts/ops.sh "$stage/scripts/"
cp docker-compose.yml "$stage/"
cp .env.example "$stage/.env"
cd "$stage"
export MIANYU_BACKUP_PARENT=$stage API_CLIENT_CIDRS=192.0.2.0/24 API_CLIENT_RPM=1
export scenario=clean
docker() {
  printf '%s\n' "$*" >> "$MIANYU_BACKUP_PARENT/calls"
  case "$*" in
    "compose "*" ps "*) echo abcdefabcdef ;;
    "inspect "*|"image inspect "*) printf 'sha256:%064d\n' 0 ;;
    "exec "*" printenv POSTGRES_"*) echo mianyu ;;
    "cp "*) if [[ "$2" == *:/tmp/* ]]; then cp docker-compose.yml "$3"; fi ;;
    *" /app/control-plane check-update") echo 'Update: v2.0.0' ;;
    *" /app/control-plane check") echo 'Unexpected business call' >&2; return 1 ;;
    *"pg_stat_activity"*) if [[ $scenario == blocked ]]; then echo f; else echo t; fi ;;
    *"ALTER DATABASE"*) if [[ $scenario == lost ]]; then return 1; fi ;;
  esac
}
export -f docker
ops() {
  bash -c '[[ $(type -t docker) == function ]] || exit 1; source scripts/ops.sh' _ "$@"
}
ops upgrade
ops upgrade-image v2.0.0
[[ $(grep -c ' /app/control-plane check-ready$' calls) == 2 ]]
snapshots=(.mianyu-backups/*)
snapshot=${snapshots[0]##*/}
for scenario in blocked lost clean; do
  : >calls
  result=failed
  if ops rollback "$snapshot" --confirm-restore; then result=ok; fi
  case "$scenario" in
    blocked) [[ $result == failed ]] && grep -q ' start control-plane node-agent' calls && ! grep -q 'ALTER DATABASE' calls || exit 1 ;;
    lost) [[ $result == failed ]] && grep -q 'ALTER DATABASE' calls && ! grep -Eq ' start control-plane node-agent| up ' calls || exit 1 ;;
    clean) [[ $result == ok ]] && grep -q 'ALTER DATABASE' calls && grep -q ' up ' calls || exit 1 ;;
  esac
done
echo 'PASS: Bash upgrade, upgrade-image, preflight rejection, uncertain switch, successful rollback.'
