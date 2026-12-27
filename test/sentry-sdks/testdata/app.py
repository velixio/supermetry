import os
import time

import sentry_sdk as sentry
from sentry_sdk.crons import monitor
from sentry_sdk.traces import start_span


def identify():
    # Away from report(): SDKs send the source lines around an error, and those are kept.
    sentry.set_user({"id": "probe-user", "email": "probe@example.test",
                     "username": "probe-name", "ip_address": "{{auto}}"})
    sentry.set_extra("marker", "probe-extra")


def report():
    try:
        try:
            raise ValueError("probe cause")
        except ValueError as cause:
            raise RuntimeError("probe failure") from cause
    except RuntimeError:
        sentry.capture_exception()


@monitor(monitor_slug=os.environ["MONITOR"], monitor_config={
    "schedule": {"type": "crontab", "value": "0 2 * * *"},
})
def job():
    time.sleep(0.02)


sentry.init(dsn=os.environ["SENTRY_DSN"], release=os.environ["SENTRY_RELEASE"],
            environment=os.environ["SENTRY_ENVIRONMENT"], traces_sample_rate=1.0)
scope = sentry.get_isolation_scope()
scope.start_session()
identify()
sentry.set_tag("probe", "green")
sentry.add_breadcrumb(category="check", message="probe crumb probe@example.test")
report()
sentry.capture_message("probe message", level="info")
with start_span("probe transaction", attributes={"sentry.op": "task"}):
    with start_span("work", attributes={"sentry.op": "probe.child"}):
        time.sleep(0.02)
sentry.logger.info("probe log")
job()
scope.end_session()
client = sentry.get_client()
started = time.monotonic()
client.flush(timeout=15)
if client.transport is None or time.monotonic() - started >= 15:
    raise SystemExit(1)
