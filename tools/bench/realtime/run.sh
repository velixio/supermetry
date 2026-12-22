#!/usr/bin/env bash
# Live stream load test: 1,000 streams with one site each, spread over 50 sites,
# at 200 events/s, about a minute. It fails when a budget is exceeded or an event
# does not reach every stream, and always stops its server and database. Run it under the heavy lock:
#   flock "${HEAVY_LOCK:-/tmp/supermetry-heavy.lock}" make bench-realtime
# It needs the PostgreSQL server programs (initdb, pg_ctl) and psql, and runs its
# own throwaway cluster on a free port, so it never touches a shared database.
# REALTIME_BENCH_STREAMS, _SITES, _RATE and _MEASURE (30s) change the shape;
# REALTIME_BENCH_TIMEOUT (300 seconds) ends a run that hangs. The server is
# built with -tags realtimebench, which adds a memory report on SIGUSR1.
set -uo pipefail
root="$(cd "$(dirname "$0")/../../.." && pwd)"
. "$root/tools/sentry-fixtures/live/lib.sh"
pg_bin="${PG_BIN:-$(ls -d /usr/lib/postgresql/*/bin 2>/dev/null | sort -V | tail -1)}"
[ -x "$pg_bin/initdb" ] || { echo "initdb not found; set PG_BIN"; exit 2; }
pg_dir="$(mktemp -d "${TMPDIR:-/tmp}/sm-realtime-pg.XXXXXX")"
pg_port="$(python3 -I -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')"
SDK_COMPAT_ADMIN_DB="postgres://supermetry@127.0.0.1:$pg_port/postgres?sslmode=disable"
sm_init
cleanup() { sm_stop; "$pg_bin/pg_ctl" -D "$pg_dir/data" -m immediate stop >/dev/null 2>&1; rm -rf "${work:?}" "${pg_dir:?}"; }
trap cleanup EXIT
"$pg_bin/initdb" -D "$pg_dir/data" -U supermetry -A trust >/dev/null || exit 1
"$pg_bin/pg_ctl" -D "$pg_dir/data" -w -l "$pg_dir/log" -o "-p $pg_port -c listen_addresses=127.0.0.1 -c unix_socket_directories=$pg_dir" start >/dev/null || { tail "$pg_dir/log"; exit 1; }

streams="${REALTIME_BENCH_STREAMS:-1000}"
ulimit -n "$((streams * 4 + 1024))" 2>/dev/null || true
(cd "$root" && go build -tags realtimebench -o "$work/supermetry" ./cmd/supermetry && go build -o "$work/realtime-bench" ./tools/bench/realtime) || exit 1
# One admin session opens every stream, so the per-user limit is raised to the total,
# and the server's limit to twice that, because one organization gets half of it.
sm_start "$work/supermetry" SUPERMETRY_REALTIME_STREAM=true \
  SUPERMETRY_REALTIME_MAX_STREAMS="$((streams * 2))" SUPERMETRY_REALTIME_STREAMS_PER_USER="$streams" \
  SUPERMETRY_TRUSTED_PROXIES=127.0.0.1/32 || exit 1
echo "$(nproc) CPUs; server $(git -C "$root" rev-parse --short HEAD)"
timeout --foreground --kill-after=10 "${REALTIME_BENCH_TIMEOUT:-300}" "$work/realtime-bench" -base "$base" -state "$state" -pid "$srv_pid" -log "$work/server.log" -streams "$streams" \
  -sites "${REALTIME_BENCH_SITES:-50}" -rate "${REALTIME_BENCH_RATE:-200}" -measure "${REALTIME_BENCH_MEASURE:-30s}"
rc=$?
# The bench stops the server itself, unless it crashed or timed out (status over 1).
[ "$rc" -le 1 ] || kill "$srv_pid" 2>/dev/null
for _ in $(seq 150); do kill -0 "$srv_pid" 2>/dev/null || break; sleep 0.2; done
kill -KILL "$srv_pid" 2>/dev/null
wait "$srv_pid"; srv_rc=$?; srv_pid=""
echo "server exit status: $srv_rc"
[ "$srv_rc" -eq 0 ] || [ "$rc" -ne 0 ] || rc=1
echo "server errors in log: $(grep -ciE 'level=error|panic' "$work/server.log")"
grep -iE 'level=error|panic' "$work/server.log" | head -5
exit $rc
