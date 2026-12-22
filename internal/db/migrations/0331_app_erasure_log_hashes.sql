-- Logs stored before every intake shortened long user ids carry the keyed hash
-- of the whole id. An erasure keeps those hashes next to the usual one.
alter table app_erasure_requests add column log_hashes bytea[] not null default '{}';
