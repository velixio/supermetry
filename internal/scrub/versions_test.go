package scrub

import (
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"testing"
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
	`my-app@1.0.5 2024-10-15 12:30:45`, `my-app@1.2.3-2024-10-15`, `my-app@1.0.5 99 bottles`, `OpenJDK 21.0.5.1 2024-10-15`, `at f (react@18.2.0:12:5)`, `7zip@23.1.4`,
}

// longNumbers are texts in which a version touches a number that is not part of it. The
// result is that of a scrubber that knows no versions.
var longNumbers = map[string]string{
	`my-app@1.0.5 4111 1111 1111 1111`:               `[email] [card]`,
	`my-app@1.0.5 4111-1111-1111-1111`:               `[email] [card]`,
	`my-app@1.0.5 4111111111111111`:                  `[email] [card]`,
	`pay@2.3.1 3782 822463 10005`:                    `[email] [card]`,
	`pay@2.3.1-rc.7 3782 822463 10005`:               `[email] [card]`,
	`paid with OpenJDK 21.0.5.1 4111 1111 1111 1111`: `paid with OpenJDK [ip] [card]`,
	`java.version=21.0.5.1 4111-1111-1111-1111`:      `java.version=[ip] [card]`,
	`java.version=21.0.5.1 - 4111-1111-1111-1111`:    `java.version=21.0.5.1 - [card]`,
	`my-app@1.2.3-4111-1111-1111-1111`:               `[email]`,
	`my-app@1.2.3-rc-4111-1111-1111-1111`:            `[email]`,
	`x-4111-1111-1111-1111@1.2.3`:                    `[email]`,
	`my-app@1.2.3-664-123-4567`:                      `[email]`,
	`tel-555-123-4567@1.2.3`:                         `[email]`,
	`(555) 996-3575.pay@1.2.3`:                       `(555) [email]`,
	`4111 1111 1111 1111 12@1.0.5`:                   `[card] [email]`,
	`AT61 1904 3002 3457 3201@1.0.5`:                 `AT61 1904 3002 3457 [email]`,
	`my-app@1.0.5::2001:db8:1:1:1:1:1`:               `[email][ip]`,
	`my-app@1.0.5-4.8.8.8.8`:                         `[email]`,
	`my-app@1.0.5-AKIAABCDEFGH1JKLMNOP`:              `[email][token]`,
	`xAKIAABCDEFGH1JKLMNOP@1.0.5`:                    `[email]`,
	`pay@1.0.5-beta-0664-064 8789`:                   `[email] 8789`,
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
		for _, kind := range []Kind{Prose, Code, Frame} {
			if got := Text(in, kind); got != in {
				t.Errorf("kind %d: %q became %q", kind, in, got)
			}
		}
		if GroupsAsShown(in) || Text(in, Grouping) != oldScrub(in) || Text(in, Path) != Text(oldScrub(in), Path) {
			t.Errorf("%q changes a grouping key", in)
		}
	}
	for in, part := range hiddenAddresses {
		for _, kind := range []Kind{Prose, Code, Frame, Path, Grouping} {
			if got := Text(in, kind); strings.Contains(got, part) {
				t.Errorf("kind %d: %q became %q", kind, in, got)
			}
		}
	}
}

func TestLongNumbersNextToVersions(t *testing.T) {
	for in, want := range longNumbers {
		for _, kind := range []Kind{Prose, Code} {
			if got := Text(in, kind); got != want {
				t.Errorf("kind %d: %q became %q, want %q", kind, in, got, want)
			}
		}
		if Text(in, Grouping) != oldScrub(in) || GroupsAsShown(in) && Text(in, Prose) != Text(in, Grouping) {
			t.Errorf("%q changes a grouping key", in)
		}
	}
	for _, value := range []string{"21.0.5.1 4111 1111 1111 1111", "21.0.5.1-4111-1111-1111-1111", "21.0.5.4-111-1111-1111-1111", "21.0.5.1-664-123-4567"} {
		if VersionField("java.version", value) {
			t.Errorf("%s stays", value)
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
		if got := Text(s, Prose); strings.Contains(got, "zq9person") || email.MatchString(got) {
			t.Fatalf("%q\n became %q", s, got)
		}
		s = noise() + " 203.0.113.77" + []string{"", " ", ",", ", Culture=", ")", "-"}[r.Intn(6)]
		if strings.HasSuffix(s, " ") {
			s += noise() // no runtime has the major version 203
		}
		if got := Text(s, Prose); strings.Contains(got, "203.0.113.77") && !strings.Contains(oldScrub(s), "203.0.113.77") {
			t.Fatalf("%q\n became %q", s, got)
		}
		if Text(s, Grouping) != oldScrub(s) || GroupsAsShown(s) && Text(s, Prose) != Text(s, Grouping) {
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
		if got := Text(s, Prose); email.MatchString(got) {
			t.Fatalf("%q\n became %q", s, got)
		}
		if Text(s, Grouping) != oldScrub(s) || GroupsAsShown(s) && Text(s, Prose) != Text(s, Grouping) {
			t.Fatalf("%q groups in another way", s)
		}
	})
}

// The name of a secret counts before that of a version.
func TestVersionTags(t *testing.T) {
	for name, want := range map[string]string{"java.version": "21.0.5.1", "peer": "[ip]", "token": "[token]", "password.app": "[token]"} {
		if got := Tag(name, "21.0.5.1", 200); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestVersionWorkIsLinear(t *testing.T) {
	for _, unit := range []string{"a@1.0.5:,", "a@1.0.5:1", "a@1.0.5::1,", "a@1.0.5-", "a@1.0.5 4111 ", "java.version=21.0.5.1:,", "OpenJDK 21.0.5.1 4111 "} {
		for _, kind := range []Kind{Prose, Code} {
			checkLinear(t, fmt.Sprintf("kind %d, %q", kind, unit), unit, func(text string) { Text(text, kind) })
		}
	}
}
