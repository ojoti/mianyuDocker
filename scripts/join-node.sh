#!/usr/bin/env bash
set -euo pipefail
set +x
umask 077

fail() { printf 'Error: %s\n' "$*" >&2; exit 1; }
[[ $# -eq 3 || $# -eq 4 ]] || fail "Usage: sudo bash scripts/join-node.sh https://control.example.com node-id public-host [vX.Y.Z]"
[[ $(uname -s) == Linux && $EUID == 0 ]] || fail "Run as root on the dedicated Linux worker."
url=${1%/}
id=$2
address=$3
[[ $url =~ ^https://([[:alnum:]][[:alnum:].-]*|\[[[:xdigit:]:]+\])(:[0-9]{1,5})?$ ]] || fail "Expected an HTTPS origin."
[[ $id =~ ^[a-z0-9][a-z0-9_-]{0,62}$ ]] || fail "Invalid node ID."
[[ $address =~ ^([[:alnum:]][[:alnum:].-]*|[[:xdigit:]:]+)$ && ${#address} -le 255 ]] || fail "Expected a host name or IP address."
socket=/var/run/docker.sock
[[ -S $socket ]] || fail "The local Docker Engine socket is missing."
command -v docker >/dev/null || fail "Install Docker Engine and its CLI first."
engine() { docker --host "unix://$socket" "$@"; }
engine info >/dev/null || fail "Docker Engine is not running."
name=mianyu-node-agent
if engine container inspect "$name" >/dev/null 2>&1; then
  fail "A local $name already exists; no changes made."
fi
if [[ -n $(engine ps -aq --filter label=com.docker.compose.service=node-agent) ]]; then
  fail "A Compose node-agent already exists on this host."
fi
cpu=${AGENT_CPU_MILLI:-$(( $(nproc) * 1000 ))}
memory=${AGENT_MEMORY_MIB:-$(awk '/^MemTotal:/ { print int($2 * 0.9 / 1024) }' /proc/meminfo)}
[[ $cpu =~ ^[1-9][0-9]{0,11}$ && $memory =~ ^[1-9][0-9]{0,11}$ ]] || fail "Invalid CPU or memory capacity."
gid=$(stat -c '%g' "$socket")
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
terminal=${MIANYU_TERMINAL_ENABLED:-false}
[[ $terminal == true || $terminal == false ]] || fail "MIANYU_TERMINAL_ENABLED must be true or false."
disk=${AGENT_DISK_GIB:-20}
disk_quota=${AGENT_DISK_QUOTA_SUPPORTED:-false}
[[ $disk =~ ^[0-9]{1,9}$ && ( $disk_quota == true || $disk_quota == false ) ]] || fail "Invalid disk capacity or quota switch."
options=(-e "MIANYU_TERMINAL_ENABLED=$terminal" -e "AGENT_WORKERS=${AGENT_WORKERS:-4}" \
  -e "AGENT_DISK_GIB=$disk" -e "AGENT_DISK_QUOTA_SUPPORTED=$disk_quota" \
  -e "AGENT_QUOTA_VOLUME_DRIVER=${AGENT_QUOTA_VOLUME_DRIVER:-}" -e "MIANYU_BACKUP_LIMIT_GIB=${MIANYU_BACKUP_LIMIT_GIB:-1}")
if [[ -n ${MIANYU_REGISTRY_CONFIG:-} ]]; then
  [[ $MIANYU_REGISTRY_CONFIG == /* && -f $MIANYU_REGISTRY_CONFIG ]] || fail "Expected an absolute registry configuration file."
  registry=$(realpath -e -- "$MIANYU_REGISTRY_CONFIG")
  [[ $registry != "$root"/* && $registry != *,* ]] || fail "Use a dedicated registry file outside the project directory."
  options+=(--mount "type=bind,source=$registry,target=/etc/mianyu/registry.json,readonly" -e MIANYU_REGISTRY_CONFIG=/etc/mianyu/registry.json)
fi
if [[ -n ${MIANYU_S3_ENDPOINT:-}${MIANYU_S3_BUCKET:-}${MIANYU_S3_REGION:-}${MIANYU_S3_ACCESS_KEY:-}${MIANYU_S3_SECRET_KEY:-} ]]; then
  [[ -n ${MIANYU_S3_BUCKET:-} && -n ${MIANYU_S3_REGION:-} && -n ${MIANYU_S3_ACCESS_KEY:-} && -n ${MIANYU_S3_SECRET_KEY:-} ]] ||
    fail "S3 requires bucket, region, access key and secret key."
  [[ -z ${MIANYU_S3_ENDPOINT:-} || $MIANYU_S3_ENDPOINT == https://* ]] || fail "Expected an HTTPS S3 endpoint."
  # Pass variable names only, never S3 credential values on the command line.
  options+=(-e MIANYU_S3_ENDPOINT -e MIANYU_S3_BUCKET -e MIANYU_S3_REGION -e MIANYU_S3_ACCESS_KEY -e MIANYU_S3_SECRET_KEY)
fi
if [[ $# == 4 ]]; then
  [[ $4 =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] || fail "Expected a versioned image tag."
  image="ghcr.io/ojoti/mianyudocker/node-agent:$4"
  engine pull "$image"
else
  image=mianyu/node-agent:local
  engine build --target node-agent -f "$root/Dockerfile" -t "$image" "$root"
fi

# Keep the token out of command lines, shell history and the build context.
IFS= read -r -s -p 'Node token: ' token
printf '\n'
[[ $token =~ ^node_[a-f0-9]{32}$ ]] || fail "Expected the new token from the node console."
credentials=$(mktemp /run/mianyu-agent.XXXXXXXX)
trap 'rm -f -- "$credentials"' EXIT
printf 'AGENT_TOKEN=%s\n' "$token" >"$credentials"
unset token
engine run --detach --name "$name" --restart unless-stopped \
  --user 65532:65532 --group-add "$gid" --read-only --tmpfs /tmp:size=64m,mode=1777 \
  --cap-drop ALL --security-opt no-new-privileges:true --pids-limit 128 --memory 256m --cpus 0.5 \
  --log-opt max-size=10m --log-opt max-file=3 \
  --mount "type=volume,source=mianyu-node-backups-$id,target=/var/lib/mianyu/backups" \
  --mount "type=bind,source=$socket,target=$socket" --env-file "$credentials" \
  "${options[@]}" \
  -e "AGENT_ID=$id" -e "AGENT_NAME=$id" -e "ADVERTISE_ADDRESS=$address" \
  -e "CONTROL_PLANE_URL=$url" -e "AGENT_CPU_MILLI=$cpu" -e "AGENT_MEMORY_MIB=$memory" \
  -e "DOCKER_HOST=unix://$socket" "$image"
printf 'Agent started for %s. Confirm registration in the node console.\n' "$id"
