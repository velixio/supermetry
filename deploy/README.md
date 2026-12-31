# Deploy Supermetry

Supermetry is one binary backed by PostgreSQL. The installer is the recommended
path; the manual paths below are available when you need complete control.

## Install with the installer

If Supermetry already runs here, see [Upgrade](#upgrade). A checkout and an
installer folder called `supermetry` can share data even in different directories.

In Docker mode, the installer generates a Compose file with the database included. For a
[checkout](#docker-compose-by-hand), edit the root `.env` and use `--profile bundled-db` for that database.

- For a local test on Linux or macOS, use the command below with the Compose plugin.
  The service listens on loopback only.
  For a remote test, run `ssh -L 8787:127.0.0.1:8787 user@server` on your computer.
- For public access, use your HTTPS address for `--base-url` and configure a
  [reverse proxy](#reverse-proxy) before opening the setup link.
- With `~/supermetry`, update manually. For dashboard updates, use
  `--dir /opt/supermetry` on Linux with downloaded images. The host needs
  root or `sudo`, systemd and `pg_restore` 18 or newer.

```sh
curl -fsSL https://github.com/velixio/supermetry/releases/latest/download/install.sh | sh -s -- --mode docker --dir ~/supermetry --base-url http://localhost:8787 --yes
```

To answer questions instead, run it without flags:

```sh
curl -fsSL https://github.com/velixio/supermetry/releases/latest/download/install.sh | sh
```

Windows PowerShell:

```powershell
irm https://github.com/velixio/supermetry/releases/latest/download/install.ps1 | iex
```

It asks for the mode (binary or Docker, if Docker is installed), listen address,
public URL and reverse proxy, and for the PostgreSQL connection in binary mode.
The proxy defaults to none.

Listen on `127.0.0.1:PORT`, the default, with a reverse proxy in front, or on
`0.0.0.0:PORT`, which opens the port on every network interface. Without HTTPS,
passwords then cross the network unencrypted. A single LAN address is not
supported. Docker's published ports bypass `ufw`.

What each choice needs:

| | Needs |
|---|---|
| `--mode docker` with your own `--dir` | Docker with the Compose plugin |
| `--mode docker` in `/opt/supermetry`, the default on Linux | Also root or `sudo`, systemd, and `pg_restore` 18 or newer on the host. This allows updates from the dashboard. |
| `--mode binary` on Linux | Root or `sudo`, systemd, PostgreSQL 14 or newer with an empty database (18 is what CI tests), and `pg_dump` and `pg_restore` of the server's major version or newer |

On macOS and Windows, use Docker mode. Binary mode there only writes a `.env`
file: download the program from the
[latest release](https://github.com/velixio/supermetry/releases/latest) and
start it in the folder that holds that file.

Binary archives are published for Linux, macOS and Windows on amd64 and arm64.
Linux also has armv6 and armv7 archives for 32-bit Raspberry Pi systems. The
installer selects armv6 for Pi 1 and original Pi Zero-class systems, armv7 for
32-bit Pi 2 and later systems, and arm64 when the Pi runs a 64-bit OS. Docker
images support Linux amd64 and arm64.

For unattended use, pass `--yes` and every required value. Available flags are:

- `--mode docker|binary`
- `--base-url`
- `--database-url`, or `--db-host`, `--db-port`, `--db-user`, `--db-password`, `--db-name`, and `--db-sslmode`
- `--listen`
- `--proxy nginx|caddy|none`
- `--image download|build`
- `--dir`
- `--replace-compose`, which replaces a `docker-compose.yml` you edited (not in 0.1.37; see [Upgrade](#upgrade))
- `--dry-run`, which prints the plan without applying it. Supply the same values as for `--yes`. The shell script still downloads, verifies, extracts and runs the installer.
- `--yes`

For example, to see what a binary install would do:

```sh
curl -fsSL https://github.com/velixio/supermetry/releases/latest/download/install.sh | sh -s -- --mode binary --database-url postgres://supermetry:CHANGE_ME@127.0.0.1:5432/supermetry --base-url https://analytics.example.com --dry-run
```

With `--yes`, omitted required values and a failed database check are errors.
Without a TTY, the piped shell installer also requires `--yes`. The binary path
tests PostgreSQL before it writes files or creates a user or service.

## Create the first account

Until an account exists, Supermetry prints a one-time setup link in its log, and
the sign-in page shows how to find it. Open the link and create the admin
account. Setup normally signs you in. If the sign-in page appears,
use the account you just created. Each restart replaces the setup link.
If the page cannot check whether setup is available, choose **Try again** on
the same page once the server is reachable.
If the link starts with `http://localhost:8787` and Supermetry is on a remote
server, run `ssh -L 8787:127.0.0.1:8787 user@server` on your computer and keep it
open while you use the link.

Binary install:

```sh
sudo journalctl -u supermetry -o cat | grep 'setup?token=' | tail -n 1
```

Docker, from the folder that holds `docker-compose.yml` (`/opt/supermetry`, your
own `--dir`, or `deploy` in a checkout). Leave out `sudo` if you installed without it:

```sh
sudo docker compose logs --no-log-prefix supermetry | grep 'setup?token=' | tail -n 1
```

On macOS:

```sh
docker compose logs --no-log-prefix supermetry | grep 'setup?token=' | tail -n 1
```

On Windows, in PowerShell:

```powershell
docker compose logs --no-log-prefix supermetry | Select-String -SimpleMatch 'setup?token=' | Select-Object -Last 1
```

## Docker Compose by hand

Use this or the installer on one machine, not both. A checkout and an installer
folder named `supermetry` share the same Compose project and data volumes.

From a repository checkout, copy and edit the example configuration:

```sh
cp .env.example .env
${EDITOR:-vi} .env
```

Set `SUPERMETRY_SECRET_KEY` (`openssl rand -base64 32`), and `SUPERMETRY_BASE_URL`
if people will not open Supermetry at `http://localhost:8787`. Then choose a database.

**Included `postgres:18-alpine`:** set `POSTGRES_PASSWORD` (`openssl rand -hex 32`),
leave `SUPERMETRY_DATABASE_URL` commented out, and run the command below. If you
leave the password empty, it is `supermetry`. PostgreSQL stores it on the first
start, so changing only `.env` later breaks the connection.

```sh
docker compose -f deploy/docker-compose.yml --profile bundled-db up -d
```

**Your own PostgreSQL:** set `SUPERMETRY_DATABASE_URL` and run:

```sh
docker compose -f deploy/docker-compose.yml up -d
```

Inside the container, `localhost` is the container itself. Use
`host.docker.internal` to reach PostgreSQL on the Docker host. The database must
accept connections from the Docker network.

The first start downloads the latest release. Later starts reuse that image until
you [upgrade](#from-a-checkout). To choose a release, put `SUPERMETRY_VERSION=0.1.37`
in front of the command (`.env` is not read for this). To build the checkout instead, add `--build`; this needs the
Docker buildx plugin. If you have been building newer code than the latest
release, keep using `--build`: an older release does not notice that a newer
build has already changed the database.

The database is not published outside the Compose network. Application data is
stored in `supermetry_supermetry-data`; PostgreSQL data is stored in
`supermetry_postgres-data`. The application binds to `127.0.0.1:8787` by
default.

## Binary and systemd by hand

Install PostgreSQL first and create a dedicated database:

```sh
sudo -u postgres createuser --pwprompt supermetry
sudo -u postgres createdb --owner supermetry supermetry
```

From an extracted Linux release archive, install the user, directories, binary, and
unit. The paths are the ones the installer uses, so you can switch to it later:

```sh
VERSION=0.1.37    # the release you extracted
getent group supermetry >/dev/null || sudo groupadd --system supermetry
getent passwd supermetry >/dev/null || sudo useradd --system --gid supermetry --home-dir /var/lib/supermetry --shell /usr/sbin/nologin supermetry
sudo install -d -m 0750 -o root -g supermetry /etc/supermetry
sudo install -d -m 0700 -o supermetry -g supermetry /var/lib/supermetry
sudo install -D -m 0755 supermetry "/opt/supermetry/versions/$VERSION/supermetry"
sudo ln -sfn "/opt/supermetry/versions/$VERSION" /opt/supermetry/current
sudo install -m 0644 supermetry.service /etc/systemd/system/supermetry.service
sudoedit /etc/supermetry/supermetry.env
sudo chown root:supermetry /etc/supermetry/supermetry.env
sudo chmod 0640 /etc/supermetry/supermetry.env
```

Set `SUPERMETRY_DATABASE_URL`, `SUPERMETRY_SECRET_KEY`,
`SUPERMETRY_BASE_URL`, and `SUPERMETRY_LISTEN` in the environment file. Put
comments on their own line: after a value, they become part of it. Generate a
secret with:

```sh
openssl rand -base64 32
```

The unit runs `/opt/supermetry/current/supermetry` as the user `supermetry` and
stores writable data in `/var/lib/supermetry`. Start it, then
[create the first account](#create-the-first-account):

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now supermetry
```

## Kubernetes (Helm)

The chart in [`deploy/helm/supermetry`](helm/supermetry) runs Supermetry with a
bundled PostgreSQL 18 StatefulSet by default, or with an external database:

```sh
helm install supermetry deploy/helm/supermetry --namespace supermetry --create-namespace \
  --set ingress.enabled=true --set ingress.className=nginx \
  --set 'ingress.hosts[0].host=analytics.example.com' --set 'ingress.hosts[0].paths[0].path=/' \
  --set 'ingress.tls[0].secretName=supermetry-tls' --set 'ingress.tls[0].hosts[0]=analytics.example.com'
kubectl -n supermetry logs deploy/supermetry | grep 'setup?token='
```

See the [chart README](helm/supermetry/README.md) for external databases,
secrets, storage and the full list of values.

## One-click deploy

[![Deploy to Render](https://render.com/images/deploy-to-render-button.svg)](https://render.com/deploy?repo=https://github.com/velixio/supermetry)
[![Deploy to DigitalOcean](https://www.deploytodo.com/do-btn-blue.svg)](https://cloud.digitalocean.com/apps/new?repo=https://github.com/velixio/supermetry/tree/main)

Each template runs the published image `ghcr.io/velixio/supermetry` with a managed PostgreSQL database, health
checks on `/healthz`, a generated or prompted `SUPERMETRY_SECRET_KEY`, and one
instance. Live sessions are kept in memory, so never scale Supermetry to more
than one instance. After the first deploy, find the one-time
`<base URL>/setup?token=...` link in the service logs and open it to create the
admin account. Back up the secret key: without it, TOTP and notification
secrets cannot be decrypted.

Platform load balancers forward the visitor address in `X-Forwarded-For`.
Supermetry only reads it from trusted proxies (`SUPERMETRY_TRUSTED_PROXIES`,
private ranges by default). If the dashboard shows one location for everyone,
set `SUPERMETRY_INGEST_DIAG=1` temporarily and check `peer_trusted`. The log
shows address classes only. Get the proxy address from your platform.

### Railway

There is no one-click template yet. Follow
[deploy/railway/README.md](railway/README.md) to set it up by hand: it adds a
PostgreSQL service, a volume at `/data`, and these references: `SUPERMETRY_DATABASE_URL=${{Postgres.DATABASE_URL}}`,
`SUPERMETRY_BASE_URL=https://${{RAILWAY_PUBLIC_DOMAIN}}` and a generated
`SUPERMETRY_SECRET_KEY`. Trust Railway's proxy range `100.64.0.0/10` and
run as root (`RAILWAY_RUN_UID=0`) because Railway volumes are root-owned.
[`railway.json`](../railway.json) holds the build and deploy settings for
services created from the repository.

### Render

[`render.yaml`](../render.yaml) is a Blueprint for a `starter` web service from
the published image, a 5 GB disk at `/data`, and a PostgreSQL 18
`basic-256mb` database. Render generates `SUPERMETRY_SECRET_KEY` (a base64
256-bit value, the required format) and prompts for `SUPERMETRY_BASE_URL`:
enter the service URL, for example `https://supermetry.onrender.com`, or your
custom domain. If the onrender.com name differs after creation, update the
variable and redeploy. Disks need a paid instance type. If startup fails with
`permission denied` under `/data`, the disk is not writable by uid 65532;
remove the disk and store replays in S3 (`SUPERMETRY_REPLAY_S3_URL`) instead.

### DigitalOcean App Platform

[`.do/deploy.template.yaml`](../.do/deploy.template.yaml) creates a service from
the GHCR image with a dev PostgreSQL database (`${db.DATABASE_URL}`) and
`SUPERMETRY_BASE_URL=${APP_URL}`. App Platform cannot generate secrets: enter
`SUPERMETRY_SECRET_KEY` yourself (`openssl rand -base64 32`). Use a managed
production database for real traffic.

App Platform has no persistent disks, so `/data` is reset on every deploy and
restart. Analytics data is unaffected (it lives in PostgreSQL), but on-disk
session replays are lost and MaxMind GeoIP files are downloaded again. If you
enable replay, store it in Spaces with `SUPERMETRY_REPLAY_S3_URL`
(see [Session replay](#session-replay)). App Platform routes through Cloudflare;
if visitor locations are wrong, check client IPs as described above.

### Coolify

[`coolify/docker-compose.yml`](coolify/docker-compose.yml) is a Coolify service
template. In Coolify, create a resource with **Docker Compose Empty**, paste
the file, and deploy. Coolify fills the magic variables: the public URL
(`SERVICE_URL_SUPERMETRY_8787`), a base64 secret key
(`SERVICE_REALBASE64_32_SUPERMETRY`) and the PostgreSQL 18 credentials. Set a
domain on the `supermetry` service before deploying, or change
`SUPERMETRY_BASE_URL` afterwards to the domain you use.

The template lists only the settings it needs. Add others, for example those for
[single sign-on](../docs/guide/single-sign-on.md), under **Environment Variables**
of the resource and restart it: Coolify passes every variable there to the
container. Versions before 4.0.0-beta.445 may not; add a line such as
`- SUPERMETRY_OIDC_ISSUER=${SUPERMETRY_OIDC_ISSUER}` to the compose file there.

## Manage the service

Binary install:

```sh
sudo systemctl start supermetry
sudo systemctl stop supermetry
sudo systemctl restart supermetry
sudo systemctl enable supermetry
sudo systemctl disable supermetry
sudo systemctl status supermetry
sudo journalctl -u supermetry -f
```

Docker (use your own `--dir`, with `sudo` for `/opt/supermetry`):

```sh
docker compose --project-directory ~/supermetry up -d                 # start, or apply changes to .env
docker compose --project-directory ~/supermetry restart supermetry
docker compose --project-directory ~/supermetry stop
docker compose --project-directory ~/supermetry logs -f supermetry
```

Installs made with 0.1.37 or older do not start again by themselves, for example
after a reboot. Run `up -d` then, until you upgrade.

## Email (SMTP), optional

Setup and sign-in work without email. Share invitation links privately.
For password recovery, run `supermetry user reset-password --email EMAIL --print`
and give the link only to the account owner. Email delivery of invitations,
reset links, alerts and reports needs a mail server.

To configure it in the app, sign in as an instance admin, open Instance admin, then Email (SMTP),
fill in the form and use Send test email. No restart is needed. If you prefer
files, edit the install's `.env` file and fill in `SUPERMETRY_SMTP_HOST`,
`SUPERMETRY_SMTP_PORT`, `SUPERMETRY_SMTP_USER`, `SUPERMETRY_SMTP_PASS`, and
`SUPERMETRY_SMTP_FROM`. `SUPERMETRY_SMTP_TLS` is `starttls` by default; use
`implicit` for port 465. When `SUPERMETRY_SMTP_HOST` is set it wins over the
app's settings. Then restart Supermetry:

```sh
sudoedit /etc/supermetry/supermetry.env
sudo systemctl restart supermetry
```

For Docker, edit `.env` in the install directory and run `up -d` there. `restart`
does not read `.env` again:

```sh
${EDITOR:-vi} .env
docker compose up -d supermetry
```

## Upgrade

**With several servers sharing a database**, stop all servers running 0.2.4 or older before
starting the new version if you have used more than one storage for recordings. While an old
server runs, its cleanup misses copies in previous storages and can erase the only record of
which files to delete.

1. [Back up the database](#backup-and-restore) and copy the settings file, which
   holds the secret key.

   Binary install:

   ```sh
   sudo cp -p /etc/supermetry/supermetry.env ~/supermetry.env.$(date +%Y%m%d-%H%M%S)
   ```

   Docker, from the install directory. Leave out `sudo` if you installed without it:

   ```sh
   sudo cp -p .env ~/supermetry-docker.env.$(date +%Y%m%d-%H%M%S)
   sudo cp -p docker-compose.yml ~/docker-compose.yml.$(date +%Y%m%d-%H%M%S)
   ```

2. Check the version of the
   [latest release](https://github.com/velixio/supermetry/releases/latest). **If it is
   0.1.37 or older**, its installer replaces your files and keeps only the secret key
   and the Docker database password:

   - If you edited `docker-compose.yml`, do not use this installer. Change the version
     in the `image:` line, then run `docker compose pull` and `docker compose up -d`.
   - It does not suggest your current settings. Have the copy open, choose the install
     mode you use now, and answer `y` to replace the files.
   - Afterwards, put the whole settings file back from your copy. Then run
     `sudo systemctl restart supermetry` or, for Docker, `docker compose up -d`.
     Without the restart, a binary install keeps running the old version.

3. Run the installer again with `sudo sh`, so that it can read the settings file.
   Binary install, or Docker in `/opt/supermetry`:

   ```sh
   curl -fsSL https://github.com/velixio/supermetry/releases/latest/download/install.sh | sudo sh
   ```

   Choose the install mode you use now; Enter selects `binary`, also on a Docker
   install. If the installer offers settings from an `.env` file in the current folder,
   answer `n`: they would replace your database address. Answer `y` to update the files.

   Docker in your own directory: use the install command with the same `--dir` and
   `--listen`, and the `SUPERMETRY_BASE_URL` that is in `.env` now. Use `sh` without
   `sudo` if you installed that way. On Windows, run the PowerShell command again.

4. Open Supermetry and check that it works. Database migrations run at startup.

Newer installers keep your settings and comments; only values you give in that run
change. They also:

- save the previous settings file next to the new one with a dated name, such as
  `supermetry.env.bak-20261222-125113`, and never overwrite or delete a backup.
- stop before any change if you edited `docker-compose.yml`, and show the `image:` line
  to set if you want to keep your edits. With `--replace-compose` they replace the
  file and save your version next to it. Edits to `supermetry.service` are
  saved but not carried over; use `sudo systemctl edit supermetry` for those.
- stop without changing anything if the settings file cannot be read, or is missing
  on a server that was already used. Do not restart or remove the running service or
  container until you have the original key; the installer lists where it may be.
- name the previous version and the backups when the new version does not start.
  Going back is not always safe, because the new version may have changed the
  database: see [Go back to the previous version](#go-back-to-the-previous-version).

### Go back to the previous version

**From 0.3.7 to 0.3.6 you need no backup** and there is nothing to do first. Leave the column added by
migration 0361 in place: 0.3.6 ignores it. Saved issue views open in the default order, and the order
saved with each view returns after you upgrade again. Use the commands below with `0.3.6` in place of `0.2.0`.
If you need to restore a backup made with 0.3.7, use 0.3.7 for the restore.

**From 0.3.6 to 0.3.5 you need no backup** and there is nothing to do first. 0.3.6 does not change
the structure of the database. Older ingest keys that 0.3.6 has already saved in full stay copyable;
0.3.5 does not save any more of them. Use the commands below with `0.3.5` in place of `0.2.0`.

**From 0.3.5 to 0.3.4**, leave the optional column added by migration 0360 in place.
Version 0.3.4 ignores it and continues to check ingest keys by hash. Use the commands below
with `0.3.4` in place of `0.2.0`. Reload open dashboards before managing keys. Version 0.3.4
shows only prefixes in the key list. Save any keys issued on 0.3.4 when you create them.
If you need to restore a backup made with 0.3.5 or 0.3.6, use that version for the restore.

**From 0.3.4 to 0.3.3**, no database restore is needed. Version 0.3.3 does not recognize dedicated
MCP keys. Assistants using them will lose access until you upgrade again. Use the commands below
with `0.3.3` in place of `0.2.0`.

**From 0.3.3 to 0.3.2 you need no backup** and there is nothing to do first. 0.3.3 does not change
the structure of the database. Use the commands below with `0.3.2` in place of `0.2.0`.

**From 0.3.2 to 0.3.1 you need no backup** and there is nothing to do first. 0.3.2 does not change
the structure of the database. Afterwards, reload dashboards that are still open in a browser. Use the
commands below with `0.3.1` in place of `0.2.0`.

**From 0.3.1 to 0.3.0 you need no backup** and there is nothing to do first. 0.3.1 does not change
the structure of the database, and everything recorded since the update stays. Visits to real
projects can again be split in two while someone watches a demo project. Afterwards, reload dashboards
that are still open in a browser: until then, **Retention** shows an error. If the page for a new
funnel is empty after that, open **Funnels** in the menu again. Use the commands below with `0.3.0` in place of `0.2.0`.

**From 0.3.7, 0.3.6, 0.3.5, 0.3.4, 0.3.3, 0.3.2, 0.3.1 or 0.3.0 to 0.2.4 or older**, stop writes and changes to settings on every server.
Use the new binary for these checks before starting any older server, even by hand.

1. Run `supermetry detail-removal pause` and `supermetry detail-removal status`. The line
   **Days with only totals in the whole database** also counts projects in the trash, which can be
   restored later. If it says `0 cannot`, run `supermetry detail-removal unmark PROJECT` for each
   project with marked days, also for those in the trash. Check the status again: the line must say
   `0 can be unmarked, 0 cannot`.
2. If it names even one day that cannot be unmarked, the only way back is to restore a database backup
   from before the marks. **Everything recorded after that backup is then missing.** Restore it into a
   new, empty database and keep the present one, as described below under **For other versions**.
   For a backup made with 0.3.0 through 0.3.7, use the version that made the backup to restore it.
   Switch to the older version only after the restore succeeds.
   Supermetry backups never include recordings.
3. Even without marks, finish any storage move and check **Replay storage**. Resolve outstanding
   deletions and make sure no copies still need cleanup in previous storages. Version 0.2.4 and
   older know neither the list nor the queue. Their cleanup misses those copies and saving
   settings can lose deletion instructions. Keep 0.3.0 until this work is done.

Without marks and without outstanding deletions you need no backup, and everything recorded since the
update stays. Use the commands below with `0.2.4` in place of `0.2.0`. To go further back than 0.2.4,
also do what the sections below say for each version on the way.

The database keeps the structure of 0.3.0. So 0.2.4 and older refuse to restore a backup that you make
after going back: keep the program or image of 0.3.0 and use it for `restore`. When you update again
later, the deletion of visit details stays paused until you run `supermetry detail-removal continue`,
and once more with the project for each project that you unmarked.

**From 0.2.4 to 0.2.3 you need no backup** and there is nothing to do first. 0.2.4 does not change
the structure of the database, and everything recorded since the update stays. What 0.2.4 has
corrected is again as it was, also for data that 0.2.3 works on in the meantime: for example, late
transactions and hours with a clock change can be missing in the totals of App Monitoring. Use the commands below with `0.2.3` in place of `0.2.0`.

**From 0.2.3 to 0.2.2 you need no backup.** 0.2.3 does not change the structure of the database, and
everything recorded since the update stays. If `SUPERMETRY_TRUSTED_PROXIES` in your settings is
`docker-gateway`, set it to `127.0.0.1` first: 0.2.2 does not start with it. Use the commands below
with `0.2.2` in place of `0.2.0`.

**From 0.2.2 to 0.2.1 you need no backup** and there is nothing to do first. 0.2.2 does not change
the structure of the database, and everything recorded since the update stays. Shared dashboards
leave out the names of goals again. Use the commands below with `0.2.1` in place of `0.2.0`.

**From 0.2.4, 0.2.3, 0.2.2 or 0.2.1 to 0.2.0 you need no backup either,** because none of them changes the structure
of the database. Everything recorded since the update stays. What 0.2.1 has corrected is again as
it was, so do this first:

- **Projects with the consent setting Never record:** switch session replay off in the replay
  settings of these projects. 0.2.0 records their visitors otherwise. Do the same for projects
  whose pages use `data-replay="never"`, or call `supermetry.optIn()` where consent is required.
- **If you are moving recordings to another storage, wait until the move has ended.** 0.2.0 deletes
  each old file without reading the new one back. The page **Replay storage** in the
  settings of the organization no longer shows **Old storage** then, or says there only that
  files were left. If it says that the old storage refuses deletions or cannot be used, or names
  files that could not be moved, waiting does not help: follow what the page says first.

With Docker, open a root shell with `sudo -i` and go to the install directory, for example
`cd /opt/supermetry`. Leave out the root shell if you installed without `sudo`. Put the previous
`docker-compose.yml` back:

- If you made a copy before the update, copy it over `docker-compose.yml`.
- After an update from the dashboard, the updater has one. The newest file is that of the last
  update; put its number in place of `NUMBER`. If you updated with the installer, do not use
  these files: they are from earlier updates.

  ```sh
  ls -lt /var/lib/supermetry-updater/jobs/*.compose.previous
  cp /var/lib/supermetry-updater/jobs/NUMBER.compose.previous docker-compose.yml
  ```

- Without a copy, change only the `image:` line of Supermetry in `docker-compose.yml` to
  `image: ghcr.io/velixio/supermetry:0.2.0`. Before the next update from the dashboard, run
  the installer once: the updater does not replace a version, only a digest.

Check the version before you start it. This must print `supermetry 0.2.0`. If it does not, do not
start it, and change the `image:` line as described above instead:

```sh
docker compose run --rm --no-deps supermetry version
```

Then start 0.2.0:

```sh
docker compose up -d supermetry
```

On a binary install, run this as root. It must print `supermetry 0.2.0` first. If it does not,
nothing was changed:

```sh
OLD=$(ls -d /opt/supermetry/versions/0.2.0 /opt/supermetry/versions/v0.2.0 2>/dev/null | head -n 1)
"$OLD/supermetry" version &&
  systemctl stop supermetry &&
  ln -sfn "$OLD" /opt/supermetry/current &&
  systemctl start supermetry
```

For other versions:

Restore the backup that you made before the update into a **new, empty database**.
**Do not restore it over the database that the new version has used:** 0.1.39 and older
versions delete events there and then stop with an error, and the new version does not start
on what is left. Everything recorded after the backup stays only in the database that you
set aside.

If an update from the dashboard stopped, use the steps for
[Docker](#docker-when-an-update-stops-after-changing-the-database) or for the
[binary install](#binary-install-when-an-update-stops-after-changing-the-database) instead:
they use the backup of the updater.

The settings file with the secret key and the recordings stay where they are. Go on only
if the command before worked.

**These commands are for a database and a role named `supermetry`, in the PostgreSQL
container of the Compose file or on the same server.** `restore` writes to the database in
`SUPERMETRY_DATABASE_URL`. If that names another server or database, create a new, empty
database there, put its address in the settings file, and leave out the `psql` commands.

**Docker**, from the folder that holds `docker-compose.yml`. If you installed with `sudo`,
open a root shell with `sudo -i` and go to that folder first. Replace `backup-DATE.tar.gz`
with the name of your backup:

```sh
ls -l backup-DATE.tar.gz &&
  docker compose stop supermetry &&
  docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U supermetry -d postgres \
    -c 'ALTER DATABASE supermetry RENAME TO supermetry_before' \
    -c 'CREATE DATABASE supermetry'
```

Set the Supermetry `image:` in `docker-compose.yml` to the version that made the backup.
For example, to restore a 0.3.4 backup before going back to 0.2.4, use
`image: ghcr.io/velixio/supermetry:0.3.4` for this step. Restore only into an empty database.

```sh
docker compose run --rm -T --no-deps --entrypoint sh supermetry -c '
  cat > /tmp/backup.tar.gz
  password=$(printf %s "${POSTGRES_PASSWORD:-supermetry}" | od -An -v -tx1 | tr -d "\n" | tr " " %)
  export SUPERMETRY_DATABASE_URL="${SUPERMETRY_DATABASE_URL:-postgres://${POSTGRES_USER:-supermetry}:$password@postgres:5432/${POSTGRES_DB:-supermetry}?sslmode=disable}"
  tables=$(psql "$SUPERMETRY_DATABASE_URL" -XAtc "SELECT count(*) FROM pg_stat_user_tables")
  if [ "$tables" = 0 ]; then
    /supermetry restore /tmp/backup.tar.gz --yes
  else
    echo "Not restored: the database is not empty, or it does not answer."
  fi' < backup-DATE.tar.gz
```

Only after you see `Restore completed`, set `image:` to the version you want to run
(for example, `ghcr.io/velixio/supermetry:0.2.4`) and run `docker compose up -d supermetry`.

**Binary install.** Open a root shell with `sudo -i`. Replace `0.1.39` with your previous
version (`ls /opt/supermetry/versions` lists them) and `/PATH/FILE` with your backup.
If the backup was made by a different version, replace `RESTORE=$OLD` with that version,
for example `RESTORE=0.3.4`. Both binaries must be installed.

```sh
BACKUP=/PATH/FILE
OLD=0.1.39
RESTORE=$OLD
cd / && "/opt/supermetry/versions/$RESTORE/supermetry" version && ls "$BACKUP" && "/opt/supermetry/versions/$OLD/supermetry" version &&
  systemctl stop supermetry &&
  sudo -u postgres psql -v ON_ERROR_STOP=1 -d postgres \
    -c 'ALTER DATABASE supermetry RENAME TO supermetry_before' \
    -c 'CREATE DATABASE supermetry OWNER supermetry' &&
  ln -sfn "/opt/supermetry/versions/$RESTORE" /opt/supermetry/current &&
  echo 'Ready to restore'
```

Only if you see `Ready to restore`, run the block under "Restore the backup" in the
[binary install steps](#binary-install-when-an-update-stops-after-changing-the-database),
in the same shell. It restores only into an empty database. Only if you see
`Restore completed`, switch to the target version and start it in the same shell.

```sh
ln -sfn "/opt/supermetry/versions/$OLD" /opt/supermetry/current &&
  systemctl start supermetry
```

**To update again later,** the first press of the update button on 0.1.39 can do nothing and
show the result of the earlier update. Press it again, or run the installer. With Docker and
our installer, run the installer.

**If a step fails, do not delete `supermetry_before`:** it is the only copy of the updated
data. If the database was already renamed, do not rename it again; remove the cause and go
on with the step that failed. If `supermetry_before` was there before you began, give it
another name first.

**Helm, Coolify, Railway and others:** we have not tried these steps there. The order is
the same: stop Supermetry, use a new, empty database, restore with the version that made
the backup, then start the target version.

**If you raised the retention period of the recordings after the backup,** the older, shorter
one applies again. Check it before the first start, as described in
[Backup and restore](#backup-and-restore).

When everything works and you need nothing more from the updated database, delete it as in
[When PostgreSQL cannot keep enough locks](#when-postgresql-cannot-keep-enough-locks).

### Docker: update from the dashboard

On Linux, the installer sets up dashboard updates for downloaded images in
`/opt/supermetry`. Open **Instance administration → System
update**. The installer writes the image by the digest in the signed release manifest,
and the updater replaces only that `image:` line. It makes a database backup first.

If the connection drops when you start an update, leave **System update** open.
The dashboard checks the status again and shows the running job when the server
responds. You do not need to start the update again.

- **Installed with 0.1.39 or older:** run the installer once, as in step 3 above. From
  then on, dashboard updates work. Your settings and data stay.
- **Changes to `docker-compose.yml`** are kept. The update stops before any change if
  the `image:` line has a version instead of a digest, or if there is another Compose
  file, such as `docker-compose.override.yml` or one named by `COMPOSE_FILE` in `.env`.
- **The new version does not start:** the previous version starts again, as long as the
  database has not been changed.
- **The new version has already changed the database:** the previous version cannot use
  it safely. The updater leaves Supermetry stopped and keeps the backup. See the next
  section.
- **The server restarts during an update:** if Supermetry was still running, the update
  ends and nothing is changed; start it again. If Supermetry was already stopped, the
  updater starts the previous version, or the new one if that was already in place.
- **Docker or the database does not answer after the stop:** the updater tries for up to
  30 minutes to start the previous version, and says in its log what it waits for. A
  restart of the server begins the 30 minutes again.
- **The new version needs long to start,** for example because it converts the database:
  it has up to 30 minutes of its own.
- **You step in during an update:** the updater leaves alone what you install or start
  meanwhile. If you start the previous container yourself, `docker-compose.yml` can still
  name the new version, and the next `docker compose up` installs it. The previous file
  is `/var/lib/supermetry-updater/jobs/NUMBER.compose.previous`. If you only stop the new
  version, this looks like a crash to the updater, and it starts the previous one after
  about 30 seconds.
- The updater itself is replaced when you run the installer.

The image has a digest instead of a version, so this shows the running version, from
`/opt/supermetry`:

```sh
sudo docker compose exec supermetry /supermetry version
```

### Docker: when an update stops after changing the database

`/readyz` does not answer, and the log of the updater says
`update requires operator recovery`:

```sh
sudo journalctl -u supermetry-updater.service
```

Open a root shell with `sudo -i` and go to the install directory. Look at why the new
version did not start:

```sh
cd /opt/supermetry
docker compose logs --tail 100 supermetry
```

If you can fix the cause, start the new version with `docker compose up -d supermetry`.
No data is lost that way. If the log says that another connection uses a table, a backup
or a long query was running: wait until it has finished, then do the same.

Otherwise go back to the previous version and the backup. **Everything recorded after
the backup was made is lost.** Look for the newest file `update-….tar.gz`:

```sh
ls -lt /var/lib/supermetry-updater/backups
```

Put its number in place of `NUMBER`, for example `N=7`:

```sh
N=NUMBER
```

Stop Supermetry, set the changed database aside under the name `supermetry_failed`, and
put the previous Compose file back. Each command runs only if the one before it worked:

```sh
ls "/var/lib/supermetry-updater/backups/update-$N.tar.gz" "/var/lib/supermetry-updater/jobs/$N.compose.previous" &&
  docker compose stop supermetry &&
  docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U supermetry -d postgres \
    -c 'ALTER DATABASE supermetry RENAME TO supermetry_failed' -c 'CREATE DATABASE supermetry' &&
  cp -p docker-compose.yml docker-compose.yml.failed-update &&
  cp "/var/lib/supermetry-updater/jobs/$N.compose.previous" docker-compose.yml &&
  echo 'Ready to restore'
```

**Go on only if you see `Ready to restore`.** Otherwise nothing is lost; remove the cause
and run the block again:

- `is being accessed by other users`: something else is still connected, such as a
  backup, a database tool or an open `psql`. Close it. This lists the connections:

  ```sh
  docker compose exec -T postgres psql -U supermetry -d postgres \
    -c "SELECT pid, application_name, client_addr, backend_start FROM pg_stat_activity WHERE datname = 'supermetry'"
  ```

- `database "supermetry_failed" already exists`: it is left from an earlier recovery and
  may hold data that you still need. Give it another name:

  ```sh
  docker compose exec -T postgres psql -U supermetry -d postgres \
    -c "ALTER DATABASE supermetry_failed RENAME TO supermetry_failed_$(date +%Y%m%d_%H%M%S)"
  ```

Restore the backup. This runs only if the new database is still empty:

```sh
tables=$(docker compose exec -T postgres psql -U supermetry -d supermetry -Atc \
  "SELECT count(*) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema')")
if [ "$tables" = 0 ]; then
  docker compose run --rm -T --no-deps --entrypoint sh supermetry -c '
    cat > /tmp/backup.tar.gz
    password=$(printf %s "$POSTGRES_PASSWORD" | od -An -v -tx1 | tr -d "\n" | tr " " %)
    export SUPERMETRY_DATABASE_URL="postgres://supermetry:$password@postgres:5432/supermetry?sslmode=disable"
    /supermetry restore /tmp/backup.tar.gz --yes' < "/var/lib/supermetry-updater/backups/update-$N.tar.gz"
else
  echo 'Not restored: the database is not empty. Set it aside first, as above.'
fi
```

If the last line says that the database has only a part of the backup, remove the cause.
Then delete the new database, create it again and repeat the restore. The changed
database stays aside as `supermetry_failed`:

```sh
docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U supermetry -d postgres \
  -c 'DROP DATABASE supermetry' -c 'CREATE DATABASE supermetry'
```

Only if you see `Restore completed`, start Supermetry:

```sh
docker compose up -d supermetry
```

When everything works and you need nothing more from the changed database, delete it:

```sh
docker compose exec -T postgres psql -U supermetry -d postgres -c 'DROP DATABASE supermetry_failed'
```

The update page asks for the recovery until the version of the failed update, or a newer
one, runs. Install the next version with the installer; after that, updates from the page
work again.

### Binary install: update from the dashboard

A binary install can be updated on the same page. The updater backs up the database, puts
the new version next to the previous one in `/opt/supermetry/versions`, and points the
link `/opt/supermetry/current` to it.

- **Installed with 0.1.39 or older:** run the installer once, as in step 3 above. Only the
  installer replaces the updater itself, and an older one goes back to the previous
  version after 30 seconds, even while the new one still converts the database.
- **The new version needs long to start,** for example because it converts the database:
  it has up to 30 minutes, as long as it runs.
- **The new version does not start:** the previous version starts again, as long as the
  database has not been changed. If it has, the updater leaves Supermetry stopped and
  keeps the backup. See the next section.
- **The server restarts during an update:** if Supermetry was still running, the update
  ends and nothing is changed. After that, the updater starts the previous version, or
  finishes the update if the new one was already in place.
- **The database does not answer after the stop:** the updater tries for up to 30 minutes
  to start the previous version, and says in its log what it waits for. A restart of the
  server begins the 30 minutes again.
- **You step in during an update:** the updater leaves alone what you install or start
  meanwhile. If you only stop the new version, this looks like a crash to the updater, and
  it starts the previous one after about 30 seconds. If the service runs a script of your
  own, or a copy outside `/opt/supermetry/versions`, instead of
  `/opt/supermetry/current/supermetry`, the updater cannot tell which version runs. It then
  stops nothing, and you go back by hand.

### Binary install: when an update stops after changing the database

`/readyz` does not answer, and the log of the updater says
`update requires operator recovery`. Open a root shell with `sudo -i` and look at both
logs:

```sh
journalctl -u supermetry-updater.service -n 50
journalctl -u supermetry.service -n 100
```

If you can fix the cause, start the new version with `systemctl start supermetry`. No
data is lost that way. If the log says that another connection uses a table, a backup or
a long query was running: wait until it has finished, then do the same.

Otherwise go back to the previous version and the backup. **Everything recorded after
the backup was made is lost.** Look for the newest file
`supermetry-pre-update-….tar.gz`, and for the directory of the previous version:

```sh
ls -lt /var/lib/supermetry-updater/backups
ls -lt /opt/supermetry/versions
```

Put the number of the file and the name of the directory here, for example `N=7` and
`OLD=0.1.38`:

```sh
N=NUMBER
OLD=DIRECTORY
```

The next commands are for a database named `supermetry` that belongs to the role
`supermetry`, on a PostgreSQL on this server, as set up above. If your
`SUPERMETRY_DATABASE_URL` names others, change them in every command. If PostgreSQL runs
elsewhere, replace `sudo -u postgres psql` with a `psql` that connects there as an
administrator.

Stop Supermetry, set the changed database aside under the name `supermetry_failed`, and
point the link to the previous version. Each command runs only if the one before it
worked:

```sh
BACKUP="/var/lib/supermetry-updater/backups/supermetry-pre-update-$N.tar.gz"
cd / && ls "$BACKUP" && "/opt/supermetry/versions/$OLD/supermetry" version &&
  systemctl stop supermetry &&
  sudo -u postgres psql -v ON_ERROR_STOP=1 -d postgres \
    -c 'ALTER DATABASE supermetry RENAME TO supermetry_failed' \
    -c 'CREATE DATABASE supermetry OWNER supermetry' &&
  ln -sfn "/opt/supermetry/versions/$OLD" /opt/supermetry/current &&
  echo 'Ready to restore'
```

**Go on only if you see `Ready to restore`.** Otherwise nothing is lost; remove the cause
and run the block again. If `supermetry_failed` already exists, it is left from an earlier
recovery and may hold data that you still need: give it another name first.

Restore the backup. This runs only if the database in the settings file, into which
`restore` writes, is empty:

```sh
lines=$(grep -c '^[^#]*SUPERMETRY_DATABASE_URL[[:space:]]*=' /etc/supermetry/supermetry.env)
url=$(sed -n "s/^SUPERMETRY_DATABASE_URL=[\"']\{0,1\}\([^\"']*\).*/\1/p" /etc/supermetry/supermetry.env |
  sed 's/pool_[a-z_]*=[^&]*&\{0,1\}//g')
tables=$(sudo -u postgres psql -XAtq -v ON_ERROR_STOP=1 -d postgres <<END
\connect '$url'
SELECT count(*) FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema');
END
)
if [ "$lines" != 1 ]; then
  echo "Not restored: the settings file has $lines lines with SUPERMETRY_DATABASE_URL, and there must be one."
elif [ -n "$url" ] && [ "$tables" = 0 ]; then
  env -u SUPERMETRY_DATABASE_URL SUPERMETRY_ENV_FILE=/etc/supermetry/supermetry.env \
    /opt/supermetry/current/supermetry restore "$BACKUP" --yes
else
  echo 'Not restored: the database in the settings file is not empty, or it does not answer.'
fi
```

If you see `Not restored`, open `/etc/supermetry/supermetry.env`. It must have exactly one
line that sets `SUPERMETRY_DATABASE_URL`, and that line must name the new, empty database.

If the last line says that the database has only a part of the backup, remove the cause.
Then delete the new database, create it again and repeat the restore. The changed
database stays aside as `supermetry_failed`:

```sh
sudo -u postgres psql -v ON_ERROR_STOP=1 -d postgres \
  -c 'DROP DATABASE supermetry' -c 'CREATE DATABASE supermetry OWNER supermetry'
```

Only if you see `Restore completed`, start Supermetry:

```sh
systemctl start supermetry
```

When everything works and you need nothing more from the changed database, delete it:

```sh
sudo -u postgres psql -d postgres -c 'DROP DATABASE supermetry_failed'
```

The update page asks for the recovery until the version of the failed update, or a newer
one, runs. Install the next version with the installer; after that, updates from the page
work again.

### From a checkout

Back up first. Leave out `--profile bundled-db` if you use your own PostgreSQL.

**You run the published image:**

```sh
docker compose -f deploy/docker-compose.yml pull supermetry
docker compose -f deploy/docker-compose.yml --profile bundled-db up -d
```

**You build from the checkout.** Do not run the commands above: an older release may
not work with your database.

```sh
git pull
docker compose -f deploy/docker-compose.yml --profile bundled-db up -d --build
```

## Backup and restore

Keep three things together for each restore point. Encrypt the copies yourself
and test a restore in an isolated installation with its own database and storage.

1. The database archive made below.
2. The settings file (`supermetry.env` or `.env`) and any overrides, especially
   `SUPERMETRY_SECRET_KEY`. You need the original key to decrypt stored secrets.
3. A separate copy of the [replay directory or bucket prefix](#session-replay).
   It can also hold uploaded source maps and debug files. Include pending uploads
   in `$SUPERMETRY_DATA_DIR/replay-spill` when using object storage.

Backups use the server’s [database settings](../docs/guide/configuration.md#database). If the URL
specifies certificate or key files, make them readable at the same paths where
`pg_dump` runs, including inside the container for a Docker installation.

Binary install:

```sh
sudo SUPERMETRY_ENV_FILE=/etc/supermetry/supermetry.env /opt/supermetry/current/supermetry backup --out FILE
```

Keep `SUPERMETRY_ENV_FILE` in the backup and restore commands. Without it, an `.env`
file in the current folder is used first, which can point to another database.

Docker, from the folder that holds `docker-compose.yml`. If you installed with `sudo`,
for example in `/opt/supermetry`, open a root shell with `sudo -i` and go to that
folder first, for the backup and for the restore:

```sh
archive="backup-$(date +%Y%m%d-%H%M%S)-$$.tar.gz" &&
  docker compose exec supermetry /supermetry backup --out "/data/$archive" &&
  docker compose cp "supermetry:/data/$archive" "./$archive" &&
  docker compose exec supermetry rm "/data/$archive"
```

If the copy fails, the new archive stays in the container at `/data/$archive`. Retry the copy with the same filename before removing it.

The archive contains only the database dump and a manifest. Save any custom GeoIP files separately.

**Restore deletes the current data.** Everything recorded after the backup was made is
lost, and this cannot be undone. Back up the current database under another file name
first. Restore accepts archives from the same or an older version of Supermetry, not
from a newer one, and does not replace a database that a newer version has used. **0.1.39
and older versions do not check that and can delete data:** to go back to one of them,
restore into a new, empty database, as in
[Go back to the previous version](#go-back-to-the-previous-version). Stop Supermetry
first, on every server that uses the database.

Restore replaces all of Supermetry's tables at once, at the end. If anything fails
before, or you press Ctrl+C, the database stays as it was. Until the end, the old and
the new data need disk space at the same time. If the disk fills up, PostgreSQL itself can
stop: free some space and start it again. The restore has then not taken effect.

**Most installs need one more step to restore over existing data**, because PostgreSQL's
default setting does not allow enough locks. Restore says so before it changes anything;
the steps are in [When PostgreSQL cannot keep enough
locks](#when-postgresql-cannot-keep-enough-locks).

An empty database may get the backup in steps instead, if PostgreSQL cannot keep enough
locks for all of it. Restore says so at the start. If it then stops before the end, the
new database has only a part of the backup: delete it, create it again and repeat the
restore. Supermetry does not start with such a database.

Only Supermetry's own tables are replaced. Other schemas, tables and views in the same
database stay as they are, and restore names what the backup has of them; see
[below](#other-data-in-the-same-database).

On a new server, first put the old `SUPERMETRY_SECRET_KEY` in the settings file.

Binary install:

```sh
sudo systemctl stop supermetry
sudo SUPERMETRY_ENV_FILE=/etc/supermetry/supermetry.env /opt/supermetry/current/supermetry restore FILE --yes
```

Docker, from the folder that holds `docker-compose.yml`. Replace `backup-DATE.tar.gz`
with the name of your backup:

```sh
docker compose stop supermetry
docker compose run --rm -T --no-deps --entrypoint sh supermetry -c '
  cat > /tmp/backup.tar.gz
  password=$(printf %s "${POSTGRES_PASSWORD:-supermetry}" | od -An -v -tx1 | tr -d "\n" | tr " " %)
  export SUPERMETRY_DATABASE_URL="${SUPERMETRY_DATABASE_URL:-postgres://${POSTGRES_USER:-supermetry}:$password@postgres:5432/${POSTGRES_DB:-supermetry}?sslmode=disable}"
  /supermetry restore /tmp/backup.tar.gz --yes' < backup-DATE.tar.gz
```

`restore` needs the database as a URL, in which characters such as `/`, `+` and `=`
must be percent-encoded; the `password` line does that. If you set
`SUPERMETRY_DATABASE_URL` for your own PostgreSQL, that address is used instead.

Go on if you see `Restore completed`. Otherwise read the last lines. If they
say `Nothing was changed`, fix the cause and restore again, or start Supermetry with the
old data. If something other than Ctrl+C ended `docker compose run`, look with `docker ps`
whether its container still restores, and wait until it has ended.

**Session recordings follow the retention period in the backup.** If you raised it after the
backup was made, the older, shorter one applies again, and recordings beyond it are deleted
soon after the start. So check the periods now, after the restore and before the first
start, for example in `psql`:

```sql
SELECT id, name, settings->'replay'->'retention_days' AS days FROM sites;
-- to keep project 3's recordings for 90 days:
UPDATE sites SET settings = jsonb_set(settings, '{replay,retention_days}', '90')
WHERE id = 3 AND settings ? 'replay';
```

An empty value means 30 days. A lower `SUPERMETRY_REPLAY_RETENTION_DAYS` or a limit of the
organization still wins. See also [Session replay](#session-replay).

Then start Supermetry:

```sh
sudo systemctl start supermetry        # binary install
```

```sh
docker compose up -d supermetry        # Docker
```

### When PostgreSQL cannot keep enough locks

PostgreSQL locks every table, index and constraint that a restore replaces. Its default
setting is not enough to replace a database that is in use, even a new one. Restore then
stops before it changes anything and names two ways.

**Restore into a new database.** This works with the default setting, and the old
database stays until you delete it. The commands are for a database and a role named `supermetry`;
change them if yours have other names. Stop Supermetry as above. Then set the old
database aside as `supermetry_before` and create an empty one.

Binary install, with PostgreSQL on the same server:

```sh
sudo -u postgres psql -v ON_ERROR_STOP=1 -d postgres \
  -c 'ALTER DATABASE supermetry RENAME TO supermetry_before' \
  -c 'CREATE DATABASE supermetry OWNER supermetry'
```

Docker:

```sh
docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U supermetry -d postgres \
  -c 'ALTER DATABASE supermetry RENAME TO supermetry_before' \
  -c 'CREATE DATABASE supermetry'
```

If it says `is being accessed by other users`, something is still connected, and nothing
was changed. Now run the restore command from above again and start Supermetry. Rights of
other roles on the database itself, and other data in it, stay with the old database.

When everything works, delete the old database:

```sh
sudo -u postgres psql -d postgres -c 'DROP DATABASE supermetry_before'        # binary install
```

```sh
docker compose exec -T postgres psql -U supermetry -d postgres -c 'DROP DATABASE supermetry_before'        # Docker
```

To go back to it instead, stop Supermetry, rename `supermetry` to another name and
`supermetry_before` to `supermetry` in the same way, and start Supermetry.

**Or raise the setting.** Restore prints the value; put it in place of `NUMBER`. This
needs a superuser and a restart of PostgreSQL. Managed databases have a page for
`max_locks_per_transaction` instead.

Binary install:

```sh
sudo -u postgres psql -c 'ALTER SYSTEM SET max_locks_per_transaction = NUMBER'
sudo systemctl restart postgresql
```

Docker:

```sh
docker compose exec -T postgres psql -U supermetry -d postgres \
  -c 'ALTER SYSTEM SET max_locks_per_transaction = NUMBER'
docker compose restart postgres
```

The higher setting costs little memory: about 25 MB for a value of 512, which is enough for
about 90 days of data, if the other settings of PostgreSQL are at their defaults.

### Other data in the same database

A backup contains the whole database, but restore puts back only Supermetry's part. For
another schema, take the dump out of the archive and use `pg_restore` with the address of
your database. If the schema exists already, remove or rename it first:

```sh
tar -xzOf backup-DATE.tar.gz database.dump > database.dump
pg_restore --exit-on-error --single-transaction --no-owner --schema NAME --dbname "$DATABASE_URL" database.dump
```

`pg_restore --schema` does not create the schema itself; run `CREATE SCHEMA NAME` before.

## Reverse proxy

Keep Supermetry on `127.0.0.1:8787` when a proxy runs on the same host. For a
binary install, set `SUPERMETRY_TRUSTED_PROXIES=127.0.0.1` and restart Supermetry.

On Linux, a new Docker install with nginx or Caddy on the host and a loopback
port sets `SUPERMETRY_TRUSTED_PROXIES=docker-gateway`. The container sees the
host through the Compose bridge. At each start Supermetry trusts only its
single private IPv4 default gateway, even if Docker reassigned the network.
If it cannot identify one such gateway, startup stops. With an installer proxy
and a port published on all interfaces, new Docker installs set `none`; without
an installer proxy the setting stays empty. Keep the port on loopback so outside
clients cannot bypass the proxy. Before widening it, also in a Compose override
file, change `docker-gateway` to `none`. Versions up to 0.2.2 do not know
`docker-gateway` and do not start with it: before going back to one of them, set
`127.0.0.1`.

**Existing Docker installs keep their settings.** If visitors with the same
browser appear as one, upgrade to a version supporting `docker-gateway`,
then run these commands in the installation directory (usually `/opt/supermetry`).

```sh
sudo docker compose ps supermetry
```

Check that only a loopback address such as `127.0.0.1:8787` is published and
that nginx or Caddy runs on the host. If the port is open on all interfaces,
rerun the installer with `--listen 127.0.0.1:8787` first. For the installer's
single bridge, replace the old `SUPERMETRY_TRUSTED_PROXIES=127.0.0.1` line in
`.env` with `SUPERMETRY_TRUSTED_PROXIES=docker-gateway` and recreate the app
container to load the change.

```sh
sudoedit .env
sudo docker compose up -d --no-deps --force-recreate supermetry
```

For a proxy in
another container or a custom network, configure the actual proxy's stable
source address instead. Do not trust the whole subnet.

For nginx, install and edit the example at the required path, test it, and
reload:

```sh
sudo install -m 0644 deploy/nginx/supermetry.example.conf /etc/nginx/conf.d/supermetry.conf
sudoedit /etc/nginx/conf.d/supermetry.conf
sudo nginx -t
sudo systemctl reload nginx
```

For Caddy, add a site block to `/etc/caddy/Caddyfile`:

```sh
sudoedit /etc/caddy/Caddyfile
```

```caddyfile
analytics.example.com {
    encode gzip zstd
    reverse_proxy 127.0.0.1:8787
}
```

Validate and reload it:

```sh
sudo caddy validate --config /etc/caddy/Caddyfile
sudo systemctl reload caddy
```

Supermetry does not compress responses itself, so keep `encode` (nginx: `gzip on`).
Caddy manages HTTPS automatically. The installer configures either proxy when
selected, but never installs proxy packages.

### Request size

A proxy must let request bodies of 33 MB through. Source map uploads and commit
lists of `sentry-cli` take up to that much, error reports up to 20 MB.

- **nginx:** its default is 1 MB, and larger requests get a 413 that Supermetry never
  sees. The example sets `client_max_body_size 33m`. To import a file of up to
  512 MB from another analytics product, raise it to `513m`.
- **ingress-nginx (Kubernetes):** set the annotation
  `nginx.ingress.kubernetes.io/proxy-body-size: 33m` in `ingress.annotations`.
- **Caddy and Traefik:** no limit unless you set one.

### Live updates

Supermetry serves live updates over long-lived responses (server-sent events,
`/api/private/realtime/stream`). They are on by default, and
`SUPERMETRY_REALTIME_STREAM=false` turns them off. The nginx and Caddy examples
above need no change:

- **nginx:** Supermetry sends `X-Accel-Buffering: no`, which turns buffering off
  for the stream. Do not list that header in `proxy_ignore_headers`, and do not
  add `text/event-stream` to `gzip_types`. A heartbeat every 15 seconds keeps the
  stream open, so `proxy_read_timeout` must stay above that (the example uses
  60 seconds). Each stream uses two of nginx's `worker_connections`.
- **Caddy:** `reverse_proxy` passes event streams on without buffering.
- **Any proxy:** keep HTTP/2 on towards browsers. Over HTTP/1.1 a browser opens at
  most six connections to a host, and each stream occupies one.

Live counts come from the memory of one Supermetry process. Run a single instance.

## Session replay

In instance settings, **Show session replay in the interface** controls the Replays
menu, links to recordings and each project’s replay settings. Hiding them leaves
recording and API access unchanged. Session replay stays visible until an
administrator hides it, even when recording is off.

Recording is off by default. It needs both `SUPERMETRY_REPLAY_ENABLED=true` on the server and session
replay turned on in each project's settings. Apply the server setting as described for
[email](#email-smtp-optional).

- **Tracker:** sites must use the per-site snippet from Site settings → Installation
  (`/js/<site-id>.js`). The generic `/js/script.js` and `/js/script.full.js` never start replay.
- **Storage:** gzipped files in `$SUPERMETRY_DATA_DIR/replay` (systemd: `/var/lib/supermetry/replay`;
  Compose: the `supermetry-data` volume). A custom `SUPERMETRY_REPLAY_DIR` under systemd must stay
  under `/var/lib/supermetry`, or be added to `ReadWritePaths`.
- **S3:** set `SUPERMETRY_REPLAY_S3_URL=https://ACCESS_KEY:SECRET_KEY@host/bucket[/prefix]?region=REGION`
  (percent-encode special characters in the keys). The older separate `SUPERMETRY_REPLAY_S3_ENDPOINT`,
  `_BUCKET`, `_REGION`, `_ACCESS_KEY`, `_SECRET_KEY` and `_PREFIX` variables still work. Uploads collect in
  `$SUPERMETRY_DATA_DIR/replay-spill`, in a folder for each storage, until each session ends. Uploaded
  source maps and debug files go to the bucket too. On AWS, the key also needs the right to list the bucket (`s3:ListBucket`):
  without it, AWS answers 403 for a new recording, and its upload fails.
- **One installation per storage:** never let two installations use the same folder, or the
  same bucket and prefix, and never point a test copy at the recordings of the real server.
  Both number their projects from 1, and each deletes recordings by its own settings, and
  uploaded files that its database does not know. Give every installation its own bucket or
  prefix. The file `supermetry-installation.txt` has a random ID of the installation. If it
  does not match the database, the server log says so, and recording files that are missing
  in the list of recordings stay.
  A copy of the database also knows the storages that the real server used before. Start a test
  copy or a restored backup with its own storage in the environment (`SUPERMETRY_REPLAY_DIR` or the
  S3 settings): if a server starts with another storage or data folder than the time before, without a
  change in the dashboard, or if its storage has lost `supermetry-installation.txt`, it deletes nothing in the storages used before until an administrator confirms them,
  and deletions of people and projects stay incomplete until then. If you move the folder of the
  recordings by hand and change `SUPERMETRY_REPLAY_DIR`, take along `supermetry-installation.txt` and
  leave no file in the old folder: then the old folder needs no confirmation. A folder that is only
  not mounted at that start counts as moved too: the log names it, and nothing is deleted in it. A copy that starts with the same
  folder name or bucket cannot be told from the real server.
- **Changing the storage:** a storage saved in the dashboard is used after the next restart, and each
  change is in the audit log of the instance as `instance.replay_storage.updated`. If you
  chose to move the recordings, the move starts about five minutes after it. It takes along the
  uploaded source maps and debug files, which are in the same storage. Stop the old server
  before you start the new one: Supermetry runs as a single instance. Until the restart you can choose
  another storage or go back. If the S3 keys may only use some folders, they also need `storage-move/`
  and the file `supermetry-installation.txt` in both storages. While the recordings are being moved, a further move is refused; a storage
  saved with "Leave in place" ends the move, and the rest stays in the old storage. What stays there is not shown, but what
  Supermetry deletes later is deleted there too, see "Storages used before". Until a recording is moved, it plays from the old storage; one that went on
  during the restart shows only its later part until the move joins the two. Recordings that the
  database does not know stay in the old storage; delete them there by hand. Keep the old storage
  until the move has ended, and as long as the replay storage page says that files were left there:
  deletions need it. "Stop using the old storage" on that page ends the move without a restart:
  Supermetry then no longer reads anything there, and the storage is one of those used before. The page offers this when files were left, when the storage
  cannot be used, when files are missing there that Supermetry has not deleted (also if you have deleted
  the last ones by hand), or when it refuses deletions and the new one has all its files. Page and dialog say
  how many files are not copied. If the new storage already has another content under the name of an
  old file, the old one stays, and log and page name it: one of the two can be damaged. If files can never be read, the page names them, and only "Leave in
  place" ends the move. "Leave in place" ends the use of an older storage in the same way. Both
  write `instance.replay_storage.old_stopped` to the audit log of the instance (Admin, Audit log),
  with the IDs of the deletion requests for people that were open then.
  After a downgrade, a version up to 0.1.39 does not see the parts of recordings that wait for their
  upload; they are uploaded after the next update.
  Do not use a bucket that S3 replicates to another one with a delay, or the same network folder
  mounted in two places, as two storages: the server cannot tell that they are the same files, and
  what it deletes in the one can be missing in the other.
  Deletions do not reach parts that wait for their upload to S3 on the disk of another server:
  delete the `replay-spill` folder of a server that you no longer use.
- **Storages used before:** Supermetry remembers each storage in which it has left files. When it
  deletes a person, a project, an expired recording or an uploaded file, it deletes them there too,
  so keep such a storage reachable, and its S3 keys valid. While one is away or refuses, deletions of
  people and projects stay incomplete, and other deletions wait for it. The list is at
  `GET /api/private/instance/replay-storage/left`, with the state of each storage. An administrator can
  - confirm that the files in a storage are those of this server, if it waits for that,
  - enter new keys for an S3 storage,
  - say that files that are missing in a storage are gone for good, so that no deletion waits for them,
  - say that a storage no longer exists. Supermetry then forgets it and the deletions that wait for
    it. If the storage does exist, delete its files by hand.

  Once a day Supermetry counts the files there. It does not delete files that it has no entry for:
  delete them by hand. A storage in which nothing but the marks of Supermetry was found by two counts in a
  row leaves the list, unless a move or a deletion still waits. It stays if that cannot be proven,
  for example because a folder like `lost+found` cannot be read, S3 keys may only use some folders, or
  its files are gone although Supermetry has not deleted the last one: `kept_reason` in the answer says why.
  Then take it off the list yourself. If the reason is `files_vanished`, first check that the disk with the
  files is mounted. Until they are back, deletions that do not find their file there wait, also those of
  people and projects. If the files are gone for good, say so
  (`POST /api/private/instance/replay-storage/left/{id}/files-gone`): the deletions then finish, and the
  storage stays on the list. If the disk comes back after that, delete these files by hand.
  Supermetry cannot notice a disk that goes away while it deletes the last known file of a kind. After a
  timeout or a crash in that moment, this lasts until the next look at the storage that works. If the storage is a disk, mount it as the whole folder, not as one inside it:
  Supermetry sees that a disk is missing by its marks at the top.
  Versions up to 0.2.4 kept no such list. If they have stopped the use of an old storage, the log
  names the number of them after the update, and the answer has them in `earlier`: add such a storage,
  or dismiss it. A storage that was left with "Leave in place" without a move before it, or by another
  setting in the environment, is not known: add it yourself. Nothing is deleted in an added storage
  until you confirm it.
  If you go back to version 0.2.4 or older, it knows no list: what it deletes stays in the storages used
  before, and deletions that wait for them can be lost.
- **Limits:** 15% of sessions sampled, 30-day retention and a 5 GiB quota per site by
  default. Hourly quota cleanup works from oldest to newest. It keeps recordings
  active in the last 30 minutes, even across midnight. If these alone exceed the
  quota, the server logs a warning and tries again next hour. Any `SUPERMETRY_REPLAY_*` value set in the environment wins
  over the dashboard; see `.env.example`.
- **Backups:** `supermetry backup` leaves replay files out; back up the replay directory or
  bucket separately if you need them. After you restore an older backup, recordings made
  since then are missing in the list, but their files stay for the retention period of the
  project plus seven days. If you go back to the newer database in that time, the list has
  them again. Recordings that were deleted since the backup are in the list but cannot be played.
- **Reverse proxy:** replay uploads are at most 256 KB per chunk and 1 MiB per
  stylesheet. See [Request size](#request-size) for what other uploads need.

## Troubleshooting

**`compose build requires buildx 0.17 or later`:** newer Compose versions hand
builds to BuildKit's `bake`, which needs buildx 0.17 or later. Upgrade the
buildx plugin, or turn bake off for this run:

```sh
COMPOSE_BAKE=false docker compose -f deploy/docker-compose.yml up -d --build
```

**`failed to parse platform` when building:** Docker has no buildx plugin and falls
back to its old builder. Install buildx, or leave out `--build` to run the published
image.

Running `docker compose` (the plugin) instead of the standalone
`docker-compose` binary can also avoid the error when the plugin is newer.

**Old `deploy-*` resources:** Compose now uses the fixed project name
`supermetry`. Older resources may be named `deploy-*` and `deploy_*`. Inspect
them before removing anything:

```sh
docker ps -a --filter name=deploy-
docker volume ls --filter name=deploy_
```

After copying or backing up any data you need, remove the old container:

```sh
docker rm -f deploy-supermetry-1
```

**PostgreSQL 18 volume path:** PostgreSQL 18 stores its cluster below
`/var/lib/postgresql/18/docker`, so the Compose file mounts `postgres-data` at
`/var/lib/postgresql`. If an older Supermetry Compose file mounted the volume at
`/var/lib/postgresql/data`, back up the database while the old configuration is
running and restore it into a fresh PostgreSQL 18 volume. Do not remount the old
volume at the new path and assume PostgreSQL will find it.
