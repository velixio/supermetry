// Package oidc signs people in through one OpenID Connect provider: the
// authorization code flow with PKCE, state and nonce. It knows nothing about
// accounts, sessions or HTTP routes. Start returns where to send the browser
// and the cookie to set; Finish checks the response and says who came back.
//
// Codes, tokens, secrets, provider answers and email addresses never appear in
// errors or logs of this package.
package oidc

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/safehttp"
)

// finishTimeout limits all requests of one callback together.
const finishTimeout = 15 * time.Second

// Options configures a Provider. All fields but AllowPrivate and Logger are
// required.
type Options struct {
	Issuer       string // compared exactly, including a trailing slash
	ClientID     string
	ClientSecret string `json:"-"`
	RedirectURL  string
	MasterKey    []byte `json:"-"` // seals the login cookie
	// AllowPrivate accepts an issuer in a private network, there also over
	// plain HTTP. Other hosts named by the provider stay public and https.
	AllowPrivate bool
	Logger       *slog.Logger

	// Replaced by tests.
	now            func() time.Time
	resolver       safehttp.Resolver
	dial           safehttp.DialContextFunc
	rootCAs        *x509.CertPool
	requestTimeout time.Duration
	finishTimeout  time.Duration
	decodeKey      func([]byte) (jose.JSONWebKey, error)
}

// LogValue, String and Format keep the client secret and the master key out of
// logs. Format covers every verb, including %#v and %d.
func (o Options) LogValue() slog.Value       { return slog.StringValue(o.String()) }
func (o Options) String() string             { return "OpenID Connect provider " + o.Issuer }
func (o Options) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, o.String()) }

// Provider is safe for concurrent use.
type Provider struct {
	opts Options // without the secrets
	// A function, because fmt prints unexported fields but never calls one.
	clientSecret func() string

	issuer     *url.URL
	client     *http.Client
	box        *platformcrypto.SecretBox
	discovered shared[*metadata]
	keys       shared[keySet]
}

func (p *Provider) LogValue() slog.Value       { return p.opts.LogValue() }
func (p *Provider) String() string             { return p.opts.String() }
func (p *Provider) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, p.String()) }

// New checks the options. It does not contact the provider.
func New(opts Options) (*Provider, error) {
	issuer, ok := parseHTTPURL(opts.Issuer)
	switch {
	case !ok || issuer.RawQuery != "" || issuer.ForceQuery:
		return nil, errors.New("issuer must be an absolute https URL without user, query or fragment")
	case issuer.Scheme == "http" && !opts.AllowPrivate:
		return nil, errors.New("issuer must use https unless private networks are allowed")
	case opts.ClientID == "" || opts.ClientSecret == "":
		return nil, errors.New("client ID and client secret are required")
	}
	if _, ok := parseHTTPURL(opts.RedirectURL); !ok {
		return nil, errors.New("redirect URL must be an absolute URL")
	}
	box, err := platformcrypto.NewSecretBox(opts.MasterKey, sealInfo)
	if err != nil {
		return nil, err
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.resolver == nil {
		opts.resolver = net.DefaultResolver
	}
	if opts.dial == nil {
		opts.dial = defaultDialer()
	}
	if opts.requestTimeout == 0 {
		opts.requestTimeout = requestTimeout
	}
	if opts.finishTimeout == 0 {
		opts.finishTimeout = finishTimeout
	}
	if opts.decodeKey == nil {
		opts.decodeKey = decodeKey
	}
	secret := opts.ClientSecret
	opts.ClientSecret, opts.MasterKey = "", nil
	p := &Provider{opts: opts, clientSecret: func() string { return secret }, issuer: issuer, box: box, client: newClient(strings.ToLower(issuer.Hostname()), opts)}
	report := func(err error) {
		opts.Logger.Warn("single sign-on: refresh failed, using the previous data", "error", err)
	}
	p.discovered = shared[*metadata]{step: StepDiscovery, now: opts.now, report: report}
	p.keys = shared[keySet]{step: StepKeys, now: opts.now, report: report}
	return p, nil
}

// Identity is a person as the provider describes them. Only Issuer and Subject
// identify an account; the other fields can change or be wrong.
type Identity struct {
	Issuer        string
	Subject       string
	Email         string // may be empty
	EmailVerified bool
	Name          string    // cleaned for display, may be empty
	HostedDomain  string    // Google's hd claim
	AuthTime      time.Time // when the person last proved who they are; zero if unknown
	LoginID       [32]byte  // the same for every answer to one Start; accept it once
}

// LogValue keeps the person out of logs.
func (i Identity) LogValue() slog.Value { return slog.StringValue(i.String()) }
func (i Identity) String() string       { return "identity at " + i.Issuer }

func (i Identity) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, i.String()) }

// MarshalJSON hides the person as well, because JSON log handlers do not ask
// nested values for LogValue. An Identity can therefore not be stored as JSON.
func (i Identity) MarshalJSON() ([]byte, error) { return json.Marshal(i.String()) }

