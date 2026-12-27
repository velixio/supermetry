package session

// PageReportsSQL numbers pageviews in page_events, then attaches each report to
// the latest view of its path. Navigation can send both paths in one millisecond.
// Reports without a path, or without a view of it, belong to the latest view.
const PageReportsSQL = `numbered_pages as (
  select page_events.*,
         count(*) filter (where kind=0) over (
           partition by site_id, session_id order by ts, kind, path_id, in_session rows unbounded preceding
         ) as page_number
  from page_events
), page_reports as (
  select numbered_pages.*,
         case when path_id=0 or kind=0 then page_number else
           coalesce(max(page_number) filter (where kind=0) over (
             partition by site_id, session_id, path_id order by ts, kind, in_session rows unbounded preceding
           ), page_number)
         end as page
  from numbered_pages
)`
