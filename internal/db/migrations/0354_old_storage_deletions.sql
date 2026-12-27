-- Files that are still to be deleted in a storage that the server used before: it was away, or
-- refused. The storage in use has deleted them already. storage is the ID of the marker in the
-- old storage, and a name with a slash at its end is a folder. Additive: a server of the previous
-- version ignores the table.
CREATE TABLE old_storage_deletions (
    storage    text        NOT NULL,
    name       text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    tried_at   timestamptz,
    PRIMARY KEY (storage, name)
);

-- What the server last saw of each storage on the list of those used before. storage is the ID of
-- the entry in instance_settings, and error a code without names or addresses. The files are those
-- of the last count; the server knows nothing of the unknown ones, and does not delete them.
-- tried_at is when the last count was tried, and kept_reason why a storage in which it has seen no
-- file stays on the list. empty_at is since when each count has proven that the storage has no file.
CREATE TABLE old_storage_looks (
    storage       text        PRIMARY KEY,
    ok_at         timestamptz,
    error         text,
    error_at      timestamptz,
    refused_at    timestamptz,
    deleted_at    timestamptz,
    counted_at    timestamptz,
    files         bigint,
    unknown_files bigint,
    unknown_bytes bigint,
    empty_at      timestamptz,
    tried_at      timestamptz,
    kept_reason   text
);

-- The kinds of files (replay, bundles, ...) that a storage used before has, by the ID of its marker.
-- If the server finds none of a kind, their disk may be away, and a deletion there is not done.
-- emptying: the server is about to delete the last ones; then none is what it expects.
CREATE TABLE old_storage_kinds (
    storage  text    NOT NULL,
    kind     text    NOT NULL,
    emptying boolean NOT NULL DEFAULT false,
    PRIMARY KEY (storage, kind)
);
