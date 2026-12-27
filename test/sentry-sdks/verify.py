"""Read the SDK probes without writing credentials or response bodies to output."""
import hashlib
import ipaddress
import json
import os
import re
import sys
import time
import uuid
from urllib.error import HTTPError
from urllib.parse import quote, urlencode
from urllib.request import HTTPRedirectHandler, Request, build_opener

ENVIRONMENT = "sdk-check"
TRANSACTION = "probe transaction"
SESSIONS = {"node", "python", "java", "dotnet", "browser"}
FEATURES = "app title level cause message crumb tag release env frames txn span log cron session privacy".split()


class NoRedirects(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


class API:
    def __init__(self, base, site):
        self.base = base.rstrip("/")
        self.site = int(site)
        self.session = os.environ.get("SUPERMETRY_SESSION")
        self.deadline = time.monotonic() + 240
        self.opener = build_opener(NoRedirects())

    def request(self, path, data=None, private=False, upload=False):
        if upload:
            headers = {"Authorization": "Bearer " + os.environ["SENTRY_AUTH_TOKEN"]}
        elif private:
            headers = {"Cookie": "supermetry_session=" + self.session}
        else:
            headers = {"Authorization": "Bearer " + os.environ["SUPERMETRY_TOKEN"]}
        if data:
            headers["Content-Type"] = "application/json"
            data = json.dumps(data).encode()
        req = Request(self.base + path, data=data, headers=headers)
        while True:
            try:
                with self.opener.open(req, timeout=10) as response:
                    return json.load(response)
            except HTTPError as error:
                if error.code != 429 or time.monotonic() > self.deadline:
                    raise
                time.sleep(min(int(error.headers.get("Retry-After") or 5), 30))

    def tool(self, tool_name, **args):
        args.update(site=self.site, period="7d")
        reply = self.request("/api/public/v1/mcp", {
            "jsonrpc": "2.0", "id": 1, "method": "tools/call",
            "params": {"name": tool_name, "arguments": args},
        })
        result = reply.get("result", {})
        if "error" in reply or result.get("isError"):
            return {}
        return json.loads(result["content"][0]["text"])

    def cli_release(self, version):
        org = quote(os.environ["SENTRY_ORG"], safe="")
        version = quote(version, safe="")
        path = f"/api/0/projects/{org}/{self.site}/releases/{version}/"
        commits = f"/api/0/organizations/{org}/releases/{version}/commits/"
        return self.request(path, upload=True), self.request(commits, upload=True)

    def logs(self, release):
        query = urlencode({"q": f"release:{release} env:{ENVIRONMENT}"})
        return self.request(f"/api/public/v1/sites/{self.site}/obs/logs?{query}")["data"]

    def app(self, path):
        return self.request(f"/api/private/sites/{self.site}/app/{path}", private=True)


def scrubbed(value):
    if isinstance(value, dict):
        forbidden = {"user", "user_id", "email", "username", "ip", "ip_address", "remote_addr",
                     "extra", "private_probe", "cookies", "vars", "query_string", "user-agent"}
        return all(key.lower() not in forbidden and scrubbed(item) for key, item in value.items())
    if isinstance(value, list):
        return all(map(scrubbed, value))
    if isinstance(value, str):
        if re.search(r"probe-(user|name|hidden|extra)|[\w.+-]+@[\w.-]+\.\w+", value, re.I):
            return False
        # Not addresses: the version of a .NET assembly and the :: between names in code.
        value = re.sub(r"\bVersion=[\d.]+|(?<=[A-Za-z_])::(?=[A-Za-z_])", " ", value)
        for part in re.findall(r"[a-fA-F0-9:.]+", value):
            if part.count(".") < 3 and part.count(":") < 2:
                continue
            try:
                ipaddress.ip_address(part.strip("."))
            except ValueError:
                continue
            return False
    return True


def private_fields_removed(body):
    runtime = body.get("contexts", {}).get("runtime", {})
    # A Java version such as 21.0.13.1 looks like an IP address.
    if re.fullmatch(r"\d+(\.\d+){3}", str(runtime.get("version", ""))):
        body = {**body, "contexts": {**body["contexts"], "runtime": {**runtime, "version": ""}}}
    req = body.get("request", {})
    headers = {key.lower() for key in req.get("headers", {})}
    contexts = body.get("contexts", {})
    allowed = {"os", "device", "runtime", "app", "browser", "culture", "trace",
               "gpu", "chrome", "node", "response"}
    return (scrubbed(body) and set(contexts) <= allowed and "name" not in contexts.get("device", {})
            and set(req) <= {"method", "path", "headers"}
            and "?" not in req.get("path", "")
            and headers <= {"content-type", "content-length", "accept", "accept-language"})


def check_monitor(api, monitors, slug, release):
    for monitor in monitors:
        if (monitor["slug"] == slug and monitor["environment"] == ENVIRONMENT
                and monitor["status"] == "ok"):
            history = api.app(f"monitors/{monitor['id']}/checkins")
            return any(c["release"] == release and c["status"] == "ok"
                       for c in history["checkins"])
    return False


def features(sdk):
    if sdk == "cli":
        return "app env title level release finalized commits debug maps cron privacy".split()
    if sdk == "browser":
        return [f for f in FEATURES if f not in ("message", "cron")] + ["uncaught", "handled", "feedback"]
    return FEATURES


def check_cli(api, row, release, bodies, monitors):
    try:
        info, commits = api.cli_release(release)
    except HTTPError as error:
        if error.code != 404:
            raise
        info, commits = {}, []
    row["release"] = info.get("version") == release
    row["finalized"] = row["release"] and bool(info.get("dateReleased"))
    row["commits"] = (row["release"] and info.get("commitCount") == len(commits) == 2
                      and {c["message"].strip() for c in commits} == {release + " 1", release + " 2"}
                      and len({c["id"] for c in commits if re.fullmatch("[0-9a-f]{40}", c["id"])}) == 2)
    if not api.session:
        return
    debug_id = str(uuid.UUID(hashlib.sha256(release.encode()).hexdigest()[:32]))
    row["debug"] = any(f["kind"] == "proguard" and f["debug_id"] == debug_id and f["cache_state"] == "ok"
                       for f in api.app("debug-files")["files"])
    row["cron"] = check_monitor(api, monitors, "sdk-check-cli", release)
    row["privacy"] = bool(bodies) and all(map(private_fields_removed, bodies))


def mapped(body, frames):
    return (body.get("symbolication") == "ok"
            and [(f.get("function"), f.get("lineno")) for f in frames] == [("checkout", 2), ("validate", 5)]
            and all(f.get("filename", "").split("/")[-1] == "checkout.ts"
                    and f.get("abs_path", "").split("/")[-1] == "deployed.min.js" for f in frames))


def check(api, sdk, run, monitors):
    slug = f"sdk-check-{sdk}"
    release = f"{slug}@{run}"
    dims = dict(release=release, environment=ENVIRONMENT)
    row = dict.fromkeys(features(sdk), False)
    row["app"] = sdk not in os.environ.get("FAILED", "").split()
    issues = api.tool("list_app_issues", status="all", **dims).get("issues", [])
    titles = {issue["id"]: issue["title"] for issue in issues}
    row["title"] = not api.session and any(": probe failure" in title for title in titles.values())
    row["env"] = bool(issues)
    events = api.tool("search_app_events", query=f"release:{release}", **dims).get("events", [])
    bodies = []
    handled = set()
    if not api.session and sdk != "cli":
        matches = api.tool("list_app_issues", query="level:error tag:probe:green", status="all", **dims)
        row["level"] = row["tag"] = any(": probe failure" in i["title"]
                                        for i in matches.get("issues", []))
    for event in events:
        if event["release"] != release:
            continue
        title = titles.get(event["issue_id"], "")
        if not api.session:
            if sdk not in ("cli", "browser"):
                row["message"] |= title == "probe message"
            continue
        body = api.app("events/" + quote(event["event_id"], safe=""))["body"]
        bodies.append(body)
        if body.get("release") != release:
            continue
        if "message" in row and title == "probe message" and body.get("message") == title:
            row["message"] = body.get("level") == "info"
        chain = body.get("exceptions", [])
        if not chain:
            continue
        outer = chain[-1]
        if sdk == "browser" and outer.get("value") == "probe uncaught":
            row["uncaught"] = (outer.get("mechanism", {}).get("handled") is False
                               and body.get("level") == "error" and bool(outer.get("frames")))
            continue
        if not outer.get("value", "").startswith("probe failure"):
            continue
        row["title"] = title == f"{outer.get('type')}: {outer['value']}"
        row["level"] = body.get("level") == "error"
        if sdk == "cli":
            row["maps"] = mapped(body, outer.get("frames", []))
            continue
        if sdk == "browser":
            row["handled"] = outer.get("mechanism", {}).get("handled") is True
            if row["handled"]:
                handled.add(event["event_id"])
        row["cause"] = any(e.get("value", "").startswith("probe cause") for e in chain[:-1])
        row["tag"] = body.get("tags", {}).get("probe") == "green"
        if sdk == "browser":
            row["tag"] &= body.get("tags", {}).get("client") == "browser"
        row["crumb"] = any(b.get("message") == "probe crumb [email]" for b in body.get("breadcrumbs", []))
        row["frames"] = any(f.get("function") and f.get("lineno", 0) > 0
                            for e in chain for f in e.get("frames", []))

    if sdk == "cli":
        check_cli(api, row, release, bodies, monitors)
        return row

    health = api.tool("get_release_health", **dims).get("health", {})
    row["release"] = health.get("release") == release
    row["session"] = None
    if sdk in SESSIONS:
        row["session"] = (row["release"] and health.get("health_source") == "sessions"
                          and health.get("sessions", 0) > 0)
    tx = api.tool("get_transaction", name=TRANSACTION, **dims)
    row["txn"] = tx.get("name") == TRANSACTION and tx["summary"]["count"] > 0
    row["span"] = row["txn"] and any(g["op"] == "probe.child" and g["count"] > 0
                                     for g in tx["span_groups"])
    logs = api.logs(release)
    row["log"] = any(log["release"] == release and log["environment"] == ENVIRONMENT
                     and log["body"] == "probe log" for log in logs)
    row["privacy"] = (len(bodies) >= 2 and all(map(private_fields_removed, bodies))
                      and scrubbed([issues, logs, tx]))
    if sdk == "browser":
        row["feedback"] = False
        if api.session:
            row["feedback"] = any(
                item["event_id"] in handled and item["release"] == release
                and item["environment"] == ENVIRONMENT and item["message"] == "probe feedback"
                for item in api.app("feedback")["feedback"])
    else:
        row["cron"] = check_monitor(api, monitors, slug, release)
    return row


def verify(api, run, sdks):
    if not api.session:
        print("Event bodies, monitors, debug files and feedback need SUPERMETRY_SESSION.", file=sys.stderr)
    private = {"cause", "crumb", "frames", "cron", "privacy", "uncaught", "handled", "feedback", "maps", "debug"}
    columns = list(dict.fromkeys(f for sdk in sdks for f in features(sdk)))
    pending = set(sdks)
    rows = {sdk: dict.fromkeys(features(sdk), False) for sdk in sdks}
    deadline = time.monotonic() + 120
    while pending:
        step = "monitors"
        try:
            monitors = api.app("monitors")["monitors"] if api.session and pending - {"browser"} else []
            for sdk in sdks:
                if sdk not in pending:
                    continue
                step = sdk
                row = rows[sdk] = check(api, sdk, run, monitors)
                required = set(row)
                if not api.session:
                    required -= private
                    if sdk == "cli":
                        required.discard("level")
                if not row["app"] or all(row[key] is not False for key in required):
                    pending.remove(sdk)
        except HTTPError as error:
            print(f"{step} API returned HTTP {error.code}", file=sys.stderr)
            if error.code not in (404, 429, 503):
                break
        except (OSError, ValueError, KeyError, TypeError, IndexError, AttributeError):
            print(f"{step} API unavailable or unexpected response", file=sys.stderr)
            break
        if not pending or time.monotonic() >= deadline:
            break
        time.sleep(3)

    labels = {True: "ok", False: "missing", None: "not in this SDK"}
    widths = [7] + [15 if f == "session" else max(7, len(f)) for f in columns]

    def display(values):
        print("  ".join(v.ljust(w) for v, w in zip(values, widths)).rstrip())

    display(["SDK", *columns])
    for sdk in sdks:
        display([sdk, *(labels[rows[sdk][f]] if f in rows[sdk] else "-" for f in columns)])
        missing = [f for f, value in rows[sdk].items() if value is False]
        if missing and sdk in ("cli", "browser"):
            print(f"{sdk} missing " + ", ".join(missing), file=sys.stderr)
    return int(any(False in row.values() for row in rows.values()))


if __name__ == "__main__":
    base, site, run, *sdks = sys.argv[1:]
    sys.exit(verify(API(base, site), run, sdks))
