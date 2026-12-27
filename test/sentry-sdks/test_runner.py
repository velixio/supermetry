import os
from pathlib import Path
import subprocess
import tempfile
import unittest


class RunnerTests(unittest.TestCase):
    def test_parallel_run(self):
        here = Path(__file__).resolve().parent
        with tempfile.TemporaryDirectory(dir=here) as tmp:
            root = Path(tmp)
            for name, script in {
                "docker": """#!/bin/bash
set -eu
[[ $1 == run && $2 == --rm && $3 == --network && $4 == host ]]
[[ $* != *hidden* && -z ${SUPERMETRY_SESSION:-} ]]
sh -n -c "${!#}"
for arg do
  case "$arg" in
    /?*:/source:ro) folder=${arg%:/source:ro} ;;
    SENTRY_RELEASE=*) release=${arg#*=} ;;
    VERSION=*) version=${arg#*=} ;;
  esac
done
sdk=${folder##*/}
[[ $(<"$folder/../env") == SENTRY_DSN=test-dsn ]]
[[ -d $folder && $release == sdk-check-"$sdk"@* && -n $version ]]
touch "$folder/../started-$sdk"
for i in {1..100}; do
  started=("$TMPDIR"/sdk-check.*/started-*)
  if [[ ${#started[@]} == 7 ]]; then
    [[ $sdk != go ]]
    exit
  fi
  sleep 0.03
done
exit 1
""",
                "python3": """#!/bin/bash
if [[ $1 == -c ]]; then echo latest; exit; fi
[[ $1 == verify.py && $4 == latest && $FAILED == go &&
   $SUPERMETRY_TOKEN == hidden && $SUPERMETRY_SESSION == hidden ]] || exit 2
exit 1
""",
            }.items():
                path = root / name
                path.write_text(script)
                path.chmod(0o700)
            env = dict(os.environ, TMPDIR=tmp, PATH=tmp + ":" + os.environ["PATH"],
                       SUPERMETRY_SESSION="hidden")
            result = subprocess.run([here / "run.sh", "test", "test-dsn", "hidden", "1"],
                                    env=env, capture_output=True, text=True, timeout=10)
            self.assertEqual(result.returncode, 1)
            self.assertNotIn("hidden", result.stdout + result.stderr)
            self.assertIn("go failed", result.stderr)
            self.assertFalse(list(root.glob("sdk-check.*")))
