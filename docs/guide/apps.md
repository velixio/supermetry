# App Monitoring

App Monitoring shows when apps break, why, and who is affected: grouped issues,
crash-free users and sessions, releases and compatibility. Desktop, mobile and
backend apps can report to it with an unmodified **Sentry SDK** (change only the
DSN), with the Supermetry client kits, or over plain HTTP.

## Sentry SDKs: change the DSN

Create an app project (**Add project**, **App**). **Settings, Installation** shows your
DSN, which looks like `https://<public key>@<your host>/<project id>`, with a
copy button and a snippet per SDK: JavaScript (browser), React, Node, Electron,
Python, Go, PHP, Java, .NET, Ruby, Android and Cocoa. Every snippet sets only two
options, `dsn` and `release`. The snippets for React, PHP, Java, .NET and Ruby end
with a test error; remove it once it has arrived.
Keep the SDK's default settings; its automatic capture of errors and breadcrumbs
works as is.

Not every SDK sends sessions by itself, which crash-free rates by session need:

| SDK | Sessions |
|---|---|
| JavaScript (browser), React, Electron, Android, Cocoa | Sent automatically |
| Node | Sent automatically, for the process or for each HTTP request |
| Python, Ruby | Sent automatically for the requests of supported web frameworks, not by a script |
| .NET | On by default in Android and iOS apps, while the app is in the foreground. Elsewhere only with `options.AutoSessionTracking = true`, one session from start to shutdown; meant for client apps, not for web servers |
| Java | Only where your code calls `Sentry.startSession()` and `Sentry.endSession()` |
| Go, PHP | None |

A Ruby script that ends right after an error waits only one second for it to be sent; in
short scripts on a slow connection, set `config.background_worker_threads = 0` to send at once.

```js
Sentry.init({
  dsn: "https://<public key>@<your host>/<project id>",
  release: "my-app@1.0.0",
});
```

In React, an error boundary keeps the errors it catches to itself. To report these too,
use `Sentry.ErrorBoundary`, or from React 19 on pass `Sentry.reactErrorHandler()` as
`onCaughtError`, `onUncaughtError` and `onRecoverableError` to `createRoot`.

**These SDKs send sessions only when `release` is set. Without it, and with an SDK that sends no sessions, the Releases page falls back to error events for crash-free rates.**

For each session ID in a project, Supermetry keeps the first stored start time and the most severe status it receives. If a device clock runs fast, a later crash report still counts against the same session. Use a new ID for each session.

The Overview totals, daily chart and platform breakdown use tracked sessions for crash-free rates. When session data is missing, they use the available event counts. If sessions lack install IDs, crash-free users still come from events.

The Releases page shows adoption, crash-free sessions and users and session counts per release. Click a release to see its daily crash-free sessions, the session status split (healthy, errored, abnormal, crashed) and handled versus unhandled errors. Abnormal sessions (ANR, app hang) are not counted as crashes. Releases without tracked sessions are marked "from error events".

The DSN public key is meant to ship inside client bundles, so it is shown in
full. In **Settings → Installation**, use **Create a DSN key** for each
environment. Choose a label and any allowed browser origins. Selecting a DSN
updates the OTLP key, SDK examples and test command together. **Manage DSNs**
lets you edit origins or revoke a key. Each key belongs to one app project.

An issue lists every stored event of the selected period, ten at a time, from
the newest or the oldest. The newest event is open: it shows the stack trace with
the frames of your app first, and the source lines around each frame when an
uploaded source map or the SDK provides them. **Show all N frames** adds the
library frames. An event without a stored body (older than 30 days, or from the
native endpoint) shows its frames without source. **Full event detail** shows the exception
chain with in-app frames highlighted, breadcrumbs, contexts (OS, device, app,
runtime, browser), tags and attachments. Screenshots (PNG, JPEG, WebP) show as
thumbnails and text or JSON files open in a viewer, both with a download link;
text is scrubbed like the rest of the event. Files over 1 MiB, anything past 5 MiB
per event and other file types keep their name and size only. Event detail and
attachments are kept for 30 days; the issue and its counts are kept longer. After the
update that adds the user's hash to stored [feedback](#user-feedback), expired event
detail can stay up to 7 days longer, until all stored feedback has been looked at. Messages, emails, tokens, IP addresses,
cookies and query strings are scrubbed before storage. See
[Migrate from Sentry](migrate-from-sentry.md) for what is and is not supported.

The sections below describe Supermetry's own app endpoint and client kits, still
supported and listed under **Legacy kits** on the Installation page.

## Electron apps and native crashes

An Electron app using `@sentry/electron` needs only the DSN changed. JavaScript errors in the main and renderer processes arrive as events; a **native crash** (a crash of Electron itself, such as `process.crash()` or a segfault in a native module) is saved by Crashpad as a minidump and sent by the SDK on the next start. All of them land in the same app project, and events that name the process carry a `process` tag (`main`, `renderer`, `gpu`, `utility` or `other`). The issue list has a **Process** filter (the search term `process:renderer` does the same), and an issue's detail page has a **Process** breakdown. Errors from different processes can group together.

```js
const Sentry = require("@sentry/electron/main");
Sentry.init({ dsn: "https://<public key>@<your host>/<project id>", release: "my-app@1.0.0" });
```

If your app drops events in `beforeSend` (for example until the user consents), the SDK routes native crashes through the same hook, so a `beforeSend` that returns `null` sends no crash report either.

The SDK's optional `electronMinidumpIntegration` lets Electron upload the dump itself. Supermetry puts the event together that comes with it in parts. A crash of a renderer or GPU process then has only the release, environment, user and tags that the SDK knew when the app started, and no breadcrumbs, and `beforeSend` is not asked, so keep the default integration if you need consent. This is tested with uploads made after the source of `@sentry/electron` 8.6.0, not yet with a running app.

Other Crashpad clients can post a dump straight to `POST /api/<project id>/minidump/` as `multipart/form-data` (up to 100 parts). Use `upload_file_minidump` for the dump and `sentry` for optional event JSON (up to 1 MiB, also in parts `sentry__1`, `sentry__2` and so on). Other accepted fields are `sentry[release]`, `sentry[environment]`, `sentry[dist]`, `sentry[user][id]`, `sentry[tags][<key>]`, `sentry___initialScope` as a fallback, and Crashpad's `prod`, `ver`, `ptype` and `platform`. If the event cannot be read, for example because a part is missing, the crash is stored without it and counts as **Crash dump without its event** on the **Data health** page. A part of exactly 20,320 bytes counts as cut off, because Electron cuts longer values there; if you cut the event yourself, use another size. The DSN public key goes in the `sentry_key` query parameter or an `X-Sentry-Auth` header. You can gzip the whole request. The dump itself is limited to 16 MiB (larger is a 413).

**What is stored from a minidump.** A minidump holds raw process memory, so it is read in memory and thrown away; it is never written to the database, the attachment store or a log. Supermetry keeps the crash reason and address, OS, architecture and frames of the crashing thread (or the first thread if unknown), including instruction addresses. It keeps names and debug ids for missing symbols, not the module list, registers or raw stack. Because the dump is not kept, a crash that arrives before its symbols are available stays unsymbolicated (frames show as `module+0xoffset`) and the issue is regrouped only for new events once the symbols are uploaded. Grouping also depends on the rest of the stack.

**Symbols.** For amd64 and arm64 dumps, Supermetry tries Breakpad `.sym` files first, then matching native debug files.

- **Electron's own binaries** are looked up on Electron's public symbol server (`https://symbols.electronjs.org`, by module file name and debug id) the first time a crash needs them, converted, and cached for every project on the server. Only the module file name and the debug id of Electron's own binaries leave the server; nothing else, and never the dump. A symbol file for the Electron binary is large (about 0.75 GB for Linux x64, about 0.45 GB once converted), and fetching it takes longer than a crash is allowed to wait: the first crash of a new Electron version is stored without symbols (frames as `electron+0xoffset`) while the server fetches in the background, and later crashes of that version are symbolicated. Turn it off for the whole server with `SUPERMETRY_ELECTRON_SYMBOLS=false`, or per project with **Fetch Electron's public symbols** under **Native crashes** in the project's app settings (on by default). `SUPERMETRY_REMOTE_SYMBOLS_MB` (default 4096) caps the on-disk cache of fetched symbols, evicting the least recently used; a module the server does not have is not asked for again for 24 hours.
- **Your own native modules**: generate a `.sym` file with Breakpad's `dump_syms` and upload it with `sentry-cli debug-files upload`. Your own uploads are always used before the public server and are counted in the organization's storage like other debug files.
- **Windows**: modules are matched by their PDB id. Upload `.sym` files made with `dump_syms` (reading `.pdb` files directly is not supported yet), or rely on Electron's public symbols for the Electron binaries. Frames of Windows x64 modules are unwound from the `STACK CFI` records of the `.sym` file, then by frame pointer, then by scanning the stack.

`SUPERMETRY_MINIDUMP_INFLIGHT_MB` (default 128) bounds the minidump bytes waiting for or in processing; a dump over the budget is dropped with the event kept. The **Data health** page counts it as **Errors without full details**, and dumps that cannot be read as **Crash dump unreadable**. x86 and 32-bit ARM dumps keep their modules and crash reason, but only the crashing frame is shown.

## Sending reports from desktop and mobile apps

Desktop apps (Electron, Tauri, native), mobile apps and backend services can send
events, including failure reports, to the public events endpoint that the web
tracker uses. This guide lists the rules that decide whether a report is stored.
Breaking most of them gives no error back: the request still gets `202 Accepted`,
and the report is only counted on the **Data health** page.

New integrations should use the dedicated app endpoint below: an app project
with an ingest key, per-event drop reasons in the reply, and crash grouping into
issues. The older web events endpoint, described further down, keeps working. A
web site can also be linked to an app project, so a client that already sends
`diagnostic_report` events needs no change.

## The app events endpoint

Create an app project (**Add project**, **App**), then select **Create key**
beside **Ingest key** in **Settings → Installation**. A new app starts with a DSN, which is for the Sentry SDKs and
OpenTelemetry, not for this endpoint. The key looks like `smk_` followed by 39
lowercase letters and digits. It is write-only and safe to ship inside an app. Anyone with the app ID and key can submit reports, so treat incoming events as untrusted.

