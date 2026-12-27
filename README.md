<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/aurora/svg/supermetry-logo-on-dark.svg">
    <img src="docs/brand/aurora/svg/supermetry-logo-on-light.svg" alt="Supermetry" width="260">
  </picture>
</p>

<h1 align="center">Find the bottleneck. Own every event.</h1>

<p align="center">
  Open-source, privacy-first web analytics and App Monitoring.<br>
  <b>One Go binary + PostgreSQL. No cookies. Works with Sentry SDKs.</b>
</p>

<p align="center">
  <a href="https://github.com/velixio/supermetry/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/velixio/supermetry?style=flat-square&logo=github&label=release&color=6d5dfc"></a>
  <a href="https://github.com/velixio/supermetry/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/velixio/supermetry/actions/workflows/ci.yml/badge.svg"></a>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-3b82f6?style=flat-square"></a>
</p>

<p align="center">
  <a href="#quick-start"><b>Self-host</b></a> ·
  <a href="https://app.supermetry.com/demo?utm_source=github&utm_medium=readme&utm_campaign=supermetry-repo&utm_content=demo-link">Live demo</a> ·
  <a href="https://supermetry.com/docs/?utm_source=github&utm_medium=readme&utm_campaign=supermetry-repo&utm_content=docs-top">Docs</a> ·
  <a href="https://app.supermetry.com/signup?utm_source=github&utm_medium=readme&utm_campaign=supermetry-repo&utm_content=cloud-link">EU Cloud</a> ·
  <a href="#supermetry-vs-plausible-umami-and-google-analytics">Compare</a> ·
  <a href="CHANGELOG.md">Changelog</a>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/hero-dark.webp">
    <img src="docs/assets/readme/hero-light.webp" alt="The Supermetry dashboard of a demo website: visitors, visits, pageviews, bounce rate and visit duration for the last 30 days with the change from the 30 days before, a chart of visitors per day with two peaks, the top pages and the traffic sources" width="960">
  </picture>
</p>

Supermetry is an open-source, self-hosted server that does two jobs and keeps the data in your own PostgreSQL database:

