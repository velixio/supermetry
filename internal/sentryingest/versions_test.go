package sentryingest

import (
	"encoding/json"
	"testing"

	"supermetry/internal/appattach"
	"supermetry/internal/appingest"
)

func TestVersionsInAnEvent(t *testing.T) {
	const text = `my-app@1.0.0 on Eclipse Adoptium 21.0.5.1 for john@1.0.0.example.com at 21.0.5.2`
	const want = `my-app@1.0.0 on Eclipse Adoptium 21.0.5.1 for [email] at [ip]`
	const old = `[email] on Eclipse Adoptium [ip] for [email] at [ip]` // what the grouping key was made of
	raw, _ := json.Marshal(map[string]any{
		"platform": "java", "release": "my-app@1.0.0", "message": text, "transaction": text,
		"exception": map[string]any{"values": []any{map[string]any{"type": "E", "value": text, "stacktrace": map[string]any{"frames": []any{
			map[string]any{"function": "f", "filename": "a.js", "pre_context": []any{text}, "context_line": text, "post_context": []any{text}}}}}}},
		"contexts": map[string]any{
			"runtime": map[string]any{"name": "Eclipse Adoptium", "version": "21.0.5.1", "raw_description": "from 21.0.5.2"},
			"app":     map[string]any{"app_version": "1.2.3.4", "app_name": "21.0.5.2"},
			"os":      map[string]any{"version": "192.168.1.5"}},
		"tags":        map[string]any{"java.version": "21.0.5.1", "peer": "21.0.5.2", "note": text, "session_token.version": "21.0.5.1", "token": "21.0.5.1"},
		"breadcrumbs": []any{map[string]any{"message": text, "data": map[string]any{"version": "21.0.5.1", "peer": "21.0.5.2", "note": text}}},
	})
	ev, body, err := Normalise(raw, EventContext{}, testSite(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	ex := body.Exceptions[0]
	frame := ex.Frames[0]
	crumb := body.Breadcrumbs[0]
	for where, got := range map[string]any{
		"message": body.Message, "transaction": body.Row.Transaction, "exception": ex.Value, "line": frame.ContextLine, "before": frame.PreContext[0], "after": frame.PostContext[0],
		"tag": body.Tags["note"], "breadcrumb": crumb.Message, "breadcrumb data": crumb.Data["note"],
	} {
		if got != want {
			t.Errorf("%s = %q", where, got)
		}
	}
	for where, c := range map[string][2]any{
		"release": {ev.Release, "my-app@1.0.0"}, "runtime": {ev.Runtime, "Eclipse Adoptium 21.0.5.1"}, "runtime text": {body.Contexts["runtime"]["raw_description"], "from [ip]"},
		"app version": {body.Contexts["app"]["app_version"], "1.2.3.4"}, "app name": {body.Contexts["app"]["app_name"], "[ip]"}, "os version": {body.Contexts["os"]["version"], "[ip]"},
		"version tag": {body.Tags["java.version"], "21.0.5.1"}, "secret tag": {body.Tags["token"], "[token]"}, "secret version tag": {body.Tags["session_token.version"], "21.0.5.1"}, "peer tag": {body.Tags["peer"], "[ip]"}, "version data": {crumb.Data["version"], "21.0.5.1"}, "peer data": {crumb.Data["peer"], "[ip]"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s = %q, want %q", where, c[0], c[1])
		}
	}
	if ex.GroupValue != old || body.GroupMessage != old || frame.GroupLine == nil || *frame.GroupLine != old {
		t.Errorf("grouping reads %q, %q, %v", ex.GroupValue, body.GroupMessage, frame.GroupLine)
	}
}

func TestVersionsInAttachmentsAndStacks(t *testing.T) {
	res := appattach.Prepare([]appattach.Input{{Name: "diagnostics.txt", ContentType: "text/plain", Payload: []byte("release: my-app@1.0.0\njava.version=21.0.5.1\nuser: john@1.0.0.example.com\npeer=21.0.5.2\n")}}, ScrubText)
	if len(res.Files) != 1 || string(res.Files[0].Data) != "release: my-app@1.0.0\njava.version=21.0.5.1\nuser: [email]\npeer=[ip]\n" {
		t.Errorf("attachment %+v", res)
	}
	if got := ScrubStackText("Error: my-app@1.0.0 for john@example.com\n    at f (node_modules/react@18.2.0/index.js:1:2)\n    at g (john@1.0.0.example.com:1:2)"); got !=
		"Error: my-app@1.0.0 for [email]\nat f (node_modules/react@18.2.0/index.js:1:2)\nat g ([email]:1:2)" {
		t.Errorf("stack %q", got)
	}
	// The app endpoint has no pattern for addresses in frames, so nothing changes there.
	if got := appingest.ScrubFrames("f (react@18.2.0/index.js:1)"); got != "f (react@18.2.0/index.js:1)" {
		t.Errorf("frames %q", got)
	}
}

// The .NET and Android SDKs send the random ID of the installation as the user's when the
// app sets none, so an error of theirs counts one affected user for each installation.
func TestInstallationIDCountsAsUser(t *testing.T) {
	site := testSite()
	site.App.HashSecret = []byte("secret")
	ev, body, err := Normalise([]byte(`{"platform":"csharp","user":{"id":"6d1f0a52-1d0b-4c41-9f0e-0d5b8f1c2a33"}}`), EventContext{}, site, testNow)
	if err != nil || body.Row.UserHash == nil || ev.InstallID == "" {
		t.Fatalf("%v, hash %x", err, body.Row.UserHash)
	}
	_, body, err = Normalise([]byte(`{"platform":"csharp","user":{"ip_address":"{{auto}}","username":"ann"}}`), EventContext{}, site, testNow)
	if err != nil || body.Row.UserHash != nil {
		t.Fatalf("%v, hash %x without an ID", err, body.Row.UserHash)
	}
}

func TestVersionsInSentryLogs(t *testing.T) {
	raw := []byte(`{"items":[{"timestamp":` + itoa(int(testNow.Unix())) + `,"level":"info","body":"my-app@1.0.0 for john@1.0.0.example.com at 21.0.5.2",
		"attributes":{"java.version":{"value":"21.0.5.1"},"peer":{"value":"21.0.5.2"},"os.version":{"value":"192.168.1.5"}}}]}`)
	recs, err := ParseLogItem(raw, testSite(), testNow, nil)
	if err != nil || len(recs) != 1 {
		t.Fatalf("%v, %d records", err, len(recs))
	}
	r := recs[0]
	if r.Body != "my-app@1.0.0 for [email] at [ip]" || r.Attributes["java.version"] != "21.0.5.1" || r.Attributes["peer"] != "[ip]" || r.Attributes["os.version"] != "[ip]" {
		t.Errorf("%q %v", r.Body, r.Attributes)
	}
}

// A card number right after a version goes, on every way into an event and a log.
func TestCardNumbersAfterVersions(t *testing.T) {
	const text = `my-app@1.0.5 4111 1111 1111 1111, java.version=21.0.5.1 4111-1111-1111-1111`
	const want = `[email] [card], java.version=[ip] [card]`
	raw, _ := json.Marshal(map[string]any{
		"platform": "java", "message": text, "transaction": text,
		"exception": map[string]any{"values": []any{map[string]any{"type": "E", "value": text, "stacktrace": map[string]any{"frames": []any{
			map[string]any{"function": "f", "filename": "a.js", "context_line": text}}}}}},
		"tags":        map[string]any{"note": text, "java.version": "21.0.5.1 4111 1111 1111 1111"},
		"breadcrumbs": []any{map[string]any{"message": text, "data": map[string]any{"note": text, "version": "21.0.5.1-4111-1111-1111-1111"}}},
	})
	_, body, err := Normalise(raw, EventContext{}, testSite(), testNow)
	if err != nil {
		t.Fatal(err)
	}
	crumb := body.Breadcrumbs[0]
	for where, got := range map[string]any{
		"message": body.Message, "transaction": body.Row.Transaction, "exception": body.Exceptions[0].Value, "line": body.Exceptions[0].Frames[0].ContextLine,
		"tag": body.Tags["note"], "breadcrumb": crumb.Message, "breadcrumb data": crumb.Data["note"],
	} {
		if got != want {
			t.Errorf("%s = %q", where, got)
		}
	}
	if got := body.Tags["java.version"]; got != "[ip] [card]" {
		t.Errorf("version tag = %q", got)
	}
	if got := crumb.Data["version"]; got != "[ip]-[card]" {
		t.Errorf("version data = %q", got)
	}
	line, _ := json.Marshal(text)
	recs, err := ParseLogItem([]byte(`{"items":[{"timestamp":`+itoa(int(testNow.Unix()))+`,"level":"info","body":`+string(line)+`,
		"attributes":{"java.version":{"value":"21.0.5.1 4111 1111 1111 1111"},"note":{"value":`+string(line)+`}}}]}`), testSite(), testNow, nil)
	if err != nil || len(recs) != 1 {
		t.Fatalf("%v, %d records", err, len(recs))
	}
	if r := recs[0]; r.Body != want || r.Attributes["note"] != want || r.Attributes["java.version"] != "[ip] [card]" {
		t.Errorf("log %q %v", r.Body, r.Attributes)
	}
}
