package sentryingest

import (
	"encoding/json"
	"math/rand"
	"regexp"
	"strings"
	"testing"

	"supermetry/internal/appattach"
	"supermetry/internal/appingest"
)

// keptVersions stay as they are in every shown text.
var keptVersions = []string{
	`my-app@1.0.0`, `release my-app@1.0.0 failed`, `  release: "my-app@1.0.0",`, `release='my-app@1.0.0'`, "`my-app@1.0.0`", `release=my-app@1.0.0`,
	`com.example.app@2024.12.1+45`, `my-app@1.0.0-beta`, `react@19.0.0-rc.1, react-dom@19.0.0-rc.1`, `built from my-app@1.0.0.`, `(my-app@1.0.0)`,
	`import x from "https://cdn.example/react@18.2.0/index.js"`, `https://cdn.example/react@18.2.0?dev`, `npm i @scope/pkg@1.0.0`, `node_modules/.pnpm/react@18.2.0/node_modules`,
	`{\"release\":\"my-app@1.0.0\"}`, "my-app@1.0.0\nnext line", "my-app@1.0.0: no such package",
	`Could not load file or assembly 'Shop.Core, Version=1.2.3.4, Culture=neutral, PublicKeyToken=null'`, `Shop, Version=10.0.0.0, Culture=neutral`,
	`java.version=21.0.5.1`, `java.version: 21.0.5.1`, `"java.version": "21.0.5.1"`, `java.vm.version = 21.0.5.1+11`, `{\"java.runtime.version\":\"21.0.5.1\"}`,
	`Eclipse Adoptium 21.0.5.1`, `runs on Eclipse Temurin 21.0.5.1.`, `OpenJDK 11.0.9.1, linux`, `.NET 1.2.3.4`, `on .NET Core 3.1.2.1`, `.NET Framework 4.8.1.2 (x64)`,
}

// hiddenAddresses maps a text to a part of an address that must not stay in it.
var hiddenAddresses = map[string]string{
	// a domain after the version
	`my-app@1.0.0.example.com`: "my-app", `john@1.0.0-beta.com`: "john", `john@1.0.0-rc.example`: "john", `john@1.0.0-rc.com.1`: "john", `john@1.0.0-rc.xn--p1ai`: "john", `john@1.0.0-rc.XN--p1ai`: "john",
	`john@1.0.0.über.example`: "john", `john@1.0.0%2eexample.com`: "john", `john@1.0.0&#46;example.com`: "john", `john@1.0.0\u002eexample.com`: "john",
	`john@1.0.0_x.example.com`: "john", `john@1.0.0-ü.example`: "john", "john@1.0.0\u3002example.com": "john", `john@1.0.0\x2eexample.com`: "john",
	// domains of numbers and letters
	`john@163.com`: "john", `john@1.0.com`: "john", `john@126.0.0.net`: "john", `john@3com.com`: "john",
	// not three numbers
	`my-app@1.0`: "my-app", `john@1.2`: "john", `root@10.0.0.1`: "root", `root@8.8.8.8`: "8.8.8.8", `my-app@1.2.3.4`: "1.2.3.4", `root@10.0.0.1.5`: "root", `john@v1.0.0`: "john",
	// a cut text
	`john@1.0.0...`: "john", "john@1.0.0\u2026": "john", `john@1.0.0 {snip}`: "john", strings.Repeat("x ", 100) + `john@1.0.0`: "john", strings.Repeat("x", 189) + ` john@1.0.0`: "john", strings.Repeat("x", 181) + ` john@1.0.0`: "john", strings.Repeat("x ", 100) + `john@1.0.0.`: "john",
	// an address before the version
	`john%40example.com@1.0.0`: "john", `john+tag@1.0.0`: "john", `o'neil@1.0.0`: "neil", `'o'neil@1.0.0'`: "neil", `john@example.com@1.0.0`: "john", `john@1.0.0@example.com`: "john",
	`john&#64;example.com@1.0.0`: "example.com", `john=40example.com@1.0.0`: "example.com", `john\u0040example.com@1.0.0`: "example.com", `john\x40example.com@1.0.0`: "example.com",
	`https://john@1.0.0/x`: "john", `https://john:pass1@1.0.0/x`: "pass1",
	// next to a version that stays
	`my-app@1.0.0+john@example.com`: "john", `my-app@1.0.0,john@example.com`: "john", `my-app@1.0.0/john@example.com`: "john", `my-app@1.0.0-rc.10.0.0.1`: "10.0.0.1", `10.0.0.1@1.0.0`: "10.0.0.1", `203.0.113.77x@1.0.0`: "203.0",
	`my-app@1.0.0 from 8.8.8.8`: "8.8.8.8", `.NET 1.2.3.4 from 8.8.4.4`: "8.8.4.4", `java.version=21.0.5.1 8.8.4.4`: "8.8.4.4", `OpenJDK 21.0.5.1-8.8.4.4`: "8.8.4.4",
	// four numbers without words that say what they are
	`8.8.8.8`: "8.8.8.8", `connect to 21.0.5.1`: "21.0.5.1", `version 21.0.5.1`: "21.0.5.1", `Version=21.0.5.1`: "21.0.5.1", `, Version=21.0.5.1`: "21.0.5.1", `client version=21.0.5.1`: "21.0.5.1",
	`java 21.0.5.1`: "21.0.5.1", `Java 21.0.5.1`: "21.0.5.1", `example.NET 21.0.5.1`: "21.0.5.1", `ASP.NET 21.0.5.1`: "21.0.5.1", `john@example.OpenJDK 21.0.5.1`: "21.0.5.1", `my.java.version=21.0.5.1`: "21.0.5.1",
	`java.version.host=21.0.5.1`: "21.0.5.1", `java.version from 21.0.5.1`: "21.0.5.1", "OpenJDK\n21.0.5.1": "21.0.5.1", `OpenJDK server 21.0.5.1`: "21.0.5.1",
	// the words are there, but it is an address
	`OpenJDK 21.0.5.1:8080`: "21.0.5.1", `.NET 21.0.5.0/24`: "21.0.5.0", `OpenJDK 21.0.5.1.example.com`: "21.0.5.1", `OpenJDK 21.0.5.1.7`: "21.0.5.1", `java.version=21.0.5.1:53`: "21.0.5.1", `OpenJDK 84.12.7.9`: "84.12.7.9", `.NET 192.168.1.5`: "192.168",
	`java.version=192.168.1.5`: "192.168", `java.version=172.16.0.9`: "172.16", `java.version=169.254.1.1`: "169.254", `.NET 10.0.0.5`: "10.0.0.5", `java.version=10.0.0.5`: "10.0.0.5", `java.version=84.12.7.9`: "84.12.7.9",
}

