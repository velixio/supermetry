#!/bin/sh
set -eu

repo_root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
test_root=$(mktemp -d "${TMPDIR:-/tmp}/supermetry-install-test.XXXXXX")
trap 'rm -rf "$test_root"' EXIT HUP INT TERM

stub_dir=$test_root/bin
mkdir -p "$stub_dir"

cat >"$stub_dir/uname" <<'EOF'
#!/bin/sh
case "$1" in
    -s) printf '%s\n' "$TEST_UNAME_S" ;;
    -m) printf '%s\n' "$TEST_UNAME_M" ;;
    *) exit 2 ;;
esac
EOF

cat >"$stub_dir/curl" <<'EOF'
#!/bin/sh
output=
url=
while [ "$#" -gt 0 ]; do
    case "$1" in
        -o|--output)
            output=$2
            shift 2
            ;;
        -w|--write-out)
            shift 2
            ;;
        -*)
            shift
            ;;
        *)
            url=$1
            shift
            ;;
    esac
done
printf '%s\n' "$url" >>"$TEST_DOWNLOAD_LOG"
if [ -n "$output" ]; then
    case "$url" in
        */SHA256SUMS)
            printf '%s  %s\n' dummy "supermetry_1.2.3_linux_${TEST_EXPECTED_ARCH}.tar.gz" >"$output"
            ;;
        *)
            printf 'downloaded\n' >"$output"
            ;;
    esac
else
    printf '%s\n' 'https://github.com/velixio/supermetry/releases/tag/v1.2.3'
fi
EOF

cat >"$stub_dir/sha256sum" <<'EOF'
#!/bin/sh
if [ "${TEST_CHECKSUM_MISMATCH:-0}" -eq 1 ]; then
    printf '%s\n' 'checksum mismatch' >&2
    exit 1
fi
exit 0
EOF

cat >"$stub_dir/tar" <<'EOF'
#!/bin/sh
destination=
while [ "$#" -gt 0 ]; do
    case "$1" in
        -C)
            destination=$2
            shift 2
            ;;
        *)
            shift
            ;;
    esac
done
cat >"$destination/supermetry" <<'SCRIPT'
#!/bin/sh
printf '%s\n' "$*" >"$TEST_RUN_LOG"
exit "${TEST_RUN_STATUS:-0}"
SCRIPT
chmod +x "$destination/supermetry"
EOF

chmod +x "$stub_dir/uname" "$stub_dir/curl" "$stub_dir/sha256sum" "$stub_dir/tar"

fail() {
    printf 'FAIL: %s\n' "$*" >&2
    exit 1
}

run_installer() {
    TEST_UNAME_S=$1 \
    TEST_UNAME_M=$2 \
    TEST_EXPECTED_ARCH=$3 \
    TEST_DOWNLOAD_LOG=$test_root/download.log \
    TEST_RUN_LOG=$test_root/run.log \
    SUPERMETRY_VERSION=1.2.3 \
    SUPERMETRY_RELEASE_URL=https://releases.example.test \
    PATH=$stub_dir:/usr/bin:/bin \
        sh "$repo_root/deploy/install.sh" --yes </dev/null
}

assert_arch() {
    input=$1
    expected=$2
    : >"$test_root/download.log"
    run_installer Linux "$input" "$expected"
    grep -q "/supermetry_1.2.3_linux_${expected}.tar.gz$" "$test_root/download.log" ||
        fail "architecture $input did not map to $expected"
    [ "$(cat "$test_root/run.log")" = "install --yes" ] ||
        fail "downloaded binary did not receive install --yes"
}

assert_arch x86_64 amd64
assert_arch amd64 amd64
assert_arch aarch64 arm64
assert_arch arm64 arm64
assert_arch armv6l armv6
assert_arch armv7l armv7
assert_arch armv8l armv7

: >"$test_root/download.log"
TEST_UNAME_S=Linux \
TEST_UNAME_M=amd64 \
TEST_EXPECTED_ARCH=amd64 \
TEST_DOWNLOAD_LOG=$test_root/download.log \
TEST_RUN_LOG=$test_root/run.log \
SUPERMETRY_VERSION=1.2.3 \
SUPERMETRY_RELEASE_URL=https://releases.example.test \
PATH=$stub_dir:/usr/bin:/bin \
    sh "$repo_root/deploy/install.sh" --dry-run --mode docker --base-url https://analytics.example.test </dev/null
