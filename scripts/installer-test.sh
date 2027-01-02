#!/usr/bin/env bash
set -Eeuo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
version=$(tr -d '\r\n' <VERSION)
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
mkdir -p "$stage/scripts"
cp .env.example install.sh "$stage"
cp scripts/install.sh "$stage/scripts"
cd "$stage"
bash install.sh --prepare-only --no-build
grep -Eq '^JWT_SECRET=[a-f0-9]{128}$' .env
grep -Eq '^CONSOLE_PASSWORD=[a-f0-9]{32}$' .env
before=$(sha256sum .env)
bash install.sh --prepare-only --no-build
[[ $before == "$(sha256sum .env)" ]]
bash install.sh --prepare-only --image-version "v$version"
grep -Fxq "NODE_AGENT_IMAGE=ghcr.io/ojoti/mianyudocker/node-agent:v$version" .env
if bash install.sh --image-version latest --prepare-only; then exit 1; fi
if bash install.sh --check --prepare-only; then exit 1; fi
if bash install.sh --offline --prepare-only; then exit 1; fi
echo 'Installer idempotency, credentials and invalid modes verified.'
