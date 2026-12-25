package scrub

import (
	"math/rand"
	"strings"
	"testing"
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
		for name, kind := range map[string]Kind{"text": Prose, "code": Code} {
			want := code
			if w, ok := inText[in]; ok && kind == Prose {
				want = w
			}
			got := Text(in, kind)
			if got != want || strings.Contains(got, v) {
				t.Errorf("%s: %s\n got %s\nwant %s", name, in, got, want)
			}
			if again := Text(got, kind); again != got {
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
		if got := Text(in, Prose); got != want {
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
		if got := Text(in, Code); got != want {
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
		if got := Text(in, Code); got != in {
			t.Errorf("%s\n became %s", in, got)
		}
	}
}

// oldScrub is the scrubber as it was up to v0.1.37, without maskSecrets and
// without the checks that skip a pattern.
func oldScrub(s string) string {
	if len(s) > MaxInput {
		s = CutUTF8(s, MaxInput)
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
		if got, want := Text(s, Grouping), oldScrub(s); got != want {
			t.Fatalf("%q\n got %q\nwant %q", s, got, want)
		}
		if GroupsAsShown(s) && Text(s, Prose) != Text(s, Grouping) {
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
		if !strings.Contains(oldScrub(s), "zq9secretvalue") && strings.Contains(Text(s, Prose), "zq9secretvalue") {
			t.Fatalf("%q\n became %q", s, Text(s, Prose))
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
				if got := Text(in, Code); strings.Contains(got, core) {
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
		if got := Text(in, Code); got != want {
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
		if !strings.Contains(oldScrub(in), "zqsecretvalue") && strings.Contains(Text(in, Code), "zqsecretvalue") {
			t.Fatalf("%s\n became %s", in, Text(in, Code))
		}
	}
}

func TestValuesWithoutLettersStay(t *testing.T) {
	for _, in := range []string{`[token]: "a" b`, `Unexpected token: '}'`, `Unexpected token: }`, `Unexpected token: "."`, `unknown method Auth::login()`, `App\Cart::add(3) failed`, `a::b and tokio::runtime::task`} {
		if got := Text(in, Prose); got != in {
			t.Errorf("%s\n became %s", in, got)
		}
	}
	for in, want := range map[string]string{
		"from 2001:db8::1, port": "from [ip], port", "[fe80::1%eth0]:80": "[[ip]%eth0]:80",
		"2001:db8:0:0:0:0:2:1": "[ip]", "::ffff:c000:201": "[ip]", "auth::abc9def": "auth=[token]",
	} {
		if got := Text(in, Prose); got != want {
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
		l := SourceLines{Clip: func(s string) string { return Text(s, Code) }}
		var out []string
		for _, line := range c.in {
			out = append(out, l.Scrub(line))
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

func TestMaskSecretsWorkIsLinear(t *testing.T) {
	for name, unit := range map[string]string{
		"names":        "secret:",
		"values":       "password=x1y2z3 ",
		"calls":        `f("token","x")`,
		"open strings": `"token: '`,
		"quoted names": `"secret":`,
	} {
		checkLinear(t, name, unit, func(text string) { maskSecrets("a.b.c="+text+";", true) })
	}
}
