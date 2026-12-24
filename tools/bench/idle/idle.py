#!/usr/bin/env python3
"""Measure Supermetry's idle memory: a fresh server, then the same server after traffic.

See README.md in this directory for what is measured and why.
"""

from __future__ import annotations

import argparse
import base64
import contextlib
import http.cookiejar
import json
import os
import pathlib
import re
import shutil
import signal
import socket
import statistics
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import Any

ROOT = pathlib.Path(__file__).resolve().parents[3]
DEFAULT_DSN = "postgres://supermetry:supermetry@127.0.0.1:5433/supermetry?sslmode=disable"
STATES = {"fresh": "Fresh, empty server", "traffic": "Idle after traffic", "app": "Idle after App Monitoring traffic", "later": "Some time later"}
APP_PROJECTS = 40
EMAIL = "idle@example.test"
PASSWORD = "Idle-run-2026-long!"
MIB = 1024 * 1024


def run(args: list[str], *, cwd: pathlib.Path = ROOT, env: dict[str, str] | None = None, timeout: float = 600) -> str:
    result = subprocess.run(args, cwd=cwd, env=env, text=True, capture_output=True, timeout=timeout)
    if result.returncode != 0:
        raise RuntimeError(f"{pathlib.Path(args[0]).name} failed: {result.stderr[-800:]}")
    return result.stdout


class Database:
    """A scratch database on the server the DSN names, dropped on exit."""

    def __init__(self, dsn: str) -> None:
        self.admin = dsn
        self.name = f"idle_memory_{os.getpid()}"
        parts = urllib.parse.urlsplit(dsn)
        self.url = urllib.parse.urlunsplit(parts._replace(path="/" + self.name))

    def psql(self, sql: str, url: str | None = None) -> str:
        return run(["psql", url or self.admin, "-XAtq", "-v", "ON_ERROR_STOP=1", "-c", sql], timeout=60).strip()

    def recreate(self) -> None:
        self.drop()
        self.psql(f"create database {self.name}")

    def drop(self) -> None:
        self.psql(f"drop database if exists {self.name} with (force)")


def build(directory: pathlib.Path) -> None:
    """Build the server with the release flags of scripts/release.sh, twice: as
    shipped, and with the memory probe that reports the Go runtime's numbers."""
    flags = ["-tags", "embedui", "-trimpath", "-ldflags", "-s -w -X main.version=0.0.0-idle"]
    if not (ROOT / "web/dist/index.html").exists():
        raise RuntimeError("web/dist is missing; run `make web` first (the release binary embeds the dashboard)")
    env = {**os.environ, "CGO_ENABLED": "0"}
    run(["go", "build", *flags, "-o", str(directory / "supermetry"), "./cmd/supermetry"], env=env)
    probe = [*flags]
    probe[1] = "embedui,memprobe"
    run(["go", "build", *probe, "-o", str(directory / "supermetry-probe"), "./cmd/supermetry"], env=env)
    run(["go", "build", "-o", str(directory / "gen"), "./tools/gen"])
    run(["go", "build", "-o", str(directory / "loadtest"), "./loadtest"], cwd=ROOT / "tools/bench/load")
    run(["go", "build", "-o", str(directory / "envelope"), "./tools/bench/envelope"])


def traffic_file(directory: pathlib.Path, events: int) -> pathlib.Path:
    """One generated day, cut to `events` and moved to a single site."""
    out = directory / "traffic.ndjson"
    generator = subprocess.Popen(
        [str(directory / "gen"), "--tier", "S", "--days", "1", "--start", "2026-09-30", "--seed", "42", "--out", "-", "--quiet"],
        stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True,
    )
    assert generator.stdout is not None
    with out.open("w") as target:
        for number, line in zip(range(events), generator.stdout):
            record = json.loads(line)
            record["site"], record["host"] = 1, "site1.test"
            if number % 100 == 0:  # every public site is crawled
                record["ua"] = "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)"
            target.write(json.dumps(record, separators=(",", ":")) + "\n")
    generator.kill()
    generator.wait()
    return out


def free_port() -> int:
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        return int(probe.getsockname()[1])


