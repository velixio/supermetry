import contextlib
import io
import os
import unittest
from unittest.mock import patch

import verify
from test_verify import Replies


class CLI(Replies):
    release = "sdk-check-cli@latest"

    def __init__(self):
        super().__init__()
        self.tools["search_app_events"]["events"].pop()
        self.monitors[0]["slug"] = "sdk-check-cli"
        self.info = {"version": self.release, "dateReleased": "2026-06-01T00:00:00Z",
                     "commitCount": 2}
        self.commits = [{"id": n * 40, "message": self.release + " " + n + "\n"} for n in ("1", "2")]
        self.file = {"kind": "proguard", "debug_id": "55b2712e-4a0e-c1f4-c176-587110d11744",
                     "cache_state": "ok"}
        self.error["symbolication"] = "ok"
        self.frames = self.error["exceptions"][-1]["frames"] = [
            {"filename": "checkout.ts", "abs_path": "deployed.min.js", "function": name, "lineno": line}
            for name, line in [("checkout", 2), ("validate", 5)]
        ]

    def cli_release(self, version):
        return (self.info, self.commits) if version == self.release else ({}, [])

    def app(self, path):
        if path == "debug-files":
            return {"files": [self.file]}
        return super().app(path)


class Browser(Replies):
    release = "sdk-check-browser@latest"

    def __init__(self):
        super().__init__()
        self.error["exceptions"][-1]["mechanism"] = {"handled": True}
        self.error["tags"]["client"] = "browser"
        self.uncaught = {"value": "probe uncaught", "mechanism": {"handled": False},
                         "frames": [{"function": "crash", "lineno": 8}]}
        self.message = {"level": "error", "release": self.release, "exceptions": [self.uncaught]}
        self.feedback = {"event_id": "a", "release": self.release, "environment": "sdk-check",
                         "message": "probe feedback"}

    def app(self, path):
        if path == "feedback":
            return {"feedback": [self.feedback]}
        if path == "monitors":
            raise AssertionError("browser should not require monitors")
        return super().app(path)


@patch.dict(os.environ, {"FAILED": ""})
class ClientTests(unittest.TestCase):
    @patch.dict(os.environ, {"SENTRY_ORG": "fixture", "SENTRY_AUTH_TOKEN": "upload"})
    def test_release_credentials(self):
        api = verify.API("https://example.test", 7)
        with patch.object(api.opener, "open") as send:
            send.return_value.__enter__.return_value.read.return_value = "{}"
            api.cli_release(CLI.release)
            release, commits = [call.args[0] for call in send.call_args_list]
            self.assertEqual(release.selector, "/api/0/projects/fixture/7/releases/sdk-check-cli%40latest/")
            self.assertEqual(commits.selector, "/api/0/organizations/fixture/releases/sdk-check-cli%40latest/commits/")
            for req in (release, commits):
                self.assertEqual(req.headers["Authorization"], "Bearer upload")
                self.assertNotIn("Cookie", req.headers)

    def test_complete(self):
        for sdk, api in [("browser", Browser()), ("cli", CLI())]:
            with self.subTest(sdk=sdk), contextlib.redirect_stdout(io.StringIO()), \
                    patch("verify.time.sleep", side_effect=AssertionError):
                self.assertEqual(verify.verify(api, "latest", [sdk]), 0)
                api.session = False
                with contextlib.redirect_stderr(io.StringIO()):
                    self.assertEqual(verify.verify(api, "latest", [sdk]), 1)

    def test_cli_missing(self):
        api = CLI()
        api.info["dateReleased"] = None
        api.commits[0]["message"] = "old 2"
        api.file["debug_id"] = "stale"
        api.history[0]["release"] = "old"
        api.error["extra"] = {}
        row = verify.check(api, "cli", "latest", api.monitors)
        for key in ("finalized", "commits", "debug", "cron", "privacy"):
            self.assertFalse(row[key], key)

    def test_cli_wrong_release_and_cache(self):
        api = CLI()
        api.info["version"] = "old"
        api.file["cache_state"] = "pending"
        api.error["release"] = "old"
        row = verify.check(api, "cli", "latest", api.monitors)
        for key in ("release", "finalized", "commits", "debug", "maps"):
            self.assertFalse(row[key], key)

    def test_cli_duplicate_commit(self):
        api = CLI()
        api.commits[1]["id"] = api.commits[0]["id"]
        self.assertFalse(verify.check(api, "cli", "latest", api.monitors)["commits"])

    def test_cli_wrong_frames(self):
        for changes in ({"function": "b"}, {"lineno": 1}, {"filename": "app.js"}, {"abs_path": ""}):
            api = CLI()
            api.frames[1].update(changes)
            self.assertFalse(verify.check(api, "cli", "latest", api.monitors)["maps"], changes)
        api = CLI()
        api.error["symbolication"] = "partial"
        self.assertFalse(verify.check(api, "cli", "latest", api.monitors)["maps"])

    def test_browser_missing(self):
        api = Browser()
        api.uncaught["mechanism"]["handled"] = True
        api.error["exceptions"][-1]["mechanism"].clear()
        api.error["tags"].pop("client")
        api.error["breadcrumbs"].clear()
        api.error["user"] = {"id": "probe-user"}
        api.tools["get_release_health"]["health"]["sessions"] = 0
        api.tools["get_transaction"]["summary"]["count"] = 0
        api.log["release"] = "old"
        row = verify.check(api, "browser", "latest", [])
        for key in "uncaught handled tag crumb privacy session txn span log feedback".split():
            self.assertFalse(row[key], key)

    def test_feedback_must_match_handled_event(self):
        for key in ("event_id", "release", "environment", "message"):
            api = Browser()
            api.feedback[key] = "b"
            self.assertFalse(verify.check(api, "browser", "latest", [])["feedback"], key)
