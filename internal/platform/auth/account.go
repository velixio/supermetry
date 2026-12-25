package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
)

const emailChangeLifetime = time.Hour

// allowAccountCheck rate-limits password re-checks on account mutations per
// user and per client, so a stolen session cannot be used to guess the password.
func (a *Auth) allowAccountCheck(ctx context.Context, userID int64) bool {
	return a.limits.allow(userLimitKey(userID), clientKey(ctx), a.clock.Now())
}

func userLimitKey(userID int64) string { return fmt.Sprintf("user:%d", userID) }

// checkAccountPassword re-checks a user's own password for a call admitted by
// allowAccountCheck. A wrong password is ErrInvalid. When the check could not
// run it returns ErrPasswordBusy.
func checkAccountPassword(ctx context.Context, user store.User, password string) error {
	valid, err := platformcrypto.VerifyPassword(ctx, user.PasswordHash, password)
	if errors.Is(err, platformcrypto.ErrPasswordBusy) {
		return err
	}
	if err != nil || !valid {
		return ErrInvalid
	}
	return nil
}

// auditUserOrgs records an account event in the audit log of every
// organization the user belongs to.
func auditUserOrgs(ctx context.Context, tx pgx.Tx, userID int64, action string) error {
	return auditUserOrgsWithActor(ctx, tx, userID, &userID, action, nil)
}

func (a *Auth) UpdateName(ctx context.Context, userID int64, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return ErrInvalid
	}
	tag, err := a.store.Pool.Exec(ctx, `update users set name=$2 where id=$1 and deleted_at is null`, userID, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrInvalid
	}
	return nil
}

// accountUser reads the user an account check is about. Only a user that does
// not exist is ErrInvalid; a failed lookup keeps its error, so that the caller
// can report a server error instead of a wrong entry.
func (a *Auth) accountUser(ctx context.Context, userID int64) (store.User, error) {
	user, err := a.store.UserByID(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.User{}, ErrInvalid
	}
	return user, err
}

func (a *Auth) StartEmailChange(ctx context.Context, userID int64, newEmail, password string) error {
	if a.mail == nil || !a.mail.Enabled() {
		return ErrSMTPRequired
	}
	if !a.allowAccountCheck(ctx, userID) {
		return ErrRateLimited
	}
	newEmail = users.NormalizeEmail(newEmail)
	if newEmail == "" {
		return ErrInvalid
	}
	user, err := a.accountUser(ctx, userID)
	if err != nil {
		return err
	}
	if err := a.confirmIdentity(ctx, user, proof{password: password, session: sessionFrom(ctx)}); err != nil {
		return err
	}
	if strings.EqualFold(user.Email, newEmail) {
		return ErrInvalid
	}
	// The rest is the same for every new address.
	return a.mailQueue.add(a.emailChangeJob(ctx, user, newEmail))
}

// emailChangeJob stores a change and writes its email, if the account still has the
// address and the password that were checked.
func (a *Auth) emailChangeJob(ctx context.Context, user store.User, newEmail string) *mailJob {
	id := strconv.FormatInt(user.ID, 10)
	plain, hash := platformcrypto.NewToken("")
	stored := false
	return &mailJob{
		kind: "email change confirmation", key: id + "\x00" + newEmail, client: clientKey(ctx), user: id, sender: a.mail,
		prepare: func(ctx context.Context) (mail.Message, bool) {
			tag, err := a.store.Pool.Exec(ctx, `
				insert into email_changes(token_hash,user_id,new_email,expires_at)
				select $1,id,$3,$4 from users
				where id=$2 and email=$5 and password_hash=$6 and deleted_at is null and disabled_at is null
					and not exists(select 1 from users where lower(email)=lower($3) and deleted_at is null) for share`,
				hash, user.ID, newEmail, a.clock.Now().Add(emailChangeLifetime), user.Email, user.PasswordHash)
			if err != nil {
				slog.Error("prepare email change", "user_id", user.ID, "error", err)
				return mail.Message{}, false
			}
			stored = tag.RowsAffected() > 0
			link := a.baseURL + "/api/private/auth/email-change/confirm?token=" + url.QueryEscape(plain)
			return mail.ConfirmNewEmail(a.baseURL, link, newEmail, a.clock.Now(), emailChangeLifetime).Message(newEmail), stored
		},
		lost: func(ctx context.Context) {
			if !stored {
				return
			}
			if _, err := a.store.Pool.Exec(ctx, `delete from email_changes where token_hash=$1`, hash); err != nil {
				slog.Error("remove email change without confirmation", "user_id", user.ID, "error", err)
			}
		},
	}
}

