package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
)

const resetLifetime = time.Hour

// Confirmations per minute, by client and by the user whose link it is. They are
// charged before hashing, because an abandoned confirmation leaves its link
// usable.
const (
	resetConfirmClientAttempts = 20
	resetConfirmUserAttempts   = 5
)

// setupLifetime is how long the first-password link of a newly created
// account stays valid: longer than a reset, since the email is unexpected.
const setupLifetime = 24 * time.Hour

// RequestReset is StartReset for the sign-in page. It answers the same, with the same
// work, whether the address has an account or not: the account is looked up and the
// email sent in the background. Older links stay valid until one is used. The error is
// ErrRateLimited or that of the database.
func (a *Auth) RequestReset(ctx context.Context, email string) error {
	address := users.NormalizeEmail(email)
	if !a.limits.allowReset(address, clientKey(ctx), a.clock.Now()) {
		return ErrRateLimited
	}
	// Says that the database is down, which would otherwise look like success.
	if _, err := a.store.Pool.Exec(ctx, `select 1`); err != nil {
		return err
	}
	return a.mailQueue.add(&mailJob{
		kind: "password link", key: address, client: clientKey(ctx), sender: a.mail,
		prepare: func(ctx context.Context) (mail.Message, bool) {
			if !a.mail.Enabled() {
				return mail.Message{}, false
			}
			user, err := a.store.UserByEmail(ctx, address)
			if errors.Is(err, pgx.ErrNoRows) || err == nil && user.DisabledAt != nil {
				return mail.Message{}, false
			}
			var link passwordLink
			if err == nil {
				link, err = a.newPasswordLink(ctx, user, linkOptions{})
			}
			if err != nil && !errors.Is(err, errUserChanged) {
				slog.Error("prepare password link", "error", err)
			}
			return link.message, err == nil
		},
	})
}

// StartReset emails a one-time password reset link. It returns the link
// instead when mail is not configured. An account that has never signed in
// (created for someone who has not set a password yet) gets the account setup
// email instead, so "send the link again" never reads as a reset. The new link ends
// the older ones once the mail server has the email. The caller waits for that; see
// RequestReset for the sign-in page.
func (a *Auth) StartReset(ctx context.Context, email string) (string, error) {
	return a.startPasswordLink(ctx, email, linkOptions{})
}

// OperatorReset is StartReset for someone at the server's command line, and is
// recorded in the instance audit log. With printed it never emails the link but
// returns it, for when mail does not work either; the result is "" when no
// account has the address. It sends the email itself: the process ends right after.
func (a *Auth) OperatorReset(ctx context.Context, email string, printed bool) (string, error) {
	return a.startPasswordLink(ctx, email, linkOptions{printed: printed, operator: true})
}

// StartAccountSetup is StartReset for an account that was just created for
// someone: the email welcomes them and asks them to set their first password,
// and the link lasts setupLifetime.
func (a *Auth) StartAccountSetup(ctx context.Context, email string) (string, error) {
	return a.startPasswordLink(ctx, email, linkOptions{setup: true})
}

// linkOptions says what a password link is for.
type linkOptions struct {
	setup    bool // for a new account
	printed  bool // never emailed
	operator bool // asked for at the command line
}

func (a *Auth) startPasswordLink(ctx context.Context, email string, options linkOptions) (string, error) {
	normalizedEmail := users.NormalizeEmail(email)
	if !a.limits.allowReset(normalizedEmail, clientKey(ctx), a.clock.Now()) {
		return "", ErrRateLimited
	}
	user, err := a.store.UserByEmail(ctx, normalizedEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	link, err := a.newPasswordLink(ctx, user, options)
	if err != nil {
		return "", err
	}
	if options.printed || !a.mail.Enabled() {
		a.endOlderLinks(ctx, user.ID, link.older)
		return link.url, nil
	}
	sendCtx, cancel := context.WithTimeout(ctx, mail.RequestTimeout)
	defer cancel()
	if err := a.mail.Send(sendCtx, link.message); err != nil {
		return "", fmt.Errorf("send password link: %w", err)
	}
	a.endOlderLinks(ctx, user.ID, link.older)
	return "", nil
}

// endOlderLinks removes the links a user had before a new one. That one is out
// already, so a failure is only logged.
func (a *Auth) endOlderLinks(ctx context.Context, userID int64, older [][]byte) {
	if len(older) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mailStoreTimeout)
	defer cancel()
	if _, err := a.store.Pool.Exec(ctx, `delete from password_resets where user_id=$1 and token_hash=any($2) and used_at is null`, userID, older); err != nil {
		slog.Error("end older password links", "user_id", userID, "error", err)
	}
}

