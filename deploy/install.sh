#!/usr/bin/env bash
# Installs or updates Revive on a machine: deploy/install.sh <ssh host>
set -euo pipefail
cd "$(dirname "$0")/.."
host=${1:?usage: deploy/install.sh <ssh host>}
config=machines/$host.yml
if [ ! -f "$config" ]; then
    echo "$config does not exist. Copy deploy/revive.example.yml there and edit it." >&2
    exit 1
fi

case $(ssh "$host" uname -sm) in
    'Linux x86_64') arch=amd64 ;;
    'Linux aarch64') arch=arm64 ;;
    *) echo "$host is not Linux on x86-64 or ARM64. See \"Without systemd\" in the README." >&2; exit 1 ;;
esac

build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags='-s -w' -o "$build/revive" .
cp "$config" "$build/revive.yml"
cp deploy/{revive.service,revive.timer,env.example,setup.sh} "$build/"

tar -C "$build" -cz . | ssh "$host" '
    set -eu
    dir=$(mktemp -d); trap "rm -rf $dir" EXIT
    tar -xz -C "$dir"
    if [ "$(id -u)" = 0 ]; then sh "$dir/setup.sh"; else sudo -n sh "$dir/setup.sh"; fi
'
