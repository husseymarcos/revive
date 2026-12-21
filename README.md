<p align="center">
  <img src="brand/revive-icon.png" alt="Revive icon: a winking white ghost in a red rescue helmet on sky blue" width="160" />
</p>

<h1 align="center">Revive</h1>

<p align="center">
  <strong>Backs up every app on your server, and proves each backup restores.</strong><br/>
  Go · SQLite · Cloudflare R2 · systemd
</p>

---

One Go binary and a systemd timer. For each app it copies a whole folder, usually a Docker volume, with its databases and uploads, to Cloudflare R2. It then downloads the copy, restores it in a temporary folder and checks every file. Only after that does it delete old backups.

## Add a machine

Any Linux server (x86-64 or ARM) with systemd that you reach over SSH, as root or as a user with passwordless sudo.

1. **Describe it.** Copy [`deploy/revive.example.yml`](deploy/revive.example.yml) to `machines/<ssh host>.yml`, then name the machine and list its apps:

    ```yaml
    machine: myserver
    to: r2://revive
    every: 14d
    apps:
      myapp:
        path: /var/lib/docker/volumes/myapp_storage/_data
    ```

2. **Install.** Run `deploy/install.sh <ssh host>`. The first run creates `/etc/revive/env` on the server and stops.
3. **Fill in the keys** in that file (see [R2](#r2)). `ALERT_FROM` must be an address on a domain verified in Resend.
4. **Install again.** It checks that the keys can list the bucket, then turns the timer on.
5. **Take the first backup:** `systemctl start revive`, then `journalctl -u revive`.

To add an app or change a setting, edit the machine's file and run `deploy/install.sh` again. SQLite databases are found by their content, so there is no need to list them.

**Without systemd** (macOS, Alpine): build with `go build`, and have cron or launchd run `revive -config <file> run` once a day with the keys in its environment.

## R2

The config says which bucket, and the keys stay on the server, never in Git.

1. In the Cloudflare dashboard, open R2 and create a bucket called `revive`.
2. In R2's API tokens, create one with **Object Read & Write**, limited to that bucket.
3. Copy three values into `/etc/revive/env`:

| Variable | Where it is |
| --- | --- |
| `R2_ACCOUNT_ID` | the account ID on the R2 overview page |
| `R2_ACCESS_KEY_ID` | shown when the token is created |
| `R2_SECRET_ACCESS_KEY` | shown once, when the token is created |

Backups are stored as `<machine>/<app>/<date>.tar.gz`, so machines can share a bucket:

```
revive/
  bulbasaur/bulto/20261221T060000Z.tar.gz
  myserver/myapp/20261222T060000Z.tar.gz
```

**A key opens its whole bucket.** Machines that share one can read and delete each other's backups. Give a machine its own bucket and key if you trust it less, or if it belongs to a client.

## Settings

| Setting | Default | Meaning |
| --- | --- | --- |
| `machine` | required | This machine's name, the first part of every backup's name |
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

## Commands

On the server, load the keys first with `set -a; . /etc/revive/env; set +a`.

```sh
revive list                        # backups, and when the next one is due
revive run -force bulto            # back up now, before a risky change
revive check                       # test the newest backup of every app
revive restore bulto /root/bulto   # the newest one, into an empty folder
```

`restore` never writes over a live volume. To bring an app back: restore into a new folder, stop the app, move the volume's contents aside, copy the restored files in with `cp -a`, and start the app.

## Replace a dead machine

Rename its file in `machines/` to the new SSH host and **keep the `machine:` name inside**, so the new server finds the old backups. Install, but before starting the apps, restore each one and copy it into its volume.

## Good to know

- **Apps keep running.** SQLite's backup API takes a consistent copy of a database in use. Databases are copied before the other files, so an upload that a row mentions is normally in the same backup.
- **Failures send an email,** through Resend. If the timer or the whole server stops, nothing is sent: look at `revive list` now and then.
- **R2 only.** Files that an app already keeps in its own R2 bucket are not copied.
- **Backups are not encrypted by Revive.** They hold the apps' user data, so keep the bucket private.

## Test

```sh
go vet ./... && go test ./...
```
