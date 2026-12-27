"""Read the SDK probes without writing credentials or response bodies to output."""
import ipaddress
import json
import os
import re
import sys
import time
from urllib.error import HTTPError
from urllib.parse import quote, urlencode
from urllib.request import HTTPRedirectHandler, Request, build_opener

ENVIRONMENT = "sdk-check"
TRANSACTION = "probe transaction"
SESSIONS = {"node", "python", "java", "dotnet"}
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

    def request(self, path, data=None, private=False):
        if private:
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


def check(api, sdk, run, monitors):
    slug = f"sdk-check-{sdk}"
    release = f"{slug}@{run}"
    dims = dict(release=release, environment=ENVIRONMENT)
    row = dict.fromkeys(FEATURES, False)
    row["app"] = sdk not in os.environ.get("FAILED", "").split()
    issues = api.tool("list_app_issues", status="all", **dims).get("issues", [])
    titles = {issue["id"]: issue["title"] for issue in issues}
    row["title"] = not api.session and any(": probe failure" in title for title in titles.values())
    row["env"] = bool(issues)
    events = api.tool("search_app_events", query=f"release:{release}", **dims).get("events", [])
    bodies = []
    if not api.session:
        matches = api.tool("list_app_issues", query="level:error tag:probe:green", status="all", **dims)
        row["level"] = row["tag"] = any(": probe failure" in i["title"]
                                        for i in matches.get("issues", []))
    for event in events:
        if event["release"] != release:
            continue
        title = titles.get(event["issue_id"], "")
        if not api.session:
            row["message"] |= title == "probe message"
            continue
        body = api.app("events/" + quote(event["event_id"], safe=""))["body"]
        bodies.append(body)
        if body.get("release") != release:
            continue
        if title == "probe message" and body.get("message") == title:
            row["message"] = body.get("level") == "info"
        chain = body.get("exceptions", [])
        if not chain or not chain[-1].get("value", "").startswith("probe failure"):
            continue
        outer = chain[-1]
        row["title"] = title == f"{outer.get('type')}: {outer['value']}"
        row["level"] = body.get("level") == "error"
        row["cause"] = any(e.get("value", "").startswith("probe cause") for e in chain[:-1])
        row["tag"] = body.get("tags", {}).get("probe") == "green"
        row["crumb"] = any(b.get("message") == "probe crumb [email]" for b in body.get("breadcrumbs", []))
        row["frames"] = any(f.get("function") and f.get("lineno", 0) > 0
                            for e in chain for f in e.get("frames", []))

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
    for monitor in monitors:
        if (monitor["slug"] == slug and monitor["environment"] == ENVIRONMENT
                and monitor["status"] == "ok"):
            history = api.app(f"monitors/{monitor['id']}/checkins")
            row["cron"] = any(c["release"] == release and c["status"] == "ok"
                              for c in history["checkins"])
    return row


def verify(api, run, sdks):
    if not api.session:
        print("Event bodies and monitors need SUPERMETRY_SESSION.", file=sys.stderr)
    private = {"cause", "crumb", "frames", "cron", "privacy"}
    required = set(FEATURES) if api.session else set(FEATURES) - private
    pending = set(sdks)
    rows = {sdk: dict.fromkeys(FEATURES, False) for sdk in sdks}
    deadline = time.monotonic() + 120
    while pending:
        try:
            monitors = api.app("monitors")["monitors"] if api.session else []
            for sdk in sdks:
                if sdk not in pending:
                    continue
                row = rows[sdk] = check(api, sdk, run, monitors)
                if not row["app"] or all(row[key] is not False for key in required):
                    pending.remove(sdk)
        except HTTPError as error:
            print(f"API returned HTTP {error.code}", file=sys.stderr)
            if error.code not in (404, 429, 503):
                break
        except (OSError, ValueError, KeyError, TypeError, IndexError, AttributeError):
            print("API unavailable or unexpected response", file=sys.stderr)
            break
        if not pending or time.monotonic() >= deadline:
            break
        time.sleep(3)

    labels = {True: "ok", False: "missing", None: "not in this SDK"}
    widths = [7] + [15 if f == "session" else 7 for f in FEATURES]

    def display(values):
        print("  ".join(v.ljust(w) for v, w in zip(values, widths)).rstrip())

    display(["SDK", *FEATURES])
    for sdk in sdks:
        display([sdk, *(labels[rows[sdk][f]] for f in FEATURES)])
    return int(any(False in row.values() for row in rows.values()))


if __name__ == "__main__":
    base, site, run, *sdks = sys.argv[1:]
    sys.exit(verify(API(base, site), run, sdks))
