-- server_signs has one row for each running server, by the clock of the database. knows is what
-- it understands, see db.Knows: with 1 or more it knows that a day can have only its totals,
-- see day_close.detail_removed_at. A server renews its row each minute, and one that was not
-- renewed for 10 minutes does not count and is deleted. pooled says that a connection pooler is
-- between it and the database, so that it hides the names of other servers behind the same one.
CREATE TABLE server_signs (
    id text PRIMARY KEY,
    version text NOT NULL,
    knows integer NOT NULL,
    pooled boolean NOT NULL,
    started_at timestamptz NOT NULL,
    seen_at timestamptz NOT NULL
);

-- server_state is what the servers have noted together. changed_at is when the version of a
-- server was last another one than that of the one before it, so with two versions side by side
-- it is always recent. Servers from before this table leave no row in server_signs: they are seen by the
-- name of their connections. older_at is when a server last saw such a connection, or one that
-- it cannot tell from it, and older_names are the names.
CREATE TABLE server_state (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    version text,
    changed_at timestamptz,
    older_at timestamptz,
    older_names text[] NOT NULL DEFAULT '{}'
);
INSERT INTO server_state DEFAULT VALUES;
