# Error codes of the API

An error answer (`application/problem+json`) can have a `code`, the stable name of its reason:

```json
{
  "type": "https://supermetry.com/problems/limit-reached",
  "title": "Limit reached",
  "status": 403,
  "detail": "a site can have at most 500 links",
  "code": "link_limit",
  "params": { "count": "500" }
}
```

- Use `code` and the status to react to an error. `detail` is an English text for people and can change.
- A code keeps its name and its meaning. New codes can be added at any time, so treat an unknown one like an error without a code.
- Some errors have no code, for example most of those about a malformed request.
- `params` has the values of the text, always as strings: `count` is a number, `date` a day such as `2026-10-07`. It never has what was entered.
- Several texts can share a code. The table shows one of them. `{any}` stands for a value that is only in `detail`.

| Code | Example of `detail` |
|---|---|
| `address_taken` | that slug is already in use |
| `admin_disconnect` | an instance administrator can only be disconnected by themselves |
| `admin_last` | instance must retain an enabled administrator |
| `admin_password_reset` | a password reset cannot be started for an instance administrator |
| `admin_would_lock_out` | two-factor policy would lock out every instance administrator |
| `alert_invalid` | alert fields are invalid |
| `alert_kind_unavailable` | this alert kind is not available for this project type |
| `alert_not_found` | alert not found |
| `alert_silence_not_found` | alert silence not found |
| `alert_template_invalid` | invalid notification template |
| `annotation_invalid` | annotation day or text is invalid |
| `annotation_not_found` | annotation not found |
| `api_key_not_found` | API key not found |
| `assignee_invalid` | assignee must be a member of the organisation with access to this project |
| `attachment_not_found` | attachment not found |
| `authentication_required` | valid authentication is required |
| `authorization_expired` | authorization state is invalid or expired |
| `cannot_impersonate` | this user cannot be signed in as |
| `channel_in_use` | notification channel is used by one or more alerts |
| `channel_in_use_issues` | notification channel is used by the issue webhooks of one or more app projects |
| `channel_in_use_stars` | notification channel is used by the star alerts of one or more GitHub repositories |
| `channel_invalid` | notification channel fields are invalid |
| `channel_not_found` | notification channel not found |
| `channel_test_failed` | test notification could not be delivered; verify the channel credentials and destination |
| `channel_test_rate_limited` | notification test rate limit exceeded |
| `code_required` | a TOTP code is required |
| `cohort_limit` | a site can keep at most {count} cohorts |
| `cohort_name_taken` | a cohort with this name already exists |
| `cohort_not_found` | cohort not found |
| `comment_not_found` | comment not found |
| `comment_owner_only` | only the author or an admin can change this comment |
| `connection_not_found` | connection not found |
| `csrf_invalid` | CSRF token is missing or invalid |
| `currency_owner_only` | only owners and admins can set the permanent revenue currency |
| `dashboard_changed` | the dashboard changed since it was loaded; reload and retry |
| `dashboard_limit` | a site can keep at most {count} dashboards |
| `dashboard_name_taken` | a dashboard with this name already exists |
| `dashboard_not_found` | dashboard not found |
| `debug_file_not_found` | no such debug file |
| `delivery_not_found` | notification delivery not found |
| `detail_removal_confirmation_required` | this change deletes visit details for good, or the project was changed meanwhile; confirm it with confirm_detail_removal and the state that you saw |
| `detail_retention_owner_only` | only owners and admins can change what is kept after the retention period, not API keys |
| `dsn_key_not_found` | no such DSN key |
| `email_change_needs_smtp` | email change requires SMTP to be configured |
| `email_managed` | email is managed by the operator of this instance |
| `email_mismatch` | email is required and must equal the user's email |
| `email_taken` | a user with this email already exists |
| `erasure_not_failed` | only failed erasures can be retried |
| `erasure_request_not_found` | erasure request not found |
| `event_not_found` | event not found |
| `expiry_in_past` | expires_at must be in the future |
| `export_running` | another export download of this organization is running or waiting; try again when it is done |
| `export_schedule_not_found` | export schedule not found |
| `export_storage_unreachable` | the storage could not be reached; check the endpoint, the region and the bucket. Private addresses only work if the server allows them |
| `exports_busy` | other exports are running; try again in a few minutes |
| `exports_unavailable` | scheduled exports are unavailable |
| `feature_set_name_taken` | a feature set with this name already exists |
| `feature_set_not_found` | feature set not found |
| `forbidden` | the principal cannot perform this action |
| `funnel_invalid` | funnel fields are invalid |
| `funnel_not_found` | funnel not found |
| `goal_currency_mismatch` | goal currency must match the project's permanent revenue currency |
| `goal_currency_missing` | set the project's permanent revenue currency before enabling revenue for a goal |
| `goal_currency_mixed` | revenue goals are paused because this project has mixed historical currencies |
| `goal_invalid` | goal fields are invalid |
| `goal_changed` | the goal was added or changed after the details of this range were removed, so there is no number for it: details are available from {date} |
| `goal_not_found` | goal not found |
| `goals_changed` | a goal was added, changed or deleted after the details of this range were removed, so there is no number for all goals together: details are available from {date} |
| `identities_not_anonymous` | historical identity reads are unavailable in anonymous tracking mode; authorized erasure remains available |
| `import_busy` | the import worker is busy |
| `import_duplicate` | this file was already imported on {date} |
| `import_ga4_no_refresh` | Google did not return a refresh token; remove the app from your Google account permissions and connect again |
| `import_ga4_not_configured` | Google Analytics import is not configured: set SUPERMETRY_GA4_OAUTH_CLIENT_ID and SUPERMETRY_GA4_OAUTH_CLIENT_SECRET |
| `import_not_found` | import not found |
| `import_preview_running` | another import preview is already running |
| `import_preview_timeout` | the preview took too long; split the file into smaller ones |
| `import_remote_unreachable` | the remote service could not be reached; check its address, which must not be a private one, and try again |
| `import_too_large` | import file exceeds size limit |
| `import_upload_incomplete` | the upload could not be read; try again |
| `instance_admin_required` | instance administration is required |
| `integration_not_configured` | integration provider is not configured |
| `integration_rate_limited` | integration request rate limit exceeded |
| `internal_error` | the request could not be completed |
| `invalid_credentials` | password or authentication code is invalid |
| `invitation_details_invalid` | invalid invitation |
| `invitation_invalid` | the invitation is invalid or expired |
| `invitation_not_found` | invitation not found |
| `issue_not_found` | issue not found |
| `label_too_long` | label is too long |
| `last_live_organization` | an organization the user solely owns is the only live organization of the instance; it cannot be erased |
| `last_owner` | organization must have at least one owner |
| `link_limit` | a site can have at most {count} links |
| `link_not_found` | link not found |
| `member_not_found` | member not found |
| `monitor_not_found` | monitor not found |
| `name_length` | name must be 1 to 80 characters |
| `name_required` | name is required |
| `not_found` | resource not found |
| `not_while_impersonating` | this action is not available while signed in as another user |
| `organization_address_mismatch` | slug is required and must equal the organization's slug |
| `organization_limit` | you already own {count} organizations; ask an instance admin to add more |
| `organization_not_found` | organization not found |
| `origin_not_allowed` | the request origin is not allowed |
| `origins_invalid` | allowed_origins must be at most 20 scheme://host[:port] origins |
| `owner_must_transfer` | transfer ownership or delete the organization first |
| `password_reset_required` | reset the password before signing in |
| `password_signin_off` | sign in through the sign-in provider |
| `password_too_common` | choose a less common password |
| `password_too_short` | password must be at least 6 characters |
| `pixel_limit` | a project can have at most {count} pixels |
| `pixel_not_found` | pixel not found |
| `profile_not_found` | profile not found |
| `profiles_need_identified_mode` | profiles require SUPERMETRY_TRACKING_MODE=identified |
| `profiles_owner_only` | only owners and admins can change profiles |
| `project_limit` | site limit reached: this organization already has {any} sites; ask an instance admin to add more |
| `project_not_app` | not an app project |
| `project_not_found` | site not found |
| `project_not_pixel` | not a pixel project |
| `project_not_web` | not a web project |
| `purge_running` | a data purge is already running for this site |
| `rate_limited` | retry after the indicated delay |
| `reauth_required` | confirm your password to continue with this action |
| `recipient_invalid` | recipient must be a plain email address |
| `recording_not_found` | replay not found |
| `release_not_found` | release not found |
| `remote_timeout` | the remote service did not answer in time; try a shorter date range |
| `replay_left_changed` | this storage has changed or is no longer on the list: load the page again |
| `replay_left_deletions_changed` | the number of deletions that wait for this storage has changed: load the page again |
| `replay_left_empty` | this storage has no files of the server: is its disk mounted? |
| `replay_left_foreign` | this storage belongs to another installation |
| `replay_left_held` | the server could not check the storages at its start: restart it first |
| `replay_left_in_use` | the server still uses this storage: restart it first |
| `replay_left_keys_missing` | enter the keys of this storage first |
| `replay_left_keys_refused` | this storage does not accept these keys |
| `replay_left_listed` | this storage is on the list or in use already |
| `replay_left_kinds_changed` | the files that are missing are not the ones that the page has shown: load the page again |
| `replay_left_no_keys` | this storage has no keys |
| `replay_left_unreachable` | this storage cannot be used at the moment |
| `replay_move_running` | the recordings are still being moved to the storage saved before: wait until that is finished, or leave them in place |
| `replay_needs_account` | saved replays require a user account |
| `replay_old_files_changed` | the number of files that are not in the new storage has changed: load the page again |
| `replay_old_storage_changed` | this storage is not in use as the old one any more: load the page again |
| `replay_old_storage_used` | files of the last move are still in the old storage: choose "Stop using the old storage" first |
| `replay_place_unknown` | the recordings cannot be moved: the server cannot tell whether the new place is another one |
| `replay_same_place` | the recordings cannot be moved: the new place is the same as the old one, or one is inside the other |
| `replay_storage_locked` | a replay storage setting is locked by the environment |
| `replay_storage_unavailable` | the storage for recordings is unavailable; try again later |
| `report_cadence_invalid` | cadence must be weekly or monthly |
| `report_not_found` | report not found |
| `repository_exists` | ghstars: repository already tracked |
| `repository_limit` | ghstars: repository limit reached: this organization may track {any} |
| `repository_sync_running` | ghstars: sync already running |
| `repository_sync_too_soon` | ghstars: sync was started moments ago |
| `s3_fields_required` | all S3 fields except prefix are required |
| `saved_view_name_taken` | a view with this name already exists |
| `saved_view_not_found` | view not found |
| `saved_view_owner_only` | only the owner or an admin can change this view |
| `second_factor_locked` | too many wrong codes; retry after the indicated delay |
| `segment_invalid` | segment fields are invalid |
| `segment_name_taken` | a segment with this name already exists |
| `segment_not_found` | segment not found |
| `server_busy` | the server is busy; retry after the indicated delay |
| `settings_bundle_invalid` | the body is not a settings bundle |
| `settings_bundle_too_large` | the settings bundle is too large |
| `settings_export_unavailable` | settings export is unavailable |
| `setup_required` | this server has no account yet; create the administrator with the one-time setup link from the server log first |
| `share_password_required` | share password required |
| `share_password_wrong` | invalid shared dashboard or password |
| `share_section_hidden` | this section is not shared |
| `share_settings_invalid` | invalid shared link or password |
| `shared_link_not_found` | share not found |
| `sign_in_check_failed` | the sign-in, key or shared link could not be checked; try again |
| `signup_invalid` | signup details are invalid |
| `site_currency_invalid` | invalid site: revenue currency must be three uppercase letters |
| `site_currency_permanent` | invalid site: revenue currency is permanent once selected |
| `site_domain_invalid` | invalid site: at least one host is required |
| `site_retention_invalid` | invalid site: unsupported retention |
| `site_retention_limited` | invalid site: keeping events forever is not offered on this instance; choose 7, 30, 90 or 365 days |
| `site_slug_invalid` | invalid site: slug must be 1 to 63 lowercase letters, digits or single hyphens, not a reserved word or a 12-character id |
| `site_timezone_invalid` | invalid site: unknown timezone |
| `smtp_environment` | SMTP is configured by environment variables; unset SUPERMETRY_SMTP_HOST to edit it here |
| `sso_account` | this sign-in can no longer be used; start again |
| `sso_connected` | this account is already connected to the sign-in provider |
| `sso_expired` | this sign-in can no longer be used; start again |
| `sso_last_sign_in` | this account has no password; set one with a password reset link first |
| `sso_not_connected` | this account is not connected to the sign-in provider |
| `sso_not_fresh` | this sign-in can no longer be used; start again |
| `sso_person` | this sign-in can no longer be used; start again |
| `sso_unavailable` | the sign-in provider cannot be used at the moment |
| `stars_unavailable` | GitHub star tracking is unavailable |
| `too_many_issues` | the search matches more than 1000 issues; narrow it |
| `totp_required` | an authentication or recovery code is required |
| `tracker_owner_only` | only owners and admins can change tracker settings and country exclusions |
| `tracking_pixel_not_found` | tracking pixel not found |
| `tracking_pixel_tag_taken` | that tracking pixel tag is already in use |
| `trending_unavailable` | GitHub trending watching is unavailable |
| `update_starting` | another update is being started |
| `updater_no_answer` | the host updater helper could not accept the request |
| `updates_managed` | updates are managed by the operator of this instance |
| `updates_unavailable` | this deployment is not managed by the Supermetry updater |
| `user_search_anonymous` | searching by user is not available in anonymous tracking mode |
| `user_search_forbidden` | searching by user needs the permission to read profiles |
| `user_session_required` | a user session is required |
| `visit_not_found` | session not found |
| `wrong_password` | current password is invalid |
| `wrong_password_or_code` | password or verification code is invalid |
| `wrong_password_or_email` | password or email address is invalid |