class Server:
    def __init__(self, binary: pathlib.Path, database_url: str, directory: pathlib.Path, secret: str, profile: pathlib.Path | None, extra: dict[str, str]) -> None:
        self.port = free_port()
        self.base = f"http://127.0.0.1:{self.port}"
        self.binary = binary
        self.directory = directory
        # Defaults only: the required settings, plus the loopback proxy so that the
        # load generator can send one address per visitor. No developer setting leaks in.
        self.env = {k: v for k, v in os.environ.items() if not k.startswith(("SUPERMETRY_", "POSTGRES_", "GOGC", "GOMEMLIMIT", "GODEBUG"))}
        (directory / "empty.env").touch()
        self.env.update(
            SUPERMETRY_ENV_FILE=str(directory / "empty.env"), SUPERMETRY_DATABASE_URL=database_url, SUPERMETRY_SECRET_KEY=secret,
            SUPERMETRY_BASE_URL=self.base, SUPERMETRY_LISTEN=f"127.0.0.1:{self.port}", SUPERMETRY_TRUSTED_PROXIES="127.0.0.1/32",
            SUPERMETRY_MAX_SITES_PER_ORG=str(APP_PROJECTS + 1),
        )
        self.probe = binary.name.endswith("-probe")
        if self.probe:
            self.env["SUPERMETRY_MEMPROBE_DIR"] = str(profile or directory)
            if profile:
                self.env["SUPERMETRY_MEMPROBE_PROFILE"] = "1"
            else:
                self.env["GODEBUG"] = "memprofilerate=0"  # no profiling buckets, as in the release binary
        self.env.update(extra)
        self.probe_file = (profile or directory) / "memstats.json"
        self.log = (directory / "server.log").open("ab")
        started = time.monotonic()
        self.process = subprocess.Popen([str(binary), "serve"], cwd=directory, env=self.env, stdout=self.log, stderr=subprocess.STDOUT)
        try:
            self.ready_ms = self._wait_ready(started)
        except BaseException:
            self.stop()
            raise

    def _wait_ready(self, started: float) -> float:
        while time.monotonic() - started < 60:
            if self.process.poll() is not None:
                raise RuntimeError("server exited: " + (self.directory / "server.log").read_text()[-800:])
            with contextlib.suppress(OSError):
                with urllib.request.urlopen(self.base + "/readyz", timeout=1) as response:
                    if response.status == 200:
                        return (time.monotonic() - started) * 1000
            time.sleep(0.005)
        raise RuntimeError("server was not ready within 60 seconds")

    def cpu_seconds(self) -> float:
        fields = pathlib.Path(f"/proc/{self.process.pid}/stat").read_text().rpartition(")")[2].split()
        return (int(fields[11]) + int(fields[12])) / os.sysconf("SC_CLK_TCK")

    def memory(self) -> dict[str, float]:
        """Sizes in MiB."""
        proc = pathlib.Path(f"/proc/{self.process.pid}")
        status = dict(re.findall(r"^(\w+):\s+(\d+) kB$", (proc / "status").read_text(), re.MULTILINE))
        rollup = dict(re.findall(r"^(\w+):\s+(\d+) kB$", (proc / "smaps_rollup").read_text(), re.MULTILINE))
        parts = {"code": 0, "rodata": 0, "data": 0}  # the program file's own pages, by section
        kind = None
        for line in (proc / "smaps").read_text().splitlines():
            if re.match(r"^[0-9a-f]+-[0-9a-f]+ ", line):
                permissions = line.split()[1]
                kind = {"r-xp": "code", "r--p": "rodata", "rw-p": "data"}.get(permissions) if line.endswith("/" + self.binary.name) else None
            elif kind and line.startswith("Rss:"):
                parts[kind] += int(line.split()[1])
        result = {
            "rss": int(status["VmRSS"]) / 1024, "pss": int(rollup["Pss"]) / 1024, "anon": int(status["RssAnon"]) / 1024,
            "file": (int(status["RssFile"]) + int(status["RssShmem"])) / 1024, "swap": int(status["VmSwap"]) / 1024, "huge": int(rollup["AnonHugePages"]) / 1024,
            "peak": int(status["VmHWM"]) / 1024,
        }
        result |= {"file_" + name: size / 1024 for name, size in parts.items()}
        if self.probe:
            self.probe_file.unlink(missing_ok=True)
            self.process.send_signal(signal.SIGUSR1)
            deadline = time.monotonic() + 10
            while not self.probe_file.exists():
                if time.monotonic() > deadline:
                    raise RuntimeError("memory probe did not answer")
                time.sleep(0.02)
            for key, value in json.loads(self.probe_file.read_text()).items():
                result["go_" + key.removeprefix("go_")] = value if key in ("gc_count", "goroutines") else value / MIB
        return result

    def metrics(self) -> dict[str, float]:
        with urllib.request.urlopen(self.base + "/metrics", timeout=5) as response:
            text = response.read().decode()
        return {name: float(value) for name, value in re.findall(r"^(supermetry_\S+) (\S+)$", text, re.MULTILINE)}

    def stop(self) -> None:
        if self.process.poll() is None:
            self.process.send_signal(signal.SIGTERM)
            try:
                self.process.wait(timeout=30)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait(timeout=5)
        self.log.close()


