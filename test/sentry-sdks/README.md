# Check Sentry SDKs against Supermetry

Use a spare app project with performance and logs enabled. These are real writes.
The issues, releases, logs and daily cron monitors stay in the project.
Disable the monitors afterwards if you do not want missed check-ins.

Run from this directory on a machine with Bash, Python 3 and Docker with host
networking. Docker needs access to the image and package registries. Both the
host and containers must reach Supermetry. Use a DSN without origin restrictions.

Set BASE to the Supermetry URL (without /api), DSN to the app DSN, SITE to its
numeric ID and TOKEN to an API key with stats:read for the project.
The public API provides issues, event IDs, releases, performance and logs.
Only the dashboard API returns event bodies and monitors. For a complete check,
sign in to the same project and enter the supermetry_session cookie value below.
Use a trusted machine. The token argument can be visible in local process lists.

```bash
read -rs -p 'Session cookie value: ' SUPERMETRY_SESSION
export SUPERMETRY_SESSION
./run.sh "$BASE" "$DSN" "$TOKEN" "$SITE"
./run.sh "$BASE" "$DSN" "$TOKEN" "$SITE" node python go
unset SUPERMETRY_SESSION
```

The default runs node, python, go, php, ruby, java and dotnet in parallel.
Versions are at the top of run.sh. A fake DOM would not test browser delivery.
Look for sdk-check-<sdk>@<run id> in the sdk-check environment.
The verifier retries for about a minute. A failed app or missing check exits 1.
Set SDK_CHECK_LOGS to an existing folder to keep the output of each app.
Without the cookie you get partial results and exit 1. SDKs with no standalone
session API show “not in this SDK”. Run offline tests with `python3 -B -m unittest`.
