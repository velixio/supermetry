.PHONY: sdk-compat-electron build build-go fixtures test test-fast test-all test-e2e lint web web-test release release-build test-release run dev dev-embedded test-dev migrate clean distclean kill dev-db-up dev-db-down dev-db-psql soak accuracy-ab accuracy-live api-inventory sdk-compat sdk-compat-sourcemaps sdk-compat-releases envelope-bench bench-otlp-metrics bench bench-full bench-compare bench-otlp-logs sdk-compat-debugfiles bench-log-search bench-realtime

# Build everything: the dashboard UI, then the binary with the UI embedded.
build: web
	mkdir -p bin
	go build -tags embedui -o bin/supermetry ./cmd/supermetry

# Quick Go-only build (no UI; shows the "UI not built" page). For fast iteration.
build-go:
	mkdir -p bin
	go build -o bin/supermetry ./cmd/supermetry

accuracy-ab: build-go
	python3 -m unittest tools.bench.accuracy.ab.test_live_scenarios
	go test ./internal/session ./internal/realtime -run 'Test(ActiveVisitorsSince|RichSnapshotLiveCount)' -count=1
	python3 tools/bench/accuracy/ab/run.py

# The live acceptance and load tests below use a lot of CPU and memory. On a shared
# machine, run one at a time through a lock, as the comments show. The environment
# variable HEAVY_LOCK names another lock file.

# Live Sentry SDK acceptance (Node, browser, Python, Go; only the DSN changes).
# Run under the heavy lock: flock "${HEAVY_LOCK:-/tmp/supermetry-heavy.lock}" make sdk-compat
sdk-compat:
	bash tools/sentry-fixtures/live/run.sh

# Live source map upload acceptance (sentry-cli, @sentry/vite-plugin, TypeScript CLI) and symbolicated top frame.
# Run under the heavy lock: flock "${HEAVY_LOCK:-/tmp/supermetry-heavy.lock}" make sdk-compat-sourcemaps
sdk-compat-sourcemaps:
	bash tools/sentry-fixtures/live/sourcemaps.sh

# Live release/deploy acceptance: sentry-cli 2.x, 3.x and 4.x, project by id and by slug.
# Run under the heavy lock: flock "${HEAVY_LOCK:-/tmp/supermetry-heavy.lock}" make sdk-compat-releases
sdk-compat-releases:
	bash tools/sentry-fixtures/live/releases.sh

# Live debug file upload acceptance (sentry-cli 3.8.4 with the Gradle plugin and Xcode build phase command lines).
# Run under the heavy lock: flock "${HEAVY_LOCK:-/tmp/supermetry-heavy.lock}" make sdk-compat-debugfiles
sdk-compat-debugfiles:
	bash tools/sentry-fixtures/live/debugfiles.sh

# Live Electron native-crash acceptance (real @sentry/electron, DSN only; needs network and xvfb).
# Run under the heavy lock: flock "${HEAVY_LOCK:-/tmp/supermetry-heavy.lock}" make sdk-compat-electron
sdk-compat-electron:
	bash tools/sentry-fixtures/live/electron-native.sh

# Sentry envelope endpoint load test: ENVELOPE_BENCH_MINUTES=5 make envelope-bench
envelope-bench:
	bash tools/bench/envelope/run.sh

# OTLP metrics intake load test (points/s written): ENVELOPE_BENCH_MINUTES=5 make bench-otlp-metrics
bench-otlp-metrics:
	ENVELOPE_BENCH_OTLP_METRICS=1 bash tools/bench/envelope/run.sh

# OTLP logs intake load test (records/s written): ENVELOPE_BENCH_MINUTES=5 make bench-otlp-logs
bench-otlp-logs:
	ENVELOPE_BENCH_OTLP_LOGS=1 bash tools/bench/envelope/run.sh

