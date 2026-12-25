package oidc

import (
	"context"
	"strings"
	"testing"
	"time"
)

func fuzzProvider(t testing.TB) *Provider {
	return newProvider(t, Options{
		Issuer: "https://id.example", ClientID: "c", ClientSecret: "s", RedirectURL: "https://app.example/cb", MasterKey: masterKey,
		now: func() time.Time { return time.Unix(1_800_000_000, 0) },
	})
}

func FuzzMetadata(f *testing.F) {
	f.Add([]byte(`{"issuer":"https://id.example","authorization_endpoint":"https://id.example/a","token_endpoint":"https://id.example/t","jwks_uri":"https://id.example/k"}`))
	f.Add([]byte(`{"issuer":"https://id.example/"}`))
	p := fuzzProvider(f)
	f.Fuzz(func(t *testing.T, body []byte) {
		result, class, _ := p.parseMetadata(body)
		if (result == nil) == (class == "") {
			t.Fatal("neither a result nor a reason")
		}
		if result == nil {
			return
		}
		for _, address := range []string{result.authorization.String(), result.token, result.keys} {
			if !strings.HasPrefix(strings.ToLower(address), "https://") {
				t.Fatalf("accepted address %q", address)
			}
		}
	})
}

func FuzzKeys(f *testing.F) {
	f.Add([]byte(`{"keys":[{"kty":"EC","crv":"P-256","kid":"a","x":"MKBCTNIcKUSDii11ySs3526iDZ8AiTo7Tu6KPAqv7D4","y":"4Etl6SRW2YiLUrN5vfvVHuhp7x8PxltmWWlbbM4IFyM"}]}`))
	f.Add([]byte(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":"11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo"}]}`))
	f.Add([]byte(`{"keys":[{"kty":"RSA","n":"AQAB","e":"AQAB"}]}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		for _, key := range parseKeys(body, decodeKey) {
			if !usableKey(key.Key) {
				t.Fatalf("returned a key of type %T", key.Key)
			}
		}
	})
}

func FuzzClaims(f *testing.F) {
	f.Add([]byte(`{"iss":"https://id.example","sub":"a","aud":["c","d"],"azp":"c","nonce":"n","iat":1800000000,"exp":1800000300,"email":"a@b"}`))
	f.Add([]byte(`{"aud":null,"exp":1e400,"email_verified":"true"}`))
	p := fuzzProvider(f)
	f.Fuzz(func(t *testing.T, payload []byte) {
		c, err := p.checkClaims(payload, "n")
		if err != nil {
			return
		}
		if c.Issuer != "https://id.example" || c.Nonce != "n" || !validSubject(c.Subject) {
			t.Fatalf("accepted %q", payload)
		}
		if name := cleanName(c.Name.value); len([]rune(name)) > maxName || strings.ContainsAny(name, "\r\n") {
			t.Fatalf("name %q", name)
		}
	})
}

func FuzzToken(f *testing.F) {
	const key = `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo"}]}`
	p := fuzzProvider(f)
	p.opts.resolver = resolver{} // the reload after an unknown signature fails
	p.keys.value, p.keys.loadedAt = keySet{url: "https://id.example/k", keys: parseKeys([]byte(key), decodeKey)}, p.opts.now()
	provider := &metadata{keys: "https://id.example/k", algorithms: signingAlgorithms}
	f.Add("eyJhbGciOiJFZERTQSJ9.e30.AAAA")
	f.Add("eyJhbGciOiJub25lIn0.e30.")
	f.Fuzz(func(t *testing.T, raw string) {
		if _, err := p.verify(context.Background(), provider, raw, "n"); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	})
}

func FuzzResponse(f *testing.F) {
	f.Add("code=a&state=b&iss=c", "cookie")
	f.Add("error=access_denied&state=b", "")
	p := fuzzProvider(f)
	f.Fuzz(func(t *testing.T, query, cookie string) {
		if result, err := parseResponse(query); err == nil && (result.state == "" || (result.code == "") == (result.failure == "")) {
			t.Fatalf("accepted %q", query)
		}
		if _, err := p.openLogin(cookie); err == nil {
			t.Fatalf("accepted cookie %q", cookie)
		}
	})
}

func FuzzLocalPath(f *testing.F) {
	for _, seed := range []string{"/a?b#c", "//a", `/\a`, "/%2e./a", "/..//a"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, next string) {
		if !LocalPath(next) {
			return
		}
		// What a browser sees after it drops tabs and line breaks and turns
		// backslashes around.
		seen := strings.NewReplacer("\t", "", "\n", "", "\r", "", `\`, "/").Replace(next)
		if !strings.HasPrefix(seen, "/") || strings.HasPrefix(seen, "//") {
			t.Fatalf("accepted %q", next)
		}
	})
}