Owners and admins can copy the current public ingest key from **Settings → App**
or **Settings → Installation**. If only the prefix of an older key appears,
Supermetry saves and displays the full key automatically after it accepts the
next report sent with that key. Until then, you can copy the full value from
your app’s `SUPERMETRY_INGEST_KEY` configuration. If you no longer have it, rotate the key
in **Settings → App** and update your clients within 7 days. During that period
the previous key still works and only its prefix is displayed.

Every request needs both the app ID (the `site` field) and the key, and the key
must belong to that app. **Settings, Installation** shows the app ID and host
with setup code for each client kit, and waits for the first report.

```
POST /api/public/v1/app-events
Content-Type: application/json
X-Supermetry-Key: smk_...
```

```json
{
  "site": "<app project ID>",
  "events": [
    {
      "id": "evt-3f2a9c0e",
      "ts": 1763200000000,
      "kind": "crash",
      "release": "1.2.3",
      "platform": "macos",
      "arch": "arm64",
      "error_type": "TypeError",
      "frames": "src/main.ts:42 start\nsrc/app.ts:7 run",
      "install_id": "install_0123456789abcdef",
      "tags": { "stage": "startup" }
    }
  ]
}
```

A request carries 1 to 20 events and at most 16 KB. Browsers may call it from
any origin; the key is the trust signal, so there is no bot filter and no
allowed-hosts check, and a custom User-Agent is not required.

### Event fields