# Log search p95 on a 7-day, 12M-row dataset in a scratch database (drops and recreates it; needs
# SUPERMETRY_DATABASE_URL pointing at a server where it may create databases). Run through the bench lock:
# make bench-log-search LOG_BENCH_SCALE=0.1 for a quick check.
bench-log-search:
	go run ./tools/bench/logs load -scale $(or $(LOG_BENCH_SCALE),1)
	go run ./tools/bench/logs search

# Live stream load test: 1,000 streams, 50 sites, 200 events/s, about a minute, on its own PostgreSQL.
# Run under the heavy lock: flock "${HEAVY_LOCK:-/tmp/supermetry-heavy.lock}" make bench-realtime
bench-realtime:
	bash tools/bench/realtime/run.sh

accuracy-live:
	@test -n "$(ACCURACY_CREDS)" || { echo "set ACCURACY_CREDS to a credentials file, see tools/bench/accuracy/README.md" >&2; exit 2; }
	python3 tools/bench/accuracy/compare_live.py --live --creds "$(ACCURACY_CREDS)"

fixtures:
	go run ./tools/gen --tier tiny --seed 42 --out test/golden/testdata/tiny.ndjson --sites test/golden/testdata/tiny.sites.json --truth test/golden/testdata/tiny.truth.json

test: fixtures
	$(TEST_ENV) go test -race ./...

api-inventory:
	@set -e; hits=$$(mktemp); trap 'rm -f "$$hits"' EXIT; \
		export SUPERMETRY_ROUTE_HITS="$$hits"; \
		$(TEST_ENV) go test ./... -skip '^TestBackupRestoreIntegration$$'; \
		go run ./tools/apiinv -hits "$$hits" -out docs/api

bench:
	scripts/api-bench.sh quick

bench-full:
	scripts/api-bench.sh full

bench-compare:
	@test -n "$(BENCH_BASELINE)" || { echo "set BENCH_BASELINE to a result.json file" >&2; exit 2; }
	scripts/api-bench.sh compare "$(BENCH_BASELINE)" --tolerance "$(or $(BENCH_TOLERANCE),0.25)"

# Fast feedback excludes the two database-heavy packages and runs unit-focused
# Go tests plus the complete browser-independent web suite.
test-fast:
	$(TEST_ENV) GOMAXPROCS=6 go test -short -p 3 -timeout 25m $$(go list ./... | grep -Ev '/internal/(query|ingest)$$')
	cd web && bun install --frozen-lockfile && bun run test --run --maxWorkers=3

test-e2e: build
	go run ./tools/gen --tier tiny --seed 42 --out test/golden/testdata/tiny.ndjson --sites test/golden/testdata/tiny.sites.json --truth test/golden/testdata/tiny.truth.json
	cd web && bunx playwright test e2e/account-navigation.spec.ts e2e/authorization.spec.ts --reporter=list --workers=1
	cd web && bunx playwright test e2e/not-found.spec.ts e2e/privacy-navigation.spec.ts --reporter=list --workers=1
	cd web && SUPERMETRY_TRACKING_MODE=anonymous SUPERMETRY_REPLAY_ENABLED=false bunx playwright test e2e/privacy.spec.ts e2e/privacy-navigation.spec.ts --reporter=list --workers=1
	cd web && bunx playwright test e2e/a11y-audit.spec.ts e2e/api-docs.spec.ts e2e/dashboard.spec.ts e2e/dashboard-where-when.spec.ts e2e/detail-retention.spec.ts e2e/info-tip.spec.ts e2e/navigation.spec.ts e2e/pixels.spec.ts e2e/privacy.spec.ts e2e/revenue.spec.ts e2e/sessions.spec.ts e2e/settings.spec.ts e2e/vitals.spec.ts --reporter=list --workers=1
	cd web && bunx playwright test e2e/account-sessions.spec.ts e2e/accuracy-live.spec.ts e2e/header-filters.spec.ts e2e/left-storage.spec.ts e2e/narrow-translations.spec.ts e2e/notifications.spec.ts e2e/project-currency.spec.ts e2e/protected-dialogs.spec.ts e2e/realtime-stream.spec.ts e2e/refused-hosts.spec.ts e2e/replay-fit.spec.ts e2e/replay-masking.spec.ts e2e/share.spec.ts --reporter=list --workers=1
	cd web && SUPERMETRY_E2E_SSO=1 bunx playwright test e2e/sso.spec.ts --reporter=list --workers=1
	cd web && SUPERMETRY_E2E_SSO=1 SUPERMETRY_PASSWORD_SIGNIN=false bunx playwright test e2e/sso-only.spec.ts --reporter=list --workers=1
	cd web && bunx playwright test e2e/app-alert-rules.spec.ts e2e/app-feedback.spec.ts e2e/app-issues.spec.ts e2e/app-performance.spec.ts e2e/obs-logs.spec.ts --reporter=list --workers=1

