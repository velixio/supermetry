package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrIdentityTaken means the provider account is connected to another account.
	ErrIdentityTaken = errors.New("this sign-in is already connected to another account")
	// ErrIdentityExists means the account already has an identity at this provider.
	ErrIdentityExists = errors.New("the account is already connected to this provider")
	// ErrIdentityInvalid means that no provider account can have this subject.
	ErrIdentityInvalid = errors.New("the provider sent an invalid account identifier")
)

const maxSubjectBytes = 255 // also a check in the table

// Identity is an account's connection to a sign-in provider. It leaves out the
// provider's subject, which must never be logged or returned by APIs.
type Identity struct {
	ID         int64
	UserID     int64
	Issuer     string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// UserByIdentity returns the account connected to a provider's issuer and
// subject, or ErrNotFound. Like UserByEmail it also returns a disabled account;
// the caller refuses the sign-in.
func (s *Store) UserByIdentity(ctx context.Context, issuer, subject string) (User, error) {
	user, err := scanUser(s.Pool.QueryRow(ctx, `select `+userColumns+` from users
		where id=(select user_id from user_identities where issuer=$1 and subject=$2)
		  and deleted_at is null and not is_system`, issuer, subject))
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return user, err
}

// IdentityForUser returns the account's identity at a provider, or ErrNotFound.
func (s *Store) IdentityForUser(ctx context.Context, userID int64, issuer string) (Identity, error) {
	identity := Identity{UserID: userID, Issuer: issuer}
	err := s.Pool.QueryRow(ctx, `
		select id,created_at,last_used_at from user_identities where user_id=$1 and issuer=$2`,
		userID, issuer).Scan(&identity.ID, &identity.CreatedAt, &identity.LastUsedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, ErrNotFound
	}
	return identity, err
}

// CreateIdentity connects an active account to a provider's issuer and subject.
// It returns ErrNotFound for a missing or deleted account, ErrIdentityTaken or
// ErrIdentityExists, and ErrIdentityInvalid for a subject that is empty or longer
// than the 255 bytes OpenID Connect allows. None of these end tx, and none put the subject in the
// database's log, as a unique violation would.
func CreateIdentity(ctx context.Context, tx pgx.Tx, userID int64, issuer, subject string, now time.Time) error {
	if len(subject) < 1 || len(subject) > maxSubjectBytes {
		return ErrIdentityInvalid
	}
	// The share lock waits for a deletion of the account that is under way.
	var active bool
	err := tx.QueryRow(ctx, `select deleted_at is null and not is_system from users where id=$1 for share`, userID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	// A server of an earlier version leaves the identity behind when it deletes
	// an account. It must not stop the person from connecting again.
	if _, err := tx.Exec(ctx, `
		delete from user_identities i using users u
		where i.issuer=$1 and i.subject=$2 and u.id=i.user_id and u.deleted_at is not null`, issuer, subject); err != nil {
		return err
	}
	for range 2 {
		tag, err := tx.Exec(ctx, `
			insert into user_identities(user_id,issuer,subject,created_at) values ($1,$2,$3,$4)
			on conflict do nothing`, userID, issuer, subject, now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			return nil
		}
		var taken, exists bool
		if err := tx.QueryRow(ctx, `
			select exists(select 1 from user_identities where issuer=$1 and subject=$2 and user_id<>$3),
			       exists(select 1 from user_identities where issuer=$1 and user_id=$3)`,
			issuer, subject, userID).Scan(&taken, &exists); err != nil {
			return err
		}
		if taken {
			return ErrIdentityTaken
		}
		if exists {
			return ErrIdentityExists
		}
		// What was in the way has been disconnected since. Try once more.
	}
	return errors.New("the identity kept changing while it was being connected")
}

// DeleteIdentitiesOfDeletedUsers removes what a server of an earlier version
// left behind when it deleted accounts.
func DeleteIdentitiesOfDeletedUsers(ctx context.Context, db DBTX) error {
	_, err := db.Exec(ctx, `delete from user_identities i using users u where u.id=i.user_id and u.deleted_at is not null`)
	return err
}

// UseSignInAnswer reports whether a provider's answer is used for the first
// time. The answer must be verified: a stranger could fill the table otherwise.
// It can be forgotten once expires is over.
func UseSignInAnswer(ctx context.Context, db DBTX, idHash []byte, expires time.Time) (bool, error) {
	tag, err := db.Exec(ctx, `
		insert into used_sign_in_answers(id_hash,expires_at) values ($1,$2)
		on conflict do nothing`, idHash, expires)
	return tag.RowsAffected() == 1, err
}

// DeleteExpiredSignInAnswers forgets answers that are too old to be accepted.
func DeleteExpiredSignInAnswers(ctx context.Context, db DBTX, now time.Time) error {
	_, err := db.Exec(ctx, `delete from used_sign_in_answers where expires_at<=$1`, now)
	return err
}

// TouchIdentity records a sign-in through the account's identity at a provider.
func TouchIdentity(ctx context.Context, db DBTX, userID int64, issuer string, now time.Time) error {
	_, err := db.Exec(ctx, `update user_identities set last_used_at=$3 where user_id=$1 and issuer=$2`, userID, issuer, now)
	return err
}

// DeleteIdentity disconnects an account from a provider and reports whether it
// was connected.
func DeleteIdentity(ctx context.Context, db DBTX, userID int64, issuer string) (bool, error) {
	tag, err := db.Exec(ctx, `delete from user_identities where user_id=$1 and issuer=$2`, userID, issuer)
	return tag.RowsAffected() == 1, err
}