[ "$(cat "$test_root/run.log")" = "install --dry-run --mode docker --base-url https://analytics.example.test" ] ||
    fail "downloaded binary did not receive dry-run arguments"

set +e
unsupported_output=$(run_installer Linux riscv64 unsupported 2>&1)
unsupported_status=$?
set -e
[ "$unsupported_status" -ne 0 ] || fail "unsupported architecture succeeded"
printf '%s' "$unsupported_output" | grep -q 'unsupported architecture: riscv64' ||
    fail "unsupported architecture message was missing"

set +e
checksum_output=$(
    TEST_CHECKSUM_MISMATCH=1 run_installer Linux amd64 amd64 2>&1
)
checksum_status=$?
set -e
[ "$checksum_status" -ne 0 ] || fail "checksum mismatch succeeded"
printf '%s' "$checksum_output" | grep -q 'checksum mismatch' ||
    fail "checksum mismatch was not reported"

set +e
no_tty_output=$(
    TEST_UNAME_S=Linux \
    TEST_UNAME_M=amd64 \
    TEST_DOWNLOAD_LOG=$test_root/download.log \
    TEST_RUN_LOG=$test_root/run.log \
    SUPERMETRY_VERSION=1.2.3 \
    SUPERMETRY_RELEASE_URL=https://releases.example.test \
    PATH=$stub_dir:/usr/bin:/bin \
        setsid sh "$repo_root/deploy/install.sh" </dev/null 2>&1
)
no_tty_status=$?
set -e
[ "$no_tty_status" -eq 1 ] || fail "closed stdin without --yes exited $no_tty_status, want 1"
expected_message='install.sh: no terminal for questions; pass --yes with the settings as flags (see supermetry install --help)'
printf '%s' "$no_tty_output" | grep -Fq "$expected_message" ||
    fail "closed stdin message was missing"

# The download is removed and the installer's exit status is passed on.
for wanted_status in 0 7; do
    download_dir=$test_root/tmp-$wanted_status
    mkdir "$download_dir"
    set +e
    TMPDIR=$download_dir TEST_RUN_STATUS=$wanted_status run_installer Linux amd64 amd64 >/dev/null 2>&1
    run_status=$?
    set -e
    [ "$run_status" -eq "$wanted_status" ] ||
        fail "installer exit status $wanted_status was reported as $run_status"
    [ -z "$(ls -A "$download_dir")" ] ||
        fail "temporary download was left behind: $(ls -A "$download_dir")"
done

# Real downloads from a server that stays silent on the first request for a
# file, with each download tool this machine has.
if ! command -v python3 >/dev/null 2>&1; then
    printf '%s\n' 'install.sh tests passed; python3 is missing, so the download tests did not run'
    exit 0
fi

cat >"$test_root/server.py" <<'EOF'
import hashlib, http.server, io, socket, sys, tarfile, threading, time

script = b'#!/bin/sh\necho installed\n'
data = io.BytesIO()
with tarfile.open(fileobj=data, mode='w:gz') as tar:
    info = tarfile.TarInfo('supermetry')
    info.size, info.mode = len(script), 0o755
    tar.addfile(info, io.BytesIO(script))
archive = data.getvalue()
name = 'supermetry_1.2.3_linux_amd64.tar.gz'
seen, lock = {}, threading.Lock()

class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        with lock:
            seen[self.path] = count = seen.get(self.path, 0) + 1
        _, mode, file = self.path.split('/')
        body = archive
        if file == 'SHA256SUMS':
            digest = hashlib.sha256(archive if mode != 'badsum' else b'other').hexdigest()
            body = f'{digest}  {name}\n'.encode()
        if mode == 'missing' or mode == 'busy' and count == 1:
            self.send_error(404 if mode == 'missing' else 503)
            return
        if mode == 'dead' or mode == 'silent' and count == 1:
            time.sleep(60)
            return
        self.send_response(200)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        if mode == 'halfway' and count == 1:
            self.wfile.write(body[:20])
            self.wfile.flush()
            time.sleep(60)
            return
        self.wfile.write(body)

    def log_message(self, *args):
        pass

    def log_request(self, *args):
        with open(sys.argv[2], 'a') as log:
            print(self.path, file=log)

server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
server.daemon_threads = True
# A full backlog drops new connections, like a network that swallows packets.
full = socket.socket()
full.bind(('127.0.0.1', 0))
full.listen(0)
held = []
for _ in range(4):
    client = socket.socket()
    client.setblocking(False)
    client.connect_ex(full.getsockname())
    held.append(client)
