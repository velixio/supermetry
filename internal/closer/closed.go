package closer

const sessionSequencesSQL = `
pageviews as (
  select e.site_id, e.session_id, e.ts, e.path_id,
         row_number() over (partition by e.site_id, e.session_id, e.path_id order by e.ts) as in_session,
         row_number() over (partition by e.site_id, s.visitor_id, e.path_id order by e.ts, e.session_id) as in_visitor
  from events e
  join candidate_sessions s using (site_id, session_id)
  where e.ts >= $2 and e.ts < $3 and e.kind = 0
), pages as (
  -- A report of time and scrolling belongs to the last pageview up to its time.
  -- Counting pageviews in order of time finds it in one pass; joining the two
  -- takes very long for a visit with very many events.
  select site_id, session_id, ts, kind, code, engagement_ms, scroll_pct,
         count(*) filter (where kind = 0)
           over (partition by site_id, session_id order by ts, kind, path_id, in_session rows unbounded preceding) as page
  from (
    select site_id, session_id, ts, 0::smallint as kind, path_id, in_session,
           (path_id << 2)
             | case when in_session = 1 then 2 else 0 end
             | case when in_visitor = 1 then 1 else 0 end as code,
           0 as engagement_ms, 0::smallint as scroll_pct
    from pageviews
    union all
    select e.site_id, e.session_id, e.ts, e.kind, 0, 0, 0, e.engagement_ms, e.scroll_pct
    from events e
    where e.ts >= $2 and e.ts < $3 and e.kind = 2
      and (e.site_id, e.session_id) in (select site_id, session_id from candidate_sessions)
  ) visit
), page_sequence as (
  select site_id, session_id,
         max(ts) filter (where kind = 0) as ts,
         max(code) filter (where kind = 0) as code,
         least(sum(engagement_ms), 2147483647)::integer as engagement_ms,
         max(scroll_pct) as scroll_pct
  from pages
  where page > 0
  group by site_id, session_id, page
), custom_sequence as (
  select e.site_id, e.session_id, e.ts, -e.name_id as code,
         0::integer as engagement_ms, 0::smallint as scroll_pct
  from events e
  join candidate_sessions s using (site_id, session_id)
  where e.ts >= $2 and e.ts < $3 and e.kind = 1
), sequence as (
  select * from page_sequence
  union all
  select * from custom_sequence
), sequences as (
  select site_id, session_id,
         array_agg(code order by ts, code desc) as seq,
         array_agg(engagement_ms order by ts, code desc) as seq_engage,
         array_agg(scroll_pct order by ts, code desc) as seq_scroll,
         array_agg(ts order by ts, code desc) as seq_at
  from sequence
  group by site_id, session_id
)`

const closeSessionsSQL = `
insert into sessions_closed (
  site_id, day, visitor_id, session_id, started_at, profile_id, source_id, utm_source_id, utm_medium_id, medium_id, campaign_id,
  utm_content_id, utm_term_id, country, region_id, city_id, browser_id, os_id,
  browser_ver_id, os_ver_id, language_id, hostname_id, screen_bucket, device,
  entry_path, exit_path, pageviews, custom, duration_ms, engagement_ms,
  vd_n, flags, seq, seq_engage, seq_scroll, seq_at
)
with candidate_sessions as (
  select s.*
  from sessions s
  where s.local_day = $1 and s.start >= $2 and s.start < $3 and s.site_id = any($4)
), ` + sessionSequencesSQL + `, first_attribution as (
  select distinct on (e.site_id, e.session_id)
         e.site_id, e.session_id, e.utm_content_id, e.utm_term_id
  from events e
  join candidate_sessions s using (site_id, session_id)
  where e.ts >= $2 and e.ts < $3
  order by e.site_id, e.session_id, e.ts
), first_profile as (
  select distinct on (e.site_id, e.session_id)
         e.site_id, e.session_id, e.profile_id
  from events e
  join candidate_sessions s using (site_id, session_id)
  where e.ts >= $2 and e.ts < $3 and e.profile_id is not null
  order by e.site_id, e.session_id, e.ts
), stored_sessions as (
  -- Only sessions with a pageview or custom event are stored. The visitor
  -- columns below have to ignore the others, or a visitor whose first session
  -- of the day is dropped would be missing from the day's totals.
  select s.*, q.seq, q.seq_engage, q.seq_scroll, q.seq_at
  from candidate_sessions s
  join sequences q using (site_id, session_id)
), session_rows as (
	 select s.site_id, s.visitor_id, s.session_id, s.start,
	        profile.profile_id,
	        s.source_id, s.utm_source_id, s.utm_medium_id, s.medium_id, s.campaign_id,
	        coalesce(attribution.utm_content_id, 0) as utm_content_id,
	        coalesce(attribution.utm_term_id, 0) as utm_term_id,
	         first_value(s.country) over visitor_order as country,
	         first_value(s.region_id) over visitor_order as region_id,
	         first_value(s.city_id) over visitor_order as city_id,
	         first_value(s.browser_id) over visitor_order as browser_id,
         first_value(s.os_id) over visitor_order as os_id,
		 first_value(s.browser_ver_id) over visitor_order as browser_ver_id,
		 first_value(s.os_ver_id) over visitor_order as os_ver_id,
		 s.language_id, s.hostname_id, s.screen_bucket,
         first_value(s.device) over visitor_order as device,
         s.entry_path, s.exit_path, s.pageviews, s.events as custom,
         least(2147483647::numeric,
               greatest(0::numeric, round(extract(epoch from (s.last - s.start)) * 1000)))::integer as duration_ms,
         s.engagement_ms, s.seq, s.seq_engage, s.seq_scroll, s.seq_at,
         least(32767, count(*) over visitor_day)::smallint as vd_n,
         (case when row_number() over visitor_order = 1 then 1 else 0 end
          | case when row_number() over (
              partition by s.site_id, s.visitor_id, s.source_id order by s.start, s.session_id
            ) = 1 then 2 else 0 end
          | case when row_number() over (
              partition by s.site_id, s.visitor_id, s.entry_path order by s.start, s.session_id
            ) = 1 then 4 else 0 end
          | case when row_number() over (
              partition by s.site_id, s.visitor_id, s.exit_path order by s.start, s.session_id
            ) = 1 then 8 else 0 end
          | case when row_number() over (
              partition by s.site_id, s.visitor_id, s.utm_source_id order by s.start, s.session_id
            ) = 1 then 16 else 0 end
          | case when row_number() over (
              partition by s.site_id, s.visitor_id, s.screen_bucket order by s.start, s.session_id
            ) = 1 then 32 else 0 end
          | case when row_number() over (
              partition by s.site_id, s.visitor_id, s.language_id order by s.start, s.session_id
            ) = 1 then 64 else 0 end
          | case when row_number() over (
              partition by s.site_id, s.visitor_id, s.hostname_id order by s.start, s.session_id
            ) = 1 then 128 else 0 end)::smallint as flags
  from stored_sessions s
  left join first_attribution attribution using (site_id, session_id)
  left join first_profile profile using (site_id, session_id)
  window visitor_day as (partition by s.site_id, s.visitor_id),
         visitor_order as (partition by s.site_id, s.visitor_id order by s.start, s.session_id)
)
select s.site_id, $1, s.visitor_id, s.session_id, s.start, s.profile_id,
	       s.source_id, s.utm_source_id, s.utm_medium_id, s.medium_id, s.campaign_id, s.utm_content_id, s.utm_term_id,
       s.country, s.region_id, s.city_id, s.browser_id, s.os_id,
       s.browser_ver_id, s.os_ver_id, s.language_id, s.hostname_id, s.screen_bucket,
       s.device, s.entry_path, s.exit_path,
       s.pageviews, s.custom, s.duration_ms, s.engagement_ms,
       s.vd_n, s.flags, s.seq, s.seq_engage, s.seq_scroll, s.seq_at
from session_rows s
order by s.site_id, s.country, s.visitor_id, s.start, s.session_id`

