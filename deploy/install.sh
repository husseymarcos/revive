#!/usr/bin/env bash
# Installs or updates Revive on a server: deploy/install.sh [ssh host]
set -euo pipefail
cd "$(dirname "$0")/.."
host=${1:-bulbasaur}
build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o "$build/revive" .
cp deploy/revive.{yml,service,timer} deploy/env.example "$build/"

tar -C "$build" -cz . | ssh "$host" '
    set -eu
    dir=$(mktemp -d); trap "rm -rf $dir" EXIT
    tar -xz -C "$dir"
    install -d -m 700 /etc/revive
    install -m 755 "$dir/revive" /usr/local/bin/revive
    install -m 600 "$dir/revive.yml" /etc/revive/revive.yml
    install -m 644 "$dir/revive.service" "$dir/revive.timer" /etc/systemd/system/
    systemctl daemon-reload
    if [ ! -f /etc/revive/env ]; then
        install -m 600 "$dir/env.example" /etc/revive/env
        echo "Fill in /etc/revive/env and run this again: the timer is not on yet."
        exit 0
    fi
    set -a; . /etc/revive/env; set +a
    revive list   # fails here, before the timer is on, if the keys are wrong
    systemctl enable --now revive.timer
    systemctl list-timers revive.timer --no-pager
'
