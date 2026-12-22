package sentryingest

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/apprules"
)

// Every value is "hunter2xyz" or listed: it must not survive.
func TestSecretValuesAreMasked(t *testing.T) {
	const v = "hunter2xyz"
	both := map[string]string{
		`password='hunter2xyz'`:                                                    `password='[token]'`,
		`password = "hunter2xyz"`:                                                  `password = "[token]"`,
		"passwd: `hunter2xyz`":                                                     "passwd: `[token]`",
		`{"api_key": "hunter2xyz", "a": "b"}`:                                      `{"api_key": "[token]", "a": "b"}`,
		`{"password":"hunter2xyz","user":"x"}`:                                     `{"password":"[token]","user":"x"}`,
		`"{\"password\":\"hunter2xyz\",\"a\":1}"`:                                  `"{\"password\":\"[token]\",\"a\":1}"`,
		`{'secret': 'hunter2xyz'}`:                                                 `{'secret': '[token]'}`,
		`apiKey: 'hunter2xyz',`:                                                    `apiKey: '[token]',`,
		`DB_PASSWORD=hunter2xyz`:                                                   `DB_PASSWORD=[token]`,
		`export AWS_SECRET_ACCESS_KEY="hunter2xyz"`:                                `export AWS_SECRET_ACCESS_KEY="[token]"`,
		`https://x.test/a?api_key=hunter2xyz&b=1`:                                  `https://x.test/a?api_key=[token]&b=1`,
		`https://x.test/a?b=1&access_token=hunter2xyz`:                             `https://x.test/a?b=1&access_token=[token]`,
		`db_password: hunter2xyz`:                                                  `db_password: [token]`,
		`userPassword="hunter2xyz"`:                                                `userPassword="[token]"`,
		`config["client_secret"] = "hunter2xyz"`:                                   `config["client_secret"] = "[token]"`,
		`password=f"hunter2xyz"`:                                                   `password=f"[token]"`,
		`password=b'hunter2xyz'`:                                                   `password=b'[token]'`,
		`const token: string = "hunter2xyz"`:                                       `const token: string = "[token]"`,
		`password := "hunter2xyz"`:                                                 `password := "[token]"`,
		`'password' => 'hunter2xyz'`:                                               `'password' => '[token]'`,
		`if password == "hunter2xyz" {`:                                            `if password == "[token]" {`,
		`headers.set("Authorization", "hunter2xyz")`:                               `headers.set("Authorization", "[token]")`,
		`os.getenv("DB_PASSWORD", "hunter2xyz")`:                                   `os.getenv("DB_PASSWORD", "[token]")`,
		`process.env.DB_PASSWORD || "hunter2xyz"`:                                  `process.env.DB_PASSWORD || "[token]"`,
		`"cookie": "sid=hunter2xyz; a=b"`:                                          `"cookie": "[token]"`,
		`password="it\"s hunter2xyz"`:                                              `password="[token]"`,
		`password="""hunter2xyz"""`:                                                `password="[token]"""`,
		`password="hunter2xyz and no end`:                                          `password="[token]`,
		`password: ["hunter2xyz", "b"]`:                                            `password: ["[token]", "[token]"]`,
		`"private_key": "-----BEGIN PRIVATE KEY-----\nAB"`:                         `"private_key": "[token]`, // to the end: the key is not closed
		"key -----BEGIN RSA PRIVATE KEY-----\nAB\n-----END RSA PRIVATE KEY----- x": "key [token] x",
	}
	// Source code in a message: masked too, but the pair rule rewrites it.
	inText := map[string]string{
		`const token: string = "hunter2xyz"`: `const token=[token] = "[token]"`,
		`password=f"hunter2xyz"`:             `password=[token]"[token]"`,
		`password=b'hunter2xyz'`:             `password=[token]'[token]'`,
		"passwd: `hunter2xyz`":               "passwd=[token]",
	}
	for in, code := range both {
		for name, kind := range map[string]textKind{"text": textProse, "code": textCode} {
			want := code
			if w, ok := inText[in]; ok && kind == textProse {
				want = w
			}
			got := scrubText(in, kind)
			if got != want || strings.Contains(got, v) {
				t.Errorf("%s: %s\n got %s\nwant %s", name, in, got, want)
			}
			if again := scrubText(got, kind); again != got {
				t.Errorf("%s: %s is not stable: %s", name, got, again)
			}
		}
	}
	for in, want := range map[string]string{
		`login failed, password: correcthorse`: `login failed, password=[token]`,
		`client_secret=correcthorse rejected`:  `client_secret=[token] rejected`,
		"Cookie: sid=abc; theme=dark\nHost: x": "Cookie: [token]\nHost: x",
		`password = getPassword()`:             `password=[token]`, // not known to be code
		`Unexpected token '}' in JSON`:         `Unexpected token '}' in JSON`,
		`token[0] is missing`:                  `token[0] is missing`,
	} {
		if got := ScrubText(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
	for in, want := range map[string]string{
		`password: hunter2xyz`:                      `password: [token]`,
		`password = env.PW || 'hunter2xyz'`:         `password = env.PW || '[token]'`,
		`password = getPassword() ?? "hunter2xyz";`: `password = getPassword() ?? "[token]";`,
		`mysql --password=hunter2xyz -u root`:       `mysql --password=[token] -u root`,
		`PASSWORD=correcthorse`:                     `PASSWORD=[token]`,
		`login(user, password=hunter2secret)`:       `login(user, password=[token])`,
	} {
		if got := scrubText(in, textCode); got != want {
			t.Errorf("code: %s\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestOrdinaryCodeStaysReadable(t *testing.T) {
	for _, in := range []string{
		`password = getPassword()`,
		`const password = await readPassword(stdin);`,
		`if (token.length > 10) {`,
		`token = tokens[0]`,
		`login(user, password=password)`,
		`login(user, token=user_token2)`,
		`login(user, password=self.password)`,
		`const { token } = req.body;`,
		`token = req.headers.authorization`,
		`password: string;`,
		`password: Optional[str] = None`,
		`token == null || token === undefined`,
		`this.token = token`,
		`apiKey: process.env.API_KEY,`,
		`password="${password}"`,
		"headers: { Authorization: `Bearer ${token}` }",
		`token := r.Header.Get("X-Request")`,
		`cur.execute("select 1 from t where token = %s", (token,))`,
		`fields = ["username", "password", "email"]`,
		`pick(user, ['password', 'token', 'email'])`,
		`label: { password: 'Password' }`,
		`class Tokenizer: tokens = []`,
		`author = "Jane Austen"`,
		`max_tokens: 4096`,
		`return hash(password) == stored`,
		`key: 'cart'`,
		`throw new Error("invalid token")`,
		`token = 0`,
		`cookies: true`,
		`fmt.Errorf("read the secret: %w", err)`,
		`const auto &token = tokens[i];`,
		`if token != ')' {`,
		`throw new Error("invalid password: " + reason)`,
		`log("token=" + token + ", user=" + user)`,
		`fn load<'a>(token: &'a str) -> Secret {`,
		`App\Auth::login($user);`,
		`let t = my_app::token::Token::new(x);`,
		`omit('password', 'token')`,
		`t('password', 'Password')`,
		`validate('password', 'required')`,
		`validate('password', 'required|min:8')`,
		`validate('password', 'min:12')`,
		`hash('password', 'sha256')`,
		`add_column('token', 'varchar(255)')`,
		`add_column('token', 'string64')`,
		`connect('password', 'hunter22', true)`,
		`password=settings.db_password`,
		`self.password = value`,
		`self.db.password = password`,
		`this.db.password = value;`,
		`                password=password`,
		`                password=value,`,
	} {
		if got := scrubText(in, textCode); got != in {
			t.Errorf("%s\n became %s", in, got)
		}
	}
}

// oldScrub is the scrubber as it was up to v0.1.37, without maskSecrets and
// without the checks that skip a pattern.
func oldScrub(s string) string {
	if len(s) > maxScrubInput {
		s = cutUTF8(s, maxScrubInput)
	}
	s = reJWT.ReplaceAllString(s, "[token]")
	s = reBearer.ReplaceAllString(s, "[token]")
	s = reSecretKV.ReplaceAllString(s, "$1=[token]")
	s = rePrefixKey.ReplaceAllString(s, "[token]")
	s = reEmail.ReplaceAllString(s, "[email]")
	s = reUUID.ReplaceAllString(s, "[uuid]")
	s = reHomeUnix.ReplaceAllString(s, "~")
	s = reHomeWin.ReplaceAllString(s, "~")
	s = reIPv4.ReplaceAllString(s, "[ip]")
	s = scrubIPv6(s)
	s = reCard.ReplaceAllStringFunc(s, func(m string) string {
		if luhn(m) {
			return "[card]"
		}
		return m
	})
	s = reLongToken.ReplaceAllStringFunc(s, func(m string) string {
		if strings.ContainsAny(m, "0123456789") && strings.ContainsAny(m, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") {
			return "[token]"
		}
		return m
	})
	return reLongDigit.ReplaceAllString(s, "[num]")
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

func TestGroupingTextIsWhatTheOldScrubberMade(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for range 10_000 {
		s := randomText(r)
		if got, want := GroupingText(s), oldScrub(s); got != want {
			t.Fatalf("%q\n got %q\nwant %q", s, got, want)
		}
		if GroupsAsShown(s) && ScrubText(s) != GroupingText(s) {
			t.Fatalf("%q does not group as shown", s)
		}
	}
}

// The new rules only add: a value the old scrubber hid stays hidden.
func TestScrubTextHidesWhatTheOldScrubberHid(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	for i := range 10_000 {
		s := randomText(r) + []string{"password=", "api_key: ", "TOKEN=", "auth = "}[i%4] + "zq9secretvalue" + randomText(r)
		if strings.Contains(s, "PRIVATE KEY") {
			continue // masked first, which can shorten a long run next to it
		}
		if !strings.Contains(oldScrub(s), "zq9secretvalue") && strings.Contains(ScrubText(s), "zq9secretvalue") {
			t.Fatalf("%q\n became %q", s, ScrubText(s))
		}
	}
}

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
					old.Message = clip(oldScrub(clip(text, 4*maxMessage)), maxMessage)
				} else {
					old.Exceptions = []appingest.Exception{{Type: "E", Value: clip(oldScrub(clip(text, 4*maxExceptionValue)), maxExceptionValue)}}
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
	onScrub = scrubbed
	defer func() { onScrub = nil }()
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

// Text in a string and on a configuration line is data, not code: whatever the
// old scrubber masked there is still masked, in a value of any form.
func TestStringsAndConfigLinesHideWhatTheOldScrubberHid(t *testing.T) {
	const value = "@@"
	lines := []string{
		`conn = "Server=db;User Id=sa;Password=@@;"`,
		`conn = "Server=db;Password=@@;Encrypt=true"`,
		`dsn := "host=db user=app password=@@ dbname=x"`,
		"dsn := `host=db user=app password=@@ dbname=x`",
		`dsn = 'host=db user=app password=@@ dbname=x' # don't`,
		`log.Println("bad", "token: @@", err)`,
		`sh "deploy token=@@"`,
		`x = "it's here: password=@@ and there"`,
		`sys.exit(f"auth = @@")`,
		`raise E("api_key: @@ in " + name)`,
		`conn = "a" + "secret=@@"`,
		`const q = ` + "`" + `host=db password=@@`,
		`  user=app password=@@` + "`" + `;`,
		`"password=@@ user=x", y`,
		`spring.datasource.password=@@`,
		`spring.datasource.password = @@`,
		`password=@@`,
		`password:@@`,
		`export token=@@`,
		`host=db user=app password=@@ dbname=x`,
		`curl -d token=@@ https://x.test`,
		`password: @@`,
	}
	values := []string{
		"correcthorse", "s3cr3t.value9", "abc.def9.ghi", "hunter2xyz", "[hunter2xyz]", "<hunter2xyz>", "{hunter2xyz}", "(hunter2xyz)",
		"${DB:-hunter2xyz}", "***hunter2xyz", "$hunter2xyz", "hunter2$x!", "a/b+hunter2xyz==", "hunter2xyz::ab", "-hunter2xyz", "%hunter2xyz",
	}
	n := 0
	for _, l := range lines {
		for _, v := range values {
			in := strings.ReplaceAll(l, value, v)
			if strings.Contains(oldScrub(in), v) {
				continue
			}
			n++
			for _, core := range []string{v, "hunter2xyz", "correcthorse", "s3cr3t", "def9"} {
				if got := scrubText(in, textCode); strings.Contains(got, core) {
					t.Errorf("%s\n became %s", in, got)
					break
				}
			}
		}
	}
	if n < len(lines)*len(values)*9/10 {
		t.Errorf("only %d cases: the old scrubber did not mask the others", n)
	}
	// Outside of strings, words are variables; what cannot be one is masked.
	for in, want := range map[string]string{
		`login(user, password=correcthorse)`:         `login(user, password=correcthorse)`,
		`db.connect(password=[hunter2xyz])`:          `db.connect(password=[token])`,
		`login(password=s3cr3t.value9)`:              `login(password=[token])`,
		`connect("password", "hunter22")`:            `connect("password", "[token]")`,
		`set('password', 'p4ssw0rd9')`:               `set('password', '[token]')`,
		`eval("set(\"password\", \"hunter22\")")`:    `eval("set(\"password\", \"[token]\")")`,
		`cfg.set( "x").put("db.password", "ab12cd")`: `cfg.set( "x").put("db.password", "[token]")`,
	} {
		if got := scrubText(in, textCode); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

// Random lines of code around a string with a pair in it.
func TestStringsHideWhatTheOldScrubberHidRandom(t *testing.T) {
	r := rand.New(rand.NewSource(4))
	code := []string{"x = ", "f(", ")", ", ", "a.b", "[0]", " + ", "'s'", `"t"`, "return ", "{", "}", "don't ", "password", ".token ", "y: "}
	text := []string{"host=db ", "user=x;", "it is ", "auth ", "a,", "(b) ", "url://h/", "token ", "%s ", "::"}
	pick := func(from []string) string {
		var b strings.Builder
		for range r.Intn(4) {
			b.WriteString(from[r.Intn(len(from))])
		}
		return b.String()
	}
	for i := range 20_000 {
		in := pick(code) + ` "` + pick(text) + " " + []string{"password=", "api_key: ", "TOKEN=", "secret = "}[i%4] + "zqsecretvalue" + []string{"", ";", " and ", ".x9"}[r.Intn(4)] + pick(text) + `" ` + pick(code)
		if !strings.Contains(oldScrub(in), "zqsecretvalue") && strings.Contains(scrubText(in, textCode), "zqsecretvalue") {
			t.Fatalf("%s\n became %s", in, scrubText(in, textCode))
		}
	}
}

func TestValuesWithoutLettersStay(t *testing.T) {
	for _, in := range []string{`[token]: "a" b`, `Unexpected token: '}'`, `Unexpected token: }`, `Unexpected token: "."`, `unknown method Auth::login()`, `App\Cart::add(3) failed`, `a::b and tokio::runtime::task`} {
		if got := ScrubText(in); got != in {
			t.Errorf("%s\n became %s", in, got)
		}
	}
	for in, want := range map[string]string{
		"from 2001:db8::1, port": "from [ip], port", "[fe80::1%eth0]:80": "[[ip]%eth0]:80",
		"2001:db8:0:0:0:0:2:1": "[ip]", "::ffff:c000:201": "[ip]", "auth::abc9def": "auth=[token]",
	} {
		if got := ScrubText(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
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

func TestKeyMarkerMasksOnlyWhileItIsOpen(t *testing.T) {
	const body = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASC"
	for name, c := range map[string]struct {
		in   []string
		kept int // from which line on the lines are as they were
	}{
		"closed string": {[]string{`const HEADER = "-----BEGIN PRIVATE KEY-----";`, `export function wrap(s) {`, `  return s`}, 1},
		"comment":       {[]string{`# after -----BEGIN PRIVATE KEY-----`, `x = 1`, `y()`}, 1},
		"template":      {[]string{"const k = `-----BEGIN PRIVATE KEY-----", body, "ab c=", "`;", "sign(k)"}, 4},
		"triple":        {[]string{`K = """-----BEGIN PRIVATE KEY-----`, body, `short`, `"""`, `sign(K)`}, 4},
		"joined":        {[]string{`k = "-----BEGIN PRIVATE KEY-----\n" +`, `  "` + body + `\n" +`, `  "c2hv\n" +`, `  "-----END PRIVATE KEY-----"`, `sign(k)`}, 4},
		"yaml":          {[]string{`key: |`, `  -----BEGIN RSA PRIVATE KEY-----`, `  Proc-Type: 4,ENCRYPTED`, ``, `  ` + body, `  c2hv`, `other: value`}, 6},
	} {
		l := sourceLines{clip: func(s string) string { return scrubText(s, textCode) }}
		var out []string
		for _, line := range c.in {
			out = append(out, l.scrub(line))
		}
		all := strings.Join(out, "\n")
		for _, bad := range []string{body, "c2hv", "short", "ab c="} {
			if strings.Contains(all, bad) {
				t.Errorf("%s: %s in %s", name, bad, all)
			}
		}
		for i := c.kept; i < len(c.in); i++ {
			if out[i] != c.in[i] {
				t.Errorf("%s: line %d became %s", name, i, out[i])
			}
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

// Four times the text may take about four times as long, not sixteen.
func TestMaskSecretsWorkIsLinear(t *testing.T) {
	for name, unit := range map[string]string{
		"names":        "secret:",
		"values":       "password=x1y2z3 ",
		"calls":        `f("token","x")`,
		"open strings": `"token: '`,
		"quoted names": `"secret":`,
	} {
		line := func(n int) string { return "a.b.c=" + strings.Repeat(unit, n/len(unit)) + ";" }
		best := func(s string) time.Duration {
			least := time.Hour
			for range 7 {
				start := time.Now()
				maskSecrets(s, true)
				least = min(least, time.Since(start))
			}
			return least
		}
		small, big := best(line(16<<10)), best(line(64<<10))
		if big > 9*small && big > 20*time.Millisecond {
			t.Errorf("%s: 16 KiB took %v, 64 KiB %v", name, small, big)
		}
	}
}
