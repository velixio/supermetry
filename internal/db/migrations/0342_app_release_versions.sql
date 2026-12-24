-- Projects with upload tokens of their own can release the same version: each such
-- token gets a release of its own. sentryapi makes sure that one request creates one
-- release. The index comes first, so that reading waits only for the last statement.
CREATE INDEX app_releases_org_version ON app_releases (org_id, version);
ALTER TABLE app_releases DROP CONSTRAINT app_releases_org_id_version_key;
