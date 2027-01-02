#!/usr/bin/env bash
# This script creates and removes dedicated CI Compose data. Never use it for
# production smoke checks: use install.sh --smoke-test instead.
set -Eeuo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted ]] ||
  { echo 'Requires a fresh GitHub-hosted runner.' >&2; exit 1; }
cd "$(dirname "${BASH_SOURCE[0]}")/.."
[[ ! -e .env && -n ${RUNNER_TEMP:-} ]]
export MIANYU_BACKUP_PARENT="$RUNNER_TEMP"
export COMPOSE_PROJECT_NAME="mianyu-ci-$GITHUB_RUN_ID"
compose() { docker compose --profile agent "$@"; }
ha() { docker compose -f docker-compose.yml -f scripts/ha.compose.yml --profile agent "$@"; }
teardown() { compose down --volumes --remove-orphans || true; }
bash scripts/install.sh --check
trap teardown EXIT
bash scripts/install.sh --smoke-test
bash scripts/install.sh --check
bash scripts/ops.sh diagnose
bash scripts/ops.sh backup
API_CLIENT_CIDRS=192.0.2.0/24 API_CLIENT_RPM=1 bash scripts/install.sh --no-build
API_CLIENT_CIDRS=192.0.2.0/24 API_CLIENT_RPM=1 bash scripts/ops.sh upgrade | tee "$RUNNER_TEMP/upgrade-result"
if compose exec -T control-plane /app/control-plane check >"$RUNNER_TEMP/restricted-check" 2>&1; then
  echo 'Business API unexpectedly permitted loopback' >&2
  exit 1
fi
grep -Fq '/oauth2/token: 403' "$RUNNER_TEMP/restricted-check"
snapshot=$(awk -F/ '/^Snapshot: / {print $NF}' "$RUNNER_TEMP/upgrade-result")
bash scripts/ops.sh rollback "$snapshot" --confirm-restore
compose exec -T control-plane /app/control-plane check
[[ -z $(docker ps -aq --filter label=com.mianyu.managed=true) ]]
[[ -z $(docker network ls -q --filter label=com.mianyu.managed=true) ]]
MIANYU_INGRESS_ZONE=apps.example.org MIANYU_INGRESS_CONTACT=ops@example.org \
  MIANYU_INGRESS_BACKENDS=local-node-1=192.0.2.1 \
  docker compose -f docker-compose.yml -f scripts/ingress.compose.yml --profile agent config --quiet
teardown
ha up -d --no-build --wait --wait-timeout 150
mapfile -t replicas < <(ha ps -q control-plane)
[[ ${#replicas[@]} == 2 ]]
curl --fail --silent --show-error --retry 8 --retry-all-errors --retry-delay 2 http://127.0.0.1:8080/readyz
docker stop "${replicas[0]}"
[[ $(ha ps -q control-plane) == "${replicas[1]}" ]]
curl --fail --silent --show-error --retry 8 --retry-all-errors --retry-delay 2 http://127.0.0.1:8080/readyz
ha down --volumes
python3 scripts/multinode-test.py --disposable-linux-host
bash scripts/package.sh --offline-local
mkdir "$RUNNER_TEMP/disconnected"
tar -xzf dist/*-offline-linux-amd64.tar.gz -C "$RUNNER_TEMP/disconnected"
cd "$RUNNER_TEMP/disconnected"
bash scripts/install.sh --offline --smoke-test
teardown
bash scripts/demo.sh start
curl --fail --silent --show-error --retry 5 --retry-all-errors --retry-delay 2 http://127.0.0.1:18081/readyz
bash scripts/demo.sh stop
trap - EXIT
