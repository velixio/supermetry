-- The errors of open profile deletions are listed on Data health, in the general words of
-- internal/shownerror, and so are those that are stored already. What a deletion says about
-- the old storage stays, without what stood before it: "Stop using the old storage" finds
-- the deletions that wait for it by that.
UPDATE profile_erasure_requests
SET last_error = coalesce(
    substring(last_error from E'the old storage of the recordings was not cleaned[^\n]*'),
    'an internal error; the server log has the details')
WHERE status <> 'done' AND last_error IS NOT NULL
  AND last_error NOT IN ('an internal error; the server log has the details', 'worker lease expired too many times');

-- The audit log keeps its entries, and only the names of files and folders go. First those
-- in quotes, also as part of a URL, then those without, which end before ": " or with the
-- line; those of Windows have backslashes. chr(1) hides the one error of the system that
-- has a slash itself. No index leads to an action, so this reads the table once; it changes
-- only the entries it is about.
UPDATE audit_log
SET metadata = jsonb_set(metadata, '{error}', to_jsonb(replace(
    regexp_replace(
        regexp_replace(
            replace(metadata->>'error', 'input/output error', chr(1)),
            E'"[^"\n]*/[^"\n]*"', '[file]', 'g'),
        E'[^ "\n]*[/\\\\]([^:\n]|:(?! ))*', '[file]', 'g'),
    chr(1), 'input/output error')))
WHERE action = 'profile.erasure_failed' AND metadata->>'error' LIKE '%/%';
