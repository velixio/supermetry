# Changelog

All notable changes to Supermetry are listed here, newest release first.

Supermetry is a self-hosted web analytics product: one Go binary and PostgreSQL, no ClickHouse, no Kafka, no Node in production.

## Unreleased

### Changed

- App Monitoring marks the crash-free readings of single days and shows sessions and errors with their shares.
- Issues draws the event trend of each issue in equal intervals and no longer repeats the status and type.
- Projects shows crashes beside the visitors of apps, or their errors when an app reports no visitors, and links to the install steps of projects without events.
- New web projects show their snippet until the first event arrives or an import completes, then open the dashboard.
- The question to remove the demo is one line, shown only on Projects and on dashboards that have received data.
- New demo projects include all five Web Vitals, two cohorts, and two short links with clicks.
- Events fits desktop windows, opens a row to show its full text, shows cards on phones and tablets, lists custom properties first, and hides time on page and Web Vitals until you switch them on.
- Sessions fits more columns into the window and keeps the full details in the timeline. Profiles are cards on phones.
- Performance and Releases are cards on phones, and filters wrap instead of running off the screen.
- Data health starts with the number of recorded drops today and their main reason.

### Fixed

- Deleting recordings while they move to another storage no longer reports now and then that the old disk is missing.

## v0.3.7 (2026-12-31)

### Changed

- Issues shows the latest matching event first, separates Last seen and First seen, and saves the sort order with each view. Admin Users opens with the most recent sign-ins first.

## v0.3.6 (2026-12-30)

### Changed

- Older app ingest keys now appear in full in **Settings → App** and **Settings → Installation** after Supermetry accepts the next report using the current key.

### Fixed

- The assistant setup in **Organization settings → MCP** names the dedicated MCP key, not an API key, as the value of `SUPERMETRY_MCP_KEY`.

## v0.3.5 (2026-12-30)

### Changed

- Switch between light and dark themes from the button beside Help in the dashboard header.
- App installation groups public keys and endpoints above expandable guides. Create a DSN for each environment and select it to update the setup examples.

- Owners and admins can copy newly issued public app ingest keys from **Settings → App** and **Settings → Installation** without rotating them. Older keys still work and display their prefix.

### Upgrade

- Back up before updating. Migration 0360 stores the current public ingest key for newly issued keys. Existing keys keep working. If you need an older key, check the app configuration before rotating it.

## v0.3.4 (2026-12-30)

### Added

- In **Organization settings → MCP**, create, test, rotate and revoke dedicated keys for AI assistants. Select projects and an expiration date, then choose whether to allow app diagnostics, logs or realtime activity. Existing general-purpose keys keep their permissions.
- Copy client configurations that reference an environment variable for Claude Code, Cursor, Codex and VS Code.
- Assistants can check their access, look up metric definitions and read project timezones. Structured web reports include dates, units and flags for open periods and omitted rows. Text results remain available.

### Fixed

- Reports keep the correct dates when a query crosses midnight in the project's timezone.
- A burst of unrelated hostnames is less likely to displace a frequently refused hostname from the list.

## v0.3.3 (2026-12-29)

### Changed

- Reports for a period that ends today, such as the last 30 days, reuse the days that are already closed instead of reading them again on every request. Only today is read fresh. The cards at the top of the overview no longer compute the same totals twice.

### Fixed

- Erasing a person's data, purging data and deleting visits now update cached reports at once. Before, a report of closed days could still count removed visits until the next day closed.

## v0.3.2 (2026-12-28)

### Fixed

- The project switcher shows as many projects as the window has room for. Before, it showed nine, and with hidden scroll bars nothing said that there were more. Arrows at the top and bottom of the list now show when more projects are out of view, and scroll the list when clicked.

## v0.3.1 (2026-12-27)

### Changed

- Funnels open on the first saved report, and Goals uses the full width for your list. Choose Create a goal to open the form.
- Retention opens on profiles when they have visits in the selected range, groups ranges of four weeks or more by week, and uses colour to show how often visitors return.
- New demo projects show clicks and scroll depth on a sample page, and replays show their duration and page count. Visits that a demo creates while it runs no longer get a recording.
- Realtime rankings keep recent demo visits and show no sources for projects that do not collect them.
- Journeys show busier paths with thicker lines. Hover over a page or focus it with the keyboard to highlight its connections. Open Journey links below the diagram to see the steps, paths and visitor counts in a table.
- Revenue without a source now appears under Direct if the project keeps sources. New demo visits without a source or medium appear under Direct instead of Other.
- The cards of the overview have clear edges and line up without holes, and phones show less empty space. Tabs wrap onto more lines when space is tight. The card **Location** opens on the cities where they are available, because the map shows the countries.
- Well-known sources such as Google, Reddit and GitHub have their own icon.
- The projects page uses the width of the window and shows the change next to the visitor count. It refreshes every minute while visible if you have access to 20 projects or fewer. The table shows your role even if you belong to one organization. The cards no longer show the creation date and your role; the table has both.
- The sign-in page says what Supermetry is.
- Demo traffic follows a weekly rhythm, has launches that fade over some days, and includes longer visits.

### Fixed

- Retention now shows a dash instead of 0% for periods that start after the selected date range.
- Visits to real projects could be split in two while someone watched a demo project on the same server.
- The MCP tools `get_event_breakdown` and `get_product_overview` now return `names_grouped: true` when rare names are counted under **Other** on days whose details were removed.
- The Realtime chart fills its card. Opening a demo fills gaps in the last 30 minutes of traffic, starting at midnight if the day just began. New live visitors get fresh IDs after a restart.
- Realtime now includes Direct visits in the Sources list.
- The world map shows in clear colours where visitors come from. Before, it was almost grey. The bars beside it now compare each country with the highest value in the list.
- The projects page wakes the demo project, so that it has live visitors there too. With more than 20 projects, reload the page to see the number.
- Selected tabs have a clearer edge in both themes. The left and right arrow keys follow the layout in right-to-left languages.

## v0.3.0 (2026-12-27)

### Added

