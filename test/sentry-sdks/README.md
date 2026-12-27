# Check Sentry SDKs against Supermetry

Use a spare app project with performance and logs enabled. These are real writes.
Issues, releases, commits, source maps, debug files, feedback, logs and daily cron
monitors stay in the project. Disable the monitors afterwards if you do not want
missed check-ins.

Run from this directory with Bash and Python 3. The clients other than browser
need Docker with host networking. The host and containers must reach Supermetry
and the relevant package and image registries. Use a DSN without origin restrictions.

The browser check needs Bun, Node, the existing Playwright installation in
`web/node_modules` and Chromium. Set CHROMIUM to the executable if it is not
`/usr/bin/chromium`. Bun installs and bundles the pinned browser SDK in a temporary
directory. Playwright serves the page and script by intercepting just those two
requests in headless Chromium. The SDK sends to the real DSN.

Set BASE to the Supermetry URL (without /api), DSN to the app DSN, SITE to its
numeric ID and TOKEN to an API key with stats:read for the project.
For cli, export SENTRY_ORG with the Supermetry organization slug and use a project
upload token with releases:write from Settings, Installation. Only cli and the
release verifier need that token. For event bodies, monitors, debug files and
feedback, sign in to the project and enter the supermetry_session cookie below.
Use a trusted machine. The token argument can be visible in local process lists.

```bash
read -rs -p 'Session cookie value: ' SUPERMETRY_SESSION
export SUPERMETRY_SESSION
read -rp 'Organization slug: ' SENTRY_ORG
read -rs -p 'Upload token: ' SENTRY_AUTH_TOKEN
export SENTRY_ORG SENTRY_AUTH_TOKEN
./run.sh "$BASE" "$DSN" "$TOKEN" "$SITE"
./run.sh "$BASE" "$DSN" "$TOKEN" "$SITE" cli browser
./run.sh "$BASE" "$DSN" "$TOKEN" "$SITE" node python go
unset SUPERMETRY_SESSION SENTRY_AUTH_TOKEN SENTRY_ORG
```

The default runs node, python, go, php, ruby, java, dotnet, cli and browser in
parallel. Versions are at the top of run.sh. Look for sdk-check-<sdk>@<run id>
in the sdk-check environment.

* cli creates and finalizes a release with two local commits in a disposable
  container. It injects and uploads a source map and uploads a ProGuard mapping.
  It sends one event and one scheduled check-in as raw envelopes.
  Versions 3.8.4 and 4.9.0 were checked.
  The maps check expects checkout.ts frames checkout on line 2 and validate on
  line 5, resolved by debug ID. The debug check requires the run's mapping cache.
* browser captures an uncaught error and a handled error with synthetic user
  data, tags, a cause and a breadcrumb. The verifier checks redaction and links
  feedback to the handled event. It also checks a transaction, child span, log
  and the SDK's automatic session.

The verifier retries for about two minutes. A failed app or missing check exits 1.
Set SDK_CHECK_LOGS to an existing folder to keep the output of each app.
Without the cookie you get partial results and exit 1. A dash means the check
does not apply. SDKs with no standalone session API show “not in this SDK”.
Run offline tests with `python3 -B -m unittest`.