// ConfirmEmailChange applies a pending email change. The token must belong to
// userID, the account of the session confirming it.
func (a *Auth) ConfirmEmailChange(ctx context.Context, userID int64, token string) error {
	if userID == 0 || token == "" {
		return ErrInvalid
	}
	now := a.clock.Now()
	hash := platformcrypto.HashToken(token)
	var oldEmail, newEmail string
	err := a.store.Tx(ctx, func(tx pgx.Tx) error {
		// The user comes first, as everywhere: disabling the account at the same
		// time would otherwise wait for this, and this for that.
		err := tx.QueryRow(ctx, `select email from users where id=$1 and deleted_at is null for update`, userID).Scan(&oldEmail)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalid
		}
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `
			update email_changes set used_at=$2
			where token_hash=$1 and user_id=$3 and used_at is null and expires_at>$2
			returning new_email`, hash, now, userID).Scan(&newEmail)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalid
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update users set email=$2 where id=$1 and deleted_at is null`, userID, newEmail); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return ErrInvalid
			}
			return err
		}
		// Links mailed to the old address, and other pending changes, die here.
		if _, err := tx.Exec(ctx, `delete from password_resets where user_id=$1`, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from email_changes where user_id=$1 and used_at is null`, userID); err != nil {
			return err
		}
		return auditUserOrgs(ctx, tx, userID, "account.email_changed")
	})
	if err != nil {
		return err
	}
	if a.mail != nil && a.mail.Enabled() {
		// The change is done, so nobody waits for the notice.
		_ = a.mailQueue.add(&mailJob{ // it has no client, so it has no limit
			kind: "email-changed notice", key: string(hash), sender: a.mail,
			prepare: func(context.Context) (mail.Message, bool) {
				return mail.EmailChanged(a.baseURL, newEmail, now).Message(oldEmail), true
			},
			lost: func(ctx context.Context) {
				slog.Error("the old address was not told about an email change", "user_id", userID)
				if err := a.store.Tx(ctx, func(tx pgx.Tx) error {
					return auditUserOrgsWithActor(ctx, tx, userID, nil, "account.email_change_notice_failed", nil)
				}); err != nil {
					slog.Error("audit an email change notice", "user_id", userID, "error", err)
				}
			},
		})
	}
	return nil
}

