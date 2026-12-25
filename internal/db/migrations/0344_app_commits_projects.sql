-- A commit row belongs to one set of projects: "all" for the whole organization, or the
-- IDs of the projects of the release it was uploaded for. Releases with other projects
-- get rows of their own. Rows from before have no set; they stay as they are, and no
-- upload uses them again.
ALTER TABLE app_commits ADD COLUMN projects text NULL;
CREATE UNIQUE INDEX app_commits_projects ON app_commits (repository_id, sha, projects);
ALTER TABLE app_commits DROP CONSTRAINT app_commits_repository_id_sha_key;
