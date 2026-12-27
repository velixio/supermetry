#!/usr/bin/env bash
# Live release acceptance: run the real `sentry-cli releases ...`, `deploys ...` and
# `sourcemaps ...` commands of the current 2.x, 3.x and 4.x (npm @sentry/cli, locked in
# live/releases) against a fresh Supermetry, with the project given as id and as slug,
# inside a throwaway git repo with three commits, and check each step. Run under the
# heavy lock:
#   flock "${HEAVY_LOCK:-/tmp/supermetry-heavy.lock}" make sdk-compat-releases
# The CLI sees only SENTRY_URL, SENTRY_AUTH_TOKEN and the project. Nothing is recorded
# or committed. Only local git commits (set-commits --auto/--local) are supported.
set -uo pipefail
root="$(cd "$(dirname "$0")/../../.." && pwd)"
here="$root/tools/sentry-fixtures/live"
app="$here/releases"
. "$here/lib.sh"
sm_init
fail=0; pass=0
results=()
cleanup() { sm_stop; rm -rf "$app/node_modules" "${work:?}"; }
trap cleanup EXIT

record() { # name status detail
  results+=("$(printf '%-6s %-52s %s' "$2" "$label $1" "$3")")
  case "$2" in PASS) pass=$((pass+1));; *) fail=$((fail+1));; esac
}
clean_env() { env -i HOME="$home" PATH=/usr/bin:/bin:"$(dirname "$(command -v node)")" "${sentry_quiet[@]}" "$@"; }
cli_try() { # cmd...: run the CLI in $repo, set last_out and rc
  last_out="$(cd "$repo" && clean_env SENTRY_URL="$base" SENTRY_AUTH_TOKEN="$token" SENTRY_PROJECT="$project" SENTRY_LOG_LEVEL="${REL_LOG_LEVEL:-warn}" ${org_env:+"$org_env"} "$cli" "$@" 2>&1)"; rc=$?
}
cli_run() { # name expected-substring cmd...: record exit status and output match
  local name="$1" want="$2"; shift 2
  cli_try "$@"
  if [ $rc -ne 0 ]; then record "$name" FAIL "exit $rc: $(echo "$last_out" | grep -vi 'attach the full debug\|add --log-level' | tail -3 | tr '\n' ' ')"; return 1; fi
  if [ -n "$want" ] && ! grep -qi -- "$want" <<<"$last_out"; then record "$name" FAIL "output lacks '$want': $(echo "$last_out" | tail -2 | tr '\n' ' ')"; return 1; fi
  record "$name" PASS "exit 0${want:+, output has '$want'}"
}
api_field() { # path field -> "<http status> <field>"
  local code
  code="$(curl -sS -o "$work/api.out" -w '%{http_code}' -H "Authorization: Bearer $token" "$base$1")"
  echo "$code $(python3 -I -c 'import json,sys;print(json.load(open(sys.argv[1])).get(sys.argv[2]))' "$work/api.out" "$2" 2>/dev/null)"
}
expect() { # name want got
  if [ "$2" = "$3" ]; then record "$1" PASS "$3"; else record "$1" FAIL "got '$3', want '$2'"; fi
}

df -h / | tail -1; free -h | sed -n 2p
echo "== deps"
(cd "$app" && bun install --frozen-lockfile >/dev/null) || { echo "cannot install @sentry/cli (no network or registry access)"; exit 1; }
(cd "$root" && go build -o "$work/supermetry" ./cmd/supermetry) || exit 1

echo "== server"
sm_start "$work/supermetry" SUPERMETRY_SENTRY_IP_PER_MIN=100000 SUPERMETRY_SENTRY_API_IP_PER_MIN=100000 SUPERMETRY_SENTRY_API_TOKEN_PER_MIN=100000 || exit 1

new_repo() { # throwaway git repo with three commits and a built script with its map
  repo="$work/repo-$1"; mkdir -p "$repo/dist"
  git -C "$repo" init -q
  git -C "$repo" config user.name "Release Fixture"
  git -C "$repo" config user.email "fixture@example.com"
  git -C "$repo" remote add origin https://example.invalid/acme/app.git
  for n in 1 2 3; do
    echo "line $n" >> "$repo/file$n.txt"; git -C "$repo" add . && git -C "$repo" commit -q -m "commit $n"
  done
  printf 'throw new Error("x");\n//# sourceMappingURL=app.js.map\n' > "$repo/dist/app.js"
  echo '{"version":3,"sources":["app.ts"],"names":[],"mappings":"AAAA","sourcesContent":["throw new Error(\"x\")"]}' > "$repo/dist/app.js.map"
}