time.sleep(0.2)
with open(sys.argv[1], 'w') as ports:
    print(server.server_port, full.getsockname()[1], file=ports)
server.serve_forever()
EOF
python3 "$test_root/server.py" "$test_root/ports" "$test_root/server.log" &
server_pid=$!
trap 'kill "$server_pid" 2>/dev/null; rm -rf "$test_root"' EXIT HUP INT TERM
waited=0
until [ -s "$test_root/ports" ]; do
    waited=$((waited + 1))
    [ "$waited" -lt 50 ] || fail "the test server did not start"
    sleep 0.1
done
read -r server_port full_port <"$test_root/ports"

# Short waits, so that the test does not take minutes.
sed -e 's/^connect_timeout=10$/connect_timeout=1/' -e 's/^stall_timeout=20$/stall_timeout=1/' \
    "$repo_root/deploy/install.sh" >"$test_root/install.sh"
grep -q '^connect_timeout=1$' "$test_root/install.sh" && grep -q '^stall_timeout=1$' "$test_root/install.sh" ||
    fail "the waits in install.sh were not shortened"

# A PATH with exactly one download tool.
tool_path() {
    tools=$test_root/tools-$1
    mkdir "$tools"
    for command in sh uname mktemp rm awk wc tr sha256sum tar gzip sleep cat chmod; do
        ln -s "$(command -v "$command")" "$tools/$command"
    done
    case "$1" in
        busybox) printf '#!/bin/sh\nexec "%s" wget "$@"\n' "$(command -v busybox)" >"$tools/wget" && chmod +x "$tools/wget" ;;
        *) ln -s "$(command -v "$1")" "$tools/$1" ;;
    esac
}

# network_install TOOL URL sets network_status and network_output.
network_install() {
    set +e
    network_output=$(
        PATH=$test_root/tools-$1 SUPERMETRY_VERSION=1.2.3 SUPERMETRY_RELEASE_URL=$2 \
            "$(command -v timeout)" 45 "$(command -v sh)" "$test_root/install.sh" --yes </dev/null 2>&1
    )
    network_status=$?
    set -e
}

requests() {
    grep -c "^/$1/supermetry" "$test_root/server.log" || :
}

for tool in curl wget busybox; do
    command -v "$tool" >/dev/null 2>&1 || {
        printf '%s\n' "$tool is missing; its download tests did not run"
        continue
    }
    tool_path "$tool"
    base=http://127.0.0.1:$server_port

    for mode in silent halfway busy; do
        # GNU Wget cannot tell "busy" from "missing"; it gives up on both.
        [ "$tool:$mode" != wget:busy ] || continue
        : >"$test_root/server.log"
        network_install "$tool" "$base/$mode"
        [ "$network_status" -eq 0 ] || fail "$tool, $mode: exit $network_status: $network_output"
        case "$network_output" in
            *"trying again (1 of 3)"*installed*) ;;
            *) fail "$tool, $mode: unexpected output: $network_output" ;;
        esac
        # The next tool starts with a silent server again.
        kill "$server_pid" && wait "$server_pid" 2>/dev/null || :
        rm "$test_root/ports"
        python3 "$test_root/server.py" "$test_root/ports" "$test_root/server.log" &
        server_pid=$!
        until [ -s "$test_root/ports" ]; do sleep 0.1; done
        read -r server_port full_port <"$test_root/ports"
        base=http://127.0.0.1:$server_port
    done

    for url in "$base/dead" "http://127.0.0.1:$full_port"; do
        network_install "$tool" "$url"
        [ "$network_status" -eq 1 ] || fail "$tool, $url: exit $network_status: $network_output"
        case "$network_output" in
            *installed*) fail "$tool, $url: installed: $network_output" ;;
            *"trying again (3 of 3)"*"could not download"*) ;;
            *) fail "$tool, $url: unexpected output: $network_output" ;;
        esac
    done

    if [ "$tool" != busybox ]; then
        : >"$test_root/server.log"
        network_install "$tool" "$base/missing"
        [ "$network_status" -eq 1 ] || fail "$tool, missing file: exit $network_status"
        [ "$(requests missing)" -eq 1 ] || fail "$tool asked $(requests missing) times for a missing file"
    fi

    network_install "$tool" "$base/badsum"
    [ "$network_status" -ne 0 ] || fail "$tool: a wrong checksum was accepted"
    case "$network_output" in *installed*) fail "$tool: ran a file with a wrong checksum" ;; esac
done

printf '%s\n' 'install.sh tests passed'