class Owner:
    """The first account, using the dashboard's own HTTP API."""

    def __init__(self, server: Server) -> None:
        self.base = server.base
        reset = run([str(server.binary), "user", "create", "--email", EMAIL, "--org", "Idle"], cwd=server.directory,
                    env={k: v for k, v in server.env.items() if "MEMPROBE" not in k}).strip()
        token = urllib.parse.unquote(urllib.parse.urlsplit(reset.splitlines()[-1]).path.rpartition("/reset/")[2])
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar))
        self.call("/api/private/auth/password-reset/confirm", {"token": token, "password": PASSWORD})
        self.call("/api/private/auth/login", {"email": EMAIL, "password": PASSWORD, "device_label": "idle benchmark"})
        member = self.call("/api/private/orgs")["data"][0]
        self.org = str(member.get("org_id", member.get("OrgID")))
        site = self.call("/api/private/sites", {"name": "Idle", "hosts": ["site1.test"], "timezone": "UTC", "retention_days": 30, "revenue_currency": "USD"})
        self.public_id = str(site.get("public_id", site.get("PublicID")))
        self.site = str(site.get("id", site.get("ID")))

    def call(self, path: str, body: dict[str, Any] | None = None) -> Any:
        request = urllib.request.Request(self.base + path, data=None if body is None else json.dumps(body).encode(), method="GET" if body is None else "POST")
        if body is not None:
            request.add_header("Content-Type", "application/json")
            request.add_header("Origin", self.base)
            request.add_header("X-CSRF-Token", next((c.value or "" for c in self.jar if c.name == "supermetry_csrf"), ""))
        if hasattr(self, "org"):
            request.add_header("X-Supermetry-Org", self.org)
        with self.opener.open(request, timeout=15) as response:
            raw = response.read()
        return json.loads(raw) if raw else None

    def app_keys(self, count: int) -> list[str]:
        """App projects with one key each, because a key has a limit per minute."""
        keys = []
        for number in range(count):
            site = self.call("/api/private/sites", {"name": f"App {number}", "kind": "app", "timezone": "UTC"})
            site_id = site.get("id", site.get("ID"))
            key = self.call(f"/api/private/sites/{site_id}/app/dsn-keys", {"label": "idle"})
            keys.append(f"{site_id} {key['public_key']}")
        return keys

    def open_dashboard(self) -> None:
        with urllib.request.urlopen(self.base + "/app", timeout=10) as response:
            page = response.read().decode()
        for asset in re.findall(r'(?:src|href)="(/[^"]+\.(?:js|css))"', page):
            with urllib.request.urlopen(self.base + asset, timeout=10) as response:
                response.read()


