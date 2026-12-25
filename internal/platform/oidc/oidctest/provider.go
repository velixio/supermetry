// Package oidctest runs a small OpenID Connect provider for tests. It checks
// clients, codes and PKCE like a real one, and can be told to misbehave.
package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// Paths of the endpoints, for Handle and Requests.
const (
	DiscoveryPath = "/.well-known/openid-configuration"
	AuthorizePath = "/authorize"
	TokenPath     = "/token"
	KeysPath      = "/keys"
	UserInfoPath  = "/userinfo"
)

// Provider is a running fake provider. Change its fields only between requests.
type Provider struct {
	ClientID, ClientSecret, RedirectURL string
	Now                                 func() time.Time

	// Metadata, IDToken and UserInfo change the answers before they are sent.
	// Setting a member to nil removes it.
	Metadata func(map[string]any)
	IDToken  func(map[string]any)
	UserInfo func(map[string]any)
	// Sign replaces the signing of ID tokens.
	Sign func(claims map[string]any) string
	// Response changes the parameters sent back to the client.
	Response func(url.Values)

	server *httptest.Server

	mu       sync.Mutex
	key      signingKey
	codes    map[string]authorization
	tokens   map[string]bool
	handlers map[string]http.HandlerFunc
	requests map[string]int
}

type signingKey struct {
	id  string
	key crypto.Signer
	alg jose.SignatureAlgorithm
}

type authorization struct {
	challenge, nonce, redirect string
}

// New starts a provider on a loopback address over plain HTTP.
func New(t testing.TB) *Provider { return start(t, httptest.NewServer) }

// NewTLS starts a provider with a certificate from Certificates, which is valid
// for example.com and 127.0.0.1.
func NewTLS(t testing.TB) *Provider { return start(t, httptest.NewTLSServer) }

func start(t testing.TB, listen func(http.Handler) *httptest.Server) *Provider {
	p := &Provider{
		ClientID: "supermetry", ClientSecret: "client-secret/+ value", RedirectURL: "https://app.example/callback", Now: time.Now,
		codes: map[string]authorization{}, tokens: map[string]bool{},
		handlers: map[string]http.HandlerFunc{}, requests: map[string]int{},
	}
	p.Rotate()
	p.server = listen(http.HandlerFunc(p.serve))
	t.Cleanup(p.server.Close)
	return p
}

func (p *Provider) Issuer() string { return p.server.URL }

func (p *Provider) Certificates() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(p.server.Certificate())
	return pool
}

// Handle replaces one endpoint; nil restores it.
func (p *Provider) Handle(path string, handler http.HandlerFunc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.handlers[path] = handler
}

// Requests counts the requests to one endpoint.
func (p *Provider) Requests(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.requests[path]
}

// Rotate replaces the signing key with a new one under a new ID.
func (p *Provider) Rotate() { p.RotateTo(jose.RS256) }

