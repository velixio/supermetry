package oidc

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/oidc/oidctest"
	"supermetry/internal/safehttp"
)

var masterKey = bytes.Repeat([]byte("k"), 32)

func options(fake *oidctest.Provider) Options {
	return Options{
		Issuer: fake.Issuer(), ClientID: fake.ClientID, ClientSecret: fake.ClientSecret, RedirectURL: fake.RedirectURL,
		MasterKey: masterKey, AllowPrivate: true, requestTimeout: 2 * time.Second,
	}
}

func newProvider(t testing.TB, opts Options) *Provider {
	t.Helper()
	p, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// signIn runs a whole sign-in for a new visitor.
func signIn(t testing.TB, p *Provider, fake *oidctest.Provider) (Identity, error) {
	t.Helper()
	location, cookie, err := p.Start(context.Background(), StartRequest{Purpose: PurposeSignIn})
	if err != nil {
		return Identity{}, err
	}
	_, identity, err := p.Finish(context.Background(), cookie, fake.Approve(t, location))
	return identity, err
}

func wantClass(t testing.TB, err error, step Step, class Class) *Error {
	t.Helper()
	var failure *Error
	if !errors.As(err, &failure) {
		t.Fatalf("error = %v, want %s/%s", err, step, class)
	}
	if failure.Step != step || failure.Class != class {
		t.Fatalf("error = %v, want %s/%s", err, step, class)
	}
	return failure
}

func TestSignIn(t *testing.T) {
	for name, start := range map[string]func(testing.TB) *oidctest.Provider{"http": oidctest.New, "https": oidctest.NewTLS} {
		t.Run(name, func(t *testing.T) {
			fake := start(t)
			opts := options(fake)
			if name == "https" {
				opts.rootCAs = fake.Certificates()
			}
			p := newProvider(t, opts)
			request := StartRequest{Purpose: PurposeSignIn, Next: "/sites?tab=a&b=c", Invite: "invite"}
			location, cookie, err := p.Start(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			got, identity, err := p.Finish(context.Background(), cookie, fake.Approve(t, location))
			if err != nil {
				t.Fatal(err)
			}
			if got.Next != request.Next || got.Invite != request.Invite || got.Purpose != PurposeSignIn {
				t.Errorf("request = %#v", got)
			}
			if identity.Issuer != fake.Issuer() || identity.Subject != "subject-1" || identity.Email != "person@example.com" ||
				!identity.EmailVerified || identity.Name != "Test Person" || time.Since(identity.AuthTime) > time.Minute {
				t.Errorf("identity = %#v", identity)
			}
			if fake.Requests(oidctest.UserInfoPath) != 0 {
				t.Error("UserInfo was called although the ID token has an email")
			}
		})
	}
}

func TestSignInWithUntrustedCertificate(t *testing.T) {
	fake := oidctest.NewTLS(t)
	_, err := signIn(t, newProvider(t, options(fake)), fake)
	wantClass(t, err, StepDiscovery, ClassUnavailable)
}

func TestFreshSignInIsAskedFor(t *testing.T) {
	fake := oidctest.New(t)
	p := newProvider(t, options(fake))
	for _, request := range []StartRequest{
		{Purpose: PurposeReauth, UserID: 7, SessionHash: []byte("hash")},
		{Purpose: PurposeLink, UserID: 7, SessionHash: []byte("hash")},
		{Purpose: PurposeSignIn},
	} {
		location, cookie, err := p.Start(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		prompt, maxAge := "login", "0"
		if request.Purpose == PurposeSignIn {
			prompt, maxAge = "", ""
		}
		parsed, _ := url.Parse(location)
		if q := parsed.Query(); q.Get("prompt") != prompt || q.Get("max_age") != maxAge {
			t.Errorf("%s: query = %v", request.Purpose, q)
		}
		got, _, err := p.Finish(context.Background(), cookie, fake.Approve(t, location))
		if err != nil || got.UserID != request.UserID || string(got.SessionHash) != string(request.SessionHash) {
			t.Errorf("%s: user %d, session %q, error %v", request.Purpose, got.UserID, got.SessionHash, err)
		}
	}
}

func TestReauthNeedsFreshSignIn(t *testing.T) {
	const s, m = time.Second, time.Minute
	begin := time.Unix(time.Now().Unix(), 0)
	for name, test := range map[string]struct {
		signedIn time.Duration // at the provider, after our Start
		finished time.Duration // our Finish, after our Start
		early    time.Duration // the token was issued this long before Finish
		skew     time.Duration // the provider's clock minus ours
		jump     time.Duration // the same clock moved between sign-in and token
		authTime any           // replaces the claim
		fresh    bool
	}{
		"at once":                                {fresh: true},
		"quick sign-in, slow return":             {signedIn: s, finished: 9 * m, fresh: true},
		"slow sign-in":                           {signedIn: 8 * m, finished: 9 * m, fresh: true},
		"at the tolerance":                       {signedIn: -m, finished: 2 * m, fresh: true},
		"before the tolerance":                   {signedIn: -m - s, finished: 2 * m},
		"old session":                            {signedIn: -8 * time.Hour, finished: 5 * s},
		"old session, slow return":               {signedIn: -2 * m, finished: 9 * m},
		"clock behind":                           {signedIn: 30 * s, finished: m, skew: -4 * m, fresh: true},
		"clock behind, old session":              {signedIn: -90 * s, finished: 10 * s, skew: -4 * m},
		"clock ahead":                            {signedIn: 30 * s, finished: m, skew: 4 * m, fresh: true},
		"clock ahead, old session":               {signedIn: -3 * m, finished: 10 * s, skew: 4 * m},
		"token issued early":                     {signedIn: m, finished: 8 * m, early: 6 * m, fresh: true},
		"token issued early, clock behind":       {signedIn: m, finished: 5 * m, early: 3 * m, skew: -m, fresh: true},
		"token issued early, old session":        {signedIn: -6*m - s, finished: 9 * m, early: 9 * m},
		"clock went back after an old sign-in":   {signedIn: -m - 30*s, finished: 10 * s, skew: 4 * m, jump: -4 * m},
		"clock went forward after a new sign-in": {signedIn: s, finished: 10 * s, jump: 3 * m},
		"not a number":                           {finished: s, authTime: "now"},
	} {
		check := func(t *testing.T, purpose Purpose) {
			fake := oidctest.New(t)
			opts := options(fake)
			now := begin
			opts.now = func() time.Time { return now }
			p := newProvider(t, opts)
			location, cookie, err := p.Start(context.Background(), StartRequest{Purpose: purpose, UserID: 7, SessionHash: []byte("hash")})
			if err != nil {
				t.Fatal(err)
			}
			now = begin.Add(test.finished)
			fake.Now = func() time.Time { return now.Add(test.skew + test.jump - test.early) }
			fake.IDToken = func(c map[string]any) {
				c["auth_time"] = begin.Add(test.signedIn + test.skew).Unix()
				if test.authTime != nil {
					c["auth_time"] = test.authTime
				}
				c["exp"] = now.Add(5 * m).Unix()
			}
			request, identity, err := p.Finish(context.Background(), cookie, fake.Approve(t, location))
			if test.fresh {
				if err != nil || identity.Subject != "subject-1" {
					t.Fatalf("error %v", err)
				}
				return
			}
			wantClass(t, err, StepIDToken, ClassNotFresh)
			if identity != (Identity{}) || request.UserID != 7 {
				t.Error("a refused confirmation returned an identity or lost the request")
			}
		}
		for _, purpose := range []Purpose{PurposeReauth, PurposeLink} {
			t.Run(string(purpose)+" "+name, func(t *testing.T) { check(t, purpose) })
		}
	}
}

// Without auth_time nothing shows a fresh sign-in. The caller learns it from the
// zero time and must ask for something else.
func TestReauthWithoutAuthTime(t *testing.T) {
	fake := oidctest.New(t)
	fake.IDToken = func(c map[string]any) { c["auth_time"] = nil }
	p := newProvider(t, options(fake))
	for _, purpose := range []Purpose{PurposeReauth, PurposeLink} {
		location, cookie, err := p.Start(context.Background(), StartRequest{Purpose: purpose, UserID: 7, SessionHash: []byte("hash")})
		if err != nil {
			t.Fatal(err)
		}
		_, identity, err := p.Finish(context.Background(), cookie, fake.Approve(t, location))
		if err != nil || identity.Subject != "subject-1" || !identity.AuthTime.IsZero() {
			t.Fatalf("%s: auth time %v, error %v", purpose, identity.AuthTime, err)
		}
	}
}

func TestLoginIDIsTheSameForEveryAnswer(t *testing.T) {
	fake := oidctest.New(t)
	p := newProvider(t, options(fake))
	seen := map[[32]byte]bool{}
	for range 2 {
		location, cookie, err := p.Start(context.Background(), StartRequest{Purpose: PurposeSignIn})
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			_, identity, err := p.Finish(context.Background(), cookie, fake.Approve(t, location))
			if err != nil {
				t.Fatal(err)
			}
			seen[identity.LoginID] = true
		}
	}
	if len(seen) != 2 {
		t.Errorf("%d different IDs for two logins", len(seen))
	}
}

func TestAuthTimeAndHostedDomain(t *testing.T) {
	for ahead, known := range map[time.Duration]bool{0: true, 4 * time.Minute: true, 6 * time.Minute: false} {
		fake := oidctest.New(t)
		fake.IDToken = func(c map[string]any) {
			c["auth_time"], c["hd"] = time.Now().Add(ahead).Unix(), "example.com"
		}
		identity, err := signIn(t, newProvider(t, options(fake)), fake)
		if err != nil || identity.AuthTime.IsZero() == known || identity.HostedDomain != "example.com" {
			t.Errorf("%v ahead: auth time %v, domain %q, error %v", ahead, identity.AuthTime, identity.HostedDomain, err)
		}
	}
}

func TestGoogleIssuerForms(t *testing.T) {
	now := time.Now()
	p := newProvider(t, Options{
		Issuer: "https://accounts.google.com", ClientID: "c", ClientSecret: "s", RedirectURL: "https://app.example/cb", MasterKey: masterKey,
		now: func() time.Time { return now },
	})
	for issuer, ok := range map[string]bool{
		"https://accounts.google.com": true, "accounts.google.com": true,
		"http://accounts.google.com": false, "https://accounts.google.com/": false, "google.com": false,
	} {
		_, err := p.checkClaims(fmt.Appendf(nil, `{"iss":%q,"sub":"a","aud":"c","nonce":"n","iat":%d,"exp":%d}`,
			issuer, now.Unix(), now.Unix()+60), "n")
		if (err == nil) != ok {
			t.Errorf("%s: error = %v", issuer, err)
		}
	}
}

func TestSigningAlgorithms(t *testing.T) {
	for _, algorithm := range signingAlgorithms {
		t.Run(string(algorithm), func(t *testing.T) {
			fake := oidctest.New(t)
			fake.RotateTo(algorithm)
			if _, err := signIn(t, newProvider(t, options(fake)), fake); err != nil {
				t.Fatal(err)
			}
			// The same claims under another key of the same kind.
			fake.Sign = func(c map[string]any) string {
				id, _ := fake.Key()
				other := oidctest.New(t)
				other.RotateTo(algorithm)
				_, key := other.Key()
				return oidctest.Sign(algorithm, id, key, c)
			}
			_, err := signIn(t, newProvider(t, options(fake)), fake)
			wantClass(t, err, StepIDToken, ClassSignature)
		})
	}
}

// serveKey publishes the fake's current key with other members.
func serveKey(fake *oidctest.Provider, path string, change func(*jose.JSONWebKey)) {
	id, key := fake.Key()
	public := jose.JSONWebKey{Key: key.Public(), KeyID: id, Use: "sig"}
	change(&public)
	fake.Handle(path, func(w http.ResponseWriter, _ *http.Request) {
		data, _ := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{public}})
		_, _ = w.Write(data)
	})
}