// errUserChanged means that the account was disabled or got another address since it
// was read.
var errUserChanged = errors.New("the account changed meanwhile")

type passwordLink struct {
	url     string
	older   [][]byte // hashes of the links that were open before it
	message mail.Message
}

// newPasswordLink stores a link and writes the email for it.
func (a *Auth) newPasswordLink(ctx context.Context, user store.User, options linkOptions) (passwordLink, error) {
	setup := options.setup || user.LastLoginAt == nil
	lifetime, query := resetLifetime, ""
	if setup {
		lifetime, query = setupLifetime, "?setup=1"
	}
	plain, hash := platformcrypto.NewToken("")
	// Disabling the account and a change of its address end all links, so none may
	// appear after that for what was read before.
	var older [][]byte
	err := a.store.Tx(ctx, func(tx pgx.Tx) error {
		// The lock also puts new links in an order, so that of two at the same
		// moment only one counts as older.
		err := tx.QueryRow(ctx, `
			select id from users
			where id=$1 and email=$2 and deleted_at is null and (disabled_at is null or $3) for no key update`,
			user.ID, user.Email, user.DisabledAt != nil).Scan(new(int64))
		if errors.Is(err, pgx.ErrNoRows) {
			return errUserChanged
		}
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select coalesce(array_agg(token_hash),'{}') from password_resets where user_id=$1 and used_at is null`, user.ID).Scan(&older); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into password_resets(token_hash,user_id,expires_at) values ($1,$2,$3)`, hash, user.ID, a.clock.Now().Add(lifetime))
		if err != nil || !options.operator {
			return err
		}
		return store.WriteInstanceAudit(ctx, tx, store.InstanceAuditEntry{
			Action: "instance.user.password_reset_started", TargetType: "user", TargetID: user.ID,
			Metadata: map[string]any{"method": "command_line", "printed": options.printed},
		})
	})
	if err != nil {
		return passwordLink{}, err
	}
	link := a.baseURL + "/reset/" + url.PathEscape(plain) + query
	notice := mail.PasswordReset(a.baseURL, link, user.Email, a.clock.Now(), lifetime)
	if setup {
		notice = mail.AccountSetup(a.baseURL, link, user.Email, user.Name, lifetime)
	}
	return passwordLink{url: link, older: older, message: notice.Message(user.Email)}, nil
}

// FinishReset sets a new password from a reset token and ends every session
// of the user.
func (a *Auth) FinishReset(ctx context.Context, token, newPassword string) error {
	_, err := a.finishReset(ctx, token, newPassword, false, "")
	return err
}

// FinishResetSignIn is FinishReset that also signs the user in: the one-time
// link proves the mailbox, so the new password need not be typed again. It
// returns the new session token. It returns "" with a nil error, after the
// password has been set, when the user must sign in the normal way: a second
// factor is enrolled, the account is disabled, or the instance's two-factor
// policy applies.
func (a *Auth) FinishResetSignIn(ctx context.Context, token, newPassword, deviceLabel string) (string, error) {
	return a.finishReset(ctx, token, newPassword, true, deviceLabel)
}

