package attrs_test

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"testing"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"supermetry/internal/otlpingest/attrs"
	"supermetry/internal/sentryingest"
)

func sensitive(k string) bool {
	k = strings.ToLower(k)
	return strings.Contains(k, "token") || k == "authorization"
}

func scrub(s string) string { return strings.ReplaceAll(s, "jane@example.com", "[email]") }

func TestLogCapsCountSizeAndKeys(t *testing.T) {
	cfg := attrs.Logs(scrub, sensitive)
	set := cfg.NewSet()
	for i := 0; i < 40; i++ {
		set.Add(fmt.Sprintf("k%02d", i), "v")
	}
	set.Add(strings.Repeat("k", 129), "too long a key")
	got, dropped := set.Finish()
	if len(got) != 32 || dropped != 8 {
		t.Fatalf("kept %d dropped %d, want 32 and 8", len(got), dropped)
	}
	// Sorted-key order: k00..k31 survive.
	if _, ok := got["k31"]; !ok {
		t.Error("k31 dropped")
	}
	if _, ok := got["k32"]; ok {
		t.Error("k32 kept")
	}

	set = cfg.NewSet()
	set.Add("big", strings.Repeat("é", 2000)) // 4000 bytes
	got, _ = set.Finish()
	if v := got["big"].(string); len(v) != 1024 || v[len(v)-2:] != "éé"[:2] {
		t.Errorf("value length %d, want 1024 cut on a rune boundary", len(v))
	}
}

func TestLogEncodedSizeCap(t *testing.T) {
	cfg := attrs.Logs(nil, nil)
	set := cfg.NewSet()
	for i := 0; i < 8; i++ {
		set.Add(fmt.Sprintf("a%d", i), strings.Repeat("x", 1000))
	}
	got, dropped := set.Finish()
	// Each pair encodes to 1008 bytes: 4 fit in 4,096, the other 4 are dropped
	// in sorted-key order.
	if len(got) != 4 || dropped != 4 {
		t.Fatalf("kept %d dropped %d, want 4 and 4", len(got), dropped)
	}
	for _, k := range []string{"a0", "a1", "a2", "a3"} {
		if _, ok := got[k]; !ok {
			t.Errorf("%s dropped", k)
		}
	}
}

func TestPrivacyKeyRules(t *testing.T) {
	cfg := attrs.Logs(scrub, sensitive)
	set := cfg.NewSet()
	for _, k := range []string{"client.address", "net.peer.ip", "net.sock.peer.addr", "http.client_ip", "source.address",
		"user.email", "user.name", "user.full_name", "enduser.role", "enduser.scope", "api_token", "Authorization"} {
		set.Add(k, "x")
	}
	set.Add("enduser.id", "e-9")
	set.Add("http.route", "/pay")
	got, _ := set.Finish()
	if len(got) != 1 || got["http.route"] != "/pay" {
		t.Fatalf("attributes = %v, want only http.route", got)
	}
	if set.UserID() != "e-9" {
		t.Errorf("user id = %q", set.UserID())
	}
	set = cfg.NewSet()
	set.Add("user.id", int64(42))
	if got, _ := set.Finish(); len(got) != 0 || set.UserID() != "42" {
		t.Errorf("user.id: attributes %v id %q", got, set.UserID())
	}
}

// The list of secrets takes a name apart where a capital starts a new word.
func TestNamesOfSecretsAreReadAsWritten(t *testing.T) {
	cfg := attrs.Metrics(sentryingest.IsSensitiveKey)
	for name, dropped := range map[string]bool{"accessKeyId": true, "privateKeyPem": true, "APIkey": true, "Authorization": true, "publicKeyId": false, "cacheKey": false} {
		if got := cfg.KeyDropped(name); got != dropped {
			t.Errorf("%s: dropped %t, want %t", name, got, dropped)
		}
	}
}

func TestNULAndInvalidUTF8Stripped(t *testing.T) {
	cfg := attrs.Logs(nil, nil)
	set := cfg.NewSet()
	set.Add("k\x00ey", "va\x00lue\xff")
	set.Add("arr", []any{"a\x00b", map[string]any{"c\x00": "d"}})
	got, _ := set.Finish()
	if got["key"] != "value�" {
		t.Errorf("value = %q", got["key"])
	}
	if got["arr"] != `["ab",{"c":"d"}]` {
		t.Errorf("array = %q", got["arr"])
	}
	if s, cut := cfg.Text("a\x00b", 10); s != "ab" || cut {
		t.Errorf("text = %q cut=%v", s, cut)
	}
	if s, cut := cfg.Text(strings.Repeat("é", 10), 5); s != "éé" || !cut {
		t.Errorf("text = %q cut=%v, want a cut on a rune boundary", s, cut)
	}
}

