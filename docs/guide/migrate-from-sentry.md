# Move from Sentry or GlitchTip

Supermetry accepts events from the standard Sentry SDKs. You keep the SDK and the
code that captures errors. You change the DSN, and you set a release.

This guide is for people who run Sentry today, in the cloud or on their own server,
and for developers of the apps that send to it. GlitchTip uses the same SDKs, so the
same steps apply.

Checked on 2026-12-22 against the Sentry documentation of that day, with
`@sentry/browser` and `@sentry/node` 11.29.0, `sentry-sdk` for Python 3.1.0,
`sentry-go` 0.50.1, `@sentry/vite-plugin` 11.29.0 and `sentry-cli` 4.9.0. Where an
older SDK version needs something else, the step says so.

On 2026-12-27 errors, messages, transactions, logs, cron check-ins and, where the SDK can
send them, sessions were also checked with Node 11.29.0, Python 3.1.0, Go 0.50.1, PHP 5.0.0,
Ruby 7.3.0, Java 8.69.1 and .NET 7.1.0. Logs from the Go SDK need a version newer than 0.2.4.

## What moves and what does not

| In Sentry | In Supermetry |
|---|---|
| Errors and messages, breadcrumbs, tags, release, environment | Works. Some values are removed for privacy, see [What is removed](#what-is-removed-for-privacy) |
| Custom context (`setContext`) and extra data (`setExtra`) | **Not stored** |
| Sessions, crash-free users and sessions | Set a release and check that your SDK sends sessions. User counts need an ID |
| Source maps, releases, commits, deploys | Works with `sentry-cli` and the bundler plugins |
| ProGuard, dSYM and ELF files | Works, see [Native and mobile symbols](apps.md#native-and-mobile-symbols) |
| Crash dumps from Electron | Works, see [Electron apps and native crashes](apps.md#electron-apps-and-native-crashes) |
| Performance (transactions, spans, traces) | Works |
| Logs | Works |
| Cron monitors | Works |
| User feedback (widget, `captureFeedback` and [crash report dialog](#crash-report-dialog)) | Works. See [User feedback](apps.md#user-feedback) |
| Attachments | PNG, JPEG, WebP, scrubbed text and JSON. Other files keep metadata only |
| CSP reports (`/api/<project id>/security/?sentry_key=<public key>`) | Up to 20 per request |
| Session replay and profiles from the Sentry SDK | Not supported |
| Metrics from the Sentry SDK (`Sentry.metrics`) | Not supported. Send [OpenTelemetry metrics](observability.md) instead |
| Old events and issues | Not imported |
| Alert rules, members, saved searches, ownership rules | Not imported. Set them up again |

## 1. Create a project and copy the DSN

1. Choose **Add project** in the sidebar, then **App**.
2. Open the project's settings and choose **Installation**. **Your DSN** is at the top.
   If there is none yet, choose **Create DSN**.

The DSN looks like a Sentry DSN: `https://<public key>@<your host>/<project id>`.

Create one Supermetry project for each Sentry project, so that issues of different
apps stay apart.

## 2. Change the DSN and set the release

Replace the DSN in the place where your app starts the SDK. Set `release` to the
version of your app, for example `my-app@1.0.0`. **Without a release you get errors,
but no crash-free rates by session.** With a release, check that your SDK sends sessions.

Keep releases within 200 bytes and event environments within 32 bytes. Events cut
longer values. The release API refuses longer names.

Up to version 0.1.39 Supermetry cut release names at 64 bytes. Names stored before the update
stay cut, so a build with a longer name appears twice: its old numbers under the cut
name, new ones under the full name. An old build does not reopen a resolved issue only
because its full name is new. If several builds have the same first 64 bytes, a newer
one of them does not reopen an issue that was resolved in one of these builds. If an
issue was resolved in a named release under its cut name, and already had events with
that name, later events with the full name of the release do not reopen it either. This
can only happen through the API, which takes the name of a release. In both cases,
resolve the issue again without a release to be told when it comes back.

If several builds have the same first 64 bytes, an old build that sends for the first
time after the update can count as the latest release until the next new build appears.
A release with a different name can also stay the latest. In alert rules, name the
release instead of `latest` during that time.

**Browser** (`npm install @sentry/browser`)

```js
import * as Sentry from "@sentry/browser";

Sentry.init({
  dsn: "https://<public key>@<your host>/<project id>",
  release: "my-app@1.0.0",
  environment: "production",
});
```

**Node** (`npm install @sentry/node`)

```js
const Sentry = require("@sentry/node");

Sentry.init({
  dsn: "https://<public key>@<your host>/<project id>",
  release: "my-app@1.0.0",
  environment: "production",
});
```

**Python** (`pip install sentry-sdk`)

```python
import sentry_sdk

sentry_sdk.init(
    dsn="https://<public key>@<your host>/<project id>",
    release="my-app@1.0.0",
    environment="production",
)
```

**Go** (`go get github.com/getsentry/sentry-go`)

```go
err := sentry.Init(sentry.ClientOptions{
	Dsn:         "https://<public key>@<your host>/<project id>",
	Release:     "my-app@1.0.0",
	Environment: "production",
})
```

If your Node or Python app calls `init` without a DSN, you do not need to change code.
Set these variables where the app runs:

```sh
export SENTRY_DSN="https://<public key>@<your host>/<project id>"
export SENTRY_RELEASE="my-app@1.0.0"
export SENTRY_ENVIRONMENT="production"
```

The **Installation** page also has snippets for React, Electron, PHP,
Java, .NET, Ruby, Android and Cocoa (iOS, macOS).

**Browser apps: allowed origins.** The DSN is public, because it is part of your
JavaScript. Under **DSN keys** you can create a key with **Allowed origins (optional)**, for
example `https://app.example.com`. Other origins are refused. Requests without an
`Origin` header still work. You can edit the list or revoke the key.

## 3. Check that it works

Send one test error. For Node, save this as `check.js`, put in your DSN and run
`node check.js`:

```js
const Sentry = require("@sentry/node");

Sentry.init({
  dsn: "https://<public key>@<your host>/<project id>",
  release: "my-app@1.0.0",
});
Sentry.captureException(new Error("Supermetry test error"));
Sentry.flush(5000).then((ok) => console.log(ok ? "sent" : "not sent"));
```

For Python, save this as `check.py` and run `python check.py`:

```python
import sentry_sdk

sentry_sdk.init(
    dsn="https://<public key>@<your host>/<project id>",
    release="my-app@1.0.0",
)
sentry_sdk.capture_exception(ValueError("Supermetry test error"))
sentry_sdk.flush(5)
```

Open **Issues** in the project. The error is there after a few seconds. `sent` only
means that the SDK has nothing left to send. If the issue does not appear, see
[When something is missing](#when-something-is-missing).

### Crash report dialog

Keep your browser SDK call to `Sentry.showReportDialog({ eventId })`. Use the ID returned
by `Sentry.captureException(error)`. The SDK loads the script from `/api/embed/error-page/`
on the DSN host and the form posts there. Allow that host in `script-src` and `connect-src`
if you use a Content Security Policy. Reports appear in **User feedback** even if the
event has not arrived yet.

You can set `lang`, the title, subtitles, labels and success or error messages. The SDK
puts prefilled names and emails in the script URL, so omit them if a proxy logs query
strings. Supermetry discards the name and keeps at most a keyed hash of the email.

## 4. Upload source maps

Under **Installation**, **Upload source maps**, choose **Create upload token**. Supermetry may
ask for your password first, and shows the token only once. It holds the
address of your server and your organization, so you set only two variables:

```sh
npm install --save-dev @sentry/cli
export SENTRY_AUTH_TOKEN="<upload token>"
export SENTRY_PROJECT="<project id or slug>"
npx sentry-cli sourcemaps inject ./dist
npx sentry-cli sourcemaps upload --release my-app@1.0.0 ./dist
```

`sentry-cli` 4 sends reports about its own errors to Sentry. Set
`SENTRY_CLI_NO_TELEMETRY=1` if you do not want that.

Run this after the build and before you publish the files, because `inject` changes
them. Use the same release as in `Sentry.init`.

**Remove what is left from Sentry in your CI:** `SENTRY_ORG`, `SENTRY_URL`, the `url` in
a `.sentryclirc` file, and the `org` option of a bundler plugin. For Vite and
other bundlers, see [Upload source maps](source-maps.md). It also shows how to make the
build fail when an upload fails.

A map helps only events that arrive after it. Events that are already stored do not change.

## 5. Record releases and deploys

With the same two variables, in a git checkout of your app:

```sh
npx sentry-cli releases new my-app@1.0.0
npx sentry-cli releases set-commits my-app@1.0.0 --local
npx sentry-cli releases finalize my-app@1.0.0
npx sentry-cli deploys new -r my-app@1.0.0 -e production
```

Version 4 of `sentry-cli` prints a warning that these are the names of version 3. They
still work. The new names are `release create`, `release set-commits`,
`release finalize` and `release deploy my-app@1.0.0 production`.

`sentry-cli` reads your checkout. Supermetry stores commit messages, author names
and emails. For the first release, `--local` takes up to 20 commits by default.
`--auto` in version 4 warns and falls back to local commits. A CI job that fetches only
one commit can send only one. See [Releases and
deploys](apps.md#releases-and-deploys).

## 6. Performance, logs and cron monitors

If your app already sends these to Sentry, they arrive with the new DSN.

**Performance.** Set a sample rate. For browsers, also add the tracing integration.

```js
Sentry.init({
  dsn: "https://<public key>@<your host>/<project id>",
  release: "my-app@1.0.0",
  integrations: [Sentry.browserTracingIntegration()], // browsers only: Node has no such function
  tracesSampleRate: 0.2,
});
```

In Python the option is `traces_sample_rate=0.2`. In Go, set `EnableTracing: true` and
`TracesSampleRate: 0.2`. See [Performance](apps.md#performance).

**Logs.** With JavaScript 11 and Python 3, call the logger (up to 1,000 records and 4 MiB per log item):

```js
Sentry.logger.info("Order created", { plan: "pro" });
```

```python
sentry_sdk.logger.info("Order created", attributes={"plan": "pro"})
```

Older SDKs need a switch: `enableLogs: true` in JavaScript before 10.71.0, and
`enable_logs=True` in Python before 2.68.0. To send what Python's `logging` module
writes with version 3, add `LoggingIntegration()` to `integrations`. See
[Observability](observability.md).

**Cron monitors.** The first check-in that carries a schedule creates the monitor.
Without a schedule nothing is created, so always send one:

```js
Sentry.withMonitor("nightly-export", () => runExport(), {
  schedule: { type: "crontab", value: "0 2 * * *" },
  checkinMargin: 5, // minutes
  maxRuntime: 30, // minutes
  timezone: "Europe/Vienna",
});
```

```python
from sentry_sdk.crons import monitor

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

Monitors are listed in the project settings under **Cron monitors**. The name may hold
only `a-z`, digits, `-` and `_`, at most 64 characters. Capital letters become small.
The margin and the maximum runtime are at most 1,440 minutes (one day). A project can
have 200 monitors, and each environment counts as its own monitor. To get a message
when a job is missed, add an [alert rule](apps.md#alerts).

## What is removed for privacy

Supermetry removes personal data before it stores an event. You cannot turn this off.
It does not look into images.

| Data | What happens |
|---|---|
| User email, username, name | Removed |
| IP address | The request IP can give the country. The user IP in the event is ignored |
| User ID | Stored as a keyed hash of its first 128 bytes. You can search for an ID that you know, but you cannot read the stored one. If your app sets none, the .NET and Android SDKs send a random ID of the installation, which then counts as one affected user |
| Custom context and extra data | Removed. Only the standard contexts stay, such as device, system, browser and runtime |
| Cookies, most request headers, query strings, request bodies | Removed. The path, the method and four harmless headers stay |
| Local variables in stack frames | Removed. Source lines are scrubbed and limited |
| Text in messages, error values, breadcrumbs and tags | Emails, tokens, IP addresses, card numbers, UUIDs and home folders are replaced, for example by `[email]` or `[uuid]` |
| Six or more digits in a row in such text | Usually `[num]`. The `error_code` tag can keep up to 10 digits |

What this means for your daily work:

- To find the errors of one customer, search for the user ID your app sets, for example
  `user:4821`. This needs the permission to read profiles, and it is off in anonymous
  tracking mode. You cannot search by email, unless your app uses it as the user ID.
- You can search tags with `tag:plan:enterprise`, but not by a masked order number. A tag
  `order_id` with `20261222001` is stored as `[num]`, and a UUID as `[uuid]`. A short
  value such as `48211` or `enterprise` stays. See
  [search terms](apps.md#searching-issues-saved-views-and-bulk-actions).
- If you need data from `setContext` or `setExtra`, send it as a tag or as a log
  attribute, for example `plan: "pro"`. The same replacements apply there, and log
  attributes with sensitive names are dropped.
- Event details keep up to 50 tags. Values are cut to 200 bytes, URL paths to
  512. Search and issue counts use up to the first 20 alphabetically, subject to project limits.
- Do not put secrets or personal data in tags or messages. The replacement works by
  pattern and cannot know every kind of secret.

**Check what your SDK sends.** The JavaScript SDK 11 and the Python SDK 3 collect more
by default than the versions before them: user data, cookies, headers and bodies. The
old options `sendDefaultPii` and `send_default_pii` no longer exist. The data travels
over the network before Supermetry scrubs it. The replacement options are
`dataCollection` and `data_collection`.

Session starts with a device ID also count as app opens under a stable hash.
To erase them, enter the device ID as **Install ID** too. See [Erasing a user's data](apps.md#erasing-a-users-data).

## Limits

See [App Monitoring intake](configuration.md#app-monitoring-intake).

| Limit | Default | What happens above it | Variable |
|---|---|---|---|
| Requests from one IP address | 600 a minute, burst of 120 | 429 `rate limited` | `SUPERMETRY_SENTRY_IP_PER_MIN` |
| Errors, CSP reports and feedback per project | 600 a minute | 429 `spike protection` | `SUPERMETRY_APP_SPIKE_PER_MIN` |
| Errors, CSP reports and session updates per DSN key | 600 a minute | 429 `rate limited`, or 200 when a part of the request was accepted | Rises with `SUPERMETRY_APP_SPIKE_PER_MIN`, never below 600 |
| Spans for one project | 60,000 a minute | 429, or 200 when a part was accepted | `SUPERMETRY_SPANS_PER_MIN` |
| Log records for one project | 5,000,000 a day (UTC) | 200, and the rest is dropped | Project settings, **App** |
| Envelope bodies read at once | 32, plus 32 with the key only inside | 503 `too many requests in flight` | `SUPERMETRY_SENTRY_MAX_INFLIGHT` |
| Envelope | 20 MiB packed and unpacked. With the key only inside, 2 MiB on the wire and 64 KiB for the header | 413 `envelope too large` | none |
| Size of one event | 1 MiB | 200, and the event is dropped | none |
| First 32 attachments per event | 1 MiB each, 5 MiB total. While waiting for symbols, 128 KiB total | Metadata only | none |
| Age of an event | 7 days | 200, and the event is dropped | Project settings, **App** |

Envelopes over 500 items get 400. After a 429, check `X-Sentry-Rate-Limits`.
A span limit pauses transactions and spans for 60 seconds. Other 429s pause errors for 60 seconds.
**Events skipped during the pause are lost.**

Many app servers behind one public IP address share the limit for that address. The same
happens when all browsers seem to come from your proxy: then set up
[trusted proxies](configuration.md#how-supermetry_trusted_proxies-works).

A successful envelope reply tells the SDK to skip profiles, replays and Sentry metrics:
`X-Sentry-Rate-Limits: 3600:profile;profile_chunk;replay;trace_metric:project:not_supported`.
With performance off, `transaction` and `span` are in the list too.

**How long data is kept:** the details of an event 30 days, spans up to 14 days, logs 7 days
(you can choose 1 to 30). Issues and their counts stay longer.

## Run both side by side

Test before you switch. There are two ways.

**A test environment first.** This works with every SDK. Give your test or staging
environment the new DSN and leave production as it is. When you are satisfied, change
production.

**Both at once in the browser.** The browser SDK can send everything to two DSNs:

```js
import * as Sentry from "@sentry/browser";

const sentryDsn = "https://<key>@<sentry host>/<project id>";
const supermetryDsn = "https://<public key>@<your host>/<project id>";

Sentry.init({
  dsn: sentryDsn,
  release: "my-app@1.0.0",
  transport: Sentry.makeMultiplexedTransport(Sentry.makeFetchTransport, () => [
    sentryDsn,
    supermetryDsn,
  ]),
});
```

This doubles the requests from each browser. Upload the source maps to both sides.
`@sentry/node` 11 does not offer this function; use a test environment there.

The numbers will not be equal. Supermetry groups errors by its own rules, filters
crawlers and browser extensions by default, and counts a browser session with an
uncaught error as crashed, also when SDK 11 reports it as `unhandled`.

## Finish the move

1. Set up [alert rules](apps.md#alerts) and [notification channels](notifications.md).
   Assignee emails and weekly digests work without a rule.
2. Invite your team. Viewers can read issues but not change them.
3. Change the DSN in production and watch **Issues** and **Data health** for a day.
4. Keep the new `SENTRY_AUTH_TOKEN` and `SENTRY_PROJECT` in CI.
5. Keep the old Sentry project for as long as you need its history. Supermetry does not
   import it.

## When something is missing

Set `debug: true` in JavaScript, `debug=True` in Python or `Debug: true` in Go. The SDK
then prints the status of a refused request; Python and Go also print the reason. In a
browser, open the network tab and look for requests to `/envelope/`. The reason is in the
reply and in the `X-Sentry-Error` header.

| What you see | Reason | What to do |
|---|---|---|
| 401 `invalid DSN key` | The key is wrong, expired or revoked, or it belongs to another project | Copy the whole DSN again. The key and the project ID belong together |
| 401 `missing DSN key` | A proxy or tunnel removed the key | Pass on the query string and the `X-Sentry-Auth` header |
| 403 `origin not allowed` | The page is not in the key's allowed origins | Add the origin with **Edit origins** |
| 429 `rate limited` or `spike protection` | A [limit](#limits) was reached | Wait a minute. If it happens often, send less or raise the limit |
| 413 `envelope too large` | The [envelope or header](#limits) is too large | Reduce the request or send the key in a header |
| 200, but no issue | The event was filtered, is too old, or is over 1 MiB | See below |
| No crash-free sessions | No sessions received | Check `release` and session tracking |
| Stack trace is minified | The map is missing, or was uploaded after the event | Upload it and send a new error |
| The cron monitor does not appear | No schedule was sent, or the name has a space or a dot | See [Cron monitors](#6-performance-logs-and-cron-monitors) |
| Python `logging` errors make no issues since version 3 | Version 3 no longer does this by default | Add `LoggingIntegration(event_level=logging.ERROR)` |

**200, but no issue.** Crawlers and browser extensions are filtered by default.
Check **Settings**, **App**, **Inbound filters**. **Data health** counts filtered,
old and invalid events, refused keys and origins, invalid check-ins and requests
over the limits. See [Checking delivery](apps.md#checking-delivery).

**`sentry-cli`.** These are the messages of version 4. Versions 2 and 3 use the address
and the organization from the upload token and print a warning.

| Message | Reason | What to do |
|---|---|---|
| `organization not found; this token belongs to the organization "..."` | `SENTRY_ORG` still names your Sentry organization | Remove it |
| `Refusing to route requests here because it doesn't match the host your Sentry credentials are for` | `SENTRY_URL`, or the `url` in `.sentryclirc`, still points to Sentry | Remove it |
| `project not found` | `SENTRY_PROJECT` is wrong | Use the ID or slug of the Supermetry project |
| `Could not auto-detect organization and project` | `SENTRY_PROJECT` is not set | Set it |
| `No releases found for ...` | `SENTRY_ORG` or `SENTRY_PROJECT` is wrong | Check both |
