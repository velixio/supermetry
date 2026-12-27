#!/bin/sh
# Run from the repository root on a Linux Docker host with Go, Compose and curl.
set -eu

dir=$(mktemp -d)
project="supermetry-proxy-test-$$"
compose() {
    docker compose -p "$project" -f "$dir/compose.yaml" "$@"
}
cleanup() {
    if [ -f "$dir/compose.yaml" ]; then
        compose down --rmi local
    fi
    rm -rf "$dir"
}
trap cleanup EXIT

CGO_ENABLED=0 go test -c -o "$dir/probe" ./internal/installer
cat > "$dir/Dockerfile" <<'DOCKER'
FROM scratch
COPY probe /probe
ENTRYPOINT ["/probe", "-test.run=^TestDockerPublishedProxy$", "-test.v"]
DOCKER
cat > "$dir/compose.yaml" <<'YAML'
services:
  probe:
    build: .
    environment:
      SUPERMETRY_TEST_DOCKER_PROXY: "1"
    ports:
      - "127.0.0.1::8787"
YAML

check_visitors() {
    id=$(compose ps -aq probe)
    address=$(compose port probe 8787)
    case "$address" in
        127.0.0.1:*) ;;
        *) echo "Expected a loopback port" >&2; exit 1 ;;
    esac
    for visitor in 192.0.2.1 198.51.100.1; do
        curl --noproxy '*' -fsS --max-time 5 --retry 3 --retry-connrefused \
            -A 'same browser' -H "X-Forwarded-For: $visitor" "http://$address/"
    done
    status=$(docker wait "$id")
    compose logs probe | grep -- "--- PASS: TestDockerPublishedProxy"
    test "$status" = 0
}

compose up -d --build
check_visitors
compose start probe
check_visitors
compose up -d --force-recreate
check_visitors