- Projects can keep only their totals after the retention period: visitor IDs, single visits, events and recordings of older days are then deleted for good. New projects do so. Existing projects keep their details until an owner or admin changes `detail_retention`, and this deletion waits at least 7 days after that. Raw events and recordings still expire by their own limits, as before. See [What is kept after the retention period](docs/guide/retention.md).
- On days that have only totals, names that few visitors used, names that look like an email address or contain a long number, pages that look like an email address, pages with a long number that few visitors opened, and single orders are counted under `Other`. This includes the reports by source, medium, campaign and page. See [Names that are not kept](docs/guide/retention.md#names-that-are-not-kept).
- `supermetry detail-removal` shows what is deleted and why it waits, counts it without changing anything, pauses it, and takes marks back.
- Project settings have the choice between totals only and all visit details after the retention period. They say what is lost before you confirm, how far the deletion is, and plainly why nothing is deleted when it waits. The dashboard reads that from the new route `GET /api/private/sites/{site}/detail-removal`.
- Lists of names say when names are counted under `Other` on days without details, in the dashboard, the full report, the revenue page, and saved and shared dashboards. Saved and shared dashboards also say once from which day on a cohort is complete.
- A report about goals that has no numbers for a range because a goal was added, changed or deleted later says so, in all languages. The API has the new error codes `goal_changed` and `goals_changed`.
- Saving the storage for recordings writes an entry to the audit log of the instance: the kind and the place before and after, and whether the keys changed. It never has a key.
- The page **Replay storage** lists the storages for recordings that the server used before, and says for each whether deletions reach it. The owner of the first organization can confirm a storage, enter new keys, add one, or take one off the list. **Data health** says when deletions do not reach a storage, and the settings menu leads to the page while a storage is on the list.
- A storage in which no file was found, or that could not be counted, says why it does not leave the list by itself, and what to do: a part of it cannot be listed, it has files of something else, or the count failed or took too long.
- When files of Supermetry are missing in a storage used before, although Supermetry has not deleted them, the page says so and which folders are concerned. Deletions that find nothing there wait until the files are back, or until the owner says that they are really gone.
- The setup help shows how to find the first-account link on Windows, macOS and Linux.
- The install page says that localhost and automated browsers are not counted, and how to test locally.
- The new-project form shows the data retention and the revenue currency without opening the advanced options.
- App Monitoring settings show which Sentry items and attachments were left out although the request succeeded, why, and what to do about it.
- `Sentry.showReportDialog()` opens a crash report form in 17 languages. Reports appear in User feedback.
- After you upload a missing ProGuard or R8 mapping, **Resolve stack trace** shows the readable trace of an Android event that is already stored. Issues and counts stay the same.
- ProGuard mappings can be uploaded with sentry-cli 2.x, which older Android Gradle plugins use.

### Changed

- A report that needs visit details which are no longer kept says from which day it has them, without the look of an error and without a button to try again. A shared dashboard with such a range no longer says "Link unavailable".
- Shared dashboards: a section that could not be loaded can be tried again.
- After an update, a server with days that have only totals does not go back to a version that cannot read them.
- Behind a connection pooler such as PgBouncer no visit details are deleted, because the server cannot see whether an older version uses the database.
- The guides are corrected: all settings of the server, what to back up, how to test on localhost, and which outside services the server contacts.

### Fixed

- Reports no longer count imported and tracked events twice when the project and database time zones are far apart.
- After a data purge or the deletion of a person, a visitor with another visit on the same day could be missing from the totals of that day. This needed late events of the deleted visit, and a day whose raw events had partly expired.
- The feedback guide now gives the message limit in bytes (5,000).
- Short-link guidance explains why multiple servers can exceed a click limit.
- Search Console now honours backfill requests made during a sync.
- Profiles: the list and the page of a profile say from which day on their numbers are complete, when older raw data has expired. The API has the new field `data_available_from`.
- A report that needs the details of single visits says in plain words from which day they are available. Before, the text spoke of raw data. The dashboard has it in all languages.
- A report with a cohort as filter says from which day on the activity that decides about the cohort is complete, when some of it has expired. The API has the new field `cohort_available_from`, and a CSV file the header `X-Supermetry-Cohort-Available-From`.
- App performance: when the range starts before the visits that the linked website still has, the card of the web vitals says from which day they are available. The API has the new field `vitals_link.data_available_from`.
- Confirmation dialogs in which a name has to be typed: a long name stays inside the dialog in a narrow window.
- The daily tables of expired data are dropped again after a server was stopped while it dropped one. Before, PostgreSQL then refused to detach the others ("already pending detach"), and expired data stayed until somebody finished it by hand. A table that was detached by hand stays, and the log names it.
- Reports that show visitors and revenue together now warn when either count includes names grouped under Other.
- Visits with only custom events still count in daily totals and no longer appear under a blank entry or exit page.
- On Windows, the installer shows a PowerShell command for the setup link instead of a Unix command.
- Visits and custom events no longer go missing after an unexpected server shutdown.
- Web Vitals no longer change bounce rates and event counts after a restart when the daily limit of event names was reached.
- Empty visits no longer stay in reports after a profile is erased when only Web Vitals were left.
- Late reports no longer lower saved performance, metric and app totals after their raw data expired.
- Each project gets only the mapping UUIDs it asked for in a shared ProGuard upload, also when several uploads run at once.
- Logs from the Sentry SDK for Go are stored. Before, they were refused because this SDK writes the time as text.
- Merging or splitting issues also counts late events on days that had none before, after older events have expired.

## v0.2.4 (2026-12-27)

### Fixed

- Error-count alerts above zero now close when the window has no errors any more.
- Cumulative metrics from several instances of an app no longer inflate totals. Set `service.instance.id` on each instance.
- Percentiles of a histogram keep working after its bucket limits change.
- Metric rates are right on days with a clock change.
- Log search finds numbers and true or false in attributes, not only text.
- A new log search keeps the chosen time range.
- Cron monitors show the last check-in that the job sent, not the time of a missed run.
- Metric points refused by the series limit no longer use up the daily quota.
- A refused change of the email settings no longer deletes the saved SMTP password.
- The switch "Show session replay in the interface" works. It does not change recording.
- Backups use all connection settings of the database URL, for example a private certificate authority.
- The administration shows when an App Monitoring project got its last event.
- iOS: reading the state inside a callback no longer crashes, a new configuration keeps saved events, and sending goes on after opting in again.
- Android: events have the time at which they happened and are saved while an upload waits. A new configuration keeps saved events, and a flush during shutdown no longer ends the app.
- Laravel: a page no longer fails when the queue is not available.
- Shopify: a purchase with a very long referrer is counted. The guide says how long a repeated order is recognised.
- Six- and twelve-month reports cover the same dates in the dashboard and the API, also at month ends and in leap years.
- Another metric in App Monitoring shows a loading state, no longer the figures of the one before.
- Report emails say "no previous data to compare" when the previous count was zero, not +100%.
- Choosing a date preset clears the old custom selection in the calendar.
- Arrow keys move in the visible direction in Weekly rhythm in Arabic, and charts of short links and pixels show dates and bars in the same order.
- Charts of short links and pixels move to the new day at midnight in the project's time zone.
- Pixel charts say impressions, not clicks, and name the hour, day, week or month correctly.
- A property filter counts the same visits before and after a day closes: only those with the matching event.
- The Events breakdown and its CSV export work with a chosen cohort.
- Property counts and values on the Events page follow the filters of the page.
- Editing an existing goal works again, and a new goal shows its conversions from earlier visits at once.
- Journeys and Retention say that they cannot filter by cohort, instead of an error.
- A funnel step or goal changed from an event to a page no longer keeps a hidden property condition. Funnels broken this way can be repaired in the editor.
- Weekly and monthly charts show all notes of a week or month under one flag, for mouse and keyboard.
- App Monitoring: feedback follows its event when issues are split again, and merged or split issues show the right first and last release.
- Comparing two releases uses the chosen environment and platform for both, and shows the full number of new issues above 50.
- Crash-free rates agree in the totals, the daily chart and the platforms of an app.
- Transactions that arrive late are in the performance totals also after a restart of the server.
- Percentiles of transactions longer than about 55 minutes are right. Samples stored before keep the old estimate.
- Performance totals include every minute of a day with a half-hour clock change.
- Web Vitals measurements no longer change the bounce rate, duration or number of events of new visits. Days that are already closed keep their figures.
- The live view counts visitors for the full 30 minutes, also after a restart.
- Heatmaps with very many spots keep the busiest ones and say that quieter ones are left out.
- The Stripe guide lists `checkout.session.async_payment_succeeded`. Without this event in your Stripe webhook, payments that succeed later (for example by bank transfer) are not recorded: please add it, unless you record `payment_intent.succeeded`, which would count such payments twice. The subscription example now also links the first payment to the customer's profile.
- Renewals keep the first known source of a Stripe customer. A later purchase from another source no longer takes them over.
- Revenue shows amounts with the decimals of the currency, also in CSV for currencies with three decimals.
- Refunds that arrive in the wrong order stay in the 30-day total for the right time.
- Connecting Search Console again with a longer history imports the older days.
- A scheduled export that is paused, changed or deleted while it waits no longer runs.
- Comparisons with the previous year match calendar dates in charts, tables and CSV files. 29 February has no earlier value.
- New Marketing dashboards list real landing pages, the pages where visits began. In a saved dashboard, edit the widget and choose Entry.
- A chart widget offers only metrics that it can draw, and says so when a saved one has another metric.
- Breakdown widgets show the chosen number of rows and all chosen metrics.
- Weekly rhythm says that its visitor totals add up the hours, so a person can count more than once.
- iOS: events recorded right after opting in again are kept when the app configures the kit anew.
- iOS and Android: a profile that was reset stays reset after a new configuration.
- Comparing releases, opening one and going to its issues keep the chosen environment and platform.
- Revenue compared with last year matches calendar dates around 29 February.
- Page breakdowns in own dashboards show exit rates also without Pageviews.
- Retention in an own dashboard says that it cannot filter by cohort, instead of an error.
- Charts and breakdowns show revenue in the project's currency with its decimals.
- The CSV export of a saved dashboard contains the comparison shown on the screen.
- Performance reports contain late transactions that arrived shortly before an update.
- Late metric readings reach hourly and daily charts also after a restart or a failed attempt.
- Transaction totals of a busy project are no longer calculated again every minute.
- Reports for a cohort no longer count renewals of other customers. Payments without a visit are left out of cohort reports.
- A metric point that is refused no longer takes the place of a valid one in the same request.
- Stripe renewals no longer show up as live visitors after a restart.
- The daily chart of crash-free sessions works with an environment chosen for older kits too.
- A debug file that failed to upload can be sent again after a minute.
- Uploading a deleted debug file again brings it back, also when another project has the same file.
- After a restart, all waiting uploads go on, not only the first ones.
- The same ProGuard mapping works with several UUIDs, and the same source maps work for several releases.
- The message about full upload storage names steps that free space.
- An API request that rules out CSV gets JSON.
- Reading time and scroll depth count for the page that was read, not for the next one.
- A visit that starts with an event keeps its first page as entry page.
- Reading a page for more than half an hour no longer loses reading time and scroll depth.
- Campaigns with the medium paid-search count as Paid Search, also from less known sources.
- Only real Google addresses count as Google search.
- The help says that form tracking counts attempts to send a form.
- The guide explains what the GeoIP network database is for.

## v0.2.3 (2026-12-27)

### Changed

- Crash-free session and user alerts no longer count abnormal sessions as crashes. Existing alerts may fire less often.
- App Monitoring: merging into an issue with a very large number of events takes about half the time.
- Servers with many projects use less memory while idle, especially when projects share a time zone.

### Fixed

- The general script `/js/script.js` works again with `data-manual`, `data-consent` and `data-before-send`. Before, it recorded nothing with these options; the script with your project's ID in its address was not affected. Calls made while the script loads its full version are kept.
- Web Vitals and heatmaps are measured again with the script that has your project's ID in its address. Before, the browser did not run this part of the script, so both reports stayed empty.
- The script tag and JavaScript SDK now track downloads, outbound links and form submissions when you enable them individually.
- Supermetry now starts with a tracker at the site root, such as `/tracker.js`, and serves project scripts there.
- Installation examples now use your custom tracker and event paths for frameworks, server-side events and first-party proxies.
- New Docker installs with nginx or Caddy on the host now count visitors from different networks separately and use their own addresses for country lookup. Existing installs can follow the [reverse proxy guide](deploy/README.md#reverse-proxy).
- The Umami migration guide now sends events to the correct host when Supermetry runs on another domain.
- API and saved dashboards: revenue together with other metrics, for example visitors and pageviews, now comes with all visitors and pageviews. Before, it counted only the visitors who bought something, and no pageviews. The revenue was right, and queries for only one of the two were right too.
- Weekly and monthly charts now average revenue across purchases in each interval.
- All-time statistics and CSV filenames now cover the latest 366 days.
- Live reports now use the deepest scroll on each pageview, so hiding and reopening a tab no longer changes the average when the day closes.
- Timed funnels now work with event property filters.
- Revenue filters now apply to the breakdown, its CSV export and the customer list.
- The Projects page counts each website visitor once per local day, even before the day ends.
- Daily limits on distinct values now hold even when two projects are two calendar dates apart.
- Manual pageviews now keep clicks on the right page and load timings on the first page.
- Web Vitals now counts pages with no layout shifts when the browser supports CLS.
- Web Vitals now reports FCP and TTFB even when no other measurements are available.
- New heatmap clicks use the same device type as scroll depth, even in narrow windows.
- Heatmaps show an empty state or a retry button when no pages are available or the page list fails to load.
- Heatmap hotspots stay aligned with the page when the preview is wider than the dashboard.
- Short session recordings now show their duration and match duration filters even with a single upload.
- Recordings that continue past midnight now stay intact when the project exceeds its storage quota.
- Incremental exports now wait for a day’s data to be ready before moving past it.
- Scheduled exports now include older imports containing only custom events.
- ZIP exports now use the newest completed import for each day without live data, just like reports.
- ZIP exports now list imported custom events in `custom_events.csv` and keep them out of `pages.csv`.
- CSV exports now include saved dashboard filters.
- Time series CSV exports keep the selected interval and fill gaps with `limit=all`.
- Import previews now flag days with collected traffic even before the day ends.
- Matomo breakdowns now use pageviews when available, and the preview explains when action counts are used.
- You can review and undo completed imports even when the source returned no data.
- Stripe retries no longer restore payments covered by a data purge, profile erasure or project deletion.
- Stripe saves payments before confirming delivery, so a restart cannot lose an acknowledged payment. Revenue events older than 30 days are rejected to prevent double counting.
- MCP returns up to 366 days of daily data and flags query results that leave out rows.
- Search Console now honors backfill requests made during a sync.
- Saved KPI widgets now show selected metrics such as events and revenue and flag unsupported page metrics.
- Funnel widgets now explain when active filters do not apply.
- If cleanup stops after detaching an expired database partition, a later run can finish removing it.
- The Docker backup instructions stop if the backup fails, so an old archive cannot pass for a new one.
- Data health shows the average number of events accepted per second over the last minute. It returns to zero after a minute without traffic.
- Data health and `/metrics` now show queued events during retries and how late day closes are. Metrics also show how long the last successful event write and day close took.
- Project ZIP and settings bundle downloads resume after you confirm your identity.
- Settings imports show which projects were created or failed, along with any warnings.
- Changing one notification switch no longer undoes a previous change on a slow connection.
- Today’s reports use the new project time zone as soon as you save it.
- If copying an emailed invitation fails, you can select and copy the link manually.
- Deleting a project now asks you to confirm your identity when needed and retries after confirmation.
- Search, filters and sorting on Projects now include projects beyond the first 200.
- Clear filters on Projects clears both the search and organization while keeping the period and sort order.
- Projects now warns that deleting a demo project is permanent.
- The live visitor tooltip and screen reader description now use the correct singular and plural forms.
- API headers now show how many requests remain and when the full allowance returns.
- Crash-free session alerts now include session totals reported by server SDKs such as Node.js and Python.
- The live visitor count in the dashboard header now keeps the newer count when a live update and a summary arrive together.
- App Monitoring keeps regressions on the release where the issue reopened, even after later events or another resolution.
- Release charts show only sessions from the selected environment.
- Switching releases opens the selected release and keeps the period and filters. Choosing All releases returns to the list.
- Delayed counter and histogram readings no longer cause spikes in App Monitoring metrics.
- A fast device clock no longer makes one crashed session count as two sessions.
- JavaScript stack traces now use the exact bundle URL first when several debug images share a path.
- A numeric project URL name now opens the right dashboard, settings and installation snippet even when it matches another project’s ID.
- New projects keep the retention period you select while the instance settings load, as long as the instance allows it.
- If the connection drops as you start an update, the dashboard checks for the running update automatically.
- The System and System update pages now tell you when they cannot compare your build with the latest release.
- If the setup check fails, you can retry with the same link.
- Cron monitors honor steps such as `*/2` in day fields and skip incorrect due dates saved before the update.
- Cron monitor rules respect release filters and still send recovery notices when the release changes.
- The first metric alert after maintenance shows the current severity and threshold.
- Full-day maintenance windows now last the full 24 hours when clocks move forward.
- The Helm chart and upgrade example name the current version.
- React Native now retries offline events automatically on launch and keeps them saved until delivery or permanent rejection.
- The TypeScript kit preserves saved crashes during startup and retries failed background uploads during shutdown.
- Python and TypeScript now count sessions started after consent and ignore invalid numeric tags without losing reports.
- Python, TypeScript and Ruby now respect the time you give them to finish sending reports.

## v0.2.2 (2026-12-26)

### Changed

- On small apps, new errors usually appear in the issue list charts and the app overview within about a minute.
- Supermetry now compresses the dashboard and the tracking scripts itself, so they load faster also without a proxy that does it.
- The installer accepts `--version` with or without a leading v.
- App Monitoring now shows the issue and its stack trace while tags and other breakdowns load. You can retry the breakdowns separately.
- Data health now explains that refused attempts still count when a retried app report is saved later.
- Traffic drop alerts now check up to four weeks of traffic to avoid false alarms after an unusually busy day.
- Realtime: while the live connection is up, the page takes everything from it: also sources, entry pages, regions, cities, devices, browsers, operating systems, events and the details of the activity list. Before, it asked the server for them every 5 seconds. Without the live connection, or with an older server, it asks as before. The frames of `/api/private/realtime/stream` have new optional fields for this. When more than 20 events come within a second, the activity list can miss some of them for up to 30 seconds.

### Added

- You can now show goal names on individual shared dashboards. Names are hidden by default.

### Fixed

- App Monitoring no longer says that an uploaded source map or debug file is missing when the storage did not hand it out at that moment.
- After your computer wakes up, the Realtime page no longer keeps old numbers and lists when live updates arrive late or while it refreshes.
- Voice control finds the buttons for invitations, sessions, alert channels, GitHub stars, pixels, imports and some others by their visible labels in all languages.
- After a language change and reload, the dashboard follows a switch back to the previous language in another tab.
- The live visitor count in the header stays up to date after the computer wakes from sleep.
- Breakdowns: a name that is only a number, like the OS version 18 for past days or such a source in imported data, is no longer counted under another name.
- Export of a project: `devices.csv` has the right device names. Before, computers had no name, phones were called desktop and tablets mobile. The numbers were right. Export again if you use this file.
- Dashboards keep the date range tip for imported data and refresh visitor counts after the first event.
- Dashboard cards now say when a project is waiting for its first event.
- New dashboards show one link to the installation steps.
- The Replays page shows which server setting an administrator needs to enable.
- New dashboard share links open in a new tab and remind you to copy them while they are visible.
- Shared dashboards show device names and label missing sources “Direct or unknown”.
- App Monitoring and Retention now show dates in your language. Logs keep their exact timestamp format.
- Page names match the menu, and the project button says “Add project”.
- The sidebar shows your organization’s name when you belong to just one.
- App journeys no longer request website page suggestions.
- The Where card tells you when all visitor countries are unknown.
- The German dashboard now consistently calls analytics events “Ereignisse”.
- Open tabs follow the language of the account when it was changed in another tab or on another device, also when it goes back to an earlier one. Before, a tab could keep the wrong language until it was closed.
- App Monitoring: the chart on the page of an issue shows new events at once. Before, a new error was missing there for up to 10 minutes, until the daily totals were made.
- Creating the first account of a server also signs the person in, with the same rules as the sign-in page. The answer of the API has the new field `authenticated`. When it is `false`, the account exists and the person signs in as before.
- Inviting a member: the API returns the invitation’s `id` and an `email` field that says if the email was `sent`, is `not_configured` on this server, or `failed`. When the email failed, the answer now has the link of the invitation, so that it can be passed on another way. Before, it was only an error, although the invitation existed.
- The page for the first account leads into the dashboard when the person is signed in, and to the sign-in page otherwise.
- Invitations: the page says if the email was sent. If it was not, it shows the link with a button to copy it. The page refreshes the list even if the answer is lost and hides the link when its invitation is revoked, accepted or expired. "Resend" no longer ends with an error when the server has already revoked the older invitation.
- "Create app" creates a DSN and opens the setup page, where the DSN is in the snippets. Before, it showed an ingest key of the older kits. Such a key can be created in the App settings.
- The audit log of the instance administration shows who caused each entry, like that of an organization: the user with name and email address, a deleted user, the API key of the administration, or the system. Before, it had only the number of the user. The answer of the API has the new field `actor`.
- Weekly rhythm: the labels of the hours no longer overlap in a narrow widget of a saved dashboard. How many there are depends on the width of the widget, not of the window.
- Alerts: the peak and the threshold of an incident are written like the numbers in the description of a rule, with separators and in the language of the dashboard. A computed peak is rounded to what matters next to its threshold, for example 33.33.
- Shared dashboards: the days of the traffic chart are written like those of the dashboard, in the language of the page.
- The audit log of the instance administration says when a password reset was started on the command line of the server. Before, it said only "System".
- Shared dashboards: the traffic chart shows the whole range in order, by hour, day, week or month like the chart of the dashboard. Before, it showed only the 8 days with the most visitors. A share of 1 or 2 days now shows its numbers by hour; this also applies to links that exist already. The current, unfinished period is dashed. Tables that show only their first rows say how many there are.
- When the server stops while the database is away, it tries again to store what waits in memory with pauses of half a second at most. Before, the pauses could grow so long that a database that came back late in the stop no longer got the data.
- `supermetry recompute-rollups` finds the days with visits in one pass. Before, it could take very long on a server that has a project with many visits beside projects with many days without visits. The result is the same.
- Shared dashboards: after too many requests the page says so and loads what is missing by itself after the time that the server asks for. Before, it said "Link unavailable". A section that could not be loaded says so and no longer that there is no data.
- A snippet with `localhost` in its address says that it works only on this computer, and one with an address of the own network, such as 192.168.1.5 or a name without a dot, that it works only in that network. Both link to the steps for a public address. This is shown on the install page and in the settings when the domain of the website is another one.
- The setup page of an app without a DSN has the button "Create DSN", which makes the first one with one click. Before, the page only said that there was no DSN.
- The dashboard shows goals by their names. A click on a goal filters by this goal; before, it filtered by an event with the number of the goal as its name, and the dashboard was empty. Pages that cannot filter by a goal say so and do not offer saved segments with one, and a filter by a deleted goal says that the goal no longer exists.
- The chart of the dashboard shows the first day of a project as a dot. Before, a single measured day was not visible. The axis no longer has parts of a visitor.
- Events, Journeys and Retention of an app no longer speak of a website and its tracker while they are empty. The empty lists of issues, releases, compatibility and metrics link to the setup steps, or say who can set up the app.
- The path in the header names every page in the language of the dashboard. Before, some pages showed a part of their address, for example "obs".
- The menus of the settings mark the open page, and tabs with more than one row no longer lie over the text below them.
- One visitor, one pageview and one event are written in the singular. The card "Where" names no leading country when the location is not known.
- All German texts address the reader as "Sie".
- The invitations and the share links show the names of roles, permissions and themes. The numbers in the retention table are readable on dark cells, the empty Logs page shows its code words as code, and a member list of one links to the invitations.
- Update page: when another version than the target of the last update is installed, for example after going back to an older one, the page says so. Before, it still said "Update complete".
- Shared dashboards: when the traffic chart has only the current, unfinished period, its dots are drawn whole. Before, they had gaps.
- Forms of the settings: when the server or a proxy refuses a request because there were too many, the message says in the language of the dashboard how many minutes to wait, if it is a minute or more. Before, the time was missing, or only the number of the error was shown.
- The audit logs show what an entry is about, where that is known: in an organization the name of the project, member, link, API key or repository, and the project that a goal, link or alert belongs to; in the instance administration for example the versions of an update. Before, there was only a number.
- App projects: the page of an issue with very many events opens faster. The numbers are the same.

## v0.2.1 (2026-12-26)

### Before you update

- If you use session replay, read the first entries under **Fixed**. Some visitors were recorded although a setting or the page said no. The entries say when, and how to remove such recordings.
- If you go back to 0.2.0 later, these errors come back too. The section "Go back to the previous version" in `deploy/README.md` says what to do first.

### Added

- The System page of the administration shows how full each kind of stored names is, for example page addresses, sources, cities and browsers, and says what happens when one is full: new names of that kind are counted as "Other".
- The audit log says who changed which setting of session replay, with the old and the new value. This includes the settings that an import gives a new project, and the retention cap of an organization. A save that changes nothing has no entry.
- The audit log of an organization shows who caused each entry: the user with name and email address, the API key, or the system. It says so when a user is deleted or is not a member of the organization, and when an administrator of the server was signed in as the user. After a failed sign-in or a locked second factor it names an unknown person.

### Changed

- App projects have the same daily limit of different names as web projects: 10,000 for screens, for events, for regions, for cities and for operating systems, and 200 for versions of operating systems. Further names of the day are grouped under "Other", and **Data health** counts them. The count starts again each day, and what is stored already keeps its names.

### Fixed

- Session replay: with consent set to **Never record**, nothing is recorded any more. Before, this choice did not stop recording: if replay was on for the project, visitors were recorded. If you chose it, check the list of recordings. Existing recordings stay until their retention ends. To remove them sooner, update first, then set the replay retention of the project to 1 day, wait two days, check that the old recordings are gone from the list, and set it back. This deletes all older recordings of the project, also saved ones. Copies that you made of the storage are not deleted.
- Session replay: `supermetry.optIn()` lifts an opt-out and is no longer taken for consent. Before, in a project set to **Always require consent**, a visitor could be recorded after `supermetry.optIn()` although the page had not called `supermetry.consent(true)`. The same happened on pages with `data-replay="always"` in a project set to **Automatic**. If your pages call `optIn()` and one of the two applies, check the list of recordings. After an opt-out, such a page now has to call `supermetry.consent(true)` again. Pages that were opened before the update keep the old behaviour until they are loaded again, and browsers can keep the old script for up to an hour.
- Session replay: a page with `data-replay="never"` on the script tag is not recorded. Before, this undocumented value had the opposite effect in a project set to **Automatic**: the page was recorded without waiting for consent. If you wrote it on a page, check the list of recordings. Only `auto` and `always` allow recording now: with any other value, also an empty one, the page is not recorded, even after consent. Remove the attribute if the setting of the project is to apply.
- Pages with `data-consent="required"` start a session recording at the first `supermetry.consent(true)`, if the settings, the browser and the visitor allow one. Before, only a second call on the same page did.
- Session replay: saving the settings of a project keeps its own masking, sample rate, retention and quota while a rule of the instance or the organization limits them. Before, a save while the instance required masking switched the project's own masking off, and a higher sample rate, retention or quota was replaced by the limit. Recordings stayed masked as long as the rule was there, but not after it was removed. The old values cannot be restored: check the replay settings of your projects if you have removed such a rule or before you do. In the API, these four values stay as they are when a request leaves them out.
- When the masking, consent or trigger settings of session replay change, open pages record again with the new settings after about one to two minutes. Before, they did so only when the visitor loaded the next page. A page that was recorded with masking is recorded without it only after the next page load.
- Session replay: with a sample rate of 0, the settings and the list of recordings show that recording is off, and pages no longer load the recorder.
- Session replay: when the consent setting or the sample rate of a project switches recording off, the empty list of recordings says so. This list and the page context then link to **Replay settings** instead of offering to turn recording on.
- Session replay: the text about saved recordings says that they are deleted too when their retention ends.
- Session replay: when the server was killed while it stored a part of a recording, the replay now also shows the complete events of that part. Before, it left out the whole part. The log says when a recording is played of which something is missing.
- App Monitoring: feedback about an event is no longer stored when the data of the person behind the event was erased before the feedback arrived. This holds for events of the two days before the feedback. Before, such feedback could stay, and a later erasure did not find it. If you have erased the data of app users, check the feedback that arrived in the two days after it.
- Days on which the clock skips midnight begin at the right moment, for example in Chile, Cuba, Egypt, Lebanon and the Azores. On such a day and the day before, reports, the project overview, exports, alerts and the daily counts of apps could put an hour on the wrong day or leave it out, a visit that went on over midnight could count as two, and recordings could be kept a day less than set. Daily counts of apps that are already stored stay as they are. Exports of projects with the time zone names CET, EET, MET, WET or Canada/Central now use the same day as the other reports.
- When two servers with one database store errors of the same issues at the same time, also of merged ones, they take the issues in one order. Before, this could end in a deadlock: PostgreSQL ended one of the writes, and its errors were stored about a second later. Sessions, visits, profiles, heatmaps, metric series, span groups and the counters of links, pixels and quotas are written in one order now, too.
- Changing or merging several issues at the moment when new errors of the same issues are stored no longer ends with "Internal server error" and without the change. Both take the issues in the same order now. If they still meet in a deadlock, for example because an issue was merged at the same moment, the server makes the change again, which can take a second or two.
- An error that arrives at the moment when its issue is taken out of a merged issue counts once. Before, both issues could count it.
- When the server stops while the database is away, the log no longer says that the events of lost error details are stored. It says that they may be lost too.
- The traffic drop alert compares the last 24 hours with the same 24 hours a week earlier, as its description says. Before, it compared yesterday and the current day so far with two complete days, so it could fire although traffic was the same, most of all in the first hours of the day, and could notice late that visitors had stopped coming. Where the single visits of that time are no longer kept, or imported numbers fall into it, the alert compares yesterday with the same day a week earlier.
- The traffic drop alert no longer reports drops that could be chance, for example from 4 visitors to 1. Small sites get fewer alerts, and a site with only a few visitors a day may get none.
- The overview of all projects compares 7 and 30 days with the whole period before. For projects in time zones west of UTC, the first day of that period was missing, so the change was shown too high. Stored data was right.
- The pages of the instance administration no longer jump while they load, for example in German. Their tabs stay in one line, which scrolls sideways where there is not enough room.
- Cohorts: the name that screen readers and voice control get for "Use as filter" now contains this text, in every language.
- The server creates a daily table again when PostgreSQL ended the connection because it had been silent for too long. The start also goes on after such a timeout, if the tables of today and tomorrow exist; the hourly job creates the others. Before, both were so only after waiting for a lock.
- When a server loses its network during the database migrations of an update, other servers that wait for their start go on about 20 seconds after its last statement. Before, they could wait for hours. A migration that takes long is not ended.
- The server always stops within 75 seconds, also when the database or the storage for recordings gives no answer. The Compose files and the Helm chart give it 90, and now `supermetry.service` does too; an older installation keeps its limit until this file is updated. Before, a stop could take two and a half minutes, so that it was ended by force. For up to 50 seconds it tries again to store visits, events and all else that waits in memory. The erase of deleted projects and the uploads of recordings come last, because the next start goes on with them. The server log names what was left out.
- A new connection of the server to PostgreSQL that gets no answer is given up after 10 seconds. Before, it kept its place in the pool for two minutes. `connect_timeout` in the database URL sets another limit, and 0 means none.
- When the server stops, or the database does not answer, while the stack trace of an error is resolved, the error no longer names source maps or debug files as missing that may be there. Its page says that the server could not look for all of them and that the event stays as it is, and it does not count as **Unsymbolicated**. **Data health** counts it as an error without full details.
- When a connection to PostgreSQL falls silent, the counts of links, pixels, open counters, client reports and drop statistics are stored over a new one after about 30 seconds. Before, they could wait for many minutes, and a stop in that time lost them.
- While the server asks PostgreSQL whether visits or heatmap clicks were stored, because the answer was lost, Data health shows after a few seconds that they cannot be stored at the moment. Before, it showed no problem.
- When a stop of the server interrupts a scheduled job or the erase of a deleted project, the log says that nothing is lost and that the next start goes on with it. Before, it was an error, also of the stop.
- When PostgreSQL has stored visits or clicks for heatmaps, but its answer was lost, they are not stored a second time.
- When the storage for recordings cannot be reached, playing a recording says so and asks to try again in a few minutes. Before, it said that the recording was not found, or nothing helpful after a long wait. The API answers with status 503 and the code `replay_storage_unavailable`, also when the storage gives no data within 30 seconds. A recording that the storage does not have is still a 404. If its bucket does not exist, it counts as not reachable. The error in the player has a "Try again" button.
- When only the style sheets of a recording cannot be loaded, playing begins without them once nothing more of them has arrived for 5 seconds, or after one minute in all. The player then says that the page may look different and offers to try again, which loads only those that are missing. Before, it could take 30 seconds, and nothing said that they were missing.
- With `SUPERMETRY_HTTP_WRITE_TIMEOUT` below 40 seconds, a storage for recordings that gives no answer is reported with status 503 in time. Before, the connection just broke.
- Values in the address of a page that do not exist, for example `?granularity=junk`, are ignored. Before, the dashboard then had no chart, and the lists of replays and of the instance administration could fail.
- The settings of an organization show **Replay storage** when any of its projects has session replay on or still has recordings. Before, only the first project counted.
- Search fields accept the words true and false: in the lists of the administration, the overview of all projects, replays, profiles, events, issues and logs. Before, the word was lost, and the logs page could fail.
- The metric `supermetry_dimension_dictionary_fill_ratio` and the warnings in the log at 80% and 95% also count the names that the daily cleanup has marked, until it deletes them. They take up room until then, so for a day or two the level was shown too low.
- GitHub stars: the names and descriptions of the alerts are in your language. Before, they were always in English.
- Two installations that share a database, each with a schema of its own, run their scheduled jobs independently of each other. The same holds for the move of recordings to another storage. Before, while one ran a job, the other one left the same job out or waited for it. This works when both have this version.
- Moving recordings and release files to another storage: each file is read back from the new storage before the old copy is deleted. A folder or a waiting part of a recording that cannot be read no longer keeps the other files back, and the log names the files that were not moved; for recordings it names only the project and the day. If the new storage already has another content under the name of an old file, the old file stays, and the log and the settings page name it; before, it was deleted if the other one could be read. Of an uploaded chunk whose copy is damaged, the good version is taken.
- Moving recordings to another storage: a recording that goes on while it is moved is joined completely. Before, a part of it could stay in the old storage and was not shown.
- Moving recordings to another storage: if the old storage refuses deletions, the settings page now says so. Once every file was copied and read back, it offers **Stop using the old storage**; until then it says how many files are not copied yet, and which could not be moved. Before, the move went on without an end and the page did not say why. The dialog of **Stop using the old storage** says how many files are not in the new storage, and is refused if this number has changed since. An error of the new storage, or of the folder on the server for waiting parts of recordings, is no longer shown as one of the old storage.
- GitHub stars: the marker line of an annotation is clear on the bars of the chart, in light and in dark mode.
- GitHub stars: the times of the annotations are in the time zone of the repository, as in the chart. Before, they were in that of the browser.
- API keys: the field for the expiry date says that the key stops working at the start of that date in UTC.
- Exports, imports and the calendar of the reports take today from the time zone of the project, and the Search Console report takes it from Pacific time, in which Google counts. Before, they used the UTC date, so for part of the day the suggested dates were a day off, and east of UTC an import up to today was refused as being in the future.
- GitHub stars: a marker in the last hour of a day of 25 hours is shown in the chart.
- Scheduled exports: the next run and the past runs have a time, in the time zone of the project. Exports of all projects show them in UTC, in which the server plans every run. Before, there was only the date in UTC.
- Pages of projects name the time zone of their dates when the browser has another one: apps, their releases, issues and keys, integrations, share links, imports and customers. The end of keys and share links and the last sync have a time too.
- The audit log of an organization shows the time of each entry and says that it is in UTC. Before, it had only the date.
- GitHub stars: when the clocks are set back, a marker in the repeated hour is on the bar that counts its stars, also in Europe and New Zealand. Before, it was one bar too far left. The hour that is skipped in spring has no bar any more.
- Search text that looks like JSON, for example `[1]` or `{}`, stays in the address of the page. Before, it was lost.
- API keys: the details show when a key ends, was made and was last used with the time, and say that it is UTC. Before, they had only the date. The list also gives the time of the last use.
- Charts of GitHub stars, App Monitoring, web vitals and pixels: the grid lines are as quiet in dark mode as in the other charts.
- GitHub stars: star events, GitHub Trending, the last webhook, the last sync and the last update are in the time zone of the repository, as in the chart and on the pages of projects. The pages name the zone when the browser has another one.
- App Monitoring: the pages of an event, a transaction and a trace, the feedback, the logs and the metrics name the time zone of the project when the browser has another one. The feedback named it in every row.
- Dashboards, silences, monitors, the notification history and open profile deletions also name the time zone of the project when the browser has another one.
- Share links: on a narrow phone long words in the list of sections, for example in German, no longer stick out of the card.
- Metrics: a chosen metric is charted at once. Before, the aggregation became empty and the page showed an error until one was chosen.
- Saved dashboards: on a narrow phone the page is no longer wider than the window in languages with long words, for example German. The button to edit the dashboard is an icon there.
- Alerts: the severity and the subject of an incident, the description of a rule, the type of a channel and silenced deliveries are in the language of the dashboard. Before, some of their words were always in English.
- Receiving events needs fewer database queries for names that are grouped under "Other".
- Alerts: the description of a rule writes large numbers with separators, and "1 event" instead of "1 events". A long release name no longer makes the list of incidents wider than the window, and a silenced delivery says so once instead of three times. GitHub star alerts and issue webhooks write the type of a channel like the other pages, for example PagerDuty.
- Saved dashboards: the button to edit the dashboard is wide enough for a finger on a phone.
- Weekly rhythm: the weekdays, hours and dates, and the first day of the week, follow the language of the dashboard. Before, they followed that of the browser.
- Shared dashboards: the range, the column names, the weekdays, hours and countries are in the language of the page, and the page names the time zone of the project when the browser has another one. The answer of the API for a shared dashboard has the new fields `timezone` and `date`.
- App Monitoring: the page of a crash whose dump could not be read no longer says that source maps are missing.
- Weekly rhythm: the labels of the hours and the totals below the grid stand at their own hour. Before, they stood one hour too early. The values of the cells, their tooltips and the busiest hour were right.

## v0.2.0 (2026-12-25)

### Before you update

- Do not update while a database backup or another long query or transaction runs. A step that changes a table waits at most 15 seconds for the others that use it. Then the new version stops and names the step. Steps before it may already be done, so do not start the previous version again: start the new one again when the backup has finished.
- Make a backup first. To go back to 0.1.39 or older, restore it into a new, empty database, never over the updated one: the older versions can delete data there and then stop with an error. The steps are in [deploy/README.md](deploy/README.md#go-back-to-the-previous-version).
- Session replay: recordings that are running during the update end once. They start again when the visitor loads the next page. For browsers that still keep the previous tracking script, this can take up to an hour.

### Added

- When the server refuses events because their host is not in the allowed domains, the Installation page and the page after creating a project name that host for 24 hours after the last refused event, with a button to allow it. Anybody can send such names, so allow only those of your own site.
- Data health also counts, for app projects, requests that were too large or came while the server was busy, errors that were stored without all their details because the server was busy or failed at it, crash dumps that could not be read, crashes stored without the event that came with the dump, and requests with spans over the project's limit. User feedback and Sentry logs that cannot be read count as invalid, and what the server accepted but could not store counts as **App data not stored**. Before, these left no trace in the dashboard.
- The notification history shows channels that did not get issue webhooks: one row for each channel, with the number of events, the last time and the cause. API clients get these rows with `include=issue_webhooks`; each row then says in `source` what it is.
- PagerDuty channels have a service region, the United States or the European Union. Existing channels stay with the United States; edit a channel to change it.
- `SUPERMETRY_DATABASE_MAX_CONNS` sets the number of PostgreSQL connections for receiving data, signing in and reports, from 2 to 200; reports use at most half of them. The default is higher now, so that reports keep as many as before: two for each CPU, at least 8 and at most 32 (with more than 32 CPUs, one for each). Before, it was one for each CPU, but at least 4. Scheduled jobs still have their own pool; with the setting it has at most the same size, so Supermetry can open up to twice the number. If PostgreSQL or the database role allows only a few connections, such as 20 or 25, the server takes fewer on its own, but not fewer than before, and writes a line in the log. Commands such as `supermetry backup` keep the number from before. `pool_max_conns` in `SUPERMETRY_DATABASE_URL` still works, and an explicit number always wins.
- The dashboard shows errors of the server in your language, for example when a name is already in use, a limit is reached or an item was deleted. Before, most of them were in English. An error that the dashboard does not know yet is still shown in English.
- Errors of the API have a stable `code`, for example `cohort_name_taken`, and where useful `params`, for example `{"count":"50"}`. The English `detail` stays as it was, except for one: changing the saved view of another person now says "only the owner or an admin can change this view", where it spoke of comments. `docs/api-errors.md` lists the codes.
- App Monitoring: the setup page has snippets for React, PHP, Java, .NET and Ruby.
- Single sign-on with an OpenID Connect provider. People accept an invitation or sign in with their account at Keycloak, Dex or another provider, and connect an existing Supermetry account in **Account → Security**. It is off until you configure it. `SUPERMETRY_PASSWORD_SIGNIN=false` makes the provider the only way to sign in. The guide [Single sign-on](docs/guide/single-sign-on.md) covers the setup, each provider and the way back when the provider fails. Tested with Keycloak and Dex.
- `supermetry user reset-password --print` prints the reset link even when a mail server is configured. The audit log now records reset links made on the command line and finished password resets, without the link.
- Goals and funnels can be deleted. The question before it says what happens: the visits and events stay, and alerts for a goal are deleted with it.

### Changed

- A range that ends today is compared up to the same time of day, for the figures at the top of the dashboard and the sentence with them. At 07:03, today is compared with yesterday until 07:00, and the last 7 days with the 7 days before until 07:00 on the last of them. Before, the day that was still running was compared with a whole one, so it nearly always looked like a drop. The chart still shows the whole line. When the raw data of that day has expired, or it was imported, a longer range is compared with whole days as before, and for today alone the dashboard says that the comparison follows when the day is over.
- API: `compare_until: "now"` in `POST /api/public/v1/query`, together with `compare`, asks for such a comparison. The answer has the moment in `comparison.until`.
- The bot filter needs far less of the processor. It finds the same bots under the same names.
- Goals and Funnels have a period in the page header, and keep it when you go to another page.
- Goals and Funnels are no longer in the project settings, where they were empty tabs. Open them in the sidebar of the project.
- Events, sessions, replays, profiles, cohorts and power users show times in the time zone of the project and say which one it is. Before, they used the zone of the browser.
- Shared links, the expiry of short links, and the last import and last event of integrations use the time zone of the project too.
- Editing a short link changes its expiry only when you change it. If the clocks skip the time you choose, the form says so.
- Goals and Funnels drop filters from their address. They never applied them.
- The import page tells people who may not import that only owners and admins can.
- Filters read as a sentence, for example "Country is not Germany". Countries are chosen by name from a list.
- Suggestions for the region and city filters come with their country, so that you no longer choose it yourself. API clients get it as `country`.
- Revenue no longer compares today with a whole day.
- On the dashboard, active filters have a row of their own below the page header. When the header is narrow, **Segments** and **Add filter** are icons and the date is shorter, so that all controls stay visible.
- Settings, Email reports shows the address that reports go to, when they are sent and in which time zone, and says so when the server cannot send email yet. People who may manage members also see who else gets a report. API clients get `email` with each subscription and `mail_enabled` with the list.
- Importing from Google Analytics names the settings that the server needs. When a check of the services or of the connected accounts fails, you can try it again.
- Events without a name read **Time on page** in the list of events, where the name was empty, and **Pageview** or **Time on page** in the event list of a profile, where it was a number.
- Landing page, language and app link, and in App Monitoring the assignee, priority and snooze of an issue, are saved when an option is chosen, no longer while you move through the options with the keyboard.
- The quota of session replay is entered in GiB instead of bytes.
- Changing the retention, the quota or the sample rate of session replay no longer ends the recordings that are running. A lower sample rate ends only those that it no longer selects, and a rate of 0 ends all. Changes of masking, consent and triggers still end them until the next page load.
- Viewers no longer see **Edit** on goals or **Save** on funnels, which the server refused. They can still try out a funnel.
- An alert or a rule that still has a deleted channel says so when you edit it, and saving removes the channel. Before, the channel was not shown and saving failed.
- The deletion of a profile waits while the storage of its recordings is away, and tries again at least once an hour. **Data health** lists the profile deletions of each project that are not finished, for owners and admins, with **Retry** for a failed one. In the API the list is `GET /api/private/sites/{site}/erasures`. A retry is recorded in the audit log.
- Existing audit log entries about failed profile deletions keep the error without the names of files: the update replaces them with `[file]`.
- One part of a session recording may be at most 16 MB when it is unpacked. A larger one is refused with status `413`.
- App Monitoring: details of an error whose event could not be stored are deleted after two days.
- The dashboard starts faster: the first visit loads 171 kB of compressed JavaScript before anything shows, instead of 253 kB. On a slow line (1.6 Mbit/s) the sign-in page is ready a little earlier; pages of the dashboard take about as long as before. A dashboard page downloads about as much as before in total. The sizes assume that your reverse proxy compresses, as in the examples of the deployment guide.
- New referrers are stored without their query string, like page paths.
- Session replay masks more: hidden fields, passwords and one-time codes are always masked. **Mask page content** now also covers the values of buttons, options and checkboxes, and texts in attributes such as titles and placeholders. Page addresses are recorded without their query string. Recordings made before the update are not changed: to remove them, set the replay retention to 1 day and wait two days.
- With profiles off, Realtime no longer shows where visitors came from, because the project does not keep it. The reports then say "Direct or unknown" instead of "Direct".
- A data purge also covers matching visits that begin up to five minutes after the request.
- App Monitoring: reports now have a time limit and a limit on how many run at once, as website analytics already has. `SUPERMETRY_QUERY_TIMEOUT` (default 10 seconds) applies to both. One user or API key gets at most half of the places. A report over the limit is answered with 503 and the problem type `query-timeout`, the MCP tools return the same text as an error, and the dashboard suggests a shorter period or a filter. Before, such a report ran until it was done, and a log search had 5 seconds for each day it searched; now the whole search has 10 seconds.
- Website reports and App Monitoring reports together use at most half of the database connections, so that the other half stays free for receiving events, signing in and background work. ZIP exports of a project and short lists, such as goals and saved segments, do not count and use that half too. Before, website reports could use up to 16, on a small server all of them. The event explorer, Web Vitals, funnels, imported data, heatmaps, revenue reports, profiles, the list of recordings, the comparison of an import and the numbers in the overview of all projects count too. A report that waits longer than 30 seconds in total is answered with 503 and the problem type `query-timeout`, also on shared dashboards. A report stops when nobody waits for it any more. The dashboard explains it in your language and does not ask again on its own. Alerts and scheduled email reports go first.
- Heatmaps follow `SUPERMETRY_QUERY_TIMEOUT` instead of a fixed 10 seconds. It now also applies to revenue reports, profiles, the list of recordings, the comparison of an import and the overview of all projects, which had no time limit. They answer with 503 when they reach it.
- The page of an issue has the period and the filters too. Before, they could only be changed on the list of issues.
- Leaving an App Monitoring page or changing its filters stops the queries that are still running.
- Updates of a Docker install in `/opt/supermetry` from the dashboard:
  - They work for installs made by this version's installer. It writes the image by the digest in the signed release manifest, and stops before any change if it cannot check the signature. The manifest may come from a mirror, `SUPERMETRY_RELEASE_URL`, and the installer keeps the proxy settings (`https_proxy`, `http_proxy`, `no_proxy`) when it continues with `sudo`.
  - Installed with 0.1.39 or older: run the installer once, `curl -fsSL https://github.com/velixio/supermetry/releases/latest/download/install.sh | sudo sh -s -- --mode docker`. Settings and data stay.
  - When an update fails, the update page names the reason and, where it helps, the installer command. The [deployment guide](deploy/README.md#docker-when-an-update-stops-after-changing-the-database) has the steps for a restore.
  - The updater waits up to 30 minutes for a new version that is still starting, for example while it converts the database. After 60 seconds without a new step, the update page says what can take long.
  - Before anything stops, the updater checks that it can read the database, that the `supermetry` service has only one container (those left by `docker compose run` do not count), and that no other Compose file, such as `docker-compose.override.yml`, is in use, also not through `COMPOSE_FILE` in `.env`. Otherwise it changes nothing.
  - A change to `docker-compose.yml` during an update stays in the file.
  - When the new version does not start and has not changed the database, the updater starts the previous version again.
  - When the disk is full after the stop and nothing has changed yet, the updater starts the previous version again, and the update ends as failed.
  - An update that was interrupted before it stopped anything, for example by a restart of the server, ends as failed and changes nothing. Before, it went on by itself when the update helper started again. This also applies to a binary install.
  - When the server restarts after the update has stopped Supermetry, the helper starts it again: the previous version, or the new one if it was already in place. If another version was installed meanwhile, the helper changes nothing. Before, Supermetry could stay stopped.
  - When Docker or the database does not answer after the stop, the helper tries for up to 30 minutes, counted anew when the helper restarts, to start the previous version again, and then asks for a manual recovery. Its log says what it waits for: `journalctl -u supermetry-updater`. It leaves alone what you install or start meanwhile.
  - The update helper gets these changes when you run the installer again.
- ZIP exports of a project have their own limit per server: one at a time, or two with 16 or more database connections, downloads and scheduled exports together. An organization can have one download at a time, running or waiting; another one is answered with `429` at once. A download waits up to 30 seconds for its turn; then the server answers `503`, and the dashboard shows the reason. Scheduled exports wait until it is their turn. An export stops when its client takes no data for 2 minutes, or the storage of a scheduled export for 15 minutes. A download may take up to 1 hour after its turn has come; a shorter period makes a smaller file.
- A scheduled export that is cancelled, by a stop of the server or because the storage accepts no data, tells the storage to remove the parts it has already uploaded. If the storage does not do it, the server log says so.
- `supermetry restore` replaces the data in one step at the end. Before, it deleted the current data first, and a restore that failed later left a database that was empty or incomplete.
  - If it fails, is interrupted or loses the connection, the database stays as it was, and the last line says so. Until the end, the old and the new data need disk space at the same time.
  - **Restoring over existing data now often needs one more step.** PostgreSQL must keep a lock for every table, index and constraint until the end, and its default setting is not enough for that, even for a new install, where it worked before. Restore then stops before it changes anything and names two ways: restore into a new, empty database, which works with the default setting, or raise `max_locks_per_transaction`. The [deployment guide](deploy/README.md#when-postgresql-cannot-keep-enough-locks) has the steps.
  - A large backup goes into an empty database in steps if PostgreSQL cannot keep enough locks. If that stops before the end, delete the new database and start again; Supermetry does not start with it. A database that has tables, views or sequences of anything else does not count as empty.
  - It replaces only Supermetry's own tables. Other tables, views and schemas in the same database stay, and restore no longer brings them back from the backup: it names them, and `pg_restore` can restore them. If a view or table of yours uses Supermetry's tables, restore names it and changes nothing.
  - It refuses to replace a database that a newer version of Supermetry has used, one whose list of migrations belongs to another program, and one that a running Supermetry still uses. It names the servers that are connected.
  - Rights of other roles are those of the backup. Restore names the ones that are lost, that are there again or that it could not give.
- Settings, Exports shows a scheduled export as overdue when it was due more than an hour ago and is not finished.
- Updates of a binary install from the dashboard:
  - A new version that is still starting, for example while it converts the database, has up to 30 minutes. Before, it went back after 30 seconds, in the middle of the conversion.
  - When the server restarts after the new version was put in place, the updater finishes the update or goes back. If another version was installed meanwhile, it changes nothing.
  - When the new version does not start, the updater starts the previous version again if the database was not changed, now also when systemd reports the failed start. Before, Supermetry stayed stopped in that case.
  - Before the updater goes back, it checks that nobody has installed another version. If systemd does not answer then, it asks for up to 30 seconds.
  - The updater stops the new version before it reads the state of the database. So the previous version never starts on a database that the new version has just converted.
  - When the database does not answer after a failed start, the updater tries for up to 30 minutes before it asks for a manual recovery. Before, one failed attempt was enough.
  - The updater looks at the program that runs, not only at the installed version. When you start the previous version again during an update, it keeps running, and such an update no longer ends as complete.
  - The [deployment guide](deploy/README.md#binary-install-when-an-update-stops-after-changing-the-database) has the steps for a manual recovery.
  - A binary install, too, gets these changes of the update helper when you run the installer again. For the update from 0.1.39, run the installer: the old helper still waits only 30 seconds.
- Updates from the dashboard, Docker and binary install: before the updater goes back to the previous version, it compares the whole list of applied database migrations, not only the highest number. The update helper gets this when you run the installer again.
- App releases named like `my-app@1.10.0`, as Sentry SDKs recommend, are ordered by version within the same package, as plain versions already are. Before, the one first seen last counted as the newest, so a late patch of an older line, `my-app@1.2.9` after `my-app@2.0.0`, reopened issues that were resolved in 2.0.0. A version can have four numbers now, `1.2.3.4`, as is usual for .NET. This also applies to "next release", the list of releases and alert rules on the latest release. Two builds of the same version and releases of different packages still go by the time. So do builds with a commit after the version, such as `1.2.3-3f2a9c1`, now also without a package name; before, those were compared by their characters. Only `alpha`, `beta`, `canary`, `dev`, `next`, `pre`, `preview`, `rc` and `snapshot` mark a pre-release, which comes before its release.
- An issue resolved in the next release reopens for every release that is new since then, unless its version is lower, also if the older events are already deleted or the clock of the sender is behind. In a project with other release names, such as `nightly`, an old build with a higher version no longer reopens it.
- Events for an issue that was resolved in a release are stored faster in large projects if the releases are versions: Supermetry no longer looks up when each release was first seen. For other names it does so at most once a minute for each issue and old release, not with every batch.
- Installer, Docker install with `--image build`: the installer of a release compares the downloaded source with that release and stops before any change if it differs. For another version, for unreleased code and in a build of your own it says that the source was not checked. The source of the last build stays until the new one is complete.
- Update logs and installer errors show download addresses in a short form.
- After an older backup was restored, an update from the dashboard could be refused, and the page showed the result of an earlier update with the same number. The update now gets a number that the updater does not know.
- Without email, the admin pages show a one-time password link only while it works; then they say that it was used or has expired. The "Add user" dialog no longer closes on Escape or a click beside it while it shows the link.
- A new invitation replaces an open one to the same address in the same organization, once its email was sent. The audit log has an entry for the replaced one.
- Reports open only the raw data partitions of the retention settings that hold data, instead of those of all five settings. A database connection that runs reports needs less memory, and PostgreSQL plans the queries faster. The numbers stay the same, also after a change of the retention.
- Alert messages and issue notices that Supermetry writes have no link previews in Slack, Discord and Telegram any more. Message templates of your own keep them.
- Settings, Message templates shows the text that alerts send without a template, and Send test sends that text. Before, both showed a general text that no alert rule sent. The test for webhook channels keeps its fields and has the new field `"test": true`; a message template in it is filled with the same example as the preview.
- App Monitoring: tags with the name of a secret, such as `api_token`, `private_key` or `session_id`, are stored with `[token]` instead of their value; `true` and `false` stay. This holds for Sentry SDKs, the app endpoint and `diagnostic_report` events. In tags of the app endpoint and of `diagnostic_report` events, emails, IP addresses, tokens and numbers of six or more digits are now replaced too, as in those of Sentry SDKs. A code such as `0x80070005` in the tag `error_code` stays readable, now also from Sentry SDKs: rules, alert filters and saved searches that compare this tag with `[num]` must name the code now. Logs, breadcrumbs, contexts and metrics now also leave out names such as `private_key`, `signing_key`, `access_key`, `passphrase`, `pwd`, `pass`, `otp` and `x-api-key`. Only new events change. Alert filters and issue searches, also those with "is not", no longer see the value of such a tag. Grouping and ownership rules on other tags work as before.
- API requests that name an object only by its number, such as `/goals/12`: when a key or a member lacks the right for the request, the answer is 403 for every number. A key or a member without any project gets 404 for every number. When the object belongs to a project out of reach, the `code` is now that of the object, such as `goal_not_found`, instead of `project_not_found`.
- App Monitoring: an issue shows its number, for example #123. Merging issues asks for these numbers and takes them with or without the #.
- App Monitoring: the setup page shows tracing after the setup of the SDK.
- App Monitoring: deleting a cron monitor asks first, names its environment and says what is deleted with it.
- App Monitoring: deleting a saved view or a comment asks first. The menu of saved views applies a view only when you choose it, no longer while you move through it with the keyboard.
- Message templates can contain text, variables, `or` for a default such as `{{or .release "unknown"}}`, `and`, and `if`, `else` and `end` with simple conditions; the guide [Notifications](docs/guide/notifications.md) has the list. Other template functions cannot be saved any more. A saved template that uses them, or that gives no text for an alert, sends the standard text with a note.
- When you sign in again in one browser tab, your other tabs stay where they are and keep what you have typed, if they are still open on a page. Before, they went to the start page. They still leave the page when somebody else signs in, or when you sign out.
- Signing in with a password, a sign-up or a reset link ends the session this browser had before.

### Fixed

- The retention page of app projects speaks of installs, no longer of anonymous visitors.
- The weekly and monthly report emails say "Direct / none" for visits without a source, or "Direct or unknown" when the project does not keep where visits came from, as the dashboard does. Before, the name was empty.
- When there were too many attempts, for example to sign in or to reset a password, the message says in how many minutes you can try again.
- App settings, **Erase a user's data** counts the user id in bytes, as the server does, and says in your language when it is too long. Before, a long id in another alphabet got an error of the server, and a pasted id was cut off at 512 characters without a word.
- Forms with a date and time (silences, short links, chart annotations of GitHub stars, exemptions and the audit filter) no longer take a time that the clocks skip. Of a time that comes twice they take the first and say so.
- Importing the settings of an organization no longer keeps a notification channel that is deleted during the import. The report names the alert.
- The live counter in the header is translated.
- Issue webhooks of an app project can be saved again after one of their notification channels was deleted. When that happens while the form is open, it says so, and they are saved without the channel.
- Tabs that only choose what a table or chart shows, on Users of an app project, Web Vitals and Heatmaps, no longer point screen readers to a panel that does not exist.
- A long filter no longer makes a page scroll sideways. On a phone or tablet its text takes up to six lines; on a wide screen it is cut off, and a tooltip shows all of it.
- The controls in the page header no longer jump sideways while a page loads or the number of live visitors arrives.
- The dashboard no longer asks for its chart twice when Hour, Week or Month was chosen for it, and no longer asks for the standard chart when a saved dashboard is open.
- After signing in as another user, the administrator's other open tabs leave their pages, as they already did when the session ended.
- App Monitoring no longer takes versions for addresses. `my-app@1.0.0` stays readable in messages, source lines, logs and attachments, where it became `[email]`, and so does a version of four numbers in a version field (`java.version`) or after the name of a runtime (`OpenJDK 21.0.5.1`), where it became `[ip]`. Other text that looks like an email or IP address is still replaced. Existing issues keep their events.
- App Monitoring: native crashes that Electron uploads itself, with the Sentry SDK's `electronMinidumpIntegration`, keep their release, environment, user and tags, and those of the main process also their breadcrumbs. The SDK sends them in form fields that were ignored. For a crash of another process, such as a renderer, it sends only the values from the start of the app. If the event of a crash is damaged or larger than 1 MiB, the crash is stored without it, as long as the form has at most 100 fields; a form with more is refused.
- After a profile is deleted, the server looks for the files of its recordings again for 7 days, because another server can upload a part later that it still had on its own disk. For this, the names of the files are kept for up to 14 days, or longer if a file cannot be deleted.
- Deleting a profile now also covers the error reports in the linked app project when several websites are linked to it: each new report has the number of the website that passed it on. Before, such reports were kept and only counted.
- `supermetry recompute-rollups` now also rebuilds the active installs of app projects that send product events but no errors, and of days before the first error. Stored daily counts of active installs that are seven or more days old can still rise, but are never lowered, because part of their raw data may have expired; before, the command could lower or delete them.
- App Monitoring no longer lowers or deletes stored daily counts of active installs that are seven or more days old when raw data has expired. The job that counts late reports did this if it reached back further than the raw data. Late reports still raise the count of older days; it is never lowered. A data purge now corrects the active installs of its days, however old they are.
- Before a share link or a session is revoked, and before an alert, a notification channel, a chart annotation or a saved notification template is deleted, the dashboard asks and names it. When the server refuses, for example because an alert still uses the channel, the question shows the reason.
- A notification channel that star alerts of a GitHub repository or issue webhooks of an app project still use can no longer be deleted. Before, they lost it without a word.
- Shared dashboards: the list shows when each link was created and marks revoked links. The address of a new link goes away when you revoke that link.
- Alerts for a goal show the name of the goal in the list.
- A new web project also accepts events from the `www.` form of its domain, or from the bare domain when you enter the `www.` form. The form shows the list before the project is created, and you can take the added host out. The API creates a project with exactly the hosts it gets, as before.
- The step that shows the tracking script after creating a project has an address of its own, so a reload or the browser's Back button returns to it.
- The step that shows the tracking script lists the common causes when no event arrives. New in the list: a page on localhost, and browsers that send Do Not Track or Global Privacy Control.
- Install recipes for Node.js and Go take the address of the visitor from the connection, and the one for Express trusts only proxies on the same host or a private network. The notes say what to change behind a proxy.
- App Monitoring: errors, crashes and session totals the server has accepted are no longer lost when the database is locked, out of connections or away for a while. They wait in memory, up to 4,096, and are written when the database is back. Their details, logs, spans, metrics, feedback, sessions and cron check-ins wait too, each with its own limit: see the entries below. When there is no room left for events, the server answers 503 with `Retry-After` and takes nothing of the request, also on `/api/public/v1/app-events`, for OTLP traces and logs that carry errors, and for diagnostic reports of a linked website; before, these got a success answer and the events were lost. Not every client sends a refused request again. One event the database refuses no longer takes up to 499 others with it. When it refuses many events of one project at once, the good ones among them are stored a little later. Only when more than 1,024 events of that project wait, when they wait longer than 5 minutes, or when the server stops first, can some of them be lost; they are counted, and other projects are not affected. As long as the database may be refusing everything, the first two do not apply: the events wait, and when there is no room left, the server answers 503. Then up to 1,024 more events have room, from projects that few events wait for. An unanswered commit neither loses nor doubles events. Events that are lost all the same, refused by the database or not stored when the server stops, are counted in the log, and in Data health if the database can be reached.
- The server stops faster when the database is away: its writers finish at the same time, not one after another. The Compose files, the Helm chart and the Render and Railway templates now give it 90 seconds to bring queued events to the database, where Docker killed it after 10. An update from the dashboard does not add this to an existing Docker installation. If you used the installer, run it again. Do not add the line by hand, because the installer then takes the file for your own and stops at the next upgrade. With Helm, `--reuse-values` keeps the old 30 seconds: add `--set terminationGracePeriodSeconds=90` once. If you wrote your own Compose file, add `stop_grace_period: 90s` to the `supermetry` service.
- The weekly digest of App Monitoring is tried again for 24 hours, with growing pauses, when it cannot be sent, and goes out late when the server was down on Monday at 9:00. Before, it was left out for that week unless it worked by 9:59. If you switch it on within these 24 hours, you get the one for the week before within an hour.
- Recording files that have no entry in the list of recordings, for example because the server stopped at the wrong moment, are now deleted seven days after the retention period of the project, on local disks and in S3 storage. Before, they stayed for ever and were missing in the storage limit of the project.
- Moving recordings to another storage starts a few minutes after the restart of the server that the new storage needs, and takes along the parts that still wait for their upload. It also takes along the uploaded source maps and debug files, which stayed in the old storage before. A file that cannot be stored no longer stops the move. A recording that goes on during the restart is put together again in the new storage. Before, the move started before the restart, and later parts of a recording could stay in the old storage. You can choose another storage or go back until the restart; during the move, a further move is refused. During the move, recordings, source maps and debug files that are not moved yet are read from the old storage. The dashboard now says that a restart is needed. If the old storage is still needed, the replay storage page names it and has the action "Stop using the old storage". Changing the storage asks you to confirm your account, as other important settings do.
- When a CSV export of a report reaches the limit of 100,000 rows, the dashboard says that rows may be missing. So does the JSON download when a report has more than 200,000 rows. API clients find the limit in the header `X-Supermetry-Row-Limit`. Before, such a file looked complete.
- A database outage of a few seconds no longer stops the server. Before, one failed attempt to store the counts of dropped events ended the whole server. Docker and systemd started it again, but events that were still waiting in memory could be lost. Now the counts wait in memory, as the list entries of recordings do, and are stored when the database answers again; the server log says so at the start, about once a minute, and at the end.
  - Limit: when 50,000 visits with a recording wait, or more than about 4,000 parts of recordings at once, the server refuses new parts of recordings until the database answers. The browser does not send those again; the recording goes on with a new snapshot of the page.
  - If the database refuses one entry of a recording, only that one is left out, and the server log says how many. If only the table partition is missing, up to 10,000 entries wait for it, for up to a day.
- Clearer error texts for imports and exports. When the source of an import or the storage of a scheduled export cannot be reached, the text says what to check; the connection test and the import wizard show it in your language. When the problem is in the server itself, the dashboard says "an internal error" and the server log has the details. This also holds for settings imports, erasures, data purges, GitHub stars and uploads of debug files.
  - The bucket name of an export is checked when you save it, and the email about a failed export asks you to check the destination only when that is the problem.
  - API: a file that is too large for an import gets status `413` in the preview too, and one that the server cannot save gets `500` instead of `400`.
- The account menu no longer closes by itself when it is opened right after signing in.
- When the server stops while it writes a batch with an invalid row and the database is failing for a moment, the rows of that batch that are already stored are no longer written a second time, which counted those events twice.
- A record that the database refuses is left out alone, with a line in the server log, also while the database is failing for a moment.
- Events, visits and heatmap clicks are no longer lost at once when a database permission or a table partition is missing. Before, the server dropped them all as invalid, and looked healthy.
  - A missing partition is created next to the normal work, and its data is stored then. All other data is stored at once. While the partition cannot be created, for example because a backup runs, its data waits and the server tries again about once a minute. Only data for a day that cannot have a partition, for example because it is past the raw data retention, is left out; the server log names the partition.
  - With a missing permission to write, also the one to use the schema, the server keeps trying. The server log says so at the start, about once a minute, and at the end, and Data health shows the reason.
  - Limits: new events are lost when the queue is full (65,536 events by default) or when the server is restarted. Events that wait for a partition take at most half of the queue; when more wait, the oldest are left out, with their number in the server log. The same holds for more than 50,000 visits that wait.
  - On a new server, the partitions for the days before its first start are created for app projects, as far back as each accepts late events.
  - Rows that wait for storage follow deletions: when a data purge or the erasure of a profile or project ends before they are stored, they are left out.
  - The visit numbers of a finished profile deletion are kept for 7 days, so that late data is not stored again.
  - The server also starts while another program locks the tables, if the partitions of today and tomorrow exist.
  - The same messages appear when the database does not accept new data for another reason for longer than five seconds.
- A visit that is stored after its day was closed again is now part of that day's totals. Before, it could be missing when its events were stored some seconds earlier.
- The metrics now include `ingest_stale_pings_total`, which was counted but never shown.
- The server stops within its time limit while it sorts out a batch with many invalid rows, for example because a partition is missing. Before, that could take more than a minute, and Docker ends the server after 10 seconds, with statistics that were not stored yet. Click counts of heatmaps that cannot be written in time are counted as abandoned, as events are.
- After an update that needed a manual recovery, the update page offers updates again as soon as the version of that update, or a newer one, runs. Before, the button stayed away for good.
- The list of websites and the start of the dashboard stay fast on a large server with many projects that still wait for their first event, or app projects that only send errors. The server searches the stored events for such a project usually once every 10 minutes, and for about a second per request. The first new event still shows at once.
- After the raw data retention of a website is changed, journeys, the list of visits, the scroll depth of heatmaps and the visit details of recordings also include the data stored before the change that is still kept.
- A CSV export that fails after its first rows now breaks off the connection. The dashboard then shows an error, and API clients get a read error. Before, the file ended early and looked complete. A proxy that talks HTTP/1.0 to Supermetry can hide this, as nginx does by default before version 1.29.7. If `supermetry install` 0.1.39 or older wrote your nginx site, or your own file has no line `proxy_http_version 1.1;`, add it next to `proxy_pass` in `/etc/nginx/conf.d/supermetry.conf` or your own file, and reload nginx. The nginx example has the line already, and `supermetry install` now writes it.
- The issue page shows a change of assignee, snooze or archive at once, also while the server is too busy for the chosen filters. A double click on one of its buttons counts once, the keyboard focus moves to the button that takes the place, and the end of a snooze is always in UTC. The release filter asks again after a refusal.
- `supermetry install` accepts a database URL with `pool_max_conns` and the other `pool_` options. Before, the check of the connection failed.
- App Monitoring: reports no longer become slower after a few calls on projects with many events. PostgreSQL then used one query plan for all projects, periods and filters.
- App Monitoring: the compatibility report loads faster on projects with many events.
- App Monitoring: the list of merged issues on an issue page loads fast for issues with hundreds of merges and many events.
- App Monitoring: an event that happened before you resolved an issue but arrives later no longer reopens the issue and sends no "regressed" alert, email or webhook. This applies to issues resolved without a release. If a client stores a whole request and sends it later with the old sending time in it, Supermetry still takes the time of arrival, and the event can reopen the issue.
- The query API answers with status 400 and the reason when a query cannot work: revenue for a project without a revenue currency, `goal` together with another dimension, a cursor it does not know, or an hour filter for days that are completed. Before, these were a "500 Internal server error" without a reason. Revenue needs a currency also when other metrics are in the same query, because an empty amount would look like no sales.
- In anonymous tracking mode, a query for revenue together with other metrics, by a dimension that is not allowed there, names the real reason. Before, it advised to request revenue alone, which was refused too.
- Shared dashboards, funnels and the summary for API keys answer errors like the rest of the API: 400 with the reason for a query that you can correct, 503 for a timeout, and 500 for an internal error.
- Internal errors of the API have a line in the server log with the cause, the route and the request ID (header `X-Request-ID`). Many had none: failed queries, query timeouts, panics, MCP tools, CSV exports that stop early, the Sentry API for releases and debug files, public star counts, short links and the updates page.
- When the server cannot build the JSON of an answer, the API answers with status 500 and the server log names the cause. Before, it answered with status 200 and an empty body.
- Query API: `total_revenue` and `average_revenue` work with every dimension, such as the page, the country, the device or the goal, also without an event or goal filter. Before, such a query failed. In anonymous tracking mode, revenue can still be grouped only by time and channel. The API description lists what can be combined.
- Signing out one of your sessions says that something went wrong on the server when the database cannot be reached. Before, it said that the session was invalid.
- When the database cannot be reached, signing in, resetting a password and the first setup say that something went wrong on the server. Before, they said that the password, the link or the code was wrong. A failed database lookup also no longer ends your session.
- The same now applies to turning two-factor authentication on or off, confirming your password for a protected action, changing the email address or password, and deleting your account: when the database cannot be reached, they answer with a server error. The action is still refused.
- When the server cannot check your session, an API key or a shared dashboard link because the database does not answer, it says so with status 503 and `Retry-After`. Before, it answered 401, so the dashboard sent you to the sign-in page, and API clients and `sentry-cli` took a valid key for a wrong one. The MCP endpoint answered 200 with the error "Unauthorized" in the body; it now answers 503 in this case too. The request is still refused, and a missing, expired or ended session still gets 401.
- When an email cannot be sent, the server log names the step that failed, such as `authenticate SMTP`. The test email in the administration and the delivery history of alerts still show the answer of the mail server, and so do `supermetry user create` and `supermetry user reset-password`.
- When the server cannot decrypt a stored two-factor secret, for example after `SUPERMETRY_SECRET_KEY` was changed, signing in with an app code says that something went wrong on the server, and the server log names the likely cause. Before, it said that the code was wrong. Recovery codes still work.
- Web Vitals can be filtered by screen size. Before, the report failed with this filter.
- Heatmaps: the scroll map for today and other days that are not summarized yet loads faster when a visit has many page views.
- Today's events can be filtered by entry and exit page. Before, an event breakdown with such a filter failed.
- Every dialog and side panel scrolls when it is higher than the screen, for example on a small phone, on a phone held sideways or with large text. The title, the close button and the last button can always be reached, also with the keyboard, long buttons take a second line instead of being cut off, and a new step of a dialog starts at the top.
- When the browser refuses to copy a webhook secret or a new API key, the page says how to copy it by hand. The copy menus of pixels and projects say whether copying worked; if it did not, they show the text.
- The ingest key dialog of an app says whether copying worked, and only its Close button closes it, because the key cannot be shown again. The copy buttons of share links, short links, pixels and the test report also say so when the browser refuses; for links and pixels a message shows the text to copy. A new message replaces the one before.
- Cancelling a second password reset for a user keeps the link shown before.
- Correction: the explanation of the project setting **Enable profiles** and the privacy guide were wrong about paths. They said that a server with `SUPERMETRY_TRACKING_MODE=identified` stores new paths as `/[redacted]` in projects without profiles. In fact the real paths of the pages were stored, without query and fragment, and they still are. Only the texts change. To keep real paths out, set `SUPERMETRY_TRACKING_MODE=anonymous`: then only page paths that you declare are stored.
- After any dialog or side panel closes, the keyboard focus returns to the button that opened it, also from a menu or from a dialog over another dialog, such as the password dialog over the API key wizard. If that button is gone or disabled, also a moment later because its row was deleted, the focus goes to the dialog below, to the title of the page or, on a page without one, to its first heading. After sending a password reset it goes to the copy button of the new link.
- After a change of page, the title of the new page gets the keyboard focus if the control used is gone, for example after the command palette. A title that is not visible shows in the header while it has the keyboard focus.
- When a request from a dialog fails, the button used gets the keyboard focus back. A new webhook secret of a GitHub stars repository gets the focus, after adding the repository and after a rotation.
- The pages App, Installation and Symbols in the settings of an app project have a title for screen readers, and the keyboard focus stays in place when you rotate the key or erase the data of a user.
- "Copy frames" on an issue says whether copying worked.
- A ZIP export of a project that fails partway now breaks off the connection, and the file has no regular end. Before, it opened as a valid archive with files missing. An error before the first data has an error status, and the server log names the cause.
- When the server stops, requests that still run after 10 seconds, such as a long export, are cancelled. Before, the stop could wait for them.
- App release names may have up to 200 bytes (200 characters, fewer with accents or non-Latin letters), as in uploads. Before, events, sessions and spans kept only the first 64, so a longer name did not match its source maps and commits. Supermetry's own SDKs still cut the name at 64. Names stored before the update stay cut: a build that is still in use appears again with its full name, and its numbers from before stay under the cut name. For resolved issues and alerts on the latest release, a full name is as old as its cut name, so an old build does not reopen an issue. If several builds have the same first 64 bytes, Supermetry cannot tell which is newer: a newer one of them then does not reopen the issue either. The same applies to an issue that was resolved through the API in a release with a cut name and already had events with that name: later events with the full name do not reopen it. If several builds have the same first 64 bytes, an old build that sends for the first time after the update can count as the latest release until the next new build appears. A release with a different name can also stay the latest. In alert rules, name the release instead of `latest` during that time.
- A stop of the server while a scheduled export waits or runs no longer counts as a failed export. The export runs again after the start, and the server log has a warning with the ID of the schedule each time. If another project of the same schedule had failed before the stop, that failure is recorded and its email is sent.
- Issue webhooks: when one channel fails, only that channel is tried again. Before, all channels of the project got the message again, up to six times. An event that PagerDuty refuses is no longer sent again.
- PagerDuty channels now also receive issue webhooks and GitHub star alerts. Before, these failed with "unknown channel kind". An issue is one incident, which closes when the issue is resolved if the webhook sends `resolved`.
- PagerDuty: when an alert for new, regressed or spiking issues fires for several issues at once, each is an incident of its own. Before, they became one incident.
- Cron monitors refuse `Local` as a time zone, because it means the zone of the server. Monitors that already have it keep working.
- A check-in with a time zone or a schedule that cannot be used no longer gets lost when its monitor exists: it is stored and the monitor keeps the old value of that setting. Settings, Cron monitors says so at the monitor until a check-in sends a usable time zone or schedule or somebody changes the monitor. A margin, a maximum runtime or a threshold of the wrong type is ignored. A new monitor is not created, and Data health counts the check-in as invalid. The server log names the monitor and the reason. A check-in also counts when the server no longer knows the time zone that is stored for its monitor.
- Password resets from the sign-in page and changes of the email address send their email in the background and try up to three times. The page answers at once. One client address can ask for 20 of these emails in 8 minutes; after that the answer is "too many requests". An email that the mail server may already have accepted is not sent a second time.
- Setting a new password ends all other password links and unconfirmed changes of the email address of the account, and so does disabling the account. A new link from an administrator ends the older ones.
- A mail server that accepts the connection but does not answer no longer holds up alerts, reports and other emails. Sending ends after 30 seconds without an answer, or 2 minutes for one email, and is tried again as usual. The emails of alerts and issue webhooks take turns: when they have taken a minute in one run, or the mail server does not answer, the others wait about 15 seconds for the next run without using up an attempt. One address on which the server hangs does not stop the others. Messages through other channels go out in the same run, at most a few minutes behind the emails. An alert sends nothing new until its email is sent or given up, which happens after three failed attempts, or after an hour of tries in which the mail server answered for no recipient at all; for emails of issue webhooks that is 24 hours. An alert rule whose email took longer than 10 seconds could be sent again and again; now each email has up to a minute. The email of **Notify owner** no longer depends on the other channels of the rule. Invitations, password links that an administrator sends and test notifications end after 45 seconds with an error. An email that the server has accepted counts as sent, also when the connection breaks right after it; before, it could be sent twice.
- Alerts and issue webhooks by email: one wrong address no longer keeps the recipients after it from the message, a long list on a slow mail server is finished in several runs, and who already has the message does not get it again when it is tried again, also with **Retry delivery**. The notification history says how many recipients failed, without their addresses. When an alert fires for several issues at once, the history shows each of them; before, it showed only one.
- When the settings of one notification channel cannot be read, for example after `SUPERMETRY_SECRET_KEY` was changed, the other channels of an alert get it all the same, and the notification history names the broken one, also for issue webhooks.
- The notification history shows since when the failures of a channel for issue webhooks are counted, and keeps them until the last one is older than the retention.
- App Monitoring: long release names no longer make pages wider than a phone's screen. They wrap in titles and cards, and tables cut them; there a button, or the page of the release, shows the full name. The Issues page fits a narrow screen too.
- On a narrow phone, the notice of an available update is an icon and no longer covers the menu button or the page name; the revenue tables, the cards of the projects, the project access of a member, the email settings and the list of sessions stay inside their cards; and the controls of a session replay fit the player, with a longer timeline.
- In the charts of App Monitoring, the box with the values of a day wraps long names instead of running past a phone's screen, and shows crash-free users in percent.
- With text twice as large on a narrow phone, Sessions & users, Realtime and Session replays no longer scroll sideways.
- Screen readers: the project switcher keeps its name when the sidebar shows only icons, and Heatmaps, the replay settings of a project and the replay storage have a heading.
- On a narrow phone, Sessions & users, an event with long tags or breadcrumbs, Realtime, Goals and, in German, Session replays no longer scroll sideways as a whole page; the goals table scrolls by itself. The filters of the Issues page also fit with text twice as large.
- In the charts of App Monitoring, the label of a deploy shows only the version, for example of `shop@release-1.2.3`, `App 1.2.3 (4.5)` or `Shop 1.2.3 for iOS 17.0`, and no longer lies over the numbers of the axis, in Arabic too. The list below the chart has the full names.
- PagerDuty: a cron monitor that recovers closes the incident that its failure opened. Before, the incident stayed open. A recovery after more than a day is sent too, on all channels.
- App Monitoring: when the server has no room for the screens and custom events sent to `/api/public/v1/app-events`, the answer is now `503` with `Retry-After` and nothing of the request is stored. The TypeScript and Python clients then send it again; their limit of 100 waiting events and the limit for each key stay. Before, the answer was `202` with the reason `rate_limited`, and the clients did not try again. A client of your own must send the whole request again after a `503`, also for the errors in it.
- `SUPERMETRY_QUEUE_SIZE` is at least 20, the largest number of events in one request of an app. The server uses 20 for a smaller value and says so in the log at the start.
- App Monitoring: a new issue sends its "new issue" alert also when its first event is more than a day old on arrival, for example from a device that was offline. Before, only the issue webhook was sent.
- Emails are no longer sent twice when the server stops right after the mail server took one. This applies to reports, issue notifications and notices about a deletion.
- Cron monitors: enabling a monitor whose time zone the server does not know says so with status `400`, instead of a general error.
- Cron monitors: when a job fails, works and fails again before its next scheduled time, the second failure sends an alert too. Before, only the first one did. The alert for a missed run is no longer lost when the job starts late and hangs before the alert is sent.
- Cron monitors: disabling or deleting a monitor while it fails closes its incident, on all channels, with the text "monitoring was turned off". Before, the incident stayed open. If you enable the monitor again and it fails, you get a new alert.
- Cron monitors: a run that passes its maximum runtime sends its alert also when that is noticed more than a day after the start, for example because the server was stopped. A time-out noticed after another run worked is no longer reported as recovered.
- Cron monitors: the maximum runtime of a run that starts late counts from its start, not from when the missed run was noticed. Before, it could be reported as timed out too early. A run that is still unfinished after a server stop of more than two days gets its time-out too.
- Cron monitors: a monitor that fails and recovers many times a day no longer holds back the alerts of the other monitors in the project. Before, an alert rule read only the oldest 200 events of the last day.
- Cron monitors: when the first check-ins of a new monitor arrive at the same time, all of them are stored. Before, some were lost.
- Cron monitors: check-ins that arrive while the database cannot be used wait and are stored afterwards. Before, they were lost after a second, and jobs that ran on time could be reported as missed. Data health counts the ones that could not be stored as **App data not stored**.
- App errors: the details of an event (stack, breadcrumbs, attachments) wait while the database cannot be used and are stored afterwards. Before, they were lost after a second, and the issue showed the event without them. The room for what waits is limited. Details that found no room are counted as **Errors without full details**, attachments that found none and details that could not be stored as **App data not stored**.
- App errors: user feedback also waits while the database cannot be used, and one report that the database refuses no longer costs the others that arrived with it. Lost reports are counted as **App data not stored**. A request that holds only feedback gets status 503 when there is no room for it. A Sentry SDK then sends no feedback for 5 seconds, and goes on sending errors.
- App errors: sessions, from which crash-free rates are calculated, wait while the database cannot be used and are stored afterwards. Before, they were lost after a second.
- Logs, traces and metrics: records, spans and metric points wait while the database cannot be used and are stored afterwards. Before, they were lost after half a second. If the connection breaks while a batch is being saved, the server asks the database whether it was saved, so it no longer stores the batch twice, and metrics no longer count it twice. What could not be stored, or found no room in a request that was accepted, is counted as **App data not stored**.
- Data is stored again after a database connection falls silent.
- Errors, logs and traces: card numbers in texts are recognized more reliably.
- Cron monitors: if you change an alert rule during an outage so that it no longer covers the monitor or that kind of failure, the rule still closes the incident that it opened. Before, the incident stayed open.
- An alert rule that fails each time no longer makes the other rules run only every 5 minutes.
- Stored report results take at most about 8 MB of memory. Before, only their number was limited. The server also forgets the start of a visit with a recording a day after its last part.
- The server needs less memory while nothing happens, 1 to 5 MB after traffic: the daily storage measurement no longer loads its whole work list for each step, and two queues of App Monitoring and session replay take memory only when they hold something.
- The names and descriptions of the sensitive data permissions on the Members and Invitations pages appear in the chosen language; they were always English.
- On a phone, the columns of the revenue tables no longer touch with large amounts, the result of an update is fully visible in the update history, and with text at 200% the pages keep the width of the screen while an update is available.
- The charts of the App Monitoring overview and of GitHub stars have a grid line for each number of the axis.
- "Revenue over time" shows every day of the period. Days without revenue were left out, so the bars after them stood on the wrong day and the comparison could show another day. The chart has dates and amounts on its axes.
- Journeys say "1 visitor", not "1 visitors", and the other languages use their plural forms too. The values of the Web Vitals cards stay on one line.
- After a logout in one tab, another tab whose session was already over opens the plain sign-in page. It could keep the address of its last page, and the next person who signed in there landed on it. The same holds for a tab that is reloading during the logout.
- "Try again" on the page "Something went wrong" opens the page once the server answers again. Before, it showed the error until you loaded the page anew.
- The CSV export of the revenue breakdown has every row of the report (it reads at most 20,000 orders). Before, it ended after 500 rows, or after 50 in the API without `limit`, and did not say so. With `limit`, the API still gives that many.
- The revenue report shows "Partial: legacy events are excluded." only when it leaves out events. Before, the note was there for every period with days that are already summarized. In the API, `coverage` and `legacy_excluded` in `meta.event_attribution` follow the same rule. On a busy server, the note can also appear for a few seconds when nothing is left out.
- Web Vitals: the trend chart shows the numbers of its y axis and all grid lines, and "Good" in the legend has the colour of its line.
- App Monitoring: an event and its breadcrumbs show their time in the time zone of the project, on the page of the event and in the list of events of an issue. Before, the breadcrumbs were in UTC and the event in the time zone of the server.
- App Monitoring: all days and times are in the time zone of the project: issues, comments, activity, snoozes, releases, traces, slow transactions, missing debug files, monitors, incidents, silences, sent notifications and the expiry of keys. Some were in the zone of the server, of the browser or in UTC. The start and end of a new silence are read in the zone of the project too, and the form says so.
- App Monitoring: new errors from a server no longer show the name of the SDK as the browser.
- App Monitoring: an event no longer asks for source maps when its frames already show readable source lines.
- The heading of the first column of many tables stands over the start of its values instead of in the middle, also in languages written from right to left.
- Two projects with an upload token each can release the same version with `sentry-cli`. Before, all release commands of the second one failed with "not found". Each project then has its own commits and deploys. After this update, an older version of Supermetry cannot create releases on the same database: to go back, restore the backup from before the update.
- Alert messages: Discord gets at most 2,000 characters; it refused longer ones, so the alert was lost. A customized template with long names or titles is cut at 4,096 bytes instead of failing.
- Alert messages: names and addresses appear as plain text in Discord and Slack and keep the formatting of the message.
- An email template without a subject gets the subject of the standard message instead of none.
- The API for `sentry-cli` answers names with a NUL byte or invalid UTF-8 with 400 or 404 instead of 500.
- Erasing a deleted organization now also removes its members, invitations, API keys, notification channels, connections and settings. Its audit log entries stay with the action, the time and the IDs, but without names and other text.
- A deleted organization can be restored for the full 7 days, also when its only project was deleted earlier.
- App Monitoring: source maps that were uploaded for one project now also work in a second project when the same bundle is uploaded for it. Before, the second upload was reported as done, but the project did not get the files. Upload the bundle again for a project that is missing them.
- App Monitoring: a source map bundle that failed, for example because the storage limit was reached, can be uploaded again a minute later. Before, every later upload of the same bundle got the old error.
- Daily cleanup jobs, such as the one for source map uploads that nothing uses any more, run for the first time an hour after the server starts. Before, it took a day, so on a server that starts again every day they never ran.
- `sentry-cli releases set-commits` no longer fails when a commit has more than 1,000 files, as the first commit of a repository often has, or a very long file path. Supermetry keeps the first 1,000 files of the commit, or none if it is the oldest of the list, and leaves out such a path. Before, the whole list of commits was refused. One request may now have 32 MB instead of 8, and name up to 1,000 projects.
- The nginx examples and the nginx site that the installer writes allow request bodies of 33 MB (`client_max_body_size 33m`). The 1 MB of the example refused source map uploads and larger error reports. If you copied the example or the installer wrote your nginx site (it had 10 MB), change the value in `/etc/nginx/conf.d/supermetry.conf` and reload nginx.
- Cron monitors: when several servers share one database, for example during an update, first check-ins of new monitors that arrive together no longer exceed the limit of 200 monitors per project. A server that hangs while it records a check-in no longer stops the check-ins of the others, nor the search for missed and overdue jobs.
- Live updates, when several tabs of a browser are open:
  - A tab on a project that you may no longer see does not interrupt the live updates of the other tabs when it opens or is shown again.
  - When the server refuses live updates for all tabs together, although each project alone is allowed, the dashboard waits 30 seconds before it asks again, then longer each time, up to 5 minutes. Before, it asked again after a few seconds. Meanwhile it polls.
  - When the Realtime page says that the project cannot be opened, for example after it was deleted, the message stays. A late update could replace it with the old page for a moment.
- An explanation behind an "i" button that is scrolled out of view no longer takes the Escape key, so the first press closes the dialog around it. The same applies to the tooltips of the collapsed sidebar and of the API key list.
- App Monitoring: a source map bundle that could not be assembled is removed after 7 days, with the space it takes. Uploading it again still works.
- App Monitoring: reports for a period that starts before the data that is still stored now say from which day the numbers are complete. Before, they showed the smaller numbers without a word. The API and the MCP tools have the new optional field `data_available_from` for this. Stickiness is now the mean over the days that are still stored; before, deleted days counted as days without installs, so it was too low for such a period.
- Notification history: **Load more** shows older deliveries. Before, the list ended after the newest 50. In the API, `next_cursor` and `cursor` page through it.
- **Erase a user's data** in an app project also deletes the user's feedback: what is about the user's events, and what the user wrote. For this, feedback now keeps the same keyed hash of the user ID as error events: that of the ID that your app gives to the Sentry SDK, or else that of the event which the feedback is about. After the update, the server adds it in the background to stored feedback whose event is still stored with its details; until that is done, but for at most 7 days, expired events are kept. The page, the API and the export do not show the hash. Feedback without a hash that names no stored event is not deleted automatically with its person; deleting the project removes it.
- **Erase a user's data** in an app project has a field for the install ID. It deletes the screens, custom events, visits and profile of that install, and the stored event bodies, attachments and feedback of its error events, and clears its ID on error events and sessions. Before, this was only possible in the API, which with profiles off left the events and never touched error events or sessions. An install ID can be given without a user ID, also as `install_id` in `POST /api/private/sites/{site}/app/users/erase`; the answer then names the status URL of the install's erasure. With both IDs it is in the new field `install_status_url`. Deleting the profile of an install does the same as giving its install ID.
- With many finished profile deletions, the regular check for newly finished ones no longer takes the database a long time.
- A data purge also deletes visits that were being updated at that moment. Before, some could stay.
- A very long deletion of a profile or an app user no longer fails for good because it was interrupted 20 times in all. Only attempts in a row that delete nothing count. The server log has a line for each failed attempt at a profile deletion, and the Data health page also counts deletions that are not finished after 24 hours.
- Deleting a profile also deletes a recording that an upload still under way wrote again during the deletion. A finished deletion no longer keeps the names of the deleted recordings, which contain the ID and the date of a visit; names that earlier versions kept are removed once the recording is deleted.
- A session replay goes on when the server restarts during the visit, for example for an update, and has one entry in the list. Before, it could be listed several times. Such entries that are already stored are merged step by step after the update. A recording that somebody saved stays saved.
- When a part of a session replay could not be stored, the recorder takes a new snapshot of the page and goes on from there.
- When one part of a stored session replay is not complete, playback goes on with the next part.
- A session replay that cannot be loaded to its end shows an error. Before, it ended early and looked complete. As for CSV exports, a proxy that talks HTTP/1.0 to Supermetry can hide this.
- With S3 storage, a recording that goes on after a pause or a restart of the server keeps its first part. Before, only the later part was left.
- With S3 storage, a part of a recording that arrives while the earlier ones are uploaded is no longer refused.
- The later part of a recording that runs past midnight can be watched. Before, playback ended 30 minutes after midnight in the time zone of the project. With a sample rate below 100 %, a visit that was chosen before midnight is also accepted after that time. This applies to new recordings.
- **Load more** keeps your place for keyboard and screen readers in all lists: administration, logs, GitHub stars, the activity and feedback of an issue, and the full report. The first new row gets the focus; if loading fails, the button keeps it and the message shows next to it. Before, the focus was lost.
- App Monitoring: the **Crawlers** filter no longer drops events that were sent with an HTTP library or tool, such as Go's `net/http`, OkHttp, `aiohttp`, `axios` or `curl`, or errors of a server that such a client caused. Search engines and other bots are still filtered. What the bot filter of websites finds stays the same.
- App Monitoring: "Check it works" on the setup page now needs only the DSN. The command sends one test error the way a Sentry SDK does; before, it asked for the ingest key of the older kits.
- App Monitoring: the source map commands on the setup page were incomplete. They now add debug IDs and name the project and the release, as in the guide.
- App Monitoring: searching the logs again finds entries that arrived after the page was opened.
- App Monitoring: long queries, addresses, file names and debug IDs can be read in full by keyboard and on a phone.
- App Monitoring: pages that could not load offer to try again and then keep the keyboard focus on the page, and the page of a release keeps its filters.
- App Monitoring: the status, kind and priority of issues and the status of releases are translated.
- App Monitoring: the issues list keeps the keyboard focus when you change the page and after an action on several issues. The buttons of log entries have different names for screen readers, text attachments can be scrolled by keyboard, and the compatibility table marks a low rate with a sign, not only with a colour.
- App Monitoring: charts and traces read from left to right in Arabic too.
- App Monitoring: an issue shows its kind, status, number of events and dates on a phone too.
- App Monitoring: issues, releases and transactions whose name contains the word Detail show their title and facts.
- OTLP: texts that are not valid UTF-8 no longer make a whole request fail.
- **Retry** after an error keeps the keyboard focus: it goes to the heading of the card, or to the title of the page. Before, it was lost.
- The date range changes the page only when both days are chosen, days in the future cannot be chosen, and the comparison is offered only on the page that uses it.
- Saving a funnel twice changes it instead of adding a second one, and **New funnel** starts another. When the funnels or a result cannot be loaded, the page says so and has a button to try again. Before, it showed no funnels.
- In Arabic, code to copy reads from left to right.
- The README of `@supermetry/express` names your own proxy in `trust proxy`, as the setup page does.
- Settings, General can be saved without a revenue currency. Before, the page asked for one every time, although the choice is permanent. When you enter a currency, the page now asks first and says that it cannot be changed later. If you also lower the retention, one question names both.
- Creating a project no longer returns to the empty form when the list of projects is loaded again, which could lead to the same project being created twice.
- The install recipes for curl, Go and Node.js work as copied: they use a host that the project accepts, the curl example is no longer ignored as a bot, and the other two are complete.
- **Skip for now** on the offer of sample data closes only the offer. Before, it also left the form for the first project.
- A new organization with the name "GitHub Stars" gets an address of its own. Before, it got the address of the GitHub stars page, and its pages could not be opened.

## v0.1.39 (2026-12-24)

### Added

- A finished profile deletion says what could not be matched to one person: older custom events that were kept, and visits that were kept because someone else was identified in them first. The API returns the same counts as `custom_events_kept` and `shared_sessions_kept`. The visit count is a minimum. New migration: `0334_profile_erasure_counts.sql`.
- Deleting a profile also covers the app project that the website is linked to: the person's ID and most tags are removed from the error reports the website passed on. The reports stay in the issue counts. Records with the same user ID that may belong to someone else are kept and counted. The API returns `linked_app_events_anonymized` and `linked_app_records_kept`. New migration: `0335_profile_erasure_linked_app.sql`.
- **Erase a user's data** in an app project: when a request fails for good, the audit log has the entry `app.user_erase_failed`, and the Data health page shows the number of such requests to administrators of the server (`failed_app_user_erasures` in the API). Asking again for the same user retries it.
- Data health now also counts, for app projects, events dropped by an inbound filter, requests with a refused key or origin, requests over the limit per IP address, and cron check-ins that were invalid or named an unknown monitor without a schedule. Before, these left no trace in the dashboard.

### Changed

- Reports that need raw data answer a date range that includes days with expired raw data in one way: `400` with the first possible date in the new field `available_from`. The dashboard names that date. It follows from the data that is really left, not from the retention setting. This now also applies to the revenue report and its CSV export, revenue customers, power users and queries by `hour` (including those of shared dashboards, statistics exports and the MCP tools), which used to return only the part they still had. After the retention is made longer, it applies in all these reports to the days that had already expired. The text of the older errors for Web Vitals, events, retention and the weekly grid has changed too.
- The dashboard chart shows days instead of hours, with a note, when the period starts before the hourly data.
- App Monitoring: a `SUPERMETRY_APP_SPIKE_PER_MIN` above 600 now also raises the limit of each key and linked website. Before, every key had a fixed limit of 600 events and session updates a minute, so a higher project limit had little effect for an app with one key. The default stays 600, and a lower value does not lower the limit of a key.
- User feedback: screen readers hear the number of reports after a change of the filter.
- Recovery codes work in small letters too, the error of the last attempt disappears when you change between app code and recovery code, and the page says that an app code works only once.
- The headers of a request, with its cookies and address, may have up to 64 KB together; above that the answer is status `431`. Before, the limit was 1 MB. If you see `431` behind a sign-in proxy, its cookies are too large.

### Fixed

- One report of the time on a page counts at most 24 hours, and very long times are added up without an error.
- Events of an earlier day that arrive while a day is being closed no longer make other events wait. If the queue is nearly full by then, the newest of them are dropped and counted.
- The daily cleanup of unused page addresses, campaigns and event names reads the data once, however many names there are, and no longer holds up the intake or the closing of a day.
- Session replay: the list of recordings is kept and written again after a database error, and a request with a trigger name that cannot be stored is refused.
- Reports still answer when the revenue or the metric values of a project add up to more than the database can hold: the sum stops at the largest number. Metric values above 1e300 and counts above 2^53 are refused and counted as invalid. A cron monitor with an interval of more than 100 years expects its next check-in after 100 years.
- App Monitoring: characters that the database cannot store are removed from CSP reports, traces and metric units, as they already were from other data. A record that still cannot be stored is dropped and counted alone.
- A day with a very long visit is summarized much faster.
- Before you update, wait until no profile deletion is open. A deletion that the old version started can leave older records behind and cannot be repeated.
- Erasing a profile also removes its records from before the raw data retention. For visits whose raw data has expired, only the person identified first is known: erasing that person removes the whole visit, also if someone else was identified later in it; erasing someone identified later leaves the visit. While raw data exists, events that name someone else stay.
- **Erase a user's data** in an app project also clears the install ID on the user's error events, not only on sessions.
- Deleting old traffic or a profile no longer lowers the visitor counts of other people on days whose raw data has expired.
- A visitor whose first visit of a day had neither a page view nor a custom event is no longer missing from that day's visitor count.
- Reports no longer leave out data without saying so: heatmaps say from when clicks are available, cohorts from when activity is counted, and revenue by first or last click from when earlier visits are known. The API has `clicks_available_from`, `data_available_from` and `visits_available_from` for this, and the revenue CSV export has the response header `X-Supermetry-Visits-Available-From`.
- When a day is closed again after its raw data has expired, for example during a data purge, the expired visits stay in the daily totals, also in time zones other than UTC. This also covers days that expired only in part after the retention was changed. A visit that arrives for such a day later is not added to its totals. Closing a day again also no longer creates empty tables for expired raw data.
- After the raw data retention of a website is changed, events, Web Vitals, retention and revenue include the data stored before the change that is still kept.
- Websites that have not lost any raw data yet, such as new ones, can ask these reports for any earlier start, such as the last 12 months. A comparison that would need older hourly data is left out with a note instead of failing or showing too little.
- Setting up two-factor authentication works with every email address. Before, the page showed an error instead of the QR code when the address was longer than 16 characters. QR codes for short links also hold longer addresses now.
- The recovery codes for two-factor authentication can be read on a phone. Before, the two columns overlapped. The dialog with new codes scrolls when it is higher than the screen.
- Signing in with two-factor authentication counts as one attempt instead of two, so a mistyped password or code no longer leads to "too many attempts" so soon. The limits on guessing passwords and codes are the same as before.
- The install scripts for Linux, macOS and Windows no longer wait for minutes when a download connection stalls. They give up on it after 10 to 20 seconds, say so and try again, up to four times. This also covers the source download of Docker builds. With BusyBox `wget`, the scripts can now find the latest version.
- Updates from the dashboard: a download that takes longer than 15 seconds no longer fails, so updating works on slow lines, and a connection that does not answer is tried again. When an update fails, the log of the update helper says why.
- `supermetry install --image build` works. Before, it looked for the Dockerfile in the wrong folder, so the build always failed.
- The Installation page of an app project shows how to send logs with current Sentry SDKs. Before, it told everyone to set `enableLogs: true`, which version 11 of the JavaScript SDK no longer has. The page now names the older JavaScript and Python versions that need such an option, and its performance example for browsers includes the tracing integration.
- In anonymous tracking mode the setup checklist no longer suggests adding a goal, because goals are not available there.
- A wrong password or authentication code in a protected form now shows an error there. Before, the page went to the sign-in page and back, and the form was gone without a word. This was the case for the two-factor settings, organization and account deletion, email and password change, data purge, updates, and for admins signing in as a user or sending a password reset. When the session really has ended, you still go to the sign-in page, now also from the dialog that asks for your password before a change to API keys or members.
- After your session ended on an administration page, signing in again brings you back to that page instead of the start page.
- Saves without an error message of their own, such as deleting a project, a pixel, an annotation or a goal change, now show one when they fail.
- The performance example for JavaScript on the Installation page of an app project is now two examples, because the browser one stopped a Node app with an error.
- In several languages the Installation page of an app project and the account security page no longer scroll sideways on a narrow phone, and the names of some buttons for screen readers contain the visible text. Code on the Installation page reads left to right in Arabic.
- The two-factor dialog gives the keyboard focus back to the button that opened it.
- Explanations behind the "i" buttons stay open for keyboard users. Before, moving to a button outside the view with the Tab key scrolled the page, and the scrolling closed the explanation at once. The same applies to other tooltips, such as those of the collapsed sidebar and of the API key list. On a touch screen, the first tap on an "i" button opens its explanation and the next one closes it. Before, the first tap showed nothing.
- In the mobile menu the first press of Escape closes the menu. Before, it only closed an invisible tooltip when the focus was on an entry.
- App Monitoring: the empty **Logs** page no longer tells everyone to set `enableLogs: true`, which version 11 of the Sentry JavaScript SDK removed. It names the logger call and the older JavaScript and Python versions that still need an option.
- `supermetry backfill-utm-medium`, the one-time command after the update to 0.1.34, changes only the visits and events it is meant for. In 0.1.34 to 0.1.38, with more than one month of data, it could also set a wrong UTM medium on visits and events of other months. Running it again does not correct values that were already set wrongly.
- Saving the storage of recordings without changing its place and choosing to move them no longer deletes the recordings. A recording that grows while it is moved, or whose name the new place already has, stays in the old place.

## v0.1.38 (2026-12-22)

### Added

- App Monitoring: an issue page lists all events of the selected period, ten at a time, newest or oldest first. Before, it showed only the five latest. The private API has the same list at `GET /api/private/sites/{site}/app/issues/{issue}/events`.
- App Monitoring: search issues by a tag your app sets (`tag:plan:enterprise`) and by an affected user (`user:4821`, the ID your app gives the Sentry SDK), in the dashboard and in the MCP tools. Searching by user needs the permission to read profiles (`profiles:read` for API keys) and is off in anonymous tracking mode. User IDs stay stored only as a keyed hash; emails, usernames and IP addresses are not stored, so they cannot be searched. A `release:`, `environment:`, `platform:`, `process:` or `level:` search now finds a new event at once instead of after up to ten minutes.
- App Monitoring: the issue page shows the newest event's stack trace with its source lines, from uploaded source maps or from the SDK, with the frames of your app first. Before, source was only on the full event page.
- App projects have a **User feedback** page with everything people wrote about your app, also when it belongs to no issue. Before, such feedback was only in the API. The guide now says that the older `showReportDialog` of the Sentry SDK does not work with Supermetry and what to use instead.
- The live visitor count in the header and the Realtime page now update about a second after a visit instead of every 30 or 5 seconds, over one connection per organization that all tabs of a browser share. The Realtime page says whether it is live, reconnecting or polling. Without the live stream, or when it is down for more than 10 seconds, the dashboard polls as before. The other reports still refresh on their own timers.
- Server side of live updates, on by default: signed-in users can receive visitor counts, top pages, countries and recent page activity as server-sent events at `/api/private/realtime/stream`, about once a second and only when something changed. `SUPERMETRY_REALTIME_STREAM=false` turns the stream off, and the dashboard polls. New metrics report open streams, frames sent and dropped, and tick duration.

### Changed

- The guide [Move from Sentry](docs/guide/migrate-from-sentry.md) is rewritten: what moves, what is removed for privacy, limits, running both side by side and common error messages. It no longer says that performance, logs, cron monitors and feedback are unsupported.
- On a new server without an account, the sign-in, sign-up and setup pages now explain how to find the one-time setup link in the server log, with commands for systemd and Docker Compose.
- On Linux, Supermetry now takes the memory limit of its container, service or machine into account and collects garbage more often as use nears three quarters of it. A `GOMEMLIMIT` in the process environment overrides this.
- Supermetry uses less memory when idle: about 45 to 60 MB on a new server (was about 114 MB) and 65 to 75 MB after a burst of traffic (was about 109 MB). Queue sizes and limits are unchanged.
- App Monitoring: the issue list stays fast on projects with many events. Before, it became about twice as slow after the same database connection had served it five times.

### Fixed

- App Monitoring: user IDs longer than 128 bytes are treated the same way in events, logs and user erasure.
- With `SUPERMETRY_SIGNUP=open`, sign-up on a new server starts once the administrator has been created with the setup link. Until then the sign-up page shows how to find the link. If an existing server has accounts but no administrator, run `supermetry user make-admin --email you@example.com`.
- Cron monitors calculate the next run correctly in every time zone, including those with half-hour offsets such as India, where most schedules were not accepted. When clocks go back, a job in the repeated hour is expected once.
- Accounts with two-factor authentication can sign in to the dashboard. The sign-in page sent the code under a name the server does not accept, so the second step always failed. The page now takes recovery codes too.
- Every place that asks for an authentication code now also takes a recovery code, through a "Use a recovery code" button. The admin dialogs refused them before. After five wrong codes, the message says how many minutes to wait.
- User feedback is now linked to its issue also when the report is stored before the error. Before, it stayed without an issue unless more feedback arrived within 15 minutes. After the update, recent feedback without an issue is linked too, up to 200 reports per project and as long as the details of its error are still stored.
- App Monitoring: different errors thrown by anonymous functions of one file (arrow functions, callbacks, closures) no longer end up in one issue. They are told apart by their source line, which stays the same when other lines move, or by the error text in minified code without a source map. Issues you already have keep receiving their events, so an issue that already mixes such errors stays mixed. While servers of the old and the new version run side by side, a new error of this kind can get two issues; merge them if that happens.
- App Monitoring: stack traces that SDKs send under `threads` are read, shown and used for grouping. This affects Go panics with a string and Go and Python messages with a stack trace. Before, they had no stack trace.
- App Monitoring: the culprit of an error in an anonymous function shows its file and line instead of `?` or `eval`.
- The release commands of `sentry-cli` 2.x and 4.x now work with the project's ID or slug, so a CI job that installs the current version no longer fails. When `SENTRY_ORG` still names your old Sentry organization, `sentry-cli` 4.x now tells you the right one.
- Running the installer again keeps your settings and comments. It saves the previous settings file next to the new one, restarts Supermetry with the new version, and stops without changing anything if it cannot read the settings file. Before, other settings were lost, and running it as a normal user with sudo also replaced the secret key and, with Docker, the database password.
- The Docker installer no longer replaces a `docker-compose.yml` you edited. It stops and explains the choices; `--replace-compose` uses the installer's file and saves yours next to it.
- The Docker installer stops before it changes anything when `docker-compose.yml` is a broken link, or when a container from outside the installation uses its database volume.
- Docker installs start again after a reboot. Existing installs get this when you run the installer again.
- After a new Docker install, the installer points to the one-time setup link instead of an existing account.
- Copy buttons keep the keyboard focus on servers without HTTPS.
- On servers without HTTPS, copy buttons inside dialogs and menus now copy the right text. This covers new and rolled API keys and their setup snippets, the password link for a new user, app ingest key snippets, regenerated recovery codes and the tracking snippet in the project menu. Pixel snippets and the GitHub stars webhook URL and secret now copy too. Before, nothing or the wrong text was copied, and several of these places still said "Copied". If you copied an API key or recovery codes this way, check what you saved.
- Cron monitors with a crontab schedule notice a missed run again when a job checks in more than once per run, for example from retries, several hosts or a manual run. Before, each extra check-in moved the next expected run one further, so a job that stopped could go unreported for days. Monitors already affected are corrected after the update; a job that had stopped then counts as missed once. A check-in before the scheduled time counts for that run only within the monitor's margin, and at most a fifth of the time between runs. A job that always checks in earlier than that is now reported as missed.
- Issue webhooks, star alerts and alert notifications show titles and names as written in Slack, Discord and Telegram. In a customized Slack template, formatting characters at the edges of words in a title are replaced by similar ones. Quotes in Slack messages also display correctly.
- Notifications from alert rules say what happened: the issue, metric or cron monitor, the project, the rule, the value where it matters, and a full link. Before, every email and chat message read "app_rule alert for site 3: value 1.00, threshold 1.00". The older app alerts for new issues, regressions, spikes and crash-free rates also send their own text now. Customized templates stay as they are and can use the new `issue_link`; rule webhooks keep their fields and gain new ones.
- App Monitoring replaces the values next to names such as `password`, `api_key` or `cookie` in more places before it stores an event or a log: in quotes, JSON, YAML, environment and query style, and in the lines of source code around a stack frame. Code such as `password = getPassword()` stays readable, and existing issues keep their events.
- App Monitoring limits the work for one event with very long source lines, file names or breadcrumbs. What is over the limit is left out of the event detail, starting with the outermost frames and the oldest breadcrumbs.
- App feedback for an event that is not stored no longer reads two days of the project's events.

## v0.1.37 (2026-12-14)

### Security

- Built with Go 1.27.5, which fixes six standard-library vulnerabilities in `net/http`, `encoding/json` and `mime/multipart` (GO-2026-7037, GO-2026-7038 and four more reported by govulncheck). The Docker image uses `golang:1.27.5-alpine`.

### Changed

- Interface languages: Spanish, German, French, Brazilian Portuguese, Italian, Dutch, Polish, Turkish, Russian, Arabic, Hindi, Bengali, Indonesian, Simplified Chinese, Japanese and Korean now cover the whole dashboard, including settings, the admin console, imports, onboarding, app health, logs and metrics. These are still machine-assisted translations that a native speaker has not reviewed, and the language picker says so. Emails, alerts and scheduled reports stay in English.
- Country names follow the interface language.
- Arabic is laid out right to left: the sidebar, menus, spacing and text alignment follow the reading direction. Page paths, signed changes such as +35.5% and the journeys diagram still read left to right.
- The column headings of the dashboard's breakdown tables (Page, Visitors, Source and the rest) are now translated; they were always in English.
- The language pickers show each language's flag, its own name and its English name, and say "Language" in English when the interface is not in English, so you can always switch back.
- The npm SDKs are 0.2.2: rebuilt with current tooling, with no API changes.

## v0.1.36 (2026-12-01)

### Fixed

- App projects now show Links (with Pixel) and GitHub stars in the sidebar.

## v0.1.35 (2026-12-01)

### Changed

- Session replay: the player's own Play/Pause button is larger and labelled for screen readers, like a media player's main control. The separate Play/Pause button added in v0.1.34 is gone.

## v0.1.34 (2026-11-26)

### Upgrade note

- Migration 0329 stores the raw UTM medium and clears the old UTM medium rollups. After upgrading, run `supermetry backfill-utm-medium` once to restore UTM medium history for tagged visits. It is batched and safe to re-run.

### Added

- Sources card: UTM Content and Term tabs.
- Session replay: a Play/Pause button.

### Fixed

- The Channels tab in the Sources card no longer times out.
- The UTM medium tab shows only tagged traffic; organic and referral visits no longer appear there.
- A `utm_medium` sent without a `utm_source` is no longer dropped.
- The session list keeps its scroll position when a replay is opened or closed.
- Page links in the Pages card also work on sites whose only allowed host is a wildcard such as `*.example.com`.
- The tracker no longer counts a tagged form twice.

## v0.1.33 (2026-11-19)

### Fixed

- Journeys, Retention and Events no longer ask you to install the tracker when the site is already receiving data; the empty page says why it is still empty instead.
- An app that sends sessions but no error events (a crash-free app) now shows its overview instead of "No reports yet".
- Screen-reader chart tables no longer add empty scroll space below charts.

## v0.1.32 (2026-11-19)

### Added

- Instance administration: Users, Organizations and Sites lists sort by column and page through every row (no 100-row cap). A user detail page shows memberships and active sessions, with "Revoke sessions" and "Send password reset" (asks for your password again; never allowed for another administrator). A System page shows version, schema, uptime, database size and connections, free disk space, ingest queue, background jobs, email and update status. The audit log has its own tab with filters (actor, action, organization, date range).
- Admin API: cursor paging and sorting on the admin lists, `GET /admin/users/{user}`, session revoke, password reset, `GET /admin/system`, and audit filters.

### Changed

- Cards, tables, badges and the sidebar drop their borders; a light page tone separates surfaces.

### Fixed

- An organization's member list in the admin API now includes every member, not only those among the first 100 users of the instance.
- The Node, Express and React Native SDKs load the tracker under Node ESM.

## v0.1.31 (2026-11-19)

### Added

- A new dashboard layout: page controls live in the header, surfaces are flatter, the sidebar has a menu filter (`/`), go-to keys (`g` then a letter) and a hover rail, and a context panel (Ctrl/⌘ .) shows pinned pages, related pages and recent pages. Descriptions moved into info tips, so on-screen text is shorter.
- Import wizard, including pulling data straight from Plausible (Stats API), Matomo (Reporting API) and Google Analytics 4 (Data API). A pull resumes where it stopped after a restart.
- Scheduled site exports to S3-compatible storage, with incremental runs. The storage secret is stored encrypted and never returned by the API.
- API keys show where and with what they were last used (country and client family only, never an IP address), and sensitive actions (creating or rolling an API key, changing roles, exporting data, deleting a site or organization) ask for your password again when you have not signed in recently.
- After creating a site, an install step shows the snippet per framework and waits for the first event. Goal and funnel forms suggest pages and event names already seen.
- DSN keys can now have their allowed origins edited after creation (Edit origins on the key), without rotating the key.

### Changed

- The logo was redrawn and follows the theme. Project settings open on General.

## v0.1.30 (2026-11-19)

### Added

- Error-level OTLP log records now create issues, so apps that only write logs get error tracking without an SDK. Issues made this way are marked "From logs".
- Examples for collecting errors without code changes: an OpenTelemetry Collector config that ships systemd journal logs (Go panics become one issue each) and a Python auto-instrumentation wrapper image. See docs/guide/collect-without-code.md.

## v0.1.29 (2026-11-18)

### Fixed

- A new account created by an admin or by a hosted signup gets a "Welcome to Supermetry: set your password" email instead of the password reset email. Its link lasts 24 hours (a reset link lasts 1 hour) and opens a "Set your password" page.
- A password link requested for an account that has never signed in (for example "Send the link again" after signing up) is also sent as the set-your-password email, not as a reset.

## v0.1.28 (2026-11-18)

### Fixed

- Spans sent again by a retrying Sentry SDK (the span containers of `@sentry/browser` and `@sentry/node` 11, which carry no event id) are no longer stored twice, so transaction counts and percentiles stay right. Recently seen spans are remembered in memory for 10 to 20 minutes (at most 400,000, about 21 MB); no database read is added to ingest.
- Browser request spans (`browser.request`, `resource.fetch`, `resource.xhr`) have ids in their URLs replaced like HTTP spans, so `GET /users/1234` groups as `GET /users/*`.
- The alerts, notifications, silences and cron monitor pages are translated (Spanish, German, Bengali) instead of always showing English.
- The app project export now carries the data App Monitoring added later: `app_issues.csv` gains `merged_into`, event attachments come as `app_event_attachments.csv` with their bytes under `app_attachments/`, and `metric_hourly.csv` holds the hourly metric rollups (`metric_series.csv` gains the histogram `bounds`). See [Exporting your data](docs/guide/apps.md#exporting-your-data).

## v0.1.27 (2026-11-18)

### Added

- **Performance monitoring for app projects.** Sentry transactions, the span containers that `@sentry/browser` and `@sentry/node` 11 stream by default, and OpenTelemetry traces (`/api/{id}/otlp/v1/traces`) land in a partitioned `spans` table with an hourly histogram rollup. The Performance pages show transactions with throughput, error rate and p50 to p99, a trace waterfall, grouped database and HTTP spans, slow transactions, release regressions, network failures, app start times and a Web Vitals link; errors link to their traces, alert rules gain transaction percentiles and the MCP server gains four tools. Descriptions are parameterised and scrubbed and spans keep no user data. Real recordings from `@sentry/node`, `@sentry/browser` and `sentry-go` fixed how streamed segments are named (`Pageload` becomes the page path), and `make sdk-compat` now covers tracing for Node, browser, Python, Go and the OpenTelemetry Go and Python exporters. See [Performance](docs/guide/apps.md#performance).
- App projects accept OpenTelemetry logs and metrics (`/v1/logs`, `/v1/metrics` under the OTLP endpoint) and Sentry SDK logs (`enableLogs: true`). A Logs page searches by text, severity, service, trace and attribute; a Metrics page charts any metric; error events link to their trace (**View trace**, **View logs**) and the trace view has a Logs tab. Log retention and daily quotas are set per project in app settings. See [Observability](docs/guide/observability.md).
- App projects get product analytics: daily, weekly and monthly active installs, stickiness, new installs, release, platform, country, OS and device adoption, engagement, feature adoption, and funnels, retention and journeys over screens and custom events, on the Sessions & Users and Events pages and through six new MCP tools. Data comes from Sentry SDK sessions (one `$app_open` per session when `release` is set and the SDK sends a device id) and from the new `track()` and `screen()` calls in the TypeScript and Python kits. Installs are stable hashed ids, never stored raw. A synthetic 500-install, 30-day dataset in two time zones pins active users, funnels and retention against an independent reference computation.
- App releases have a page of their own: adoption and crash-free sessions per day, deploys, new and regressed issues and commit count, plus a side-by-side comparison of two releases. Deploys show as markers on the overview chart. The `sentry-cli releases` and `deploys` commands (including `set-commits --auto` from a local checkout) work against Supermetry, with a live acceptance run in `make sdk-compat-releases`. See [Releases and deploys](docs/guide/apps.md#releases-and-deploys).
- Android (ProGuard/R8 and NDK), iOS, macOS and Linux crashes are symbolicated from uploaded debug files, with the Gradle plugin, the Xcode build phase and `sentry-cli`. Events with missing symbols show a banner that names the file and links to the new Symbols settings page, which lists uploaded files and the files events asked for. Out-of-memory and watchdog terminations appear as their own issue kinds and the overview breaks events down by platform. `make sdk-compat-debugfiles` runs the upload tools against a real server. See [Native and mobile symbols](docs/guide/apps.md#native-and-mobile-symbols).
- App releases show adoption, crash-free sessions and users, and session counts, computed from real session lifecycles; the release view adds a daily crash-free sessions chart, the healthy, errored, abnormal and crashed split, and handled versus unhandled errors. Releases without sessions are marked as computed from error events.
- App issues can be merged into one another and split apart again by fingerprint. Events, daily and hourly counts move with the merge, new events with a merged fingerprint land on the kept issue, and unmerging recomputes both issues from their events.
- App event detail now shows attachments sent by Sentry SDKs: screenshots as thumbnails, text and JSON files in a viewer, each with a download. Text is scrubbed of personal data; files are capped at 1 MiB (5 MiB per event) and kept for 30 days. Downloads are never rendered as pages.
- Debug files (dSYM, ELF, ProGuard mappings) can be uploaded with `sentry-cli debug-files upload` and the Gradle plugin through `files/difs/assemble`. Files are detected and stored (up to `SUPERMETRY_DIF_MAX_MB`, default 512, counted in the organization cap), and the site export gains `app_debug_files.csv`; `SUPERMETRY_SYMCACHE_DISK_MB` bounds the on-disk symbol cache.
- App issues can be assigned to a project member, given a priority (high, medium, low), snoozed, archived until they escalate, and linked to a GitHub issue. Team members can comment, and every change, regression and first sighting appears on the issue's activity timeline. The site export gains `app_issue_activity.csv` and `app_issue_comments.csv`.
- App projects have ownership rules, which assign new issues to a member by file path, module or tag, and grouping rules, which force a fingerprint for matching events so different stacks share one issue. Rules are ordered globs, managed in project settings, and reach ingestion without a database lookup per event. The site export gains `app_ownership_rules.csv` and `app_grouping_rules.csv`.
- App issues have a search syntax in the query bar (`is:unresolved release:1.4.0 level:fatal events:>10 !flaky`, with errors pointing at the faulty character), saved views (private or shared), and bulk actions on checked issues or on everything a search matches. A per-issue tag rollup backs the release, environment, platform and level terms. The MCP tool `list_app_issues` gains `query` and a new `search_app_events` tool lists matching events. The site export gains `app_saved_views.csv`.
- Snoozed app issues wake when their time, event or user limit is reached, and archived issues escalate back to open on a sudden spike (more than 10 events an hour and 5 times the usual rate). Assignees get an email when an issue is assigned to them, regresses or is resolved by someone else, with per-project switches under Account, Notifications.
- App projects can send **issue webhooks** (new issue, resolved, regressed, assigned, escalated, GitHub linked) to your existing notification channels, signed like alert webhooks and retried from an outbox. Sentry SDK **user feedback** (`captureFeedback`, the widget and user reports) is now stored, scrubbed, shown on the issue it belongs to, and exported; reporter emails are kept only as a hash and names are not kept. The MCP server gains `get_issue_timeline` and `get_issue_impact`.
- App projects get **alert rules** with a builder: issue, issue-event, metric (error count, crash-free sessions and users, transaction count, failure rate and percentiles) and cron-monitor triggers, filters, and channel, webhook, assign and notify-owner actions. Metric and monitor rules track incidents and notify on resolve, silences and weekly maintenance windows mute rules (muted notices appear as Suppressed in the history), PagerDuty channels page with trigger and resolve events, and the alert history shows each rule's incidents. See [Alerts](docs/guide/apps.md#alerts).
- **Electron native crashes.** A `@sentry/electron` app with only the DSN changed now reports Crashpad minidumps (also accepted on `/api/{id}/minidump/` for other Crashpad clients). The dump is parsed and stack-walked in memory (amd64 and arm64, CFI, frame pointers and stack scan) and never stored; the crash reason, crashing-thread frames and module ids are symbolicated with Breakpad `.sym` files uploaded through `sentry-cli debug-files upload`, or fetched on demand from Electron's public symbol server. Main, renderer and native crashes of one app share a project with a `process` tag, an issue-list **Process** filter (`process:renderer`) and a per-process breakdown. New settings: `SUPERMETRY_ELECTRON_SYMBOLS` (default on) and the per-project "Fetch Electron's public symbols" switch, `SUPERMETRY_REMOTE_SYMBOLS_MB` (default 4096), and `SUPERMETRY_MINIDUMP_INFLIGHT_MB` (default 128).

## v0.1.26 (2026-11-18)

### Fixed

- The Sentry intake's per-IP limiter no longer rescans its whole table for every new client address once it is full; envelope throughput rose about fivefold in the load test.
- A project over its event budget now answers 429 with `X-Sentry-Rate-Limits` for errors awaiting symbolication too, so SDKs back off.
- A failed "email address changed" notice is now logged, and the deletion-notice log names the SMTP step that failed (never the recipient address).
- Umami imports accept PostgreSQL's default timestamp text (`2026-01-31 14:05:09.123+00`), which is what `psql \copy` writes. Such rows were previously skipped as invalid.

### Added

- **App Monitoring data in the site export.** The ZIP export of an app project now also contains `app_issues.csv`, `app_events.csv`, `app_releases.csv`, `app_deploys.csv`, `app_artifacts.csv` and `app_client_reports.csv` (source map bundle metadata only), within the chosen date range. User identifiers, install and session hashes, IP data, event bodies and file contents are never exported. Web and pixel project exports are unchanged.
- **Source map upload tested against the real tools.** `make sdk-compat-sourcemaps` builds a Vite app and uploads its source maps with `sentry-cli`, `@sentry/vite-plugin` and the TypeScript `sentry` CLI against a fresh server. Upload tokens now always end in a character the Rust `sentry-cli` accepts (about three in four earlier tokens were rejected). Guide: [Upload source maps](docs/guide/source-maps.md).
- Sentry SDK compatibility: point an existing Sentry SDK at Supermetry by changing the DSN.
- **Source maps for JavaScript errors.** A Sentry-compatible upload API at `/api/0/` (chunk upload, artifact bundles, releases, deploys) works with unmodified `sentry-cli`, `@sentry/vite-plugin` and the `sentry` CLI using only `SENTRY_AUTH_TOKEN` and `SENTRY_PROJECT`. Minified stack frames are resolved to the original file, line and context by debug id, or by release and URL. New **upload tokens** (Installation page) carry only the `releases:write` scope. See [Source maps](docs/guide/source-maps.md).
- **Stored error details.** Each error keeps its scrubbed event body (stack frames, breadcrumbs, context) for 30 days for the event detail view; emails, IPs, cookies, auth headers and home paths are removed before storage. SDK client reports are kept as daily counts of discarded events.
- **Inbound filters** drop errors from browser extensions and crawlers (on by default) and from localhost (off by default, `SUPERMETRY_SENTRY_FILTER_LOCALHOST`), with per-project switches in app settings.
- **Erase an app user's data** from app settings or `POST /api/private/sites/{site}/app/users/erase`: removes their stored event bodies and the user hash on their events.
- Crash-free sessions count aggregated session pings by their occurrences, and every distinct grouping hash of an issue is recorded.
- Limits for the Sentry endpoints: per-IP and per-token rate limits on `/api/0/` (`SUPERMETRY_SENTRY_API_IP_PER_MIN`, `SUPERMETRY_SENTRY_API_TOKEN_PER_MIN`), a per-organization source map storage cap (`SUPERMETRY_SENTRY_ORG_CAP`, default 5 GB) and a daily sweep of unused upload chunks. Symbolication runs off the request path (`SUPERMETRY_SYMBOLICATE_WORKERS`, `SUPERMETRY_SYMBOLICATE_CACHE_MB`).
- **App Monitoring setup screen.** An app project's Installation page now shows the project DSN with a copy button and ready-to-paste snippets for the Sentry SDKs for JavaScript (browser), Node, Electron, Python, Go, Android and Cocoa; only `dsn` and `release` are set. DSN keys can be created with allowed origins and revoked there, and the TypeScript and Python kits move under "Legacy kits". Issues link to a full event detail view (exception chain with in-app frames, breadcrumbs, contexts, tags), served by `GET /api/private/sites/{site}/app/events/{event_id}`. The sidebar section for app projects is named "App Monitoring". Guides: [App Monitoring](docs/guide/apps.md) and [Migrate from Sentry](docs/guide/migrate-from-sentry.md).
- **Email (SMTP) in the app.** Instance admins can set up outgoing email under Instance admin, Email (SMTP) (host, port, connection security, username, password, from, HELO name) and send a test email that reports the failing step. The settings live in the database with the password encrypted, apply without a restart, and the password is never shown again (`GET/PUT/DELETE /api/private/admin/email`, `POST /api/private/admin/email/test`). When `SUPERMETRY_SMTP_HOST` is set, the environment wins entirely and the screen is read-only. Not available on managed instances.
- **Implicit TLS (SMTPS, port 465)** and the `SUPERMETRY_SMTP_TLS` variable (`starttls`, `implicit`, `none`). Without it, `SUPERMETRY_SMTP_STARTTLS` still applies, and port 465 with neither set uses implicit TLS. Certificates are always verified. A username without TLS is now rejected at startup instead of at the first send.

- Five read-only **App Health tools** for AI assistants on the MCP server: `get_app_overview`, `list_app_issues`, `get_app_issue`, `get_app_compatibility` and `list_app_releases`. They use the same API key, `stats:read` scope and site restrictions as the other tools, work in every tracking mode, and never return install or session hashes. The web analytics tools now return a clear error on an app project, and the app tools on a web or pixel project.
- Guides: [Migrate from Plausible](docs/guide/migrate-from-plausible.md) and [Migrate from Umami](docs/guide/migrate-from-umami.md). They cover exporting, importing, mapping the tracking calls and attributes, and what does not carry over. The Umami guide includes a ready-to-run export query.
- A Helm chart in `deploy/helm/supermetry`. It runs Supermetry with a bundled PostgreSQL 18 StatefulSet or an external database, generates the secret key once and keeps it across upgrades, and supports ingress with TLS, a persistent data volume and the `restricted` Pod Security Standard. `helm test` checks `/healthz`.
- One-click deploy templates for Railway (`railway.json`), Render (`render.yaml`), DigitalOcean App Platform (`.do/deploy.template.yaml`) and Coolify (`deploy/coolify/docker-compose.yml`), with deploy buttons in the README. See [One-click deploy](deploy/README.md#one-click-deploy).
- Platform integrations:
  - [WordPress](https://github.com/velixio/supermetry-wordpress): a `supermetry` plugin (GPL-2.0-or-later, in its own repository) with a Settings → Supermetry page, role exclusions, tracker options, an optional first-party proxy through the WordPress REST API, and WooCommerce `Purchase` events with revenue, sent once per order.
  - [Shopify](sdk/shopify): a Shopify CLI app with a theme app embed that loads the tracker and a web pixel that sends `Product Viewed`, `Add to Cart`, `Checkout Started` and `Purchase` (with revenue, deduplicated per order) from checkout. Stores without an app can paste a theme snippet and a custom pixel.
  - [Ghost](sdk/ghost): a code injection snippet and a theme partial that also send `Signup` and `Subscription` events after Portal signups and Stripe checkouts.
- Stripe revenue. Enable Stripe for a site in Settings → Integrations, add the shown webhook URL in Stripe and paste its signing secret. Checkout purchases and subscription renewals are recorded as revenue (`Stripe: Purchase`, `Stripe: Renewal`), attributed to the visit's source and campaign when the Checkout Session carries the id from the new `attributionId()` of `@supermetry/tracker` as `client_reference_id`. Refunds are listed on the Stripe card. No Stripe API key and no cookies; no customer names, emails or addresses are stored. See [the Stripe guide](docs/guide/stripe.md).

### Security

- Updated `github.com/andybalholm/brotli` to v1.2.7 (GO-2026-6888).

## v0.1.25 (2026-11-16)

### Added

- An **Installation** page for app projects (Settings, Installation). It shows the app ID and host with copy buttons, the current ingest key prefixes (with the end date of a rotated key), setup code for the TypeScript and Python kits and for plain HTTP with the app's values filled in, and the check that waits for the first report. Before, the app ID and setup steps appeared only once, in the dialog shown when the app was created or its key rotated.
- The "Set up this app" link on an app's empty dashboard opens the new Installation page.

## v0.1.24 (2026-11-16)

### Security

- Built with Go 1.27.4 and `klauspost/compress` v1.20.2, which fix GO-2026-6865 (`net/http`) and GO-2026-6859.

### Fixed

- The TypeScript and Python client kit READMEs show the real ingest key prefix, `smk_`, instead of `sk_app_`.

## v0.1.23 (2026-11-16)

### Added

- **App health** for desktop, mobile and backend apps. A new project type, **App**, on the new site page and in onboarding. Creating one shows a write-only ingest key once, with setup steps and a check that waits for the first test report. Keys can be rotated from the app's settings; the old key keeps working for 7 days.
- App settings: a tag allowlist, a maximum report age (1 to 30 days, default 7) and an environments list.
- App dashboard: crash-free users and crash-free sessions, events, crashes, new and regressed issues; an issues list with status tabs, search and sorting; issue detail with breakdowns by release, platform, OS, architecture, device class, environment and tags, and the latest scrubbed stack frames. Issues can be resolved, resolved in the next release, ignored or reopened.
- A compatibility matrix by platform, OS version, architecture and device class, and a releases page with crash-free rates and new and regressed issues per release.
- Four app alerts: new issue, regressed issue, crash-free rate below a threshold, and issue spike. They use the existing notification channels.
- Client kits under `sdk/` (MIT): TypeScript (Node 18+, Electron, Bun, Deno, browsers) and Python (3.9+), with no runtime dependencies. They never send exception messages.
- A guide, [Desktop and mobile apps](docs/guide/apps.md).
- Late events now count as **Too old** drops on the Data health page instead of disappearing silently.
- An app events endpoint, `POST /api/public/v1/app-events`, for crashes, errors, hangs and install failures. It takes up to 20 events per request with an app ingest key, scrubs home folders and absolute paths from stack frames, groups events into issues by fingerprint, tracks regressions of resolved issues, and stores install and session ids only as HMACs. The reply lists every dropped event with a reason, and drops show on the Data health page.
- A web site can send its `diagnostic_report` events to an app project (Settings, General). They are stored as app events with the app's report age limit instead of the 24-hour rule.

### Fixed

- The tracker sends events with `mode: "no-cors"`. Like the old beacons, it now follows a redirect that has no CORS headers (for example from a first-party proxy) instead of dropping the event.
- The ad blocker proxy recipes in Settings → Installation use the instance's script directory. With a custom `SUPERMETRY_TRACKER_PATH`, the first-party snippet and the forwarded paths now match. The self-hosted note also mentions forwarding a changed `SUPERMETRY_EVENT_PATH`.

## v0.1.22 (2026-11-03)

### Changed

- The tracker sends events with `fetch` (`keepalive`) instead of `navigator.sendBeacon`. Blockers file beacons as "ping" requests, which many filter lists block outright. Events still arrive when the page closes, and there is no extra preflight request.

### Added

- An "Ad blockers" section in Settings → Installation. It explains what the tracker already does and has ready-to-copy first-party proxy configurations for nginx, Caddy, a Cloudflare Worker and Next.js, filled in with the site's ID and host. On Supermetry Cloud it links to the site's proxy key and includes the key headers. Self-hosted, it explains `SUPERMETRY_TRUSTED_PROXIES`. It also offers the first-party snippet and points to server-side events.
- A guide, [Ad blockers](docs/guide/ad-blockers.md), linked from the README.

## v0.1.21 (2026-11-03)

Same code as v0.1.20.

## v0.1.20 (2026-11-03)

### Added

- Neutral per-site intake paths to get past ad blocker rules for analytics URLs. Events go to `POST /e/<site>`. Replay uses `/e/<site>/r.js` for the recorder, `/e/<site>/s` to start, `/e/<site>/c` for chunks and `/e/<site>/k/<hash>` for stylesheets. A site's script uses them when it is loaded straight from `SUPERMETRY_BASE_URL`, and keeps the classic paths behind a first-party proxy. Requests whose body or `?s=` names another site are rejected. The classic paths are unchanged. `SUPERMETRY_NEUTRAL_PATHS=false` turns this off.

### Changed

- The tracker's lazy-module loader requests `?m=v,h,r` instead of `?module=vitals,heatmap,replay`. The long form is still accepted.

## v0.1.19 (2026-10-28)

### Changed

- On managed instances (`SUPERMETRY_MANAGED=true`) a site's host must now look like a domain: it needs a dot (`example.com`, `blog.example.co.uk`, `*.example.com`). `localhost` and IP addresses are still accepted for testing, and other single-label hosts such as `afaridar`, which the tracker can never match, are rejected with 400 (`host "afaridar" is not a domain: use something like example.com`). The new-site form and the site settings show the same hint. Self-hosted instances are unchanged and keep intranet names like `wiki`. Existing sites are untouched, and saving a site that already stores a single-label host keeps working.

## v0.1.18 (2026-10-28)

### Added

- Welcome email, sent once in the background after an account is created by signup or by accepting an invitation. It never delays the request and is skipped when SMTP is not configured.
- `/email-logo.png` and `/email-logo-light.png` (for dark mode), the public logo images used by emails, in `web/public/`.
- Email preview: `SUPERMETRY_EMAIL_PREVIEW_DIR=/tmp/emails go test ./internal/platform/mail -run Preview` writes every email as HTML and text. See `docs/guide/notifications.md`.

### Changed

- Every email now uses one branded layout (gradient brand bar, larger logo, small label above the heading, details panel, button with the full link under it, footer with Dashboard, Docs and Privacy links, real dark mode with a light logo variant) in HTML and plain text: password reset, invitation, confirm new email, email changed, deletion notices and scheduled reports. Invitations now name the organization, who invited, the role and the expiry. Alert emails stay plain text.
- SMTP message parts are sent quoted-printable, so long HTML lines never exceed the SMTP line limit.

## v0.1.17 (2026-10-27)

### Fixed

- Email from Supermetry (password reset, invitations, notices) no longer waits about a minute at some mail providers. The SMTP client announced itself as `localhost`; it now announces a real host name (the host of `SUPERMETRY_BASE_URL`, or the value of the new `SUPERMETRY_SMTP_HELO`), and every message carries `Date` and `Message-ID` headers.

### Added

- Per-organization replay retention cap for instances run by an operator: `GET`, `PUT` and `DELETE /api/private/admin/organizations/{org}/replay-retention-cap` (instance admin only). A site's effective replay retention is the smallest of the instance cap, the organization's cap and the site's own setting. Lowering a cap deletes older recordings at the next cleanup run. Without a cap, behavior is unchanged.
- `DELETE /api/private/admin/users/{user}` (instance admin only): delete an account without the user's password, optionally erasing the organizations they solely own at once. The same address can sign up again afterwards.
- `SUPERMETRY_MANAGED=true` (default `false`) marks an instance run by an operator: the dashboard hides the instance administration links and shows a calm "managed by its operator" page at `/app/admin/*`, and in-app update check and apply answer 409. Authorization and the rest of the admin API are unchanged. `GET /api/private/auth/config` reports it as `managed`.
- `POST /api/private/admin/organizations/{org}/erase` (instance admin only): erase an organization and its data now instead of waiting for the retention period; the request body repeats the slug to confirm.
- `SUPERMETRY_SMTP_HELO` (optional): the host name announced in the SMTP greeting.
- GitHub and brand images for the repository page in `docs/brand/github/`.

### Upgrade notes

- Two new migrations, `0250_org_replay_retention_cap.sql` and `0251_org_erase_requested.sql`, each adding a nullable column to `orgs`; nothing changes until the features are used.

## v0.1.1 to v0.1.16 (accumulated)

The notes below were collected under "Unreleased" across these releases and were not split per release.

### Fixed

- Email from Supermetry (password reset, invitations, notices) no longer waits about a minute at some mail providers: the SMTP client now announces a real host name instead of `localhost` (the host of `SUPERMETRY_BASE_URL`, or set `SUPERMETRY_SMTP_HELO`), and every message carries `Date` and `Message-ID` headers.
- Per-site tracking scripts served through a first-party proxy under a path prefix (for example `/sm/js/<site>.js`) now send events under the same prefix (`/sm/api/public/v1/events`) without needing `data-api`.
- Session replay behind a first-party proxy under a path prefix: the tracker now loads `replay.js` and uploads recordings next to `data-api` (for example `/sm/replay.js`), not at the site's root, where they returned 404. The SDK proxy handlers (`@supermetry/tracker/proxy`, Next.js, Remix) now forward `/replay.js` and the replay uploads too.
- Password reset emails now link to the dashboard's `/reset/{token}` page; the old `/password-reset?token=` link pointed at a missing page and now redirects there.

### Added

- `proxyKey` option for the SDK proxy handlers (`@supermetry/tracker/proxy`, Next.js, Remix): on Supermetry Cloud, tracking requests carry the site's proxy key and the visitor's address so visitors keep their real location and identity.
- `SUPERMETRY_DEFAULT_RETENTION_DAYS` (7, 30, 90, 365 or 0; default 30) sets the retention a new site gets when none is chosen, and `SUPERMETRY_RETENTION_FOREVER` (default `true`) can turn off "keep forever": the API then rejects `retention_days: 0` with 400 and the dashboard hides the option. `SUPERMETRY_SUPPORT_URL` adds an optional "Contact support" link to the sign-in and error pages. All three are reported by `GET /api/private/auth/config`.
- Account recovery and onboarding: a "Forgot password?" page, clearer reset and invitation pages (an invitation names the organization and inviter, a signed-in invitee joins with one button, a new account is signed in after accepting), a two-field first-site form (domain and time zone, with retention and revenue currency under Advanced options), a live installation status with troubleshooting, and a no-data banner that follows the site's install status.
- Members: remove a member, leave an organization (`DELETE /api/private/orgs/{org}/membership`; the last owner gets 409), confirmations before reducing access, and invitation status, expiry, resend and confirmed revoke. `GET /api/private/invitations/{token}` previews an invitation without using it.
- Instance admin pages: create users, sign in as a user, delete an organization and edit a site's retention; the support-session bar stays in view and shows when the session ends (`impersonation_expires_at` on `GET /api/private/me`).
- Branded 404, error and unknown-site pages.
- Instance admin API additions: `SUPERMETRY_ADMIN_API_KEY` (32+ characters) as a bearer token for `/api/private/admin/*`; admin delete of an organization (restorable for 7 days); admin change of a site's `retention_days`; admin creation of users with an optional organization and reset link; and time-limited, audited "sign in as a user" support sessions.
- Pixel analytics projects ("Views anywhere"): 1×1 GIF pixels and SVG view-count badges for GitHub profiles, READMEs and docs. Views are daily aggregates split by image proxy and direct; no IPs or user agents are stored. Up to 100 pixels per project.
- Badges carry a small Supermetry mark; set `SUPERMETRY_BADGE_BRANDING=false` to remove it. `?style=flat|flat-square` and `?color=<hex>` customise them.
- Open counters (`/c/github.com/{owner}[/{repo}].svg`), off by default: enable with `SUPERMETRY_OPEN_COUNTERS=true`; optional `SUPERMETRY_OPEN_COUNTER_BLOCKLIST` file, one key per line.

### Security and upgrade notes

- `POST /api/private/sites`: `retention_days` is now optional (the instance default applies) and so is `revenue_currency` for web sites (the project then stays unconfigured until an owner or admin chooses a currency once in the site settings). Clients that relied on an omitted `retention_days` meaning "keep forever" must send `0` explicitly.

- **Existing `SUPERMETRY_ADMIN_API_KEY` values gain power.** A key of 32 or more characters now also grants instance-admin API access (`/api/private/admin/*`), including deleting organizations, changing retention, creating users and signing in as a user. If that is not wanted, rotate the key or unset it before upgrading. Sessions already started with the key last up to 1 hour after rotation.
- Organization audit entries written during a "sign in as a user" session carry `impersonated_by` with the admin's user id.

## v0.1.0 (2026-10-14)

### Analytics and metrics
- Visitors, pageviews, bounce rate, visit duration, time on page and exit rate, with comparison against the previous period or year and periods from today to 12 months.
- Filters on any dimension, saved segments, annotations on the chart, goals, funnels, user journeys and a retention report.
- Breakdowns by page, entry and exit page, source, UTM fields, country, region, city, browser, operating system and device, plus a weekday by hour traffic grid in the site time zone.
- Sessions explorer with a per-session timeline, and an events and properties explorer.
- Cohorts and power users: save audience definitions (events, pages, properties, activity, first or last seen), see sizes on demand, use a cohort as a dashboard filter, and rank top profiles.
- Web Vitals: LCP, CLS, INP, FCP and TTFB with thresholds, trends and breakdowns by page and device.
- Heatmaps (aggregated clicks and scroll depth) and user profiles with `identify`, both opt-in per site.

### Dashboard and UI
- A sites overview with cards or a table, search, sorting, periods, live visitors and install status; a landing preference (overview or last site).
- A world map and weekly rhythm cards on the dashboard, a styled date range picker and a mobile filter sheet.
- Custom dashboards: saved per-site layouts of nine widget kinds, a switcher, an editor with add, remove, reorder and resize, per-dashboard period and filters, and a default dashboard.
- A "View full report" dialog on breakdown cards with search, sort and export to CSV or JSON with column choice.
- Install recipes for HTML, React, Next.js, Vue, Nuxt, SvelteKit, Astro, Remix, Angular, WordPress, Shopify, Google Tag Manager, curl, Node.js, Python and Go, with a "verify installation" check.

### Realtime and accuracy
- The live visitor count is the number of distinct visitors with an accepted pageview or custom event in the last five minutes. Engagement and Web Vitals pings no longer keep a visitor online, which fixes a 20 to 30 percent overcount.

### Revenue
- Revenue goals with a project currency, and a revenue report: orders, average order value, revenue per visitor, repeat purchases and unique customers (identified mode), broken down by country, region, source, campaign, page or product.
- First-click, last-click and event attribution with a 1 to 90 day lookback, a customers table and CSV export. Orders in more than one currency are refused.

### Sessions and replay
- Session replay with a responsive contain-fit player, triage filters (search, duration, events, trigger), saved recordings and card or table layouts.

### Privacy and security
- No cookies. Identified tracking is the default mode and anonymous mode is available with `SUPERMETRY_TRACKING_MODE=anonymous`; raw IPs and full user agents are never stored, and salts expire after about 48 hours.
- Do Not Track and Global Privacy Control are respected by default, with a visitor opt-out.
- Two-factor authentication (TOTP) with an instance-wide policy (nobody, instance admins, owners and admins, or everyone) with a grace period and audited exemptions.
- Security headers per route class, opt-in embeds for share links, configurable public share links (sections, locked scope, date range, theme), and an audit log.

### Admin and organizations
- Organizations with roles and per-site access, invitations, account self-service (name, email, password, delete account), and an instance admin console for users, organizations, sites, settings and security.
- Notification alerts (traffic spike or drop, goal hit) by email, Slack, Discord, Telegram or webhook, with delivery history, retries and editable message templates.

### Integrations and importers
- File importers for Plausible, Umami, GA4, Mixpanel and Amplitude with a dry-run preview, per-day de-duplication, row-numbered errors, history and undo.
- Google Search Console: top queries and pages per site (OAuth with sealed tokens, daily sync; disconnect deletes tokens and data). The feature appears when `SUPERMETRY_GSC_CLIENT_ID` and `SUPERMETRY_GSC_CLIENT_SECRET` are set.
- Short links and tracking pixels with default UTM tags, expiry, click limits, a QR code and per-link statistics.

### API
- Stats API (summary, timeseries, breakdowns, realtime), a sessions and events API, API keys with scopes, a typed client, an in-app reference and an MCP server for AI assistants.
- A server-side events API, and private dashboard endpoints for revenue, cohorts, links, dashboards and integrations (documented in `docs/api.md`).

### Installer and operations
- A guided installer for Linux, macOS and Windows (`install.sh`, `install.ps1`) for Docker or binary installs, with a dry-run plan, PostgreSQL checks, nginx or Caddy configuration and a systemd unit.
- Release binaries for eight OS and architecture targets with `SHA256SUMS`, a multi-arch container image, backup and restore commands, retention by partition drop, and a Prometheus metrics endpoint.
- Update notifications for instance admins, and admin-approved one-click updates for binary and Docker installs, verified against an Ed25519-signed release manifest.

### Localization
- English, plus machine-assisted first translations in Spanish and German (marked as such in the language picker). Dates, numbers, relative time and the first day of the week follow the language. Some text is not translated yet.

### Performance
- A lazy-loaded dashboard with an initial JavaScript budget (about 224 KB gzip today), startup in about 160 ms and an idle memory of about 90 MB.

### Accessibility
- Skip link, grouped sidebar navigation, labelled controls, 44 px touch targets on the new screens, text summaries for charts and the map, and axe checks on login and the dashboard.

### Known limits
- Spanish and German have not been reviewed by native speakers.
- Some interface text outside the message catalogue, such as several card titles, is English only.
- Click limits on short links are enforced per instance from an in-memory buffer and can overshoot slightly.
- The Google Search Console integration has been tested against a fake provider, not the live Google API.
