#!/usr/bin/env bash
# Installs or updates Leech Seed on a server: deploy/install.sh [ssh host]
set -euo pipefail
cd "$(dirname "$0")/.."
host=${1:-bulbasaur}
build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o "$build/leechseed" .
cp deploy/leechseed.{yml,service,timer} deploy/env.example "$build/"

tar -C "$build" -cz . | ssh "$host" '
    set -eu
    dir=$(mktemp -d); trap "rm -rf $dir" EXIT
    tar -xz -C "$dir"
    install -d -m 700 /etc/leechseed
    install -m 755 "$dir/leechseed" /usr/local/bin/leechseed
    install -m 600 "$dir/leechseed.yml" /etc/leechseed/leechseed.yml
    install -m 644 "$dir/leechseed.service" "$dir/leechseed.timer" /etc/systemd/system/
    systemctl daemon-reload
    if [ ! -f /etc/leechseed/env ]; then
        install -m 600 "$dir/env.example" /etc/leechseed/env
        echo "Fill in /etc/leechseed/env and run this again: the timer is not on yet."
        exit 0
    fi
    set -a; . /etc/leechseed/env; set +a
    leechseed list   # fails here, before the timer is on, if the keys are wrong
    systemctl enable --now leechseed.timer
    systemctl list-timers leechseed.timer --no-pager
'