def burst(directory: pathlib.Path, traffic: pathlib.Path, server: Server, public_id: str, events: int, rate: int) -> dict[str, float]:
    sites = directory / "sites.json"
    sites.write_text(json.dumps([{"site": 1, "host": "site1.test", "id": public_id}]))
    report = directory / "load.json"
    cpu = server.cpu_seconds()
    with traffic.open() as feed:
        subprocess.run(
            [str(directory / "loadtest"), "-product", "supermetry", "-url", server.base, "-sites", str(sites), "-rate", str(rate),
             "-duration", f"{events / rate + 5:.0f}s", "-concurrency", "32", "-out", str(report)],
            stdin=feed, check=True, stderr=subprocess.DEVNULL, timeout=300,
        )
    deadline = time.monotonic() + 60
    while (metrics := server.metrics()).get("supermetry_writer_queue_depth", 0) > 0:
        if time.monotonic() > deadline:
            raise RuntimeError("writer queue did not drain within 60 seconds")
        time.sleep(0.2)
    loaded = json.loads(report.read_text())
    accepted = metrics.get("supermetry_ingest_accepted_total", 0)
    if accepted < events * 0.7:  # a busy machine skips some; the count is in the report
        raise RuntimeError(f"only {accepted:.0f} of {events} events were accepted: {loaded.get('error_sample', loaded['codes'])}")
    return {"accepted": accepted, "p99_ms": loaded["latency_service"]["p99_ms"], "cpu_us_per_event": (server.cpu_seconds() - cpu) / accepted * 1e6}


def app_burst(directory: pathlib.Path, server: Server, keys: list[str], events: int, rate: int) -> dict[str, float]:
    """Errors and transactions of several SDKs, recorded as their envelopes."""
    listed = directory / "keys.txt"
    listed.write_text("\n".join(keys) + "\n")
    cpu = server.cpu_seconds()
    report = run([str(directory / "envelope"), "-base", server.base, "-keys", str(listed), "-rate", str(rate), "-workers", "16", "-minutes", str(events / rate / 60)])
    found = re.search(r"requests=(\d+) .* ok=(\d+) 429=(\d+) 503=(\d+)", report)
    latency = re.search(r"p99=([0-9.]+)(ms|s|µs)", report)
    if not found or int(found[2]) < int(found[1]) * 0.9:
        raise RuntimeError("the server did not accept the App Monitoring load: " + report[-400:])
    result = {"requests": float(found[1]), "accepted": float(found[2]), "refused": float(found[3]) + float(found[4]), "cpu_us_per_request": (server.cpu_seconds() - cpu) / int(found[2]) * 1e6}
    if latency:
        result["p99_ms"] = float(latency[1]) * {"s": 1000, "ms": 1, "µs": 0.001}[latency[2]]
    return result


def settle(server: Server, seconds: float, label: str, trace: bool) -> dict[str, float]:
    deadline = time.monotonic() + seconds
    while (left := deadline - time.monotonic()) > 0:
        time.sleep(min(5, left))
        if trace:
            now = server.memory()
            print(f"  {label} t={seconds - max(0, deadline - time.monotonic()):.0f}s " + " ".join(f"{k}={v:.1f}" for k, v in now.items()), file=sys.stderr)
    return server.memory()


def measure(args: argparse.Namespace, directory: pathlib.Path, traffic: pathlib.Path, database: Database) -> dict[str, dict[str, float]]:
    binary = directory / ("supermetry-probe" if args.probe or args.profile else "supermetry")
    secret = base64.b64encode(os.urandom(32)).decode()
    extra = dict(item.split("=", 1) for item in args.env)
    profile = {}
    for name in STATES:
        profile[name] = args.profile / name if args.profile else None
        if args.profile:
            profile[name].mkdir(parents=True, exist_ok=True)
    def settled(server: Server, seconds: float, name: str) -> dict[str, float]:
        memory = settle(server, seconds, name, args.trace)
        written = server.probe_file.parent
        if args.profile and written != profile[name]:
            for kind in ("heap", "goroutine"):
                shutil.copy(written / f"{kind}.pprof", profile[name])
        return memory

    result: dict[str, dict[str, float]] = {}
    database.recreate()
    with tempfile.TemporaryDirectory(prefix="run-", dir=directory) as work:
        rundir = pathlib.Path(work)
        server = Server(binary, database.url, rundir, secret, profile["fresh"], extra)
        try:
            result["fresh"] = settled(server, args.fresh_settle, "fresh") | {"first_start_ms": server.ready_ms}
        finally:
            server.stop()
        # The same installation started again: the usual start, without migrations.
        server = Server(binary, database.url, rundir, secret, profile["traffic"], extra)
        try:
            restart_ms = server.ready_ms
            owner = Owner(server)
            load = burst(directory, traffic, server, owner.public_id, args.events, args.rate)
            owner.open_dashboard()
            result["traffic"] = settled(server, args.traffic_settle, "traffic") | load | {"restart_ms": restart_ms}
            if args.app_events:
                load = app_burst(directory, server, owner.app_keys(APP_PROJECTS), args.app_events, args.app_rate)
                result["app"] = settled(server, args.traffic_settle, "app") | load
            if args.later:
                result["later"] = settled(server, args.later, "later")
        finally:
            server.stop()
    return result


