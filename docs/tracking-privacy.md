# Tracking and privacy

What Supermetry stores about your visitors and app users, for how long, and how to turn
it off. The first part is for anyone who runs or visits a site. The
[technical reference](#technical-reference) below has the exact rules.

## In short

- The website tracker uses no cookies or fingerprinting script. It saves a visitor's
  opt-out choice in `localStorage`.
- Dashboard sign-in uses cookies. [Account sessions](account-session-metadata.md)
  record the IP address used to sign in.
- An IP address is used while a request is handled: for the country, for limits and
  exclusions, and to make the visitor ID. It is not stored with visits or app errors. The
  full User-Agent is not stored either, only the browser, operating system and device type.
- On a website, a visitor ID is a keyed hash of the project, the IP address and the
  User-Agent. The key is random, new every day and deleted about 48 hours after that day.
  The same person gets a new ID the next day. An app is different: its visitor ID is made
  from the ID of the install and stays the same every day.
- By default (`identified` mode) page paths, referrers and campaigns are stored, and a site
  can link visits to a person by calling `identify`. You can turn this off, see
  [How to store less](#how-to-store-less).

## What is stored, and for how long

**Web analytics**

| Data | Kept |
|---|---|
| Each event and visit: time, daily visitor ID, page path and referrer without query string, source and campaign, country, browser, operating system, device type, screen width, language, time on page, scroll depth and event properties. With MaxMind data also region and city. | The project's raw data retention: 30 days for a new project, or 7, 90, 365 days or forever. Whole days are removed, so the last one goes a day or two later |
| Daily records made from them: one row per visit (daily visitor ID, pages in order, source and campaign, country, browser, operating system, device, and the profile if there is one) and one row per custom event (daily visitor ID, page, source and campaign, country, browser, operating system, device and its properties) | Projects set to `totals`, which new projects are: until about 10 days after the raw data retention, then only totals stay. Projects from before this setting, and those set to `keep`: **until you delete the project, the matching traffic or the profile**. Nothing is deleted when the retention is "forever", or while the deletion [has to wait](guide/retention.md#when-it-waits) |
| Totals per day and month | Until the project is deleted |
| The daily random key for visitor IDs | Until about 48 hours after that day |
| Profiles, only when your site calls `identify`: the ID and traits it sends | Until you delete the profile or the project |
| Heatmaps, off by default: number of clicks per spot of a page and device type, not per visitor | 90 days, removed a month at a time |
| Session replay, off by default. A recording contains the page as the visitor saw it and its address, without the query string. Password, one-time code, hidden and card fields are always masked | 30 days (1 to 365), and a default quota of 5 GiB per project. Active recordings can temporarily exceed it |
| Short links: number of clicks per day, country, device type and referring site (only its host name), not per visitor | Until you delete the link or the project |
| Imported daily totals from another analytics tool, with their sources and page paths | Until you undo the import or delete the project |
| With Stripe connected and profiles on: source, medium, campaign, country and product of a paying customer, under a keyed hash of the customer ID | 400 days after the last payment, or until you disconnect Stripe |
| With Search Console connected: search terms, pages, countries and device types from Google, not per visitor | Up to 490 days |
| README pixels: views per day, some by country, not per visitor | The project's raw data retention |
| Tracking pixels: views per day, not per visitor | Until you delete the pixel or the project. Hourly numbers: 30 days |
| Open counters, off by default: views per day, not per visitor | 400 days. A counter without views for 365 days is removed |
| GitHub stars: login name and ID of each person who stars a repository you watch | Until you remove the person or the repository |

**App Monitoring**

| Data | Kept |
|---|---|
| Error details and attachments, after personal data is removed | 30 days, removed a month at a time |
| Error and session rows. User, install and session IDs only as keyed hashes. Unlike a visitor ID, these hashes stay the same from day to day | The project's retention. App projects share monthly tables, so the longest retention of any of them decides |
| Issues: title, place in the code, comments and activity | Until you delete the project |
| Daily figures of errors, releases and sessions | The project's retention |
| User feedback: the text, page path, and keyed hashes of the contact email and user ID | Until you erase the user or delete the project |
| Spans | 14 days (1 to 14). All app projects share daily tables, so the longest setting decides when a day is removed; a project shows only its own |
| Logs | 7 days (1 to 30), removed like spans |
| Metrics | 14 days raw, 90 days per hour |
| Cron check-ins | 90 days |

[What is removed for privacy](guide/migrate-from-sentry.md#what-is-removed-for-privacy) lists
what App Monitoring deletes from an error before it is stored.

**People who sign in to your dashboard** are not visitors. Their active sessions hold the IP
address, country and browser of the sign-in, for at most 90 days, or 14 days without use. See
[Account session metadata](account-session-metadata.md).
With single sign-on, the account also holds the web address of the provider and the person's
ID there, until it is disconnected or deleted. A session through the provider ends after 24
hours (1 to 720).

When a server refuses an event because its host name is not in the allowed domains of the
website, it keeps that host name, the time of the last such event and a rough count for
sorting in memory, so that the people who manage the website can correct their settings. It
keeps at most five names for each website and stores no page address, IP address or visitor
data with them. A name is removed 24 hours after its last refused event, or when the server
restarts.

A database backup contains what the database held at that time, but no session recordings:
these need a backup of their own. Deleting data does not change the backups you have, and
does not call back emails, webhooks and exports that were already sent.

## How to store less

| To do this | Set this |
|---|---|
| Record visits and events without page paths, sources, referrers, campaigns, properties and profiles | `SUPERMETRY_TRACKING_MODE=anonymous` on the server, then restart. Paths you list in `SUPERMETRY_TRACKING_PUBLIC_PATHS` stay readable. Visits then have no source: reports show them as "Direct or unknown" |
| The same for one project, but keep page paths | Turn off **Enable profiles** in the project's settings |
| Wait for consent before anything is sent | Add `data-consent="required"` to the script tag and call `supermetry.consent(true)` when the visitor agrees. Session replay, if it is on, begins at that moment, with the page as it is then |
| Let a visitor opt out | Call `supermetry.optOut()` in their browser |
| Leave out networks, pages or countries | Add exclusions in the project's **Tracking** settings |
| Keep heatmaps and replay off | Do nothing, both are off by default. Replay also needs `SUPERMETRY_REPLAY_ENABLED=true` on the server |
| Hide text and input in replays | Turn on **Mask page content** in the replay settings. It is off by default. Images stay visible, see [What masking covers](#what-masking-covers) |

These settings change what is collected from then on. They do not delete what is stored.
Some things keep a source also with `anonymous` mode or with profiles off, for example the
click counts of short links and imported totals: see
[Sources that stay](#sources-that-stay).

**Do Not Track and Global Privacy Control:** the tracker script sends nothing for a browser
that asks not to be tracked. The server also drops such requests, unless you turn off
**Respect browser privacy signals** in the project's Tracking settings. Replay always
respects both.

## How to delete data

- **One person:** open the profile and choose **Delete profile**. This removes the profile, its
  events, visits and replays, and rebuilds the reports of those days. Older visits, whose raw
  events have expired, are found too if this person was the first one identified in them.
  Some records can stay, for example when two people used one visit: see
  [Erasure and retained data](#erasure-and-retained-data). Do not put personal data in event
  properties.
- **One app user:** see [Erasing a user's data](guide/apps.md#erasing-a-users-data).
- **Part of the traffic:** **Delete stored traffic** in the project's settings removes visits by
  date range and source or country. Replays, heatmaps, profiles with their traits, imported
  totals, the clicks of short links, and data from Stripe and Search Console stay.
- **A short link and its clicks:** delete the link.
- **A person in the GitHub stars:** remove them by login name.
- **Everything of a project:** delete the project. You can restore it for 7 days, then its data
  is deleted. A few things stay, for example the audit log and your backups: see
  [What stays after a deletion](#what-stays-after-a-deletion).

## What Supermetry cannot know

Host names, page paths, event names, properties and replays come from your site and can
contain personal data, for example a user name in a URL. Supermetry cannot recognise that.
Whether you need consent depends on the law that applies to you.

## Technical reference

### Tracking mode

`SUPERMETRY_TRACKING_MODE` accepts exactly `anonymous` or `identified`. Unknown values,
case variants, whitespace and an explicitly empty value fail startup validation.

The default is `identified`: when the variable is unset the server collects real page
paths, referrers and campaigns, and new projects are created with profiles on. Replay stays
off. Website analytics uses no cookies and stores no raw visitor IP addresses. Set
`SUPERMETRY_TRACKING_MODE=anonymous` for the strictest mode. The server logs the active mode
at startup and says so when identified comes from the default.

Upgrading an install that left the variable unset therefore moves it from anonymous to
identified. Existing projects keep their own profiles setting; only new projects start with
profiles on. An explicit choice never rewrites project configuration or purges existing rows.

Mode is fixed for the process lifetime. To change mode: stop intake on every
instance, drain/stop old writers and jobs, set the mode consistently, then restart
all instances and resume traffic. This is a maintenance boundary, not a rolling
upgrade protocol. Do not mix versions/modes. There is no distributed policy
barrier, durable invalidation epoch, or proof that a downgrade has completed
across independently running instances.

### Collection controls

Explicit identity collection requires **identified instance permission AND
project profiles opt-in**. Project settings cannot enable profiles in an anonymous
instance. Settings show configured opt-in, instance mode, effective mode and
restriction reasons. A profile flag alone is not a guarantee of identity-free
payloads.

When the identity gate is closed, intake suppresses profile identifiers/traits
and identify events, drops custom properties, and removes URL/referrer credentials,
query parameters and fragments. Queued event writes recheck current cached site
permission before each flush/retry and remove identity links, traits, properties
and referrer/campaign dimensions; session flushes clear campaign dimensions too. A text that
the project may not keep is not added to the dictionary of names either. Unknown/deleted
sites fail closed. Policy checks use memory, not DB reads on ingestion. A transaction
already underway can finish under its prior snapshot: use the maintenance boundary for
strict downgrade completion.

**Remaining payload limits:** hostnames and event names may themselves contain
identity. New paths on an anonymous instance use the explicit substitution contract below.
On an identified instance real paths are stored for every site, whatever its
profiles setting (query string and fragment are still dropped), and imported or
legacy paths are not rewritten. Arbitrary text cannot be proven anonymous by stripping a profile key.
The controls therefore do not promise personal-data-free storage. Anonymous
imports and raw exports are denied; trusted operators remain responsible for
what application code places in URLs, event names and replay content.

GPC (`Sec-GPC: 1`) and DNT (`DNT: 1`) drop event and heatmap submissions while the
project setting `respect_privacy_signals` is on, which is the default. Browser
collection always honors those signals and visitor opt-out, whatever the setting. Tracker consent denial/withdrawal gates the
common upload path and heatmap buffers; the base transport must not bypass consent
through a direct extension upload.

The server stores a referrer without its query string, fragment, user name and password,
in every mode. Source, search engine and spam are recognised from the full address, before
it is cut. Referrers stored by older versions are not rewritten and can still have their
query string.

#### Sources that stay

These keep a source also in `anonymous` mode or with profiles off:

- **Short links** count clicks per day by referring site. Only its host name is stored, for
  example `news.example.com`, not the page, and the counts are not per visitor.
- **Imported daily totals** keep the sources and page paths they came with.
- **Stripe customers** stored while profiles were on keep their source, medium, UTM source
  and campaign until 400 days after the last payment.
- **Search Console** keeps the search terms and pages that Google reports, for up to 490 days.

#### Stripe

The row of a paying customer holds source, medium, UTM source, campaign, country and product
under a keyed hash of the customer ID. It is written only with profiles on. Also with
profiles off, Supermetry keeps for each refund its amount, currency, time and a keyed hash
of the charge (400 days), and the IDs of handled Stripe events (30 days). A payment itself
is stored as an event of the project. It carries the profile ID if your site sends one to
Stripe.

#### Strict origin and blocked referrers

Two per-site, opt-in controls reduce forged events (Site settings, Tracking):

- **Strict origin** (`strict_origin`, off by default). The normal check trusts the page URL inside the event, so anyone who knows a site ID can post events with an allowed hostname. With strict origin on, the request must also carry an `Origin` header (or, if absent, a `Referer`) whose host is one of the site's allowed hosts. Other requests are dropped with a normal `202` response and counted in `ingest_origin_rejected_total`; no error is returned, so a sender cannot learn what to change. Browsers always send `Origin` on cross-origin POSTs, so the tracker script is unaffected. **Server-side senders and other non-browser clients usually send neither header, so turn this off for sites that use them.** A script can still fake the header, so this raises the cost of spam but is not authentication.
- **Blocked referrers** (`blocked_referrers`, up to 200 domains). Events whose referrer is on the list, or a subdomain of a listed domain, are dropped as spam-referrer traffic, exactly like the built-in list. See `SUPERMETRY_REFERRER_SPAM_FILE` in the configuration guide for an instance-wide list.

### Replay is independent

Replay requires **instance `SUPERMETRY_REPLAY_ENABLED=true` AND project replay opt-in**.
Identified mode alone never enables it. Anonymous mode does not automatically
forbid an explicitly enabled recorder; ordinary historical replay reads remain
blocked in anonymous mode because recordings can contain identity.

The consent setting of a project has three values. **Automatic** (`auto`) records without
asking, unless the page has `data-consent="required"`: then it waits for
`supermetry.consent(true)`. **Always require consent** (`always`) waits for it on every page.
`supermetry.optIn()` lifts an opt-out and is no consent. After an opt-out, a page that waits
for consent needs a new `supermetry.consent(true)` before it is recorded again.
**Never record** (`never`) records nobody, also with the project opt-in on: the script
does not load the recorder, and the server refuses recordings.
A page can be stricter than its project: with `data-replay="never"` on the script tag it is
not recorded, and with `data-replay="always"` it waits for consent. Any other value than `auto`
and `always`, also an empty one, works like `never`.

Masking combines with OR. Sample, retention and quota settings use the smaller
explicit cap; stricter project choices survive environment configuration. Settings
responses expose configured/effective values, instance caps and restrictions;
API updates that exceed instance policy are rejected. A zero sample rate disables
all recording, including triggers: the project counts as switched off, and the script
does not load the recorder. Triggers do not override the sampling ceiling.
Trigger-only recording is therefore not active: a visit is recorded in full or not
at all, and the UI disables the trigger controls without rewriting stored values.

Replay start, chunk and CSS upload admission recheck cached project permission,
origin, GPC/DNT, required consent assertion and current settings. The recorder
receives a policy fingerprint of the masking, consent and trigger settings and sends
it with uploads; missing/stale fingerprints are rejected after one of these changes.
This prevents an older recorder from continuing under superseded settings. It is not a
secret or proof of user consent. The recorder then drops what it has not sent and records
nothing for 35 to 95 seconds. After that it checks opt-out, consent, GPC and DNT and asks
for the new settings, as when a page loads, and begins with a new snapshot of the page. In
the list this goes on in the recording of the same visit. A page asks at most three times
until it is loaded again. Text that is still visible after the wait is in the new recording.
A page that was recorded with masking is recorded without it only after the next page load.
The same holds for a page that asked for the settings while masking was on and was not recorded.
A page that waits for consent learns the settings only when the visitor agrees: text that is
visible at that moment is recorded under the settings of that moment.
The hourly cleanup applies the retention period and storage quota. The server checks
the sample rate for every upload. A lower rate ends
only the recordings that it no longer selects; a rate of zero ends all.

**Changes of the replay settings** are in the audit log of the organization as
`site.replay_settings_changed`, with the time, the user, the project, and the old and new value
of each changed setting. These are the values that the project has chosen, not the limits of
the instance. The settings that an import gives a new project are there too. Changes of the
organization's retention cap are `replay.retention_cap_changed`. The page shows a user with
name and email address while they are a member of the organization, and otherwise only by
number, for example an instance admin who set the cap or a former member. When an instance
admin was signed in as the user, the page says so. Changes of environment variables are not in
the audit log.

**Replay limits:** consent is a client assertion, not a cryptographically verified
consent receipt. Masking runs in the recorder; the server accepts opaque compressed
recordings and cannot prove a forged payload was masked. Required masking and
fingerprint checks are not server-side content anonymization. To meet the storage quota, cleanup removes the oldest recordings first.
It can remove a whole older day if every recording on it has been idle for at least
30 minutes. Otherwise it skips active recordings, even if they started before
midnight in the project's time zone. If active recordings alone exceed the quota,
the server logs a warning and waits for the next hourly cleanup.

**Replay retention caps:** a site's effective replay retention is the smallest of
`SUPERMETRY_REPLAY_RETENTION_DAYS` (when set), its organization's cap (when set)
and the site's own `retention_days`. An instance admin sets the organization cap,
1 to 365 days, with `PUT /api/private/admin/organizations/{org}/replay-retention-cap`
(see the instance admin API guide), so a hosted deployment can give each plan its
own retention; no cap is the default and changes nothing. The settings API reports
`org_retention_capped` when the organization cap is what lowers the value, and the
site's replay settings page shows the organization maximum. The hourly cleanup
enforces the effective value, so **lowering a cap deletes recordings older than the
new retention at the next run**; raising the cap later does not bring them back.
The cleanup logs one line per site per run (`replay retention`) with counts only:
site id, effective days, the organization cap, sessions deleted for age and sessions
kept.

A recording file that has no entry in the list of recordings is not covered by this
cleanup. A daily job deletes such a file when its day and its last write are older than the
project's current retention period plus seven days, and it still has no entry 15 minutes
after the job found it. The job logs only the number of files and their size. It keeps
files of unknown projects, of deleted projects until these are erased, and of projects
whose replay settings it cannot read, and files whose visit has an entry on another day. It
deletes nothing while the storage has the ID of another installation, or has had the one of
this installation for less than seven days.

#### What masking covers

These fields are masked in every recording: password fields, hidden fields, and fields with
`autocomplete` for a card (`cc-…`), a password or a one-time code (`one-time-code`). After "show
password" a field stays masked if the recording saw it as a password field before. A field that a
page draws itself, or that is not marked as one of these, is not recognised.

With **Mask page content** on, a recording holds stars in place of:

- all texts, also in shadow DOM and in frames of the same site;
- the values of all fields, buttons, checkboxes and options. The option chosen in a list is not
  recorded;
- titles, placeholders, `alt` and `aria-label` texts, and all other attributes except those named
  below.

These stay, because playback needs them:

- images with their full addresses, including images written into the page, and drawings (SVG);
- styles, and the names in `id`, `class`, `part` and `slot`;
- the names of fields, elements and attributes, and whether a box is ticked;
- attributes of HTML for the layout, such as `width`, `colspan` and `lang`;
- known states with a known value, for example `data-state="open"` or `aria-expanded="true"`. Any
  other value is masked.

The number of characters can still be seen. Do not put names or other personal data in these
places, or do not record such pages.

The address of the page is recorded without its query string and fragment. With masking on this
also holds for links, forms and frames, and of `mailto:` and `tel:` links only the kind is kept. With
masking off, links and forms on the page keep their full addresses. A user name and password in the
address of an image are left out in every recording.

A server with masking on does not accept recordings from an older recorder that a browser still
has in its cache. Recordings that already exist are not changed; they go when the
retention of the project is over. To remove them sooner, set the retention in the replay
settings to 1 day. The cleanup runs once an hour; the next one deletes everything from before
yesterday, also saved recordings. Those of today go in the second night after that, in the time
zone of the project. Then set the retention back. There is no
button to delete a single recording; **Delete profile** removes those of one person.

### Historical reads

Anonymous mode blocks ordinary profiles, session/event detail, raw replay and
assets, property values, free-form exploration, raw exports and imports. Guards
apply to HTTP/private/public routes, query engine entry points before cache,
MCP tools/resources and report/export boundaries; authorization remains required
in every mode. Switching back to identified restores only access already permitted
by the existing tenant/site/capability authorization model.

Counts and time-series remain available. Canonical country, device, browser, OS
and channel breakdowns are supported through a finite safe-value allowlist; unknown
legacy/imported labels do not escape as arbitrary text. Filters are limited to
nonempty canonical values on those safe dimensions using `is` or `is_not`. Unknown
labels are coalesced to the empty bucket before finalizing metrics; selecting that
bucket as a filter is restricted because legacy labels cannot be selected by a
single canonical equality. Query caches are separated by instance mode, path sanitizer version and policy
fingerprint. General page/referrer/source/UTM/property/event-name dimensions and
filters remain denied, except for the bounded verified page view below.
Reports omit page/source breakdowns in anonymous mode. Custom report/query paths
cannot bypass the engine policy through a previously populated cache.

#### Verified page paths

`SUPERMETRY_TRACKING_PUBLIC_PATHS` is a JSON array of exact public path literals, for
example `["/", "/pricing", "/docs"]`. Absent or `[]` declares no paths public.
Explicit empty/malformed input fails startup. At most 128 entries of 512 UTF-8
bytes each are accepted. No patterns, prefixes, parameter capture or identifier
heuristics are used. Operators must declare only literals suitable for exposure;
this is a publication decision, not a personal-data detector.

For effective anonymous collection, exclusions inspect the original path first.
Then the server replaces the path with an exact declared literal or the single
`/[redacted]` fallback before dictionary interning, session updates and heatmap
collection. Credentials/query/fragment are omitted from the path; encoded and
noncanonical paths fall back. Original path segments never appear in the fallback.
The Sessions interface displays the stored path; it does not reconstruct or
replace the fallback label. An identified instance does not replace paths: new
events of every project keep their real path, without query and fragment, also
with profiles disabled. After a coordinated restart in identified mode, new
sessions keep their actual paths; older `/[redacted]` values remain redacted
because the original path was discarded, not merely hidden.

The path evidence makes no assertion about retained hostnames, event names or
opaque replay payloads. Campaigns and properties do not gain verified provenance.

Only pageview events receive server-issued `path_sanitizer_version=1` and a
SHA-256 fingerprint of the version and literal set. Client fields cannot establish
trust. Queued writes revalidate the version, current fingerprint and cached safe
label; invalid/unverified buffered paths become ID zero without being promoted.
Old events and CLI imports default to version zero even when their text happens
to match a public literal. In anonymous mode the maintenance loader stores no
paths; its events remain unverified and do not enter this view.

Migration 0027 adds event evidence and separate `verified_page_sessions` and
`verified_page_day` tables. All keys and aggregation groups carry the version and
policy fingerprint. Ordinary closed sequences, day/month/block rollups, sessions,
replay and imported aggregates are never used as evidence for safe page reads.
The event-only closed projection supports rebuilding the verified daily rollups
after raw partitions expire. A reclose that would lose existing verified groups
fails explicitly; use rollup recomputation from retained closed records instead.
No timestamp or matching dictionary value retroactively grants trust.

The anonymous query/API/MCP view accepts exactly one `page` or `path` dimension,
no filters, and only `visitors`, `visits`, and/or `pageviews`. It supports sorting,
pagination, comparisons and query CSV. CSV filenames carry `-verified-only`;
`X-Supermetry-Privacy-*` response headers carry the scope, version, policy and exclusions.
The CSV body keeps its existing columns and does not embed JSON metadata. Dates use the site's time zone; another
requested time zone is rejected. Visitors and visits mean daily visitors/sessions
with at least one verified pageview under the **current exact policy**. Range
counts add those daily counts. Totals are deduplicated across paths before
aggregation, not summed from path rows. Legacy, imported and other-policy cohorts
are excluded even in mixed date ranges. Metadata explicitly reports
`view=verified_paths`, `coverage=verified_only`, version, policy fingerprint and
unverified/import exclusions; it does not claim complete historical coverage.
A single SQL snapshot chooses hot versus closed data at the close boundary.
Cache keys include mode/version/fingerprint/close generation, and output labels
are validated against the current allowlist. Changed literal sets intentionally
exclude earlier-policy cohorts rather than relabeling them. Restoring the exact
previous policy restores its previously verified cohort, not unverified history.

Entry/exit, bounce/duration/engagement/revenue, combined dimensions, page filters,
page time-series, event/property/campaign exploration and raw exports remain
restricted. Dashboard cards and scheduled reports have not been redesigned for
this partial-population view; anonymous reports still omit page/source sections.
No session-wide or replay anonymization is claimed.

Administrative configuration (site names, saved definitions, account information)
is not analytics payload redaction. This policy does not rewrite every string
in the application or replace account/security authorization. Maintenance-level
database access and operator backup commands are outside this HTTP analytics
read policy; protect their credentials and artifacts separately.

### Erasure and retained data

#### What stays after a deletion

After a project is deleted and the 7 days are over, these remain:

- the entry of the project itself, and the audit log;
- names in a lookup table that all projects share. Sources, mediums, host names,
  regions, cities, languages, browsers and operating systems with their versions stay for good. Page paths, referrers, campaigns, UTM content and terms, and event names are
  removed a day or two after nothing uses them any more. The table does not say which project
  or visitor a name came from;
- files in a storage for recordings that the server used before, if an administrator has taken it
  off the list or has not confirmed it, or if the server has no entry for them;
- backups, and emails, webhooks and exports that were already sent. The history of sent
  alerts is kept for 30 days by default, and is deleted with the project.

The same files remain after **Delete profile**. It also leaves the
row of a Stripe customer: that row has no name and no link to the profile.

**Delete profile** waits while the storage of the recordings is away: the profile and its
visits go first, the files last.

While recordings are being moved to another storage, a deletion covers both storages. If the
old one cannot be reached, the deletion waits until it can be. The same holds for each storage
that the server used before and in which it has left files: see
[Storages used before](../deploy/README.md#session-replay). If an administrator says that such a
storage no longer exists, or takes it off the list, no deletion waits for it any more. What is
left there then has to be deleted by hand.

User feedback that has neither the hash of a user ID nor a stored error event cannot be
found for one person. It stays until you delete the project.

#### How a profile is deleted

Changing to a stricter mode keeps existing rows and recordings. Ordinary historical
identity reads are blocked, while the separately authorized profile deletion endpoint
remains available and checks tenant, site and action permissions. It needs a known
profile ID.

A deletion is stored as a request and runs in the background, in batches. It resumes
after a restart, and failed requests are tried again. It removes the profile's raw events,
the visits they belong to, their daily records and verified page links, then the profile
itself and the files of its replays, and rebuilds the affected days. The profile ID is remembered as a hash
for 48 hours, so that events still on their way cannot create the profile again.
Erasure and closing share a database lock. Closed sessions carry the profile that
was identified first in them, so erasure also finds sessions whose raw events
have expired.

Two people can be identified in one session. While its raw events exist, erasure
deletes the events of the erased profile and those without a profile, and keeps
the events that name the other person. The session's start time and traffic source
stay. When the raw events have expired, only the first person is known:

- Erasing the first person deletes the whole session, including the other person's part.
- Erasing the second person leaves the session, including the second person's part and its recording.

If the raw events expired only in part, the other person's expired part goes when
later events of theirs remain. If none remain, the rule above applies.
A session still open more than two minutes after erasure started can write its
old counts (pageviews, events, last activity) back; the erased events stay erased.

Custom events closed without a session ID are deleted only when no other session
has the same daily visitor ID that day.

Recordings do not store the profile. Erasure finds them by the session ID of the
sessions above, also after the raw events have expired, and deletes them whole,
including the part of another person.

A finished request and its `profile.erased` audit entry report
`custom_events_kept` and `shared_sessions_kept` (second person erased, session
left). The session count is a lower bound, because most such sessions cannot be
recognized after raw expiry. How many sessions of the first person also held
someone else's part is not known. Both counts are null for requests finished
before they existed.

While a deletion waits, runs or has failed, the **Data health** page lists it for owners and
admins, who can start a failed one again. The list and its API
(`GET /api/private/sites/{site}/erasures`) name the deletion by its number only. They do not
show the profile's ID or name, a hash of them, or the names of files.

The visit numbers of a finished deletion are kept for 7 days, with the visitor
numbers and times, so that late data is not stored again.
The names of its recording files, which contain the visit number, are kept for up to
14 days, or longer if a file cannot be deleted: during the first 7 the server looks for
the files again, because another server can upload a part that it still had on its own
disk.

During an update an old and a new server process can run side by side. A deletion
that the old process started or finished follows the old rules, at least in part:
records from before the raw data retention and reports in a linked app project can
stay. If the old process finished it, all counts are null. If the old process
started it and the new one finished it, the counts can be 0 although records
stayed. The profile is gone then, so the request cannot be repeated. The person's
hashed ID in the app project stays in such a request until a new server clears it,
when it starts or within an hour. Before an update, wait until no deletion is
open, and stop the old process before deleting a profile.

If the website is linked to an app project when the deletion is requested, the
error reports it passed on to that project are covered too. The reports stay, so
issue counts and charts keep their totals. The person's hashed ID is removed from
them, and so are their tags, except `category`, `error_code` and `process`. The
tag breakdown of an issue no longer counts the removed tags, and the number of
affected installs or users can go down by one, in the daily figures only on days
that are still being recalculated.

The app project stores the number of the website with each such report. A report counts
as this person's if it came from this website and has the hash of the profile ID, also if
several websites are linked to the app project. The number of the website is not shown and
not exported. A report from before this number was stored counts only if all of this is
true:

- it has the hash of the profile ID and arrived after the website was first linked;
- it has nothing that only an SDK in the app sends (a user, session, trace, SDK
  name, environment, runtime or system version);
- no other website is or was linked to the same app project, because two websites
  can use the same ID for different people;
- it arrived before the update that added the number, or at most a day after it. If an
  older version runs beside the new one for longer than that, the reports it stores later
  keep the hashed ID and are only counted.

An event that an app sent to the app events endpoint itself, with the same ID as
its install ID and none of these fields, looks the same and is treated the same if it is
from that time.

Everything else with the same hash stays, because a user ID in the app need not
mean the same person: `linked_app_records_kept` is the number of these error
events, sessions, logs, user feedback and product events, `linked_app_events_anonymized`
the number of reports cleared. Both are null without a linked app project, and for a
caller who may not read profiles of that project. To remove what was kept, use
the app project's own user erasure, with the ID both as user ID and as install ID
(`docs/guide/apps.md`).

Rights on the website are enough: whoever may delete its profiles also clears
these reports in the linked app project. Only organization owners and admins may,
and they have access to all its projects.

Until a request is done, it keeps the person's hashed ID in the app project. A
failed request keeps it for the retry. The app project is the one linked when the
deletion was first requested, also if the link has changed before a retry; a
project linked since then is not covered by that request. Rows that another
process keeps locked are tried again later, like any other error.

Reports of the person that arrive in the 48 hours after the deletion are stored
without the ID, like other events of the website.

Not covered: visits in which the profile was never identified, exports, backups,
app projects the website was linked to earlier, and text in a report that names
the person, such as stack frames.

Replay files and PostgreSQL cannot share one transaction. The request therefore lists the
files of the recordings, deletes the visits and the profile, and then the files. While their
storage is away it waits, and it goes on with the files that are left.

### Dashboard and navigation policy

The authenticated site bootstrap includes the instance policy separately from
project profile opt-in. The interface uses the instance policy to gate historical
analytics before mounting query hooks. Missing policy shows an unavailable state;
it never grants identified access. Server authorization and privacy checks remain
the authority, including direct API requests.

Anonymous dashboards retain aggregate counts, trends and canonical breakdowns.
Verified page counts are a separate partial cohort: only current-policy verified
pages, with historical unverified data and imports excluded. They do not support
page filters, combined dimensions or session-derived page metrics. Unsupported
saved filters require removal before queries run; the interface does not silently
remove them and change the requested population. Restricted detail screens explain
the policy instead of requesting forbidden data. Terminal authorization failures
remain errors and stop automatic retries/live polling. Dashboard cache keys include
the instance mode so identified results cannot fill anonymous views.

Replay navigation depends on identified historical-read permission and the user's
replay grant, independently of whether new recording is enabled. The replay view
shows recording status and the project settings link; disabling collection does
not by itself erase recordings or revoke separately authorized historical reads.
