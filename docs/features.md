# Features

Supermetry compared with Plausible, Umami and OpenPanel, feature by feature.
✓ has it · – lacks it · ? not verified yet.
**Supermetry**: ✅ done · ⏳ in progress · ❌ not started · ⏸ deferred.
Last updated 2026-12-22. Umami's Funnels, Revenue, Retention, Journeys, Session replay, Heatmaps, Search Console and Database cells were checked against the [Umami 3.5.1 source](https://github.com/umami-software/umami/tree/v3.5.1) on that date; other comparison cells are older. Cells marked `?` have not been checked against the other product yet.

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
| Session replay | – | ✓ | ✓ | ✅ (off by default: needs `SUPERMETRY_REPLAY_ENABLED=true` on the server and opt-in per project) |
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
| App health for desktop, mobile and backend apps | ? | ? | ? | ✅ (app projects with a write-only ingest key, crash and error reports grouped into issues, crash-free users and sessions, regressions by release, compatibility matrix, releases page, issue alerts, TypeScript and Python client kits, read-only MCP tools) |
| App Monitoring: Sentry SDK compatibility | ? | ? | ? | ✅ (point an unmodified Sentry SDK at the project DSN; tested end to end with the JavaScript browser, Node, Python and Go SDKs; DSN keys with allowed origins and revoke; per-SDK setup screen; event detail with exception chain, in-app frames, breadcrumbs, contexts and tags; inbound filters with per-project switches; app user erasure; app data in the site export) |
| App Monitoring: issues and releases | ? | ? | ? | ✅ (issues grouped by in-app frames, with anonymous functions told apart by source line; search, bulk actions, merge, comments, activity and user feedback; releases list, detail, compare and health; deploy markers; attachments; suspect commits from release commit data in `internal/appquery/suspects.go`) |
| App Monitoring: symbolication | ? | ? | ? | ✅ (JavaScript source maps uploaded with unmodified `sentry-cli`, `@sentry/vite-plugin` or the `sentry` CLI; ProGuard mappings; native debug files with minidump stack walking; symbols settings page; see `docs/guide/source-maps.md`) |
| App Monitoring: performance and traces | ? | ? | ? | ✅ (transaction list and detail, trace page with a span waterfall, span rollups) |
| App Monitoring: logs and metrics | ? | ? | ? | ✅ (logs and metrics explorers; OTLP ingest in `internal/otlpingest`; per-project quotas) |
| App Monitoring: alerts, silences and incidents | ? | ? | ? | ✅ (alert rules with a rule builder (triggers, filters, actions), alert silences, incident list, notification history; see `docs/guide/observability.md`) |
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
| Hash-based routing, form submissions | ✓ | ✓ | ✓ | ✅ (per-site setting) |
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
| Alerts: traffic spike or drop, goal hit | ✓ (email, traffic spike) | – | ✓ | ✅ |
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
| SSO / OIDC | ✓ (enterprise) | ? | ? | ⏸ |

## Self-hosting

| Feature | Plausible | Umami | OpenPanel | Supermetry |
|---|---|---|---|---|
| No ClickHouse | – | ✓ | – | ✅ |
| Single binary | – | – | – | ✅ |
| Database | PG + ClickHouse | PG | PG + ClickHouse + Redis | PG only |
| Minimum RAM | ~2 GB | ~150 MB | 2 GB | ⏳ (idle: ~40 MB new, ~65–75 MB after traffic; target <50 MB) |
| Protected metrics endpoint | ✓ | ? | ? | ✅ (`SUPERMETRY_METRICS_TOKEN` or localhost only) |
| Data retention / purge | ? | – | ? | ✅ (per site, partition drop) |
| Automatic rollup backfill after upgrades | – | – | – | ✅ (progress on Data health) |
| Docker image | ✓ | ✓ | ✓ | ✅ (`deploy/Dockerfile`, `deploy/docker-compose.yml`) |
| Release binaries, systemd unit, install docs | – | – | – | ✅ (`deploy/install.sh`, `deploy/supermetry.service`, `deploy/README.md`) |
| Safe installer dry-run and compatibility checks | ? | ? | ? | ✅ (`supermetry install --dry-run`, PostgreSQL 14+) |
| Backup and restore command | – | – | – | ✅ (`supermetry backup`, `supermetry restore`) |
| Fast local, full CI, and API-session end-to-end test lanes | ? | ? | ? | ✅ |
| License | AGPL-3.0 | MIT | AGPL-3.0 | ✅ (Apache-2.0, `LICENSE`) |

