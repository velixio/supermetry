# Instance admin API

Instance admins manage the whole instance through `/api/private/admin/*`. The routes below can be called with an admin browser session, and, except where noted, with the admin API key. The full request and response shapes are in `internal/api/openapi.yaml`.

## Admin API key

Set `SUPERMETRY_ADMIN_API_KEY` to a random string of at least 32 characters. Shorter values leave key auth off and log a warning at startup. Send it as a bearer token:

```sh
curl -X POST https://analytics.example.test/api/private/admin/users \
  -H "Authorization: Bearer $SUPERMETRY_ADMIN_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"email":"new.user@example.test","org_name":"Acme","send_reset":true}'
```

The key authenticates `/api/private/admin/*` only. It acts as a hidden system user, shown in the audit log as `admin-key@system.invalid`. It cannot call `update/apply`, which needs the admin's password. Keep it out of shared shells and rotate it by changing the environment and restarting.

## Delete an organization

`DELETE /api/private/admin/organizations/{org}` deletes an organization the same way an owner delete does: it can be restored for 7 days and the notice emails are sent. A project that was deleted before and can still be restored counts too. Organizations that hold only demo data, or nothing, are erased at once.

Erasing removes the projects with their data, and everything else of the organization: members, invitations, API keys, notification channels, connections to other services, exports and settings. User accounts stay. The entries of the audit log stay too, with the action, the time and the IDs, but without names, email addresses and other text. The organization is called "Erased organization" from then on, and its slug can be used again.

The owner can restore it, and an instance admin can too: `POST /api/private/admin/organizations/{org}/restore` restores any deleted, not yet erased organization inside the 7-day grace period, whoever deleted it, and returns `204`. It answers `404` for an unknown or erased organization, `409 {"error":"not_restorable"}` outside the grace period or when the organization is not deleted, and `409 {"error":"site_limit"}` when the restored sites would exceed the site limit. It is audited as `instance.organization.restored`.

### Erase an organization now (irreversible)

`POST /api/private/admin/organizations/{org}/erase` with `{"slug": "<the organization's slug>"}` deletes an organization permanently without waiting for the 7-day grace period. Instance admins only (a session or the admin key). It cannot be undone: afterwards `restore` answers `409 {"error":"not_restorable"}` and the data is gone.

- The slug must equal the organization's slug, otherwise `400` (a guard against erasing the wrong one). An organization that is already erased has no slug any more: the answer is `200 {"status":"erased"}` for any slug. Unknown organization: `404`; not an instance admin: `403`.
- A live organization is deleted first (same as `DELETE`), then every site is queued for erasure at once. The site-erasure job (it runs every minute) removes events, sessions, replays and their stored files, profiles, imports, saved reports and the rest, retrying after a crash or a storage failure, then marks the organization erased. Large sites can take longer.
- `202 {"status":"erasing"}` while the work is queued or running; `200 {"status":"erased"}` once finished. Calling again is safe and does not repeat the audit entry.
- `409` if it is the only live organization of the instance.
- Users are kept (they may belong to other organizations).
- Audited as `instance.organization.erase_now` with counts only (slug, whether it was already deleted, sites queued).

`GET /api/private/admin/organizations/{org}` also returns an organization in its grace period, with `deleted_at` and `restorable_until` set; erased organizations are `404`.

## Delete a user account

`DELETE /api/private/admin/users/{user}` deletes an account without the user's password. Instance admins only (a session or the admin key). It cannot be undone.

- Body: `{"email": "<the user's email>", "erase_owned_orgs": true}`. The email must equal the user's email (compared case-insensitively), otherwise `400`. `erase_owned_orgs` defaults to `true`. Unknown user: `404`; not an instance admin: `403`.
- `409` with a detail for: a system user, an instance admin (demote first), your own account, and the last enabled instance admin.
- Organizations where the user is the only owner are erased at once (see "Erase an organization now") when `erase_owned_orgs` is `true`. If one of them is the only live organization of the instance, the whole call is refused with `409` and nothing changes. With `false`, a sole owner of a live organization gets `409 {"error":"last_owner","orgs":[{"id":1,"slug":"acme"}]}` and nothing changes. Organizations with other owners just lose the member.
- The user's sessions end, memberships are removed, and the account is blanked. Invitations the user sent stay with their organization. Its email is replaced by a placeholder, so the same address can sign up again. API keys and share links stay with their organization.
- Answers `200 {"status":"deleted","orgs_erasing":N}`; the N organizations are erased by the background job within about a minute.
- Audited as `instance.user.deleted` with the user id and counts only, never the email.

## Set site retention

`PATCH /api/private/admin/sites/{site_id}` with `{"retention_days": 30}` sets how long raw data is kept. Allowed values are `0`, `7`, `30`, `90` and `365`.

A site with `detail_retention` `totals` deletes the visit details of the days after this period for good, and `GET /api/private/admin/sites` says which sites do. For a shorter period on such a site:

