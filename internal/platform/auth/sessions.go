package auth

import (
	"context"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/store"
)

const sessionIdleTimeout = 14 * 24 * time.Hour

var sessionIDEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

type Session struct {
	UserID      int64
	ExpiresAt   time.Time
	DeviceLabel string
	// ImpersonatedBy is the instance admin signed in as UserID; zero for the
	// user's own session.
	ImpersonatedBy int64
	// secondFactorDone means that the provider enforced one at the sign-in.
	secondFactorDone bool
}

type SessionInfo struct {
	IPAddress   string
	CountryCode string
	Browser     string
	Current     bool
	ID          string
	CreatedAt   time.Time
	LastSeenAt  time.Time
	ExpiresAt   time.Time
	DeviceLabel string
}

// Session returns the session of the cookie, or false when nobody is signed in
// with it. An error means that this could not be checked.
func (a *Auth) Session(ctx context.Context, cookieValue string) (Session, bool, error) {
	return a.session(ctx, cookieValue, true)
}

// SessionForRequest excludes known read/poll endpoints from activity updates.
// Authentication, expiry and revocation checks still run on every request.
func (a *Auth) SessionForRequest(r *http.Request, cookieValue string) (Session, bool, error) {
	session, ok, err := a.session(r.Context(), cookieValue, sessionRequestIsActive(r))
	if err != nil || !ok {
		return Session{}, false, err
	}
	if a.policy != nil && !session.secondFactorDone {
		setupRequired, graceExpired, err := a.policy.RequiresTwoFactorSetup(r.Context(), session.UserID, a.clock.Now())
		if err != nil {
			return Session{}, false, lookupFailed("two-factor policy", err)
		}
		if setupRequired && graceExpired && !twoFactorRecoveryRequest(r) {
			return Session{}, false, nil
		}
	}
	return session, true, nil
}

// SecondFactorByProvider reports whether the session satisfies the two-factor
// policy because the provider enforced a second factor at the sign-in.
func (a *Auth) SecondFactorByProvider(ctx context.Context, cookieValue string) (bool, error) {
	if a.sso == nil || !a.sso.ProviderMFA {
		return false, nil
	}
	session, ok, err := a.session(ctx, cookieValue, false)
	return ok && session.secondFactorDone, err
}

func twoFactorRecoveryRequest(r *http.Request) bool {
	switch r.URL.Path {
	// Without a password, setting up a second factor needs a confirmation at
	// the provider first.
	case "/api/private/me", "/api/private/auth/logout", "/api/private/auth/oidc/begin":
		return true
	}
	return strings.HasPrefix(r.URL.Path, "/api/private/me/totp")
}

func sessionRequestIsActive(r *http.Request) bool {
	path := r.URL.Path
	// Query uses POST, but is read-only and polled.
	if path == "/api/private/query" {
		return false
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		switch path {
		case "/api/private/me/sessions", "/api/private/realtime", "/api/private/realtime/summary", "/api/private/realtime/stream", "/api/private/health":
			return false
		}
		// Installation status and import progress are polled by the dashboard.
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) >= 4 && parts[0] == "api" && parts[1] == "private" && parts[2] == "sites" {
			if len(parts) == 4 || (len(parts) == 5 && parts[4] == "imports") {
				return false
			}
		}
	}
	return true
}

