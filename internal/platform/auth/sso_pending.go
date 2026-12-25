package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/store"
)

type pendingPurpose string

const (
	pendingSignIn pendingPurpose = "signin"
	pendingReauth pendingPurpose = "reauth"
	pendingShown  pendingPurpose = "shown"
)

// pending is a completed step at the provider that something else must follow.
// It is kept in a sealed cookie. It holds no name or subject, and an address
// only for pendingShown.
type pending struct {
	Purpose pendingPurpose `json:"p"`
	ID      []byte         `json:"i"` // accepted once
	Issuer  string         `json:"s"`
	Created time.Time      `json:"c"`
	UserID  int64          `json:"u"`
	Next    string         `json:"x,omitempty"`
	// Epoch is the account's SignInEpoch at the provider's step, for pendingSignIn.
	Epoch int64 `json:"e,omitempty"`
	// SessionHash is the session it belongs to; empty for pendingSignIn.
	SessionHash []byte `json:"h,omitempty"`
	// ConfirmedAt is when the person confirmed at the provider, for pendingReauth.
	ConfirmedAt time.Time `json:"a,omitzero"`
	// Email is the address at the provider, for pendingShown. It is kept nowhere else.
	Email string `json:"m,omitempty"`
}

func (s *sso) seal(p pending, now time.Time) string {
	_, p.ID = platformcrypto.NewToken("")
	p.Issuer, p.Created = s.Issuer, now
	plain, err := json.Marshal(p)
	if err != nil {
		return "" // opens as expired
	}
	return base64.RawURLEncoding.EncodeToString(s.box.Seal(plain))
}

func (s *sso) open(cookie string, now time.Time, ttl time.Duration) (pending, bool) {
	if cookie == "" || len(cookie) > maxSealedState {
		return pending{}, false
	}
	sealed, err := base64.RawURLEncoding.Strict().DecodeString(cookie)
	if err != nil {
		return pending{}, false
	}
	plain, err := s.box.Open(sealed)
	if err != nil {
		return pending{}, false
	}
	var p pending
	if json.Unmarshal(plain, &p) != nil || len(p.ID) == 0 || p.UserID == 0 || p.Issuer != s.Issuer {
		return pending{}, false
	}
	age := now.Sub(p.Created)
	return p, age >= -reauthClockSkew && age < ttl
}

// usePending runs check and then marks p as used. A cookie that was used before
// is ErrSSOExpired; a check that fails leaves it usable.
func (a *Auth) usePending(ctx context.Context, p pending, now time.Time, check func() error) error {
	var used bool
	if err := a.store.Pool.QueryRow(ctx, `select exists(select 1 from used_sign_in_answers where id_hash=$1)`, p.ID).Scan(&used); err != nil {
		return err
	}
	if used {
		return ErrSSOExpired
	}
	if err := check(); err != nil {
		return err
	}
	first, err := store.UseSignInAnswer(ctx, a.store.Pool, p.ID, now.Add(ssoAnswerTTL))
	if err == nil && !first {
		return ErrSSOExpired
	}
	return err
}