func TestKeyChoice(t *testing.T) {
	for name, test := range map[string]struct {
		algorithm jose.SignatureAlgorithm
		change    func(*jose.JSONWebKey)
		noTokenID bool
		ok        bool
	}{
		"no alg on the key":     {jose.RS256, func(*jose.JSONWebKey) {}, false, true},
		"token without kid":     {jose.RS256, func(*jose.JSONWebKey) {}, true, true},
		"other kid":             {jose.RS256, func(k *jose.JSONWebKey) { k.KeyID = "other" }, false, false},
		"key without kid":       {jose.RS256, func(k *jose.JSONWebKey) { k.KeyID = "" }, false, false},
		"key for another alg":   {jose.RS256, func(k *jose.JSONWebKey) { k.Algorithm = "PS256" }, false, false},
		"key alg named Ed25519": {jose.EdDSA, func(k *jose.JSONWebKey) { k.Algorithm = "Ed25519" }, false, true},
		"RSA key as Ed25519":    {jose.RS256, func(k *jose.JSONWebKey) { k.Algorithm = "Ed25519" }, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			fake := oidctest.New(t)
			fake.RotateTo(test.algorithm)
			fake.Metadata = func(m map[string]any) {
				m["id_token_signing_alg_values_supported"] = []string{"RS256", "PS256", "EdDSA"}
			}
			serveKey(fake, oidctest.KeysPath, test.change)
			if test.noTokenID {
				_, key := fake.Key()
				fake.Sign = func(c map[string]any) string { return oidctest.Sign(test.algorithm, "", key, c) }
			}
			_, err := signIn(t, newProvider(t, options(fake)), fake)
			if test.ok != (err == nil) {
				t.Fatalf("error = %v", err)
			}
			if !test.ok {
				wantClass(t, err, StepIDToken, ClassSignature)
			}
		})
	}
}

func TestKeysFollowTheirAddress(t *testing.T) {
	fake := oidctest.New(t)
	now := time.Now()
	opts := options(fake)
	opts.now = func() time.Time { return now }
	fake.Now = opts.now
	p := newProvider(t, opts)
	if _, err := signIn(t, p, fake); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Minute)
	fake.Rotate() // loads the keys again, so they outlive the metadata
	if _, err := signIn(t, p, fake); err != nil {
		t.Fatal(err)
	}
	id, old := fake.Key()
	fake.Rotate()
	serveKey(fake, "/new-keys", func(*jose.JSONWebKey) {})
	fake.Metadata = func(m map[string]any) { m["jwks_uri"] = fake.Issuer() + "/new-keys" }
	fake.Sign = func(c map[string]any) string { return oidctest.Sign(jose.RS256, id, old, c) }
	now = now.Add(31 * time.Minute)
	_, err := signIn(t, p, fake)
	wantClass(t, err, StepIDToken, ClassSignature)
	fake.Sign = nil
	if _, err := signIn(t, p, fake); err != nil {
		t.Fatalf("with the key from the new address: %v", err)
	}
}

func TestFailedKeyLoadIsNotRepeatedAtOnce(t *testing.T) {
	fake := oidctest.New(t)
	now := time.Now()
	opts := options(fake)
	opts.now = func() time.Time { return now }
	fake.Now = opts.now
	p := newProvider(t, opts)
	if _, err := signIn(t, p, fake); err != nil {
		t.Fatal(err)
	}
	fake.Rotate()
	fake.Handle(oidctest.KeysPath, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
	for range 3 {
		_, err := signIn(t, p, fake)
		wantClass(t, err, StepKeys, ClassUnavailable)
	}
	if n := fake.Requests(oidctest.KeysPath); n != 2 {
		t.Errorf("%d key requests, want 2", n)
	}
	fake.Handle(oidctest.KeysPath, nil)
	now = now.Add(retryAfter)
	if _, err := signIn(t, p, fake); err != nil {
		t.Fatal(err)
	}
}

func TestTransport(t *testing.T) {
	for name, transport := range map[string]http.RoundTripper{
		"https": newProvider(t, options(oidctest.New(t))).client.Transport.(schemeTransport).secure,
		"http":  newProvider(t, options(oidctest.New(t))).client.Transport.(schemeTransport).plain,
	} {
		settings := transport.(*http.Transport)
		if settings.Proxy != nil {
			t.Errorf("%s: a proxy would connect past the address rule", name)
		}
		if settings.TLSClientConfig.MinVersion != tls.VersionTLS12 || settings.TLSClientConfig.InsecureSkipVerify {
			t.Errorf("%s: TLS settings", name)
		}
	}
	fake := oidctest.New(t)
	fake.Handle(oidctest.DiscoveryPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "" {
			t.Error("asked for a compressed answer")
		}
		w.Header().Set("X-Large", strings.Repeat("a", 2*maxHeaderBytes))
	})
	_, err := signIn(t, newProvider(t, options(fake)), fake)
	wantClass(t, err, StepDiscovery, ClassUnavailable)
}

