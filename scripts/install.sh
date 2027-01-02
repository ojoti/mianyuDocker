#!/usr/bin/env bash
set -Eeuo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "$SCRIPT_DIR/.." && pwd)"
ENV_FILE="$ROOT_DIR/.env"
ENV_EXAMPLE="$ROOT_DIR/.env.example"
HEALTH_TIMEOUT=180
NO_BUILD=0
INSTALL_DOCKER=0
PREPARE_ONLY=0
SMOKE=0
CHECK=0
OFFLINE=0
VERSION_TAG=

usage() {
  cat <<'EOF'
Usage: scripts/install.sh [--install-docker] [--prepare-only | --check] [--smoke-test]
                          [--no-build | --image-version vX.Y.Z | --offline] [--timeout SECONDS]

  --install-docker  Install missing Engine/Compose on Ubuntu or Debian (root).
  --prepare-only    Prepare .env without installing software or starting services.
  --check           Check prerequisites without modifying the installation.
  --smoke-test      Create, check and delete a temporary Nginx environment.
  --no-build        Start existing images without rebuilding them.
  --image-version   Use both GHCR application images of a specified release.
  --offline         Verify and load the local offline image archive, never pull.
  --timeout SEC     Health-check timeout (default: 180).
EOF
}

die() {
  printf 'ERROR: %s\n' "$*" >&2
  exit 1
}