func (a *Auth) session(ctx context.Context, cookieValue string, activity bool) (Session, bool, error) {
	hash := platformcrypto.HashToken(cookieValue)
	record, err := a.store.SessionByHash(ctx, hash)
	if err != nil {
		return Session{}, false, lookupFailed("session", err)
	}
	now := a.clock.Now()
	if !now.Before(record.ExpiresAt) || now.Sub(record.LastSeenAt) >= sessionIdleTimeout {
		_ = a.store.DeleteSession(ctx, hash)
		return Session{}, false, nil
	}
	// The hard expiry is independent of expires_at and of activity: nothing
	// extends it. An impersonation session must carry one.
	if (record.HardExpiresAt != nil && !now.Before(*record.HardExpiresAt)) || (record.ImpersonatedBy != 0 && record.HardExpiresAt == nil) {
		_ = a.store.DeleteSession(ctx, hash)
		return Session{}, false, nil
	}
	if record.ImpersonatedBy != 0 {
		active, err := a.store.ImpersonatorActive(ctx, record.ImpersonatedBy)
		if err != nil {
			return Session{}, false, lookupFailed("impersonator", err)
		}
		if !active {
			_ = a.store.DeleteSession(ctx, hash)
			return Session{}, false, nil
		}
	}
	user, err := a.store.UserByID(ctx, record.UserID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Session{}, false, lookupFailed("user", err) // the session may be fine, so it stays
	}
	if err != nil || user.DisabledAt != nil || user.PasswordResetRequired {
		_ = a.store.DeleteSession(ctx, hash)
		return Session{}, false, nil
	}
	if activity && now.Sub(record.LastSeenAt) >= time.Minute {
		if err := a.store.TouchSession(ctx, hash, now); err != nil {
			return Session{}, false, lookupFailed("session activity", err)
		}
	}
	return Session{UserID: record.UserID, ExpiresAt: record.ExpiresAt, DeviceLabel: record.DeviceLabel, ImpersonatedBy: record.ImpersonatedBy,
		secondFactorDone: a.sso != nil && a.sso.ProviderMFA && record.AuthMethod == store.AuthMethodOIDC}, true, nil
}

// lookupFailed logs why a session could not be checked and returns the error. A
// missing row is an answer and no error: nobody is signed in.
func lookupFailed(what string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if !errors.Is(err, context.Canceled) { // the client went away
		slog.Error("check session", "lookup", what, "error", err)
	}
	return fmt.Errorf("check session: %s: %w", what, err)
}

func (a *Auth) Logout(ctx context.Context, cookieValue string) error {
	return a.store.DeleteSession(ctx, platformcrypto.HashToken(cookieValue))
}

func (a *Auth) Sessions(ctx context.Context, userID int64) ([]SessionInfo, error) {
	records, err := a.store.SessionsForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	sessions := make([]SessionInfo, 0, len(records))
	now := a.clock.Now()
	for _, record := range records {
		if !now.Before(record.ExpiresAt) || now.Sub(record.LastSeenAt) >= sessionIdleTimeout || (record.HardExpiresAt != nil && !now.Before(*record.HardExpiresAt)) {
			_ = a.store.DeleteSession(ctx, record.IDHash)
			continue
		}
		sessions = append(sessions, SessionInfo{
			ID:          sessionIDEncoding.EncodeToString(record.IDHash),
			CreatedAt:   record.CreatedAt,
			LastSeenAt:  record.LastSeenAt,
			ExpiresAt:   record.ExpiresAt,
			DeviceLabel: record.DeviceLabel,
			IPAddress:   record.IPAddress, CountryCode: record.CountryCode, Browser: record.Browser,
		})
	}
	return sessions, nil
}

func (a *Auth) Revoke(ctx context.Context, userID int64, sessionID string) error {
	hash, err := sessionIDEncoding.DecodeString(sessionID)
	if err != nil || len(hash) != 32 {
		return ErrInvalid
	}
	return a.store.Tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `delete from user_sessions where user_id=$1 and id_hash=$2`, userID, hash)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return writeUserAudits(ctx, tx, userID, "session.revoked")
	})
}

// RevokeOthers preserves the session named by the authenticated cookie and
// revokes every other session for the same user, with sign-ins under way.
func (a *Auth) RevokeOthers(ctx context.Context, userID int64, cookieValue string) error {
	if cookieValue == "" {
		return ErrInvalid
	}
	return a.store.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := store.EndSignIns(ctx, tx, userID, platformcrypto.HashToken(cookieValue)); err != nil {
			return err
		}
		return writeUserAudits(ctx, tx, userID, "sessions.revoked_all")
	})
}

// IsCurrentSession compares the public revocation identifier, never the token.
func IsCurrentSession(id, cookieValue string) bool {
	return cookieValue != "" && id == sessionIDEncoding.EncodeToString(platformcrypto.HashToken(cookieValue))
}