func TestVersionsStayAndAddressesGo(t *testing.T) {
	for _, in := range keptVersions {
		for _, kind := range []textKind{textProse, textCode, textFrame} {
			if got := scrubText(in, kind); got != in {
				t.Errorf("kind %d: %q became %q", kind, in, got)
			}
		}
		if GroupsAsShown(in) || GroupingText(in) != oldScrub(in) || scrubText(in, textPath) != scrubText(oldScrub(in), textPath) {
			t.Errorf("%q changes a grouping key", in)
		}
	}
	for in, part := range hiddenAddresses {
		for _, kind := range []textKind{textProse, textCode, textFrame, textPath, textGrouping} {
			if got := scrubText(in, kind); strings.Contains(got, part) {
				t.Errorf("kind %d: %q became %q", kind, in, got)
			}
		}
	}
}

func TestVersionField(t *testing.T) {
	for key, value := range map[string]string{
		"version": "21.0.5.1", "java.version": "21.0.10.0.1", "app_version": "1.2.3.4", "runtimeVersion": "10.0.0.0", "os.version": "11.0.9.1+1-LTS",
		"kernel_version": "6.1.0.23-amd64", "process.runtime.version": "21.0.5.1+11", "browser-version": "143.0.0.0", "script.version": "1.2.3.4", strings.Repeat("a", 56) + ".version": "1.2.3.4",
	} {
		if !VersionField(key, value) {
			t.Errorf("%s = %s is a version", key, value)
		}
	}
	for _, c := range [][2]string{
		{"host", "21.0.5.1"}, {"build", "21.0.5.1"}, {"versions", "21.0.5.1"}, {"conversion", "21.0.5.1"}, {"", "21.0.5.1"}, {"ip_version", "21.0.5.1"}, {"ipVersion", "21.0.5.1"},
		{"address.version", "21.0.5.1"}, {"clientip_version", "21.0.5.1"}, {"ipaddr.version", "21.0.5.1"}, {"remoteAddrVersion", "21.0.5.1"}, {"zip.version", "21.0.5.1"},
		{strings.Repeat("a", 57) + ".version", "21.0.5.1"}, {strings.Repeat("aB", 400<<10) + "Version", "21.0.5.1"}, {"version", "21.0.5.1+" + strings.Repeat("a", 400<<10)}, {"version.host", "21.0.5.1"}, {"version", "192.168.1.5"}, {"version", "172.20.0.1"}, {"version", "169.254.0.1"}, {"version", "21.0.5.1:80"},
		{"version", "21.0.5.0/24"}, {"version", "21.0.5.1 8.8.8.8"}, {"version", "21.0.5.1-8.8.8.8"}, {"version", "john@example.com"}, {"version", "21.0.5.1+1234567"},
		{"version", "from 21.0.5.1"}, {"version", "21.0.5.1.example.com"}, {"version", "1.2.3"}, {"version", "2001:db8::1"},
	} {
		if VersionField(c[0], c[1]) {
			t.Errorf("%s = %s stays", c[0], c[1])
		}
	}
}

