package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// How a session was opened.
const (
	AuthMethodPassword      = "password"
	AuthMethodOIDC          = "oidc"
	AuthMethodImpersonation = "impersonation"
)

type UserSession struct {
	IDHash      []byte
	UserID      int64
	CreatedAt   time.Time
	LastSeenAt  time.Time
	ExpiresAt   time.Time
	DeviceLabel string
	IPAddress   string
	CountryCode string
	Browser     string
	// ImpersonatedBy is the instance admin who opened this session as the
	// user; zero for an ordinary session.
	ImpersonatedBy int64
	// HardExpiresAt, when set, ends the session regardless of activity.
	HardExpiresAt *time.Time
	// AuthMethod is how the session was opened. CreateSession takes empty as
	// AuthMethodPassword and uses AuthMethodImpersonation whenever
	// ImpersonatedBy is set. ImpersonatedBy decides what is an impersonation.
	AuthMethod string
}

func CreateSession(ctx context.Context, db DBTX, session UserSession) error {
	authMethod := session.AuthMethod
	switch {
	case session.ImpersonatedBy != 0:
		authMethod = AuthMethodImpersonation
	case authMethod == "":
		authMethod = AuthMethodPassword
	}
	_, err := db.Exec(ctx, `
		insert into user_sessions(id_hash,user_id,created_at,last_seen_at,expires_at,device_label,ip_address,country_code,browser,impersonated_by,hard_expires_at,auth_method)
		values ($1,$2,$3,$3,$4,$5,nullif($6,'')::inet,nullif($7,''),nullif($8,''),nullif($9,0),$10,$11)`,
		session.IDHash,
		session.UserID,
		session.CreatedAt,
		session.ExpiresAt,
		session.DeviceLabel,
		session.IPAddress, session.CountryCode, session.Browser,
		session.ImpersonatedBy, session.HardExpiresAt, authMethod,
	)
	return err
}

func (s *Store) SessionByHash(ctx context.Context, hash []byte) (UserSession, error) {
	return scanSession(s.Pool.QueryRow(ctx, `
		select id_hash,user_id,created_at,last_seen_at,expires_at,device_label,
		coalesce(host(ip_address),''),coalesce(country_code,''),coalesce(browser,''),
		coalesce(impersonated_by,0),hard_expires_at,auth_method
		from user_sessions where id_hash=$1`, hash))
}

func scanSession(row pgx.Row) (UserSession, error) {
	var session UserSession
	err := row.Scan(
		&session.IDHash,
		&session.UserID,
		&session.CreatedAt,
		&session.LastSeenAt,
		&session.ExpiresAt,
		&session.DeviceLabel,
		&session.IPAddress, &session.CountryCode, &session.Browser,
		&session.ImpersonatedBy, &session.HardExpiresAt, &session.AuthMethod,
	)
	return session, err
}

func (s *Store) TouchSession(ctx context.Context, hash []byte, now time.Time) error {
	_, err := s.Pool.Exec(ctx, `
		update user_sessions set last_seen_at=$2
		where id_hash=$1 and last_seen_at <= $2::timestamptz - interval '1 minute'`, hash, now)
	return err
}

func (s *Store) DeleteSession(ctx context.Context, hash []byte) error {
	_, err := s.Pool.Exec(ctx, `delete from user_sessions where id_hash=$1`, hash)
	return err
}

