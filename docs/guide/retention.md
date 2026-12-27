# What is kept after the retention period

Each project has a retention period (`retention_days`) and a choice of what is kept of older days (`detail_retention`):

- `totals` keeps the numbers of each day. Visitor IDs, single visits, events with their properties and recordings are deleted for good. Funnels, journeys, single sessions and most filters then only work for the last days.
- `keep` keeps the visit details as well.

New projects have `totals`. Projects from before this version stay on `keep` until an owner or admin changes it. With "keep forever" (`retention_days` 0) no visit details are deleted by this choice, and demo projects always keep them.

Some things follow their own rules:

- Recordings also have a retention period and a storage limit of their own, and raw events expire as before. Both go on with either choice, also while the deletion below waits or is paused.
- Profiles that your site sent with `identify` stay, with their ID and traits, until you delete the profile or the project.
- The error and session rows of App Monitoring are kept at least as long as the longest retention period of any app project on the server.

## When details are deleted

- After you choose `totals` or shorten the period with it, the server waits 7 days before marking more days. New projects skip this first wait.
- A day is marked at the earliest 3 days after its retention period. From then on reports show its totals. A second wait of 7 days starts when the day is marked. You can use `unmark` until deletion actually begins, even if those 7 days have passed.
- Events that arrive for a day after it was marked are not counted in its totals, and are deleted with its details.
- Once deletion begins, only an earlier database backup can restore visit details. Supermetry backups contain no recordings.
- Going back to `keep` stops it for all days whose deletion has not begun. A day whose deletion has begun is finished, whatever you change.

A finished day means its visit details are gone from the database. If an older storage cannot be reached, Supermetry deletes the recording copy when it can reach that storage again. **Replay storage** shows which storages still have pending deletions.

While a server running 0.2.4 or older is active, its cleanup misses recording copies in previous storages. Those copies can remain even after the upgrade.

The server compares the totals of each day with its visits before it marks the day. If they differ, the day keeps its details until you decide.

## Names that are not kept

Some names could lead to a person or show the amount of one order. On days whose details are deleted, reports of events, UTM values with events, and revenue count these under `Other`:

- names of events, sources, campaigns, UTM contents and terms that fewer than 5 visitors used in the retention period, counted from that day on. Without a profile, a visitor of a website counts as a new one each day, as in all reports
- names, also UTM mediums, that look like an email address or contain a long number: 7 digits in a row, or 9 in groups like a phone number. A date such as `20261224` is kept
- in revenue reports, each row with a single order. If only one row is left under `Other`, the next smallest joins it. With only one order on a day, its amount is still in the total of the day, but without a name.

This also changes the daily totals that every project has had all along, by source, UTM source, medium and campaign. It happens a week or more before the details are deleted, and `unmark` brings the names back in that time. If you accepted totals that differ from the visits, the names of that day can stay under `Other`.

**Pages** follow another rule, also as entry and exit pages:

- a page whose path looks like an email address always counts under `Other`
- a page whose path contains a long number, as above, counts under `Other` if fewer than 5 visitors opened it in the retention period, counted from that day on. So the page of a product such as `/product/12345678` keeps its name when enough people look at it, and the page of one customer or order does not
- **every other page keeps its name, even if a single visitor opened it**.

In anonymous mode, the list of approved pages is not changed.

The totals of a day do not change, and goals keep their numbers. Answers with such days have `names_grouped`. Host names and places are not changed. A name of a person without an email address or number is not recognized, so do not put personal data into links.

Two places keep names longer:

- **Heatmaps** keep the addresses of all pages until their clicks expire, after three to four months.
- **The list of names in the database** keeps the texts of sources and UTM mediums, also of those that now count under `Other`. No report shows them, but they are in the database and its backups.

## When it waits

The deletion waits, and says why, for example while

- an older version of Supermetry uses the database, or did in the last 24 hours, or the version has changed in that time
- another program uses the database with a user that may change visits (the programs of PostgreSQL itself, like `psql`, `pg_dump` and `pg_isready`, do not count). Give it a database user of its own without write rights. Another name for its connection does not help, because it could then also be an older server behind a pooler
- a connection pooler like PgBouncer is between Supermetry and PostgreSQL. It hides other servers, so connect Supermetry directly
- a deletion of data or the erasure of a person is not finished
- the clocks of the server and the database differ by 5 minutes or more
- the disk of the database has little space left
- the database was restored from a backup. Then it waits until you continue it, and 7 more days after that

## Commands

Run them where the server runs, with its settings. They work through the database, so the server does not have to start again. PROJECT is the ID or the public ID of a project. With Docker, run them in the folder of `docker-compose.yml`:

```sh
docker compose exec supermetry /supermetry detail-removal status
```

| Command | What it does |
|---|---|
| `supermetry detail-removal status [PROJECT]` | Shows what is waiting, finished or held up, and why. Projects in the trash are included when they have marked days |
| `supermetry detail-removal dry-run [PROJECT]` | Counts what would be deleted of days that are not marked yet, whatever the setting is. Changes nothing. For marked days see `status` |
| `supermetry detail-removal pause [PROJECT]` | Stops the deletion, for all projects or for one |
| `supermetry detail-removal continue [PROJECT]` | Ends a pause, and says what still waits. A project with a pause of its own needs its own `continue` |
| `supermetry detail-removal unmark PROJECT [DAY [LAST DAY]]` | Keeps the details of marked days, as long as none is deleted, and pauses the project |
| `supermetry detail-removal close-again PROJECT DAY [LAST DAY]` | For days whose totals differ from their visits: counts them again from the visits |
| `supermetry detail-removal accept-totals PROJECT DAY [LAST DAY]` | For such days: goes on with the totals as they are |

Every command that changes something leaves an entry in the audit log.

## Disk space

Deleted rows first need space in the log of PostgreSQL. A run stops after 20 minutes or about 2 GB of log, and the next one goes on. PostgreSQL uses the freed space again, but its files may not get smaller.
