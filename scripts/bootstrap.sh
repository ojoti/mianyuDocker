#!/usr/bin/env bash
# Fetch an explicit release and verify its asset checksum before extraction.
set -Eeuo pipefail
umask 077
fail() { printf 'Error: %s\n' "$*" >&2; exit 1; }
tag=${1:-}
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] || fail 'Usage: bash bootstrap.sh vX.Y.Z [/absolute/install/path]'
[[ $# -le 2 && $(uname -s) == Linux && $EUID == 0 ]] || fail 'Run as root on a dedicated Linux host.'
dest=${2:-/opt/mianyuDocker}
[[ $dest == /* && ! -e $dest && ! -L $dest ]] || fail 'Choose a new, absolute installation path.'
base="https://github.com/ojoti/mianyuDocker/releases/download/$tag"
name="mianyuDocker-$tag"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
for file in "$name.tar.gz" "$name.sha256"; do
  curl -q --proto '=https' --proto-redir '=https' -fLsS --retry 3 "$base/$file" -o "$work/$file"
done
expected=$(awk -v asset="$name.tar.gz" '$2==asset {print $1}' "$work/$name.sha256")
[[ $expected =~ ^[0-9a-f]{64}$ && $(sha256sum "$work/$name.tar.gz" | cut -d' ' -f1) == "$expected" ]] || fail 'SHA-256 mismatch.'
mkdir -m 700 "$dest"
tar -xzf "$work/$name.tar.gz" -C "$dest" --no-same-owner
chmod 644 "$dest/scripts/registry.empty.json"
[[ "v$(tr -d '\r\n' <"$dest/VERSION")" == "$tag" ]] || fail 'Unexpected version.'
bash "$dest/install.sh" --image-version "$tag" --smoke-test