test-all: fixtures
	go vet ./...
	$(TEST_ENV) GOMAXPROCS=6 go test -p 3 -timeout 25m ./...
	cd web && bun install --frozen-lockfile
	cd web && bun run typecheck
	cd web && bun run test --run --maxWorkers=3
	cd web && bun run build
	$(MAKE) test-e2e

lint:
	go vet ./...
	gofmt -l cmd internal web | (! grep .)

web:
	cd web && bun install --frozen-lockfile && bun run build

web-test:
	cd web && bun install --frozen-lockfile && bun run typecheck && bun run test --run

# Tag and push a release (asks for the version, defaulting to the next patch).
# Options: VERSION=0.2.0, BUMP=patch|minor|major, YES=1 (no confirmation), DRY_RUN=1.
release:
	@scripts/tag-release.sh $(if $(VERSION),--version $(VERSION)) $(if $(BUMP),--bump $(BUMP)) $(if $(YES),--yes) $(if $(DRY_RUN),--dry-run)

# Test the release tagging script against throwaway repositories.
test-release:
	@bash scripts/test-tag-release.sh

# Build the release binary locally without tagging anything (what `release` used to do).
release-build: build

# Load .env (if present) into the environment of the recipes below.
ENV := set -a; [ -f .env ] && . ./.env; set +a;

# Development PostgreSQL in Docker on port 5433 (deploy/docker-compose.dev-db.yml).
# When .env does not set SUPERMETRY_DATABASE_URL (or SUPERMETRY_TEST_DSN for tests),
# run/dev/migrate/test start it and use it, so local development needs no settings at all.
DEV_DB := docker compose -f deploy/docker-compose.dev-db.yml
DEV_DB_URL := postgres://supermetry:supermetry@127.0.0.1:5433/supermetry?sslmode=disable
DEV_TEST_DSN := postgres://supermetry:supermetry@127.0.0.1:5433/supermetry_test?sslmode=disable
# Skip `compose up` when the container is already healthy: the compose file's
# relative bind mount resolves per checkout, so `up` from another git worktree
# would recreate the shared container and cut every other run's connections.
DEV_DB_START := { [ "$$(docker inspect -f '{{.State.Health.Status}}' supermetry-dev-postgres 2>/dev/null)" = healthy ] || $(DEV_DB) up -d --wait >/dev/null 2>&1; } || { echo "could not start the dev database (is Docker running?)"; exit 1; };
# Also default the two other required settings for local runs: the base URL, and a
# random secret key generated once into .dev/secret-key (gitignored, kept across runs).
DEV_SECRET := .dev/secret-key
DEV_DEFAULTS := if [ -z "$$SUPERMETRY_BASE_URL" ]; then export SUPERMETRY_BASE_URL=http://localhost:8787; fi; if [ -z "$$SUPERMETRY_SECRET_KEY" ]; then mkdir -p .dev; [ -s $(DEV_SECRET) ] || (umask 077; openssl rand -hex 32 > $(DEV_SECRET)); export SUPERMETRY_SECRET_KEY=$$(cat $(DEV_SECRET)); fi;
DB_ENV := $(ENV) $(DEV_DEFAULTS) if [ -z "$$SUPERMETRY_DATABASE_URL" ]; then $(DEV_DB_START) export SUPERMETRY_DATABASE_URL='$(DEV_DB_URL)'; fi;
TEST_ENV := $(ENV) if [ -z "$$SUPERMETRY_TEST_DSN" ]; then $(DEV_DB_START) export SUPERMETRY_TEST_DSN='$(DEV_TEST_DSN)'; fi;