// closeCustomRowsSQL can take a further condition on the event e before its
// order.
const closeCustomRowsSQL = `
insert into custom_closed (
  site_id, day, visitor_id, session_id, name_id, path_id, source_id, utm_source_id, utm_medium_id, medium_id,
  campaign_id, utm_content_id, utm_term_id, country, region_id, city_id, browser_id, os_id,
  browser_ver_id, os_ver_id, language_id, hostname_id, screen_bucket,
  device, entry_path, exit_path, props, revenue_micros, revenue_currency,
  event_source_id, event_utm_source_id, event_utm_medium_id,
  event_utm_campaign_id, event_utm_content_id, event_utm_term_id, event_raw_utm_medium_id
)
select c.site_id, $1, c.visitor_id, e.session_id, e.name_id, e.path_id,
       c.source_id, c.utm_source_id, c.utm_medium_id, c.medium_id, c.campaign_id, c.utm_content_id, c.utm_term_id,
       c.country, c.region_id, c.city_id, c.browser_id, c.os_id,
       c.browser_ver_id, c.os_ver_id, c.language_id, c.hostname_id, c.screen_bucket,
       c.device, c.entry_path, c.exit_path, e.props,
       e.revenue_micros, e.revenue_currency,
       e.source_id, e.utm_source_id, e.medium_id, e.campaign_id, e.utm_content_id, e.utm_term_id, e.utm_medium_id
from events e
join sessions_closed c
  on c.site_id = e.site_id and c.session_id = e.session_id and c.day = $1
where e.ts >= $2 and e.ts < $3 and e.site_id = any($4) and e.kind = 1`

const closeCustomSQL = closeCustomRowsSQL + closeCustomOrderSQL

const closeCustomOrderSQL = `
order by c.site_id, e.ts, e.session_id`

const recloseCustomSQL = `
insert into custom_closed (
  site_id, day, visitor_id, session_id, name_id, path_id, source_id, utm_source_id, utm_medium_id, medium_id,
  campaign_id, utm_content_id, utm_term_id, country, region_id, city_id, browser_id, os_id,
  browser_ver_id, os_ver_id, language_id, hostname_id, screen_bucket,
  device, entry_path, exit_path, props, revenue_micros, revenue_currency,
  event_source_id, event_utm_source_id, event_utm_medium_id,
  event_utm_campaign_id, event_utm_content_id, event_utm_term_id, event_raw_utm_medium_id
)
select c.site_id, $1, c.visitor_id, e.session_id, e.name_id, e.path_id,
       c.source_id, c.utm_source_id, c.utm_medium_id, c.medium_id, c.campaign_id, c.utm_content_id, c.utm_term_id,
       c.country, c.region_id, c.city_id, c.browser_id, c.os_id,
       c.browser_ver_id, c.os_ver_id, c.language_id, c.hostname_id, c.screen_bucket,
       c.device, c.entry_path, c.exit_path, e.props,
       e.revenue_micros, e.revenue_currency,
       e.source_id, e.utm_source_id, e.medium_id, e.campaign_id, e.utm_content_id, e.utm_term_id, e.utm_medium_id
from events e
join sessions_closed c
  on c.site_id=e.site_id and c.session_id=e.session_id and c.day=$1
where e.ts >= $3 and e.ts < $4 and e.site_id=any($2) and e.kind=1
order by c.site_id,e.ts,e.session_id`