// RotateTo is Rotate with another algorithm, which discovery then offers.
func (p *Provider) RotateTo(algorithm jose.SignatureAlgorithm) {
	var key crypto.Signer
	var err error
	switch algorithm {
	case jose.ES256:
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case jose.ES384:
		key, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case jose.ES512:
		key, err = ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	case jose.EdDSA:
		_, key, err = ed25519.GenerateKey(rand.Reader)
	default:
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	}
	if err != nil {
		panic(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.key = signingKey{id: "key-" + random(), key: key, alg: algorithm}
}

// Key returns the current signing key and its ID.
func (p *Provider) Key() (string, crypto.Signer) {
	key := p.current()
	return key.id, key.key
}

func (p *Provider) current() signingKey {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.key
}

// Approve plays the person at the provider who agrees to the request at
// location, and returns the query sent back to the client.
func (p *Provider) Approve(t testing.TB, location string) string {
	t.Helper()
	parsed, err := url.Parse(location)
	if err != nil || !strings.HasPrefix(location, p.Issuer()+AuthorizePath+"?") {
		t.Fatalf("unexpected authorization address %q: %v", location, err)
	}
	query := parsed.Query()
	for name, want := range map[string]string{
		"response_type": "code", "client_id": p.ClientID, "redirect_uri": p.RedirectURL,
		"scope": "openid email profile", "code_challenge_method": "S256",
	} {
		if got := query[name]; len(got) != 1 || got[0] != want {
			t.Fatalf("authorization request has %s = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"state", "nonce", "code_challenge"} {
		if len(query.Get(name)) != 43 {
			t.Fatalf("authorization request has %s of %d characters, want 43", name, len(query.Get(name)))
		}
	}
	code := "code-" + random()
	p.mu.Lock()
	p.codes[code] = authorization{challenge: query.Get("code_challenge"), nonce: query.Get("nonce"), redirect: p.RedirectURL}
	p.mu.Unlock()
	response := url.Values{"code": {code}, "state": {query.Get("state")}}
	if p.Response != nil {
		p.Response(response)
	}
	return response.Encode()
}

func (p *Provider) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.requests[r.URL.Path]++
	handler := p.handlers[r.URL.Path]
	p.mu.Unlock()
	switch {
	case handler != nil:
		handler(w, r)
	case r.URL.Path == DiscoveryPath:
		answer(w, 200, p.metadata())
	case r.URL.Path == KeysPath:
		key := p.current()
		answer(w, 200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.key.Public(), KeyID: key.id, Use: "sig", Algorithm: string(key.alg)}}})
	case r.URL.Path == TokenPath:
		p.token(w, r)
	case r.URL.Path == UserInfoPath:
		p.userInfo(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (p *Provider) metadata() map[string]any {
	return changed(p.Metadata, map[string]any{
		"issuer":                                p.Issuer(),
		"authorization_endpoint":                p.Issuer() + AuthorizePath,
		"token_endpoint":                        p.Issuer() + TokenPath,
		"jwks_uri":                              p.Issuer() + KeysPath,
		"userinfo_endpoint":                     p.Issuer() + UserInfoPath,
		"id_token_signing_alg_values_supported": []string{string(p.current().alg), "HS256", "none"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
	})
}

// accepts reports whether discovery announces a client authentication method.
// Without a list only client_secret_basic counts (Discovery, section 3).
func (p *Provider) accepts(method string) bool {
	announced, ok := p.metadata()["token_endpoint_auth_methods_supported"].([]string)
	return slices.Contains(announced, method) || !ok && method == "client_secret_basic"
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	id, secret, basic := r.BasicAuth()
	method := "client_secret_post"
	if basic {
		method = "client_secret_basic"
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostFormValue("client_id"), r.PostFormValue("client_secret")
	}
	if !p.accepts(method) || id != p.ClientID || secret != p.ClientSecret || basic && r.PostFormValue("client_secret") != "" {
		answer(w, 401, map[string]any{"error": "invalid_client"})
		return
	}
	code := r.PostFormValue("code")
	p.mu.Lock()
	granted, known := p.codes[code]
	delete(p.codes, code)
	p.mu.Unlock()
	challenge := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	if !known || r.PostFormValue("grant_type") != "authorization_code" || r.PostFormValue("redirect_uri") != granted.redirect ||
		base64.RawURLEncoding.EncodeToString(challenge[:]) != granted.challenge {
		answer(w, 400, map[string]any{"error": "invalid_grant"})
		return
	}
	now := p.Now()
	claims := changed(p.IDToken, map[string]any{
		"iss": p.Issuer(), "sub": "subject-1", "aud": p.ClientID, "nonce": granted.nonce,
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "auth_time": now.Unix(),
		"email": "person@example.com", "email_verified": true, "name": "Test Person",
	})
	sign := p.Sign
	if sign == nil {
		sign = p.SignToken
	}
	access := "access-" + random()
	p.mu.Lock()
	p.tokens[access] = true
	p.mu.Unlock()
	answer(w, 200, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": 300, "id_token": sign(claims)})
}

func (p *Provider) userInfo(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	p.mu.Lock()
	known := p.tokens[token]
	p.mu.Unlock()
	if !known {
		answer(w, 401, map[string]any{"error": "invalid_token"})
		return
	}
	answer(w, 200, changed(p.UserInfo, map[string]any{
		"sub": "subject-1", "email": "person@example.com", "email_verified": true, "name": "Test Person",
	}))
}

// SignToken signs claims with the current key.
func (p *Provider) SignToken(claims map[string]any) string {
	key := p.current()
	return Sign(key.alg, key.id, key.key, claims)
}

// Sign signs claims with any key.
func Sign(algorithm jose.SignatureAlgorithm, id string, key any, claims map[string]any) string {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: algorithm, Key: jose.JSONWebKey{Key: key, KeyID: id}},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		panic(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		panic(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		panic(err)
	}
	token, err := signed.CompactSerialize()
	if err != nil {
		panic(err)
	}
	return token
}

// Token builds a compact JWT by hand, so that tests can build wrong ones.
func Token(header, claims map[string]any, sign func(input []byte) []byte) string {
	input := encode(header) + "." + encode(claims)
	return input + "." + base64.RawURLEncoding.EncodeToString(sign([]byte(input)))
}

func encode(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

func changed(change func(map[string]any), value map[string]any) map[string]any {
	if change != nil {
		change(value)
	}
	maps.DeleteFunc(value, func(_ string, member any) bool { return member == nil })
	return value
}

func answer(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func random() string {
	value := make([]byte, 12)
	rand.Read(value)
	return fmt.Sprintf("%x", value)
}
