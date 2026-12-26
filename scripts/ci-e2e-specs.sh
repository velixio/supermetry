#!/usr/bin/env bash
# Fails if a browser test in web/e2e is run by no job of ci.yml or by more than one step, or a step names one that is gone.
# Also fails if not exactly one step runs all tests of internal/replay/static/e2e, or if the e2e job could leave out
# a browser step or pass although one failed.
set -euo pipefail
export LC_ALL=C # sort and comm must agree on the order
cd "$(dirname "${BASH_SOURCE[0]}")/.."

# Not run in CI:
not_in_ci=(
  density-screenshots.spec.ts          # takes pictures for a layout review, if a folder is set for them
  readme-screenshots.spec.ts           # takes the pictures of the README
  perf/dashboard-performance.spec.ts   # measures times, which vary too much on shared machines
)
# Run twice, the second time in anonymous mode:
twice=(
  privacy.spec.ts
  privacy-navigation.spec.ts
)

tests="$(cd web/e2e && find . -name '*.spec.ts' | sed 's#^\./##')"
# ci.yml starts the tracker tests by their configuration.
named="$({
  sed 's/#.*//' .github/workflows/ci.yml | grep -oE 'e2e/[A-Za-z0-9_/-]+\.spec\.ts' | sed 's#^e2e/##'
  if grep -q -- '-c e2e/tracker\.playwright\.config\.ts' .github/workflows/ci.yml; then echo tracker.spec.ts; fi
  printf '%s\n' "${not_in_ci[@]}"
})"
missing="$(comm -23 <(sort -u <<<"$tests") <(sort -u <<<"$named"))"
gone="$(comm -13 <(sort -u <<<"$tests") <(sort -u <<<"$named"))"
if [[ -n "$missing" ]]; then
  printf 'Browser tests that no job runs. Add them to a group in ci.yml, or to the list in %s with the reason:\n%s\n' "$0" "$missing" >&2
fi
if [[ -n "$gone" ]]; then
  printf 'Named in ci.yml or in the list, but not in web/e2e:\n%s\n' "$gone" >&2
fi
# Each of the two may be named once more than the others.
doubled="$(sort <(printf '%s\n' "$named") | uniq -c | while read -r count spec; do
  allowed=1
  for name in "${twice[@]}"; do [[ "$name" != "$spec" ]] || allowed=2; done
  ((count <= allowed)) || echo "$spec ($count times)"
done)"
if [[ -n "$doubled" ]]; then
  printf 'Named more often than needed in ci.yml or in the list:\n%s\n' "$doubled" >&2
fi
# The recorder has packages and a configuration of its own; its step names no file, so it runs every test there is.
recorder="$(sed 's/#.*//' .github/workflows/ci.yml | awk '
  /^ *- (name|uses):/ { here = 0 }
  /^ *working-directory: internal\/replay\/static *$/ { here = 1 }
  here && /^ *(run: )?bunx playwright test( --reporter=[a-z]+)? *$/ { count++ }
  END { print count + 0 }')"
limited="$(sed 's/#.*//' .github/workflows/ci.yml | awk '
  /^ *- (name|uses):/ { here = 0 }
  /^ *working-directory: internal\/replay\/static *$/ { here = 1 }
  here && /playwright test/ && !/^ *(run: )?bunx playwright test( --reporter=[a-z]+)? *$/')"
if [[ -n "$limited" ]]; then
  printf 'The step of the recorder may have no option or file except --reporter, or it could leave out tests:\n%s\n' "$limited" >&2
elif [[ "$recorder" != 1 ]]; then
  echo "One step in ci.yml has to run all tests of internal/replay/static/e2e, not $recorder." >&2
fi
# Each browser step runs in one group of the matrix, nothing in the job lets a failure pass, and ci-ok waits for it.
loose="$(sed 's/#.*//' .github/workflows/ci.yml | awk '
  BEGIN { name = "the job" }
  function check() {
    if (browser) { steps++; step[steps] = name; wants[steps] = group }
    browser = 0; group = ""
  }
  /^  [a-z0-9-]+:/ { check(); job = ($1 == "e2e:"); last = ($1 == "ci-ok:"); needs = 0 }
  last && /^    [a-z]/ { needs = /^    needs:/ }
  needs && /[ [,]e2e([],]| *$)/ { needed = 1 }
  !job { next }
  /^ *exclude:/ { print "the matrix: has exclude:, which can leave out a group" }
  /^        group:/ && !/^        group: \[[a-z]+(, *[a-z]+)*\] *$/ { other = 1; next }
  /^        group: \[/ { gsub(/.*\[|\].*/, ""); gsub(/,/, " "); n = split($0, names, " "); for (i = 1; i <= n; i++) groups[names[i]] }
  /^    if:/ { print name ": has a condition" }
  /continue-on-error/ { print name ": has continue-on-error" }
  /^      - / { check(); name = $0; sub(/^ *- (name: )?/, "", name) }
  /^        if: matrix\.group == \047[a-z]+\047 *$/ { group = $4; gsub(/\047/, "", group) }
  /playwright test/ { browser = 1 }
  END {
    check()
    if (other) print "the matrix: write the groups in one line without quotes, as group: [a, b]"
    else if (!n) print "the job: has no list of groups"
    else for (i = 1; i <= steps; i++) if (!(wants[i] in groups)) print step[i] ": needs one condition, matrix.group == with a group of the matrix"
    if (!needed) print "the job: is missing in the needs of ci-ok"
  }')"
if [[ -n "$loose" ]]; then
  printf 'In the job e2e of ci.yml:\n%s\n' "$loose" >&2
fi
[[ -z "$missing$gone$doubled$loose$limited" && "$recorder" == 1 ]]
echo "ok: $(wc -l <<<"$tests") browser tests, each in a job or on the list, and those of the recorder"
