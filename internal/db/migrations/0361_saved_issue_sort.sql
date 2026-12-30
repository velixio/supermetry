ALTER TABLE app_saved_views ADD COLUMN sort text NOT NULL DEFAULT 'last_seen'
    CHECK (sort IN ('last_seen','first_seen','events','users','last_seen_asc','first_seen_asc','events_asc','users_asc'));
