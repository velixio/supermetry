-- The website that passed a diagnostic report on to its linked app project, so that the
-- deletion of a profile finds the reports of that website's visitor. It is null for what
-- the app's own SDK sent, and for rows from before this migration: nothing says for sure
-- where those came from. There is no foreign key: the row of an erased website stays in
-- sites, and its ID comes from an identity column, so no other website ever gets it.
ALTER TABLE app_events ADD COLUMN source_site_id integer;
