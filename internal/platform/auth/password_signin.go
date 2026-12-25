package auth

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/platform/store"
)

// ErrPasswordSignInOff means that people sign in only through the provider.
var ErrPasswordSignInOff = errors.New("signing in with a password is turned off")

// PasswordSignIn says who can get a session with a password. A password still
// confirms sensitive actions when it opens no session, and can still be reset
// for that.
type PasswordSignIn string

const (
	PasswordSignInOn PasswordSignIn = "on"
	// PasswordSignInAdministrators is what off means while no administrator can
	// sign in through the provider: on a new server, after another issuer was
	// configured, or when the last connected administrator is gone. Otherwise
	// nobody could repair that from inside.
	PasswordSignInAdministrators PasswordSignIn = "administrators"
	PasswordSignInOff            PasswordSignIn = "off"
)

// PasswordSignIn returns the current state, which depends on the
// administrators' accounts if the setting is off.
func (a *Auth) PasswordSignIn(ctx context.Context) (PasswordSignIn, error) {
	return a.passwordSignIn(ctx, a.store.Pool)
}

func (a *Auth) passwordSignIn(ctx context.Context, db store.DBTX) (PasswordSignIn, error) {
	if !a.passwordOff() {
		return PasswordSignInOn, nil
	}
	var connected bool
	err := db.QueryRow(ctx, `
		select exists(select 1 from users u join user_identities i on i.user_id=u.id
			where i.issuer=$1 and u.is_admin and not u.is_system and u.deleted_at is null
			  and u.disabled_at is null and not u.password_reset_required)`, a.sso.Issuer).Scan(&connected)
	if err != nil {
		return "", err
	}
	if connected {
		return PasswordSignInOff, nil
	}
	return PasswordSignInAdministrators, nil
}

// WatchPasswordSignIn notices when administrators' passwords start or stop
// opening sessions while password sign-in is off, also if nobody signs in. It
// logs a warning and writes an entry to the instance audit log once per change.
func (a *Auth) WatchPasswordSignIn(ctx context.Context) error {
	_, err := a.watchPasswordSignIn(ctx)
	return err
}

// watchPasswordSignIn returns the current state. A change is recorded before
// anyone can make use of it.
func (a *Auth) watchPasswordSignIn(ctx context.Context) (PasswordSignIn, error) {
	state, err := a.PasswordSignIn(ctx)
	if err != nil || !a.passwordOff() || a.sso.passwords.seen.Load() == any(state) {
		return state, err
	}
	before, state, err := a.recordPasswordSignIn(ctx)
	if err != nil || before == state {
		return state, err
	}
	if state == PasswordSignInAdministrators {
		slog.WarnContext(ctx, "No administrator is connected to the sign-in provider any more. Until one is, administrators can sign in with a password")
	} else {
		slog.WarnContext(ctx, "An administrator is connected to the sign-in provider. Passwords sign nobody in any more")
	}
	return state, nil
}

// recordPasswordSignIn reads the state again, writes it to the audit log if the
// last entry says something else, and returns what this server saw before. With
// several servers, or after a restart, only the first one writes.
func (a *Auth) recordPasswordSignIn(ctx context.Context) (before, state PasswordSignIn, err error) {
	seen := &a.sso.passwords
	seen.change.Lock()
	defer seen.change.Unlock()
	before, _ = seen.seen.Load().(PasswordSignIn)
	err = a.store.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('supermetry:password-signin:' || current_schema()))`); err != nil {
			return err
		}
		if state, err = a.passwordSignIn(ctx, tx); err != nil || state == before {
			return err
		}
		const opened, closed = "instance.password_signin.opened", "instance.password_signin.closed"
		// These entries are written only here, so their ids follow the lock. The
		// time of an entry is the start of its transaction, before the lock.
		var last string
		err := tx.QueryRow(ctx, `
			select action from audit_log where org_id is null and action in ($1,$2)
			order by id desc limit 1`, opened, closed).Scan(&last)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		action := closed
		if state == PasswordSignInAdministrators {
			action = opened
		}
		if last == action || last == "" && action == closed {
			return nil
		}
		return store.WriteInstanceAudit(ctx, tx, store.InstanceAuditEntry{Action: action, TargetType: "instance", TargetID: 1})
	})
	if err == nil {
		seen.seen.Store(state)
	}
	return before, state, err
}

// PasswordSignInTurnedOff reports the setting alone.
func (a *Auth) PasswordSignInTurnedOff() bool { return a.passwordOff() }

func (a *Auth) passwordOff() bool { return a.sso != nil && a.sso.PasswordOff }

// allowPasswordSession returns ErrPasswordSignInOff unless a password may open
// a session for the account. Call it when the password is known to be right.
func (a *Auth) allowPasswordSession(ctx context.Context, isAdmin bool) error {
	state, err := a.watchPasswordSignIn(ctx)
	if err == nil && (state == PasswordSignInOff || state == PasswordSignInAdministrators && !isAdmin) {
		return ErrPasswordSignInOff
	}
	return err
}

// PasswordSignInReport is what the operator should know at the start.
type PasswordSignInReport struct {
	State PasswordSignIn
	// Unconnected accounts have no way to sign in.
	Unconnected int64
	// Ended sessions were opened with a password by connected people.
	Ended int64
}

// ApplyPasswordSignIn ends the password sessions of connected accounts when the
// setting is off, because they can outlast the person's account at the provider
// by months. Others keep theirs: it is how they can still connect. Call it at
// the start of the server.
func (a *Auth) ApplyPasswordSignIn(ctx context.Context) (PasswordSignInReport, error) {
	if !a.passwordOff() {
		return PasswordSignInReport{State: PasswordSignInOn}, nil
	}
	_, state, err := a.recordPasswordSignIn(ctx)
	report := PasswordSignInReport{State: state}
	if err != nil {
		return report, err
	}
	tag, err := a.store.Pool.Exec(ctx, `
		delete from user_sessions s using user_identities i
		where i.user_id=s.user_id and i.issuer=$1 and s.auth_method=$2`, a.sso.Issuer, store.AuthMethodPassword)
	if err != nil {
		return report, err
	}
	report.Ended = tag.RowsAffected()
	err = a.store.Pool.QueryRow(ctx, `
		select count(*) from users u where not u.is_system and u.deleted_at is null and u.disabled_at is null
		  and not exists(select 1 from user_identities i where i.user_id=u.id and i.issuer=$1)`, a.sso.Issuer).Scan(&report.Unconnected)
	return report, err
}

// replacePasswordSessions does the same for an account that is being connected.
// Its current session goes on like one opened through the provider.
func (a *Auth) replacePasswordSessions(ctx context.Context, tx pgx.Tx, userID int64, current []byte) error {
	if !a.passwordOff() {
		return nil
	}
	// A password sign-in under way must not add another one afterwards.
	if _, err := tx.Exec(ctx, `update users set sign_in_epoch=sign_in_epoch+1 where id=$1`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		delete from user_sessions where user_id=$1 and auth_method=$2 and id_hash<>$3`, userID, store.AuthMethodPassword, current); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		update user_sessions set auth_method=$2,hard_expires_at=$3 where id_hash=$1`,
		current, store.AuthMethodOIDC, a.clock.Now().Add(a.sso.SessionLifetime))
	return err
}
