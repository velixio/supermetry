package oidc

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	maxSubject  = 255
	maxEmail    = 254
	maxName     = 200
	clockSkew   = 5 * time.Minute  // for nbf, iat and auth_time; exp has none
	maxTokenAge = 10 * time.Minute // the token was made for this exchange
)

type tokens struct {
	id, access string
}

// exchange trades the code for tokens, once: a second try with another client
// authentication would send a one-time code twice.
func (p *Provider) exchange(ctx context.Context, provider *metadata, code, verifier string) (tokens, error) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {p.opts.RedirectURL}, "code_verifier": {verifier},
	}
	if provider.secretInBody {
		form.Set("client_id", p.opts.ClientID)
		form.Set("client_secret", p.clientSecret())
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.token, strings.NewReader(form.Encode()))
	if err != nil {
		return tokens{}, fail(StepToken, ClassTokenResponse)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if !provider.secretInBody {
		// RFC 6749 section 2.3.1: both parts are form-encoded first.
		request.SetBasicAuth(url.QueryEscape(p.opts.ClientID), url.QueryEscape(p.clientSecret()))
	}
	status, body, err := p.fetch(StepToken, request)
	if err != nil {
		return tokens{}, err
	}
	var answer struct {
		ID     string `json:"id_token"`
		Access string `json:"access_token"`
		Error  string `json:"error"`
	}
	malformed := json.Unmarshal(body, &answer) != nil
	failure := fail(StepToken, ClassTokenResponse)
	failure.Status, failure.Host = status, request.URL.Host
	switch {
	case status == http.StatusUnauthorized, answer.Error == "invalid_client":
		failure.Class = ClassClientAuth
	case answer.Error == "invalid_grant":
		failure.Class = ClassCodeRejected
	case status == http.StatusOK && !malformed && answer.Error == "" && answer.ID != "" && answer.Access != "":
		return tokens{id: answer.ID, access: answer.Access}, nil
	}
	return tokens{}, failure
}

// claims are the members we read. Names are matched exactly and a repeated
// name is an error, unlike in the first version of encoding/json.
type claims struct {
	Issuer          string       `json:"iss"`
	Subject         string       `json:"sub"`
	Audience        audience     `json:"aud"`
	AuthorizedParty *string      `json:"azp"`
	Nonce           string       `json:"nonce"`
	Expiry          *numericDate `json:"exp"`
	IssuedAt        *numericDate `json:"iat"`
	NotBefore       *numericDate `json:"nbf"`

	AuthTime     lenient[numericDate] `json:"auth_time"`
	HostedDomain lenient[string]      `json:"hd"`
	profile
}

// profile holds the members shared by the ID token and UserInfo.
type profile struct {
	Email         lenient[string]  `json:"email"`
	EmailVerified lenient[boolean] `json:"email_verified"`
	Name          lenient[string]  `json:"name"`
}

// lenient ignores a value of the wrong type. Only for claims that no check
// depends on.
type lenient[T any] struct {
	value T
	set   bool // value is usable
	sent  bool // there is something, usable or not
}

func (l *lenient[T]) UnmarshalJSON(data []byte) error {
	var value T
	l.sent = string(data) != "null"
	if l.sent && json.Unmarshal(data, &value) == nil {
		l.value, l.set = value, true
	}
	return nil
}

type audience []string

func (a *audience) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil {
		*a = audience{one}
		return nil
	}
	return json.Unmarshal(data, (*[]string)(a))
}

type numericDate time.Time

func (d *numericDate) UnmarshalJSON(data []byte) error {
	var seconds float64
	if err := json.Unmarshal(data, &seconds); err != nil {
		return err
	}
	if seconds < 0 || seconds > 1e11 {
		return errors.New("date out of range")
	}
	*d = numericDate(time.Unix(int64(seconds), 0))
	return nil
}

// boolean also reads "true", which some providers send for email_verified.
type boolean bool

func (b *boolean) UnmarshalJSON(data []byte) error {
	*b = string(data) == "true" || string(data) == `"true"`
	return nil
}

