"""Usage: python app.py <case>
Generator for sentry-sdk fixtures, version 2 (requirements.txt) and 3 (requirements-v3.txt,
for testdata/python3 and transactions/python-v3-stream). Only init plus real behaviour; no manual
capture calls. Cases: unhandled-exception, logging-error, logging-stack, wsgi-sessions,
client-report, transaction. Set SENTRY_FIXTURE_COMPRESSION=br to send brotli bodies
(requires the brotli package; default is gzip).
"""
import logging
import os
import sys

import sentry_sdk
from sentry_sdk.integrations.logging import LoggingIntegration
from sentry_sdk.integrations.wsgi import SentryWsgiMiddleware

case = sys.argv[1]
kwargs = dict(
    dsn=os.environ["SENTRY_FIXTURE_DSN"],
    release="fixture@1.0.0",
    environment="fixture",
    server_name="fixture-host",
    traces_sample_rate=1.0 if case == "transaction" else 0,
)
# locals embed this machine's stdlib paths
if sentry_sdk.VERSION.startswith("2."):
    kwargs["include_local_variables"] = False
else:
    kwargs["data_collection"] = {"stack_frame_variables": False}
    if case.startswith("logging"):  # version 3 makes no issues of log records by itself
        kwargs["integrations"] = [LoggingIntegration(event_level=logging.ERROR)]
# brotli is installed in this venv (the SDK would pick it by default); force the
# usual gzip body unless a br fixture is asked for.
kwargs["_experiments"] = {"transport_compression_algo": os.environ.get("SENTRY_FIXTURE_COMPRESSION", "gzip")}
if case == "client-report":
    kwargs["before_send"] = lambda event, hint: None
if case == "logging-stack":
    kwargs["attach_stacktrace"] = True  # the default from SDK 3 on
sentry_sdk.init(**kwargs)


def app(environ, start_response):
    start_response("200 OK", [("Content-Type", "text/plain")])
    return [b"ok"]


if case == "unhandled-exception":
    # sys.excepthook is patched by the default integration; the atexit hook flushes
    def boom():
        raise ValueError("fixture unhandled exception")

    boom()
elif case == "logging-error":
    logging.getLogger("fixture").error("fixture logging error", exc_info=False)
elif case == "logging-stack":
    def sync_orders():
        logging.getLogger("fixture").error("fixture order sync failed")

    sync_orders()
elif case == "wsgi-sessions":
    wrapped = SentryWsgiMiddleware(app)
    from wsgiref.util import setup_testing_defaults

    for _ in range(3):
        env = {}
        setup_testing_defaults(env)
        b"".join(wrapped(env, lambda *a: None))
elif case == "transaction" and not sentry_sdk.VERSION.startswith("2."):
    # Version 3 has spans only: a segment takes the place of the transaction.
    def span(name, op):
        return sentry_sdk.start_span(name=name, attributes={"sentry.op": op, "sentry.segment.name.source": "route"})

    with span("GET /api/items", "http.server"):
        with span("select * from items where owner = 'fixture' and id = 42", "db.query"):
            pass
        with span("GET https://api.example.com/v1/items/12345?token=fixture", "http.client"):
            pass
elif case == "transaction":
    with sentry_sdk.start_transaction(name="GET /api/items", op="http.server", source="route"):
        with sentry_sdk.start_span(op="db.query", name="select * from items where owner = 'fixture' and id = 42"):
            pass
        with sentry_sdk.start_span(op="http.client", name="GET https://api.example.com/v1/items/12345?token=fixture"):
            pass
elif case == "client-report":
    raise RuntimeError("fixture dropped")  # unhandled; before_send drops it
else:
    sys.exit(f"unknown case {case}")

sentry_sdk.flush(5)
sentry_sdk.get_client().close(timeout=5)