def summarize(runs: list[dict[str, dict[str, float]]]) -> str:
    lines = []
    for state, title in STATES.items():
        if state not in runs[0]:
            continue
        lines += [f"{title} ({len(runs)} runs; sizes in MiB)", f"  {'':<18}{'median':>9}{'min':>9}{'max':>9}"]
        for key in runs[0][state]:
            values = [item[state][key] for item in runs]
            lines.append(f"  {key:<18}{statistics.median(values):>9.1f}{min(values):>9.1f}{max(values):>9.1f}")
    return "\n".join(lines)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--runs", type=int, default=5)
    parser.add_argument("--events", type=int, default=30_000, help="burst size")
    parser.add_argument("--rate", type=int, default=800, help="burst events per second; must stay below what the machine can take")
    parser.add_argument("--fresh-settle", type=float, default=30)
    parser.add_argument("--traffic-settle", type=float, default=150)
    parser.add_argument("--app-events", type=int, default=3000, help="size of the App Monitoring burst after the web traffic; 0 leaves it out")
    parser.add_argument("--app-rate", type=int, default=150, help="App Monitoring events per second")
    parser.add_argument("--later", type=float, default=0, help="measure once more after this many further idle seconds")
    parser.add_argument("--probe", action="store_true", help="use the binary with the memory probe and add the Go runtime's numbers")
    parser.add_argument("--profile", type=pathlib.Path, help="also write heap and goroutine profiles to this directory (implies --probe; profiling adds memory)")
    parser.add_argument("--trace", action="store_true", help="print a sample every 5 seconds")
    parser.add_argument("--env", action="append", default=[], metavar="NAME=VALUE", help="extra server setting, for experiments")
    parser.add_argument("--bin", type=pathlib.Path, help="reuse or keep the built binaries here")
    parser.add_argument("--json", type=pathlib.Path, help="write every run's numbers here")
    parser.add_argument("--limit", type=float, help="fail when the median RSS of either state is above this many MiB")
    args = parser.parse_args()
    if args.profile:
        args.profile = args.profile.resolve()
    database = Database(os.environ.get("SUPERMETRY_TEST_DSN") or DEFAULT_DSN)
    # Under bin/ (ignored by git) rather than /tmp, which is often a memory file system
    # where the binary's own pages behave differently.
    (ROOT / "bin").mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="idle-", dir=ROOT / "bin") as temporary:
        directory = args.bin.resolve() if args.bin else pathlib.Path(temporary)
        directory.mkdir(parents=True, exist_ok=True)
        try:
            if not (directory / "supermetry").exists():
                build(directory)
            traffic = traffic_file(directory, args.events)
            runs = []
            for number in range(1, args.runs + 1):
                runs.append(measure(args, directory, traffic, database))
                print(f"run {number}: RSS in MiB: " + ", ".join(f"{state} {values['rss']:.1f}" for state, values in runs[-1].items()), file=sys.stderr)
        finally:
            database.drop()
    print(summarize(runs))
    if args.json:
        args.json.write_text(json.dumps(runs, indent=1) + "\n")
    if args.limit is not None:
        worst = max(statistics.median(item[state]["rss"] for item in runs) for state in runs[0])
        if worst > args.limit:
            print(f"idle memory {worst:.1f} MiB is above the limit of {args.limit:.1f} MiB", file=sys.stderr)
            return 1
    return 0


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))
    raise SystemExit(main())