lifecycle() { # major id|slug: every release command on a project of its own
  local major="$1" by="$2" out site key org slug rel yes=() bundles
  label="$major.x $by"
  cli="$app/node_modules/sentry-cli-$major/bin/sentry-cli"
  [ "$major" -ge 4 ] && cli="$app/node_modules/sentry-cli-$major/dist/bin.cjs"
  out="$(python3 -I "$here/check.py" uploadtoken "$base" "$state" "releases-$major-$by")" || { record setup FAIL "$out"; return; }
  read -r site key token <<<"$out"
  org="$(python3 -I -c 'import sys,base64,json;t=sys.argv[1].split("_")[1];print(json.loads(base64.b64decode(t))["org"])' "$token")"
  slug="$(psql "$db_url" -qAtc "select slug from sites where id=$site")"
  project="$site"; [ "$by" = slug ] && project="$slug"
  new_repo "$major-$by"
  rel="app@1.$major.0-$by"
  local relpath="/api/0/organizations/$org/releases/$rel/"

  if [ "$major" = 2 ] && [ "$by" = id ]; then
    local mapping="$root/internal/sentryingest/testdata/android/mapping.txt"
    local upload=(upload-proguard --uuid 6a1b8c0e-3d5f-3e2a-9b47-0c1d2e3f4a5b)
    local app_version=(--app-id com.example.fixture --version 1.0)
    cli_run "ProGuard" "" "${upload[@]}" "$mapping"
    cli_run "ProGuard with app version" "" "${upload[@]}" "${app_version[@]}" "$mapping"
    cli_run "ProGuard with version code" "" "${upload[@]}" "${app_version[@]}" --version-code 1 "$mapping"
  fi

  cli_run "releases new" "" releases new "$rel"
  cli_run "releases set-commits --auto" "local git" releases set-commits "$rel" --auto
  expect "commitCount via API" "200 3" "$(api_field "$relpath" commitCount)"
  cli_run "releases info" "$rel" releases info "$rel"
  cli_run "releases finalize" "" releases finalize "$rel"
  if [[ "$(api_field "$relpath" dateReleased)" == "200 20"* ]]; then record "dateReleased via API" PASS "set"; else record "dateReleased via API" FAIL "not set"; fi
  cli_run "deploys new" "" deploys new -r "$rel" -e production -n "live acceptance"
  cli_run "deploys list" "production" deploys list -r "$rel"
  cli_run "releases list" "$rel" releases list
  cli_run "sourcemaps inject" "" sourcemaps inject dist
  cli_run "sourcemaps upload" "" sourcemaps upload --release "$rel" dist
  for _ in $(seq 1 20); do
    bundles="$(psql "$db_url" -qAtc "select count(*) from app_artifact_bundles where state='ok' and release='$rel' and site_ids='{$site}'")"
    [ "$bundles" = 1 ] && break; sleep 0.5
  done
  expect "source maps stored for the project" 1 "$bundles"
  if out="$(python3 -I "$here/check.py" release "$base" "$state" "$site" "$rel" 3 production 2>&1)"; then record "shown on the release page" PASS "$out"; else record "shown on the release page" FAIL "$out"; fi

  # A SENTRY_ORG of the old Sentry account: 2.x and 3.x take the organization from the
  # upload token and warn, 4.x asks for the old one and must be told the right name.
  org_env="SENTRY_ORG=old-sentry-org"
  if [ "$major" -ge 4 ]; then
    cli_try releases finalize "$rel"
    if [ $rc -ne 0 ] && grep -q "belongs to the organization \"$org\"" <<<"$last_out"; then record "leftover SENTRY_ORG is explained" PASS "exit $rc, names $org"; else record "leftover SENTRY_ORG is explained" FAIL "exit $rc: $(tail -3 <<<"$last_out" | tr '\n' ' ')"; fi
  else
    cli_run "leftover SENTRY_ORG is ignored" "$org" releases finalize "$rel"
  fi
  org_env=""

  cli_run "releases archive" "" releases archive "$rel"
  expect "archived via API" "200 archived" "$(api_field "$relpath" status)"
  cli_run "releases restore" "" releases restore "$rel"
  expect "open via API" "200 open" "$(api_field "$relpath" status)"
  [ "$major" -ge 4 ] && yes=(--yes) # 4.x refuses to delete without it when not interactive
  cli_run "releases delete ${yes[*]}" "" releases delete "$rel" "${yes[@]}"
  expect "gone via API" "404 None" "$(api_field "$relpath" version)"
}

same_version() { # major: two projects, each with an upload token of its own, release one version
  local major="$1" out site key org n first="" rel="shared@1.$major.0"
  cli="$app/node_modules/sentry-cli-$major/bin/sentry-cli"
  [ "$major" -ge 4 ] && cli="$app/node_modules/sentry-cli-$major/dist/bin.cjs"
  new_repo "$major-same"
  for n in first second; do
    label="$major.x same version, $n project"
    out="$(python3 -I "$here/check.py" uploadtoken "$base" "$state" "same-$major-$n")" || { record setup FAIL "$out"; return; }
    read -r site key token <<<"$out"
    [ "$n" = first ] && first="$site $token"
    project="$site"
    cli_run "releases new" "" releases new "$rel"
    cli_run "releases set-commits --auto" "local git" releases set-commits "$rel" --auto
    cli_run "releases finalize" "" releases finalize "$rel"
    cli_run "deploys new" "" deploys new -r "$rel" -e "$n" -n "live acceptance"
    if out="$(python3 -I "$here/check.py" release "$base" "$state" "$site" "$rel" 3 "$n" 2>&1)"; then record "shown on the release page" PASS "$out"; else record "shown on the release page" FAIL "$out"; fi
    echo "commit" >> "$repo/file-$n.txt"
  done
  # Deleting it in one project leaves the other one alone.
  local yes=(); [ "$major" -ge 4 ] && yes=(--yes)
  cli_run "releases delete" "" releases delete "$rel" "${yes[@]}"
  read -r site token <<<"$first"; project="$site"; label="$major.x same version, first project"
  cli_run "releases info after the other delete" "$rel" releases info "$rel"
}

org_env=""; versions=""
for major in 2 3 4; do
  v="$(node -p "require('$app/node_modules/sentry-cli-$major/package.json').version")"
  versions="$versions $v"
  for by in id slug; do echo "== sentry-cli $v, project $by"; lifecycle "$major" "$by"; done
  echo "== sentry-cli $v, one version in two projects"; same_version "$major"
done

echo "== results (@sentry/cli$versions)"
printf '%s\n' "${results[@]}"
echo "PASS=$pass FAIL=$fail"
[ "$fail" -eq 0 ]
