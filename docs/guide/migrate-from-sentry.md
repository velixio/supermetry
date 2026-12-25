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

## What moves and what does not

| In Sentry | In Supermetry |
|---|---|
| Errors and messages, breadcrumbs, tags, release, environment | Works. Some values are removed for privacy, see [What is removed](#what-is-removed-for-privacy) |
| Custom context (`setContext`) and extra data (`setExtra`) | **Not stored** |
| Sessions, crash-free users and sessions | Works when a release is set |
| Source maps, releases, commits, deploys | Works with `sentry-cli` and the bundler plugins |
| ProGuard, dSYM and ELF files | Works, see [Native and mobile symbols](apps.md#native-and-mobile-symbols) |
| Crash dumps from Electron | Works, see [Electron apps and native crashes](apps.md#electron-apps-and-native-crashes) |
| Performance (transactions, spans, traces) | Works |
| Logs | Works |
| Cron monitors | Works |
| User feedback (widget and `captureFeedback`) | Works. The older dialog, `Sentry.showReportDialog()`, does not open. See [User feedback](apps.md#user-feedback) |
| Attachments | Images (PNG, JPEG, WebP), text and JSON are stored. Other files keep their name and size only |
| CSP reports (`/api/<project id>/security/`) | Works |
| Session replay and profiles from the Sentry SDK | Not supported |
| Metrics from the Sentry SDK (`Sentry.metrics`) | Not supported. Send [OpenTelemetry metrics](observability.md) instead |
| Old events and issues | Not imported |
| Alert rules, members, saved searches, ownership rules | Not imported. Set them up again |

## 1. Create a project and copy the DSN

1. Choose **Add project** in the sidebar, then **App**.
2. Open the project's settings and choose **Installation**. **Your DSN** is at the top.
   If there is none yet, create one under **DSN keys** on the same page.

The DSN looks like a Sentry DSN: `https://<public key>@<your host>/<project id>`.

Create one Supermetry project for each Sentry project, so that issues of different
apps stay apart.

## 2. Change the DSN and set the release

Replace the DSN in the place where your app starts the SDK. Set `release` to the
version of your app, for example `my-app@1.0.0`. **Without a release you get errors,
but no crash-free rates by session**, because the SDKs send no sessions.

Keep the release name within 200 characters (fewer with accents or non-Latin letters,
because the limit is 200 bytes) and the environment within 32. Longer names are cut,
and then they no longer match the release you upload source maps for.

Up to version 0.1.39 Supermetry cut release names at 64. Names stored before the update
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
Java, .NET, Ruby, Android and Cocoa.

**Browser apps: allowed origins.** The DSN is public, because it is part of your
JavaScript. Under **DSN keys** you can create a key with **Allowed origins**, for
example `https://app.example.com`. A browser on any other site is then refused. Leave
the list empty for apps and servers. You can edit it later or revoke the key.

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

## 4. Upload source maps

Create an upload token under **Installation**, **Upload source maps**. Supermetry may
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

Supermetry reads commits from your checkout, not from GitHub. `--local` takes the newest
20 commits by default. `--auto` works too: `sentry-cli` 4 looks for a repository
integration first, prints a warning, and then reads the local commits. A CI job that
fetches only one commit can send only one. See [Releases and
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

**Logs.** With current SDKs you only call the logger:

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
only letters, digits, `-` and `_`, at most 64 characters. Capital letters become small.
The margin and the maximum runtime are at most 1,440 minutes (one day). A project can
have 200 monitors, and each environment counts as its own monitor. To get a message
when a job is missed, add an [alert rule](apps.md#alerts).

## What is removed for privacy

Supermetry removes personal data before it stores an event. You cannot turn this off.

| Data | What happens |
|---|---|
| User email, username, name | Removed |
| IP address | Used to find the country, then thrown away |
| User ID | Stored as a keyed hash. You can search for an ID that you know, but you cannot read the stored one. If your app sets none, the .NET and Android SDKs send a random ID of the installation, which then counts as one affected user |
| Custom context and extra data | Removed. Only the standard contexts stay, such as device, system, browser and runtime |
| Cookies, most request headers, query strings, request bodies | Removed. The path, the method and four harmless headers stay |
| Local variables in stack frames | Removed. The lines of source code that the SDK sends are kept |
| Text in messages, error values, breadcrumbs and tags | Emails, tokens, IP addresses, card numbers, UUIDs and home folders are replaced, for example by `[email]` or `[uuid]` |
| Six or more digits in a row in such text | Replaced by `[num]` |

What this means for your daily work:

- To find the errors of one customer, search for the user ID your app sets, for example
  `user:4821`. This needs the permission to read profiles, and it is off in anonymous
  tracking mode. You cannot search by email, unless your app uses it as the user ID.
- You can search tags with `tag:plan:enterprise`, but not by an order number. A tag
  `order_id` with `20261222001` is stored as `[num]`, and a UUID as `[uuid]`. A short
  value such as `48211` or `enterprise` stays. See
  [search terms](apps.md#searching-issues-saved-views-and-bulk-actions).
- If you need data from `setContext` or `setExtra`, send it as a tag or as a log
  attribute. The same replacements apply there, but `plan: "pro"` arrives unchanged.
- Tag values are cut to 200 characters. An event keeps at most 50 tags, and its issue
  statistics use the first 20 in alphabetical order.
- Do not put secrets or personal data in tags or messages. The replacement works by
  pattern and cannot know every kind of secret.

**Check what your SDK sends.** The JavaScript SDK 11 and the Python SDK 3 collect more
by default than the versions before them: user data, cookies, headers and bodies. The
old options `sendDefaultPii` and `send_default_pii` no longer exist. Supermetry removes
this data on arrival, but it still travels over the network. The options that replace
them are `dataCollection` and `data_collection`.

To delete what is stored about one user, see
[Erasing a user's data](apps.md#erasing-a-users-data).

## Limits

These are the defaults. The person who runs the server can change those with a variable;
see [App Monitoring intake](configuration.md#app-monitoring-intake).

| Limit | Default | What happens above it | Variable |
|---|---|---|---|
| Requests from one IP address | 600 a minute, at most 120 at once | 429 `rate limited` | `SUPERMETRY_SENTRY_IP_PER_MIN` |
| Errors and feedback for one project | 600 a minute | 429 `spike protection` | `SUPERMETRY_APP_SPIKE_PER_MIN` |
| Errors and session updates for one DSN key | 600 a minute | 429 `rate limited`, or 200 when a part of the request was accepted | Rises with `SUPERMETRY_APP_SPIKE_PER_MIN`, never below 600 |
| Spans for one project | 60,000 a minute | 429, or 200 when a part was accepted | `SUPERMETRY_SPANS_PER_MIN` |
| Log records for one project | 5,000,000 a day (UTC) | 200, and the rest is dropped | Project settings, **App** |
| Size of a request, unpacked | 20 MiB | 413 `envelope too large` | none |
| Size of one event | 1 MiB | 200, and the event is dropped | none |
| Size of an attachment | 1 MiB, 5 MiB for one event | Only the name and size are kept | none |
| Age of an event | 7 days | 200, and the event is dropped | Project settings, **App** |

**Data health** counts what goes over the limits for requests per IP address, for errors, for
spans and for the size of a request.

After a 429 the SDK sends no errors for 60 seconds. **Errors from that time are lost.**
The SDK does not send them later.

Many app servers behind one public IP address share the limit for that address. The same
happens when all browsers seem to come from your proxy: then set up
[trusted proxies](configuration.md#how-supermetry_trusted_proxies-works).

Every successful reply also tells the SDK not to send profiles, replays and Sentry
metrics. The header is
`X-Sentry-Rate-Limits: 3600:profile;profile_chunk;replay;trace_metric:project:not_supported`.
That is normal and not an error. If performance is turned off for the project,
`transaction` and `span` are in the list too.

**How long data is kept:** the details of an event 30 days, spans 14 days, logs 7 days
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
   Without a rule, only the person an issue is assigned to gets an email.
2. Invite your team. Viewers can read issues but not change them.
3. Change the DSN in production and watch **Issues** and **Data health** for a day.
4. Remove the old `SENTRY_*` variables from CI.
5. Keep the old Sentry project for as long as you need its history. Supermetry does not
   import it.

## When something is missing

Set `debug: true` in JavaScript, `debug=True` in Python or `Debug: true` in Go. The SDK
then prints the status of a refused request; Python and Go also print the reason. In a
browser, open the network tab and look for requests to `/envelope/`. The reason is in the
reply and in the `X-Sentry-Error` header.

| What you see | Reason | What to do |
|---|---|---|
| 401 `invalid DSN key` | The key is wrong or revoked, or it belongs to another project | Copy the whole DSN again. The key and the project ID belong together |
| 401 `missing DSN key` | A proxy or tunnel removed the key | Pass on the query string and the `X-Sentry-Auth` header |
| 403 `origin not allowed` | The page is not in the key's allowed origins | Add the origin with **Edit origins** |
| 429 `rate limited` or `spike protection` | A [limit](#limits) was reached | Wait a minute. If it happens often, send less or raise the limit |
| 413 `envelope too large` | The request is over 20 MiB | Send smaller attachments |
| 200, but no issue | The event was filtered, is too old, or is over 1 MiB | See below |
| No crash-free sessions | No release is set | Set `release` |
| Stack trace is minified | The map is missing, or was uploaded after the event | Upload it and send a new error |
| The cron monitor does not appear | No schedule was sent, or the name has a space or a dot | See [Cron monitors](#6-performance-logs-and-cron-monitors) |
| Python `logging` errors make no issues since version 3 | Version 3 no longer does this by default | Add `LoggingIntegration(event_level=logging.ERROR)` |

**200, but no issue.** Crawlers and browser extensions are filtered by default. An
event with the User-Agent of a search engine or another bot also gets `200` and disappears.
The switches are in the project settings under **App**,
**Inbound filters**. **Data health** counts events that were filtered, too old, invalid or
over a project or key limit, and also refused keys and origins, requests over the IP limit,
requests that were too large or came while the server was busy, and check-ins that were not
accepted. See [Checking delivery](apps.md#checking-delivery).

**`sentry-cli`.** These are the messages of version 4. Versions 2 and 3 use the address
and the organization from the upload token and print a warning.

| Message | Reason | What to do |
|---|---|---|
| `organization not found; this token belongs to the organization "..."` | `SENTRY_ORG` still names your Sentry organization | Remove it |
| `Refusing to route requests here because it doesn't match the host your Sentry credentials are for` | `SENTRY_URL`, or the `url` in `.sentryclirc`, still points to Sentry | Remove it |
| `project not found` | `SENTRY_PROJECT` is wrong | Use the ID or slug of the Supermetry project |
| `Could not auto-detect organization and project` | `SENTRY_PROJECT` is not set | Set it |
| `No releases found for ...` | `SENTRY_ORG` or `SENTRY_PROJECT` is wrong | Check both |
