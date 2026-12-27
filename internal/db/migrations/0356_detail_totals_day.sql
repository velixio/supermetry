-- detail_totals_day keeps, for a closed day, the totals that no rollup has and that are
-- otherwise counted from the single visits and events: events, channels, UTM content and
-- term, revenue and goals. A report reads them only for a day whose single visits are
-- removed, see day_close.detail_removed_at. A shared_names row stays as long as
-- the rollup still groups names, even if the mark is taken back.
--
-- kind says what is counted, key names the value: the name itself, not an id of dict, since
-- the daily cleanup deletes the names that no visit uses. For a goal, key is its id and
-- definition a hash of what it counted, so an edited goal does not take over old numbers.
-- grouped marks a row "Other" that has names which were counted apart until the visits were
-- removed: a kind keeps a limited number of names for each day. A name over several days can
-- then be too low, and a report has to say so.
--
-- One transaction replaces the totals of a day, so there is no unique key; key can be too
-- long for an index.
CREATE TABLE detail_totals_day (
    site_id integer NOT NULL,
    day date NOT NULL,
    kind text NOT NULL,
    currency text NOT NULL DEFAULT '',
    key text NOT NULL DEFAULT '',
    grouped boolean NOT NULL DEFAULT false,
    definition bytea,
    visitors bigint NOT NULL,
    visits bigint NOT NULL,
    pageviews bigint NOT NULL,
    bounces bigint NOT NULL,
    duration_ms bigint NOT NULL,
    engagement_ms bigint NOT NULL,
    exits bigint NOT NULL,
    engaged_n bigint NOT NULL,
    scroll_sum bigint NOT NULL,
    scroll_n bigint NOT NULL,
    events bigint NOT NULL,
    converted bigint NOT NULL,
    revenue_micros bigint NOT NULL,
    revenue_events bigint NOT NULL,
    -- For shared_names only, the amounts taken from incomplete sums, by block level
    -- (0 for the month) and position in the dimension, without names or dictionary ids.
    sum_caps jsonb
);

CREATE INDEX detail_totals_day_site ON detail_totals_day (site_id, kind, day);
