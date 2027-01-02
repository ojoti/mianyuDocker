#!/usr/bin/env bash
# Disposable demo with simulated workloads; no access to the Docker socket.
set -Eeuo pipefail
set +x
umask 077
cd "$(dirname "${BASH_SOURCE[0]}")/.."
[[ $# -eq 1 && ( $1 == start || $1 == stop ) ]] || { echo 'Usage: bash scripts/demo.sh start|stop' >&2; exit 1; }
dir=tmp/mianyu-demo
config="$dir/.env"
[[ ! -L tmp && ! -L $dir && ! -L $config ]] || { echo 'Untrusted demo path.' >&2; exit 1; }
mkdir -p "$dir"
if [[ ! -f $config ]]; then
  [[ $1 == start ]] || { echo 'No demo configuration found.' >&2; exit 1; }
  for key in DEMO_DATABASE DEMO_JWT DEMO_TOKEN DEMO_PASSWORD DEMO_API_SECRET; do
    printf '%s=%s\n' "$key" "$(openssl rand -hex 32)"
  done >"$config"
fi
unset DEMO_DATABASE DEMO_JWT DEMO_TOKEN DEMO_PASSWORD DEMO_API_SECRET COMPOSE_PROFILES
demo() {
  docker compose --env-file "$config" -p mianyu-isolated-demo -f scripts/demo.compose.yml "$@"
}
if [[ $1 == stop ]]; then
  demo down
  echo 'Demo stopped; all data was ephemeral.'
  exit 0
fi
demo up --build -d --wait --wait-timeout 150
demo exec -T control-plane /app/control-plane check
echo "Simulated demo: http://127.0.0.1:18081/ (admin, DEMO_PASSWORD in $config)"