// ChangePassword replaces the password and ends the user's other sessions. An
// account without a password gets its first one this way.
func (a *Auth) ChangePassword(ctx context.Context, userID int64, currentPassword, newPassword, currentSession string) error {
	if newPassword == "" || currentSession == "" {
		return ErrInvalid
	}
	if err := platformcrypto.ValidateNewPassword(newPassword); err != nil {
		return err
	}
	if !a.allowAccountCheck(ctx, userID) {
		return ErrRateLimited
	}
	user, err := a.accountUser(ctx, userID)
	if err != nil {
		return err
	}
	if err := a.confirmIdentity(ctx, user, proof{password: currentPassword, session: currentSession}); err != nil {
		return err
	}
	if user.PasswordSet && currentPassword == newPassword {
		return ErrInvalid
	}
	passwordHash, err := platformcrypto.HashPassword(ctx, newPassword)
	if err != nil {
		return err
	}
	currentHash := platformcrypto.HashToken(currentSession)
	return a.store.Tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update users set password_hash=$2 where id=$1 and deleted_at is null`, userID, passwordHash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrInvalid
		}
		if _, err := store.EndSignIns(ctx, tx, userID, currentHash); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from password_resets where user_id=$1`, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from email_changes where user_id=$1 and used_at is null`, userID); err != nil {
			return err
		}
		return auditUserOrgs(ctx, tx, userID, "account.password_changed")
	})
}

// DeleteAccount tombstones the user. API keys and shared links the user
// created belong to the organization, so they keep working; org admins can
// revoke them.
func (a *Auth) DeleteAccount(ctx context.Context, userID int64, password, totpCode string) error {
	if !a.allowAccountCheck(ctx, userID) {
		return ErrRateLimited
	}
	user, err := a.accountUser(ctx, userID)
	if err != nil {
		return err
	}
	if err := a.confirmIdentity(ctx, user, proof{password: password, session: sessionFrom(ctx)}); err != nil {
		return err
	}
	if user.PasswordSet && user.TOTPEnabled {
		if strings.TrimSpace(totpCode) == "" {
			return ErrTOTPRequired
		}
		valid, err := a.validSecondFactor(ctx, user, totpCode, a.clock.Now())
		if err != nil {
			return err
		}
		if !valid {
			return ErrInvalid
		}
	}
	now := a.clock.Now()
	return a.store.Tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select m.org_id from memberships m join orgs o on o.id=m.org_id where m.user_id=$1 and m.role='owner' and o.deleted_at is null order by m.org_id`, userID)
		if err != nil {
			return err
		}
		var owned []int64
		for rows.Next() {
			var orgID int64
			if err := rows.Scan(&orgID); err != nil {
				rows.Close()
				return err
			}
			owned = append(owned, orgID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, orgID := range owned {
			var lockedID int64
			if err := tx.QueryRow(ctx, `select id from orgs where id=$1 for update`, orgID).Scan(&lockedID); err != nil {
				return err
			}
			var owners int
			if err := tx.QueryRow(ctx, `select count(*) from memberships where org_id=$1 and role='owner'`, orgID).Scan(&owners); err != nil {
				return err
			}
			if owners <= 1 {
				return ErrLastOwner
			}
		}
		return TombstoneUserTx(ctx, tx, userID, &userID, now, platformcrypto.UnusablePasswordHash())
	})
}

// TombstoneUserTx deletes an account inside tx: it audits the event in every
// organization the user belongs to (attributed to actor), removes sessions,
// memberships, report subscriptions, pending resets and provider identities,
// and blanks the user row. The email is rewritten to a unique placeholder, so
// the address can sign up again. passwordHash must be one that no password
// matches (crypto.UnusablePasswordHash). API keys and shared links stay with their
// organization.
func TombstoneUserTx(ctx context.Context, tx pgx.Tx, userID int64, actor *int64, now time.Time, passwordHash string) error {
	// The user comes first, as everywhere. The audit entry refers to it, so two
	// deletions at once would otherwise wait for each other.
	if _, err := tx.Exec(ctx, `select 1 from users where id=$1 for update`, userID); err != nil {
		return err
	}
	if err := auditUserOrgsWithActor(ctx, tx, userID, actor, "account.deleted", nil); err != nil {
		return err
	}
	statements := []string{
		`delete from report_subscriptions where user_id=$1`,
		`delete from password_resets where user_id=$1`,
		`delete from email_changes where user_id=$1`,
		`delete from user_sessions where user_id=$1`,
		`delete from memberships where user_id=$1`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement, userID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `
		update users set email=$2,name='Deleted user',password_hash=$3,
			totp_secret_enc=null,totp_enabled=false,totp_recovery='{}',deleted_at=$4
		where id=$1 and deleted_at is null`, userID, fmt.Sprintf("deleted-%d@deleted.invalid", userID), passwordHash, now); err != nil {
		return err
	}
	// Last, when the user row is locked: an identity being connected at the
	// same time is either visible here or refused by store.CreateIdentity.
	_, err := tx.Exec(ctx, `delete from user_identities where user_id=$1`, userID)
	return err
}