# Build the full binary (with the embedded UI) and run it with .env.
run: build
	$(DB_ENV) $(CURDIR)/bin/supermetry serve


# Rebuild the dashboard when any source input changes.
web/dist/index.html: $(shell find web/src web/packages web/public -type f 2>/dev/null) web/package.json web/index.html web/vite.config.ts
	$(MAKE) web

# make dev: watch mode. Open http://localhost:8787 (the Go server, as in production).
# The Go server is rebuilt and restarted when .go files, go.mod/go.sum or the assets
# embedded from cmd/ and internal/ change; a compile error keeps the old server running.
# The UI comes from the Vite dev server (hot reload) on :5173, which the Go server
# reverse-proxies (SUPERMETRY_DEV_UI_URL), so the browser only uses :8787 and login,
# CSRF and cookies behave as usual. The server listens on 127.0.0.1 only (unless
# SUPERMETRY_LISTEN is set), since it forwards to the Vite dev server. Ctrl+C stops both.
dev:
	$(ENV) if [ -z "$$SUPERMETRY_DEV_UI_URL" ]; then export SUPERMETRY_DEV_UI_URL=http://localhost:5173; fi; \
		if [ -z "$$SUPERMETRY_LISTEN" ]; then export SUPERMETRY_LISTEN=127.0.0.1:8787; fi; \
		$(DB_ENV) exec sh $(CURDIR)/scripts/dev.sh

# Smoke test of the make dev supervisor (fake build, server and Vite; no database needed).
test-dev:
	sh scripts/test-dev-sh.sh

# One-shot embedded build served by Go on :8787 (the old make dev). No watching.
dev-embedded: web/dist/index.html
	mkdir -p bin
	go build -tags embedui -o bin/supermetry ./cmd/supermetry
	$(DB_ENV) $(CURDIR)/bin/supermetry serve

migrate: build-go
	$(DB_ENV) $(CURDIR)/bin/supermetry migrate

# Stop the supermetry server started by make run/dev from this checkout (anchored, so it never matches itself or worktree servers).
# Also stops the make dev supervisor and its Vite dev server from this checkout.
kill:
	-pkill -f '^sh $(CURDIR)/scripts/dev.sh' && echo "stopped dev watcher" || true
	-pkill -f '^[^ ]*(node|bun) .*$(CURDIR)/web/node_modules/\.bin/vite' && echo "stopped vite" || true
	-pkill -f '^$(CURDIR)/bin/supermetry serve' && echo "stopped supermetry" || echo "no supermetry running"

# The dev database also starts on its own with run/dev/migrate/test; these are for manual use.
dev-db-up:
	$(DEV_DB) up -d --wait

# Stop it; the data stays in the supermetry-dev-pg volume.
dev-db-down:
	$(DEV_DB) down

dev-db-psql:
	$(DEV_DB) exec postgres psql -U supermetry -d supermetry

soak:
	python3 tools/bench/soak/soak.py $(SOAK_ARGS)

# Remove build and test artifacts (keeps node_modules and .env).
clean:
	rm -rf bin web/dist web/test-results web/playwright-report web/e2e/screenshots coverage.out

# Also remove installed web dependencies.
distclean: clean
	rm -rf web/node_modules