while (($# > 0)); do
  case "$1" in
    --install-docker) INSTALL_DOCKER=1; shift ;;
    --prepare-only) PREPARE_ONLY=1; shift ;;
    --smoke-test) SMOKE=1; shift ;;
    --check) CHECK=1; shift ;;
    --offline) OFFLINE=1; NO_BUILD=1; shift ;;
    --image-version)
      [[ $# -ge 2 ]] || die "--image-version needs a release tag"
      VERSION_TAG=$2
      NO_BUILD=1
      shift 2 ;;
    --no-build)
      NO_BUILD=1
      shift
      ;;
    --timeout)
      [[ $# -ge 2 && "$2" =~ ^[1-9][0-9]*$ ]] || die "--timeout requires a positive integer"
      HEALTH_TIMEOUT="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      die "unknown option: $1"
      ;;
  esac
done
(( !CHECK || !PREPARE_ONLY )) || die "Choose --check or --prepare-only"
if ((OFFLINE)); then
  [[ -z $VERSION_TAG && -f "$ROOT_DIR/offline-images.tar.gz" && -f "$ROOT_DIR/offline-images.sha256" ]] ||
    die "--offline requires an offline package, not --image-version"
  VERSION_TAG="v$(tr -d '\r\n' <"$ROOT_DIR/VERSION")"
fi
if [[ -n $VERSION_TAG ]]; then
  [[ $VERSION_TAG =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] || die "Invalid release tag"
  [[ -z ${CONTROL_PLANE_IMAGE:-}${NODE_AGENT_IMAGE:-} ]] || die "Clear the image environment overrides first"
fi
if ((CHECK || OFFLINE)); then INSTALL_DOCKER=0; fi

install_engine() {
  ((EUID == 0)) || die "Docker missing. Run sudo bash install.sh on Ubuntu/Debian."
  [[ -r /etc/os-release ]] || die "Install Docker Engine and Compose manually on this OS."
  # shellcheck source=/dev/null
  . /etc/os-release
  case "$ID" in
    ubuntu|debian) ;;
    *) die "Automatic Docker installation supports Ubuntu/Debian only. Install Docker and Compose first." ;;
  esac
  local suite="${UBUNTU_CODENAME:-${VERSION_CODENAME:-}}"
  [[ "$suite" =~ ^[a-z0-9.-]+$ ]] || die "Cannot determine distribution codename"
  local base="https://download.docker.com/linux/$ID"
  local source=/etc/apt/sources.list.d/mianyu-docker.sources
  local key=/etc/apt/keyrings/mianyu-docker.asc
  apt-get update
  apt-get install --no-remove -y ca-certificates curl
  if ! grep -qsF "$base" /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources; then
    [[ ! -e "$source" && ! -e "$key" ]] || die "Check the existing Docker apt source and key before retrying"
    install -m 0755 -d /etc/apt/keyrings
    local tmp_key
    tmp_key="$(mktemp)"
    curl --proto '=https' -fsS --retry 3 "$base/gpg" -o "$tmp_key"
    install -m 0644 "$tmp_key" "$key"
    rm -f -- "$tmp_key"
    printf 'Types: deb\nURIs: %s\nSuites: %s\nComponents: stable\nArchitectures: %s\nSigned-By: %s\n' \
      "$base" "$suite" "$(dpkg --print-architecture)" "$key" >"$source"
    apt-get update
  fi
  apt-get install --no-remove -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
  systemctl enable --now docker
}

[[ -f "$ENV_EXAMPLE" ]] || die ".env.example is missing"
if ((NO_BUILD == 0)); then
  for path in VERSION LICENSE Dockerfile docker-compose.yml go.mod go.sum cmd/control-plane cmd/node-agent api/openapi.yaml \
    migrations/{001_init,002_seed,003_runtime,004_operations,005_fleet,006_commerce,007_admin,008_tools}.sql \
    migrations/{010_commerce_services,011_workspace,012_log_requests,013_transfers,014_backup_policy,019_updates}.sql \
    internal/api/web/{workspace.js,workspace.css,xterm.js,xterm.css,addon-fit.js,highlight.min.js,github-dark.min.css} \
    internal/api/web/{lucide.txt,xterm-license.txt,addon-fit-license.txt,highlight-license.txt} \
    internal/api/web/{index.html,console.js,console.css,admin.js,admin.css,tools.js,tools.css,fleet.js,fleet.css,commerce.js,portal.html,portal.js,portal.css} scripts/registry.empty.json; do
    [[ -e "$ROOT_DIR/$path" ]] || die "$path is missing"
  done
fi

if ((PREPARE_ONLY == 0)); then
  if ! command -v docker >/dev/null || ! docker compose version >/dev/null 2>&1 || { ((NO_BUILD == 0)) && ! docker buildx version >/dev/null 2>&1; }; then
    ((INSTALL_DOCKER)) || die "Missing Docker, Compose or Buildx. Run sudo bash install.sh"
    install_engine
  fi
  endpoint="$(docker context inspect --format '{{.Endpoints.docker.Host}}')"
  [[ "$endpoint" == unix:///var/run/docker.sock && "${DOCKER_HOST:-$endpoint}" == "$endpoint" ]] ||
    die "Select the local /var/run/docker.sock Docker context and clear any remote DOCKER_HOST."
  if ! docker info >/dev/null 2>&1 && ((EUID == 0 && INSTALL_DOCKER)); then
    systemctl start docker
  fi
  [[ "$(docker info --format '{{.OSType}}')" == linux ]] || die "A running Linux Docker daemon and socket access are required"
  [[ -S /var/run/docker.sock ]] || die "Docker socket /var/run/docker.sock is missing"
fi
umask 077

random_hex() {
  local bytes="$1"
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex "$bytes"
  else
    od -An -N "$bytes" -tx1 /dev/urandom | tr -d ' \n'
  fi
}

get_env() {
  local key="$1"
  awk -v key="$key" '
    index($0, key "=") == 1 {
      value = substr($0, length(key) + 2)
      sub(/\r$/, "", value)
      print value
      exit
    }
  ' "$ENV_FILE"
}

set_env() {
  local key="$1" value="$2" tmp
  tmp="$(mktemp "$ROOT_DIR/.env.tmp.XXXXXX")"
  awk -v key="$key" -v value="$value" '
    BEGIN { found = 0 }
    index($0, key "=") == 1 {
      print key "=" value
      found = 1
      next
    }
    { print }
    END { if (!found) print key "=" value }
  ' "$ENV_FILE" >"$tmp"
  mv -f "$tmp" "$ENV_FILE"
}

is_placeholder() {
  local value="$1"
  [[ -z "$value" || "$value" == change-me* || "$value" == replace-* ]]
}

ensure_secret() {
  local key="$1" bytes="$2" prefix="${3:-}" current
  current="$(get_env "$key")"
  if is_placeholder "$current"; then
    set_env "$key" "${prefix}$(random_hex "$bytes")"
  fi
}

preflight() {
  local api space port project occupied=0
  api=$(docker version --format '{{.Server.APIVersion}}')
  [[ $api =~ ^1\.([0-9]+)$ && ${BASH_REMATCH[1]} -ge 43 ]] || die "Docker API 1.43 or later is required."
  space=$(df -Pk "$ROOT_DIR" | awk 'END {print $4}')
  [[ $space =~ ^[0-9]+$ && $space -ge 524288 ]] || die "At least 512 MiB free space is required on the project filesystem."
  if ((SMOKE)); then command -v curl >/dev/null || die "Install curl for the host smoke test."; fi
  port=${CONTROL_PLANE_PORT:-8080}
  project=${COMPOSE_PROJECT_NAME:-mianyu-docker}
  if [[ -f $ENV_FILE ]]; then
    port=${CONTROL_PLANE_PORT:-$(get_env CONTROL_PLANE_PORT)}
    project=${COMPOSE_PROJECT_NAME:-$(get_env COMPOSE_PROJECT_NAME)}
  fi
  port=${port:-8080}
  [[ $port =~ ^[1-9][0-9]{0,4}$ && $port -le 65535 ]] || die "Invalid CONTROL_PLANE_PORT"
  if [[ -r /proc/net/tcp ]]; then
    if awk -v port="$(printf ':%04X' "$port")" '$4=="0A" && substr($2,length($2)-4)==port { found=1 } END{exit !found}' /proc/net/tcp /proc/net/tcp6 2>/dev/null; then
      occupied=1
    fi
  fi
  if ((occupied)); then
    local cid
    cid=$(docker ps -q --filter "label=com.docker.compose.project=${project:-mianyu-docker}" \
      --filter "label=com.docker.compose.service=control-plane")
    if [[ ! $cid =~ ^[a-f0-9]{12,64}$ ]] || ! docker port "$cid" 8080/tcp | grep -Eq ":$port\$"; then
      die "TCP port $port is already in use. Set a free CONTROL_PLANE_PORT in .env."
    fi
  fi
  printf 'Preflight: Linux Docker API %s, %s MiB free, TCP port %s.\n' "$api" "$((space / 1024))" "$port"
  if ((OFFLINE)); then
    local expected
    expected=$(tr -d '\r\n' <"$ROOT_DIR/offline-images.sha256")
    [[ $expected =~ ^[0-9a-f]{64}$ && $(sha256sum "$ROOT_DIR/offline-images.tar.gz" | cut -d' ' -f1) == "$expected" ]] ||
      die "Offline archive checksum mismatch."
  fi
}

if ((PREPARE_ONLY == 0)); then
  preflight
  if ((CHECK)); then exit 0; fi
  if ((OFFLINE)); then docker load --input "$ROOT_DIR/offline-images.tar.gz"; fi
fi

created_env=0
if [[ ! -f "$ENV_FILE" ]]; then
  cp "$ENV_EXAMPLE" "$ENV_FILE"
  created_env=1
  printf 'Created %s\n' "$ENV_FILE"
fi

ensure_secret POSTGRES_PASSWORD 32
ensure_secret JWT_SECRET 64
ensure_secret AGENT_TOKEN 48
ensure_secret API_CLIENT_ID 12 cli_
ensure_secret API_CLIENT_SECRET 32
ensure_secret CONSOLE_PASSWORD 16

# Append missing keys only. Keep existing credentials and local overrides.
if ((created_env == 0)); then
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    if [[ "$line" =~ ^(CONSOLE_TOTP_SECRET|API_CLIENT_CIDRS|API_CLIENT_RPM|AGENT_WORKERS|AGENT_QUOTA_VOLUME_DRIVER|ALERT_[A-Z_]+|MIANYU_[A-Z0-9_]+)= ]]; then
      key="${line%%=*}"
      if ! grep -q "^${key}=" "$ENV_FILE"; then set_env "$key" "${line#*=}"; fi
    fi
  done <"$ENV_EXAMPLE"
fi
if [[ -n $VERSION_TAG ]]; then
  set_env CONTROL_PLANE_IMAGE "ghcr.io/ojoti/mianyudocker/control-plane:$VERSION_TAG"
  set_env NODE_AGENT_IMAGE "ghcr.io/ojoti/mianyudocker/node-agent:$VERSION_TAG"
fi

chmod 600 "$ENV_FILE"
if ((PREPARE_ONLY)); then
  printf 'Prepared %s. No services started.\n' "$ENV_FILE"
  exit 0
fi
if ((created_env == 1)) || [[ "$(get_env AGENT_AUTODETECT)" == true ]]; then
  socket_gid="$(stat -c '%g' /var/run/docker.sock)"
  [[ "$socket_gid" =~ ^[0-9]+$ ]] || die "Cannot determine Docker socket group"
  set_env DOCKER_GID "$socket_gid"

  docker_cpus="$(docker info --format '{{.NCPU}}' 2>/dev/null || true)"
  if [[ "$docker_cpus" =~ ^[1-9][0-9]*$ ]]; then
    allocatable_cpu=$((docker_cpus * 800))
    ((allocatable_cpu >= 500)) || allocatable_cpu=500
    set_env AGENT_CPU_MILLI "$allocatable_cpu"
  fi

  docker_memory="$(docker info --format '{{.MemTotal}}' 2>/dev/null || true)"
  if [[ "$docker_memory" =~ ^[1-9][0-9]*$ ]]; then
    allocatable_memory=$((docker_memory / 1024 / 1024 * 80 / 100))
    ((allocatable_memory >= 512)) || allocatable_memory=512
    set_env AGENT_MEMORY_MIB "$allocatable_memory"
  fi
  set_env AGENT_AUTODETECT false
fi

cd "$ROOT_DIR"
COMPOSE=(docker compose --env-file "$ENV_FILE" --profile agent)
"${COMPOSE[@]}" config --quiet

UP_ARGS=(up -d)
if ((NO_BUILD == 0)); then
  UP_ARGS+=(--build)
elif ((OFFLINE)); then
  UP_ARGS+=(--no-build --pull never)
elif [[ -n $VERSION_TAG ]]; then
  UP_ARGS+=(--no-build --pull always)
else
  UP_ARGS+=(--no-build)
fi
"${COMPOSE[@]}" "${UP_ARGS[@]}"

wait_for_service() {
  local service="$1" deadline container_id status
  deadline=$((SECONDS + HEALTH_TIMEOUT))
  printf 'Waiting for %s' "$service"
  while ((SECONDS < deadline)); do
    container_id="$("${COMPOSE[@]}" ps --all --quiet "$service" 2>/dev/null | head -n 1)"
    if [[ -n "$container_id" ]]; then
      status="$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$container_id" 2>/dev/null || true)"
      case "$status" in
        healthy|running)
          printf ' ready\n'
          return 0
          ;;
        exited|dead)
          printf ' failed (%s)\n' "$status" >&2
          "${COMPOSE[@]}" logs --tail 80 "$service" >&2 || true
          return 1
          ;;
      esac
    fi
    printf '.'
    sleep 2
  done
  printf ' timed out\n' >&2
  "${COMPOSE[@]}" logs --tail 80 "$service" >&2 || true
  return 1
}

