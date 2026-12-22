package sentryingest

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"supermetry/internal/appingest"
)

func threadEvent(t *testing.T, head, threads string) (appingest.Event, appingest.Body) {
	t.Helper()
	return normalise(t, `{"event_id":"`+strings.Repeat("c", 32)+`","timestamp":1794921017,"platform":"python",`+head+`,"threads":`+threads+`}`)
}

func threadJSON(id, attrs, fn string) string {
	return fmt.Sprintf(`{"id":%s,%s"stacktrace":{"frames":[{"function":"main","module":"app","lineno":1,"in_app":true},{"function":%q,"module":"app","filename":"app.py","lineno":7,"in_app":true}]}}`, id, attrs, fn)
}

func TestGoStringPanicShowsAndGroupsByItsHandler(t *testing.T) {
	ev, body := fixtureEvent(t, "go/string-panic")
	if ev.Kind != "crash" || ev.ErrorType != "message" || body.Row.Title != "cart is empty" || body.Message != "cart is empty" {
		t.Fatalf("%+v %+v", ev, body.Row)
	}
	if !strings.HasPrefix(ev.Frames, "handleCheckout (sentryfixtures/main.go:") || topFrame(body).Function != "handleCheckout" {
		t.Fatalf("frames %q", ev.Frames)
	}
	js, _ := json.Marshal(body)
	if !strings.Contains(string(js), `"function":"handleCheckout"`) || !strings.Contains(string(js), `"thread":{}`) {
		t.Fatalf("stored body %s", js)
	}
	for _, f := range loadFixtures(t) {
		if f.Name != "go/string-panic" {
			continue
		}
		other := strings.ReplaceAll(string(eventItems(f)[0].Payload), "handleCheckout", "handleRefund")
		if ev2, _ := normalise(t, other); ev2.Fingerprint == ev.Fingerprint {
			t.Fatal("a panic in another handler joined the group")
		}
	}
}

func TestPythonLogMessageWithStack(t *testing.T) {
	ev, body := fixtureEvent(t, "python/logging-stack")
	if ev.Kind != "error" || ev.ErrorType != "message" || !ev.Handled || body.Row.Title != "fixture order sync failed" || body.Row.Culprit != "__main__.sync_orders" {
		t.Fatalf("%+v %+v", ev, body.Row)
	}
	if !strings.HasPrefix(ev.Frames, "sync_orders (app.py:48)\n<module> (app.py:50)") {
		t.Fatalf("frames %q", ev.Frames)
	}
}

