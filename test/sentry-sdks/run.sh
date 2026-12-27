#!/usr/bin/env bash
set +x
set -euo pipefail

node_version=11.29.0
python_version=3.1.0
go_version=0.50.1
php_version=5.0.0
ruby_version=7.3.0
java_version=8.69.1
dotnet_version=7.1.0
cli_version=4.9.0
browser_version=11.29.0

if (( $# < 4 )) || [[ ! $4 =~ ^[1-9][0-9]*$ || -z $2 || -z $3 ]]; then
  echo "usage: run.sh <base URL> <DSN> <API token> <site id> [sdk ...]" >&2
  exit 2
fi
base=$1 dsn=$2 token=$3 site=$4 session=${SUPERMETRY_SESSION:-}
upload=${SENTRY_AUTH_TOKEN:-}
unset SUPERMETRY_SESSION SUPERMETRY_TOKEN SENTRY_AUTH_TOKEN
shift 4
if (( !$# )); then
  set -- node python go php ruby java dotnet cli browser
fi
seen=" "
for sdk in "$@"; do
  case "$sdk" in
    node|python|go|php|ruby|java|dotnet|cli|browser) ;;
    *) echo "unknown SDK" >&2; exit 2 ;;
  esac
  if [[ $seen == *" $sdk "* ]]; then
    echo "duplicate SDK" >&2
    exit 2
  fi
  seen+="$sdk "
done

cd "$(dirname "$0")"
run=$(python3 -c 'import secrets,string; print("".join(secrets.choice(string.ascii_lowercase) for _ in range(14)))')
work=$(mktemp -d "${TMPDIR:-/tmp}/sdk-check.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
if [[ $seen == *" cli "* && ( -z $upload || -z ${SENTRY_ORG:-} ) ]]; then
  echo "cli needs SENTRY_AUTH_TOKEN and SENTRY_ORG" >&2
  exit 2
fi
if [[ $seen =~ " "(node|python|go|php|ruby|java|dotnet)" " ]]; then
  (umask 077; echo "SENTRY_DSN=$dsn" >"$work/env")
fi
echo "Run $run"

send() {
  local sdk=$1 image source command version
  local -a extra=(--env-file "$work/env")
  mkdir "$work/$sdk"
  # VERSION is expanded by the shell inside each container.
  # shellcheck disable=SC2016
  case "$sdk" in
    browser)
      [[ -x ${CHROMIUM:-/usr/bin/chromium} ]] || { echo "Chromium executable missing"; return 1; }
      cp testdata/browser.js "$work/browser/"
      (cd "$work/browser" && echo '{}' >package.json &&
        bun add --ignore-scripts "@sentry/browser@$browser_version") >/dev/null 2>&1 ||
        { echo "browser SDK install failed"; return 1; }
      (cd "$work/browser" && bun build browser.js --format=iife --outfile bundle.js) >/dev/null 2>&1 ||
        { echo "browser SDK bundle failed"; return 1; }
      SENTRY_DSN=$dsn SENTRY_RELEASE="sdk-check-browser@$run" SENTRY_ENVIRONMENT=sdk-check \
        node testdata/browser.mjs "$work/browser/bundle.js"
      return ;;
    cli)
      (umask 077; printf '%s\n' "SENTRY_DSN=$dsn" "SENTRY_AUTH_TOKEN=$upload" "SENTRY_URL=$base" \
        "SENTRY_PROJECT=$site" "SENTRY_ORG=$SENTRY_ORG" >"$work/cli-env")
      extra=(--env-file "$work/cli-env")
      version=$cli_version image=node:24 source=cli.mjs
      command='node cli.mjs' ;;
    node)
      version=$node_version image=node:24 source=app.mjs
      command='npm install --no-audit --no-fund "@sentry/node@$VERSION" && node --import @sentry/node/import app.mjs' ;;
    python)
      version=$python_version image=python:3.13 source=app.py
      command='pip install "sentry-sdk==$VERSION" && python app.py' ;;
    go)
      version=$go_version image=golang:1.27 source=main.go
      command='go mod init sdkcheck && go get "github.com/getsentry/sentry-go@v$VERSION" && go run .' ;;
    php)
      version=$php_version image=composer:2 source=app.php
      command='composer require --no-interaction --no-plugins --no-scripts "sentry/sentry:$VERSION" && php app.php' ;;
    ruby)
      version=$ruby_version image=ruby:3.4 source=app.rb
      command='gem install sentry-ruby -v "$VERSION" --no-document && ruby app.rb' ;;
    java)
      version=$java_version image=maven:3-eclipse-temurin-21 source=Check.java
      command='mvn dependency:copy -Dartifact=io.sentry:sentry:$VERSION -DoutputDirectory=. &&
               javac -g -cp "*" Check.java && java -cp ".:*" Check' ;;
    dotnet)
      version=$dotnet_version image=mcr.microsoft.com/dotnet/sdk:10.0 source=Program.cs
      command='dotnet new console --force && cp /source/Program.cs . &&
               dotnet add package Sentry --version "$VERSION" && dotnet run' ;;
  esac
  cp "testdata/$source" "$work/$sdk/"
  docker run --rm --network host --log-driver none --entrypoint sh \
    -v "$work/$sdk:/source:ro" -w /work "${extra[@]}" -e "VERSION=$version" \
    -e "SENTRY_RELEASE=sdk-check-$sdk@$run" -e SENTRY_ENVIRONMENT=sdk-check \
    -e "MONITOR=sdk-check-$sdk" "$image" -ec "cp /source/* . && $command"
}

pids=()
for sdk in "$@"; do
  send "$sdk" >"${SDK_CHECK_LOGS:-$work}/$sdk.log" 2>&1 &
  pids+=("$!")
done
failed=()
i=0
for sdk in "$@"; do
  if ! wait "${pids[i]}"; then
    if [[ $sdk == cli || $sdk == browser ]]; then
      grep -E '^(cli failed to |browser failed to |browser SDK |Chromium executable missing$)' \
        "${SDK_CHECK_LOGS:-$work}/$sdk.log" >&2 || echo "$sdk failed during setup" >&2
    else
      echo "$sdk failed during setup, capture or flush" >&2
    fi
    failed+=("$sdk")
  fi
  i=$((i + 1))
done
SENTRY_AUTH_TOKEN=$upload SUPERMETRY_SESSION=$session SUPERMETRY_TOKEN=$token FAILED="${failed[*]}" \
  python3 verify.py "$base" "$site" "$run" "$@"