func TestPrintingShowsNoSecrets(t *testing.T) {
	const secret = "client-secret-value"
	opts := Options{Issuer: "https://id.example", ClientID: "c", ClientSecret: secret, RedirectURL: "https://app.example/cb", MasterKey: masterKey}
	p := newProvider(t, opts)
	l := login{State: secret, Nonce: secret, Verifier: secret, Purpose: PurposeSignIn, Invite: secret, SessionHash: masterKey}
	person := Identity{Subject: secret, Email: secret}
	var log bytes.Buffer
	for name, value := range map[string]any{
		"options": opts, "options pointer": &opts, "provider": p, "login": l, "login pointer": &l,
		"request": l.request(), "identity": person,
		"nested provider": struct{ inner *Provider }{p}, "nested values": []any{opts, p, person}, "nested login": []any{l},
		"nested identity": struct {
			Name   string
			Person Identity
			Other  *Identity
		}{"n", person, &person},
		"nested options": struct{ Options Options }{opts}, "nested request": struct{ Request StartRequest }{l.request()},
	} {
		log.Reset()
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
			fmt.Fprintf(&log, verb+"\n", value)
		}
		slog.New(slog.NewTextHandler(&log, nil)).Info("m", "v", value)
		if name != "nested login" { // its JSON is what the cookie seals
			slog.New(slog.NewJSONHandler(&log, nil)).Info("m", "v", value)
		}
		text := strings.ToLower(log.String())
		for _, form := range []string{
			secret, fmt.Sprintf("%x", secret), string(masterKey), fmt.Sprintf("%x", masterKey),
			"107 107 107", "0x6b, 0x6b", base64.StdEncoding.EncodeToString(masterKey),
		} {
			if strings.Contains(text, strings.ToLower(form)) {
				t.Errorf("%s: %q in %s", name, form, log.String())
			}
		}
	}
	// A struct value copied out of its pointer is printed field by field.
	if text := fmt.Sprintf("%+v", struct{ inner any }{p.opts}); strings.Contains(text, secret) {
		t.Error("the provider keeps the client secret in its options")
	}
}

func TestIDTokenClaims(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) int64 { return now.Add(d).Unix() }
	set := func(name string, value any) func(map[string]any) {
		return func(c map[string]any) { c[name] = value }
	}
	both := func(changes ...func(map[string]any)) func(map[string]any) {
		return func(c map[string]any) {
			for _, change := range changes {
				change(c)
			}
		}
	}
	for name, test := range map[string]struct {
		change func(map[string]any)
		want   Class // empty: accepted
	}{
		"wrong issuer":            {set("iss", "https://other.example"), ClassIssuer},
		"issuer with slash":       {func(c map[string]any) { c["iss"] = c["iss"].(string) + "/" }, ClassIssuer},
		"missing issuer":          {set("iss", nil), ClassIssuer},
		"Google's short issuer":   {set("iss", "accounts.google.com"), ClassIssuer},
		"wrong audience":          {set("aud", "other"), ClassAudience},
		"missing audience":        {set("aud", nil), ClassAudience},
		"empty audience":          {set("aud", []string{}), ClassAudience},
		"audience as list":        {set("aud", []string{"supermetry"}), ""},
		"two audiences":           {set("aud", []string{"supermetry", "other"}), ClassAudience},
		"two audiences, azp":      {both(set("aud", []string{"supermetry", "other"}), set("azp", "supermetry")), ""},
		"two audiences, bad azp":  {both(set("aud", []string{"supermetry", "other"}), set("azp", "other")), ClassAudience},
		"one audience, bad azp":   {set("azp", "other"), ClassAudience},
		"one audience, empty azp": {set("azp", ""), ClassAudience},
		"azp without audience":    {both(set("aud", "other"), set("azp", "supermetry")), ClassAudience},
		"wrong nonce":             {set("nonce", strings.Repeat("A", 43)), ClassNonce},
		"missing nonce":           {set("nonce", nil), ClassNonce},
		"nonce in another case":   {func(c map[string]any) { c["Nonce"], c["nonce"] = c["nonce"], nil }, ClassNonce},
		"subject in another case": {both(set("Sub", "victim")), ""},
		"expires now":             {set("exp", at(0)), ClassClock},
		"expires in a second":     {set("exp", at(time.Second)), ""},
		"expired":                 {set("exp", at(-time.Hour)), ClassClock},
		"missing exp":             {set("exp", nil), ClassClaims},
		"exp as text":             {set("exp", "tomorrow"), ClassClaims},
		"exp out of range":        {set("exp", 1e300), ClassClaims},
		"issued 5 minutes ahead":  {set("iat", at(5*time.Minute)), ""},
		"issued in the future":    {set("iat", at(5*time.Minute+time.Second)), ClassClock},
		"issued 10 minutes ago":   {set("iat", at(-10*time.Minute)), ""},
		"issued too long ago":     {set("iat", at(-10*time.Minute-time.Second)), ClassClock},
		"missing iat":             {set("iat", nil), ClassClaims},
		"nbf 5 minutes ahead":     {set("nbf", at(5*time.Minute)), ""},
		"nbf in the future":       {set("nbf", at(5*time.Minute+time.Second)), ClassClock},
		"missing subject":         {set("sub", nil), ClassClaims},
		"empty subject":           {set("sub", ""), ClassClaims},
		"numeric subject":         {set("sub", 12), ClassClaims},
		"longest subject":         {set("sub", strings.Repeat("s", 255)), ""},
		"too long subject":        {set("sub", strings.Repeat("s", 256)), ClassClaims},
		"NUL in subject":          {set("sub", "a\x00b"), ClassClaims},
		"odd optional claims":     {both(set("name", 5), set("hd", []int{1}), set("auth_time", "x")), ""},
	} {
		t.Run(name, func(t *testing.T) {
			fake := oidctest.New(t)
			fake.Now = func() time.Time { return now }
			fake.IDToken = test.change
			opts := options(fake)
			opts.now = func() time.Time { return time.Unix(now.Unix(), 0) }
			identity, err := signIn(t, newProvider(t, opts), fake)
			if test.want != "" {
				failure := wantClass(t, err, StepIDToken, test.want)
				if identity != (Identity{}) {
					t.Errorf("identity returned with an error: %#v", identity)
				}
				if strings.HasPrefix(name, "issued") && failure.Skew == 0 {
					t.Error("clock error without the difference")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if name == "subject in another case" && identity.Subject != "subject-1" {
				t.Errorf("subject = %q", identity.Subject)
			}
		})
	}
}

func TestRepeatedClaimIsRefused(t *testing.T) {
	fake := oidctest.New(t)
	fake.Sign = func(claims map[string]any) string {
		payload := fmt.Sprintf(`{"iss":%q,"sub":"a","sub":"b","aud":%q,"nonce":%q,"iat":%d,"exp":%d}`,
			claims["iss"], claims["aud"], claims["nonce"], claims["iat"], claims["exp"])
		id, key := fake.Key()
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: id}}, nil)
		if err != nil {
			panic(err)
		}
		signed, err := signer.Sign([]byte(payload))
		if err != nil {
			panic(err)
		}
		token, _ := signed.CompactSerialize()
		return token
	}
	_, err := signIn(t, newProvider(t, options(fake)), fake)
	wantClass(t, err, StepIDToken, ClassClaims)
}

// signedWith returns a token with a valid RS256 signature and extra headers.
// With b64 false the signature covers the plain payload, as RFC 7797 says.
func signedWith(fake *oidctest.Provider, extra, claims map[string]any) string {
	id, key := fake.Key()
	header := map[string]any{"alg": "RS256", "kid": id}
	maps.Copy(header, extra)
	return oidctest.Token(header, claims, func(input []byte) []byte {
		if extra["b64"] == false {
			protected, payload, _ := strings.Cut(string(input), ".")
			plain, _ := base64.RawURLEncoding.DecodeString(payload)
			input = append([]byte(protected+"."), plain...)
		}
		sum := sha256.Sum256(input)
		signature, err := key.Sign(rand.Reader, sum[:], crypto.SHA256)
		if err != nil {
			panic(err)
		}
		return signature
	})
}

func TestExtraHeaderIsAccepted(t *testing.T) {
	fake := oidctest.New(t)
	fake.Sign = func(c map[string]any) string { return signedWith(fake, map[string]any{"x-other": 1}, c) }
	if _, err := signIn(t, newProvider(t, options(fake)), fake); err != nil {
		t.Fatal(err)
	}
}