- **Web analytics**, a privacy-friendly alternative to Google Analytics. It counts visitors, pageviews, traffic sources, goals and conversions without cookies. Funnels, retention, user journeys, Web Vitals, heatmaps and session replay are included.
- **App Monitoring** for the apps behind your site. Keep your Sentry SDK and change the DSN: errors become issues with stack traces and releases, next to traces, logs and cron monitors. [What works and what does not](docs/guide/migrate-from-sentry.md#what-moves-and-what-does-not).

---

## Why Supermetry

- **Simple to run.** One Go binary and a PostgreSQL database. Redis is not needed. An installer sets both up with Docker, and backup and restore commands are built in.
- **Private by design.** No cookies, no fingerprinting, no IP addresses of visitors stored. Visitors are counted with a random daily salt that is deleted after about 48 hours. Do Not Track and Global Privacy Control are honoured. (Your own dashboard accounts do use a sign-in cookie.)
- **Light on pages.** A new site's script is 2.7 KB gzipped, with outbound-link, download, form and 404 tracking on; Web Vitals adds 0.8 KB after it. With all of those off it is 1.4 KB.
- **Numbers you can check.** `make accuracy-ab` sends the same browser traffic to Supermetry and Plausible Community Edition and compares both with independently computed counts ([how it works](tools/bench/accuracy/ab/README.md)). `make soak` runs 200 events per second for 4 hours and reports memory, latency and lost events on your hardware ([how it works](tools/bench/soak/README.md)).
- **Errors in the same place.** Point an unmodified Sentry SDK at Supermetry, or send logs, metrics and traces with OpenTelemetry. Emails, IP addresses and tokens it recognises are removed before an event is stored. Images you attach are stored as they are.
- **More than pageviews.** Goals, funnels, revenue, retention, user journeys, Web Vitals, heatmaps and session replay, all in the open-source release. No feature locks.
- **Yours to leave.** Apache-2.0, a REST API, an MCP endpoint for AI assistants, CSV export, scheduled exports to S3-compatible storage, and imports from Google Analytics 4, Plausible, Matomo, Umami, Mixpanel and Amplitude.

## A quick tour

<table>
  <tr>
    <td width="50%" valign="top">
      <img src="docs/assets/readme/realtime.webp" alt="Realtime view with the number of visitors on the site now, a bar chart of visitors per minute, and lists of top pages and entry pages">
      <h3>Realtime</h3>
      Who is on the site right now, visitors per minute, and the pages, sources and countries they come from. Updates about a second after a visit.
    </td>
    <td width="50%" valign="top">
      <img src="docs/assets/readme/journeys.webp" alt="User journeys as a flow diagram in four steps, from the first page through pricing and signup to checkout, with the number of visitors at every step and at every exit">
      <h3>User journeys</h3>
      See the paths people take from any start page, step by step, and where they leave.
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <img src="docs/assets/readme/revenue.webp" alt="Revenue report with total and average revenue, a bar chart of revenue per day over 30 days, and tables of revenue by source, channel and campaign">
      <h3>Revenue</h3>
      Revenue over time, attributed to the sources, channels and campaigns that brought it in.
    </td>
    <td width="50%" valign="top">
      <img src="docs/assets/readme/vitals.webp" alt="Web Vitals report with the 75th percentile of LCP, CLS, INP, FCP and TTFB and their ratings, a line chart of LCP per day, and a table by page">
      <h3>Web Vitals</h3>
      LCP, CLS, INP, FCP and TTFB from real visitors, with a daily trend and a breakdown by page, device and country.
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <img src="docs/assets/readme/issue.webp" alt="An issue in App Monitoring: an AttributeError with 64 events, buttons to resolve or ignore it, a rising chart of events per day, the release that introduced it, and the newest event with the source lines around the error">
      <h3>Issues</h3>
      Errors from your Sentry SDK, grouped into issues, with events per day and the releases and environments they come from.
    </td>
    <td width="50%" valign="top">
      <img src="docs/assets/readme/stack-trace.webp" alt="One event of the issue: the unhandled AttributeError with its stack trace, the source lines around each frame, and the breadcrumbs before the error">
      <h3>Stack traces</h3>
      The failing line in its source code, the steps that led to it, and details of the system it ran on.
    </td>
  </tr>
</table>

<p align="center"><sub>The pictures show sample data: the built-in demo project and an example shop.</sub></p>

## Features

**Analytics**
- Visitors, visits, pageviews, bounce rate, visit duration and time on page, with a realtime view and comparison with the previous period or year.
- Breakdowns by page, entry and exit page, source, channel, UTM parameters, country, region, city, language, browser, operating system and device. Filters on any dimension, and saved segments.
- Custom events and properties, goals, funnels, revenue, retention cohorts, user journeys and annotations on the chart.
- Short links with UTM tags, expiry, click limits and a QR code, and tracking pixels and badges for places a script cannot run, such as emails and READMEs.

**Product analytics**
- Web Vitals (LCP, CLS, INP, FCP, TTFB), heatmaps with click and scroll maps, and session replay. Heatmaps and replay are opt-in per project, and replay also needs `SUPERMETRY_REPLAY_ENABLED=true` on the server.
- Replays always mask hidden fields and fields marked for passwords, one-time codes or cards. **Mask page content** also hides texts and input, but not images.
- A sessions explorer, an events explorer and user profiles with `identify` (on for new projects; you can turn them off per project).

**App Monitoring**
- Errors from unmodified Sentry SDKs, grouped into issues with search, comments, merge and regressions by release. Tested with the JavaScript browser, Node, Python, Go, PHP, Ruby, Java and .NET SDKs. Logs from the Go SDK need version 0.3.0 or newer.
- Readable stack traces from source maps, ProGuard mappings and native debug files, uploaded with `sentry-cli`.
- Releases with crash-free users and sessions, transactions and traces, cron monitors, user feedback and alert rules.
- Logs, metrics and traces from OpenTelemetry (OTLP).
- Not supported: session replay, profiles and `Sentry.metrics` from the Sentry SDK, and importing old Sentry issues. [Move from Sentry](docs/guide/migrate-from-sentry.md) has the details.

See [docs/features.md](docs/features.md) for the full list.

**Teams and integrations**
- Organizations and projects, roles, shareable links and API keys. Sensitive actions ask you to confirm who you are.
- Two-factor sign-in, and [single sign-on](docs/guide/single-sign-on.md) with OpenID Connect, tested with Keycloak and Dex.
- The dashboard in 17 languages: English, Spanish, German, French, Brazilian Portuguese, Italian, Dutch, Polish, Turkish, Russian, Arabic (right to left), Hindi, Bengali, Indonesian, Simplified Chinese, Japanese and Korean. The translations are machine-assisted and not yet reviewed by native speakers.
- Alerts with email, webhook, Slack, Discord, Telegram and PagerDuty delivery, and scheduled email reports.
- A REST API and an MCP endpoint, CSV export, and scheduled exports to S3-compatible storage.
- Imports with a preview and undo: files from Google Analytics 4, Plausible, Umami, Mixpanel and Amplitude, or pulled straight from the Plausible, Matomo and Google Analytics 4 APIs.

**Operations**
- PostgreSQL only, with time partitions that are dropped for retention instead of bulk deletes.
- Backup and restore commands, a protected metrics endpoint and a data health page.
- An instance admin console for users, organizations, sites, storage and email settings, with an audit log.
- Country lookups from a bundled [DB-IP](https://db-ip.com) database, with optional region and city detail from [MaxMind GeoLite](https://www.maxmind.com).

## Quick start

To look around without installing, open the [live demo](https://app.supermetry.com/demo?utm_source=github&utm_medium=readme&utm_campaign=supermetry-repo&utm_content=demo-intro): a read-only shop dashboard, no signup.

You need [Docker](https://docs.docker.com/get-started/get-docker/) with the Compose plugin, on Linux or macOS. PostgreSQL is included.

Already running Supermetry, or have a checkout in `~/supermetry`? Skip this and see [Upgrade](deploy/README.md#upgrade).

**1. Install.** The command writes two files to `~/supermetry`, with generated passwords, and starts Supermetry on port 8787, reachable only from this machine:

```sh
curl -fsSL https://github.com/velixio/supermetry/releases/latest/download/install.sh | sh -s -- --mode docker --dir ~/supermetry --base-url http://localhost:8787 --yes
```

Is Supermetry on a remote server? Run `ssh -L 8787:127.0.0.1:8787 user@server` on your computer first and keep it open. To update from the dashboard later, install into `/opt/supermetry` instead: see [what that needs](deploy/README.md#docker-update-from-the-dashboard).

With `--dry-run`, the script still downloads, verifies and runs the installer, which prints the plan without applying it. If Docker needs `sudo` on your machine, use `sudo sh` instead of `sh`.

**2. Create your account.** Open the one-time link below and create the first account. Setup normally signs you in. If the sign-in page appears, use the account you just created.

```sh
cd ~/supermetry
sudo docker compose logs --no-log-prefix supermetry | grep 'setup?token=' | tail -n 1
```

It prints one line like this, with your own token:

```text
http://localhost:8787/setup?token=EXAMPLE7TOKEN2ONLY
```

Leave out `sudo` if step 1 worked without it. Only the newest link works: every restart prints a new one.

**3. Add your site.** Choose **Website** for a tracking snippet. Apps and pixels have separate setup steps. Enter the domain and copy the snippet to every page. For a live site, [set up HTTPS](#going-live) first. Advanced settings include retention and [revenue currency](docs/project-currency.md). You can leave the currency blank. Once set, it is permanent.

```html
<script defer data-site="YOUR_SITE_ID" src="https://analytics.example.com/js/YOUR_SITE_ID.js"></script>
```

The tracker skips `localhost` and loopback addresses by default. To test on `localhost`, add it as the project domain and put `data-allow-localhost` on the script tag. Automated browsers are still ignored.

**4. See the first event.** Open your site in another tab. Look for **First event received** on the installation page.

- **No site yet?** Choose **Explore with demo data** after you sign in: 90 days of sample traffic in a project that deletes itself after 24 hours.
- **Nothing arrives?** Your domain counts with and without `www.`. If the page is on any other host, the install page names it, with a button to allow it. Browsers that send Do Not Track or Global Privacy Control are not counted, and an ad blocker can stop the script.

### Going live

1. Put an HTTPS [reverse proxy](deploy/README.md#reverse-proxy) in front of `127.0.0.1:8787`.
2. In `~/supermetry/.env`, set `SUPERMETRY_BASE_URL=https://analytics.example.com`, using your own address.
3. In `~/supermetry`, run `docker compose up -d` (with `sudo` if step 1 needed it).
4. Open the new address and sign in. If you already added a site, replace its snippet with the new one from **Settings, Installation**.

### Other ways to install

**Linux without Docker.** This runs Supermetry as a systemd service. You need systemd, PostgreSQL 14 or newer (18 is what CI tests) with an empty database, and `pg_dump` and `pg_restore` of the server's major version or newer. The installer asks for the rest:

```sh
curl -fsSL https://github.com/velixio/supermetry/releases/latest/download/install.sh | sh
```

**Windows.** With Docker Desktop running, use PowerShell and answer `docker` when asked for the install mode. Then [get the setup link in PowerShell](deploy/README.md#create-the-first-account).

```powershell
irm https://github.com/velixio/supermetry/releases/latest/download/install.ps1 | iex
```

**Docker Compose from a checkout.** Use this or the installer. Both can share the same project and data even in different folders. Edit the root `.env` before starting the bundled database.

```sh
git clone https://github.com/velixio/supermetry.git && cd supermetry
cp .env.example .env    # then set SUPERMETRY_SECRET_KEY and POSTGRES_PASSWORD in .env
docker compose -f deploy/docker-compose.yml --profile bundled-db up -d
```

It runs the published image; add `--build` to build your checkout. Checkout builds report `dev` by default, so **System update** cannot compare them with a published release. See [Docker Compose by hand](deploy/README.md#docker-compose-by-hand).

**Kubernetes:** use the [Helm chart](deploy/helm/supermetry). **Hosted platforms** with a managed PostgreSQL ([details](deploy/README.md#one-click-deploy)):

[![Deploy to Render](https://render.com/images/deploy-to-render-button.svg)](https://render.com/deploy?repo=https://github.com/velixio/supermetry)
[![Deploy to DigitalOcean](https://www.deploytodo.com/do-btn-blue.svg)](https://cloud.digitalocean.com/apps/new?repo=https://github.com/velixio/supermetry/tree/main)

[deploy/README.md](deploy/README.md) covers unattended installs, upgrades, backups and proxies, and [Configuration](docs/guide/configuration.md) explains the server settings. Docker images are for amd64 and arm64; [release binaries](https://github.com/velixio/supermetry/releases/latest) also cover 32-bit Raspberry Pi.

## Supermetry vs Plausible, Umami and Google Analytics

| | Supermetry | Plausible CE (self-hosted) | Umami | Google Analytics |
|---|---|---|---|---|
| Self-hosted | Yes | Yes | Yes | No |
| License | Apache-2.0 | AGPL-3.0 | MIT | Proprietary |
| What you run | One Go binary + PostgreSQL | Elixir app + PostgreSQL + ClickHouse | Node.js app + PostgreSQL | Nothing; Google hosts it |
| Cookies | None | None | None | Yes |
| Errors from Sentry SDKs | Yes | No | No; its own script records browser errors | No |
| Funnels, journeys and revenue | Yes | No (Plausible Cloud only) | Yes | Yes |
| Session replay and heatmaps | Yes (opt-in) | No | Yes | No |

<sub>Checked in December 2026 against the source of [Plausible Community Edition 3.2.2](https://github.com/plausible/analytics/tree/v3.2.2) and [Umami 3.5.1](https://github.com/umami-software/umami/tree/v3.5.1), and Google's guide to [exception events](https://developers.google.com/analytics/devguides/collection/ga4/exceptions). Corrections are welcome in an issue.</sub>

## Privacy modes

Website analytics collects page paths, referrers and campaigns by default. It uses no cookies and stores no raw visitor IPs. Dashboard sign-in uses cookies and records the login IP in the account session. For the strictest setup, switch the whole server to anonymous mode.

| | `anonymous` | `identified` (default) |
|---|---|---|
| Visitors, visits, pageviews and charts over time | yes | yes |
| Country, device, browser and operating system | yes | yes |
| Page paths | replaced by a placeholder unless you list public paths | yes (query strings are always dropped) |
| Sessions and events explorers, imports | no | yes |
| Sources, channels, referrers, UTM campaigns, event properties, user profiles | no | yes, in projects with profiles on (the default for new projects) |

Set `SUPERMETRY_TRACKING_MODE=anonymous` on the server to choose the strictest mode, and turn **profiles** off in a project's settings to stop keeping sources, referrers, campaigns and event properties for that project. Session replay, with [masking](docs/tracking-privacy.md#what-masking-covers), and heatmaps are separate opt-ins. See [Tracking and privacy](docs/tracking-privacy.md) for exactly what each setting records.

## FAQ

- **Does it contact outside services?** Yes, by default for admin update checks and missing crash symbols. [Block outbound internet access](docs/guide/configuration.md#outbound-requests) to stop both.
- **[What should I back up?](deploy/README.md#backup-and-restore)** Save the database, settings including `SUPERMETRY_SECRET_KEY`, and replay storage separately.
- **[How do I update?](deploy/README.md#upgrade)** Use the dashboard where supported or update manually. [Going back](deploy/README.md#go-back-to-the-previous-version) may require a pre-update backup.
- **[Can I run without email?](deploy/README.md#email-smtp-optional)** Yes. Share invitation links privately and use the command line for password resets.

<details>
<summary><b>Is Supermetry a Google Analytics alternative?</b></summary>

Yes. It measures visitors, pageviews, sources, goals and conversions without cookies, and the data stays in your own PostgreSQL database.
</details>

<details>
<summary><b>How is it different from Plausible or Umami?</b></summary>

Mostly in what you run and what is included. Plausible's self-hosted edition needs ClickHouse next to PostgreSQL and has no funnels or revenue. Umami has funnels, revenue, retention, session replay, heatmaps and browser error tracking, and runs on Node.js. Supermetry is a single Go binary with PostgreSQL, and also takes errors, logs and traces from Sentry SDKs and OpenTelemetry, from browsers and servers.

You can bring your history along: see [Migrate from Plausible](docs/guide/migrate-from-plausible.md) and [Migrate from Umami](docs/guide/migrate-from-umami.md) for what is imported. Goals and funnels are created again by hand.
</details>

<details>
<summary><b>Does it use cookies or store IP addresses?</b></summary>

Website analytics uses no cookies. It uses visitor IPs for location and daily visitor counts without saving the raw addresses. Signed-in dashboard accounts use cookies and store login IPs. See [Tracking and privacy](docs/tracking-privacy.md).
</details>

<details>
<summary><b>Do I need a cookie banner?</b></summary>

That depends on the laws that apply to you and on what else your site runs, so ask your own counsel. Supermetry is designed to need as little consent as possible: no cookies, no raw IPs and no cross-site tracking, and it honours Do Not Track and Global Privacy Control.
</details>

<details>
<summary><b>What about ad blockers?</b></summary>

The tracker sends events to neutral, per-site URLs with ordinary requests, without the well-known names that many blocker rules look for. To also count visitors whose blocker blocks the Supermetry domain itself, serve tracking from your own domain through a small proxy (nginx, Caddy, Cloudflare Worker or Next.js; the filled-in configuration is in Settings → Installation), or send events from your server. See [Ad blockers](docs/guide/ad-blockers.md).
</details>

<details>
<summary><b>Can I move my existing data in?</b></summary>

Yes, from Google Analytics 4, Plausible, Matomo, Umami, Mixpanel and Amplitude. Each import shows a preview and can be undone. You can export to CSV, or on a schedule to S3-compatible storage.
</details>

<details>
<summary><b>What does it need to run?</b></summary>

One Linux server with Docker, or PostgreSQL 14 or newer and the binary. Memory use depends on your traffic; the [soak test](tools/bench/soak/README.md) measures it on your hardware.
</details>

<details>
<summary><b>Is there a hosted version?</b></summary>

An EU-hosted Cloud is open: [start free](https://app.supermetry.com/signup?utm_source=github&utm_medium=readme&utm_campaign=supermetry-repo&utm_content=faq-signup) (the Free plan today; paid plans are coming soon) or [try the live demo](https://app.supermetry.com/demo?utm_source=github&utm_medium=readme&utm_campaign=supermetry-repo&utm_content=faq-demo). Self-hosting stays free and complete.
</details>

## Documentation

- [Configuration](docs/guide/configuration.md)
- [What is kept after the retention period](docs/guide/retention.md)
- [Ad blockers](docs/guide/ad-blockers.md)
- [Desktop and mobile apps](docs/guide/apps.md)
- App Health client kits: [TypeScript](sdk/typescript/README.md) and [Python](sdk/python/README.md), MIT licensed, no dependencies
- SDKs and integrations (see [sdk/SPEC.md](sdk/SPEC.md)):
  - Browser and frameworks: [JavaScript](sdk/js/README.md), [React](sdk/react/README.md), [Vue](sdk/vue/README.md), [Next.js](sdk/nextjs/README.md), [Remix](sdk/remix/README.md), [Astro](sdk/astro/README.md)
  - Server: [Node.js](sdk/node/README.md), [Express](sdk/express/README.md), [Laravel](sdk/laravel/README.md), [Ruby](sdk/ruby/README.md), [Rust](sdk/rust/README.md)
  - Mobile: [iOS (Swift)](sdk/ios/README.md), [Android (Kotlin)](sdk/android/README.md), [React Native](sdk/react-native/README.md)
  - Platforms: [Ghost](sdk/ghost/README.md), [Shopify](sdk/shopify/README.md)
- [Migrate from Plausible](docs/guide/migrate-from-plausible.md) and [Migrate from Umami](docs/guide/migrate-from-umami.md)
- [Move from Sentry](docs/guide/migrate-from-sentry.md), [source maps](docs/guide/source-maps.md) and [observability](docs/guide/observability.md) for App Monitoring
- [Collect errors without changing the app](docs/guide/collect-without-code.md)
- [Instance admin API](docs/guide/instance-admin-api.md)
- [Changelog](CHANGELOG.md) and the [full feature list](docs/features.md)
- [Tracking and privacy](docs/tracking-privacy.md)
- [API](docs/api.md) and [API authentication](docs/api-auth.md), with its [error codes](docs/api-errors.md)
- [Authorization](docs/authorization.md)
- [Single sign-on](docs/guide/single-sign-on.md)
- [Notifications](docs/guide/notifications.md)
- [Stripe revenue](docs/guide/stripe.md)
- Full docs at [supermetry.com/docs](https://supermetry.com/docs/?utm_source=github&utm_medium=readme&utm_campaign=supermetry-repo&utm_content=docs-link)

## Build from source

You need Go and [Bun](https://bun.sh).

```sh
make build                       # builds the dashboard, then the binary in bin/
export SUPERMETRY_DATABASE_URL=postgres://user:pass@127.0.0.1:5432/supermetry
export SUPERMETRY_SECRET_KEY=$(openssl rand -base64 32)
export SUPERMETRY_BASE_URL=http://localhost:8787
./bin/supermetry
```

Migrations run at startup. `bin/supermetry --help` lists the other commands (`backup`, `restore`, `migrate`, `close-days`, `geoip`).

## Development

You need Go, [Bun](https://bun.sh) and Docker. No database settings are needed: unless `.env` sets
`SUPERMETRY_DATABASE_URL` (or `SUPERMETRY_TEST_DSN` for tests), `make` starts PostgreSQL in Docker on
port 5433 and uses it. `make dev-db-down` stops it; its data is kept.

```sh
make dev     # watch mode: open http://localhost:8787 (UI hot reload, Go restarts on change; listens on 127.0.0.1 only)
make run     # embedded build served on :8787
make dev-embedded  # one-shot embedded UI build and run, no watching
make test    # Go tests
make lint    # go vet and gofmt
```

Dashboard code is in `web/` and uses Bun (`bun install --frozen-lockfile`, `bun run test`).

## Contributing and security

Issues and pull requests are welcome. See [CONTRIBUTING.md](.github/CONTRIBUTING.md). Report vulnerabilities privately as described in [SECURITY.md](.github/SECURITY.md).

If Supermetry is useful to you, a star helps other people find it.

## License

[Apache-2.0](LICENSE). Third-party notices are in [NOTICE](NOTICE) and [THIRD_PARTY.md](THIRD_PARTY.md).

[![views](https://app.supermetry.com/px/zfjiv7psp4ed.svg?c=github-supermetry&style=stats)](https://supermetry.com/?utm_source=github&utm_medium=readme&utm_campaign=supermetry-repo&utm_content=views-badge)
