package oidc

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// LoginTTL is how long a sign-in may take at the provider.
const LoginTTL = 10 * time.Minute

const (
	sealInfo       = "supermetry/oidc-login/v1"
	maxNext        = 1024
	maxInvite      = 256
	maxSessionHash = 64
	maxCookie      = 3800 // browsers drop cookies above 4096 bytes with name and attributes
	clockTolerance = time.Minute
)

// Purpose says what a completed sign-in is for.
type Purpose string

const (
	PurposeSignIn Purpose = "signin"
	PurposeLink   Purpose = "link"   // connect the identity to the signed-in account
	PurposeReauth Purpose = "reauth" // prove presence again
)

// asksAgain reports whether the provider must ask who the person is, even if
// someone is signed in there. Connecting is one of them: the browser may be
// signed in at the provider as somebody else.
func (p Purpose) asksAgain() bool { return p == PurposeLink || p == PurposeReauth }

// StartRequest describes a new sign-in. UserID and SessionHash are required
// for PurposeLink and PurposeReauth and must be empty for PurposeSignIn.
type StartRequest struct {
	Purpose     Purpose
	Next        string // see LocalPath; empty for the default page
	Invite      string `json:"-"` // invitation token, only for PurposeSignIn
	UserID      int64
	SessionHash []byte `json:"-"`
}

func (r StartRequest) valid() bool {
	signedIn := r.UserID > 0 && len(r.SessionHash) > 0 && len(r.SessionHash) <= maxSessionHash
	switch r.Purpose {
	case PurposeSignIn:
		if r.UserID != 0 || len(r.SessionHash) != 0 {
			return false
		}
	case PurposeLink, PurposeReauth:
		if !signedIn || r.Invite != "" {
			return false
		}
	default:
		return false
	}
	return (r.Next == "" || LocalPath(r.Next)) && len(r.Invite) <= maxInvite && utf8.ValidString(r.Invite)
}

// LogValue keeps the invitation token and the session hash out of logs.
func (r StartRequest) LogValue() slog.Value { return slog.StringValue(r.String()) }
func (r StartRequest) String() string       { return "sign-in for " + string(r.Purpose) }

func (r StartRequest) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, r.String()) }

// login is the sealed content of the login cookie.
type login struct {
	State       string    `json:"s"`
	Nonce       string    `json:"n"`
	Verifier    string    `json:"v"`
	Issuer      string    `json:"i"`
	Created     time.Time `json:"c"`
	Purpose     Purpose   `json:"p"`
	Next        string    `json:"x,omitempty"`
	Invite      string    `json:"t,omitempty"`
	UserID      int64     `json:"u,omitempty"`
	SessionHash []byte    `json:"h,omitempty"`
}

// LogValue, String and Format keep the content out of logs.
func (l login) LogValue() slog.Value       { return slog.StringValue(l.String()) }
func (l login) String() string             { return "login cookie for " + string(l.Purpose) }
func (l login) Format(w fmt.State, _ rune) { _, _ = io.WriteString(w, l.String()) }

func (l login) request() StartRequest {
	return StartRequest{Purpose: l.Purpose, Next: l.Next, Invite: l.Invite, UserID: l.UserID, SessionHash: l.SessionHash}
}

func (p *Provider) sealLogin(l login) (string, error) {
	plain, err := json.Marshal(l)
	if err != nil {
		return "", errors.New("encode login cookie")
	}
	cookie := base64.RawURLEncoding.EncodeToString(p.box.Seal(plain))
	if len(cookie) > maxCookie {
		return "", errors.New("login cookie is too large")
	}
	return cookie, nil
}

func (p *Provider) openLogin(cookie string) (login, error) {
	refused := fail(StepCallback, ClassLogin)
	if cookie == "" || len(cookie) > maxCookie {
		return login{}, refused
	}
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(cookie)
	if err != nil {
		return login{}, refused
	}
	plain, err := p.box.Open(sealed)
	if err != nil {
		return login{}, refused
	}
	var l login
	if json.Unmarshal(plain, &l) != nil || l.State == "" || l.Nonce == "" || l.Verifier == "" ||
		l.Issuer != p.opts.Issuer || !l.request().valid() {
		return login{}, refused
	}
	if age := p.opts.now().Sub(l.Created); age >= LoginTTL || age < -clockTolerance {
		return login{}, fail(StepCallback, ClassLoginExpired)
	}
	return l, nil
}

// LocalPath reports whether next is a path on this server that is safe to
// redirect to. It refuses everything a browser could read as another origin,
// including after it removes dot segments.
func LocalPath(next string) bool {
	if len(next) > maxNext || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.Contains(next, `\`) || !utf8.ValidString(next) ||
		strings.ContainsFunc(next, unicode.IsControl) {
		return false
	}
	parsed, err := url.Parse(next)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil ||
		strings.Contains(parsed.Path, "//") || strings.Contains(parsed.Path, `\`) {
		return false
	}
	for segment := range strings.SplitSeq(parsed.Path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// randomToken returns 32 random bytes as 43 URL-safe characters, which is also
// a valid PKCE verifier.
func randomToken() string {
	value := make([]byte, 32)
	rand.Read(value) // never fails, see crypto/rand
	return base64.RawURLEncoding.EncodeToString(value)
}
