<p align="center">
  <img src="brand/revive-icon.png" alt="Revive icon: a winking white ghost in a red rescue helmet on sky blue" width="160" />
</p>

<h1 align="center">Revive</h1>

<p align="center">
  <strong>Backs up every app on bulbasaur, and proves each backup restores.</strong><br/>
  Go · SQLite · Cloudflare R2 · systemd
</p>

---

One Go binary and a systemd timer. For each app it copies the whole Docker volume, databases and uploads, to Cloudflare R2. It then downloads the copy, restores it in a temporary folder and checks every file. Only after that does it delete old backups.

## Add an app

Two lines in [`deploy/revive.yml`](deploy/revive.yml), then run `deploy/install.sh`:

```yaml
apps:
  myapp:
    path: /var/lib/docker/volumes/myapp_storage/_data
```

SQLite databases are found by their content, so there is no need to list them.

## Settings

| Setting | Default | Meaning |
| --- | --- | --- |
| `to` | required | `r2://bucket`, or an absolute path to a local folder |
| `every` | `14d` | Days between backups, from `1d` up |
| `keep` | `6` | How many backups to keep |
| `skip` | none | Files or folders to leave out, such as caches. Per app only |

`every` and `keep` go at the top for all apps, or inside an app for that one:

```yaml
every: 14d
apps:
  myapp:
    path: /var/lib/docker/volumes/myapp_storage/_data
    every: 10d
```

The timer asks once a day which apps are due. A failed backup is tried again the next day.

**The interval is how much you can lose.** With `14d`, a dead disk costs up to 14 days of data.

## Install

1. In Cloudflare, create an R2 bucket called `revive`, and an API token with **Object Read & Write** on that bucket only.
2. Run `deploy/install.sh`. The first run creates `/etc/revive/env` on the server and stops.
3. Fill in that file. `ALERT_FROM` must be an address on a domain verified in Resend.
4. Run `deploy/install.sh` again. It checks that the keys can list the bucket, then turns the timer on.
5. Take the first backup: `systemctl start revive`, then `journalctl -u revive`.

## Commands

On the server, load the keys first with `set -a; . /etc/revive/env; set +a`.

```sh
revive list                        # backups, and when the next one is due
revive run -force bulto            # back up now, before a risky change
revive check                       # test the newest backup of every app
revive restore bulto /root/bulto   # the newest one, into an empty folder
```

`restore` never writes over a live volume. To bring an app back: restore into a new folder, stop the app, move the volume's contents aside, copy the restored files in with `cp -a`, and start the app.

## Good to know

- **Apps keep running.** SQLite's backup API takes a consistent copy of a database in use. Databases are copied before the other files, so an upload that a row mentions is normally in the same backup.
- **Failures send an email,** through Resend. If the timer or the whole server stops, nothing is sent: look at `revive list` now and then.
- **R2 only.** Files that an app already keeps in its own R2 bucket are not copied.
- **Backups are not encrypted by Revive.** They hold the apps' user data, so keep the bucket private.

## Test

```sh
go vet ./... && go test ./...
```
