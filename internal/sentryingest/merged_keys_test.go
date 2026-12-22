package sentryingest

import (
	"encoding/json"
	"strings"
	"testing"

	"supermetry/internal/appingest"
)

// The keys were recorded with the grouping code before the scrubber learned to
// mask more. The masked lines and texts are shown, the keys stay.
func TestKeysOfAnonymousFunctionsWithSecrets(t *testing.T) {
	quote := func(s string) string {
		b, _ := json.Marshal(s)
		return string(b)
	}
	frame := func(line string) string {
		return `{"function":"?","filename":"src/a.js","lineno":3,"colno":4,"in_app":true,"context_line":` + quote(line) + `}`
	}
	exception := func(value, frames string) string {
		return `{"exception":[{"type":"E","value":` + quote(value) + `,"stacktrace":{"frames":[` + frames + `]}}]}`
	}
	var many []string
	for range maxFrames {
		many = append(many, `{"function":"f","filename":"src/b.js","in_app":false,"context_line":`+quote(strings.Repeat("a b ", 300)+"$$")+`}`)
	}
	outOfBudget := strings.Join(append([]string{}, many...), ",")
	for i := range maxFrames {
		outOfBudget = strings.Replace(outOfBudget, "$$", strings.Repeat("x", i+1), 1)
	}
	chain := `{"exception":[{"type":"E","value":"v","stacktrace":{"frames":[` + frame("connect(password='hunter2xyz')") + `]}},
{"type":"F","value":"w","stacktrace":{"frames":[` + strings.ReplaceAll(outOfBudget, `"a b `, `"c d `) + `]}}]}`
	for name, c := range map[string]struct{ payload, key, alias string }{
		"line":    {exception("v", frame(`connect("db", password='hunter2xyz')`)), "482cfe6f2d92341fc61c150ca3162e4d205c5661b834320f3189db6ea2375021", "606f7e262307dbd837a71f07bb0790bf4f4728628557af1778acff6c6cadb1a1"},
		"methods": {exception("v", frame(`Cart::add(a::b, token)`)), "6d3fc4dbc5b6a17d3422fa5f459872b0b1ba6acb4b2a3f0c448319a97aa5efcc", "606f7e262307dbd837a71f07bb0790bf4f4728628557af1778acff6c6cadb1a1"},
		"message": {`{"message":"bad","threads":[{"id":1,"crashed":true,"stacktrace":{"frames":[` + frame(`password: 'hunter2xyz'`) + `]}}]}`, "d3f285e6dbf0814c54abe84801384f0d50687593c08d8aa9dd2329d589fe9616", "502330995a6df7fe58a9569d2820c2d55b65644e457ebfd65cb1a3ce412b9c03"},
		"text":    {exception(`login failed: password='hunter2xyz'`, `{"function":"?","filename":"a.min.js","lineno":1,"colno":999,"in_app":true}`), "59501ca649ae4a2ce331ce7aa38368d6f6b5d08e0f32dbad7f880bbb9804f930", "cdcd6037086953d278de9daea6e4284b04bc03afa6306430df4776e0a32743e1"},
		"thread":  {`{"exception":[{"type":"E","value":"{\"api_key\":\"hunter2xyz\"}"}],"threads":[{"id":1,"current":true,"stacktrace":{"frames":[` + frame(`run()`) + `]}}]}`, "17615358a029366b5273a3afde35cbbf1362b9da679d626a9cb1732bafce5095", "54ffaf4c8d88aaebfaf13759b67cc6a8746a16d68d1fe7d2116dc8f24ac51709"},
		"chain":   {chain, "ffa19805f4e849ae672a67b64b7e10f2daf1120ca066e063b779012ab3e6b8f3", "8728358f3890fef90f96401508ef3c9f324b7baa04fb4bc8b9ae30845f002447"},
		"in a key": {`{"exception":[{"type":"E","value":"v","stacktrace":{"frames":[{"function":"?","filename":"src/a.js","lineno":3,"in_app":true,
"pre_context":["k = ` + "`" + `-----BEGIN PRIVATE KEY-----"],"context_line":"short line"}]}}]}`, "ee1d7e5ab8d7ab95ba7400eb0f44cc4df6298c00882aa997f3573cee1f3864ef", "606f7e262307dbd837a71f07bb0790bf4f4728628557af1778acff6c6cadb1a1"},
	} {
		ev, body := normalise(t, c.payload)
		applyRow(&ev, body.Row)
		if ev.GroupingVersion != appingest.GroupingVersionV3 || ev.Fingerprint != c.key || ev.GroupingAlias != c.alias {
			t.Errorf("%s %d %q, %q", name, ev.GroupingVersion, ev.Fingerprint, ev.GroupingAlias)
		}
		if js := dumpAll(t, ev, body); strings.Contains(js, "hunter2xyz") {
			t.Errorf("%s stored: %s", name, js)
		}
	}
}

// The same for a source line that only the source map has.
func TestKeyOfAMappedLineWithASecret(t *testing.T) {
	v := loadVite(t)
	store, blobs := newFakeArtifacts(), newMemBlobs()
	blobs.files["k"] = []byte(`{"version":3,"sources":["src/a.js"],"names":[],"sourcesContent":["login(password='hunter2xyz')"],"mappings":"AAAA"}`)
	store.addDebug(42, v.debugID, "k")
	s, col := newSymb(t, store, blobs)
	ev, body := normalise(t, `{"platform":"javascript","exception":[{"type":"E","stacktrace":{"frames":[{"abs_path":"https://x.test/a.js","function":"?","lineno":1,"colno":1,"in_app":true}]}}],
"debug_meta":{"images":[{"type":"sourcemap","code_file":"https://x.test/a.js","debug_id":"`+v.debugID+`"}]}}`)
	applyRow(&ev, body.Row)
	s.Submit(ev, body, nil)
	got, out := col.wait(t)
	if want := "deecfe5dcb53ec993a45fab73468f64088d253b75617a710276c4070fd23aba5"; got.Symbolication != "ok" || got.Fingerprint != want {
		t.Errorf("mapped %s %q", got.Symbolication, got.Fingerprint)
	}
	if line := out.Exceptions[0].Frames[0].ContextLine; line != "login(password='[token]')" {
		t.Errorf("shown line %q", line)
	}
}