func TestThreadChoice(t *testing.T) {
	a, b, c := threadJSON("1", "", "idle"), threadJSON("2", `"current":true,`, "current"), threadJSON(`"3"`, `"crashed":true,"name":"worker of jane@example.com",`, "crashed")
	const msg = `"message":"m"`
	exc := func(id string) string {
		return `"exception":{"values":[{"type":"Cause","value":"c"},{"type":"E","value":"v","thread_id":` + id + `}]}`
	}
	for name, c := range map[string]struct{ head, threads, want string }{
		"crashed wins":           {msg, "[" + a + "," + b + "," + c + "]", "crashed"},
		"values wrapper":         {msg, `{"values":[` + a + "," + c + "," + b + "]}", "crashed"},
		"current":                {msg, "[" + a + "," + b + "]", "current"},
		"only one":               {msg, "[" + a + "]", "idle"},
		"no mark, several":       {msg, "[" + a + "," + threadJSON("4", "", "idle2") + "]", ""},
		"exception's thread":     {exc("1"), "[" + b + "," + a + "]", "idle"},
		"exception, string id":   {exc("3"), "[" + a + "," + c + "]", "crashed"},
		"crashed without frames": {msg, `[{"id":9,"crashed":true},` + b + "]", "current"},
		"junk":                   {msg, `[null,1,"x",{"stacktrace":[]},{"stacktrace":{"frames":{}}}]`, ""},
		"not a list":             {msg, `"x"`, ""},
	} {
		_, body := threadEvent(t, c.head, c.threads)
		got := ""
		if n := len(body.Exceptions); n > 0 && len(body.Exceptions[n-1].Frames) > 0 {
			got = topFrame(body).Function
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		if strings.HasPrefix(c.head, `"exception"`) && (len(body.Exceptions) != 2 || body.Exceptions[1].Type != "E" || body.Exceptions[0].Frames != nil) {
			t.Errorf("%s: chain changed: %+v", name, body.Exceptions)
		}
	}
	_, body := threadEvent(t, msg, "["+c+"]")
	if th := body.Exceptions[0].Thread; th == nil || th.ID != "3" || !th.Crashed || th.Name != "worker of [email]" {
		t.Errorf("thread = %+v", th)
	}
}

func TestExceptionStackBeatsThreads(t *testing.T) {
	ev, body := threadEvent(t, `"exception":{"values":[{"type":"E","value":"v","stacktrace":{"frames":[{"function":"own","module":"app","in_app":true}]}}]}`,
		"["+threadJSON("1", `"crashed":true,`, "other")+"]")
	if len(body.Exceptions[0].Frames) != 1 || body.Exceptions[0].Thread != nil || body.Row.GroupingVersion != 2 {
		t.Fatalf("%+v %+v", ev, body.Exceptions)
	}
}

func TestEventLevelStacktrace(t *testing.T) {
	_, body := normalise(t, `{"message":"m","stacktrace":{"frames":[{"function":"pay","filename":"cart.php","lineno":3,"in_app":true}]}}`)
	if len(body.Exceptions) != 1 || topFrame(body).Function != "pay" {
		t.Fatalf("%+v", body.Exceptions)
	}
}

// TestThreadStackIsScrubbedLikeAnExceptionStack sends one stack both ways and
// expects the same frames, without the personal data in it.
func TestThreadStackIsScrubbedLikeAnExceptionStack(t *testing.T) {
	const stack = `"stacktrace":{"frames":[{"function":"f","filename":"https://shop.example.com/a.py?token=s3cr3tvalue","abs_path":"/home/jane/app/a.py",
"module":"a","lineno":3,"in_app":true,"vars":{"password":"hunter2secret"},"context_line":"mail('jane@example.com', password=hunter2secret)",
"pre_context":["ip = '203.0.113.9'"],"post_context":["key = 'sk_live_abcdefgh12345678'"]}]}`
	_, viaThread := normalise(t, `{"message":"m","threads":[{"id":1,"current":true,`+stack+`}]}`)
	_, viaException := normalise(t, `{"exception":[{"type":"E",`+stack+`}]}`)
	a, _ := json.Marshal(viaThread.Exceptions[0].Frames)
	b, _ := json.Marshal(viaException.Exceptions[0].Frames)
	if string(a) != string(b) {
		t.Fatalf("frames differ:\n%s\n%s", a, b)
	}
	all, _ := json.Marshal(viaThread)
	for _, bad := range []string{"jane", "hunter2", "s3cr3t", "203.0.113", "sk_live", "vars"} {
		if strings.Contains(string(all), bad) {
			t.Errorf("%q survived: %s", bad, all)
		}
	}
}

func TestHostileThreadsAreBounded(t *testing.T) {
	long := strings.Repeat("x", 3000)
	frame := `{"function":"` + long + `","filename":"` + long + `","context_line":"` + long + `","lineno":1,"in_app":true}`
	deep := `{"current":true,"name":"` + long + `","id":"` + long + `","stacktrace":{"frames":[` + strings.Repeat(frame+",", 299) + frame + `]}}`
	many := strings.Repeat(threadJSON("1", "", "idle")+",", 20000)
	ev, body := threadEvent(t, `"message":"m"`, "["+many+deep+"]")
	if len(body.Exceptions) != 1 || len(body.Exceptions[0].Frames) != maxFrames {
		t.Fatalf("%d exceptions", len(body.Exceptions))
	}
	js, _ := json.Marshal(body)
	if len(js) > 150<<10 || len(body.Exceptions[0].Thread.Name) > 64 || len(body.Exceptions[0].Thread.ID) > 32 || len(ev.Frames) > 4096 {
		t.Fatalf("stored %d bytes", len(js))
	}
}

func TestAnonymousErrorsOfOneFileSplit(t *testing.T) {
	a, ab := fixtureEvent(t, "node/anonymous-timeout")
	b, bb := fixtureEvent(t, "node/anonymous-email")
	if a.Fingerprint == b.Fingerprint {
		t.Fatal("the two errors share an issue")
	}
	if ab.Row.Culprit != "app.mjs:39" || bb.Row.Culprit != "app.mjs:41" {
		t.Errorf("culprits %q %q", ab.Row.Culprit, bb.Row.Culprit)
	}
	for _, f := range loadFixtures(t) {
		if f.Name != "node/anonymous-timeout" {
			continue
		}
		p := string(eventItems(f)[0].Payload)
		shifted := strings.ReplaceAll(p, `"lineno":39`, `"lineno":57`)
		if shifted == p {
			t.Fatal("nothing shifted")
		}
		if ev, _ := normalise(t, shifted); ev.Fingerprint != a.Fingerprint {
			t.Error("an unrelated line shift opened a new issue")
		}
	}
}

func TestCulpritOfAnonymousFrames(t *testing.T) {
	for _, c := range []struct {
		frame appingest.Frame
		want  string
	}{
		{appingest.Frame{Function: "?", Module: "cart", Filename: "src/cart.js", Lineno: 3, InApp: true}, "src/cart.js:3"},
		{appingest.Frame{Function: "eval", Module: "m", Lineno: 3, Colno: 9, InApp: true}, "m:3"},
		{appingest.Frame{Function: "eval", Module: "train", Lineno: 3, InApp: true}, "train.eval"},
		{appingest.Frame{Package: "libgame.so", InApp: true}, "libgame.so"},
		{appingest.Frame{Function: "?", InApp: true}, "GET /pay"},
	} {
		if got := culprit([]appingest.Exception{{Frames: []appingest.Frame{c.frame}}}, "GET /pay"); got != c.want {
			t.Errorf("%+v: %q, want %q", c.frame, got, c.want)
		}
	}
}

// TestLateSourceMapKeepsTheIssue: the event that came before the map opened an
// issue; the same error after the upload must know that issue's key.
func TestLateSourceMapKeepsTheIssue(t *testing.T) {
	v := loadVite(t)
	store, blobs := newFakeArtifacts(), newMemBlobs()
	blobs.files["k"] = v.mapBytes
	s, col := newSymb(t, store, blobs, func(c *SymbolicatorConfig) { c.LookupTTL = -1 })
	send := func(release, file string) appingest.Event {
		ev, body := jsEvent(t, v, "https://shop.example.com/assets/"+file, release, v.debugID)
		applyRow(&ev, body.Row)
		s.Submit(ev, body, nil)
		got, _ := col.wait(t)
		return got
	}
	before := send("1.0.0", "app-BcD3f9a1.js")
	store.addDebug(42, v.debugID, "k")
	after := send("1.0.0", "app-BcD3f9a1.js")
	next := send("1.1.0", "app-Xy9Zk2Lm.js")
	if before.Symbolication != "missing" || after.Symbolication != "ok" {
		t.Fatalf("%q %q", before.Symbolication, after.Symbolication)
	}
	if !slices.Contains(after.GroupingAliases, before.Fingerprint) || !slices.Contains(next.GroupingAliases, before.Fingerprint) {
		t.Errorf("the issue from before the map is lost: %s not in %v / %v", before.Fingerprint, after.GroupingAliases, next.GroupingAliases)
	}
	if next.Fingerprint != after.Fingerprint {
		t.Error("the next release regrouped")
	}
	if strings.HasPrefix(after.Culprit, "?") {
		t.Errorf("culprit %q", after.Culprit)
	}
}
