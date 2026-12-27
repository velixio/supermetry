package sentryingest

import (
	"bytes"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"supermetry/internal/sites"
)

const dialogQuery = "?dsn=https://" + fdKey + "@example.test/42&eventId=AAAAAAAA-AAAA-AAAA-AAAA-AAAAAAAAAAAA"

func TestDialogScript(t *testing.T) {
	e := newStubEnv(t)
	hostile := url.QueryEscape("</script><img src=x onerror=alert(1)>\u2028")
	get := func(query string) string {
		t.Helper()
		w := e.do(httptest.NewRequest("GET", DialogPath+query, nil))
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/javascript") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("script: %d %v", w.Code, w.Header())
		}
		return w.Body.String()
	}
	script := get(dialogQuery)
	if get(dialogQuery+"&title="+hostile+"&lang="+hostile+"&email="+hostile) != script || strings.Contains(script, fdKey) {
		t.Error("query values reflected into script source")
	}
	if !strings.Contains(get(dialogQuery+"&lang=de-DE"), "Bericht senden") || !strings.Contains(script, "Send report") {
		t.Error("missing localized defaults")
	}
}

func TestDialogAccess(t *testing.T) {
	e := newStubEnv(t, sites.DSNKey{PublicKey: fdKey, AllowedOrigins: []string{"https://shop.example"}})
	sink := &feedbackSink{}
	e.h.WithFeedback(sink)
	for _, method := range []string{"GET", "POST", "OPTIONS"} {
		for _, tc := range []struct {
			query, origin string
			code          int
		}{
			{"", "", 401},
			{strings.Replace(dialogQuery, fdKey+"@", "", 1), "", 401},
			{strings.Replace(dialogQuery, fdKey, fdOtherKey, 1), "", 401},
			{dialogQuery + "&sentry_key=" + fdOtherKey, "", 401},
			{dialogQuery, "https://other.example", 403},
			{strings.Split(dialogQuery, "&")[0], "", 400},
		} {
			r := httptest.NewRequest(method, DialogPath+tc.query, strings.NewReader("comments=oops"))
			r.Header.Set("Origin", tc.origin)
			if w := e.do(r); w.Code != tc.code {
				t.Errorf("%s got %d, want %d", method, w.Code, tc.code)
			}
		}
	}
	if len(sink.items) != 0 {
		t.Error("refused report queued")
	}
}

func TestDialogQueuesScrubbedFeedbackForUnknownEvent(t *testing.T) {
	const origin = "https://shop.example"
	e := newStubEnv(t, sites.DSNKey{PublicKey: fdKey, AllowedOrigins: []string{origin}})
	e.reg.sites[fdSite].App.HashSecret = feedbackSite.App.HashSecret
	sink := &feedbackSink{}
	e.h.WithFeedback(sink)
	body := "name=Jane&email=Jane%40example.org&comments=Crash+for+jane%40example.org&user=Jane&url=/private"
	w := e.do(post(DialogPath, dialogQuery, body, map[string]string{"Origin": origin, "Content-Type": "application/x-www-form-urlencoded;charset=UTF-8"}))
	if w.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != origin || len(sink.items) != 1 {
		t.Fatalf("status %d, reports %d", w.Code, len(sink.items))
	}
	it := sink.items[0]
	if it.SiteID != fdSite || it.EventID != strings.Repeat("a", 32) || it.Message != "Crash for [email]" || it.URL != "" || it.UserHash != nil ||
		!bytes.Equal(it.EmailHash, HashUser(feedbackSite.App.HashSecret, "email:jane@example.org")) {
		t.Error("wrong report or privacy treatment")
	}
}

func TestDialogLimits(t *testing.T) {
	e := newStubEnv(t)
	sink := &feedbackSink{}
	e.h.WithFeedback(sink)
	send := func(body string, status int) {
		t.Helper()
		if w := e.do(post(DialogPath, dialogQuery, body, nil)); w.Code != status {
			t.Fatalf("got %d, want %d", w.Code, status)
		}
	}
	send("comments="+strings.Repeat("x", MaxFeedbackBytes), 413)
	send("comments=++", 400)
	send("comments=%xx", 400)
	e.h.bodyMem = newBodyBudget(1)
	send("comments=test", 503)
	e.h.bodyMem = newBodyBudget(DefaultBodyBudget)
	sink.full = true
	send("comments=test", 503)
	sink.full = false
	e.h.WithSpikeLimit(1)
	send("comments=test", 200)
	send("comments=test", 429)
	if len(sink.items) != 1 || e.h.bodyMem.used.Load() != 0 {
		t.Fatal("unexpected queue size or outstanding body lease")
	}
	e.h.WithIPLimit(1)
	for range ipBurst {
		if e.do(httptest.NewRequest("GET", DialogPath+dialogQuery, nil)).Code != 200 {
			t.Fatal("script load failed")
		}
	}
	if w := e.do(post(fdPath, fdQuery, feedbackEnvelope, nil)); w.Code != 429 || w.Header().Get("X-Sentry-Rate-Limits") != ipLimits {
		t.Error("script did not share client limit with envelopes")
	}
}
