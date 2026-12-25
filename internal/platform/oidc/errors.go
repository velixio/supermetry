package oidc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"supermetry/internal/safehttp"
)

// Class is a fixed reason for a failure. Callers may show or log it.
type Class string

const (
	ClassUnavailable     Class = "unavailable"      // network failure or a 5xx answer
	ClassTimeout         Class = "timeout"          // no complete answer in time
	ClassBlockedAddress  Class = "blocked_address"  // see safehttp.GuardedDialRule
	ClassRedirect        Class = "redirect"         // the provider answered with a redirect
	ClassTooLarge        Class = "too_large"        // answer above the size limit
	ClassMetadata        Class = "metadata"         // unusable discovery document
	ClassIssuerMismatch  Class = "issuer_mismatch"  // discovery names another issuer
	ClassKeys            Class = "keys"             // unusable key set
	ClassClientAuth      Class = "client_auth"      // client ID or secret refused
	ClassCodeRejected    Class = "code_rejected"    // code used, expired or not ours
	ClassTokenResponse   Class = "token_response"   // refused or unreadable token answer
	ClassSignature       Class = "signature"        // malformed, unsigned or wrongly signed token
	ClassIssuer          Class = "issuer"           // iss of the token or the response
	ClassAudience        Class = "audience"         // aud or azp
	ClassNonce           Class = "nonce"            // token belongs to another sign-in
	ClassClock           Class = "clock"            // exp, nbf or iat; usually a wrong clock
	ClassClaims          Class = "claims"           // required claim missing or malformed
	ClassUserInfo        Class = "userinfo"         // unusable UserInfo answer
	ClassNotFresh        Class = "not_fresh"        // no fresh sign-in although the purpose asks for one
	ClassSubjectMismatch Class = "subject_mismatch" // UserInfo is about someone else
	ClassCallback        Class = "callback"         // malformed or repeated parameters
	ClassLogin           Class = "login"            // login cookie missing, changed or not ours
	ClassLoginExpired    Class = "login_expired"    // login cookie too old
	ClassState           Class = "state"            // response belongs to another sign-in
	ClassDenied          Class = "denied"           // the person or the provider said no
	ClassProvider        Class = "provider"         // any other error response
	ClassInternal        Class = "internal"         // recovered panic
)

// Step names the part of a sign-in that failed.
type Step string

const (
	StepDiscovery Step = "discovery"
	StepKeys      Step = "keys"
	StepToken     Step = "token"
	StepIDToken   Step = "id_token"
	StepUserInfo  Step = "userinfo"
	StepCallback  Step = "callback"
	StepStart     Step = "start"
)

// Error is the only error type of Start and Finish. It never wraps or quotes
// another error, because those can contain codes, tokens and response bodies.
type Error struct {
	Class  Class
	Step   Step
	Status int           // HTTP status of the provider, 0 without an answer
	Host   string        // host that was asked, empty if none was
	Hint   string        // fixed text for the operator, may be empty
	Skew   time.Duration // ClassClock: the token's issue time minus our time
}

func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "single sign-on: %s failed: %s", e.Step, e.Class)
	if e.Status != 0 {
		fmt.Fprintf(&b, ", status %d", e.Status)
	}
	if e.Host != "" {
		fmt.Fprintf(&b, ", host %s", e.Host)
	}
	if e.Skew != 0 {
		fmt.Fprintf(&b, ", token issued at our time %+d s", int64(e.Skew/time.Second))
	}
	if e.Hint != "" {
		fmt.Fprintf(&b, " (%s)", e.Hint)
	}
	return b.String()
}

// LogValue gives log lines one attribute per field.
func (e *Error) LogValue() slog.Value {
	attrs := []slog.Attr{slog.String("class", string(e.Class)), slog.String("step", string(e.Step))}
	if e.Status != 0 {
		attrs = append(attrs, slog.Int("status", e.Status))
	}
	if e.Host != "" {
		attrs = append(attrs, slog.String("host", e.Host))
	}
	if e.Skew != 0 {
		attrs = append(attrs, slog.Int64("skew_seconds", int64(e.Skew/time.Second)))
	}
	if e.Hint != "" {
		attrs = append(attrs, slog.String("hint", e.Hint))
	}
	return slog.GroupValue(attrs...)
}

func fail(step Step, class Class) *Error { return &Error{Step: step, Class: class} }

// recovered turns a panic into an error. The panic value is dropped: it can
// quote the input.
func recovered(step Step, err *error) {
	if recover() != nil {
		*err = fail(step, ClassInternal)
	}
}

func networkClass(err error) Class {
	var timeout net.Error
	switch {
	case errors.Is(err, safehttp.ErrBlockedAddress):
		return ClassBlockedAddress
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return ClassTimeout
	default:
		return ClassUnavailable
	}
}
