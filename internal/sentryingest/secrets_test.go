package sentryingest

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"strings"
	"testing"

	"supermetry/internal/appingest"
	"supermetry/internal/apprules"
	"supermetry/internal/scrub"
)

func TestSecretsDoNotRegroupMessages(t *testing.T) {
	m, err := apprules.CompileGrouping([]apprules.GroupingRule{{Matcher: "message", Value: "*secret='s1'*", Fingerprint: "mine"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{
		`login failed: password='hunter2xyz' for x`, `{"api_key": "abc"}`, `DB_PASSWORD=abc`, `secret='s1' bad`, `plain 12 text`,
		strings.Repeat("token='abcdefgh' ", 700), strings.Repeat("x y ", 12_000) + "password='abc'",
	} {
		raw, _ := json.Marshal(text)
		for _, payload := range []string{`{"message":` + string(raw) + `}`, `{"exception":[{"type":"E","value":` + string(raw) + `}]}`} {
			for _, rules := range []*apprules.Set{nil, {Grouping: m}} {
				ev, body := normalise(t, payload)
				old := body
				old.GroupMessage, old.Exceptions = "", nil
				if body.Message != "" {
					old.Message = clip(GroupingText(clip(text, 4*maxMessage)), maxMessage)
				} else {
					old.Exceptions = []appingest.Exception{{Type: "E", Value: clip(GroupingText(clip(text, 4*maxExceptionValue)), maxExceptionValue)}}
				}
				want, _ := appingest.GroupingKeyRules(ev, old, nil, rules)
				if got, _ := appingest.GroupingKeyRules(ev, body, nil, rules); got != want {
					t.Errorf("regrouped: %.60s", text)
				}
				if rules == nil && ev.Fingerprint != want {
					t.Errorf("the event has another key: %.60s", text)
				}
				if js := dumpAll(t, ev, body); strings.Contains(js, "hunter2xyz") {
					t.Errorf("stored: %s", js)
				}
			}
		}
	}
}

// Keys recorded with the scrubber of v0.1.37.
func TestKeysOfTextsWithSecretsAreAsRecorded(t *testing.T) {
	for _, c := range []struct{ text, message, value string }{
		{`login failed: password='hunter2xyz' for 12`, "b7ecec16af7ccc15d58d103e8f3917fe4ea5a07425be98cea65183f58a046378", "19b92d5a470b820157ad94e620c236b6d2e095442a5dd638b237c69cd9ad684d"},
		{`{"api_key": "hunter2xyz", "n": 3}`, "8abbfcec9837a080bca6fe3084cc9a23eb8bf6f88b7583bb33a1b2ac6b5e8b2a", "6718b6e8b761eb770ba98d1d87672249c93194ebe57e524920a9cb0be009b9fe"},
		{`DB_PASSWORD=hunter2xyz is wrong`, "42f3625dac2cb00429e0dad12efebe433b495e3c17196adeec67663d9d7f0e1f", "7c5f7849d84861cf3145b7ee20c462fd6247b41387e73661d26726ef492e2742"},
		{`plain text 42`, "e81250120f17e018bbca303b26024150b37913865f236a3113ceca6da42102d4", "020f16a1300c15267fbd4124a01d084f1e7ce023f5eaf2d9e67e3a259b2ec999"},
	} {
		raw, _ := json.Marshal(c.text)
		if ev, _ := normalise(t, `{"message":`+string(raw)+`}`); ev.Fingerprint != c.message {
			t.Errorf("%s: message key %s", c.text, ev.Fingerprint)
		}
		if ev, _ := normalise(t, `{"exception":[{"type":"E","value":`+string(raw)+`}]}`); ev.Fingerprint != c.value {
			t.Errorf("%s: exception key %s", c.text, ev.Fingerprint)
		}
	}
}

func TestStackAndBreadcrumbSecrets(t *testing.T) {
	key := "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj"
	_, body := normalise(t, `{"exception":[{"type":"E","stacktrace":{"frames":[
{"function":"login","filename":"a.py","context_line":"    login(user, password='hunter2xyz')",
 "pre_context":["DB = {\"password\": \"hunter2xyz\"}","password = getPassword()"],"post_context":["token = \"hunter2xyz\""]},
{"function":"sign","filename":"k.py","pre_context":["KEY = '''-----BEGIN PRIVATE KEY-----","`+key+`","c2hvcnQ="],"context_line":"-----END PRIVATE KEY-----'''","post_context":["sign(KEY)"]},
{"function":"mid","filename":"k.py","pre_context":["x = 1"],"context_line":"\"`+key+`\\n\" +","post_context":["y = 2"]}]}}],
"breadcrumbs":[{"message":"POST {\"password\":\"hunter2xyz\"}","data":{"note":"api_key='hunter2xyz'"}}]}`)
	js, _ := json.Marshal(body)
	for _, bad := range []string{"hunter2xyz", key, "c2hvcnQ"} {
		if strings.Contains(string(js), bad) {
			t.Errorf("%s stored: %s", bad, js)
		}
	}
	f := body.Exceptions[0].Frames
	if f[0].PreContext[1] != "password = getPassword()" || f[1].PostContext[0] != "sign(KEY)" || f[2].PostContext[0] != "y = 2" {
		t.Errorf("readable lines changed: %+v", f)
	}
}

func TestScrubStackText(t *testing.T) {
	got := ScrubStackText("Traceback (most recent call last):\n  File \"/home/jane/app/a.py\", line 3, in f\n    login(password='hunter2xyz')\n    token = getToken()\nValueError: bad password: correcthorse for jane@example.com")
	for _, bad := range []string{"hunter2xyz", "correcthorse", "jane"} {
		if strings.Contains(got, bad) {
			t.Errorf("%s survived: %s", bad, got)
		}
	}
	if !strings.Contains(got, "token = getToken()") || !strings.Contains(got, `~/app/a.py", line 3`) {
		t.Errorf("unreadable: %s", got)
	}
}

// TestScrubWorkPerEventIsBounded counts the bytes that reach the scrubber
// instead of measuring time.
func TestScrubWorkPerEventIsBounded(t *testing.T) {
	n := 0
	text := func(size int) string {
		n++
		return fmt.Sprintf("%06d ", n) + strings.Repeat("a1:b.c@d.io token='x ", size/21)
	}
	frame := func() map[string]any {
		lines := func() []any { return []any{text(3000), text(3000), text(3000), text(3000), text(3000)} }
		return map[string]any{"function": "f", "filename": text(3000), "package": text(3000), "in_app": true, "context_line": text(3000), "pre_context": lines(), "post_context": lines()}
	}
	var excs, crumbs []any
	for range maxExceptions {
		var frames []any
		for range maxFrames {
			frames = append(frames, frame())
		}
		excs = append(excs, map[string]any{"type": "E", "value": text(20000), "stacktrace": map[string]any{"frames": frames}})
	}
	for range 200 {
		data := map[string]any{}
		for k := range 15 {
			data[fmt.Sprintf("k%02d", k)] = text(3000)
		}
		crumbs = append(crumbs, map[string]any{"message": text(3000), "data": data})
	}
	raw, err := json.Marshal(map[string]any{"message": text(60000), "exception": excs, "breadcrumbs": crumbs})
	if err != nil {
		t.Fatal(err)
	}
	var calls, bytes int
	scrubbed := func(s string) { calls++; bytes += len(s) }
	scrub.OnText = scrubbed
	defer func() { scrub.OnText = nil }()
	_, body := normalise(t, string(raw))
	t.Logf("%d of %d bytes scrubbed in %d calls", bytes, len(raw), calls)
	// The budgets, and the lines of the five stacks that a grouping key reads.
	if bytes > 3<<20/2+groupingExceptions*maxFrames*4*maxContextLine {
		t.Errorf("%d bytes scrubbed", bytes)
	}
	// What the budget did not reach is gone; the innermost frame has its lines.
	last := body.Exceptions[len(body.Exceptions)-1].Frames
	if f := last[len(last)-1]; f.Filename == "" || f.ContextLine == "" || len(f.PreContext) != 5 {
		t.Errorf("innermost frame lost: %d %d %d", len(f.Filename), len(f.ContextLine), len(f.PreContext))
	}
	if f := body.Exceptions[0].Frames[0]; f.ContextLine != "" || f.Function != "f" {
		t.Errorf("outermost frame: %q %d", f.Function, len(f.ContextLine))
	}
	js, _ := json.Marshal(body)
	if strings.Contains(string(js), "b.c@") {
		t.Error("unscrubbed text stored")
	}
}

func TestScrubBudgetCountsRepeatedTextOnce(t *testing.T) {
	b := newStackBudget(false)
	line := strings.Repeat("total = 1; ", 40)
	for range 100_000 {
		if b.line(line) == "" || b.name("src/cart.js", false) == "" {
			t.Fatal("a repeated text was dropped")
		}
	}
}

// randomText joins pieces that the patterns look for, whole and broken.
func randomText(r *rand.Rand) string {
	pieces := []string{" ", " ", "=", ": ", "'", `"`, "`", ".", "-", "_", "@", ":", "::", "/", `\`, "\n", "a", "7", "12", "é", "ſ", "K", "{", "}", "[", "(", ")", ",", ";", "&", "?",
		"password", "Token", "API_KEY", "secret", "auth", "Cookie", "pwd", "bearer ", "Basic ", "baſic ", "eyJhbGciOi", "abcdef12.abcdef34.", "sk_live_abcdefgh12", "ghp_", "AKIAABCDEFGHIJKLMNOP", "xoxb-1234567890ab",
		"jane", "x@example.com", "123e4567-e89b-12d3-a456-426614174000", "192.0.2.4", "2001:db8::1", "4111 1111 1111 1111", "1234567", "/home/", "/Users/", `C:\Users\`, "0123456789abcdef", "abcdefghijklmnopqrstuvwxyz",
		"getPassword()", "null", "PRIVATE KEY-----", "-----BEGIN ", "-----END ", "true", "${x}", "%s"}
	var b strings.Builder
	for range 1 + r.Intn(14) {
		b.WriteString(pieces[r.Intn(len(pieces))])
	}
	return b.String()
}

func TestLongPathsScrubToTheSameResult(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for range 200 {
		var b strings.Builder
		for size := 4000 + r.Intn(70_000); b.Len() < size; {
			b.WriteString(randomText(r))
		}
		s := strings.ReplaceAll(b.String(), "://", "/")
		full := clip(scrubText(s, textPath), 512)
		if got, _ := scrubPathText(s); got != full {
			t.Fatalf("got %q\nwant %q", got, full)
		}
	}
}

func TestStackTextKeepsFramesReadable(t *testing.T) {
	const long = "0123456789abcdef0123456789abcdef01234567"
	for _, line := range []string{
		"2: my_app::cart::Cart::add", "3: tokio::runtime::task::poll", "1: add::bed::cafe", "  at App\\Auth::login()",
		"#0 app/src/Cart.php(12): App\\Cart::add(3)", "#1 [internal function]: App\\Auth::login()", "#2 0x00007f1234567890 in ns::Cart::add (this=0x0) at cart.cpp:12",
		"app/cart.rb:12:in 'Cart::Item#add'", "app/cart.rb:12:in `block in Cart::Item.add'",
		"\tat com.example.VeryLongGeneratedClassNameNumber12345678.handle(VeryLong.java:1234567)", "main.(*Cart).Add(0xc000123456, 0x1234567)",
		"goroutine 1234567 [running]:",
	} {
		if got := ScrubStackText(line); got != strings.TrimSpace(line) {
			t.Errorf("%s\n became %s", line, got)
		}
	}
	for in, want := range map[string]string{
		"at /srv/1234567/clients/acme/private/app/src/cart.rs:12:9":           "at app/src/cart.rs:12:9",
		"  at /srv/" + long + "/clients/acme/app/src/cart.rs:12:9":            "at app/src/cart.rs:12:9",
		"  at f (/srv/jane@example.com/clients/acme/app/src/cart.js:12:9)":    "at f (app/src/cart.js:12:9)",
		"  at f (/srv/acme/jane@example.com/src/cart.js:12:9)":                "at f ([email]/src/cart.js:12:9)",
		"Error: cannot open /srv/1234567/clients/acme/private/app/a.txt here": "Error: cannot open private/app/a.txt here",
		"#0 /srv/1234567/clients/acme/app/src/Cart.php(12): login()":          "#0 app/src/Cart.php(12): login()",
		"at C:\\srv\\1234567\\clients\\acme\\app\\src\\cart.cs:line 12":       "at app/src/cart.cs:line 12",
		"  at connect (10.1.2.3:80, 2001:db8::1)":                             "at connect ([ip]:80, [ip])",
		"  login(password=\"hunter2xyz\", key=\"sk_live_abcdefgh12\")":        "login(password=\"[token]\", key=\"[token]\")",
		"app/a.rb:3:in 'f': bad password: correcthorse for jane@example.com":  "app/a.rb:3:in 'f': bad password=[token] for [email]",
	} {
		if got := ScrubStackText(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestTheEndOfACutTextIsDropped(t *testing.T) {
	// The cut leaves an address without its domain, which no pattern knows.
	const limit = 200
	in := "password='" + strings.Repeat("x", 700) + "' " + strings.Repeat("word ", 14) + "bob.longname@example.com and more"
	if cut := scrubText(clip(in, 4*limit), textProse); !strings.Contains(cut, "bob") || len(cut) > limit {
		t.Fatalf("no part of the address would be kept: the test proves nothing: %s", cut)
	}
	if got := scrubClip(in, limit); strings.Contains(got, "bob") {
		t.Errorf("%s", got)
	}
	// The same for the last line of a long stack trace.
	line := "    at f (app/a.js:1:2)\n"
	stack := strings.Repeat(strings.Repeat(" ", 200)+"\n", (maxStackText-600)/201)
	stack += line
	stack += strings.Repeat("x", maxStackText-len(stack)-10) + " bob.longname@example.com\n"
	if got := ScrubStackText(stack); !strings.Contains(got, "app/a.js:1:2") || strings.Contains(got, "bob") || strings.Contains(got, "xxx") {
		t.Errorf("%.300s", got)
	}
}

func TestTagsAndFeedbackMaskSecrets(t *testing.T) {
	_, body := normalise(t, `{"message":"m","tags":{"note":"api_key='hunter2xyz'"}}`)
	if got := body.Tags["note"]; got != "api_key='[token]'" {
		t.Errorf("tag %q", got)
	}
	for kind, payload := range map[string]string{
		"user_report": `{"event_id":"0123456789abcdef0123456789abcdef","comments":"it says {\"password\":\"hunter2xyz\"}"}`,
		"feedback":    `{"contexts":{"feedback":{"message":"it says {\"password\":\"hunter2xyz\"}"}}}`,
	} {
		it, err := ParseFeedback(kind, []byte(payload), testSite(), testNow)
		if err != nil || it.Message != `it says {"password":"[token]"}` {
			t.Errorf("%s: %q %v", kind, it.Message, err)
		}
	}
}

func TestTagsWithSecretNamesLoseTheirValues(t *testing.T) {
	payload := `{"message":"m","tags":{"api_token":"plainword","Session.Key":"plainword","` + strings.Repeat("x", 70) + `_password":"plainword",` +
		`"authenticated":true,"team":"web"}}`
	ev, body := normalise(t, payload)
	for name, tags := range map[string]map[string]string{"event": ev.Tags, "body": body.Tags} {
		want := map[string]string{"api_token": "[token]", "Session.Key": "[token]", strings.Repeat("x", 64): "[token]", "authenticated": "true", "team": "web"}
		if !maps.Equal(tags, want) {
			t.Errorf("tags of the %s: %v, want %v", name, tags, want)
		}
	}
	if stored := dumpAll(t, ev, body); strings.Contains(stored, "plainword") {
		t.Errorf("stored: %s", stored)
	}
}

func TestTagsOfEveryShapeLoseSecretValues(t *testing.T) {
	ev, body := normalise(t, `{"message":"m","tags":[["x-api-key","plainword"],["db_pwd","plainword"],["key","kept"],["auth_method","sso"],["author","ann"],["session_count","12"]]}`)
	if stored := dumpAll(t, ev, body); strings.Contains(stored, "plainword") {
		t.Errorf("stored: %s", stored)
	}
	for name, want := range map[string]string{"x-api-key": "[token]", "key": "kept", "auth_method": "sso", "author": "ann", "session_count": "12"} {
		if body.Tags[name] != want {
			t.Errorf("%s is %q, want %q", name, body.Tags[name], want)
		}
	}
	// Two long names become one tag. The rules see the value that is stored last.
	long := strings.Repeat("x", 64)
	out, rules := limitTags(map[string]string{long + "_a_password": "first", long + "_b": "second", "api_token": "third"}, 10)
	if out[long] != "second" || rules[long] != "second" || rules["api_token"] != "third" {
		t.Errorf("tags %v, for the rules %v", out, rules)
	}
}

func TestTheTagErrorCodeStaysReadable(t *testing.T) {
	for value, want := range map[string]string{"0x80070005": "0x80070005", "-2147024891": "-2147024891", "ann@example.com": "[email]"} {
		ev, body := normalise(t, `{"message":"m","tags":{"error_code":"`+value+`"}}`)
		if ev.Tags["error_code"] != want || body.Tags["error_code"] != want {
			t.Errorf("%s became %v and %v", value, ev.Tags, body.Tags)
		}
	}
}

func TestSensitiveKeysIncludeTheNamesOfSecrets(t *testing.T) {
	for _, name := range []string{"private_key", "signing_key", "encryption_key", "access_key", "passphrase", "pwd", "db_pwd", "api-key", "x-api-key", "api.key", "accesskey"} {
		if !IsSensitiveKey(name) {
			t.Errorf("%s is stored", name)
		}
	}
	for _, name := range []string{"key", "cache.key", "http.method", "public_key"} {
		if IsSensitiveKey(name) {
			t.Errorf("%s is left out", name)
		}
	}
	_, body := normalise(t, `{"message":"m","contexts":{"app":{"signing_key":"plainword"}},"breadcrumbs":[{"message":"b","data":{"pwd":"plainword"}}]}`)
	if js, _ := json.Marshal(body); strings.Contains(string(js), "plainword") {
		t.Errorf("stored: %s", js)
	}
}

// The project's rules still see the value, so that events stay in their issue.
func TestTagsWithSecretNamesDoNotRegroup(t *testing.T) {
	grouping, err := apprules.CompileGrouping([]apprules.GroupingRule{{Matcher: "tag:api_token", Value: "sso", Fingerprint: "sign-in"}})
	if err != nil {
		t.Fatal(err)
	}
	owners, err := apprules.CompileOwnership([]apprules.OwnershipRule{{Matcher: "tag:api_token", Value: "sso", OwnerUserID: 12}})
	if err != nil {
		t.Fatal(err)
	}
	site := testSite()
	site.App.Rules = &apprules.Set{Grouping: grouping, Ownership: owners}
	keys := map[string]string{}
	for _, method := range []string{"sso", "ldap"} {
		for _, message := range []string{"first text", "second text"} {
			ev, body, err := Normalise([]byte(`{"message":"`+message+`","tags":{"api_token":"`+method+`","email":"ann@example.com"}}`), EventContext{}, site, testNow)
			if err != nil {
				t.Fatal(err)
			}
			keys[method+message] = ev.Fingerprint
			if again, _ := appingest.GroupingKeyRules(ev, body, nil, site.App.Rules); again != ev.Fingerprint {
				t.Errorf("%s: another key when it is computed again", method)
			}
			if owned := ev.OwnerUserID == 12; owned != (method == "sso") {
				t.Errorf("%s: owner %d", method, ev.OwnerUserID)
			}
			if body.GroupTags["email"] != "[email]" {
				t.Errorf("the rules see %q, want the scrubbed value", body.GroupTags["email"])
			}
		}
	}
	if keys["ssofirst text"] != keys["ssosecond text"] || keys["ldapfirst text"] == keys["ldapsecond text"] {
		t.Errorf("keys %v: only the events with sso belong together", keys)
	}
}

func TestLongURLsDoNotCostBreadcrumbs(t *testing.T) {
	var crumbs []any
	for i := range 34 {
		b := map[string]any{"message": fmt.Sprintf("step %d", i)}
		if i >= 30 {
			b["data"] = map[string]any{"url": fmt.Sprintf("data:image/png;base64,%d", i) + strings.Repeat("Ab/9+", 14_000)}
		}
		crumbs = append(crumbs, b)
	}
	raw, _ := json.Marshal(map[string]any{"message": "m", "breadcrumbs": crumbs})
	if _, body := normalise(t, string(raw)); len(body.Breadcrumbs) != 34 {
		t.Errorf("%d of 34 breadcrumbs", len(body.Breadcrumbs))
	}
}

// File names are part of the grouping key: those the key reads are kept
// whatever the other frames cost, and a project rule can match any of them.
func TestManyLongFileNamesKeepTheKey(t *testing.T) {
	rules, err := apprules.CompileGrouping([]apprules.GroupingRule{{Matcher: "path", Value: "outermost*", Fingerprint: "mine"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, inApp := range []bool{true, false} {
		n := 0
		var excs []any
		var want []appingest.Exception
		for e := range maxExceptions {
			var frames []any
			var plain []appingest.Frame
			for k := range maxFrames {
				n++
				name := fmt.Sprintf("dir%d/", n) + strings.Repeat("long-name/", 400) + "a.js"
				if e == 0 && k == 0 {
					name = "outermost.js"
				}
				f := map[string]any{"function": "f", "filename": name, "in_app": inApp && k < 50}
				if k%7 == 0 && n > 1 { // a rule does not read the package
					delete(f, "filename")
					f["package"] = name
				}
				frames = append(frames, f)
				pf := appingest.Frame{Function: "f", InApp: inApp && k < 50}
				if k%7 == 0 && n > 1 {
					pf.Package = scrubFilename(name)
				} else {
					pf.Filename = scrubFilename(name)
				}
				plain = append(plain, pf)
			}
			excs = append(excs, map[string]any{"type": "E", "stacktrace": map[string]any{"frames": frames}})
			want = append(want, appingest.Exception{Type: "E", Frames: plain})
		}
		raw, _ := json.Marshal(map[string]any{"exception": excs})
		ev, body := normalise(t, string(raw))
		key, _ := appingest.GroupingKey(ev, appingest.Body{Exceptions: want}, nil)
		if ev.Fingerprint != key {
			t.Errorf("in-app %v: another key", inApp)
		}
		if body.Exceptions[0].Frames[1].Filename != "" {
			t.Error("the budget was not used up: the test proves little")
		}
		site := testSite()
		site.App.Rules = &apprules.Set{Grouping: rules}
		ev, _, err := Normalise(raw, EventContext{}, site, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if ruled, _ := appingest.GroupingKeyRules(ev, appingest.Body{Exceptions: want}, nil, site.App.Rules); ev.Fingerprint != ruled {
			t.Errorf("in-app %v: the project rule no longer matches", inApp)
		} else if ruled == key {
			t.Errorf("in-app %v: the rule was not used: the test proves little", inApp)
		}
	}
}