// Start begins a sign-in. It returns the provider's address for the browser and
// the value of the login cookie, valid for LoginTTL.
func (p *Provider) Start(ctx context.Context, request StartRequest) (location, cookie string, err error) {
	defer recovered(StepStart, &err)
	if !request.valid() {
		return "", "", fail(StepStart, ClassLogin)
	}
	provider, err := p.metadata(ctx)
	if err != nil {
		return "", "", err
	}
	l := login{
		State: randomToken(), Nonce: randomToken(), Verifier: randomToken(),
		Issuer: p.opts.Issuer, Created: p.opts.now(),
		Purpose: request.Purpose, Next: request.Next, Invite: request.Invite,
		UserID: request.UserID, SessionHash: request.SessionHash,
	}
	cookie, err = p.sealLogin(l)
	if err != nil {
		return "", "", fail(StepStart, ClassLogin)
	}
	challenge := sha256.Sum256([]byte(l.Verifier))
	target := *provider.authorization
	query := target.Query()
	for name, value := range map[string]string{
		"response_type": "code", "client_id": p.opts.ClientID, "redirect_uri": p.opts.RedirectURL,
		"scope": "openid email profile", "state": l.State, "nonce": l.Nonce,
		"code_challenge":        base64.RawURLEncoding.EncodeToString(challenge[:]),
		"code_challenge_method": "S256",
	} {
		query.Set(name, value)
	}
	if request.Purpose.asksAgain() {
		query.Set("prompt", "login")
		query.Set("max_age", "0")
	}
	target.RawQuery = query.Encode()
	return target.String(), cookie, nil
}

// Finish checks the provider's response, given as the raw query of the
// callback, against the login cookie. The caller must clear the cookie in any
// case. The request is also returned with an error if the response belongs to
// it, so that the caller knows which page to go back to.
//
// For PurposeLink and PurposeReauth the caller must compare UserID and
// SessionHash with the current session, and for PurposeReauth the identity with
// the one connected to that user. Finish itself makes sure that both were a
// fresh sign-in: a provider can ignore the wish for one. Some providers
// never send auth_time, although the specification requires it here. Then
// nothing shows that the person was asked and AuthTime is zero. For
// PurposeReauth the caller must then ask for something else as well.
//
// The same cookie can finish more than once until it expires, and the provider
// then answers without asking the person again. The caller must accept each
// LoginID only once, and take the time of the confirmation from AuthTime.
func (p *Provider) Finish(ctx context.Context, cookie, rawQuery string) (request StartRequest, identity Identity, err error) {
	defer func() {
		if err != nil {
			identity = Identity{}
		}
	}()
	defer recovered(StepCallback, &err)
	ctx, cancel := context.WithTimeout(ctx, p.opts.finishTimeout)
	defer cancel()

	answer, err := parseResponse(rawQuery)
	if err != nil {
		return StartRequest{}, Identity{}, err
	}
	l, err := p.openLogin(cookie)
	if err != nil {
		return StartRequest{}, Identity{}, err
	}
	if !equal(answer.state, l.State) {
		return StartRequest{}, Identity{}, fail(StepCallback, ClassState)
	}
	request = l.request()
	provider, err := p.metadata(ctx)
	if err != nil {
		return request, Identity{}, err
	}
	if answer.hasIssuer && answer.issuer != p.opts.Issuer || !answer.hasIssuer && provider.responseIss {
		return request, Identity{}, fail(StepCallback, ClassIssuer)
	}
	if answer.failure != "" {
		return request, Identity{}, responseError(answer.failure)
	}
	received, err := p.exchange(ctx, provider, answer.code, l.Verifier)
	if err != nil {
		return request, Identity{}, err
	}
	verified, err := p.verify(ctx, provider, received.id, l.Nonce)
	if err != nil {
		return request, Identity{}, err
	}
	var authTime time.Time
	if at := time.Time(verified.AuthTime.value); verified.AuthTime.set && !at.After(p.opts.now().Add(clockSkew)) {
		authTime = at
	}
	if l.Purpose.asksAgain() && verified.AuthTime.sent && !freshSignIn(authTime, time.Time(*verified.IssuedAt), l.Created, p.opts.now()) {
		failure := fail(StepIDToken, ClassNotFresh)
		failure.Hint = "the provider did not ask the person to sign in again"
		if authTime.IsZero() {
			failure.Hint = "the provider sent no usable auth_time"
		}
		return request, Identity{}, failure
	}
	// Email, its verification and the name always come from the same answer.
	person := verified.profile
	if cleanEmail(person.Email.value) == "" && provider.userInfo != "" {
		if person, err = p.userInfo(ctx, provider, received.access, verified.Subject); err != nil {
			return request, Identity{}, err
		}
	}
	identity = Identity{
		Issuer: p.opts.Issuer, Subject: verified.Subject,
		Email: cleanEmail(person.Email.value), Name: cleanName(person.Name.value),
		HostedDomain: verified.HostedDomain.value, AuthTime: authTime,
		LoginID: sha256.Sum256([]byte(l.State)),
	}
	identity.EmailVerified = identity.Email != "" && bool(person.EmailVerified.value)
	return request, identity, nil
}

// freshSignIn reports whether the person signed in at the provider after the
// login was created. auth and issued come from the provider's clock, created
// and now from ours, so each pair is only compared within itself: the sign-in
// may not be older, when the token was issued, than our login is now.
//
// Two limits cover what this cannot see. A sign-in after the token was issued
// means that the provider's clock went back. And a provider can issue the token
// before the code reaches us, which makes an old sign-in look younger by that
// delay; comparing the clocks directly, with the usual allowance, limits this.
func freshSignIn(auth, issued, created, now time.Time) bool {
	age := issued.Sub(auth)
	return age >= -clockTolerance && age <= now.Sub(created)+clockTolerance &&
		!auth.Before(created.Add(-clockSkew-clockTolerance))
}

func equal(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