// verify checks the signature and then the claims of an ID token.
func (p *Provider) verify(ctx context.Context, provider *metadata, raw, nonce string) (*claims, error) {
	payload, err := p.verifySignature(ctx, provider, raw)
	if err != nil {
		return nil, err
	}
	return p.checkClaims(payload, nonce)
}

// checkClaims applies OpenID Connect Core 1.0, section 3.1.3.7, to a payload
// whose signature is already verified.
func (p *Provider) checkClaims(payload []byte, nonce string) (*claims, error) {
	var c claims
	if json.Unmarshal(payload, &c) != nil {
		return nil, fail(StepIDToken, ClassClaims)
	}
	// Google documents both forms of its issuer.
	if c.Issuer != p.opts.Issuer && (p.opts.Issuer != "https://accounts.google.com" || c.Issuer != "accounts.google.com") {
		return nil, fail(StepIDToken, ClassIssuer)
	}
	if !slices.Contains(c.Audience, p.opts.ClientID) ||
		len(c.Audience) > 1 && c.AuthorizedParty == nil ||
		c.AuthorizedParty != nil && *c.AuthorizedParty != p.opts.ClientID {
		return nil, fail(StepIDToken, ClassAudience)
	}
	if !equal(c.Nonce, nonce) {
		return nil, fail(StepIDToken, ClassNonce)
	}
	if c.Expiry == nil || c.IssuedAt == nil || !validSubject(c.Subject) {
		return nil, fail(StepIDToken, ClassClaims)
	}
	now, issued := p.opts.now(), time.Time(*c.IssuedAt)
	if !now.Before(time.Time(*c.Expiry)) || issued.After(now.Add(clockSkew)) || issued.Before(now.Add(-maxTokenAge)) ||
		c.NotBefore != nil && time.Time(*c.NotBefore).After(now.Add(clockSkew)) {
		failure := fail(StepIDToken, ClassClock)
		failure.Skew = issued.Sub(now)
		return nil, failure
	}
	return &c, nil
}

func validSubject(subject string) bool {
	return subject != "" && len(subject) <= maxSubject && !strings.ContainsFunc(subject, unicode.IsControl)
}

// userInfo loads the profile when the ID token has no email.
func (p *Provider) userInfo(ctx context.Context, provider *metadata, accessToken, subject string) (profile, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, provider.userInfo, nil)
	if err != nil {
		return profile{}, fail(StepUserInfo, ClassUserInfo)
	}
	request.Header.Set("Authorization", "Bearer "+accessToken)
	status, body, err := p.fetch(StepUserInfo, request)
	if err != nil {
		return profile{}, err
	}
	failure := fail(StepUserInfo, ClassUserInfo)
	failure.Status, failure.Host = status, request.URL.Host
	var answer struct {
		Subject string `json:"sub"`
		profile
	}
	if status != http.StatusOK {
		return profile{}, failure
	}
	if json.Unmarshal(body, &answer) != nil {
		failure.Hint = "the answer is not plain JSON; signed answers are not supported"
		return profile{}, failure
	}
	if answer.Subject != subject {
		failure.Class = ClassSubjectMismatch
		return profile{}, failure
	}
	return answer.profile, nil
}

// cleanEmail returns "" for anything that cannot be an address.
func cleanEmail(value string) string {
	value = strings.TrimSpace(value)
	at := strings.LastIndexByte(value, '@')
	if at < 1 || at == len(value)-1 || len(value) > maxEmail ||
		strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) || bidiControl(r) }) {
		return ""
	}
	return value
}

// cleanName keeps a display name on one line, in reading order and short.
func cleanName(value string) string {
	value = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || bidiControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, value))
	if runes := []rune(value); len(runes) > maxName {
		value = strings.TrimSpace(string(runes[:maxName]))
	}
	return value
}

func bidiControl(r rune) bool { return unicode.Is(unicode.Bidi_Control, r) }