// No text around an address brings it through, and grouping keys do not change.
func TestAddressesGoInAnyText(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	pieces := append([]string{"my-app@1.0.0", "1.0.0", "@", ".", " ", ",", "/", ":", "=", "+", "-", "\"", "'", `\`, "(", ")", "%", "x", "7", "ü", "\n", "java.version=", ".NET ", "OpenJDK ", ", Version=", ", Culture=", "@1.0.0", "-rc.1"}, keptVersions...)
	noise := func() string {
		var b strings.Builder
		for range r.Intn(6) {
			b.WriteString(pieces[r.Intn(len(pieces))])
		}
		return b.String()
	}
	email := regexp.MustCompile(`[A-Za-z0-9]@[A-Za-z0-9.-]*\.(?i:com|example)`)
	for range 20_000 {
		s := noise() + "zq9person@" + []string{"mail.example.com", "163.com", "1.0.0.example", "1.0.0-rc.1.com"}[r.Intn(4)] + noise()
		if got := ScrubText(s); strings.Contains(got, "zq9person") || email.MatchString(got) {
			t.Fatalf("%q\n became %q", s, got)
		}
		s = noise() + " 203.0.113.77" + []string{"", " ", ",", ", Culture=", ")", "-"}[r.Intn(6)]
		if strings.HasSuffix(s, " ") {
			s += noise() // no runtime has the major version 203
		}
		if got := ScrubText(s); strings.Contains(got, "203.0.113.77") && !strings.Contains(oldScrub(s), "203.0.113.77") {
			t.Fatalf("%q\n became %q", s, got)
		}
		if GroupingText(s) != oldScrub(s) || GroupsAsShown(s) && ScrubText(s) != GroupingText(s) {
			t.Fatalf("%q groups in another way", s)
		}
	}
}

func FuzzVersions(f *testing.F) {
	f.Add("", "john@1.0.0-rc.xn1.0.0--p1ai")
	for _, s := range keptVersions {
		f.Add(s, "")
	}
	for s := range hiddenAddresses {
		f.Add("", s)
	}
	// What a mail server takes, with a last label of letters.
	email := regexp.MustCompile(`[A-Za-z0-9._%+'-]+@(?:[A-Za-z0-9-]+\.)+[A-Za-z]{2,}(?:[^A-Za-z0-9-]|$)`)
	f.Fuzz(func(t *testing.T, before, after string) {
		s := before + after
		if got := ScrubText(s); email.MatchString(got) {
			t.Fatalf("%q\n became %q", s, got)
		}
		if GroupingText(s) != oldScrub(s) || GroupsAsShown(s) && ScrubText(s) != GroupingText(s) {
			t.Fatalf("%q groups in another way", s)
		}
	})
}

func TestVersionsInAnEvent(t *testing.T) {
	const text = `my-app@1.0.0 on Eclipse Adoptium 21.0.5.1 for john@1.0.0.example.com at 21.0.5.2`
	const want = `my-app@1.0.0 on Eclipse Adoptium 21.0.5.1 for [email] at [ip]`
	raw, _ := json.Marshal(map[string]any{
		"platform": "java", "release": "my-app@1.0.0", "message": text, "transaction": text,
		"exception": map[string]any{"values": []any{map[string]any{"type": "E", "value": text, "stacktrace": map[string]any{"frames": []any{
			map[string]any{"function": "f", "filename": "a.js", "pre_context": []any{text}, "context_line": text, "post_context": []any{text}}}}}}},
		"contexts": map[string]any{
			"runtime": map[string]any{"name": "Eclipse Adoptium", "version": "21.0.5.1", "raw_description": "from 21.0.5.2"},
			"app":     map[string]any{"app_version": "1.2.3.4", "app_name": "21.0.5.2"},
			"os":      map[string]any{"version": "192.168.1.5"}},
		"tags":        map[string]any{"java.version": "21.0.5.1", "peer": "21.0.5.2", "note": text},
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
		"version tag": {body.Tags["java.version"], "21.0.5.1"}, "peer tag": {body.Tags["peer"], "[ip]"}, "version data": {crumb.Data["version"], "21.0.5.1"}, "peer data": {crumb.Data["peer"], "[ip]"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s = %q, want %q", where, c[0], c[1])
		}
	}
	if ex.GroupValue != oldScrub(text) || body.GroupMessage != oldScrub(text) || frame.GroupLine == nil || *frame.GroupLine != oldScrub(text) {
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
