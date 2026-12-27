# Configuration

Supermetry is configured with `SUPERMETRY_*` environment variables. Every `supermetry` command reads the file named by `SUPERMETRY_ENV_FILE`, otherwise `./.env`, otherwise the installed settings at `/etc/supermetry/supermetry.env` (readable by root and the `supermetry` group, so run CLI commands with `sudo` on a binary install). A variable already set in the real environment wins over the file. A missing file is not an error. Lines are `KEY=VALUE`; `#` comments, an `export ` prefix and surrounding quotes are accepted (`internal/config/dotenv.go`).

Invalid values stop startup with an error naming the variable (`internal/config/config.go`).

| Variable | Purpose |
|---|---|
| `SUPERMETRY_ENV_FILE` | Path of the env file to read. Default `.env`, then `/etc/supermetry/supermetry.env` when there is no `.env`. |

## Required

Set the secret key, the base URL and a database connection. Use a connection URL or the [separate database settings](#database).

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_DATABASE_URL` | PostgreSQL connection URL. Must have a scheme and host. Takes precedence over separate settings. | empty | `postgres://supermetry:CHANGE_ME@127.0.0.1:5432/supermetry` |
| `SUPERMETRY_SECRET_KEY` | Base64 (standard encoding) of at least 32 random bytes. Encrypts stored TOTP secrets and alert secrets. | none (required) | output of `openssl rand -base64 32` |
| `SUPERMETRY_BASE_URL` | Public URL of the install, `http` or `https`. Used to build the tracking snippet (absolute script and event URLs). | none (required) | `https://analytics.supermetry.com` |

## Optional branding and counters

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_HOMEPAGE_URL` | Public brand link used by “Powered by Supermetry”. It never changes auth, API, tracker, email-link, or cookie origins. | `https://supermetry.com` | `https://company.example/analytics` |
| `SUPERMETRY_BADGE_BRANDING` | Show the small Supermetry mark on pixel and open-counter SVG badges, and "powered by Supermetry" on the stats badge. | `true` | `false` |
| `SUPERMETRY_OPEN_COUNTERS` | Enable account-free GitHub-shaped counters under `/c/github.com/…`. Direct browser requests do not count. | `false` | `true` |
| `SUPERMETRY_OPEN_COUNTER_BLOCKLIST` | Optional path to a file containing one blocked open-counter key per line. | empty | `/etc/supermetry/counter-blocklist.txt` |

Gotchas:

- Use an `https` base URL in production. Supermetry then sets the `Secure` flag on every cookie even if a proxy omits `X-Forwarded-Proto` (`internal/platform/http/private.go`).
- The dashboard entry is `/app`. Organization and site routes remain same-origin. Do not use `SUPERMETRY_HOMEPAGE_URL` as the instance origin; it is an ordinary external link only.
- Losing or changing `SUPERMETRY_SECRET_KEY` makes stored TOTP secrets unreadable (see below).

## Database

Leave `SUPERMETRY_DATABASE_URL` empty to use these settings. Both Compose setups use them for the bundled database. Set a unique password before the first start.

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_DATABASE_HOST` | Required when the URL is empty. | empty | `postgres` |
| `SUPERMETRY_DATABASE_PORT` | Server port. | `5432` | `5433` |
| `SUPERMETRY_DATABASE_USER` | Login name. | `POSTGRES_USER`, then `supermetry` | `analytics` |
| `SUPERMETRY_DATABASE_PASSWORD` | Login password. | `POSTGRES_PASSWORD`, then `supermetry` | `CHANGE_ME` |
| `SUPERMETRY_DATABASE_NAME` | Database name. | `POSTGRES_DB`, then `supermetry` | `analytics` |
| `SUPERMETRY_DATABASE_SSLMODE` | TLS mode. | `disable` | `verify-full` |
| `SUPERMETRY_DATABASE_MAX_CONNS` | Connections to PostgreSQL for receiving data, signing in and reports, a whole number from 2 to 200. Scheduled jobs use a second pool of at most the same size, so Supermetry can open up to twice this number. It works with `SUPERMETRY_DATABASE_URL` and with the separate settings, and wins over `pool_max_conns` in the URL. Reports use at most half of the connections. Keep twice the number below `max_connections` of PostgreSQL (default 100), with room for other programs: the number is used as it is, also when the database allows fewer. See [Limits on queries](apps.md#limits-on-queries). | empty: `pool_max_conns` of the URL, otherwise two for each CPU, at least 8 and at most 32 (with more than 32 CPUs, one for each), and fewer when the database allows only a few | `16` |

## Server

Each server counts [short-link clicks](../api.md#short-links-and-tracking-pixels) locally and writes them to the database every five seconds. Servers cache counts, so a deployment with multiple servers can substantially exceed a link’s click limit.

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_LISTEN` | Address the HTTP server listens on. | `:8787` | `127.0.0.1:8787` |
| `SUPERMETRY_HTTP_READ_TIMEOUT` | Time to read a request, including its body. Use a positive duration. | `30s` | `45s` |
| `SUPERMETRY_HTTP_WRITE_TIMEOUT` | Time allowed to write a response. Use a positive duration. | `60s` | `90s` |
| `SUPERMETRY_METRICS_TOKEN` | Bearer token for `/metrics`. Without one, only direct loopback requests without forwarding headers work. | empty | `CHANGE_ME` |
| `SUPERMETRY_TRUSTED_PROXIES` | Comma-separated IPs or CIDR prefixes of reverse proxies whose `X-Forwarded-For` is trusted. A bare IP means a single-host prefix. `docker-gateway` selects the single private IPv4 default gateway at startup. | empty: loopback and private networks (`127.0.0.0/8`, `::1`, `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7`). `none` trusts no proxy. | `127.0.0.1/32,10.0.0.5` |
| `SUPERMETRY_SIGNUP` | Signup mode: `open` or `invite`. Any other value is rejected. With `open`, sign-up starts once the first account has been created with the setup link. | `invite` | `open` |
| `SUPERMETRY_MAX_ORGS_PER_USER` | Most organizations one user may own. Instance admins are exempt. Must be a positive integer. | `3` | `5` |
| `SUPERMETRY_MAX_GITHUB_REPOS_PER_ORG` | Most GitHub repositories one organization may track for star history. An instance admin can override it for one organization through the admin API (a number, 0 for none, or null for unlimited). Lowering a limit never removes repositories already tracked. Must be a positive integer. | `5` | `10` |
| `SUPERMETRY_MAX_SITES_PER_ORG` | Most sites one organization may have. Instance admins are exempt, and the demo project does not count. Must be a positive integer. | `10` | `25` |
| `SUPERMETRY_DEFAULT_RETENTION_DAYS` | Raw-event retention, in days, that a new site gets when its creator does not choose one; the dashboard's site form preselects it. If you choose a period before the settings load, the form keeps your choice when the instance allows it. One of `7`, `30`, `90`, `365`, or `0` for keep forever. Applies only to new sites. | `30` | `90` |
| `SUPERMETRY_RETENTION_FOREVER` | Boolean. Whether "keep forever" (`retention_days: 0`) is offered. When `false`, creating or updating a site with `retention_days: 0`, including through the admin API, is rejected with 400, and the option is hidden in the dashboard; existing forever sites keep their setting until changed. Requires `SUPERMETRY_DEFAULT_RETENTION_DAYS` other than `0`. | `true` | `false` |
| `SUPERMETRY_SUPPORT_URL` | Optional help link shown on the sign-in, error and not-found pages as "Contact support". `https`, `http` or `mailto:` only. Empty hides the link. | empty | `https://help.supermetry.com/contact` |
| `SUPERMETRY_MANAGED` | Boolean. Marks an instance run by an operator, such as a hosted service, where the operator rather than the in-app admin administers the instance. When `true`, the dashboard hides every link to the instance administration pages and shows "This instance is managed by its operator." at `/app/admin/*`, and `POST /api/private/admin/update/check` and `/apply` answer 409 (the instance never replaces its own binary, even with the admin API key); the update status reports `update_supported: false`. It does not change authorization: instance admins stay instance admins, the rest of the admin API (including the admin API key) works as before, and organization pages, account settings and members are untouched. It also requires every new site host to look like a domain (contain a dot; `localhost` and IP addresses stay allowed), because the tracker can never match a single-label name; hosts a site already stores are not re-checked. It is reported as `managed` by `GET /api/private/auth/config`. | `false` | `true` |
| `SUPERMETRY_ALLOW_PRIVATE_WEBHOOKS` | Boolean (Go `ParseBool`: `1`, `t`, `true`, `0`, `f`, `false`, ...). Passed to the alert webhook client as "allow private". Exact effect: see source, `internal/alerts` and `cmd/supermetry/serve.go`. | `false` | `false` |
| `SUPERMETRY_CSP` | Content-Security-Policy mode for the dashboard, share pages and API: `enforce`, `report-only` (sends `Content-Security-Policy-Report-Only`; violations appear only in the browser console) or `off` (no CSP header; the other security headers stay). Anything else fails startup. | `enforce` | `report-only` |
| `SUPERMETRY_CSP_EXTRA` | Extra CSP sources, as `directive source source; directive source`. They are appended to the built-in directives of the dashboard and share pages. `default-src`, `script-src`, `object-src`, `base-uri` and `frame-ancestors` cannot be changed here. | empty | `img-src https://cdn.example.com; connect-src https://api.example.com` |
| `SUPERMETRY_REALTIME_STREAM` | Boolean; serve live updates as server-sent events at `/api/private/realtime/stream`. The dashboard polls when this is off or the stream cannot be reached. Behind a proxy, see [Live updates](../../deploy/README.md#live-updates). | `true` | `false` |
| `SUPERMETRY_REALTIME_MAX_STREAMS` | Most open streams on this server. More get status 503. One organization can use at most half of them, rounded up, and then gets status 429, so double the number for a large single organization. Each stream holds one connection, so keep the process's open-file limit well above it. | `1000` | `2000` |
| `SUPERMETRY_REALTIME_STREAMS_PER_USER` | Most open streams for one signed-in user, over all their browsers. More get status 429. Streams an administrator opens while signed in as another user count for the administrator. | `6` | `10` |

Notification destinations, including Telegram, are configured in the application rather than through environment variables. See [Notification channels](notifications.md) for routing, secret handling, testing, and Telegram setup.

Gotcha: `SUPERMETRY_SIGNUP=open` lets anyone who can reach the server register. The default, `invite`, does not.

### How SUPERMETRY_TRUSTED_PROXIES works

Supermetry only believes forwarding headers when the TCP peer address is inside `SUPERMETRY_TRUSTED_PROXIES` (`internal/ingest/diag.go`, `proxyTrusted`). Behind a reverse proxy:

The Linux installer sets `docker-gateway` for a new Docker install with nginx or Caddy on the host and a loopback-only port. With a port open on all interfaces it sets `none`, and without an installer proxy the setting stays empty. Existing settings are preserved. See the [reverse proxy guide](../../deploy/README.md#reverse-proxy) before switching an older installation.

1. When the setting is empty, loopback and private addresses are trusted. A proxy with a public address (Cloudflare, a cloud load balancer) must be listed. If it is not, Supermetry sees the proxy's address as the visitor and the visitor country is empty. Set `none` if untrusted clients can reach Supermetry directly from a private network, since they could otherwise set `X-Forwarded-For` themselves.
2. The proxy must overwrite `X-Forwarded-For` with the real client address, not append to it. In nginx:

```nginx
proxy_set_header X-Forwarded-For $remote_addr;
proxy_set_header X-Real-IP $remote_addr;
proxy_set_header X-Forwarded-Proto https;
proxy_set_header X-Forwarded-Host $host;
```

A full example is in the nginx example in `deploy/nginx/`. Its header comment suggests `SUPERMETRY_LISTEN=127.0.0.1:8787` and `SUPERMETRY_TRUSTED_PROXIES=<nginx source IP>/32`. If a CDN or another proxy sits in front of nginx, `$remote_addr` is that proxy's address; see source (`internal/ingest/`) for which headers are read.

The proxy should talk HTTP/1.1 or newer to Supermetry. Supermetry breaks off the connection when a download fails partway, and over HTTP/1.0 a proxy cannot tell that from the regular end: a CSV export can then look complete although rows are missing, and a session replay although its end is missing. nginx uses HTTP/1.0 by default before version 1.29.7, and older files from `supermetry install` do not set the version. If your nginx file (for example `/etc/nginx/conf.d/supermetry.conf`) has no such line, add it next to `proxy_pass`, then run `nginx -t` and reload nginx:

```nginx
proxy_http_version 1.1;
```

To check the setup, set `SUPERMETRY_INGEST_DIAG=1` (below) and look at `peer_trusted` and `class` in the log.

## Tracking

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_EVENT_PATH` | URL path the tracker posts events to. Must start with `/`. | `/api/public/v1/events` | `/a/e` |
| `SUPERMETRY_TRACKER_PATH` | URL path the tracker script is served from. Must start with `/`. | `/js/script.js` | `/a/t.js` |
| `SUPERMETRY_NEUTRAL_PATHS` | Per-site scripts loaded straight from `SUPERMETRY_BASE_URL` send events and replay to the site's own `/e/<site>` paths (see below). `false` keeps the classic paths. The `/e/` routes are served either way. | `true` | `false` |
| `SUPERMETRY_TRACKING_PUBLIC_PATHS` | JSON array of exact public paths to keep readable in anonymous mode. An empty string is invalid. | unset | `["/","/about"]` |
| `SUPERMETRY_TRACKING_MODE` | `identified` collects real page paths, referrers and campaigns, and new projects start with profiles on. `anonymous` is the strictest mode. See [Tracking and privacy](../tracking-privacy.md). Changing it needs a restart. | `identified` | `anonymous` |

Ad blockers match well-known names such as `script.js` or `/events`. You can change either path independently. For example, `SUPERMETRY_TRACKER_PATH=/a/t.js` serves the shared scripts at `/a/t.js` and `/a/t.full.js` and each project script at `/a/<site>.js`. With `/tracker.js`, the project script is `/<site>.js`. Setting `SUPERMETRY_EVENT_PATH=/a/e` moves the classic event endpoint to `/a/e`.

After a change, copy the updated examples from **Settings → Installation** and update any proxy rules. Supermetry does not keep aliases for the previous paths. Browser packages use `src` for a custom script and `api` for a custom event URL. Node.js, Express and React Native use `endpoint` for the event URL.

### Neutral per-site paths

Each site also has its own intake paths under `/e/<site public ID>`. These paths omit names such as `events` and `replay`.

| Classic path | Neutral path |
|---|---|
| `POST /api/public/v1/events` (`SUPERMETRY_EVENT_PATH`) | `POST /e/<site>` |
| `GET /replay.js` | `GET /e/<site>/r.js` |
| `POST /api/replay/start` | `POST /e/<site>/s` |
| `POST /api/replay/chunk?s=<site>` | `POST /e/<site>/c?s=<site>` |
| `PUT /api/replay/css/<hash>?s=<site>` | `PUT /e/<site>/k/<hash>?s=<site>` |

A site's script (`/js/<site>.js` by default) uses the neutral paths when loaded straight from `SUPERMETRY_BASE_URL` with `SUPERMETRY_NEUTRAL_PATHS=true`. An explicit `data-api` or SDK `api` takes precedence. When it is loaded from any other origin, such as a first-party proxy that forwards only the classic paths, it keeps the classic paths, so existing proxies keep working. The script names its lazily loaded modules by short code (`?m=v,h,r`), so its URL never contains `replay` or `heatmap`. The server rejects a request whose body or `?s=` names a site other than the one in the path. The classic paths stay available.

Neutral paths do not help when a filter list blocks the Supermetry host itself. A first-party proxy on your own domain, or server-side events, avoids that: see [Ad blockers](ad-blockers.md).

### How tracking affects reports

For new visits, Web Vitals measurements do not change the visit’s event count, bounce status, engagement time or duration. They still appear in Web Vitals reports. Days already closed keep their original figures. A visit with one pageview and no custom events is a bounce even if the browser reports time on the page and scroll depth.

Realtime counts each visitor once across the last 30 minutes. Its 30 bars show the current minute and the preceding 29 calendar minutes. A visitor can still count after their bar leaves the chart.

Heatmaps show up to 20,000 cells with the most clicks. When quieter spots are omitted, the map says so and the total still includes their clicks.

### Visitors on the Projects page

On **Projects**, each website visitor counts once per day in the project’s time zone, including today. The 7-day and 30-day totals add up the daily counts. In the 24-hour view, the chart counts a visitor in the hour of their first visit each day within the window. The preceding 24 hours are counted separately.

### Refused hosts

A project counts only events from its allowed domains. When the server refuses events from another host, **Settings, Installation** and the page after creating a project show its name for 24 hours after the last refused event, with a button to allow it. Only people who may change the project see this.

- Anybody can send events with any host name. Allow only names of your own site.
- The server keeps at most five names for each project, the most frequent ones, for up to 1,000 projects. A host with few events may therefore not appear. It leaves out IP addresses, `localhost` and names of local networks.
- The names are only in the memory of the server that refused the events. They are gone after a restart, and with several servers each one shows only its own.

### Referrer spam list

Supermetry ships a list of referrer-spam domains that changes only with a release. To add your own domains without waiting for one, set `SUPERMETRY_REFERRER_SPAM_FILE` to a text file with one hostname per line (blank lines and lines starting with `#` are ignored; no inline comments). The file is limited to 1 MiB. It is validated as a whole: one invalid line rejects the file and the server refuses to start. It is read at startup only, so restart Supermetry after changing it. A listed domain also blocks its subdomains (`evil.example` blocks `a.evil.example`, not `notevil.example`).

For one site only, use the site's **blocked referrers** setting (Site settings, Tracking).

## Session replay

Recording needs both the server switch and project opt-in. The table shows the defaults for new projects. Server caps can lower a project's values. See [storage and backups](../../deploy/README.md#session-replay).

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_REPLAY_ENABLED` | Allow projects to record sessions. | `false` | `true` |
| `SUPERMETRY_REPLAY_MASK` | Set to `true` to require page content masking for every project. | project choice | `true` |
| `SUPERMETRY_REPLAY_SAMPLE_RATE` | Maximum percentage of sessions to record, 0–100. Projects start at 15%. | unset | `10` |
| `SUPERMETRY_REPLAY_RETENTION_DAYS` | Maximum days per project, 1–365. Projects start at 30 days. | unset | `14` |
| `SUPERMETRY_REPLAY_QUOTA` | Maximum storage per project. Projects start at 5 GiB. Use a positive binary size. | unset | `2GB` |
| `SUPERMETRY_REPLAY_DIR` | Directory for disk storage. | `$SUPERMETRY_DATA_DIR/replay` | `/data/replay` |

Disk is the default. Set `SUPERMETRY_REPLAY_S3_URL` to use object storage. It overrides the separate fields below. Percent-encode special characters in the keys and keep the URL private.

```text
https://ACCESS_KEY:SECRET_KEY@host/bucket/prefix?region=REGION
```

Alternatively, set all five connection fields together. The prefix is optional. All are empty by default.

| Variable | Meaning |
|---|---|
| `SUPERMETRY_REPLAY_S3_ENDPOINT` | Service URL including the scheme. |
| `SUPERMETRY_REPLAY_S3_BUCKET` | Bucket name. |
| `SUPERMETRY_REPLAY_S3_REGION` | Storage region. |
| `SUPERMETRY_REPLAY_S3_ACCESS_KEY` | Access key ID. |
| `SUPERMETRY_REPLAY_S3_SECRET_KEY` | Secret access key. |
| `SUPERMETRY_REPLAY_S3_PREFIX` | Optional path within the bucket. |

## Outbound requests

- On release builds, requesting admin system or update status can trigger a release check. The server caches results for six hours. A manual check can refresh them. There is no separate switch for release checks.
- Native crash processing can fetch missing public symbols by default. Set `SUPERMETRY_ELECTRON_SYMBOLS=false` and restart to stop those downloads.
- Country lookups use bundled data by default. Optional [location databases](#geoip) download and refresh when you configure credentials.
- For offline use, leave external integrations off and block outbound internet access from the server. Allow access to your database and any local services you use. Stage installation files and updates separately.

### Integrations

| Variable | Meaning | Default |
|---|---|---|
| `SUPERMETRY_GSC_CLIENT_ID` | OAuth client ID for search performance data. | empty |
| `SUPERMETRY_GSC_CLIENT_SECRET` | Matching client secret. | empty |
| `SUPERMETRY_GA4_OAUTH_CLIENT_ID` | OAuth client ID for analytics imports. | empty |
| `SUPERMETRY_GA4_OAUTH_CLIENT_SECRET` | Matching client secret for imports. | empty |
| `SUPERMETRY_ALLOW_PRIVATE_EXPORT_ENDPOINTS` | Allow scheduled exports to private storage endpoints or over plain HTTP. | `false` |

## GeoIP

GeoIP is required to start. There are two modes (`cmd/supermetry/geoip.go`).

Mode 1: no MaxMind account configured. Supermetry loads `SUPERMETRY_GEOIP_PATH` if set. With no path, it uses the DB-IP Lite country database bundled in the binary (`internal/enrich/geo.go`). Country only.

Mode 2: `SUPERMETRY_MAXMIND_ACCOUNT_ID` is set. At startup Supermetry:

1. creates `SUPERMETRY_DATA_DIR` with mode `0700`;
2. looks for `<DATA_DIR>/<edition>.mmdb` for each edition and validates each file that exists. A corrupt or wrong-edition file stops startup;
3. downloads each missing edition from MaxMind. If a download fails, startup fails;
4. loads the databases.

The dashboard footer credits whichever provider is in use: DB-IP in Mode 1, and in Mode 2 an "IP geolocation by MaxMind" link, whose hover text is the notice MaxMind's license gives as its example ("This product includes GeoLite Data created by MaxMind, available from https://www.maxmind.com."). Keep it visible; the license's attribution rule has no exception for internal use.

While running, a `geoip-update` job runs every 24 hours (`geoIPUpdateInterval`). If a background refresh fails, Supermetry logs a warning and keeps serving. The `supermetry geoip` subcommand also uses these variables.

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_GEOIP_PATH` | Path to a MaxMind-format country database. In Mode 2 it is used as the country database. | empty (bundled DB-IP Lite) | `/var/lib/supermetry/country.mmdb` |
| `SUPERMETRY_DATA_DIR` | Base directory for downloaded location databases, replay storage and symbol caches. | `./data` | `/var/lib/supermetry` |
| `SUPERMETRY_MAXMIND_ACCOUNT_ID` | MaxMind account ID. Must be set together with the license key. | empty | `123456` |
| `SUPERMETRY_MAXMIND_LICENSE_KEY` | MaxMind license key. Must be set together with the account ID. Treat as a secret. | empty | `YOUR_LICENSE_KEY` |
| `SUPERMETRY_MAXMIND_EDITIONS` | Comma-separated editions. Allowed: `GeoLite2-City`, `GeoLite2-ASN`, `GeoLite2-Country`. Duplicates and unknown names are rejected. | `GeoLite2-City,GeoLite2-ASN` | `GeoLite2-City` |

Gotchas:

- Setting only one of account ID and license key is an error.
- The data directory must be writable by the Supermetry user and kept across restarts, or Supermetry downloads the databases on every start.
- City data adds region and city to country reports. Country data alone provides only the country.
- `GeoLite2-ASN` is optional. When diagnostics are enabled, Supermetry logs the network organization for events dropped as bot traffic. It does not add a network breakdown to visitor reports.

## Ingest tuning

Defaults suit most installs. Durations use Go syntax (`500ms`, `2s`, `1m`) and must be positive.

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_DEDUP_ENTRIES` | Maximum number of entries used to detect duplicate events. Positive integer. | `250000` | `500000` |
| `SUPERMETRY_TOMBSTONE_POLL` | How often to check for profile erasures. | `2s` | `1s` |
| `SUPERMETRY_QUEUE_SIZE` | Capacity of the in-memory event queue; positive integer. The minimum is 20, the most events in one request of an app: for a smaller value the server uses 20 and writes a line in the log. Behavior when full: see source (`internal/ingest`, `internal/writer`). | `65536` | `131072` |
| `SUPERMETRY_FLUSH_EVERY` | How often queued events are flushed to PostgreSQL. | `1s` | `2s` |
| `SUPERMETRY_SESSION_FLUSH` | How often session state is flushed. | `10s` | `30s` |
| `SUPERMETRY_QUERY_TIMEOUT` | Maximum time one query for a report may run before PostgreSQL cancels it, for website analytics and for App Monitoring. The API then answers 503. Between `1s` and `5m`. For a value above `50s`, also raise `SUPERMETRY_HTTP_WRITE_TIMEOUT` (default `60s`) to at least 10 seconds more; otherwise the server closes the connection before the report is done. See [Limits on queries](apps.md#limits-on-queries) for how many run at once. | `10s` | `15s` |
| `SUPERMETRY_INGEST_RATE_IP` | Events per second one client address may send. Burst is twice the rate. | `1000` | `500` |
| `SUPERMETRY_INGEST_RATE_SITE` | Events per second accepted for one site. Burst is twice the rate. | `5000` | `2000` |
| `SUPERMETRY_INGEST_RATE_GLOBAL` | Events per second accepted by this process. Burst is twice the rate. If the three values are not ordered ip <= site <= global, the larger ones are clamped and a warning is logged. | `10000` | `20000` |

On Linux, Supermetry reads how much memory its container, service or machine has and collects garbage more often as use nears three quarters of it. To choose the soft limit yourself, set `GOMEMLIMIT`, for example `GOMEMLIMIT=700MiB`, or `GOMEMLIMIT=off` for none. It must be in the environment when the process starts: the `.env` of the Docker Compose setup and the env file of the systemd service both work, but an env file that Supermetry loads itself is read too late. If PostgreSQL runs on the same machine, choose a lower limit. When Supermetry chooses the limit, it writes it to the server log at start.

### Reading Data health

Each server reports its own figures, even when several servers share PostgreSQL.

- **Events per second** counts events accepted in the last minute and divides by 60, even in the first minute after startup. On `/metrics`, `supermetry_ingest_accepted_total` keeps counting from startup.
- **Queue depth** counts event slots in use, including reservations, writes in progress and events waiting for retry. A retry keeps its slot.
- **Day-close lag** counts seconds since the oldest outstanding close was due. A day is due 45 minutes after the next day begins in the project's time zone. Lag grows while a close waits for retry and returns to zero when the server catches up.

On `/metrics`, `supermetry_copy_seconds` and `supermetry_close_duration_seconds` give the durations of the last successful event batch write and project day close. Both start at zero.

Daily limits on distinct values such as browser versions apply separately to each project and follow its local calendar, even when projects are two dates apart.

## App Monitoring intake

These limits protect the server from one app that sends too much. See
[Limits](migrate-from-sentry.md#limits) for what an SDK sees when it reaches one.

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_ELECTRON_SYMBOLS` | Allow downloads of public symbols for native crashes. | `true` | `false` |
| `SUPERMETRY_REMOTE_SYMBOLS_MB` | Shared cache for downloaded symbols in MiB. | `4096` | `2048` |
| `SUPERMETRY_SYMBOLICATE_WORKERS` | Workers that resolve stack frames. | `2` | `4` |
| `SUPERMETRY_SYMBOLICATE_CACHE_MB` | Parsed source map cache in MiB. | `256` | `128` |
| `SUPERMETRY_MINIDUMP_INFLIGHT_MB` | Total MiB of raw crash dumps queued or in processing. | `128` | `64` |
| `SUPERMETRY_DIF_MAX_MB` | Largest accepted debug file in MiB. | `512` | `256` |
| `SUPERMETRY_SYMCACHE_DISK_MB` | Disk cache for native symbols in MiB under `$SUPERMETRY_DATA_DIR/symcache`. | `2048` | `1024` |
| `SUPERMETRY_SENTRY_IP_PER_MIN` | Requests per minute from one IP address to the Sentry SDK endpoints. At most 120 at once. | `600` | `3000` |
| `SUPERMETRY_APP_SPIKE_PER_MIN` | Errors and feedback per minute for one app project. A value above 600 also raises the limit for the events and session updates of each key and linked website, so one key can use the whole value. That limit is never below 600. | `600` | `1800` |
| `SUPERMETRY_SPANS_PER_MIN` | Spans per minute for one app project. | `60000` | `120000` |
| `SUPERMETRY_SENTRY_MAX_INFLIGHT` | Requests whose bodies are read at the same time. More get status 503. | `32` | `64` |
| `SUPERMETRY_SENTRY_FILTER_LOCALHOST` | Boolean. Drop events whose page or request URL is on localhost. A project can choose its own setting. | `false` | `true` |
| `SUPERMETRY_SENTRY_API_IP_PER_MIN` | Requests per minute from one IP address to the upload API that `sentry-cli` and the bundler plugins use. | `600` | `1200` |
| `SUPERMETRY_SENTRY_API_TOKEN_PER_MIN` | Requests per minute with one upload token. | `300` | `600` |
| `SUPERMETRY_SENTRY_ORG_CAP` | Stored source maps and debug files per organization. | `5GB` | `20GB` |

## Email / SMTP

Leave `SUPERMETRY_SMTP_HOST` empty to configure no mail server in the environment. You can then set email up in the app under Instance admin, Email (SMTP), which stores the settings in the database (the password is encrypted) and applies them without a restart. When `SUPERMETRY_SMTP_HOST` is set, the environment wins entirely and that screen shows the values read-only. The screen also has a Send test email button.

Sending an email ends with an error when the mail server does not answer for 30 seconds, or after 2 minutes in total. After the whole email is sent, only the 2 minutes count, because some servers check it before they answer.

Alert emails and the emails of issue webhooks have up to 1 minute for each recipient. An address on which the mail server hangs counts as a failure of that address only. When the emails of one run together have taken 1 minute, or the mail server does not answer before it is told a recipient, no further email starts in that run. The others wait for the next run, which comes after about 15 seconds and starts with the alert whose last email is the longest ago. Waiting uses up no attempt.

Other channels of the same alert go on meanwhile. An alert whose email waits sends nothing new until that email is sent or given up. While the mail server works, however slowly, each email gets its turn. When Supermetry tried for an hour and the server got as far as no recipient, an alert email that waited that long is given up. Time in which the server was not tried, such as a downtime of Supermetry, does not count. An issue webhook that waits holds up no other one, and is given up in the same way after 24 hours. The notification history shows what was given up; for alerts, **Retry delivery** sends it to those who do not have it.

Invitations, password links that an administrator sends and test notifications wait up to 45 seconds for the mail server. Password resets from the sign-in page and changes of the email address are sent in the background, with three tries; when the server stops, it finishes them for up to 3 seconds. One client address can ask for 20 of these emails in 8 minutes; after that it gets the answer 429, and the server log says `email not queued` with the reason `too many of one client`: if this happens to people who have nothing to do with each other, a proxy is probably missing from [`SUPERMETRY_TRUSTED_PROXIES`](#how-supermetry_trusted_proxies-works), so that all of them seem to have its address. For one signed-in account the same number counts, but the page does not say so: the only sign is the log line with the reason `too many of one user`. Keep `SUPERMETRY_HTTP_WRITE_TIMEOUT` (60 seconds by default) above that, otherwise the browser gets no answer when the mail server is slow.

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_SMTP_HOST` | SMTP server host. | empty | `smtp.supermetry.com` |
| `SUPERMETRY_SMTP_PORT` | Port, 1 to 65535. | `587` | `587` |
| `SUPERMETRY_SMTP_USER` | SMTP username. | empty | `supermetry@example.com` |
| `SUPERMETRY_SMTP_PASS` | SMTP password. Treat as a secret. | empty | `CHANGE_ME` |
| `SUPERMETRY_SMTP_FROM` | Sender address. Required whenever `SUPERMETRY_SMTP_HOST` is set. | empty | `supermetry@example.com` |
| `SUPERMETRY_SMTP_TLS` | Connection security: `starttls` (upgrade a plain connection, port 587), `implicit` (TLS from the first byte, SMTPS, port 465) or `none` (plain; only for a trusted local relay, and a username is then refused). When unset, `SUPERMETRY_SMTP_STARTTLS` applies, and port `465` with neither set means `implicit`. Certificates are always verified (TLS 1.2 or later). Setting both variables to conflicting values is a startup error. | `starttls` | `implicit` |
| `SUPERMETRY_SMTP_STARTTLS` | Boolean; use STARTTLS. Older switch, kept for compatibility; prefer `SUPERMETRY_SMTP_TLS`. | `true` | `true` |
| `SUPERMETRY_SMTP_HELO` | Host name announced in the SMTP greeting (EHLO). Use a real, resolvable name. Default: the host of `SUPERMETRY_BASE_URL`, else the domain of `SUPERMETRY_SMTP_FROM`, else `localhost`. Some mail providers hold mail from a client that says `localhost` for a minute or more. | derived | `app.example.com` |

## Single sign-on

People sign in through an OpenID Connect provider. The guide [Single sign-on](single-sign-on.md) explains the setup, provider by provider. Everything is off while the first three are empty; they must be set together.

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_OIDC_ISSUER` | The provider's issuer, exactly as in its discovery document. | empty | `https://id.example.com/realms/example` |
| `SUPERMETRY_OIDC_CLIENT_ID` | Client ID at the provider. | empty | `supermetry` |
| `SUPERMETRY_OIDC_CLIENT_SECRET` | Client secret. Treat as a secret. | empty | `CHANGE_ME` |
| `SUPERMETRY_OIDC_NAME` | Name of the provider in the dashboard and in emails, at most 40 characters. | `SSO` | `Example ID` |
| `SUPERMETRY_OIDC_MFA` | Who asks for the second factor: `local` (Supermetry, from everyone who turned it on) or `provider` (Supermetry asks for no code after a sign-in through the provider). Use `provider` only if the provider requires a second factor from everyone. | `local` | `provider` |
| `SUPERMETRY_OIDC_SESSION_HOURS` | When a session opened through the provider ends, in hours, 1 to 720. | `24` | `12` |
| `SUPERMETRY_ALLOW_PRIVATE_OIDC` | Boolean. Allow a provider in a private network or on this host, there also over plain `http`. | `false` | `true` |
| `SUPERMETRY_PASSWORD_SIGNIN` | Boolean. `false` leaves the provider as the only way to sign in, and needs a configured provider. All servers on one database need the same value; restart every one after a change. Read [Only single sign-on](single-sign-on.md#only-single-sign-on) first. | `true` | `false` |

## Development and benchmark only

Do not set these on a normal install.

| Variable | Meaning | Default | Example |
|---|---|---|---|
| `SUPERMETRY_ADMIN_API_KEY` | A static API key, at least 32 characters (shorter values turn key auth off and log a startup warning). As `Authorization: Bearer <key>` it authenticates `/api/private/admin/*` only, acting as a hidden system user shown in the audit log as `admin-key@system.invalid`; see [Instance admin API](instance-admin-api.md). It also remains the fallback key in compatibility mode and the public-API key in the router (`cmd/supermetry/serve.go`, `internal/api/router.go`). | empty | `CHANGE_ME` |
| `SUPERMETRY_E2E_LOGIN_LIMIT` | Override the login attempt limit for end-to-end tests. Positive integer. | unset | `5` |
| `SUPERMETRY_ROUTE_HITS` | File for recording which routes tests exercise. | empty | `route-hits.txt` |
| `SUPERMETRY_SITES_FILE` | Path to a sites file. `supermetry load` requires it. `supermetry serve` uses it only when no platform user exists yet, and logs a warning. | empty | `bench/sites.json` |
| `SUPERMETRY_INGEST_DIAG` | Set to exactly `1` for temporary ingest diagnostics. Each event logs an "ingest ip diag" line with address class (loopback, private, link-local, public, ...), a masked peer address, whether the peer is trusted, masked `X-Forwarded-For`, `X-Real-IP`, `CF-Connecting-IP` and `Forwarded` headers, and the country. Public addresses are never logged. | `0` (off) | `1` |

Turn `SUPERMETRY_INGEST_DIAG` off after debugging, since it logs once per event.

Tests also read `SUPERMETRY_TEST_DSN` (a PostgreSQL DSN for the test suite; tests skip when it is unset). It is not used by the server.

## Generating SUPERMETRY_SECRET_KEY

```sh
openssl rand -base64 32
```

Put the output in `SUPERMETRY_SECRET_KEY`. Back it up outside the server. The key encrypts stored TOTP secrets (and alert secrets). If you lose it or change it, existing TOTP secrets cannot be decrypted, so affected users cannot pass two-factor sign-in until you reset their TOTP. How to reset it: see source (`cmd/supermetry/user.go`).

## Minimal .env

Placeholders only. Replace every value.

```sh
SUPERMETRY_DATABASE_URL=postgres://supermetry:CHANGE_ME@127.0.0.1:5432/supermetry
SUPERMETRY_SECRET_KEY=PASTE_OUTPUT_OF_openssl_rand_-base64_32
SUPERMETRY_BASE_URL=https://analytics.supermetry.com

SUPERMETRY_LISTEN=127.0.0.1:8787
SUPERMETRY_TRUSTED_PROXIES=127.0.0.1/32
SUPERMETRY_SIGNUP=invite

# Optional: MaxMind databases (otherwise the bundled country database is used)
# SUPERMETRY_MAXMIND_ACCOUNT_ID=YOUR_ACCOUNT_ID
# SUPERMETRY_MAXMIND_LICENSE_KEY=YOUR_LICENSE_KEY
# SUPERMETRY_DATA_DIR=/var/lib/supermetry
```

Never commit your real `.env`.

## Instance admins

The account created during first-run setup is an instance admin. Instance admins can create organizations and sites without the two limits above. Grant or remove the flag from the command line:

```sh
supermetry user make-admin --email you@example.com
supermetry user remove-admin --email you@example.com
```

If a server has accounts but no instance admin, run `make-admin` for the account that should administer it. If you have no account there, create one first with `supermetry user create --email you@example.com --org "Your organization"`, which prints or emails a link to set its password.

The last instance admin cannot be removed. On an existing instance, the migration makes the oldest account an instance admin.
