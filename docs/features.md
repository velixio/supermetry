# Features

Supermetry compared with Plausible, Umami and OpenPanel, feature by feature.
✓ has it · – lacks it · ? not verified yet.
**Supermetry**: ✅ done · ⏳ in progress · ❌ not started · ⏸ deferred.
Last updated 2026-12-22. Umami's Funnels, Revenue, Retention, Journeys, Session replay, Heatmaps, Search Console and Database cells were checked against the [Umami 3.5.1 source](https://github.com/umami-software/umami/tree/v3.5.1) on that date. The Plausible and Umami cells for Sentry SDK compatibility were checked against [Plausible 3.2.2](https://github.com/plausible/analytics/tree/v3.2.2) and Umami 3.5.1 on that date too. Other comparison cells are older. Cells marked `?` have not been checked against the other product yet.

## Analytics

| Feature | Plausible | Umami | OpenPanel | Supermetry |
|---|---|---|---|---|
| Visitors, pageviews, bounce rate, visit duration | ✓ | ✓ | ✓ | ✅ |
| Realtime view | ✓ | ✓ | ✓ | ✅ (live feed, per-minute chart) |
| Compare with the previous period | ✓ | ✓ | ? | ✅ (previous period, previous year) |
| Periods incl. 28d, 91d, 6mo | ✓ | ✓ | ? | ✅ |
| Time on page and exit rate | ✓ | – | ? | ✅ |
| Filters on any dimension | ✓ | ✓ | ✓ | ✅ (Add-filter picker with value suggestions) |
| Sessions explorer and session timeline | – | ✓ | ✓ | ✅ |
| Events and properties explorer | – | ✓ | ✓ | ✅ |
| Page, source, country, browser, OS and device breakdowns | ✓ | ✓ | ✓ | ✅ |
| UTM breakdowns | ✓ | ✓ | ✓ | ✅ (raw `utm_source` stored separately from the blended source) |
| Entry and exit pages | ✓ | ✓ | ✓ | ✅ |
| Region and city | ✓ | ✓ | ✓ | ✅ (Location breakdowns plus the dashboard Where card) |
| Weekday × local-hour traffic grid | ✓ | ✓ | ? | ✅ (site-timezone visitors and pageviews within raw retention) |
| Dashboard geography and weekly rhythm cards | ✓ | ✓ | ? | ✅ (linked map/list, country details, locale-aware 168-cell rhythm) |
| Cross-organization sites overview with recent traffic | ✓ | ✓ | ? | ✅ (cards/table, search, sorting, periods, live and install status) |
| Responsive polished dashboard controls and hierarchy | ? | ? | ? | ✅ (styled range picker, mobile filter sheet, accessible empty states) |
| Custom events and props | ✓ | ✓ | ✓ | ✅ |
| Goals | ✓ | ✓ | ? | ✅ |
| Funnels | ✓ (not in CE) | ✓ | ✓ | ✅ |
| Revenue goals | ✓ (paid) | ✓ | ✓ | ✅ |
| Saved segments | ✓ | ✓ | ✓ | ✅ |
| Annotations on the chart | – | ✓ | – | ✅ |
| Retention (cohort) report | – | ✓ | ✓ | ✅ (cross-day with profiles; same-day for anonymous) |
| User journeys / path flow | ✓ (paid) | ✓ | ✓ | ✅ |
| Web Vitals | – | ✓ | ? | ✅ (full script: LCP, CLS, INP, FCP, TTFB) |
| Session replay | – | ✓ | ✓ | ✅ (off by default: needs `SUPERMETRY_REPLAY_ENABLED=true` on the server and opt-in per project; search, duration and event filters, saved recordings) |
| Heatmaps | – | ✓ | – | ✅ (aggregated clicks + scroll map, opt-in) |
| User profiles and `identify` | – | ✓ | ✓ | ✅ (on for new projects in the default tracking mode, off per project) |
| Saved cohorts and power users | – | ✓ | ? | ✅ (identified mode with profiles; condition builder, size and sample on demand, cohort as dashboard filter, top profiles by sessions or events) |
| Revenue report: orders, average order value, revenue per visitor, repeat purchases, breakdowns and attribution | ✓ (paid) | ✓ | ? | ✅ (by country, region, source, campaign, page or product; first-click, last-click or event attribution with a 1 to 90 day lookback; customers table in identified mode; CSV) |
| Search Console queries and pages | ✓ | – (Umami Cloud only) | ? | ✅ (Google OAuth, sealed tokens, daily sync, disconnect deletes tokens and data; needs `SUPERMETRY_GSC_CLIENT_ID` and `SUPERMETRY_GSC_CLIENT_SECRET`) |
| Stripe revenue: purchases, renewals and refunds | ? | ? | ? | ✅ (signed per-site webhook, no API key; attributed to the visit's source and campaign through a 24 hour id passed as `client_reference_id`, renewals keep the first channel; refunds in a ledger; zero- and three-decimal currencies) |
| Custom dashboards | ? | ? | ? | ✅ (saved per-site layouts of nine widget kinds, switcher, editor with reorder and resize, per-dashboard period and filters, default dashboard) |
| "View full report" dialog for breakdown cards | ? | ? | ? | ✅ (search, sort, keyboard operable; export to CSV or JSON with column choice) |
| Short links and tracking pixels | ? | ✓ | ? | ✅ (`/l/{slug}`, `/px/{id}.gif`, default UTM tags, expiry, click limits, QR code, per-link stats) |
| Pixel analytics projects and open GitHub counters | ? | ? | ? | ✅ (aggregate-only GIF pixels, branded SVG badges, snippets and a dedicated dashboard; open counters are opt-in) |
| GitHub star history | ? | ? | ? | ✅ (each organization tracks its own repositories, 5 by default; webhook, hourly and daily charts, event log; managed by owners and admins; opt-in public count at `GET /api/github/stars/{owner}/{name}`) |
| App health for desktop, mobile and backend apps | ? | ? | ? | ✅ (app projects with a write-only ingest key, crash and error reports grouped into issues, crash-free users and sessions, regressions by release, compatibility matrix, releases page, issue alerts, TypeScript and Python client kits, read-only MCP tools) |
| App Monitoring: Sentry SDK compatibility | – | – (own script for browser errors) | ? | ✅ (point an unmodified Sentry SDK at the project DSN; tested end to end with the JavaScript browser, Node, Python and Go SDKs; DSN keys with allowed origins and revoke; per-SDK setup screen; event detail with exception chain, in-app frames, breadcrumbs, contexts and tags; inbound filters with per-project switches; app user erasure; app data in the site export) |
| App Monitoring: issues and releases | ? | ? | ? | ✅ (issues grouped by in-app frames, with anonymous functions told apart by source line; search, bulk actions, merge, comments and activity; user feedback per issue and per project; releases list, detail, compare and health; deploy markers; attachments; suspect commits from release commit data in `internal/appquery/suspects.go`) |
| App Monitoring: symbolication | ? | ? | ? | ✅ (JavaScript source maps uploaded with unmodified `sentry-cli`, `@sentry/vite-plugin` or the `sentry` CLI; ProGuard mappings; native debug files with minidump stack walking; symbols settings page; see `docs/guide/source-maps.md`) |
| App Monitoring: performance and traces | ? | ? | ? | ✅ (transaction list and detail, trace page with a span waterfall, span rollups) |
| App Monitoring: logs and metrics | ? | ? | ? | ✅ (logs and metrics explorers; OTLP ingest in `internal/otlpingest`; per-project quotas; Go SDK logs need version 0.3.0 or newer) |
| App Monitoring: alerts, silences and incidents | ? | ? | ? | ✅ (alert rules with a rule builder (triggers, filters, actions), alert silences, incident list, notification history; see `docs/guide/apps.md`) |
| App Monitoring: cron monitors | ? | ? | ? | ✅ (monitors settings page; missed check-in detection in `internal/appmonitors`) |
| AI insights | – | ? | ✓ | ⏸ |

## Tracking

| Feature | Plausible | Umami | OpenPanel | Supermetry |
|---|---|---|---|---|
| Script under 1 KB gzip | ✓ | – | – | ❌ (a new site's script is 2.7 KB; 1.4 KB with every automatic event off; the generic `/js/script.js` is 1.25 KB) |
| No cookies | ✓ | ✓ | ✓ | ✅ |
| SPA pageviews | ✓ | ✓ | ✓ | ✅ |
| Scroll depth and engagement time | ✓ | – | ? | ✅ |
| Automatic outbound-link, file-download and 404 tracking | ✓ | ✓ | ✓ | ✅ (on by default in the per-site script) |
| Click tracking from HTML attributes | ✓ | ✓ | ✓ | ✅ (`data-supermetry-event`) |
| Server-side events API, with examples | ✓ | ✓ | ✓ | ✅ (`docs/api.md`) |
| Bot filtering; IP, path and country exclusion | ✓ | ✓ | ✓ | ✅ |
| Per-site tracker settings (served script) | ✓ | – | – | ✅ (outbound, downloads, forms, 404, hash routing, clicks, Web Vitals, heatmaps) |
| Install recipes with copy buttons and a verify check | ? | ? | ? | ✅ (HTML, React, Next.js, Vue, Nuxt, SvelteKit, Astro, Remix, Angular, WordPress, Shopify, Tag Manager, curl, Node.js, Python, Go) |
| Install status from accepted-event last seen | ✓ | ? | ? | ✅ (Waiting, Receiving within 24h, Quiet with last seen) |
| Hash-based routing, form submission attempts | ✓ | ✓ | ✓ | ✅ (per-site setting) |
| Do Not Track / GPC, visitor opt-out | ✓ (opt-out) | ✓ (DNT) | – | ✅ (respected by default; `supermetry.optOut()`) |
| Consent mode, manual pageviews, `beforeSend` hook | – | ✓ | ✓ (consent) | ✅ |
| npm tracker package | ✓ | – | ✓ | ✅ |
| Mobile SDKs | – | – | ✓ | ✅ (Swift `sdk/ios`, Kotlin `sdk/android`, React Native `sdk/react-native`) |

## Team, sharing and API

| Feature | Plausible | Umami | OpenPanel | Supermetry |
|---|---|---|---|---|
| Teams / orgs with roles | ✓ | ✓ | ✓ | ✅ |
| Per-site access | ✓ | ✓ | ? | ✅ |
| Two-factor auth (TOTP) | ✓ | ✓ | ? | ✅ |
| Instance admin console and a two-factor policy | ✓ (enterprise) | ? | ? | ✅ (users, organizations, sites, estimated site/organization storage, settings, security, and Email (SMTP) with a test email; policy for nobody, instance admins, owners and admins, or everyone with a grace period and audited exemptions) |
| Interface languages | ? | ? | ? | ✅ (English plus 16 machine-assisted translations, not yet reviewed by native speakers; Arabic is laid out right to left; every message catalogue is translated and a test keeps it so; country names follow the language; pseudo-locale for layout tests; emails, alerts and reports are still English) |
| Account self-service: edit name, change email or password, delete account | ✓ | ✓ | ✓ | ✅ |
| Invite-only signup by default | ✓ (`DISABLE_REGISTRATION`) | – | – | ✅ (`SUPERMETRY_SIGNUP=open` to allow) |
| Audit log | ? | – | – | ✅ |
| Configurable public share links (sections, locked scope, date, theme, opt-in embeds) | ✓ | ✓ | ✓ | ✅ |
| Notification history, retries and editable message templates | ? | – | ? | ✅ |
| Email reports | ✓ | – | ? | ✅ |
| Alerts: traffic spike or drop, goal hit | ✓ (email, traffic spike) | – | ✓ | ✅ (a spike counts the active visitors of the last 60 minutes; a drop that could be chance is not reported) |
| Webhooks, Slack, Discord | – | – | ✓ | ✅ |
| CSV export | ✓ | ✓ | ? | ✅ (every report, streamed) |
| Full export; import from Plausible, Umami, GA4, Mixpanel, Amplitude | ✓ | partial | ✓ | ✅ (file imports with dry-run preview, per-day de-duplication and undo; identifiers and IPs are never stored) |
| Pull imports from Plausible, Matomo and GA4 | ? | ? | ? | ✅ (fetch daily aggregates through each service's API in resumable date-range chunks, then the same preview and undo; Umami imports are file based) |
| Scheduled exports to S3 | ? | ? | ? | ✅ (`internal/exportschedule`; uploaded object is a ZIP with a manifest) |
| Organization settings export and import | ? | ? | ? | ✅ (`internal/orgbundle`; Settings, Exports) |
| Stats API: summary | ✓ | ✓ | ✓ | ✅ |
| Stats API: timeseries, breakdowns, realtime | ✓ | ✓ | ✓ | ✅ |
| API: sessions, raw events, properties, suggestions | – | ✓ | ✓ | ✅ |
| API key management through the API, scoped keys | ✓ (scopes) | ✓ | – | ✅ (`keys:manage`, no escalation) |
| API key expiry and rolling | ? | ? | ? | ✅ (default expiry, checksummed key format, last-use metadata, roll endpoints) |
| Step-up re-authentication for sensitive actions | ? | ? | ? | ✅ (required for exports, settings bundle and pull imports, and member changes) |
| Content-Security-Policy for the dashboard | ? | ? | ? | ✅ (enforced by default; `SUPERMETRY_CSP` sets enforce, report-only or off) |
| API reference in the app + typed client | ✓ (docs) | ✓ (client) | ✓ | ✅ |
| Sites / goals / funnels API | ✓ (not in CE) | ✓ | ✓ | ✅ |
| MCP server for AI assistants | ? | ✓ | ✓ | ✅ |
| SSO / OIDC | ✓ (enterprise) | ? | ? | ✅ ([guide](guide/single-sign-on.md)) |

## Self-hosting

| Feature | Plausible | Umami | OpenPanel | Supermetry |
|---|---|---|---|---|
| No ClickHouse | – | ✓ | – | ✅ |
| Single binary | – | – | – | ✅ |
| Database | PG + ClickHouse | PG | PG + ClickHouse + Redis | PG only |
| Minimum RAM | ~2 GB | ~150 MB | 2 GB | ⏳ (idle: ~45–60 MB new, ~60–70 MB after traffic, as RSS: [how it is measured](../tools/bench/idle/README.md); target <50 MB) |
| Protected metrics endpoint | ✓ | ? | ? | ✅ (`SUPERMETRY_METRICS_TOKEN` or localhost only) |
| Data retention / purge | ? | – | ? | ✅ (per site, partition drop) |
| Automatic rollup backfill after upgrades | – | – | – | ✅ (progress on Data health) |
| Docker image | ✓ | ✓ | ✓ | ✅ (`deploy/Dockerfile`, `deploy/docker-compose.yml`) |
| Release binaries, systemd unit, install docs | – | – | – | ✅ (`deploy/install.sh`, `deploy/supermetry.service`, `deploy/README.md`) |
| Safe installer dry-run and compatibility checks | ? | ? | ? | ✅ (`supermetry install --dry-run`, PostgreSQL 14+) |
| Backup and restore command | – | – | – | ✅ (`supermetry backup`, `supermetry restore`) |
| Fast local, full CI, and API-session end-to-end test lanes | ? | ? | ? | ✅ |
| License | AGPL-3.0 | MIT | AGPL-3.0 | ✅ (Apache-2.0, `LICENSE`) |

### Not available yet

Deferred: AI insights, Camo IP-range verification, and more open-counter hosts.