func (s *Store) SessionsForUser(ctx context.Context, userID int64) ([]UserSession, error) {
	rows, err := s.Pool.Query(ctx, `
		select id_hash,user_id,created_at,last_seen_at,expires_at,device_label,
		coalesce(host(ip_address),''),coalesce(country_code,''),coalesce(browser,''),
		coalesce(impersonated_by,0),hard_expires_at,auth_method
		from user_sessions where user_id=$1
		order by last_seen_at desc,created_at desc,id_hash`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sessions := make([]UserSession, 0)
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

func (s *Store) RevokeSession(ctx context.Context, userID int64, hash []byte) error {
	_, err := s.Pool.Exec(ctx, `delete from user_sessions where user_id=$1 and id_hash=$2`, userID, hash)
	return err
}

// RevokeOtherSessions removes every session belonging to userID except the
// session identified by currentHash. The database owns the exclusion so a
// caller cannot choose which session remains active.
func (s *Store) RevokeOtherSessions(ctx context.Context, userID int64, currentHash []byte) error {
	_, err := s.Pool.Exec(ctx, `delete from user_sessions where user_id=$1 and id_hash<>$2`, userID, currentHash)
	return err
}

// EndSignIns deletes the sessions of an account, except the one with the hash
// keep if that is not nil, and ends sign-ins that are not complete yet. It
// returns how many sessions it deleted.
func EndSignIns(ctx context.Context, tx pgx.Tx, userID int64, keep []byte) (int64, error) {
	// First: this waits for a sign-in that is being completed (LockForSignIn),
	// whose session the second statement then sees.
	if _, err := tx.Exec(ctx, `update users set sign_in_epoch=sign_in_epoch+1 where id=$1`, userID); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `delete from user_sessions where user_id=$1 and id_hash is distinct from $2`, userID, keep)
	return tag.RowsAffected(), err
}

// LockForSignIn reports whether an account may still get a session for a sign-in
// that began at the given epoch, and keeps it that way until tx ends. Take
// this lock before any on the account's identities or sessions.
func LockForSignIn(ctx context.Context, tx pgx.Tx, userID, epoch int64) (bool, error) {
	var allowed bool
	err := tx.QueryRow(ctx, `
		select sign_in_epoch=$2 and disabled_at is null and not password_reset_required
		from users where id=$1 and deleted_at is null for no key update`, userID, epoch).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return allowed, err
}

// ImpersonatorActive reports whether userID may still hold an impersonation
// session: an enabled instance admin, or the hidden admin API key system user.
func (s *Store) ImpersonatorActive(ctx context.Context, userID int64) (bool, error) {
	return InstanceAdminActive(ctx, s.Pool, userID)
}

// InstanceAdminActive reports whether userID may act as an instance admin: an
// enabled admin account that is not deleted, or the hidden admin API key
// system user (which is disabled for sign-in). A missing user reports false.
// Pass a transaction to re-check inside the mutation it guards.
func InstanceAdminActive(ctx context.Context, db DBTX, userID int64) (bool, error) {
	var active bool
	err := db.QueryRow(ctx, `
		select coalesce((select is_admin and (disabled_at is null or is_system)
		                 from users where id=$1 and deleted_at is null), false)`, userID).Scan(&active)
	return active, err
}

// SessionReauthAt returns when the session last proved the user's identity: the
// last re-authentication, or the sign-in itself when it never re-authenticated.
// A sign-in through a provider does not count, because the provider may have
// asked for nothing; without a re-authentication the result is ErrNotFound.
func (s *Store) SessionReauthAt(ctx context.Context, hash []byte) (time.Time, error) {
	var at time.Time
	err := s.Pool.QueryRow(ctx, `
		select at from (
			select coalesce(reauth_at, case when auth_method<>'oidc' then created_at end) as at
			from user_sessions where id_hash=$1) session
		where at is not null`, hash).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	return at, err
}

// SessionConfirmedAt returns when userID last confirmed their identity in this
// session, or ErrNotFound. Unlike SessionReauthAt it does not count opening the
// session, and it never accepts an administrator signed in as the user.
func SessionConfirmedAt(ctx context.Context, db DBTX, hash []byte, userID int64) (time.Time, error) {
	var at time.Time
	err := db.QueryRow(ctx, `
		select reauth_at from user_sessions
		where id_hash=$1 and user_id=$2 and impersonated_by is null and reauth_at is not null`, hash, userID).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	return at, err
}

// StampSessionReauth records that user confirmed their identity in this session
// at the given time, which must not be after now. The person must have proved
// every factor of the account: nothing asks for one again while the stamp is
// recent. So it returns ErrNotFound when the account's factors are no longer
// those of user, as when the session is not the user's own. It never replaces a
// later confirmation, except one that lies in the future.
func (s *Store) StampSessionReauth(ctx context.Context, user User, hash []byte, at, now time.Time) error {
	return s.Tx(ctx, func(tx pgx.Tx) error {
		// The share lock orders this with a change of the factors, which then
		// clears the stamp (ClearOtherReauth) or is seen here.
		var same bool
		err := tx.QueryRow(ctx, `
			select totp_enabled=$2 and password_set=$3 from users
			where id=$1 and deleted_at is null for share`, user.ID, user.TOTPEnabled, user.PasswordSet).Scan(&same)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !same {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			update user_sessions
			set reauth_at=greatest(case when reauth_at<=$4 then reauth_at end,$3)
			where id_hash=$1 and user_id=$2`, hash, user.ID, at, now)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

// ClearOtherReauth forgets the confirmations in all sessions of a user but one.
// Run it after the account got another factor, in a statement of its own, so
// that it sees a stamp that the change had to wait for.
func ClearOtherReauth(ctx context.Context, tx pgx.Tx, userID int64, keep []byte) error {
	_, err := tx.Exec(ctx, `
		update user_sessions set reauth_at=null
		where user_id=$1 and id_hash<>$2 and reauth_at is not null`, userID, keep)
	return err
}
