#!/bin/sh
# Runs on the machine, as root. install.sh sends it with the files it installs.
set -eu
cd "$(dirname "$0")"
etc=${DESTDIR:-}/etc bin=${DESTDIR:-}/usr/local/bin # DESTDIR is for trying it out

command -v systemctl >/dev/null || { echo "No systemd here. See \"Without systemd\" in the README." >&2; exit 1; }
install -d -m 700 "$etc/revive"
install -m 755 revive "$bin/revive"
install -m 600 revive.yml "$etc/revive/revive.yml"
install -m 644 revive.service revive.timer "$etc/systemd/system/"
systemctl daemon-reload
if [ ! -f "$etc/revive/env" ]; then
    install -m 600 env.example "$etc/revive/env"
    echo "Fill in /etc/revive/env and run this again: the timer is not on yet."
    exit 0
fi
set -a; . "$etc/revive/env"; set +a
"$bin/revive" -config "$etc/revive/revive.yml" list # stops here if the keys are wrong
systemctl enable --now revive.timer
systemctl list-timers revive.timer --no-pager
