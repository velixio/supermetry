#!/bin/sh
set -eu

die() {
    echo "install.sh: $*" >&2
    exit 1
}

version=${SUPERMETRY_VERSION:-latest}
yes=0
dry_run=0
expect_version=0

for arg in "$@"; do
    if [ "$expect_version" -eq 1 ]; then
        version=$arg
        expect_version=0
        continue
    fi
    case "$arg" in
        --yes)
            yes=1
            ;;
        --dry-run)
            dry_run=1
            ;;
        --version)
            expect_version=1
            ;;
        --version=*)
            version=${arg#--version=}
            ;;
    esac
done
[ "$expect_version" -eq 0 ] || die "--version requires a value"

if [ ! -t 0 ] && ! (: </dev/tty) 2>/dev/null && [ "$yes" -ne 1 ] && [ "$dry_run" -ne 1 ]; then
    die "no terminal for questions; pass --yes with the settings as flags (see supermetry install --help)"
fi

case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) die "unsupported operating system: $(uname -s)" ;;
esac

case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    armv6l) arch=armv6 ;;
    armv7l|armv8l) arch=armv7 ;;
    *) die "unsupported architecture: $(uname -m)" ;;
esac

# Seconds to connect, and seconds a connection may stay silent. A stalled
# connection would otherwise hold the installation for minutes.
connect_timeout=10
stall_timeout=20
attempts=4

if command -v curl >/dev/null 2>&1; then
    fetcher=curl
elif command -v wget >/dev/null 2>&1; then
    fetcher=wget
    case "$(wget --version 2>/dev/null || :)" in
        # Its own 20 attempts would be silent. BusyBox makes one anyway.
        "GNU Wget"*) fetcher=gnu-wget ;;
    esac
else
    die "curl or wget is required"
fi

run_curl() {
    curl -sSL --connect-timeout "$connect_timeout" --speed-limit 1 --speed-time "$stall_timeout" "$@"
}

# BusyBox has one timeout for connecting and for silence.
run_wget() {
    if [ "$fetcher" = gnu-wget ]; then
        wget --tries=1 -T "$connect_timeout" "$@"
    else
        wget -T "$connect_timeout" "$@"
    fi
}

# Each fetch_ function makes one attempt. It returns 2 when another attempt
# cannot help, for example for a file that does not exist. BusyBox wget does not
# tell why it failed, so with it a missing file is tried again too.
fetch_file() {
    if [ "$fetcher" != curl ]; then
        fetch_status=0
        run_wget -q -O "$2" "$1" || fetch_status=$?
        case "$fetcher:$fetch_status" in
            *:0) return 0 ;;
            gnu-wget:8) return 2 ;; # the server answered with an error
            *) return 1 ;;
        esac
    fi
    http_status=$(run_curl -f -w '%{http_code}' -o "$2" "$1") && return 0
    case "$http_status" in
        408|429) return 1 ;;
        4??) return 2 ;;
    esac
    return 1
}

fetch_latest_url() {
    if [ "$fetcher" = curl ]; then
        latest=$(run_curl -f -I -o /dev/null -w '%{url_effective}' "$1") || return 1
        printf '%s\n' "$latest"
        return
    fi
    headers=$(run_wget -S --spider "$1" 2>&1) || return 1
    printf '%s\n' "$headers" |
        awk 'tolower($1) == "location:" { url=$2 } END { sub(/\r$/, "", url); print url }'
}

retry() {
    attempt=1
    while :; do
        retry_status=0
        "$@" || retry_status=$?
        [ "$retry_status" -ne 0 ] || return 0
        [ "$retry_status" -ne 2 ] && [ "$attempt" -lt "$attempts" ] || return 1
        echo "install.sh: the download did not work; trying again ($attempt of $((attempts - 1)))" >&2
        sleep "$attempt"
        attempt=$((attempt + 1))
    done
}

download() {
    retry fetch_file "$1" "$2" || die "could not download $1"
}

resolve_latest_version() {
    latest_url=https://github.com/velixio/supermetry/releases/latest
    effective_url=$(retry fetch_latest_url "$latest_url") || die "could not reach $latest_url"
    resolved=${effective_url##*/}
    resolved=${resolved#v}
    [ -n "$resolved" ] || die "could not resolve the latest release version"
    printf '%s\n' "$resolved"
}

if [ "$version" = latest ]; then
    version=$(resolve_latest_version)
    release_url=https://github.com/velixio/supermetry/releases/latest/download
else
    version=${version#v}
    release_url=https://github.com/velixio/supermetry/releases/download/v${version}
fi
release_url=${SUPERMETRY_RELEASE_URL:-$release_url}
release_url=${release_url%/}

case "$version" in
    ""|*[!A-Za-z0-9._+-]*) die "invalid release version: $version" ;;
esac

archive=supermetry_${version}_${os}_${arch}.tar.gz
tmp=$(mktemp -d "${TMPDIR:-/tmp}/supermetry-install.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

download "$release_url/$archive" "$tmp/$archive"
download "$release_url/SHA256SUMS" "$tmp/SHA256SUMS"

awk -v file="$archive" '$2 == file || $2 == "*" file { print }' \
    "$tmp/SHA256SUMS" >"$tmp/SHA256SUMS.selected"
[ "$(wc -l <"$tmp/SHA256SUMS.selected" | tr -d ' ')" -eq 1 ] ||
    die "checksum entry for $archive is missing or ambiguous"

if command -v sha256sum >/dev/null 2>&1; then
    (cd "$tmp" && sha256sum -c SHA256SUMS.selected)
elif command -v shasum >/dev/null 2>&1; then
    (cd "$tmp" && shasum -a 256 -c SHA256SUMS.selected)
else
    die "sha256sum or shasum is required"
fi

tar -xzf "$tmp/$archive" -C "$tmp"
[ -x "$tmp/supermetry" ] || die "release archive does not contain an executable supermetry"

# Not exec: this shell has to stay to remove the download when the installer ends.
status=0
if [ ! -t 0 ] && (: </dev/tty) 2>/dev/null; then
    "$tmp/supermetry" install "$@" </dev/tty || status=$?
else
    "$tmp/supermetry" install "$@" || status=$?
fi
exit "$status"