wait_for_service postgres
wait_for_service control-plane
wait_for_service node-agent
"${COMPOSE[@]}" exec -T control-plane /app/control-plane check-ready
if ((SMOKE)); then
  "${COMPOSE[@]}" exec -T control-plane /app/control-plane smoke-host | (
    probed=0
    while IFS= read -r line; do
      if [[ $line =~ ^MIANYU_HTTP_PROBE\ ([0-9]{1,5})\ (smoke-[a-f0-9]{32})$ ]]; then
        target="http://127.0.0.1:${BASH_REMATCH[1]}/?probe=${BASH_REMATCH[2]}"
        if [[ $(curl -q --noproxy '*' --http1.1 --max-time 10 -sS -o /dev/null -w '%{http_code}' "$target") == 200 ]]; then
          probed=1
        fi
      else
        printf '%s\n' "$line"
      fi
    done
    ((probed)) || die "Host HTTP probe failed"
  )
fi

bind_address="$(get_env CONTROL_PLANE_BIND_ADDRESS)"
port="$(get_env CONTROL_PLANE_PORT)"
case "$bind_address" in
  ''|0.0.0.0|::|'[::]') display_host=127.0.0.1 ;;
  *) display_host="$bind_address" ;;
esac
[[ -n "$port" ]] || port=8080
base_url="http://${display_host}:${port}"
public_url="$(get_env PUBLIC_BASE_URL)"
if [[ "$public_url" == https://* ]]; then base_url="${public_url%/}"; fi
client_id="$(get_env API_CLIENT_ID)"

printf '\nmianyuDocker installation complete.\n'
case "$(get_env CONSOLE_ENABLED)" in
  false|False|FALSE|f|F|0) ;;
  *) printf 'Console: %s/\nAdministrator: admin (CONSOLE_PASSWORD in %s)\n' "$base_url" "$ENV_FILE" ;;
esac
cat <<EOF
API: ${base_url}/api/v1
Customer portal: ${base_url}/portal/
API client ID: ${client_id}
Client secret: API_CLIENT_SECRET in ${ENV_FILE} (do not share this file).
See DEPLOYMENT.md for the token endpoint and create request.
EOF