func (a *Auth) finishReset(ctx context.Context, token, newPassword string, signIn bool, deviceLabel string) (string, error) {
	if newPassword == "" {
		return "", ErrInvalid
	}
	if err := platformcrypto.ValidateNewPassword(newPassword); err != nil {
		return "", err
	}
	tokenHash := platformcrypto.HashToken(token)
	now := a.clock.Now()
	if client := clientKey(ctx); client != "" && !a.resetClients.Take(client, now) {
		return "", ErrRateLimited
	}
	var candidateUserID int64
	err := a.store.Pool.QueryRow(ctx, `
		select user_id from password_resets
		where token_hash=$1 and used_at is null and expires_at>$2`, tokenHash, now).Scan(&candidateUserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrInvalid
	}
	if err != nil {
		return "", err
	}
	if !a.resetUsers.Take(strconv.FormatInt(candidateUserID, 10), now) {
		return "", ErrRateLimited
	}
	passwordHash, err := platformcrypto.HashPassword(ctx, newPassword)
	if err != nil {
		return "", err
	}
	var resetUserID, epoch int64
	err = a.store.Tx(ctx, func(tx pgx.Tx) error {
		// The user comes first: two links used at once would otherwise wait for
		// each other.
		if _, err := tx.Exec(ctx, `select 1 from users where id=$1 for update`, candidateUserID); err != nil {
			return err
		}
		var userID int64
		err := tx.QueryRow(ctx, `
			update password_resets
			set used_at=$2
			where token_hash=$1 and used_at is null and expires_at>$2
			returning user_id`, tokenHash, now).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalid
		}
		if err != nil {
			return err
		}
		if userID != candidateUserID {
			return ErrInvalid
		}
		if _, err := tx.Exec(ctx, `update users set password_hash=$2,password_reset_required=false where id=$1`, userID, passwordHash); err != nil {
			return err
		}
		if _, err := store.EndSignIns(ctx, tx, userID, nil); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select sign_in_epoch from users where id=$1`, userID).Scan(&epoch); err != nil {
			return err
		}
		// A new password ends every other link of the user.
		if _, err := tx.Exec(ctx, `delete from password_resets where user_id=$1 and token_hash<>$2`, userID, tokenHash); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from email_changes where user_id=$1 and used_at is null`, userID); err != nil {
			return err
		}
		resetUserID = userID
		if err := store.WriteInstanceAudit(ctx, tx, store.InstanceAuditEntry{
			ActorUserID: userID, Action: "instance.user.password_reset", TargetType: "user", TargetID: userID,
		}); err != nil {
			return err
		}
		return auditUserOrgs(ctx, tx, userID, "account.password_reset")
	})
	if err != nil {
		return "", err
	}
	if !signIn {
		return "", nil
	}
	return a.signInAfterReset(ctx, resetUserID, epoch, deviceLabel, now), nil
}

// signInAfterReset opens a session for a user whose password was just reset
// from an emailed link. It returns "" when the user must sign in the normal
// way: a second factor is enrolled, the account is disabled, or the instance's
// two-factor policy applies or cannot be read, or passwords open no session.
// The password is already set, so a failure here is logged and costs the user
// only the login form.
func (a *Auth) signInAfterReset(ctx context.Context, userID, epoch int64, deviceLabel string, now time.Time) string {
	var totpEnabled, isAdmin bool
	var disabledAt *time.Time
	if err := a.store.Pool.QueryRow(ctx, `select totp_enabled,disabled_at,is_admin from users where id=$1`, userID).Scan(&totpEnabled, &disabledAt, &isAdmin); err != nil {
		slog.WarnContext(ctx, "sign in after reset: read user", "error", err)
		return ""
	}
	if totpEnabled || disabledAt != nil {
		return ""
	}
	if err := a.allowPasswordSession(ctx, isAdmin); err != nil {
		if !errors.Is(err, ErrPasswordSignInOff) {
			slog.WarnContext(ctx, "sign in after reset: read who can sign in", "error", err)
		}
		return ""
	}
	if a.policy != nil {
		setupRequired, _, err := a.policy.RequiresTwoFactorSetup(ctx, userID, now)
		if err != nil || setupRequired {
			return ""
		}
	}
	var session string
	err := a.store.Tx(ctx, func(tx pgx.Tx) error {
		// Disabling the account or signing out everywhere since the reset counts.
		allowed, err := store.LockForSignIn(ctx, tx, userID, epoch)
		if err != nil || !allowed {
			return err
		}
		session, err = a.createPasswordSession(ctx, tx, userID, deviceLabel, now)
		if err != nil {
			return err
		}
		return writeUserAudits(ctx, tx, userID, "auth.login")
	})
	if err != nil {
		slog.WarnContext(ctx, "sign in after reset: open session", "error", err)
		return ""
	}
	return session
}
