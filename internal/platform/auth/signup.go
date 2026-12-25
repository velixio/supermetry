package auth

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
)

// ErrSetupRequired is returned while the server has no account: the first one is
// the administrator and is created with the setup link.
var ErrSetupRequired = errors.New("setup required")

// Signup creates an ordinary account that owns a new organization.
func (a *Auth) Signup(ctx context.Context, email, name, password, orgName, deviceLabel string) (string, error) {
	if a.passwordOff() {
		return "", ErrPasswordSignInOff
	}
	now := a.clock.Now()
	if !a.limits.allowClient(clientKey(ctx), now) {
		return "", ErrRateLimited
	}

	email = users.NormalizeEmail(email)
	name = strings.TrimSpace(name)
	orgName = strings.TrimSpace(orgName)
	if email == "" || name == "" || password == "" || orgName == "" {
		return "", ErrInvalid
	}
	if err := platformcrypto.ValidateNewPassword(password); err != nil {
		return "", err
	}
	passwordHash, err := platformcrypto.HashPassword(ctx, password)
	if err != nil {
		return "", err
	}

	var token string
	err = a.store.Tx(ctx, func(tx pgx.Tx) error {
		// An account can only be seen here once the setup that created it has
		// committed, so a signup never gets in ahead of a running setup.
		var initialized bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from users where not is_system)`).Scan(&initialized); err != nil {
			return err
		}
		if !initialized {
			return ErrSetupRequired
		}
		userID, err := store.CreateUser(ctx, tx, email, name, passwordHash, now)
		if err != nil {
			return err
		}
		orgID, err := store.CreateOrg(ctx, tx, orgName, userID)
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, authz.Principal{UserID: userID, OrgID: orgID}, "account.created", "user", userID, nil); err != nil {
			return err
		}
		token, err = a.createPasswordSession(ctx, tx, userID, deviceLabel, now)
		return err
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return "", ErrInvalid
		}
		return "", err
	}
	mail.SendWelcomeAsync(a.mail, a.baseURL, email, name)
	return token, nil
}
