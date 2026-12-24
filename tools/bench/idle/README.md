# Idle memory

Measures how much memory Supermetry holds when nobody is using it.

```sh
make web   # once: the release binary embeds the dashboard
python3 tools/bench/idle/idle.py            # 5 runs of the release build
python3 tools/bench/idle/idle.py --probe    # adds the Go runtime's numbers
python3 tools/bench/idle/idle.py --runs 1 --profile /tmp/idle                             # heap and goroutine profiles
python3 tools/bench/idle/idle.py --limit 50                                               # exit 1 above 50 MiB
```

The script needs `psql` and a PostgreSQL role that may create databases. It takes
the server from `SUPERMETRY_TEST_DSN`, creates its own `idle_memory_<pid>` database
there and drops it at the end. Settings are the defaults, except the number of
projects in an organization; no `.env` is read.

## What it measures

- **fresh**: an empty database, first start, no requests.
- **traffic**: the same installation started again, one owner signs in, 30,000
  events arrive in about 40 seconds (1 in 100 from a crawler), the dashboard page
  is opened once, and then nothing happens.
- **app**: the same server after 3,000 more App Monitoring events for 40 projects,
  sent as recorded SDK envelopes (`--app-events 0` leaves this out). Only errors and
  transactions count as events. Envelopes with other items, such as session updates,
  come on top, so the server gets about 3,820 requests.
- **later**: with `--later 45`, once more after 45 further idle seconds. Garbage of
  the background jobs shows here.

The target refers to **RSS, in all states**. RSS is what `ps`, `top` and hosting
panels show and it includes the pages of the program file that are in memory. PSS,
anonymous memory and the Go heap are smaller and are printed to explain the RSS, not
to replace it. `file` is the program file: mostly code and the tables of the Go runtime,
26 to 32 MiB. The rest is `anon`. Check `swap` as well: RSS is only comparable when it is 0.

A run takes about seven minutes, mostly waiting. The server returns unused memory
once it has been quiet for a few seconds. A version without that depends on Go, which
collects garbage on an idle server every two minutes and returns memory after that.
The wait is long enough to compare both; for a quick check use
`--runs 1 --traffic-settle 30`.

`cpu_us_per_event` and `p99_ms` come from the burst and show whether a memory change
costs CPU. They depend on what else the machine is doing: compare builds in turns.

`--probe` uses a second binary, built with the `memprobe` tag, that writes the Go
runtime's accounting on SIGUSR1. Release builds do not contain it.
