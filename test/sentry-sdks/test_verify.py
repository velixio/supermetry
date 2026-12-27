import contextlib
import io
import json
import os
import unittest
from unittest.mock import patch
from urllib.error import HTTPError

import verify


class Replies:
    session = True
    release = "sdk-check-python@latest"

    def __init__(self):
        self.error = {
            "level": "error", "release": self.release, "tags": {"probe": "green"},
            "exceptions": [{"value": "probe cause"}, {
                "type": "RuntimeError", "value": "probe failure",
                "frames": [{"function": "report", "lineno": 11}],
            }],
            "breadcrumbs": [{"message": "probe crumb [email]"}],
        }
        self.message = {"level": "info", "release": self.release, "message": "probe message"}
        self.monitors = [{"id": 3, "slug": "sdk-check-python", "status": "ok", "environment": "sdk-check"}]
        self.history = [{"release": self.release, "status": "ok"}]
        self.log = {"release": self.release, "environment": "sdk-check", "body": "probe log"}
        self.tools = {
            "list_app_issues": {"issues": [{"id": 1, "title": "RuntimeError: probe failure"},
                                           {"id": 2, "title": "probe message"}]},
            "search_app_events": {"events": [
                {"release": self.release, "issue_id": 1, "event_id": "a"},
                {"release": self.release, "issue_id": 2, "event_id": "b"},
            ]},
            "get_release_health": {"health": {"release": self.release, "sessions": 1,
                                               "health_source": "sessions"}},
            "get_transaction": {"name": "probe transaction", "summary": {"count": 1},
                                "span_groups": [{"op": "probe.child", "count": 1}]},
        }

    def tool(self, tool_name, **args):
        if args["release"] != self.release or args["environment"] != "sdk-check":
            return {}
        return self.tools[tool_name]

    def app(self, path):
        return {"monitors": {"monitors": self.monitors}, "monitors/3/checkins": {"checkins": self.history},
                "events/a": {"body": self.error}, "events/b": {"body": self.message}}[path]

    def logs(self, release):
        return [self.log]


@patch.dict(os.environ, {"FAILED": ""})
class VerifyTests(unittest.TestCase):
    def setUp(self):
        self.api = Replies()

    def check(self):
        return verify.check(self.api, "python", "latest", self.api.monitors)

    @patch.dict(os.environ, {"SUPERMETRY_TOKEN": "key", "SUPERMETRY_SESSION": "session"})
    def test_credentials_and_mcp(self):
        api = verify.API("https://example.test/", 7)
        with patch.object(api.opener, "open") as send:
            response = send.return_value.__enter__.return_value
            response.read.return_value = json.dumps({"result": {"content": [{"text": '{"issues": []}'}]}})
            self.assertEqual(api.tool("list_app_issues", release=self.api.release), {"issues": []})
            req = send.call_args.args[0]
            self.assertEqual(req.selector, "/api/public/v1/mcp")
            self.assertEqual(req.headers["Authorization"], "Bearer key")
            self.assertNotIn("Cookie", req.headers)
            self.assertEqual(json.loads(req.data)["params"]["arguments"],
                             {"site": 7, "period": "7d", "release": self.api.release})
            api.app("monitors")
            req = send.call_args.args[0]
            self.assertEqual(req.selector, "/api/private/sites/7/app/monitors")
            self.assertEqual(req.headers["Cookie"], "supermetry_session=session")
            self.assertNotIn("Authorization", req.headers)
            with self.assertRaises(HTTPError):
                api.opener.error("http", req, None, 302, "Found", {"location": "https://other.test/"})

    def test_complete(self):
        self.assertTrue(all(self.check().values()))

    def test_missing(self):
        self.api.error["exceptions"].pop(0)
        self.api.error["exceptions"][0]["frames"][0]["lineno"] = 0
        self.api.error["level"] = "fatal"
        self.api.error["tags"].clear()
        self.api.error["breadcrumbs"].clear()
        self.api.message["release"] = "old"
        self.api.history[0]["release"] = "old"
        self.api.log["environment"] = "old"
        self.api.tools["get_release_health"]["health"]["health_source"] = "events"
        self.api.tools["get_transaction"]["span_groups"][0]["op"] = "other"
        row = self.check()
        for feature in "cause frames level tag crumb message cron log session span".split():
            self.assertFalse(row[feature], feature)

    def test_wrong_title_and_monitor_status(self):
        self.api.tools["list_app_issues"]["issues"][0]["title"] = "Different: probe failure"
        self.api.monitors[0]["status"] = "missed"
        row = self.check()
        self.assertFalse(row["title"])
        self.assertFalse(row["cron"])

    def test_privacy(self):
        for leak in ({"user": {"id": "probe-user"}}, {"message": "probe@example.test"},
                     {"contexts": {"unrecognized": {}}}, {"request": {"headers": {"Cookie": "x"}}},
                     {"request": {"path": "/?q=x"}}, {"extra": {}}, {"vars": {}},
                     {"ip_address": "{{auto}}"}, {"tags": {"probe": "probe-name"}}):
            with self.subTest(leak=leak):
                self.api.message = dict(Replies().message, **leak)
                self.assertFalse(self.check()["privacy"])

    def test_exit_and_retry(self):
        with contextlib.redirect_stdout(io.StringIO()) as output:
            self.api.history.clear()
            with patch("verify.time.sleep", side_effect=lambda _: self.api.history.extend(Replies().history)):
                self.assertEqual(verify.verify(self.api, "latest", ["python"]), 0)
            os.environ["FAILED"] = "python"
            self.assertEqual(verify.verify(self.api, "latest", ["python"]), 1)
        self.assertIn("missing", output.getvalue())

    def test_no_session(self):
        self.api.session = False
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(verify.verify(self.api, "latest", ["python"]), 1)


if __name__ == "__main__":
    unittest.main()
