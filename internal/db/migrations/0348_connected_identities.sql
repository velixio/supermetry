-- Accounts at an external sign-in provider, whether an account has a password,
-- and how a session was opened. Additive: a server of the previous version
-- ignores the new table and columns and keeps working next to this one.

-- users and user_sessions are used by almost every request. Waiting for an
-- exclusive lock makes every later request wait too, and taking the two tables
-- in turn can deadlock with a sign-in or a password reset. So wait for at most a
-- quarter of a second per table, let go of both, and try again. Stop after 15
-- seconds: the updater waits 30 seconds for the new server to become healthy.
-- The error is in the log of the new server; the updater reports only that the
-- server did not become healthy.
DO $$
DECLARE
    previous text := current_setting('lock_timeout');
    give_up timestamptz := clock_timestamp() + interval '15 seconds';
BEGIN
    PERFORM set_config('lock_timeout', '250ms', true);
    LOOP
        BEGIN
            LOCK TABLE user_sessions, users IN ACCESS EXCLUSIVE MODE;
            EXIT;
        EXCEPTION WHEN lock_not_available OR deadlock_detected THEN
            IF clock_timestamp() >= give_up THEN
                RAISE EXCEPTION USING ERRCODE = 'lock_not_available',
                    MESSAGE = 'the tables users and user_sessions could not be locked within 15 seconds';
            END IF;
        END;
        PERFORM pg_sleep(0.25);
    END LOOP;
    PERFORM set_config('lock_timeout', previous, true);
END;
$$;

-- One account at a provider. The provider identifies a person by issuer and
-- subject; the email address is never used to find an account. subject is
-- personal data: it is not returned by the API or logged, and it is deleted
-- with the account.
CREATE TABLE user_identities (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    issuer text NOT NULL CHECK (char_length(issuer) BETWEEN 1 AND 2048),
    subject text NOT NULL CHECK (octet_length(subject) BETWEEN 1 AND 255),
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    UNIQUE (issuer, subject),
    UNIQUE (user_id, issuer)
);

-- Answers of a provider that were already used, so that none is accepted twice.
-- id_hash is the hash of a random value of the sign-in and says nothing about
-- the person. A daily job deletes expired rows.
CREATE TABLE used_sign_in_answers (
    id_hash bytea PRIMARY KEY,
    expires_at timestamptz NOT NULL
);

-- impersonated_by stays the authority on impersonation: a server of the
-- previous version does not write auth_method.
ALTER TABLE user_sessions ADD COLUMN auth_method text NOT NULL DEFAULT 'password'
    CHECK (auth_method IN ('password', 'oidc', 'impersonation'));
UPDATE user_sessions SET auth_method = 'impersonation' WHERE impersonated_by IS NOT NULL;

-- False while an account has no password. Existing accounts all get true, also
-- one that an administrator created and that has no password yet: nothing marks
-- it. That is harmless, because the person cannot sign in before setting a
-- password, and has one from then on.
ALTER TABLE users ADD COLUMN password_set boolean NOT NULL DEFAULT true;

-- Goes up when all sign-ins of an account end, so that a sign-in under way at
-- that moment, which has no session yet, ends as well.
ALTER TABLE users ADD COLUMN sign_in_epoch bigint NOT NULL DEFAULT 0;

-- Every change of password_hash on a live account gives it a password. This is
-- a trigger, so it also holds for a server of the previous version, which does
-- not know the column. Without it such a reset would leave false, and the
-- person could no longer confirm anything with the new password. Only a statement
-- that gives password_set another value in the same step keeps that value;
-- writing the value it already has does not count.
CREATE FUNCTION users_password_set() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.password_set := true;
    RETURN NEW;
END;
$$;

CREATE TRIGGER users_password_set BEFORE UPDATE OF password_hash ON users
FOR EACH ROW
WHEN (NEW.password_hash IS DISTINCT FROM OLD.password_hash
      AND NEW.password_set = OLD.password_set
      AND NEW.deleted_at IS NULL)
EXECUTE FUNCTION users_password_set();