| Field | Type | Notes |
|---|---|---|
| `id` | string, 1 to 64 | Required. Dedup key; a repeat within 15 minutes is dropped as `duplicate`. |
| `kind` | enum | Required: `crash`, `error`, `hang`, `install_failed`, `install_stalled`, `incompatibility`, `operation_failed`, `session`, plus the product kinds `screen` and `event` (see [Product analytics](#product-analytics-for-apps)). |
| `ts` | integer, ms | Time the event happened. Optional (defaults to receive time). More than 5 minutes ahead is clamped to receive time. |
| `level` | enum | `fatal`, `error`, `warning`. Defaults to `fatal` for a crash and `error` otherwise. |
| `handled` | boolean | |
| `release` | string, up to 200 bytes | App version. Must be the same as the release that you upload source maps for. The SDKs of Supermetry cut it at 64, so keep it shorter there. |
| `build` | string, up to 64 | Commit or build number. |
| `environment` | string, up to 32 | Stored as `(other)` when the project lists environments and this isn't one. |
| `platform` | enum | `windows`, `macos`, `linux`, `ios`, `android`, `web`, `other`. |
| `arch` | enum | `x64`, `arm64`, `x86`, `arm`, `other`. |
| `os_version`, `device_class`, `runtime` | string, up to 32 | Keep `os_version` to major.minor. |
| `error_type` | string, up to 64 | The exception class, never its message. |
| `exit_reason`, `signal` | string, up to 32 | Letters, digits and `_ . : -` only. |
| `exit_code` | integer | |
| `frames` | string | Newline-separated `path:line function`. Scrubbed on arrival (see below), cut to 4 KB. |
| `fingerprint` | hex, up to 64 | Optional grouping key. Computed from the kind, error type and top 5 frames when absent. |
| `occurrences` | integer, 1 to 1,000,000 | For clients that coalesce repeats. |
| `install_id`, `session_id` | string, up to 128 and 64 | Pseudonymous ids for crash-free users and sessions. Stored only as an HMAC with a per-app secret. |
| `tags` | object | Up to 20 keys; string, number or boolean values; keys up to 64 characters, values up to 200 bytes. |
| `screen` | string, 1 to 200 bytes | `screen` kind only, required: the screen name. Shown as `/name` in funnels and journeys. |
| `name` | string, 1 to 64 | `event` kind only, required: the custom event name. Letters, digits and `_ . : $ - ` and space; must not start with `$`. |
| `props` | object | `screen` and `event` kinds: up to 20 string values; keys up to 64 characters, not starting with `$`; values up to 200 bytes. |

A wrong type, an over-long value or an unknown enum value drops that event as
`invalid`. Unknown fields are ignored.

### The reply

Problems with the request as a whole fail it: `400` for a bad method, a body over
16 KB or bad JSON, `401` for an unknown app, a project that is not an app, or a
missing, malformed, wrong or expired key (every cause gives the same response),
`429` when one client address sends more than 60 requests a minute, and `503` when
the server has no room for the events in it. After a `503`, send
the whole request again when the time in `Retry-After` has passed; nothing of it was
taken. The TypeScript and Python clients do this. A client of your own must do it too,
or the errors in the request are lost with the rest.

Otherwise the reply is `202`, and says what happened to each event:

```json
{
  "accepted": 1,
  "dropped": [{ "index": 1, "reason": "too_old" }],
  "warnings": [{ "index": 0, "reason": "tag_not_allowed", "tag": "token" }]
}
```

Drop reasons: `too_old` (older than the project's max report age or retention,
whichever is shorter), `invalid`, `rate_limited` (more than 600 events a minute
for the key, or `SUPERMETRY_APP_SPIKE_PER_MIN` if that is higher), and `duplicate`. If the project has a
tag allowlist, other tags are removed, the event is kept, and a warning names
each tag. At most 1,000 distinct values per tag key are kept per day; later ones
are stored as `(other)`. Every drop also appears on the **Data health** page, as do
requests refused with `401` for a project that exists and requests over the limit per
address.

### What is scrubbed

Stack frames are scrubbed before anything is stored: home folders
(`/Users/<name>/`, `/home/<name>/`, `C:\Users\<name>\`) become `~/`, any other
absolute path keeps only its last three segments, and `file://` prefixes are
removed. Raw `install_id` and `session_id` values are never stored.

In messages, breadcrumbs, logs, stack traces and the source lines around a frame,
emails, IP addresses, card numbers and tokens are replaced. So is the value next
to a name such as `password`, `secret`, `token`, `api_key`, `authorization`,
`cookie` or `private_key`: `password='...'`, `"api_key": "..."` and
`DB_PASSWORD=...` are stored with `[token]` as the value. Code that only names
one, such as `password = getPassword()`, stays readable. This catches common
forms, not every secret, so keep secrets out of messages and source code.

**Names of secrets.** A tag whose name is that of a secret keeps the name and gets
`[token]` as its value; `true` and `false` stay. This holds for tags from Sentry
SDKs, from the app endpoint and of `diagnostic_report` events. In breadcrumbs,
contexts, logs and metrics such an attribute is left out.

These words make a name one of a secret: `token`, `password`, `passwd`, `pwd`, `pass`,
`passphrase`, `secret`, `api_key`, `private_key`, `signing_key`, `encryption_key`,
`access_key`, `master_key`, `license_key`, `credential`, `cookie`, `authorization`,
`bearer`, `jwt`, `otp`, `session_id`, `session_key` and `session_token`, and `auth` at the
end. Whole words count, in any spelling: `X-Api-Key`, `api.key`, `apiKey` and
`DB_PASSWORD` too. A name of more than 256 bytes counts as well.

Names that only say something about a secret keep their value, such as `token_type`,
`token_count`, `password_length`, `password_reset` and `pass_rate`, and so do `author`,
`auth_method`, `session_count`, `email_template`, and `otp_release` and `otp_app` of Erlang
and Elixir.

In the values of all other tags, emails, IP addresses, tokens and numbers of six or
more digits are replaced, as in messages. A code of up to ten digits in the tag
`error_code`, such as `0x80070005` or `-2147024891`, stays. Rules, alert filters and
saved searches that compare this tag with a text such as `0x[num]` must name the code now.

Your grouping and ownership rules still compare the value of a tag with a secret's name.
Alert filters and the issue search compare what is stored, so a filter with "is" or "is
not" on such a tag no longer sees the value of new events. Events stored before stay as
they are.

Versions stay readable where the text says that they are versions: a package with a
version of three numbers (`my-app@1.0.0`), and four numbers in a field named as a
version (`java.version`, `app_version`) or right after a runtime's name
(`OpenJDK 21.0.5.1`). Any other four numbers are replaced like an IP address, also in
`my-app@1.2.3.4`. Do not put IP addresses in a field named as a version, because they
are kept.

An event with very long source lines keeps those of its innermost frames only.

### Inbound filters

Events that are noise are dropped before anything is stored. They still get a `200`
reply, so SDKs do not retry. The **Data health** page counts them as **Inbound filter**. Each filter is a
switch under **Settings, Inbound filters** of the app project (owner or admin):

| Filter | What it drops | Default |
|---|---|---|
| Browser extensions | Events with a stack frame from a `chrome-extension://`, `moz-extension://` or `safari-extension://` file | On |
| Crawlers | Events with the User-Agent of a search engine or another bot, for example when Googlebot opens a page and it fails. SDKs, HTTP libraries and tools such as `curl` do not count | On |
| Localhost | Events whose request URL is `localhost`, a `.localhost` name or a loopback address | The server's `SUPERMETRY_SENTRY_FILTER_LOCALHOST` (off unless set) |

The localhost switch follows the server-wide setting until you change it for a
project. The settings API (`PUT /api/private/sites/{site}/app-settings`) takes
`filter_extensions`, `filter_crawlers` and `filter_localhost`; `null` returns a
switch to its default.

### Erasing a user's data

Owners and admins can erase a user or install under **Settings**, **App**, **Erase a
user's data**. The dashboard calls the private API
with your signed-in session:

```text
POST /api/private/sites/<site-id>/app/users/erase
{"user_id": "the-id-your-sdk-reports"}

202 {"id": 41, "status": "pending", "status_url": "/api/private/sites/<site-id>/app/users/erasures/41", ...}
```

The erasure runs in the background, in batches, so the call replies at once.
Poll the status URL (`GET`, owner or admin) until `status` is `done`; it then
carries `bodies_deleted` and `events_anonymized`. The settings page does this
for you. The work resumes by itself after a restart. It takes about two
minutes: a second pass covers events that were still on their way when you sent
the request. What the user sends after the request is not covered and still
shows the user until you send another request. If you repeat the request before it
is done, the two minutes start again.

The API takes up to 512 bytes per ID. Only the first 128 bytes, up to a whole
character, count for the keyed hash. IDs with the same prefix can match. The
audit log keeps counts, never the ID.

Erased:

- the stored event bodies (the scrubbed event detail) and attachments of the user's events;
- user feedback about one of the user's events, and feedback that is stored with the
  user's hash (see [User feedback](#user-feedback));
- the user's hash on event rows and on app sessions, also where it is stored as
  the install hash;
- the user's log records.

Not erased:

- the event rows themselves and the aggregate counts built from them (issue,
  release and session counts). They no longer hold the hash of the ID;
- screens, custom events, visits and profile, if you give only the user ID;
- user feedback without the user's hash that names no event, or an event that has
  expired or was cleared by an erasure. Nothing in it says who wrote it, apart
  from a hash of the contact email. Delete the project to remove it.

**An install with the same ID** as the user loses its hash on error events and
sessions too. Nothing else shows where the ID came from: a Sentry SDK can send the user
ID, the email or the username as the device ID. Supermetry clears too much here rather
than leave a person's identifier behind. The rows stay, but counts of affected installs
can change.

**Screens and custom events** carry an install ID and no user. A user ID alone deletes
none of them, because they could be those of someone else with the same ID, and deleted
rows cannot be restored. To erase them, also enter the install ID in the dashboard, or
send it as `install_id` in the same API call. Then these go:

- all screens, custom events, app opens, visits and the profile of that install;
- the stored event bodies and attachments of the install's error events, and the
  feedback about them, also if another user was signed in on a shared device: they hold
  this install's data. The hash of that other user stays on the event row;
- the install hash on error events and sessions, which stay as counts.

If an install has the same ID, enter it now: its error events cannot be found later,
because the user's erasure clears the hash that leads to them.

If your app uses a Sentry SDK, find out what it sends as device ID (browser SDKs: the
user ID, else the email, else the username; mobile SDKs often an installation ID) and
give that as install ID to erase the app opens of its sessions.

With both IDs the answer also has `install_status_url`. With a user ID alone it has it
too while an erasure of the install with the same ID is under way. The first pass runs within
seconds, the second about two minutes later; everything is erased when both statuses are
`done`. Screens and custom events that arrive in the 48 hours after the erasure are
stored without the profile. An app that keeps sending error events and sessions with the
install ID creates new rows with its hash.

You can also give **only an install ID**. Then logs and
user hashes stay. The answer has the `id`, `status` and
`status_url` of the install's erasure (`/api/private/erasures/<id>`). Its `status` can
also be `settling`, between the two passes, and the audit entry is `profile.erased`
or, if it is given up, `profile.erasure_failed`.

**Deleting the profile** of an install on its profile page does the same as giving its
install ID.

Until it is finished, the erasure of an install is listed on the **Data health** page for
owners and admins, like every profile deletion: with its number, its state, the times, the
last error and what is still left. **Retry** starts one that has failed again. The API has the
list at `GET /api/private/sites/<site-id>/erasures`. The erasures of a user, `app.user_erased`,
are not in it.

Asking again for a user whose erasure is still queued or running returns the
same request. Once it is done, a repeat is a new request.
The audit entry `app.user_erased` is written when the erasure finishes. An
erasure that keeps failing is given up after several attempts: the audit log then
has the entry `app.user_erase_failed`, and the Data health page shows server
administrators how many have failed. Asking again for the same user retries it.

### Sending diagnostic reports through a web site

A web site can be linked to an app project in **Settings, General, Send
diagnostic reports to app** (owner or admin). After that, a `diagnostic_report`
event sent to the web events endpoint is stored in the app project, with the
app's max report age (default 7 days) instead of 24 hours, and not as a custom
event. The site's allowed hosts, strict origin, bot and duplicate checks still
apply, and profiles must be on. An unlinked site stores it as a custom event, as
before.

Deleting a profile of the web site also removes the person's hashed ID and most
tags from the reports it passed on. Records that may belong to someone else stay
and are counted; erase them with **Erase a user's data** above, with the ID both as
user ID and as install ID. See [Erasure and retained data](../tracking-privacy.md#erasure-and-retained-data).

## Endpoint of the web events API

```
POST /api/public/v1/events
Content-Type: application/json
```

```json
{
  "site": "<site ID>",
  "name": "diagnostic_report",
  "url": "https://app.example.com/diagnostics",
  "id": "3f2a9c0e8b7d4e6fa1c2d3e4f5a6b7c8",
  "ts": 1763200000000,
  "profile_id": "install_0123456789abcdef",
  "props": {
    "category": "app_crash",
    "app_version": "1.2.3",
    "platform": "macos",
    "arch": "arm64",
    "error_type": "TypeError"
  }
}
```

Limits: a body of at most 8 KB, at most 30 props, prop keys of at most 300
bytes and values of at most 2000 bytes.

## Rules

1. **Send your own User-Agent**, for example `MyApp/1.2.3 (macos; arm64)`.
   Headless browsers and well-known crawler and HTTP-client agents are treated
   as bots and dropped. That includes Electron's default agent, which contains
   `Electron/`, and empty agents. In Electron, set the agent on the request, or
   send reports from the main process with a custom header.
2. **Add the reporting host to the site's allowed hosts.** The host in `url`
   must be listed under **Allowed hosts** in the site settings. If it isn't,
   the request is rejected with `400`.
3. **Turn profiles on if you need props.** In anonymous tracking mode, or with
   profiles off for the site, props are removed before storing. The report then
   arrives without its details.
4. **Give each report a stable `id`.** The id is 1 to 64 characters of
   `A–Z a–z 0–9 _ -`. If a retry sends the same id, the copy is ignored.
5. **Send queued reports within 24 hours.** `ts` is the time the event
   happened, in Unix milliseconds. Reports more than 24 hours old are dropped
   and appear on the **Data health** page as **Too old**. A timestamp more than five
   minutes in the future is replaced by the time the report was received, and
   counted as clock skew.
6. **Keep personal data out.** Don't send user names, email addresses or file
   paths that contain home folders. Strip them from stack frames before
   sending.

## Native and mobile symbols

Android, iOS, macOS and Linux crashes show readable function names, files and
lines once the matching debug files are uploaded. Upload them with the standard
Sentry tools; only the server address and token change.

1. In the project's **Settings, Installation**, choose **Create upload token** (see
   [Upload source maps](source-maps.md)). It is the only secret you set.
2. Upload with the tool you already use:
   - **Android Gradle plugin**: in `build.gradle`, set `sentry { url = "https://<your host>/" }` and
     provide the token as `SENTRY_AUTH_TOKEN` (or `authToken`). The plugin uploads the ProGuard/R8
     mapping and, when enabled, the native libraries' symbols.
   - **Xcode**: the build phase of the Sentry iOS guide runs `sentry-cli debug-files upload`; set
     `SENTRY_URL`, `SENTRY_AUTH_TOKEN` and `SENTRY_PROJECT` in the phase's environment.
   - **By hand**: `sentry-cli debug-files upload <dir>` for dSYM bundles, Mach-O and ELF files
     (shared libraries and executables with DWARF or a symbol table), and
     `sentry-cli upload-proguard --uuid <uuid> mapping.txt` for ProGuard/R8 mappings.
     This command works with `sentry-cli` 2.x (bundled with older Android Gradle plugins),
     3.x and 4.x. The 2.x client sends one ZIP per request, limited to 32 MiB compressed
     and 64 mappings totaling at most 2 GiB unpacked. The per-file limit below still applies.
3. Open **Settings, Symbols** to see every uploaded file and its state, and the
   debug files that events asked for and nobody uploaded.

Events are symbolicated as they arrive, so a file uploaded later does not rewrite
events that are already stored. An event whose symbols are missing shows a banner
naming the missing file (for example "Missing debug file for libfixture.so") with
a link to **Symbols** and to this guide; the same list is on that settings page.
System libraries (`/system`, `/usr/lib`, `/apex`, `libc.so`) are never listed:
nobody uploads symbols for them.

What is supported:

| File | Used for |
|---|---|
| ProGuard / R8 `mapping.txt` | Class, method and line names of Java and Kotlin frames, and the exception class. Matched by the mapping UUID the app reports. |
| Mach-O (thin or fat) with DWARF, dSYM bundles | iOS and macOS frames. A fat file serves every architecture; the event's own slice is used. |
| ELF with DWARF or a symbol table | Android NDK and Linux frames. The GNU build ID is the match key. |

After uploading a missing ProGuard/R8 mapping, open an older Android event and
choose **Resolve stack trace**. Anyone who can read the event can preview it
while its detail is retained (normally 30 days). The event must identify one
missing mapping and have a stack with a class name. Partial or unfinished
lookups are excluded. If indexing is still in progress, try again later.

Use **Show stored trace** to switch back. The preview changes only what you see.
The stored event, issue group, title, counts and symbolication statistics stay
the same. Uploading a mapping does not restore expired details.

Stored but not used for symbolication: bitcode symbol maps, PE/PDB, WASM and
source bundles (`--include-sources`). Split DWARF (`.dwo`, `.dwp`) gives function names only, without
lines. Swift and C++ names are shown as the debug info spells them: there is no
demangler yet.

Limits: each file is capped by `SUPERMETRY_DIF_MAX_MB` (default 512 MiB, the whole
file is parsed in memory while its cache is built, one file at a time), and
uploaded files count toward the organization's storage cap. The converted caches
live on disk under the data directory, bounded by `SUPERMETRY_SYMCACHE_DISK_MB`.

Out-of-memory kills and watchdog terminations are listed as their own issue kinds
(`oom`, `watchdog`), and the project overview breaks events and crash-free rates
down by platform.

`make sdk-compat-debugfiles` replays the command lines of the Gradle plugin and of
the Xcode build phase with `sentry-cli` against a real server and checks that each
file is listed with a usable cache.

## Alerts

App projects notify you through **alert rules** under Settings, Alerts. A rule is a trigger, optional filters and one or more actions. Notices go to the notification channels of your organization (email, Slack, Discord, Telegram, PagerDuty and webhooks; see [Notification channels](notifications.md)).

### Triggers

- **Issue**: an issue is new, regressed or escalated. New counts from the arrival of its first event, also when that event happened days before.
- **Issue events**: an issue gets more than N events (or affects more than N users) in a window of 5 to 1,440 minutes, or spikes against its usual rate for that hour of the day. A rule notifies at most once per issue per frequency period (default 60 minutes).
- **Metric**: error count, crash-free sessions, crash-free users, transaction count, transaction failure rate, or transaction duration p50, p75, p95 and p99 crosses a threshold, either a static value or a percent change against the same window a day or a week earlier. A warning level and a resolve level are optional. Crash-free and transaction metrics read whole closed hours (windows of 60 to 1,440 minutes in steps of 60) and need a minimum sample, so a quiet hour does not fire. A percent change with no baseline never fires.
- **Cron monitor**: a monitor misses its check-in, reports an error or runs past its maximum runtime. See [Cron monitors](#cron-monitors).

Crash-free session alerts count both individual sessions and the session totals sent by server SDKs. Crash-free user alerts count distinct installs from individual sessions only. Both alerts include abnormal sessions in the sample and count only sessions marked `crashed` as crashes. Without enough session data, they skip evaluation even when the Releases page shows a rate from error events.

Metric and monitor rules open an **incident** when the condition starts. The notice says whether the incident opened or resolved. For metrics, the resolve level defaults to the warning threshold if set, otherwise to the critical threshold. An **above** rule resolves strictly below that level and a **below** rule resolves strictly above it. For a static error count with an **above** rule and a resolve level of zero, the incident resolves when the window contains no errors. Restarting the server never repeats a notice.

### Filters

Environment, release, platform, level and issue kind (and, for issue and event triggers, tags and owner). A filter with no values matches everything.

For cron monitors, a release filter checks the check-in that starts the outage. A missed run has no release, so it cannot match a specific release. If the rule reported the outage and recovery notices are enabled, it still reports recovery even if the release changes or is missing.

### Actions

- **Send to channels** and **Call a webhook** deliver the notice to the chosen channels.
- **Assign the issue to a member** leaves assigned issues alone (issue and event triggers only).
- **Notify the issue owner** emails the issue's owner, with fallback channels for unowned issues (issue and event triggers only).

A site can have up to 100 rules, each with up to 10 actions and 20 tag filters. Owners, admins and editors create and change rules; viewers cannot see them.

### Messages

A notice names the issue, metric or cron monitor, the project, the rule and, for event and metric rules, the value and the level it crossed, with a link to the page. The link uses `SUPERMETRY_BASE_URL`; without it, messages show only the path. If you customized the message template of a channel kind, your template is sent instead. `{{.issue_link}}` is the full link and `{{.issue_url}}` the path alone. Names and titles over 200 characters are cut in Supermetry's own messages.

Webhook channels receive JSON:

- **Issue and issue event rules**: `type`, `rule`, `issue`, `value`, `threshold`, `project`, `reason` (`new`, `regressed`, `escalated`, `frequency` or `spike`) and `message`. `issue.url` is the path and `issue.link` the full link.
- **Metric and cron monitor rules**: `alert` (`app_rule`), `site`, `value`, `threshold`, `fired_at`, `message`, `rule`, `status` (`firing` or `resolved`), `severity`, `project`, `release`, `link`, and `metric` or `monitor`. For a cron monitor, `value` and `threshold` are always 1. `monitor.status` is `missed`, `error` or `timeout` when it fails, `ok` when it works again and `disabled` when monitoring was turned off.

Titles come from your app's events. Webhook bodies carry them unchanged, so escape them before you show them.

### Silences and maintenance windows

In Settings, Silences, mute one rule or all rules for a one-off period or on a weekly schedule in a time zone. A weekly window lasts the specified number of elapsed minutes. For example, in `Europe/Berlin`, a 1,440-minute window starting Saturday at 23:30 before the spring clock change ends Monday at 00:30.

Muted notices appear in delivery history as **Suppressed**. A metric incident that still crosses a firing threshold when the silence ends is announced at its current severity and threshold. An incident that opens and resolves during the silence sends nothing. Muted cron failures are never sent later.

### Alert history

Settings, History lists every delivery and its status (pending, succeeded, failed, suppressed). Filter by rule to see its incidents: when each opened and resolved, its peak value, and whether a notice went out. A channel that did not get [issue webhooks](#issue-webhooks) has one row there, with the number of events, the last time and the cause.

### PagerDuty

Create an **Events API v2** integration on a PagerDuty service, copy its integration key (routing key) and add a PagerDuty channel with it under Notifications. Choose the **service region** there: European Union if the web address of your PagerDuty account ends in `.eu.pagerduty.com`, United States otherwise. Supermetry sends to `events.pagerduty.com` or `events.eu.pagerduty.com`; a firewall must let it through. Channels from before there was a choice use the United States. After you change the region, everything goes to the new one, also the `resolve` of an incident that was opened in the old one: close that incident in PagerDuty yourself. Use the channel in a rule action. Incidents send a `trigger` event, and resolve it with the same deduplication key when they close; other notices send a trigger only. [Issue webhooks](#issue-webhooks) and star alerts can use the channel too. Each star alert, also the test alert, is an incident that you close in PagerDuty yourself. The key is stored encrypted and is never shown again.

### Cron monitors

A monitor is created by the first Sentry check-in that carries a schedule, so no setup is needed beyond the DSN. With the Python SDK:

```python
import sentry_sdk
from sentry_sdk.crons import monitor

sentry_sdk.init(dsn="https://<key>@<your-host>/<project>")

@monitor(
    monitor_slug="nightly-export",
    monitor_config={
        "schedule": {"type": "crontab", "value": "0 2 * * *"},
        "checkin_margin": 5,
        "max_runtime": 30,
        "timezone": "Europe/Vienna",
    },
)
def nightly_export():
    ...
```

In a crontab, either day of the month or day of the week can match when neither field starts with `*`. If either starts with `*`, both must match, including any steps. For example, `0 9 */2 * *` runs at 09:00 on odd days of the month. With `0 9 */2 * mon`, it runs only on Mondays that fall on odd dates.

A check-in for an unknown monitor without a schedule is dropped. The schedule is a crontab or an interval, in UTC unless you set a time zone. Use a name such as `Europe/Vienna`: `Local` is refused, because it depends on the server. Monitors that already have it keep working. When a check-in has a time zone or a schedule that cannot be used, an existing monitor stores the check-in and keeps the old value of that setting. Settings, Cron monitors shows this at the monitor until a check-in sends a usable time zone or schedule or you change the monitor there; if both are wrong, it names the time zone. A margin, a maximum runtime or a threshold of the wrong type, such as `"5"` instead of `5`, is ignored and only named in the server log. If the server does not know the time zone that a monitor already has, for example after a move, the page shows that too, and missed runs cannot be reported until a check-in sends a usable time zone. A new monitor is not created, and Data health counts the check-in as invalid. The server log names the monitor and the reason. The number of an interval must be a whole number from 1 to 10,000. The margin (default 1 minute) and the maximum runtime (default 30 minutes) are at most 1,440 minutes. The name may hold ASCII letters, digits, `-` and `_`, at most 64 characters; other names are dropped, and capital letters become small. A project can have 200 monitors, one per name and environment. Settings, Cron monitors lists each monitor's status, last check-in from the job and next expected check-in. A missed run or timeout does not change the last check-in time. In a rule, pick the monitors (or all of them) and whether a missed, failed or timed-out check-in notifies. A check-in that arrives late for a slot already marked missed closes it without a second alert. When the database could not be used for a while, received check-ins are stored first, for up to two minutes, and only then missed ones are reported. If you disable or delete a monitor while it fails, its incident closes with the text "monitoring was turned off". Enable it again, and the next failure sends a new alert.

## Checking delivery

The **Data health** page counts dropped events by reason: bot user agent, host
not allowed, too old, clock skew, rate limited, and so on. If reports go
missing, look there first.

For app projects it counts events that were too old, invalid, repeated, over the limit of
the project or the key, or dropped by an inbound filter. It also counts:

- **Key refused:** requests without a key, or with a wrong, expired or revoked one.
- **Origin not allowed:** requests from a page that is not in the key's allowed origins.
- **App requests over the IP limit:** requests over the limit per IP address.
- **Check-in invalid:** cron check-ins with a bad name, status or schedule, or for more
  than 200 monitors.
- **Check-in without a schedule:** check-ins for a monitor that does not exist yet.
- **App requests refused: server busy:** requests with a valid key that got status 503,
  because the server had no room for them or they arrived too slowly. If the number keeps
  growing, send fewer requests at once or give the server more CPU and memory.
- **App requests too large:** requests with a valid key that got status 413. Send less data
  in one request, for example smaller batches.
- **Spans over the project limit:** requests with more spans than the project may still send
  in this minute. Lower the sample rate of your traces or raise `SUPERMETRY_SPANS_PER_MIN`.
- **App data not stored:** cron check-ins, the details of events, user feedback, sessions, log
  records, spans and metric points that the server accepted but could not store. While the
  database cannot be used, they wait and are tried again, also during shutdown.
  Space is limited. Counted here is what is left when the
  server stops, what the database refuses, a check-in that it does not take for 15 minutes
  while it stores others, log records, spans and metric points with a time outside the days
  that the server keeps, and what found no room in a request of which something else was
  accepted. When there is no room for any of it, most requests get status 503 instead and
  count as **server busy**. An event whose details are lost is still counted in its issue. When
  its details found no room, it counts as **Errors without full details** instead.

Three more count errors and crashes that may lack a part. Except for a refused upload, they are
stored:

- **Errors without full details:** the server had no room to resolve the stack trace with your
  source maps or symbols, to read the crash dump, or to store the details, or it failed at it.
  Check the database first: while it cannot be used, the queue for the details fills up. If
  the number keeps growing, give the server more CPU and memory. For crash dumps you can also
  raise `SUPERMETRY_MINIDUMP_INFLIGHT_MB`.
- **Crash dump unreadable:** the dump was damaged, not a minidump, or larger than 16 MiB
  in an envelope. An event that came with it is stored without the stack trace of the dump.
  A direct upload that is not a minidump is refused with status 400; one over 16 MiB gets
  status 413 and counts as **App requests too large**. A dump that comes in an envelope
  without any event cannot be stored and counts as **App report invalid**.
- **Crash dump without its event:** the event sent beside a crash dump was incomplete, damaged
  or larger than 1 MiB. The crash is stored, but its release, user and tags can be missing.

These three do not count attachments. The event shows one that is not stored as **Not stored**;
if there was no room for it, it counts as **App data not stored**.

Refused keys, origins and addresses, requests refused as busy or too large, and spans over the
limit count requests, not events. The first three may not come
from your app, so a high number does not always mean that it has a problem. A request that
is sent again and refused again counts again. OpenTelemetry Collectors and many
OpenTelemetry SDKs repeat a request after a 503, so not every one of these means lost data.
The official Sentry SDKs do not: what they sent in it is lost.
New counts appear within about 30 seconds. Only the number per project, day and reason
is stored, never the key or the IP address. Requests for a project ID that does not
exist are not counted. Requests refused for their format or a protocol version above 7 are
not counted either; for those, see
[When something is missing](migrate-from-sentry.md#when-something-is-missing). A 503 or 413
is also not counted when the server refused the request before it had read the key, which
some SDKs send inside the envelope. When a full queue refuses the events of a request,
those events count as rate limited and the request is not counted again.

## Working on an issue

Open an issue to triage it. Owners, admins and editors can change an issue; viewers read it.

- **Assignee:** pick any member of your organisation who has access to the project, or unassign. Assignment is to people; teams are not supported.
- **Priority:** high, medium (the default) or low.
- **Status:** resolve, resolve in the next release, ignore or reopen, as before. New events from a later release regress a resolved issue; [Which release is later](#which-release-is-later) has the rules. Without a release, any event that happened after you resolved it reopens it; an event from before that which arrives later is stored but does not reopen the issue. If the request does not say when it was sent, this holds for 24 hours after you resolved the issue, because the clock of the sender may be wrong. If a client stores a whole request and sends it later with the old sending time in it, Supermetry takes the time of arrival, so the event can reopen the issue.
- **Snooze:** ignores the issue until a time passes, or until it has had a number of more events or affected users. Reopening an issue ends the snooze.
- **Archive until escalating:** removes the issue from the open list and keeps it out of the way. Unarchive it to return it to open, or let Supermetry do it: see below.
- **GitHub link:** the API can link an existing GitHub issue (`https://github.com/<owner>/<repo>/issues/<number>`). Supermetry only stores the link and never calls GitHub.
- **Comments:** up to 10,000 characters each. You can edit or delete your own comments; owners and admins can edit or delete anyone's. Comments are visible to everyone in the project, so keep secrets and personal data out of them.
- **Activity:** a timeline of every change (status, assignee, priority, snooze, archive, comments) plus system rows for the first sighting and for regressions. It records the member who acted, or "System".

Through the private API, `PATCH /api/private/sites/{site}/app/issues/{issue}` takes any of `status`, `resolved_in_release`, `assignee` (a user id, `0` to unassign), `priority`, `snooze` (`until`, `events`, `users`), `archive` and `github_url`. Comments live under `.../issues/{issue}/comments` and the timeline at `.../issues/{issue}/activity`. `GET .../issues/{issue}/events` pages through the issue's events (`order` is `newest` or `oldest`, `limit` at most 50); continue with `cursor` set to the last page's `next_cursor`. A change that alters nothing writes no activity row.

### Which release is later

- **Versions:** plain versions such as `1.10.0` are compared as versions, and so are versions of the same package such as `my-app@1.10.0`. A late patch `my-app@1.2.9` is older than `my-app@2.0.0`. A version has up to four numbers (`1.2.3.4`); a missing one counts as 0. After a package name it needs at least two, because `my-app@2` could also be a commit or a build number.
- **Pre-releases** come before their release: `2.0.0-rc.1` is older than `2.0.0`. The text after `-` has to start with `alpha`, `beta`, `canary`, `dev`, `next`, `pre`, `preview`, `rc` or `snapshot`. They compare in this order of the words and then by the numbers after them. A number of 7 or more digits does not count, because it can be a commit; so `2.0.0-dev.20261223` and `2.0.0-dev.20261224` go by time.
- **All other names** go by when Supermetry first saw them: commit hashes, releases of different packages, two builds of the same package version (`my-app@2.0.0+1` and `my-app@2.0.0+2`), and builds with the same numbers and other text after `-`, such as `2.0.0-3f2a9c1`, or `2.0.0` and `2.0.0-5-g3f2a9c1` from `git describe`. Two commit hashes of digits only compare as numbers.
- **Build data** (after `+`) makes no other release of a plain version: for a resolved issue `1.2.3+5` and `1.2.3+6` are the same one, so the second does not reopen an issue that was resolved in the next release after the first. Versions of a package are not the same: `my-app@1.2.3+5` and `my-app@1.2.3+6` are two builds, which go by time.
- **The newest release**, for "next release" and in alert rules, is the highest version if all releases of the project are plain versions or versions of one package. If there are other names among them, it is the one first seen last.

After "resolve in the next release", an event reopens the issue if its release is later than the one that was the newest. In a project with other names among the releases, the newest one can be a late patch: after `2.0.0`, `nightly` and then `1.2.9`, it is `1.2.9`. An old build of `2.0.0` then does not reopen the issue. A release that had sent nothing before you resolved the issue does, unless its version is lower than the stored one.

Supermetry cannot always tell a new release from an old build:

- After "resolve in the next release", an old build reopens the issue if it sent its first event only after you resolved the issue, or if its earlier events are already deleted. If its version is lower than the stored one, it does not.
- The other way round, a new release that already sent an event before you resolved the issue does not reopen it if names go by time and the clock of that sender was behind.
- A release that did not reopen an issue is not checked again for a minute.
- If you name the release with the fix yourself, and names go by time, the time comes from the events that are still stored and from the clock of the sender. When older events are deleted or that clock is wrong, an old build can reopen the issue, and a new release can fail to.

### Snooze, archive and wake-ups

A job checks once a minute. A snoozed issue returns to open (activity "status", by System) when its time passes, when it has had the chosen number of more events since the snooze began, or when it has affected the chosen number of more users. Users are counted from events that carry a user; events without a user never count towards "N more users", so an issue snoozed until 100 users does not wake on anonymous events. An issue that someone resolved or reopened in the meantime is left alone.

An archived issue escalates back to open (activity "escalated", by System) when it had more than 10 events in the last hour and more than 5 times its hourly average over the 7 days before that hour. A steady issue that runs at 5 times its average but never passes 10 events an hour stays archived. The thresholds are fixed for now.

### Email notifications

Supermetry emails the person an issue is assigned to when someone else assigns it to them, when an issue assigned to them regresses, and (off by default) when someone else resolves it. You never get an email about your own change. Choose what you receive per project under Account, Notifications; assigned and regressed are on by default. Only members who can read the project are emailed. The emails are plain notices with one ordinary link to the issue: no tracking pixels and no tracked links. A notification that cannot be delivered is retried for up to 24 hours, then dropped. A **Weekly digest** of a project is off by default; it goes out on Mondays at 9:00 in the project's time zone. If the mail server or Supermetry is down then, it goes out later, up to 24 hours after that time.

## Issue webhooks

Under the project's settings, **Issue webhooks** sends issue events to notification channels you already created. Pick the channels and the events: new issue (`created`), `resolved`, `regressed`, `assigned`, `escalated` and `github_linked`. Owners, admins and editors can change the setting; viewers can read it.

- **Webhook channels** receive a JSON body, signed exactly like alert webhooks (`X-Supermetry-Timestamp` and `X-Supermetry-Signature`, HMAC-SHA256 of `timestamp.body`):

  ```json
  {"type": "resolved",
   "issue": {"id": 12, "title": "...", "culprit": "...", "level": "error", "status": "resolved",
             "url": "https://.../app/<org>/<project>/issues/12", "first_seen": "...", "last_seen": "...", "events": 42},
   "actor": {"kind": "user", "name": "Ada"}}
  ```

  `actor.kind` is `user` or `system`. A member's name is included only when it is a plain display name; an address-like name is left out. The body never contains end-user identifiers, hashes or email addresses.
- **Slack, Discord, email and Telegram channels** receive one line of text.
- **PagerDuty channels** get one incident per issue. Every event opens it or adds to it, `assigned` and `github_linked` too, so pick only the ones that should page someone. Also pick `resolved` to close the incident when the issue is resolved. It stays open when the issue is archived, merged or deleted.
- **Delivery** happens after the change is saved, from an outbox. Each channel is on its own: a failing one is tried again with growing delays (30 seconds, then 1, 2, 4 and 8 minutes) and dropped after six attempts, and the others do not get the message again. This also holds after a restart; only if the server dies right after sending can that one channel get the message twice, which stays one incident at PagerDuty. PagerDuty is tried again after status 408, 425, 429 or 5xx and after network errors; an event that it refuses, for example with status 400, is not sent again. Settings, History shows for each channel how many events it did not get, and why the last one failed. These rows cannot be retried. A deleted or disabled channel is skipped.

Through the private API: `GET` and `PUT /api/private/sites/{site}/app/issue-webhooks` with `{"channel_ids": [...], "kinds": [...]}`. Channels must belong to the project's organisation.

## User feedback

**User feedback** in the project menu lists everything people wrote about your app, newest first, with the page path, the issue, and the release and environment of the error. You can show only feedback with or without an issue.

Send feedback with the Sentry JavaScript SDK:

- **Widget** (browser): add `Sentry.feedbackIntegration({ showName: false, showEmail: false })` to `integrations` in `Sentry.init`. It puts a feedback button and a form on your pages.
- **Your own form** (browser and Node): call `Sentry.captureFeedback({ message: "..." })`. Add `associatedEventId` with the ID that `Sentry.captureException` returned to link the report to that error's issue, and `url` to record the page; only the widget sends the page by itself.

The Python (3.1.0) and Go (0.50.1) SDKs have no function for feedback. Supermetry reads the `feedback` and `user_report` envelope items. Reports count toward spike protection. Items over 64 KiB are dropped.

The browser SDK can also open the [crash report dialog](migrate-from-sentry.md#crash-report-dialog) with `Sentry.showReportDialog({ eventId })`.

- The message is scrubbed like event text (emails, tokens, card numbers and the like are replaced) and limited to 5,000 bytes of UTF-8 text. Messages with multibyte characters fit fewer than 5,000 characters. The page URL is reduced to its path.
- The reporter's **email address is never stored**: only a keyed hash, so the list can show that a contact address was given. Their **name is not stored** either.
- If your app sets a user ID with `Sentry.setUser`, a **keyed hash of the ID** is stored with the feedback, as on error events; without one, the hash of the event that the feedback is about. It only serves to delete the feedback with [the user's data](#erasing-a-users-data), also when the event is gone. The page, the API and the export do not show it. It is kept as long as the feedback. Feedback that an older version stores after the update gets no hash: once its event has expired, it is not found when the user's data is erased.
- Supermetry first looks for the event's stored details up to 48 hours back. It can retry without that age limit for about an hour. Unlinked reports appear only on the project's **User feedback** page. Feedback itself has no release or environment: they are read from the linked event, while its details are stored (30 days).
- API: `GET /api/private/sites/{site}/app/feedback`, with `linked=true` or `linked=false` for reports with or without an issue. Per issue: `GET .../issues/{issue}/feedback`. For the next page, send `at` and `id` of the last report as `before` and `before_id`.
- Feedback text is user content: it is part of the project export (`app_feedback.csv`, without any email) and is removed with the project.

## GitHub link

An issue can carry one link to an existing GitHub issue, `https://github.com/<owner>/<repo>/issues/<number>`. Other addresses are refused. Supermetry stores the link and never calls GitHub. Linking (not unlinking) can also be sent as a `github_linked` issue webhook.
### Merging and unmerging issues

Two issues that are really the same bug can be merged. Open the issue you want to keep, type the numbers of the others in "Merged issues" (each issue page shows its own, such as #123) and choose Merge. Owners, admins and editors can merge; viewers can read the list.

- The merged issues' events, fingerprints and daily and hourly counts move to the kept issue, whose counts are recomputed from its events. The earliest and latest events determine the first and last releases. The combined issue counts as new in its first release. The merged issues disappear from the issue list, and their detail page says which issue they were merged into.
- New events that arrive with a merged issue's fingerprint land on the kept issue; they never create the old issue again. Merging a kept issue into a third one moves everything to the third, so a merge is always one level deep.
- All issues must belong to the same project. A merged issue cannot be merged again until it is unmerged.
- **Unmerge** restores the issue you select by its fingerprint hash. Its retained events and their feedback return to it, including events and feedback received during the merge. Supermetry recalculates counts, daily and hourly totals, and the first and last releases for both issues.
- Counts for expired events stay with the kept issue. Once events expire, Supermetry cannot reliably separate their feedback or recover each issue's original first and last releases. If the event details expire, feedback can still follow a retained event but loses its release and environment labels.
- Both issues get a "merged" or "unmerged" row on their activity timeline.

Through the private API: `POST .../issues/{issue}/merge` with `{"source_ids": [..]}`, `GET .../issues/{issue}/merged`, and `POST .../issues/{issue}/unmerge` with `{"hashes": ["<64 hex characters>"]}`.

### How events are grouped

Events from Sentry SDKs share an issue when they have the same kind, error types and innermost in-app functions. Line numbers do not count, so an edit elsewhere in the file does not open a new issue.

- **Anonymous functions** (arrow functions, callbacks, closures) have no name to compare. When the error is thrown in one, the text of its source line is used instead. Changing that line opens a new issue; moving it does not. Two identical lines in one file, such as `throw err`, still share an issue when the rest of the stack is the same.
- **Minified code without a source map** has no usable source line, so the error's text is used, without numbers, hexadecimal ids and the build hash in the file name. A text with other parts that change, such as names or random ids, opens an issue for each variant; there is no limit on the number of issues in a project. A release can also open a new issue for the same error when other minified functions are in the stack, because the bundler renames them. Source maps avoid both. After you upload one, the error gets a new issue by its source location, and the older issue keeps the events it has.
- **Exceptions with a thread's stack** (see below) group by their text and that stack, so errors reported from one shared function stay apart.
- **Messages with a stack trace** group by their text and the function that sent them. A Go panic with a string groups by its text and stack.
- **Threads:** if the exception has no stack trace of its own, the stack of the crashed thread is used, or else that of the current thread. Other threads are not stored.

These rules for anonymous functions and threads were added after v0.1.37. An issue that existed before keeps receiving its events, whatever its status, also when it was merged. An old issue that mixes several errors therefore stays mixed; use an SDK fingerprint or a grouping rule to split it.

## Ownership and grouping rules

Project settings have two ordered rule lists. Owners, admins and editors can change them; viewers can read them. Each list holds up to 200 rules, and a value is a glob of at most 200 characters: `*` matches any run of characters (including `/`), `?` matches one character, and a backslash makes the next character literal. Matching is case-sensitive. The first matching rule wins, so order matters.

**Ownership rules** route a new issue to a member. A rule matches the file path or module of an in-app frame, or a tag (`path`, `module`, `tag:<key>`), and names the owner. The rule runs once, when an issue is first created: the issue is assigned and the timeline shows an `assigned` row by "System". It never changes the assignee of an existing issue, so unassigning stays unassigned, and an owner who has since left the project is skipped. Matching sees the original file names of symbolicated frames.

**Grouping rules** decide which events share an issue. A rule matches the error type, the message, a frame path or module, or a tag (`error_type`, `message`, `path`, `module`, `tag:<key>`) and gives a fingerprint of 1 to 64 characters. Matching events are grouped by that fingerprint instead of the computed one (an SDK fingerprint included), so different stacks can land in one issue. Path and module rules also match a stack taken from a thread; if an issue from v0.1.37 or earlier already has such an error, its events stay there and the rule has no effect on them. Put `{{ default }}` in the fingerprint to keep the default grouping and add to it, for example `{{ default }}-acme` splits the default groups by customer. Rules apply to new events only: issues that already exist are not regrouped.

Through the private API, `GET` and `PUT /api/private/sites/{site}/app/rules` read and replace both lists as `{"ownership": [{"matcher", "value", "owner_user_id"}], "grouping": [{"matcher", "value", "fingerprint"}]}`. A bad rule is a 400 that names its position, such as `ownership[1]`. Changes reach ingestion with the next site refresh, which the save triggers; no database lookup happens per event.

## Searching issues, saved views and bulk actions

Issues show the most recent activity first. Last seen and First seen use events in the selected date range, release, platform and environment. Open an issue for its lifetime dates. Hover over a time for the exact timestamp and project time zone.

Select Last seen, First seen, Events or Users to sort. Select the same heading again to reverse the order. A saved view includes the search query and sort order. Links and saved views take precedence over the order remembered in this browser.

The query bar above the issue list takes a search. Terms are separated by spaces and all must match.

| Term | Matches |
|---|---|
| `timeout`, `"null pointer"` | A bare word or quoted phrase in the title or culprit (case-insensitive substring) |
| `is:unresolved` | `unresolved` (open or regressed), `resolved`, `ignored`, `archived`, `snoozed`, `assigned`, `unassigned` |
| `assigned:me`, `assigned:none`, `assigned:ann@example.com` | Assignee. Owners, admins and editors can search by a member's email; for viewers an email never matches, so emails are not revealed |
| `release:1.4.0`, `environment:prod`, `platform:linux`, `process:renderer`, `level:fatal` | Issues that had at least one event with that value (`"quoted value"` if it has spaces) |
| `tag:plan:enterprise`, `tag:"my key":"a b"` | Issues with an event in the selected period that carries this tag, for tags your app sets. The value must match exactly, including upper and lower case |
| `user:4821` | Issues with an event in the selected period from this user: the ID your app gives the Sentry SDK as `user.id` (`user.id:4821` works too) |
| `kind:crash`, `priority:high` | Issue kind and priority |
| `first-seen:-24h`, `last-seen:+30d`, `first-seen:2026-11-01` | `-` is within the last, `+` is older than that (units `m`, `h`, `d`, `w`); a date is that UTC day |
| `events:>10`, `users:<=3`, `events:7` | Events or affected users in the selected date range (`>`, `<`, `>=`, `<=`, or equal) |
| `!is:ignored`, `!release:1.0.0`, `!flaky` | A leading `!` negates any term |

An unknown key is an error that names the key and where it is; it is never ignored. A search can have at most 20 terms and 200 characters. Special characters are plain text: `%`, quotes and unicode only ever match literally. The search combines with the status tabs, kind, text and date filters of the page.

**Saved views** keep a search under a name (up to 80 characters). A private view is visible only to you; a shared view is visible to everyone who can open the project. You can delete your own views, and owners and admins can change or delete shared ones. Viewers can use shared views but cannot save any.

**Bulk actions:** tick issues in the list (or "Select all N matching issues") and resolve, ignore, archive, assign or set a priority in one step. Each change appears on every issue's activity timeline. At most 1,000 issues change at once, and a bulk change only ever touches issues of the project you are in. The private API is `POST /api/private/sites/{site}/app/issues/bulk` with `{"ids": [...], "change": {...}}` or `{"query": "...", "change": {...}}`; the reply lists `updated` ids and `skipped` ids that are not issues of this project. Saved views live under `.../app/views`. The search itself is the `query` parameter of `GET .../app/issues`; a syntax error is a 400 whose `position` is the character offset of the problem.

**What a tag search can find.** Search uses the first 20 tags alphabetically, subject to the allowlist and daily limits (100 keys per project, 1,000 values per key, then `(other)`). A tag whose value looked like an ID, a token or an email was replaced on arrival, so `tag:order_id:20261222001` finds nothing and `tag:order_id:[num]` finds issues with that masked tag. The same holds for a tag with a secret-looking name, see [what is scrubbed](#what-is-scrubbed).

**Who can search by user.** `user:` needs the same permission as reading profiles: owners and admins have it, editors and viewers need the **Read profiles** grant, and an API key needs the `profiles:read` scope for the MCP tools. Without it the search is refused with a 403. A server in anonymous tracking mode refuses `user:` for everyone. See [authorization](../authorization.md).

**What a user search can find.** Supermetry stores a user ID only as a hash made with the project's own key. A search hashes the ID you type the same way and compares; the ID is not stored and no page or API returns the hash, so you can only look up an ID you already know. `user.email:` is always an error. If your app uses email as `user.id`, search for `user:ann@example.com`. Events sent through the native API (`app-events`) carry an install ID and no user ID, so `user:` does not find them. After you [erase a user](#erasing-a-users-data) their events are no longer found. A saved view cannot contain `user:`, because it would store the ID. The ID is part of the page address, so it can appear in your browser history and in the access log of a reverse proxy: as the query string of the page and API requests, and as the `Referer` of other requests the page makes to the same server. Supermetry itself does not log it, does not keep it in the list of recent pages, and leaves it out of the return address when you have to sign in again. If your proxy logs query strings or the `Referer`, turn that off for Supermetry or treat the log as personal data.

For `release:`, `environment:`, `platform:`, `process:` and `level:` the search uses per-issue counts that are rebuilt every ten minutes, plus the events of the last hour, so a new event is found at once. An event that arrives with an older time (sent late by an offline device) can take up to about ten minutes.

## Releases and deploys

The release commands of `sentry-cli` and the release steps of the Sentry bundler plugins work against Supermetry, with `sentry-cli` 2.x, 3.x and 4.x. They need an upload token with the `releases:write` scope (see [Upload source maps](source-maps.md)) in `SENTRY_AUTH_TOKEN` and the project's ID or slug in `SENTRY_PROJECT`. The token names the server, so `SENTRY_URL` is not needed; with a plain API key it is. If one project's slug is another project's ID, the ID wins. Remove a `SENTRY_ORG` left over from Sentry, or set it to your organization in Supermetry:

These commands use the names of version 3. Version 4 still accepts them and prints a warning with the new name.

```sh
sentry-cli releases new 1.4.0
sentry-cli releases set-commits 1.4.0 --auto
sentry-cli releases finalize 1.4.0
sentry-cli deploys new -r 1.4.0 -e production
```

`releases list`, `releases info`, `releases archive` and `releases delete` work too (in CI, `sentry-cli` 4.x asks for `--yes` to delete). Deleting a release removes its record, commit links and deploys. Events keep the release name. A release that several projects share is one release: deleting it removes the commits and deploys for all of them. A token that is limited to some projects cannot delete a release that also belongs to others: the answer is that the release was not found.

**Several projects can release the same version.** What a command changes depends on the token:

- A token for one project, as **Settings** creates it, has a release of its own for that project. Two projects with a token each can both release `1.4.0`; commits, deploys and `releases delete` stay separate.
- A key for the whole organization shares one release between the projects you name when it creates the release. Later, `sentry-cli` 2.x and 3.x add another project when `releases finalize` names it, and 2.x also when `releases new` or `set-commits` names only that one. `sentry-cli` 4.x does not add projects to a release that exists.
- If both kinds release the same version: once a key for the organization adds another project to the release of a token like this, that token can only add deploys to it. Its other commands answer that the release was not found, until the next `releases new` with that token, which creates its own release.
- If an organization key names a version that has several releases, it gets the one that belongs to the named project alone or with the fewest others. Without a project, it gets the release for the whole organization, else the one with the most projects, else the oldest. `sentry-cli` 4.x names the project only in `releases new`, so use one kind of key for a version.

A project's pages, its export and the suspect commits always use one release for each version: the one with the fewest projects that names the project, else the release for the whole organization.

**Commits come from your local git checkout.** `set-commits --auto` and `--local` send commits, including author names and emails, and the files each changed. A new list replaces the old one. Supermetry reads up to 20,000 paths per commit and keeps up to 1,000 distinct paths per commit and 100,000 in all, newest commit first. It skips paths over 1,024 characters or 2,600 bytes. If the oldest commit has over 1,000 eligible paths, it keeps none of them. A first commit often lists the whole repository. Suspect commits use only the paths kept. The server refuses commit lists over 32 MiB (413) or 5,000 commits (400). For a first release, try `--initial-depth 1` (default 20). Fetch at least two commits (GitHub Actions: `fetch-depth: 2`) or sentry-cli lists every file. Allow enough room at your proxy (nginx: `client_max_body_size 33m`). Two requests over 1 MiB can run at once, one per organization and IP pair. Others wait three seconds, then get 503 and can be retried. Updates that only name a repository and commit (`--commit "repo@sha"` without a checkout) are stored as the release's head commit, but Supermetry does not fetch commits from GitHub or other hosts yet.

In the dashboard:

- **Releases** lists releases with events in the period, with adoption and crash-free rates. Click a release for its page: adoption and crash-free sessions per day, its deploys, the issues first seen in it and the issues that regressed in it, and its commit count. Tick two releases and choose **Compare selected** to see them side by side with the change in crash-free sessions and users (in percentage points) and the issues that appear only in the second.
- **Only in** compares both releases over the same period, environment and platform. When you select an environment or platform, the comparison also limits new and regressed issues to those with a matching event in that release during the period. The totals include every matching issue even when a list shows only the top 50. Without either filter, new and regressed issues cover the release history, as on the individual release page.
- On a release page, choose another release to open it or **All releases** to return to the list. Both choices keep the period and other filters.
- **Regressed issues** counts an issue once per release where the activity history records that it reopened. Later events from another release and resolving the issue again leave that history in place.
- With an environment selected, the rollout chart only shows days with sessions for that release in that environment. Clear the environment filter to include older daily totals that combine all environments.
- **Deploy markers** appear as dashed lines on the overview chart and on a release's rollout chart, placed on the day of the deploy in the project's time zone. A deploy that names no project applies to the projects of its release.
- An issue's page shows the release it was **introduced in** and, when that release has commits, up to three **suspect commits** that changed a file on the stack.

An AI assistant can ask for the same data through the MCP tools `get_release_health`, `compare_releases` and `find_regression_release`; commit authors appear by name only.

## Performance

Performance monitoring is on by default for app projects. Turn tracing on in the SDK, with no change on the server: set `tracesSampleRate` (`traces_sample_rate` in Python, `TracesSampleRate` and `EnableTracing` in Go) and, for browsers, add the browser tracing integration. Supermetry accepts the classic `transaction` envelope item and the span container that `@sentry/browser` and `@sentry/node` 11 send by default (span streaming). Live acceptance runs in `make sdk-compat`: Node, browser, Python and Go transactions, and the OpenTelemetry Go and Python exporters, with only the DSN or endpoint changed.

```js
Sentry.init({
  dsn: "https://<public key>@<your host>/<project id>",
  release: "my-app@1.0.0",
  tracesSampleRate: 0.2,
});
```

The **Performance** page lists transactions with throughput, error rate and p50, p75, p90, p95 and p99 durations, plus app start times (cold and warm, from the `app_start_cold` and `app_start_warm` measurements of mobile SDKs). Click a transaction to see its daily series, its slowest child span groups (database queries and outgoing HTTP calls grouped by their parameterised description) and its slowest samples. A sample opens the **trace** as a waterfall with the errors captured inside it, and an error's event page links back to its trace. **Regressions** compares transaction latency between two releases, **Network failures** lists failing outgoing calls, and a project linked to a web site shows that site's Web Vitals beside the overview. For positive durations, the log-scale histogram estimates percentiles within 4.9% of the exact value. Older versions grouped all durations above about 55 minutes into one bucket. Those samples still contribute an estimate of about 58 minutes, even after an upgrade. Open a retained trace to see its recorded duration. Alert rules can use `transaction_p50`, `transaction_p75`, `transaction_p95` and `transaction_p99`. The MCP tools are `get_performance_overview`, `list_slow_transactions`, `get_transaction` and `get_trace`.

### OpenTelemetry traces

Point any OTLP/HTTP trace exporter (protobuf or JSON, gzip allowed) at your project:

```text
https://<your host>/api/<project id>/otlp/v1/traces
X-Supermetry-Key: <public key>
```

`Authorization: Bearer <public key>` works too. A request may hold 4 MiB compressed and 20 MiB decompressed. The same request body sent twice within 10 minutes is stored once. Server spans become transactions (named after `http.route` when there is one; otherwise the path is parameterised), and exception events on spans become errors that group into issues like Sentry errors and link to their trace.

### Limits

- 60,000 spans per project per minute (`SUPERMETRY_SPANS_PER_MIN`). Spans over the limit are dropped, **Data health** counts the request as **Spans over the project limit**, and the reply is `429` if nothing was accepted (`X-Sentry-Rate-Limits` for Sentry, `Retry-After` for OTLP). A full span queue gives `503` if nothing was accepted.
- A Sentry transaction or span container may hold 1 MiB. At most 1,000 child spans per transaction, 1,000 spans per container and 1,000 transaction names per project per local day. Further names become `<other>`.
- Raw spans are kept up to 14 days (setting `span_retention_days`, 1 to 14); hourly rollups for the transaction views follow the project's retention class. Late spans are accepted up to the project's maximum report age (at most 13 days) and update the hours they belong to.
- Set `performance_enabled` to false to stop span intake for a project. Sentry SDKs are then told to skip transactions and spans.

### What spans keep and drop

A span keeps its trace, span and parent ids, name, operation, timing, status, HTTP status, release, environment and platform, and a short allowlist of attributes: `http.method`, `http.status_code`, `db.system`, `db.operation`, `server.address` (host only), `messaging.system` and `rpc.method`. Database statements lose their literals (`where email = ?`), URLs lose credentials, query strings and fragments and have ids replaced by `*` (`GET https://api.example.com/v1/items/*`), and IP addresses and emails in free text are scrubbed. Spans never store user ids, IP addresses, cookies, header values or request bodies, and there is nothing to erase for a user, because spans carry no user identifier.

## Limits on queries

Issues, releases, performance, logs, metrics and the other App Monitoring reports share one limit, for the dashboard, the API and AI assistants together. Website analytics uses the same places.

- **Time:** a report may take as long as `SUPERMETRY_QUERY_TIMEOUT` allows (default 10 seconds). Then PostgreSQL cancels it.
- **At once:** website and App Monitoring reports together use at most half of the database connections, and each of the two never more than 16. The other half stays free for receiving data, signing in and background work. Either may use all places while the other has nothing to do; when both wait, they take turns. In App Monitoring, one user or API key gets at most half of the places. Further reports wait up to 30 seconds (App Monitoring: three times the time limit, at most 30 seconds), and less when the time limit is above 25 seconds. A large website report needs several places, one after the other if necessary; the 30 seconds are for all of them together. In any case the answer comes before the server closes the connection (`SUPERMETRY_HTTP_WRITE_TIMEOUT`, default 60 seconds). CSV exports of a report wait as long as it takes. If one fails partway, the connection breaks off, so that the download ends with an error and not with a file that looks complete. This needs a proxy that talks at least HTTP/1.1 to Supermetry (see [Configuration](configuration.md)). Alerts and scheduled email reports go before the reports of people. With fewer than 4 connections there is only one place, and they get every second turn. The number of connections is `SUPERMETRY_DATABASE_MAX_CONNS`; without it, there are two for each CPU, at least 8 and at most 32 (with more than 32 CPUs, one for each), and fewer when the database allows only a few.
- **Small servers with a team:** with the default of 8 connections there are four places, so a page with more reports loads them in turns. If several people use the dashboard at the same time, raise the number: set `SUPERMETRY_DATABASE_MAX_CONNS=16` in the environment file (`.env` with Docker Compose) and restart Supermetry. Scheduled jobs use a second pool: of at most the same size when you set the number, and otherwise one connection for each CPU, but at least 4. Keep both together below `max_connections` of PostgreSQL (default 100), with room for other programs.
- **PostgreSQL with few connections:** with the default, Supermetry opens up to 12 connections on a server with 4 CPUs or fewer, 24 with 8 and 48 with 16. Some hosted databases allow only 20 or 25. At the start, Supermetry reads `max_connections`, the reserved connections and the limits of the role and the database, and takes fewer if necessary, so that three connections stay free for other programs. It never takes fewer than one for each CPU, or 4, in each of its two pools. The log then says `the database allows few connections`. Supermetry does not know about other programs or a second Supermetry server on the same database. When PostgreSQL reports `too many clients already` or `remaining connection slots are reserved`, set `SUPERMETRY_DATABASE_MAX_CONNS` to less than half of what is free, for example 4, or raise `max_connections`.

A report over a limit is answered with 503 and the type `https://supermetry.com/problems/query-timeout`, and the dashboard says that it took too long. Choose a shorter period or add a filter. Receiving events, logs and metrics and checking the alert rules of App Monitoring do not wait for these places. The alert rules and scheduled email reports of websites need one, but wait as long as it takes.

## Exporting your data

Exports of a project as ZIP do not use the places of the reports. Each server runs one at a time, or two with 16 or more database connections, downloads and scheduled exports together. An organization can have one download at a time, running or waiting; another one is answered with `429` at once. That can last up to an hour if the running download is slow; the audit log shows who started it. A download waits up to 30 seconds and is then answered with `503`; scheduled exports wait until it is their turn. A download may then take up to 1 hour, so 1 GB needs about 2.3 Mbit/s; choose a shorter period for a smaller file. If an export fails partway, the connection breaks off and the file has no regular end, so it does not open as a complete archive.

An app project's ZIP export (`GET /api/private/sites/{site}/export?from=YYYY-MM-DD&to=YYYY-MM-DD`, needing the `data:export` scope) contains the usual web aggregate files and, for app projects only, these CSVs. Dates are in the project's time zone and timestamps in UTC.

| File | Contents |
|---|---|
| `app_issues.csv` | Issues active in the range: id, title, culprit, level, status, kind, error type, first and last seen, occurrences, first and last release, resolved-in release, priority, assignee id, GitHub link, and the id of the issue it was merged into (empty when not merged), so merges can be rebuilt |
| `app_events.csv` | Stored events in the range: event id, timestamp, issue id, kind, level, release, dist, environment, platform, SDK name and version, OS version, architecture, device class, runtime, symbolication status, occurrences |
| `app_releases.csv`, `app_deploys.csv` | Releases and deploys created in the range that apply to the project |
| `app_artifacts.csv` | Source map bundle metadata only: bundle id, release, dist, state, debug IDs, file count, size, created. File contents and storage keys are never exported |
| `app_transactions_hourly.csv`, `app_span_groups.csv` | Hourly transaction counts, errors, p50 and p95 per name, operation, release, environment and platform (local hours), and the parameterised span groups: operation, label and first seen. No trace ids or user data |
| `app_saved_views.csv` | Shared saved searches: id, name, query, owner id, created. Private views are not exported |
| `app_issue_activity.csv`, `app_issue_comments.csv` | The issue timeline and the comments written in the range (deleted comments are left out). Authors and actors appear as organisation member ids |
| `app_feedback.csv` | User feedback written in the range: id, issue id, event id, time, whether a contact address was given, text, page path. Reporter emails are stored only as a hash and are not exported |
| `app_event_attachments.csv`, `app_attachments/` | Attachments of stored events in the range (the scrubbed copies Supermetry kept, at most 30 days old): event id, index, name, content type, size, created and the path of the file inside the archive (`app_attachments/<event id>/<index>-<name>`, names reduced to letters, digits, `.`, `_` and `-`). The bytes are in the archive |
| `metric_series.csv`, `metric_hourly.csv` | OpenTelemetry metric series (name, kind, unit, histogram bounds, attributes) and their hourly rollups in local hours: samples, sum, min, max, last, histogram count, sum and bucket counts. Raw metric points and raw spans are not exported, only the rollups; the series columns end with `bounds` (space-separated histogram bucket bounds) |
| `logs.csv` | Log records in the range and within the project's log retention, without user hashes or span ids |
| `app_monitors.csv`, `app_checkins.csv`, `app_commits.csv`, `app_debug_files.csv`, `app_grouping_rules.csv`, `app_ownership_rules.csv`, `app_sessions_daily.csv`, `app_active_users.csv` | Cron monitors and their check-ins, release commits, a list of the debug files, the two rule lists, and daily counts of sessions and active users |
| `app_client_reports.csv` | Daily counts of events the SDKs report they discarded, by reason and category. No event data |

The export never includes end-user identifiers or hashes, install or session hashes, IP data or the full event bodies. Rows stream out as they are read, so large ranges do not load into memory.

## Product analytics for apps

An app project also answers product questions: who uses the app, which screens and
features they use, and whether they come back. Open **Sessions & Users** and
**Events** in the project's sidebar.

### Where the data comes from

- **Sentry SDK sessions.** A Sentry SDK that has `release` set and sends a device id
  (the mobile and desktop SDKs do; browser SDKs do not) counts one `$app_open` event
  per session start. Session updates and aggregate session buckets add nothing, and a
  browser session without a device id creates no product session. This is normal, so
  **Data health** does not count it. Crash-free numbers are not affected either way.
- **`track()` and `screen()` in the Supermetry kits.** `track("purchase", { plan: "pro" })`
  records a custom event and `screen("paywall")` a screen view. Both need the kit's
  `installId`, are batched and queued like every other report (20 per request, offline
  queue, 7 days), check the name before sending (a name starting with `$` or with
  characters outside `A-Z a-z 0-9 _ . : $ - ` and space is ignored) and never send a user id.
  The same events can be sent to the [app events endpoint](#the-app-events-endpoint)
  with `kind` `screen` or `event`.

### What is counted

The install id is hashed with a per-app secret on arrival (the same HMAC that powers
crash-free users) and only the hash is stored, so an install is one stable pseudonymous
visitor across days: there is no daily salt, and an install that reports twice a month
is the same person both times. Raw install ids, device ids and user ids are never
stored. A screen is stored as a page (`/home`), the platform as the hostname, and the
release, device class and locale as reserved `$` properties.

Product hits are accepted up to `max report age` days late (7 by default). A hit for a
day that has already been rolled up marks the day for recalculation, so the charts
and rollups catch up; a hit older than the limit is dropped as `too_old`. Late
reports still raise the count of active installs of older days. Once a day is seven days
old, its count is never lowered, because part of its raw data may have expired. A data
purge corrects these counts. These days do not move to a new time zone. After you change
the time zone, an install can count on two neighbouring days: when you run
`supermetry recompute-rollups`, and, with a `max report age` above 7, also through the
regular job, for days from seven days back up to that age.

| Metric | Definition |
|---|---|
| Daily, weekly, monthly active installs | Distinct installs with a hit in the site's local day, in the 7 and 30 local days ending that day. Counts are never summed across days, so a range total is the distinct installs of the range |
| Stickiness | Mean daily active installs over the days of the range that are still stored, divided by the distinct installs of the range |
| New installs | Installs whose first active day inside the retention window is that day. An install that returns after its earlier days are deleted counts as new again |
| Release, platform, country, OS, device adoption | Installs per value and their share of the active installs. An install that used two values in the period counts once in each, so shares can add up to more than 100% |
| Engagement | Sessions, sessions per install, mean and median session length, screens per session |
| Funnels | Ordered screens and events inside one session. Count by installs counts the installs with any session that reached the step; count by sessions counts sessions |
| Retention | Day, week or month cohorts of installs, linked by the stable install id |
| Journeys | Screen to screen paths, counted in installs |
| Feature adoption | Installs that sent any event of a named set (up to 20 event names), as a share of the active installs |

Days follow the site's time zone, so a project in Asia/Kolkata or Asia/Kathmandu
has days that start at local midnight.

Funnels, retention, journeys and the events explorer need the instance's identified
tracking mode (`SUPERMETRY_TRACKING_MODE`), exactly like web sites: in anonymous mode they return the same
"history is not available" problem, and screen names are not stored. Active installs,
adoption and engagement keep working, because they use the hashed install id only.

### API and AI assistants

All reads are under `/api/public/v1/sites/{site_id}/app/product/` and need
`stats:read`: `active-users`, `adoption?by=release|platform|country|os|device`,
`engagement`, `features` and `features/{id}/adoption`. They take `range`, `release`,
`environment` and `platform`, and answer `404` for web sites. Funnels, retention and
journeys use their existing endpoints, which now also work for app projects.

The MCP server adds `get_product_overview`, `get_active_users`, `get_retention`,
`get_funnel`, `get_event_breakdown` and `get_user_journey`. They return counts only,
never install ids, hashes or profile identifiers.
In `get_event_breakdown` and `get_product_overview`, a top-level `names_grouped: true` means that counts for rare names are included under **Other** on days whose details were removed.

## Ask your AI assistant

An AI assistant connected to the [MCP server](../api.md#mcp-for-ai-assistants) can read
an app's health with an API key that has the `stats:read` scope: the overview, open
issues, one issue with its latest events, the compatibility matrix and the releases.
The tools are read-only, so an assistant cannot resolve or ignore issues. `list_app_issues` takes an optional `query` in the search syntax above (without `assigned:me` or emails, which need a signed-in user), and `search_app_events` returns the newest events of the issues a query matches (with `tag:` or `user:` terms, only the events that carry all of them; `user:` needs a key with the `profiles:read` scope): event ids, times, issue ids, release and platform, up to 50, and never event bodies or user identifiers.
Two more tools read one issue's history: `get_issue_timeline` (the activity timeline, newest
first, at most 100 rows) and `get_issue_impact` (users, sessions and events over the last 30
days, with the releases and platforms they came from). They take `site` and `issue`, return
no emails or hashes, and show actors by display name only.
The tools are read-only, so an assistant cannot resolve or ignore issues.