func TestForgedSignatures(t *testing.T) {
	hmacWith := func(key []byte) func([]byte) []byte {
		return func(input []byte) []byte {
			mac := hmac.New(sha256.New, key)
			mac.Write(input)
			return mac.Sum(nil)
		}
	}
	for name, sign := range map[string]func(*oidctest.Provider, map[string]any) string{
		"alg none": func(_ *oidctest.Provider, c map[string]any) string {
			return oidctest.Token(map[string]any{"alg": "none"}, c, func([]byte) []byte { return nil })
		},
		"HMAC with the public key": func(f *oidctest.Provider, c map[string]any) string {
			id, key := f.Key()
			der, _ := x509.MarshalPKIXPublicKey(key.Public())
			public := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
			return oidctest.Token(map[string]any{"alg": "HS256", "kid": id}, c, hmacWith(public))
		},
		"HMAC with the client secret": func(f *oidctest.Provider, c map[string]any) string {
			return oidctest.Token(map[string]any{"alg": "HS256"}, c, hmacWith([]byte(f.ClientSecret)))
		},
		"no signature": func(f *oidctest.Provider, c map[string]any) string {
			id, _ := f.Key()
			return oidctest.Token(map[string]any{"alg": "RS256", "kid": id}, c, func([]byte) []byte { return nil })
		},
		"key in the header": func(_ *oidctest.Provider, c map[string]any) string {
			key, _ := rsa.GenerateKey(rand.Reader, 2048)
			signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, &jose.SignerOptions{EmbedJWK: true})
			signed, _ := signer.Sign([]byte(fmt.Sprintf(`{"iss":%q,"sub":"x"}`, c["iss"])))
			token, _ := signed.CompactSerialize()
			return token
		},
		"unknown key": func(f *oidctest.Provider, c map[string]any) string {
			token := f.SignToken(c)
			f.Rotate() // the key set no longer has the key that signed
			return token
		},
		"changed payload": func(f *oidctest.Provider, c map[string]any) string {
			parts := strings.Split(f.SignToken(c), ".")
			c["sub"] = "victim"
			return parts[0] + "." + strings.Split(f.SignToken(c), ".")[1] + "." + parts[2]
		},
		"algorithm not offered": func(f *oidctest.Provider, c map[string]any) string {
			id, key := f.Key()
			return oidctest.Sign(jose.PS256, id, key, c)
		},
		"crit without its header": func(f *oidctest.Provider, c map[string]any) string {
			return signedWith(f, map[string]any{"crit": []string{"b64"}}, c)
		},
		"b64 true": func(f *oidctest.Provider, c map[string]any) string {
			return signedWith(f, map[string]any{"b64": true}, c)
		},
		"b64 false": func(f *oidctest.Provider, c map[string]any) string {
			return signedWith(f, map[string]any{"b64": false}, c)
		},
		"not a token": func(*oidctest.Provider, map[string]any) string { return "a.b" },
	} {
		t.Run(name, func(t *testing.T) {
			fake := oidctest.New(t)
			fake.Sign = func(claims map[string]any) string { return sign(fake, claims) }
			_, err := signIn(t, newProvider(t, options(fake)), fake)
			wantClass(t, err, StepIDToken, ClassSignature)
		})
	}
}

func TestKeyRotation(t *testing.T) {
	fake := oidctest.New(t)
	p := newProvider(t, options(fake))
	for range 2 {
		if _, err := signIn(t, p, fake); err != nil {
			t.Fatal(err)
		}
	}
	if n := fake.Requests(oidctest.KeysPath); n != 1 {
		t.Errorf("keys loaded %d times for two sign-ins, want 1", n)
	}
	fake.Rotate()
	if _, err := signIn(t, p, fake); err != nil {
		t.Fatalf("after rotation: %v", err)
	}
	if n := fake.Requests(oidctest.KeysPath); n != 2 {
		t.Errorf("keys loaded %d times after rotation, want 2", n)
	}
}

// A key the provider withdrew stops working after an hour even if no token with
// an unknown key arrives.
func TestWithdrawnKeyIsForgotten(t *testing.T) {
	fake := oidctest.New(t)
	now := time.Now()
	opts := options(fake)
	opts.now = func() time.Time { return now }
	fake.Now = opts.now
	p := newProvider(t, opts)
	if _, err := signIn(t, p, fake); err != nil {
		t.Fatal(err)
	}
	id, key := fake.Key()
	fake.Rotate()
	fake.Sign = func(c map[string]any) string { return oidctest.Sign(jose.RS256, id, key, c) }
	now = now.Add(freshFor)
	_, err := signIn(t, p, fake)
	wantClass(t, err, StepIDToken, ClassSignature)
}

func TestPanicInKeyParser(t *testing.T) {
	fake := oidctest.New(t)
	opts := options(fake)
	broken := true
	opts.decodeKey = func(data []byte) (jose.JSONWebKey, error) {
		if broken {
			panic("secret-in-panic")
		}
		return decodeKey(data)
	}
	now := time.Now()
	opts.now = func() time.Time { return now }
	p := newProvider(t, opts)
	_, err := signIn(t, p, fake)
	wantClass(t, err, StepKeys, ClassInternal)
	if strings.Contains(err.Error(), "secret-in-panic") {
		t.Error("the panic value is in the error")
	}
	broken = false
	now = now.Add(retryAfter)
	if _, err := signIn(t, p, fake); err != nil {
		t.Fatalf("after the panic: %v", err)
	}
}

func TestPanicOutsideTheKeyParser(t *testing.T) {
	fake := oidctest.New(t)
	p := newProvider(t, options(fake))
	location, cookie, err := p.Start(context.Background(), StartRequest{Purpose: PurposeSignIn})
	if err != nil {
		t.Fatal(err)
	}
	p.opts.now = func() time.Time { panic("boom") }
	_, _, err = p.Finish(context.Background(), cookie, fake.Approve(t, location))
	wantClass(t, err, StepCallback, ClassInternal)
	_, _, err = p.Start(context.Background(), StartRequest{Purpose: PurposeSignIn})
	wantClass(t, err, StepStart, ClassInternal)
}

