#!/bin/bash
# The whole life of an install, on a real machine: set up, back up from the
# timer's service, lose the data, restore. Run as root, with ./revive built.
set -euxo pipefail
install -m 755 revive /usr/local/bin/revive
docker volume create shop_storage
data=$(docker volume inspect shop_storage -f '{{.Mountpoint}}')
sqlite3 "$data/db.sqlite" "PRAGMA journal_mode=WAL; CREATE TABLE t(a); INSERT INTO t VALUES('first')"
echo photo > "$data/photo.txt"
chown -R 1000:1000 "$data"
mkdir /mnt/backups

if revive list; then exit 1; fi # not set up yet
printf '%s\n' box 2 /mnt/backups all '' 1 3 '' | revive setup
systemctl is-active revive.timer
test "$(stat -c %a /etc/revive/env)" = 600
test "$(find /mnt/backups/box/shop -type f | wc -l)" = 1

sqlite3 "$data/db.sqlite" "INSERT INTO t VALUES('second')"
rm /mnt/backups/box/shop/* # so a backup is due
systemctl start revive
journalctl -u revive --no-pager | grep 'restore tested'

rm -rf "${data:?}"/*
revive restore shop /root/shop
test "$(sqlite3 /root/shop/db.sqlite 'SELECT group_concat(a) FROM t')" = first,second
test "$(stat -c %u /root/shop/photo.txt)" = 1000
if revive run -force; then exit 1; fi # an empty volume must fail loudly
test "$(find /mnt/backups/box/shop -type f | wc -l)" = 1
revive list
revive check
