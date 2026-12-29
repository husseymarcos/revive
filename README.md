<p align="center">
  <img src="brand/revive-icon.png" alt="Revive icon: a winking white ghost in a red rescue helmet on sky blue" width="160" />
</p>

<h1 align="center">Revive</h1>

<p align="center">
  <strong>Backs up every app on your server, and proves each backup restores.</strong><br/>
  Go · SQLite · Cloudflare R2 · systemd
</p>

---

Backups are easy to set up and easy to get wrong: you find out on the day you need one. Revive downloads every backup it makes, restores it in a temporary folder and checks each file. Only after that does it delete an old one.

It is for small servers that run apps with **SQLite and uploaded files**, in Docker or not. The apps keep running while it works.

## Start

On a Linux server with systemd (x86-64 or ARM64):

```sh
curl -fsSL https://revivebackups.site/install.sh | sh
sudo revive setup
```

Setup asks where the backups go, finds your Docker volumes, tests your answers and takes the first backup. After that, Revive runs by itself.

**You need** a Cloudflare account with [R2](https://developers.cloudflare.com/r2/) turned on. It has a free tier of 10 GB. Setup links to each page:

1. [Create a bucket](https://dash.cloudflare.com/?to=/:account/r2/overview), such as `revive`.
2. [Create an API token](https://dash.cloudflare.com/?to=/:account/r2/api-tokens) with **Object Read & Write** for that bucket only.
3. Cloudflare then shows a page with the three values setup asks for: Access Key ID, Secret Access Key and an `https://` address. It shows them once, so keep it open until setup says it works.

No R2? Setup can also use a folder, such as a mounted disk or network share.

## Use

```sh
sudo revive list                    # your backups, and when the next one is due
sudo revive run -force shop         # back up now, before a risky change
sudo revive check                   # test the newest backup of every app again
sudo revive restore shop /root/shop # the newest one, into an empty folder
sudo revive restore shop /root/shop-old myserver/shop/20260101T060000Z.tar.gz # a named one; `list` shows the keys
```

`restore` never writes over an app. To bring one back: restore into a new folder, stop the app, move its old data aside, copy the restored files in with `cp -a`, and start the app.

**The machine died?** Install Revive on the new one, and give setup the **old machine's name**. It finds the old backups, and `restore` works right away.

## Settings

Setup writes `/etc/revive/revive.yml`. Edit it to add an app or change anything; the next run picks it up. Ready-made copies are in [examples/folder.yml](examples/folder.yml) (folder destination) and [examples/r2.yml](examples/r2.yml) (Cloudflare R2); the tests load both, so they stay valid.

```yaml
machine: myserver
to: r2://revive
every: 1d
keep: 14

apps:
  shop:
    path: /var/lib/docker/volumes/shop_storage/_data
  blog:
    path: /srv/blog
    every: 14d
    skip: [cache, "*.log"]
```

| Setting | Default | Meaning |
| --- | --- | --- |
| `machine` | required | This machine's name. Its backups live under it |
| `to` | required | `r2://bucket`, or the full path of a folder |
| `every` | `1d` | Days between backups, and so the most data you can lose |
| `keep` | `14` | How many backups to keep |
| `skip` | none | Files or folders to leave out. Per app only |

`every` and `keep` apply to all apps, or go inside one app for that app alone. The keys are in `/etc/revive/env`, which only root can read.

## Good to know

- **Only SQLite is safe to copy in use.** Revive refuses a folder that holds a running Postgres, MySQL or MongoDB. Have a cron job dump the database to a file, and back up that file's folder.
- **Failures can email you,** through [Resend](https://resend.com). If the whole machine stops, nothing is sent, so look at `sudo revive list` now and then.
- **Backups are not encrypted by Revive.** Keep the bucket private.
- **Machines can share a bucket:** backups are stored as `<machine>/<app>/<date>.tar.gz`. But a key opens its whole bucket, so give a machine you trust less its own.
- **Without systemd,** setup still works, and you run `revive run` once a day with cron.
- **One run at a time.** A second `revive run` while one is going stops with "already in progress" instead of racing its uploads and pruning.
- **Odd files stop a backup.** A symlink, FIFO or other non-regular file inside an app folder is refused; add it to that app's `skip`. The app folder itself may be a symlink, that one is fine.
- **A failed restore leaves the folder empty,** ready to try again: nothing half-restored is left behind, and `restore` still never overwrites existing files.
- **Packing needs room in `$TMPDIR`** (default `/tmp`) for one whole archive at a time, next to wherever the destination is.

## Update or remove

Run the install line again to update; it also refreshes the systemd units for your config. To remove Revive and leave your backups alone:

```sh
sudo systemctl disable --now revive.timer
sudo rm -r /etc/revive /etc/systemd/system/revive.* /usr/local/bin/revive
```

## Develop

`go test ./...` runs everything: the behaviour tests, the stress and edge-case suite (`go test -run TestStress`) and the binary end-to-end tests (`go test -run TestCLI`, which builds the real binary and checks its exit codes). CI also checks `gofmt`, `go vet` and shellcheck.

Benchmarks pack, unpack and check generated fixtures built from seeded filler, so the inputs are identical on every machine; only the timings are yours:

```sh
go test -run '^$' -bench . -benchmem -count=1                       # all six
go test -run '^$' -bench BenchmarkPackSmallApp -benchtime 3x        # one, a few runs
```

| Benchmark | Fixture |
| --- | --- |
| `BenchmarkPackSmallApp` | 200-row database, one 64 KiB upload |
| `BenchmarkPackManyFiles` | 1,000 files of 4 KiB in 10 folders |
| `BenchmarkPackLargeFile` | one 16 MiB file |
| `BenchmarkUnpackSmallApp` | the small app's archive, restored fresh each run |
| `BenchmarkSQLiteFullCheck` | `integrity_check` on a 5,000-row database |
| `BenchmarkParseBackups` | 2,000 backup keys |

Pushing a tag such as `v0.1.0` publishes a release.

[MIT](LICENSE)