## Priority

Most used features first: what people look at every day, then what they configure, then integrations.
Hosting, docs, Docker, security and optimisation come later (user, 2026-10-08).

### Build now (most used)

1. ~~Entry and exit pages~~ ✅ (already built)
2. ~~Region and city breakdowns~~ ✅
3. ~~Automatic outbound-link, file-download and 404 tracking~~ ✅
4. ~~Click tracking from HTML attributes~~ ✅
5. ~~Site exclusion rules: IP ranges, paths~~ ✅
6. ~~Saved segments~~ ✅
7. ~~Revenue goals~~ ✅
8. ~~Stats API: timeseries, breakdowns, realtime~~ ✅
9. ~~Full CSV export of every report~~ ✅
10. ~~User journeys / path flow~~ ✅
11. ~~Retention report~~ ✅ (cross-day for identified profiles; same-day for anonymous visitors)
12. ~~Alerts: traffic spike or drop, goal hit~~ ✅ (spike window is the whole local day for now)
13. ~~Annotations on the chart~~ ✅
14. ~~Importers from Plausible and Umami~~ ✅ (GA4 CSV added with preview and undo)
15. ~~Webhooks, Slack and Discord~~ ✅
16. ~~MCP server for AI assistants~~ ✅
17. ~~Web Vitals~~ ✅
18. ~~User profiles and `identify`~~ ✅ (per-project setting, D40)
19. ~~Heatmaps: aggregated click grid and scroll map~~ ✅ (opt-in per site)
20. ~~Richer realtime (live feed, per-minute chart, all breakdowns) and SVG country flags~~ ✅
21. ~~Exact five-minute distinct live visitor counts with three-product accuracy observation~~ ✅
22. ~~Replay triage: search, duration/event filters, saved recordings and responsive list layouts~~ ✅
23. ~~Notification delivery history, retries, retention and editable channel templates~~ ✅
24. ~~Revenue report with breakdowns, attribution and customers~~ ✅
25. ~~Short links and tracking pixels~~ ✅
26. ~~Cohorts and power users~~ ✅
27. ~~Importers: GA4, Mixpanel, Amplitude~~ ✅
28. ~~Google Search Console integration~~ ✅
29. ~~Custom dashboards (viewer and editor)~~ ✅
30. ~~Instance admin console and two-factor policy~~ ✅
31. ~~Install recipes, full report dialog and exports~~ ✅
32. ~~Interface languages (Spanish and German first translations)~~ ✅
33. ~~Pixel analytics projects and opt-in open GitHub counters~~ ✅
34. ~~GitHub star tracking per organization: each organization tracks its own repositories (5 by default, adjustable per organization): webhook, per-user event log, hourly and daily charts, daily reconcile; page at /app/{org}/github-stars, readable by every member and managed by owners and admins; opt-in public star-count endpoint `GET /api/github/stars/{owner}/{name}` returning `{"stars":N}`~~ ✅
35. ~~Admin storage estimates per site and organization, with logical PostgreSQL bytes plus replay recording/CSS blobs~~ ✅
36. ~~App health: app projects with ingest keys, `POST /api/public/v1/app-events`, issues with resolve/regress by release, crash-free users and sessions, compatibility and releases pages, four app alert kinds, MIT client kits for TypeScript and Python (`sdk/`)~~ ✅
37. ~~Stripe revenue integration: webhook purchases, renewals and refunds with cookieless attribution~~ ✅

### Later

- ~~LICENSE file~~ ✅, ~~Docker image, release binaries, systemd unit, installer~~ ✅, ~~backup/restore~~ ✅
- ~~Server-side events API docs~~ ✅ (`docs/api.md`); landing page and docs (Astro + Starlight)
- ~~Trust fixes T1–T8~~ ✅; full security review still to do
- ~~Accuracy check (reference, 0 mismatches)~~ ✅; real-traffic comparison with Plausible (`tools/bench/accuracy/compare_live.py`) and product benchmark (D25) ⏳
- Optimisation: ~~startup time~~ ✅ (9.8 s → 160 ms), idle RAM (~40 MB on a new server, ~65–75 MB after a burst of traffic; target <50 MB in both; see `tools/bench/idle`), product benchmark (D25)

Deferred: AI insights, SSO/OIDC, Camo IP-range verification, and more open-counter hosts.
