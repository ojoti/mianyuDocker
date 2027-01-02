#!/usr/bin/env bash
# Package committed, tracked files only. Never include .env or local overrides.
set -Eeuo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
fail() { printf 'Error: %s\n' "$*" >&2; exit 1; }
mode=${1:---source}
[[ $# -le 1 && ( $mode == --source || $mode == --offline || $mode == --offline-local ) ]] ||
  fail 'Usage: bash scripts/package.sh [--source|--offline|--offline-local]'
status=$(git status --porcelain --untracked-files=normal)
[[ -z $status ]] || fail 'Package from a clean checkout. Commit or isolate local changes first.'
commit=$(git rev-parse --verify HEAD)
version=$(git show "$commit:VERSION" | tr -d '\r\n')
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] || fail 'Invalid VERSION in HEAD.'
tag="v$version"
[[ -z ${GITHUB_REF_TYPE:-} || ${GITHUB_REF_TYPE} != tag || ${GITHUB_REF_NAME:-} == "$tag" ]] || fail 'VERSION and release tag differ.'
name="mianyuDocker-$tag"
mkdir -p dist
stage=$(mktemp -d)
cleanup() {
  [[ -n $stage && -d $stage && ! -L $stage ]] && rm -rf -- "$stage"
}
trap cleanup EXIT
git archive "$commit" | tar -xf - -C "$stage"
for file in LICENSE VERSION .env.example Dockerfile docker-compose.yml install.sh install.cmd scripts/install.sh scripts/install.ps1 \
    scripts/demo-loopback.cjs scripts/demo-agent.cjs scripts/ops-test.sh scripts/ops-test.ps1 \
    api/openapi.yaml migrations/020_cold_backups.sql migrations/021_portal_limits.sql \
    scripts/registry.empty.json internal/api/web/lucide.txt internal/api/web/xterm-license.txt internal/api/web/highlight-license.txt \
    internal/api/web/addon-fit-license.txt README.md README.en.md; do
  [[ -s "$stage/$file" ]] || fail "Missing $file in HEAD"
done
grep -Fxq "const Current = \"$version\"" "$stage/internal/release/release.go" || fail 'Binary version differs from VERSION.'
grep -Fxq "  version: $version" "$stage/api/openapi.yaml" || fail 'API version differs from VERSION.'
if [[ -n $(find "$stage" \( -name .env -o -name '.env.*' ! -name .env.example -o -name '*.key' -o -name '*.pem' -o -name '*.dump' -o -type l \) -print -quit) ]]; then
  fail 'Refusing to package local secrets, database dumps or symlinks.'
fi
if [[ $mode == --source ]]; then
  git archive --format=zip -o "dist/$name.zip" "$commit"
  git archive --format=tar.gz -o "dist/$name.tar.gz" "$commit"
  # Git Bash marks binary files with '*'; bootstrap expects plain filenames.
  (cd dist && sha256sum "$name.zip" "$name.tar.gz" | sed 's/ \*/  /' >"$name.sha256")
  printf '%s\n' "$commit" >"dist/$name.commit"
  exit 0
fi
platform=$(docker version --format '{{.Server.Os}}-{{.Server.Arch}}')
[[ $platform == linux-amd64 || $platform == linux-arm64 ]] || fail 'Use Linux amd64 or arm64 Docker.'
images=(postgres:16-alpine nginxinc/nginx-unprivileged:alpine)
for image in "${images[@]}"; do docker pull "$image"; done
for target in control-plane node-agent; do
  image="ghcr.io/ojoti/mianyudocker/$target:$tag"
  if [[ $mode == --offline-local ]]; then
    docker build --target "$target" --tag "$image" "$stage"
  else
    docker pull "$image"
  fi
  images+=("$image")
done
docker save "${images[@]}" | gzip -1 >"$stage/offline-images.tar.gz"
(cd "$stage" && sha256sum offline-images.tar.gz | cut -d' ' -f1 >offline-images.sha256)
archive="$name-offline-$platform.tar.gz"
tar -czf "dist/$archive" -C "$stage" .
(cd dist && sha256sum "$archive" >"$archive.sha256")
printf 'Offline archive: dist/%s\n' "$archive"