- The request needs `"confirm_detail_removal": true`, and `seen_retention_days` and `seen_detail_retention` with the values that the site had when the person decided. Otherwise, or if the site has other values by then, nothing is stored and the answer is `409` with the code `detail_removal_confirmation_required`.
- With a browser session, the admin must have confirmed their identity within the last 10 minutes, otherwise `403` with the code `reauth_required`. The admin key needs no confirmation of an identity.
- No details are deleted for the next 7 days.
- Besides `instance.site.retention_changed`, the audit log of the organization gets `site.detail_retention_changed`.

## Project activity and replay visibility

On the Projects page and in organization details, **Last event** for an App Monitoring
project is the time of its latest retained app event. Pageviews count web traffic.

`PATCH /api/private/admin/settings` with `{"replay_visible":false}` hides the Replays
menu, recording links and project replay settings. Recording and API permissions
stay the same. Each membership in `GET /api/private/me` reports `replay_visible`. It is `true` until an
administrator hides replay, also while recording is off for the whole server: the replay settings
then say so.

## Cap an organization's replay retention

`GET`, `PUT` and `DELETE /api/private/admin/organizations/{org}/replay-retention-cap` read, set and remove an organization's cap on session replay retention, so each plan of a hosted deployment can have its own retention (for example 30 days on a free plan, 45 on a paid one). Instance admins only (a session or the admin key); organization owners get `403`.

- `PUT` takes `{"days": N}` with N from 1 to 365, or `{"days": null}` for no cap. `DELETE` is the same as `null`. A missing, out-of-range, fractional or non-numeric `days` is `400`; an unknown organization is `404`.
- Every call answers `{"days": N | null, "source": "org" | "none"}`; `source` is `none` when there is no cap.
- A site's effective replay retention is the smallest of `SUPERMETRY_REPLAY_RETENTION_DAYS` (when set), this cap (when set) and the site's own setting. A site cannot save a retention above the cap (`409`), and its replay settings report `org_retention_capped`.
- Lowering a cap deletes recordings older than the new retention at the next hourly replay cleanup; raising it later does not restore them. The cleanup logs one count-only line per site per run.
- Audited as `replay.retention_cap_changed` with metadata `{"days": N | null, "changes": [{"setting": "retention_cap_days", "old": …, "new": …}]}`. A call that changes nothing writes no entry.

## Create a user

`POST /api/private/admin/users` with `email`, and optionally `name`, `org_name` and `send_reset`. The user gets an unusable password; with `org_name` they own a new organization. It returns `201`, or `409` if the email exists. With `send_reset` the user is emailed a password-set link; when mail is not configured the response carries a one-time `reset_url` instead, with a `reset_id`. `GET /api/private/admin/users/{user}/password-reset/{reset_id}` tells whether that link is still `open`, with the seconds left in `expires_in`, was `used` or is `expired`. While `SUPERMETRY_PASSWORD_SIGNIN=false`, creating a user answers `409` with the code `password_signin_off`: send an invitation instead.

## Disconnect a user from the sign-in provider

`DELETE /api/private/admin/users/{user}/identity` removes the connection of a user to the [single sign-on](single-sign-on.md) provider, for example after the provider gave the person a new account. It ends the sessions the user opened through the provider, tells them by email and answers `204`.

- With a browser session, the admin must have confirmed their identity within the last 10 minutes, otherwise `403` with the code `reauth_required`. The admin key needs no confirmation.
- `409` with the code `sso_not_connected`: the user is not connected.
- `409` with the code `sso_last_sign_in`: the user has no password. Call `POST /api/private/admin/users/{user}/password-reset` first and disconnect when they have set one.
- `409` with the code `password_signin_off`: the provider is the only way to sign in to this server.
- `403` for an instance administrator, who can only be disconnected by themselves. `404` for an unknown user, and for everyone while no provider is configured.
- Audited as `instance.user.sso_unlinked`.

`GET /api/private/admin/users/{user}` says in `sso_linked` whether a user is connected. The field is missing while no provider is configured.

## Sign in as a user

`POST /api/private/admin/users/{user}/impersonate` starts a support session as that user.

- With a browser session, the admin must re-enter their password. The admin's own session is replaced and the call returns `204`.
- With the admin key, it returns `200` with `{token, expires_at}`. Send the token as the `supermetry_session` cookie. Like any cookie session, mutating calls (anything but `GET`, `HEAD` and `OPTIONS`) also need a `supermetry_csrf` cookie and an `X-CSRF-Token` header carrying the same value; a front service can pick any random value for both.

The session lasts 1 hour (a hard limit) and the UI shows a banner. It cannot use admin routes; change the password, email or two-factor settings; delete the account; revoke sessions; create API keys; send or accept invitations; change member roles; or create share links, notification channels, alerts or scheduled reports. It is refused for instance admins (`403`), disabled users (`403`) and users who must reset their password (`409`). Each start is recorded in the instance audit and in each of the user's organizations, and the session ends if the admin is demoted, disabled or deleted.

Every organization audit entry written during the session carries `impersonated_by` (the admin's user id) in its metadata, so support actions are told apart from the user's own.

A session started with the admin key belongs to the key's system user, not to the key value: rotating or unsetting `SUPERMETRY_ADMIN_API_KEY` does not end it, and it runs until its 1 hour limit. To end one sooner, call `POST /api/private/auth/logout` with the token, or disable the user.