func TestComplexValuesJSONEncodedAndCut(t *testing.T) {
	cfg := attrs.Logs(nil, nil)
	set := cfg.NewSet()
	set.Add("m", map[string]any{"a": int64(1), "b": []any{true, "x"}})
	long := make([]any, 400)
	for i := range long {
		long[i] = "abcdefgh"
	}
	set.Add("long", long)
	got, _ := set.Finish()
	if got["m"] != `{"a":1,"b":[true,"x"]}` {
		t.Errorf("m = %q", got["m"])
	}
	if len(got["long"].(string)) != 1024 {
		t.Errorf("long = %d bytes, want 1024", len(got["long"].(string)))
	}
}

func TestMetricRulesStringifyAndSkipComplex(t *testing.T) {
	cfg := attrs.Metrics(sensitive)
	set := cfg.NewSet()
	set.AddOTLP([]*commonpb.KeyValue{
		{Key: "n", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 7}}},
		{Key: "b", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}},
		{Key: "arr", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{}}}},
		{Key: "long", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strings.Repeat("z", 300)}}},
		{Key: "user.id", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "u"}}},
	})
	got, dropped := set.Finish()
	m := attrs.Strings(got)
	if dropped != 0 || len(m) != 3 || m["n"] != "7" || m["b"] != "true" || len(m["long"]) != 256 {
		t.Fatalf("attributes = %v dropped %d", m, dropped)
	}
	// 20 keys over the cap of 16.
	set = cfg.NewSet()
	for i := 0; i < 20; i++ {
		set.Add(fmt.Sprintf("k%02d", i), "v")
	}
	if got, dropped := set.Finish(); len(got) != 16 || dropped != 4 {
		t.Fatalf("kept %d dropped %d", len(got), dropped)
	}
}

// A secret that a long text is cut in is not kept, wherever the cut falls and
// however little is left of the text before it.
func TestLongTextHidesCutSecrets(t *testing.T) {
	email := regexp.MustCompile(`[a-z0-9]+@[a-z]+\.com`)
	key := regexp.MustCompile(`(?s)BEGIN.*?END`)
	cfg := attrs.Logs(func(s string) string {
		s = s[:min(len(s), 64<<10)] // like the real one
		return key.ReplaceAllString(email.ReplaceAllString(s, "#"), "#")
	}, nil)
	for _, before := range []string{"a", strings.Repeat("z", 9000) + "@x.com "} {
		for shift := range 40 {
			for _, secret := range []string{"hunter2@example.com ", "BEGIN " + strings.Repeat("hunter2 ", 900) + "END "} {
				s := strings.Repeat(before, 70_000/len(before)+1)[:64<<10-shift] + secret + strings.Repeat("tail ", 9000)
				set := cfg.NewSet()
				set.Add("text", s)
				set.Add("nested", map[string]any{"a": []any{s, s}})
				m, _ := set.Finish()
				body, cut := cfg.Text(s, attrs.LogMaxBody)
				nested, _ := cfg.Text(attrs.EncodeValue([]any{s}), attrs.LogMaxBody)
				for _, got := range []string{body, nested, m["text"].(string), m["nested"].(string)} {
					if strings.Contains(got, "hunter") || strings.Contains(got, "BEGIN") || !cut {
						t.Fatalf("shift %d: %q, cut %v", shift, got[max(0, len(got)-80):], cut)
					}
				}
			}
		}
	}
}

// Nested values are encoded like json.Marshal does.
func TestEncodeValueIsJSON(t *testing.T) {
	for _, v := range []any{
		[]any{}, map[string]any{}, []any{nil, true, int64(-3), 1e21, 0.1, "<é\u2028\n", []any{map[string]any{}}},
		map[string]any{"b": "x", "a<": []any{1.5}, "": nil, "c": map[string]any{"z": 1, "y": "&"}},
	} {
		want, _ := json.Marshal(v)
		if got := attrs.EncodeValue(v); got != string(want) {
			t.Errorf("%s, want %s", got, want)
		}
	}
	if got := attrs.EncodeValue([]any{"a\x00b\xff"}); got != `["ab�"]` {
		t.Errorf("%q", got)
	}
	if got := attrs.EncodeValue([]any{math.NaN()}); got != "" {
		t.Errorf("%q", got)
	}
	long := []any{map[string]any{"b": strings.Repeat("<", 70_000), "a": strings.Repeat("x", 30_000), "c": 1}}
	want, _ := json.Marshal(long)
	if got := attrs.EncodeValue(long); len(got) <= 64<<10 || got[:64<<10] != string(want[:64<<10]) {
		t.Errorf("a long value differs, %d bytes", len(got))
	}
}
