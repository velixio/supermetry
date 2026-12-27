package imports

// ChosenDaysSQL starts a WITH clause for reports and exports. A dimension-only
// import can win the entire day, so choose before filtering by dimension.
// Arguments are SQL placeholders and retention predicates for aliases s and e.
// CompareReports adds the proposed day and ownership to marked_days with asRemoved.
func ChosenDaysSQL(siteArg, fromArg, toArg, sessionFilter, eventFilter, asRemoved string) string {
	return `with covered_import_days as materialized (
  select site_id,import_id,day from imported_day
  where site_id=` + siteArg + ` and day between ` + fromArg + `::date and ` + toArg + `::date
  union
  select site_id,import_id,day from imported_day_dim
  where site_id=` + siteArg + ` and day between ` + fromArg + `::date and ` + toArg + `::date
), marked_days as materialized (
  -- Their rows are being deleted, so the record says whether they had any.
  select d.day, coalesce(r.own_day,true) as own_day from day_close d left join detail_removal_day r using (site_id,day)
  where d.site_id=` + siteArg + ` and d.day between ` + fromArg + `::date and ` + toArg + `::date and d.detail_removed_at is not null` + asRemoved + `
), native_days as materialized (
  select day from rollup_day where site_id=` + siteArg + ` and day between ` + fromArg + `::date and ` + toArg + `::date
  union select day from marked_days where own_day
  union select day from (
    select local_day as day from sessions s where site_id=` + siteArg + ` and ` + sessionFilter + ` and local_day between ` + fromArg + `::date and ` + toArg + `::date
    union select local_day from events e where site_id=` + siteArg + ` and ` + eventFilter + ` and local_day between ` + fromArg + `::date and ` + toArg + `::date
      and ts >= (` + fromArg + `::date - 1)::timestamp at time zone 'UTC' and ts < (` + toArg + `::date + 2)::timestamp at time zone 'UTC'
    union select day from sessions_closed where site_id=` + siteArg + ` and day between ` + fromArg + `::date and ` + toArg + `::date
    union select day from custom_closed where site_id=` + siteArg + ` and day between ` + fromArg + `::date and ` + toArg + `::date
  ) rows where not exists (select 1 from marked_days m where m.day=rows.day)
), chosen_import_days as materialized (
  select distinct on (d.site_id,d.day) d.site_id,d.day,d.import_id
  from covered_import_days d
  join imports i on i.id=d.import_id and i.site_id=d.site_id
  where d.site_id=` + siteArg + ` and d.day between ` + fromArg + `::date and ` + toArg + `::date
    and i.status='completed' and not exists (select 1 from native_days n where n.day=d.day)
  order by d.site_id,d.day,i.completed_at desc nulls last,i.id desc
)
`
}