func TestHostileAnswers(t *testing.T) {
	steps := map[string]Step{
		oidctest.DiscoveryPath: StepDiscovery, oidctest.TokenPath: StepToken,
		oidctest.KeysPath: StepKeys, oidctest.UserInfoPath: StepUserInfo,
	}
	endless := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"x":"`))
		for chunk := bytes.Repeat([]byte("a"), 64<<10); ; {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}
	stalled := func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"x":`))
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}
	silent := func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}
	redirect := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}
	broken := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }
	for path, step := range steps {
		for name, test := range map[string]struct {
			handler http.HandlerFunc
			want    Class
		}{
			"endless body": {endless, ClassTooLarge},
			"stalled body": {stalled, ClassTimeout},
			"no answer":    {silent, ClassTimeout},
			"redirect":     {redirect, ClassRedirect},
			"server error": {broken, ClassUnavailable},
		} {
			t.Run(string(step)+"/"+name, func(t *testing.T) {
				t.Parallel()
				fake := oidctest.New(t)
				fake.IDToken = func(c map[string]any) { c["email"] = nil }
				fake.Handle(path, test.handler)
				opts := options(fake)
				if test.want == ClassTimeout {
					opts.requestTimeout = 300 * time.Millisecond
				}
				_, err := signIn(t, newProvider(t, opts), fake)
				failure := wantClass(t, err, step, test.want)
				if failure.Host == "" {
					t.Error("error without the host")
				}
				if fake.Requests("/elsewhere") != 0 {
					t.Error("a redirect was followed")
				}
				if step == StepToken && fake.Requests(path) != 1 {
					t.Errorf("the code was sent %d times", fake.Requests(path))
				}
			})
		}
	}
}

func TestResponseSizeLimitIsExact(t *testing.T) {
	fake := oidctest.New(t)
	p := newProvider(t, options(fake))
	for size, want := range map[int]Class{maxResponse: "", maxResponse + 1: ClassTooLarge} {
		fake.Handle("/size", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, size)) })
		request, _ := http.NewRequest(http.MethodGet, fake.Issuer()+"/size", nil)
		_, body, err := p.fetch(StepKeys, request)
		if want == "" && (err != nil || len(body) != size) {
			t.Errorf("%d bytes: got %d, %v", size, len(body), err)
		}
		if want != "" {
			wantClass(t, err, StepKeys, want)
		}
	}
}

func TestWholeCallbackHasALimit(t *testing.T) {
	fake := oidctest.New(t)
	opts := options(fake)
	opts.finishTimeout = 300 * time.Millisecond
	p := newProvider(t, opts)
	location, cookie, err := p.Start(context.Background(), StartRequest{Purpose: PurposeSignIn})
	if err != nil {
		t.Fatal(err)
	}
	fake.Handle(oidctest.TokenPath, func(_ http.ResponseWriter, r *http.Request) { time.Sleep(time.Second) })
	began := time.Now()
	_, _, err = p.Finish(context.Background(), cookie, fake.Approve(t, location))
	wantClass(t, err, StepToken, ClassTimeout)
	if took := time.Since(began); took > 900*time.Millisecond {
		t.Errorf("took %v", took)
	}
}

func TestCallbackParameters(t *testing.T) {
	const good = "code=c&state=s"
	for name, test := range map[string]struct {
		query string
		ok    bool
	}{
		"code":                 {good, true},
		"error":                {"error=access_denied&state=s", true},
		"unknown parameter":    {good + "&session_state=1&session_state=2", true},
		"repeated code":        {good + "&code=c", false},
		"repeated state":       {good + "&state=s", false},
		"repeated iss":         {good + "&iss=a&iss=a", false},
		"repeated error":       {"error=a&error=a&state=s", false},
		"encoded name":         {good + "&%63ode=d", false},
		"code and error":       {good + "&error=x", false},
		"no code":              {"state=s", false},
		"no state":             {"code=c", false},
		"empty":                {"", false},
		"semicolon":            {good + ";iss=a", false},
		"bad escape":           {good + "&iss=%zz", false},
		"long code":            {"state=s&code=" + strings.Repeat("c", 8<<10), true},
		"too long code":        {"state=s&code=" + strings.Repeat("c", 8<<10+1), false},
		"too long state":       {"code=c&state=" + strings.Repeat("s", 257), false},
		"too long iss":         {good + "&iss=" + strings.Repeat("i", maxURLLength+1), false},
		"too long error":       {"state=s&error=" + strings.Repeat("e", 257), false},
		"too long other value": {good + "&x=" + strings.Repeat("x", maxQuery), false},
	} {
		if _, err := parseResponse(test.query); (err == nil) != test.ok {
			t.Errorf("%s: error = %v, want accepted %t", name, err, test.ok)
		} else if err != nil {
			wantClass(t, err, StepCallback, ClassCallback)
		}
	}
}

func TestCallbackChecks(t *testing.T) {
	param := func(name, value string) func(url.Values) {
		return func(v url.Values) { v.Set(name, value) }
	}
	for name, test := range map[string]struct {
		announced bool
		response  func(url.Values)
		class     Class
	}{
		"wrong state":              {response: param("state", strings.Repeat("A", 43)), class: ClassState},
		"mix-up: other iss":        {response: param("iss", "https://attacker.example"), class: ClassIssuer},
		"mix-up: empty iss":        {response: param("iss", ""), class: ClassIssuer},
		"mix-up: iss left out":     {announced: true, class: ClassIssuer},
		"mix-up in an error":       {announced: true, response: func(v url.Values) { v.Del("code"); v.Set("error", "access_denied") }, class: ClassIssuer},
		"denied":                   {response: func(v url.Values) { v.Del("code"); v.Set("error", "access_denied") }, class: ClassDenied},
		"error with a description": {response: func(v url.Values) { v.Del("code"); v.Set("error", "x"); v.Set("error_description", "leak-me") }, class: ClassProvider},
	} {
		t.Run(name, func(t *testing.T) {
			fake := oidctest.New(t)
			fake.Response = test.response
			if test.announced {
				fake.Metadata = func(m map[string]any) { m["authorization_response_iss_parameter_supported"] = true }
			}
			_, err := signIn(t, newProvider(t, options(fake)), fake)
			wantClass(t, err, StepCallback, test.class)
			if fake.Requests(oidctest.TokenPath) != 0 {
				t.Error("the code was sent to the provider")
			}
		})
	}
	t.Run("correct iss", func(t *testing.T) {
		fake := oidctest.New(t)
		fake.Metadata = func(m map[string]any) { m["authorization_response_iss_parameter_supported"] = true }
		fake.Response = param("iss", fake.Issuer())
		if _, err := signIn(t, newProvider(t, options(fake)), fake); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCodeProtection(t *testing.T) {
	ctx := context.Background()
	fake := oidctest.New(t)
	p := newProvider(t, options(fake))
	start := func() (string, string) {
		location, cookie, err := p.Start(ctx, StartRequest{Purpose: PurposeSignIn})
		if err != nil {
			t.Fatal(err)
		}
		return location, cookie
	}
	// The same response again, for example from the browser history.
	location, cookie := start()
	query := fake.Approve(t, location)
	if _, _, err := p.Finish(ctx, cookie, query); err != nil {
		t.Fatal(err)
	}
	_, _, err := p.Finish(ctx, cookie, query)
	wantClass(t, err, StepToken, ClassCodeRejected)

	// A stolen code put into another person's response: PKCE stops it.
	victim, _ := start()
	stolen, _ := url.ParseQuery(fake.Approve(t, victim))
	attacker, attackerCookie := start()
	own, _ := url.ParseQuery(fake.Approve(t, attacker))
	own.Set("code", stolen.Get("code"))
	_, _, err = p.Finish(ctx, attackerCookie, own.Encode())
	wantClass(t, err, StepToken, ClassCodeRejected)

	// Another browser's response.
	first, _ := start()
	_, secondCookie := start()
	request, _, err := p.Finish(ctx, secondCookie, fake.Approve(t, first))
	wantClass(t, err, StepCallback, ClassState)
	if request.Purpose != "" {
		t.Error("a response that is not ours returned the request")
	}
}

func TestClientAuthentication(t *testing.T) {
	for name, test := range map[string]struct {
		methods any
		secret  string
		step    Step
		class   Class
	}{
		"absent":       {nil, "", "", ""},
		"both":         {[]string{"client_secret_post", "client_secret_basic"}, "", "", ""},
		"only post":    {[]string{"client_secret_post"}, "", "", ""},
		"neither":      {[]string{"private_key_jwt"}, "", StepDiscovery, ClassMetadata},
		"wrong secret": {nil, "wrong", StepToken, ClassClientAuth},
	} {
		t.Run(name, func(t *testing.T) {
			fake := oidctest.New(t)
			fake.Metadata = func(m map[string]any) { m["token_endpoint_auth_methods_supported"] = test.methods }
			opts := options(fake)
			if test.secret != "" {
				opts.ClientSecret = test.secret
			}
			_, err := signIn(t, newProvider(t, opts), fake)
			if test.class == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantClass(t, err, test.step, test.class)
			if n := fake.Requests(oidctest.TokenPath); n > 1 {
				t.Errorf("the code was sent %d times", n)
			}
		})
	}
}

func TestUserInfo(t *testing.T) {
	for name, test := range map[string]struct {
		metadata, info func(map[string]any)
		class          Class
		email          string
		verified       bool
	}{
		"same person":      {email: "person@example.com", verified: true},
		"text verified":    {info: func(m map[string]any) { m["email_verified"] = "true" }, email: "person@example.com", verified: true},
		"unverified":       {info: func(m map[string]any) { m["email_verified"] = "yes" }, email: "person@example.com"},
		"no email at all":  {info: func(m map[string]any) { m["email"] = nil }},
		"unusable email":   {info: func(m map[string]any) { m["email"] = "a b@example.com" }},
		"other person":     {info: func(m map[string]any) { m["sub"] = "subject-2" }, class: ClassSubjectMismatch},
		"no subject":       {info: func(m map[string]any) { m["sub"] = nil }, class: ClassSubjectMismatch},
		"no such endpoint": {metadata: func(m map[string]any) { m["userinfo_endpoint"] = nil }},
	} {
		t.Run(name, func(t *testing.T) {
			fake := oidctest.New(t)
			fake.Metadata, fake.UserInfo = test.metadata, test.info
			// A verified flag without its address must not vouch for another one.
			fake.IDToken = func(c map[string]any) { c["email"] = nil }
			identity, err := signIn(t, newProvider(t, options(fake)), fake)
			if test.class != "" {
				wantClass(t, err, StepUserInfo, test.class)
				return
			}
			if err != nil || identity.Email != test.email || identity.EmailVerified != test.verified {
				t.Errorf("email %q verified %t error %v", identity.Email, identity.EmailVerified, err)
			}
		})
	}
	t.Run("signed answer", func(t *testing.T) {
		fake := oidctest.New(t)
		fake.IDToken = func(c map[string]any) { c["email"] = nil }
		fake.Handle(oidctest.UserInfoPath, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/jwt")
			_, _ = w.Write([]byte(fake.SignToken(map[string]any{"sub": "subject-1"})))
		})
		_, err := signIn(t, newProvider(t, options(fake)), fake)
		wantClass(t, err, StepUserInfo, ClassUserInfo)
	})
}

func TestMetadataChecks(t *testing.T) {
	set := func(name string, value any) func(map[string]any) {
		return func(m map[string]any) { m[name] = value }
	}
	for name, test := range map[string]struct {
		change func(map[string]any)
		class  Class
		hint   string
	}{
		"other issuer":           {set("issuer", "https://attacker.example/leak-me"), ClassIssuerMismatch, "names another issuer"},
		"trailing slash":         {func(m map[string]any) { m["issuer"] = m["issuer"].(string) + "/" }, ClassIssuerMismatch, "trailing slash"},
		"issuer over https":      {func(m map[string]any) { m["issuer"] = "https" + m["issuer"].(string)[4:] }, ClassIssuerMismatch, "http and https"},
		"no issuer":              {set("issuer", nil), ClassIssuerMismatch, "names no issuer"},
		"issuer in other case":   {func(m map[string]any) { m["Issuer"], m["issuer"] = m["issuer"], nil }, ClassIssuerMismatch, "names no issuer"},
		"http on another host":   {set("token_endpoint", "http://other.example/token"), ClassMetadata, "token_endpoint"},
		"file address":           {set("jwks_uri", "file:///etc/passwd"), ClassMetadata, "jwks_uri"},
		"javascript address":     {set("authorization_endpoint", "javascript:alert(1)"), ClassMetadata, "authorization_endpoint"},
		"user in address":        {set("jwks_uri", "https://user:leak-me@other.example/"), ClassMetadata, "jwks_uri"},
		"relative address":       {set("token_endpoint", "/token"), ClassMetadata, "token_endpoint"},
		"no token endpoint":      {set("token_endpoint", nil), ClassMetadata, "token_endpoint"},
		"bad userinfo address":   {set("userinfo_endpoint", "ftp://x"), ClassMetadata, "userinfo_endpoint"},
		"only symmetric signing": {set("id_token_signing_alg_values_supported", []string{"HS256", "none"}), ClassMetadata, "algorithm"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := oidctest.New(t)
			fake.Metadata = test.change
			_, err := signIn(t, newProvider(t, options(fake)), fake)
			failure := wantClass(t, err, StepDiscovery, test.class)
			if !strings.Contains(failure.Hint, test.hint) || strings.Contains(err.Error(), "leak-me") {
				t.Errorf("error = %v, want hint %q", err, test.hint)
			}
		})
	}
	for _, member := range []string{"authorization_endpoint", "token_endpoint", "jwks_uri", "userinfo_endpoint"} {
		fake := oidctest.NewTLS(t)
		fake.Metadata = func(m map[string]any) { m[member] = "http" + strings.TrimPrefix(m[member].(string), "https") }
		opts := options(fake)
		opts.rootCAs = fake.Certificates()
		_, err := signIn(t, newProvider(t, opts), fake)
		if failure := wantClass(t, err, StepDiscovery, ClassMetadata); !strings.Contains(failure.Hint, member) {
			t.Errorf("%s over http for an https issuer: %v", member, err)
		}
	}
	for name, body := range map[string]string{"HTML": "<html>leak-me", "empty": "", "repeated member": `{"issuer":"a","issuer":"b"}`} {
		fake := oidctest.New(t)
		fake.Handle(oidctest.DiscoveryPath, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
		_, err := signIn(t, newProvider(t, options(fake)), fake)
		if wantClass(t, err, StepDiscovery, ClassMetadata); strings.Contains(err.Error(), "leak-me") {
			t.Errorf("%s: error quotes the body: %v", name, err)
		}
	}
}

func TestMetadataIsSharedAndCached(t *testing.T) {
	fake := oidctest.New(t)
	var clock sync.Mutex
	now := time.Now()
	advance := func(d time.Duration) { clock.Lock(); now = now.Add(d); clock.Unlock() }
	opts := options(fake)
	opts.now = func() time.Time { clock.Lock(); defer clock.Unlock(); return now }
	var log bytes.Buffer
	opts.Logger = slog.New(slog.NewTextHandler(&log, nil))
	p := newProvider(t, opts)
	start := func() error {
		_, _, err := p.Start(context.Background(), StartRequest{Purpose: PurposeSignIn})
		return err
	}
	count := func(want int) {
		t.Helper()
		if n := fake.Requests(oidctest.DiscoveryPath); n != want {
			t.Fatalf("%d discovery requests, want %d", n, want)
		}
	}
	var group sync.WaitGroup
	for range 50 {
		group.Go(func() {
			if err := start(); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	count(1)

	fake.Handle(oidctest.DiscoveryPath, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
	advance(freshFor)
	for range 3 { // the first tries to refresh, the others wait
		if err := start(); err != nil {
			t.Fatal(err)
		}
	}
	count(2)
	if text := log.String(); strings.Count(text, "refresh failed") != 1 || !strings.Contains(text, "error.status=503") {
		t.Errorf("log = %s", text)
	}
	advance(retryAfter)
	if err := start(); err != nil {
		t.Fatal(err)
	}
	count(3)
	advance(usableFor)
	wantClass(t, start(), StepDiscovery, ClassUnavailable)
	wantClass(t, start(), StepDiscovery, ClassUnavailable)
	count(4)
	fake.Handle(oidctest.DiscoveryPath, nil)
	advance(retryAfter)
	if err := start(); err != nil {
		t.Fatal(err)
	}
	count(5)
}

// A visitor who leaves must not make the shared load fail for the others.
func TestCancelledCallerDoesNotStopTheLoad(t *testing.T) {
	fake := oidctest.New(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fake.Handle(oidctest.DiscoveryPath, func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		http.Redirect(w, r, "/", http.StatusFound)
	})
	p := newProvider(t, options(fake))
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, _, err := p.Start(ctx, StartRequest{Purpose: PurposeSignIn})
		first <- err
	}()
	<-entered
	cancel()
	wantClass(t, <-first, StepDiscovery, ClassTimeout)
	close(release)
	// The load went on and got the redirect: an answer, not a cancellation.
	_, _, err := p.Start(context.Background(), StartRequest{Purpose: PurposeSignIn})
	wantClass(t, err, StepDiscovery, ClassRedirect)
}

type resolver map[string][]netip.Addr

func (r resolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if found := r[host]; len(found) > 0 {
		return found, nil
	}
	return nil, errors.New("no such host")
}

func TestDestinations(t *testing.T) {
	const public, private, metadataIP = "93.184.216.34", "10.0.0.5", "169.254.169.254"
	for name, test := range map[string]struct {
		issuer       string
		allowPrivate bool
		issuerIPs    []string
		keysHost     string // another host named by discovery
		keysIPs      []string
		step         Step
		class        Class // empty: accepted
	}{
		"public":                              {issuer: "https", issuerIPs: []string{public}},
		"private refused":                     {issuer: "https", issuerIPs: []string{private}, step: StepDiscovery, class: ClassBlockedAddress},
		"private allowed":                     {issuer: "https", allowPrivate: true, issuerIPs: []string{private}},
		"shared range allowed":                {issuer: "https", allowPrivate: true, issuerIPs: []string{"100.101.102.103"}},
		"mixed answers refused":               {issuer: "https", issuerIPs: []string{public, private}, step: StepDiscovery, class: ClassBlockedAddress},
		"mixed answers, private first":        {issuer: "https", issuerIPs: []string{private, public}, step: StepDiscovery, class: ClassBlockedAddress},
		"mixed answers with metadata":         {issuer: "https", allowPrivate: true, issuerIPs: []string{private, metadataIP}, step: StepDiscovery, class: ClassBlockedAddress},
		"metadata service":                    {issuer: "https", allowPrivate: true, issuerIPs: []string{metadataIP}, step: StepDiscovery, class: ClassBlockedAddress},
		"plain http, private":                 {issuer: "http", allowPrivate: true, issuerIPs: []string{private}},
		"plain http, public":                  {issuer: "http", allowPrivate: true, issuerIPs: []string{public}, step: StepDiscovery, class: ClassBlockedAddress},
		"plain http, mixed answers":           {issuer: "http", allowPrivate: true, issuerIPs: []string{private, public}, step: StepDiscovery, class: ClassBlockedAddress},
		"other public host":                   {issuer: "https", issuerIPs: []string{public}, keysHost: "keys.example.com", keysIPs: []string{public}},
		"other private host":                  {issuer: "https", issuerIPs: []string{public}, keysHost: "keys.example.com", keysIPs: []string{private}, step: StepKeys, class: ClassBlockedAddress},
		"other private host, issuer private":  {issuer: "https", allowPrivate: true, issuerIPs: []string{private}, keysHost: "keys.example.com", keysIPs: []string{private}, step: StepKeys, class: ClassBlockedAddress},
		"discovery names metadata service":    {issuer: "https", allowPrivate: true, issuerIPs: []string{private}, keysHost: metadataIP, step: StepKeys, class: ClassBlockedAddress},
		"discovery names mapped metadata":     {issuer: "https", allowPrivate: true, issuerIPs: []string{private}, keysHost: "[::ffff:169.254.169.254]", step: StepKeys, class: ClassBlockedAddress},
		"discovery names a private address":   {issuer: "https", allowPrivate: true, issuerIPs: []string{private}, keysHost: "192.168.0.1", step: StepKeys, class: ClassBlockedAddress},
		"discovery names mixed other answers": {issuer: "https", issuerIPs: []string{public}, keysHost: "keys.example.com", keysIPs: []string{public, private}, step: StepKeys, class: ClassBlockedAddress},
	} {
		t.Run(name, func(t *testing.T) {
			// The fake listens on loopback; names and addresses are only
			// simulated, and the dialer sends allowed connections to the fake.
			var fake *oidctest.Provider
			if test.issuer == "https" {
				fake = oidctest.NewTLS(t)
			} else {
				fake = oidctest.New(t)
			}
			opts := options(fake)
			opts.Issuer, opts.AllowPrivate = test.issuer+"://example.com", test.allowPrivate
			if test.issuer == "https" {
				opts.rootCAs = fake.Certificates()
			}
			names := resolver{}
			for host, list := range map[string][]string{"example.com": test.issuerIPs, "keys.example.com": test.keysIPs} {
				for _, ip := range list {
					names[host] = append(names[host], netip.MustParseAddr(ip))
				}
			}
			opts.resolver = names
			real, _ := url.Parse(fake.Issuer())
			opts.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, real.Host)
			}
			fake.Metadata = func(m map[string]any) {
				for key, value := range m {
					if text, ok := value.(string); ok {
						m[key] = strings.Replace(text, fake.Issuer(), opts.Issuer, 1)
					}
				}
				if test.keysHost != "" {
					m["jwks_uri"] = "https://" + test.keysHost + oidctest.KeysPath
				}
			}
			fake.IDToken = func(c map[string]any) { c["iss"] = opts.Issuer }
			p := newProvider(t, opts)
			location, cookie, err := p.Start(context.Background(), StartRequest{Purpose: PurposeSignIn})
			if err == nil {
				location = strings.Replace(location, opts.Issuer, fake.Issuer(), 1)
				_, _, err = p.Finish(context.Background(), cookie, fake.Approve(t, location))
			}
			if test.class == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			failure := wantClass(t, err, test.step, test.class)
			if hinted := failure.Hint != ""; hinted != (!test.allowPrivate && test.step == StepDiscovery) {
				t.Errorf("hint = %q", failure.Hint)
			}
		})
	}
}

var _ safehttp.Resolver = resolver{}

func TestLoginCookie(t *testing.T) {
	fake := oidctest.New(t)
	now := time.Now()
	opts := options(fake)
	opts.now = func() time.Time { return now }
	p := newProvider(t, opts)
	valid := login{
		State: "s", Nonce: "n", Verifier: "v", Issuer: opts.Issuer, Created: now,
		Purpose: PurposeLink, UserID: 1, SessionHash: []byte("h"),
	}
	seal := func(p *Provider, change func(*login)) string {
		t.Helper()
		l := valid
		if change != nil {
			change(&l)
		}
		cookie, err := p.sealLogin(l)
		if err != nil {
			t.Fatal(err)
		}
		return cookie
	}
	good := seal(p, nil)
	if _, err := p.openLogin(good); err != nil {
		t.Fatal(err)
	}

	raw, _ := base64.RawURLEncoding.DecodeString(good)
	for i := range raw {
		changed := bytes.Clone(raw)
		changed[i] ^= 1
		if _, err := p.openLogin(base64.RawURLEncoding.EncodeToString(changed)); err == nil {
			t.Fatalf("accepted a cookie with byte %d changed", i)
		}
	}

	otherPurpose, err := platformcrypto.NewSecretBox(masterKey, "supermetry/oidc-pending/v1")
	if err != nil {
		t.Fatal(err)
	}
	otherOpts := opts
	otherOpts.MasterKey = bytes.Repeat([]byte("x"), 32)
	for name, test := range map[string]struct {
		cookie string
		want   Class
	}{
		"missing":             {"", ClassLogin},
		"cut":                 {good[:len(good)-4], ClassLogin},
		"too large":           {strings.Repeat("A", maxCookie+1), ClassLogin},
		"sealed for another":  {base64.RawURLEncoding.EncodeToString(otherPurpose.Seal([]byte(`{}`))), ClassLogin},
		"another server":      {seal(newProvider(t, otherOpts), nil), ClassLogin},
		"another issuer":      {seal(p, func(l *login) { l.Issuer = "https://old.example" }), ClassLogin},
		"unknown purpose":     {seal(p, func(l *login) { l.Purpose = "admin" }), ClassLogin},
		"link without user":   {seal(p, func(l *login) { l.UserID = 0 }), ClassLogin},
		"sign-in with user":   {seal(p, func(l *login) { l.Purpose = PurposeSignIn }), ClassLogin},
		"at the limit":        {seal(p, func(l *login) { l.Created = now.Add(-LoginTTL) }), ClassLoginExpired},
		"from the future":     {seal(p, func(l *login) { l.Created = now.Add(2 * time.Minute) }), ClassLoginExpired},
		"just before expired": {seal(p, func(l *login) { l.Created = now.Add(-LoginTTL + time.Second) }), ""},
	} {
		_, err := p.openLogin(test.cookie)
		if test.want == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		var failure *Error
		if !errors.As(err, &failure) || failure.Class != test.want {
			t.Errorf("%s: error = %v, want %s", name, err, test.want)
		}
	}
}

func TestStartRequests(t *testing.T) {
	hash := bytes.Repeat([]byte("h"), 32)
	fake := oidctest.New(t)
	p := newProvider(t, options(fake))
	for name, test := range map[string]struct {
		request StartRequest
		ok      bool
	}{
		"largest":              {StartRequest{Purpose: PurposeSignIn, Next: "/" + strings.Repeat("&", maxNext-1), Invite: strings.Repeat("<", maxInvite)}, true},
		"link":                 {StartRequest{Purpose: PurposeLink, Next: "/account", UserID: 1, SessionHash: hash}, true},
		"link without session": {StartRequest{Purpose: PurposeLink, UserID: 1}, false},
		"link with invitation": {StartRequest{Purpose: PurposeLink, UserID: 1, SessionHash: hash, Invite: "i"}, false},
		"sign-in with session": {StartRequest{Purpose: PurposeSignIn, SessionHash: hash}, false},
		"no purpose":           {StartRequest{}, false},
		"other origin":         {StartRequest{Purpose: PurposeSignIn, Next: "//evil.example"}, false},
		"long invitation":      {StartRequest{Purpose: PurposeSignIn, Invite: strings.Repeat("i", maxInvite+1)}, false},
	} {
		_, cookie, err := p.Start(context.Background(), test.request)
		if (err == nil) != test.ok || len(cookie) > maxCookie {
			t.Errorf("%s: error = %v, cookie of %d bytes", name, err, len(cookie))
		}
	}
}

func TestLocalPath(t *testing.T) {
	for _, path := range []string{"/", "/a/b?x=1&y=//z#f", "/caf%C3%A9", "/a..b/.well-known"} {
		if !LocalPath(path) {
			t.Errorf("LocalPath(%q) = false", path)
		}
	}
	for _, path := range []string{
		"", "a", "//", "//evil.example", "///evil.example", `/\evil.example`, `\\evil.example`, "/%5cevil.example", "https://evil.example",
		"/\t/evil.example", "/\n/evil.example", "\t//evil.example", " //evil.example", "javascript:alert(1)",
		"/..//evil.example", "/.//evil.example", "/a/../b", "/%2e%2e//evil.example", "/%2e%2e/a", "/%2f/evil.example", "/a\x00",
		"/\xff", "/%zz", "/" + strings.Repeat("a", maxNext),
	} {
		if LocalPath(path) {
			t.Errorf("LocalPath(%q) = true", path)
		}
	}
}

func TestDisplayValues(t *testing.T) {
	for in, want := range map[string]string{
		"  Ada\r\nLovelace ":                               "AdaLovelace",
		"<b>Ada</b>":                                       "<b>Ada</b>",
		"abc\u202efdp\u2066x\u200f":                        "abcfdpx",
		strings.Repeat("ä", 1<<20):                         strings.Repeat("ä", maxName),
		"\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645": "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645", // Persian needs U+200C
	} {
		if got := cleanName(in); got != want {
			t.Errorf("cleanName(%.40q) = %.40q, want %.40q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		" a@b.example ": "a@b.example", "a": "", "@b": "", "a@": "", "a@b\nc": "", "a@b\u202e": "",
		strings.Repeat("a", maxEmail) + "@b": "",
	} {
		if got := cleanEmail(in); got != want {
			t.Errorf("cleanEmail(%.40q) = %.40q, want %.40q", in, got, want)
		}
	}
}

func TestParseKeys(t *testing.T) {
	fake := oidctest.New(t)
	_, signer := fake.Key()
	key := signer.Public().(*rsa.PublicKey)
	member := func(public *rsa.PublicKey, id string) string {
		data, err := jose.JSONWebKey{Key: public, KeyID: id}.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	good := member(key, "good")
	with := func(extra string) string { return good[:len(good)-1] + "," + extra + "}" }
	// sized returns an odd modulus of exactly this many bits.
	sized := func(bits uint) *rsa.PublicKey {
		n := new(big.Int).Lsh(big.NewInt(1), bits-1)
		n.SetBit(n, 0, 1)
		if n.BitLen() != int(bits) {
			t.Fatalf("test key has %d bits, want %d", n.BitLen(), bits)
		}
		return &rsa.PublicKey{N: n, E: 65537}
	}
	for name, test := range map[string]struct {
		keys string
		want int
	}{
		"good":                    {good, 1},
		"broken neighbours":       {`5,{},{"kty":"RSA"},{"kty":"EC","crv":"P-256","x":"AA","y":"AA"},` + good, 1},
		"unknown types":           {`{"kty":"OKP","crv":"Ed448","x":"AA"},{"kty":"AKP","alg":"ML-DSA-44"},` + good, 1},
		"symmetric":               {`{"kty":"oct","k":"c2VjcmV0"}`, 0},
		"for encryption":          {with(`"use":"enc"`), 0},
		"repeated use":            {with(`"use":"enc","use":"sig"`), 0},
		"for another algorithm":   {with(`"alg":"RSA-OAEP"`), 0},
		"HMAC algorithm":          {with(`"alg":"HS256"`), 0},
		"certificate is not read": {with(`"x5c":["broken"]`), 1},
		"private key":             {with(`"d":"AQAB"`), 1},
		"too long":                {member(sized(maxRSABits+1), "huge"), 0},
		"too short":               {member(sized(minRSABits-1), "small"), 0},
		"1024 bits":               {member(sized(1024), "small"), 0},
		"shortest and longest":    {member(sized(minRSABits), "a") + "," + member(sized(maxRSABits), "b"), 2},
		"repeated member":         {`{"kty":"RSA","kty":"EC"},` + good, 1},
		"invalid UTF-8":           {"{\"kty\":\"x\xff\"}," + good, 1},
		"too many":                {strings.Repeat(good+",", maxKeys) + good, 0},
	} {
		keys := parseKeys([]byte(`{"keys":[`+test.keys+`]}`), decodeKey)
		if len(keys) != test.want {
			t.Errorf("%s: %d keys, want %d", name, len(keys), test.want)
		}
		for _, key := range keys {
			if _, ok := key.Key.(*rsa.PublicKey); !ok {
				t.Errorf("%s: key of type %T", name, key.Key)
			}
		}
	}
}

func TestNewChecksOptions(t *testing.T) {
	good := Options{Issuer: "https://id.example/realms/a/", ClientID: "c", ClientSecret: "leak-me", RedirectURL: "https://app.example/cb", MasterKey: masterKey}
	if _, err := New(good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Options){
		"no issuer":         func(o *Options) { o.Issuer = "" },
		"http":              func(o *Options) { o.Issuer = "http://id.example" },
		"query":             func(o *Options) { o.Issuer += "?a=leak-me" },
		"empty query":       func(o *Options) { o.Issuer += "?" },
		"fragment":          func(o *Options) { o.Issuer += "#" },
		"user":              func(o *Options) { o.Issuer = "https://u:leak-me@id.example" },
		"international":     func(o *Options) { o.Issuer = "https://bücher.example" },
		"no client":         func(o *Options) { o.ClientID = "" },
		"no secret":         func(o *Options) { o.ClientSecret = "" },
		"relative redirect": func(o *Options) { o.RedirectURL = "/cb" },
		"short key":         func(o *Options) { o.MasterKey = []byte("leak-me") },
	} {
		opts := good
		change(&opts)
		if _, err := New(opts); err == nil || strings.Contains(err.Error(), "leak-me") {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

// Every answer of this provider repeats what it was sent.
func TestNothingSecretInErrorsAndLogs(t *testing.T) {
	const marker = "body-marker"
	echo := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseForm()
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error":%q,"error_description":%q,"email":"person@example.com","id_token":"%s"}`,
				marker, r.Header.Get("Authorization")+r.PostForm.Encode(), marker)
		}
	}
	for _, path := range []string{oidctest.DiscoveryPath, oidctest.KeysPath, oidctest.TokenPath, oidctest.UserInfoPath, "claims"} {
		for _, status := range []int{200, 302, 400, 401, 500} {
			fake := oidctest.New(t)
			var log bytes.Buffer
			opts := options(fake)
			opts.Logger = slog.New(slog.NewJSONHandler(&log, nil))
			now := time.Now()
			opts.now = func() time.Time { return now }
			p := newProvider(t, opts)
			request := StartRequest{Purpose: PurposeSignIn, Invite: "invite-token"}
			location, cookie, err := p.Start(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			query := fake.Approve(t, location)
			fake.IDToken = func(c map[string]any) {
				c["email"] = nil
				if path == "claims" {
					c["email"], c["aud"] = "person@example.com", marker
				}
			}
			if path == oidctest.DiscoveryPath {
				p.discovered.loadedAt = now.Add(-freshFor) // makes the refresh fail and log
				p.clientSecret = func() string { return "wrong" }
			}
			if path != "claims" {
				fake.Handle(path, echo(status))
			}
			back, identity, err := p.Finish(context.Background(), cookie, query)
			if err == nil {
				t.Fatalf("%s %d: no error", path, status)
			}
			logger := slog.New(slog.NewTextHandler(&log, nil))
			logger.Error("failed", "error", err, "request", back, "identity", identity, "options", opts)
			logger.Error("failed", "identity", Identity{Email: "person@example.com", Subject: "subject-1", Name: "Test Person"})
			fmt.Fprintf(&log, "%v %+v %#v %s", err, err, err, Identity{Email: "person@example.com", Subject: "subject-1"})
			sealed, _ := p.openLogin(cookie)
			values, _ := url.ParseQuery(query)
			for name, secret := range map[string]string{
				"code": values.Get("code"), "state": sealed.State, "nonce": sealed.Nonce, "verifier": sealed.Verifier,
				"client secret": "client-secret", "encoded secret": url.QueryEscape(fake.ClientSecret), "access token": "access-",
				"token": "eyJ", "body": marker, "email": "person@", "encoded email": "person%40", "subject": "subject-1",
				"invitation": "invite-token", "master key": string(masterKey), "cookie": cookie, "basic": "Basic ", "bearer": "Bearer ",
			} {
				if secret == "" || strings.Contains(log.String(), secret) {
					t.Errorf("%s %d: %s in the output (or empty): %s", path, status, name, log.String())
				}
			}
			if path == oidctest.DiscoveryPath && !strings.Contains(log.String(), "refresh failed") {
				t.Error("the failed refresh was not logged")
			}
		}
	}
}
