-- The project's feedback page can list only reports with, or only those
-- without, an issue. Either kind can be rare, so each has an index: together
-- they hold every report once.
CREATE INDEX app_feedback_linked_idx ON app_feedback (site_id, at DESC, id DESC) WHERE issue_id IS NOT NULL;
CREATE INDEX app_feedback_unlinked_idx ON app_feedback (site_id, at DESC, id DESC) WHERE issue_id IS NULL;
