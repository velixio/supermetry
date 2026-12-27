package query

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"supermetry/internal/api"
	"supermetry/internal/dict"
	platformgoals "supermetry/internal/platform/goals"
)

func (e *Engine) queryHot(ctx context.Context, req Normalized, part Part) ([]resultRow, error) {
	querySQL, args, err := buildHotSQL(req, part)
	if err != nil {
		return nil, err
	}
	rows, err := e.executeAggregate(ctx, querySQL, args, req.Dimensions, dictionaryIDs)
	if err != nil {
		return nil, fmt.Errorf("query hot tier: %w", err)
	}
	return rows, nil
}

func buildHotSQL(req Normalized, part Part) (string, []any, error) {
	if len(req.Dimensions) == 1 && req.Dimensions[0] == "goal" {
		return buildGoalBreakdownSQL(req, part, tierHot)
	}
	if hasCustomDimension(req.Dimensions) || hasRevenueMetric(req.Metrics) || req.EventAttribution {
		return buildCustomHotSQL(req, part)
	}
	builder := &sqlBuilder{classes: req.classes}
	siteArg := builder.arg(req.SiteID)
	pageDimension := containsAny(req.Dimensions, "page", "path")
	pageFilters, remainingFilters := splitPageFilters(req.Filters)
	specialFilters, otherFilters := splitSpecialFilters(remainingFilters)
	from := "sessions s"
	ctes := make([]string, 0, 3)
	if !part.Until.IsZero() {
		ctes = append(ctes, cutSessionsSQL(builder, siteArg, part))
		from = "cut_sessions s"
	}
	byPage := pageDimension || len(pageFilters) > 0
	scroll := containsMetric(req.Metrics, string(ScrollDepth))
	if byPage || scroll {
		conditions, err := filterConditions(builder, pageFilters, func(string) (string, *dict.Kind, error) {
			return "pe.path_id", dictionaryKind(dict.Path), nil
		})
		if err != nil {
			return "", nil, err
		}
		group := "pe.site_id, pe.session_id"
		selectPath := ""
		if pageDimension {
			selectPath = "pe.path_id, "
			group += ", pe.path_id"
		}
		startArg, endArg := hotEventRangeArgs(builder, part)
		source := "events pe where pe.site_id=" + siteArg + " and " + builder.inClasses("pe") + " and pe.ts>=" + startArg + " and pe.ts<" + endArg
		pageFilter := " filter (where pe.kind=0)"
		engagementFilter := " filter (where pe.kind=2)"
		engagedFilter := "pe.kind=2 and pe.engagement_ms>0"
		scrollSum, scrollN := "0::int8", "0::int8"
		if scroll {
			// Match the closer's page boundaries before filtering paths, including tied timestamps.
			ctes = append(ctes, `page_reports as (
  select pe.site_id, pe.session_id, pe.kind, pe.path_id, pe.engagement_ms, pe.scroll_pct,
         count(*) filter (where pe.kind=0) over (
           partition by pe.site_id, pe.session_id order by pe.ts, pe.kind, pe.path_id rows unbounded preceding
         ) as page
  from `+source+` and pe.kind in (0,2)
), page_depths as (
  select site_id, session_id, max(path_id) filter (where kind=0) as path_id,
         sum(engagement_ms) filter (where kind=2) as engagement_ms,
         max(scroll_pct) filter (where kind=2) as scroll_pct
  from page_reports
  where page>0
  group by site_id, session_id, page
)`)
			source = "page_depths pe where true"
			pageFilter = ""
			engagementFilter = ""
			engagedFilter = "pe.engagement_ms>0"
			scrollSum = "coalesce(sum(pe.scroll_pct) filter (where pe.scroll_pct>0),0)::int8"
			scrollN = "count(*) filter (where pe.scroll_pct>0)::int8"
		}
		engagement, engagedN := "0::int8", "0::int8"
		if containsMetric(req.Metrics, string(EngagementTime)) || containsMetric(req.Metrics, string(TimeOnPage)) {
			engagement = "coalesce(sum(pe.engagement_ms)" + engagementFilter + ",0)::int8"
		}
		if containsMetric(req.Metrics, string(TimeOnPage)) {
			engagedN = "case when count(*) filter (where " + engagedFilter + ")>0 then 1 else 0 end::int8"
		}
		pathIDs := "null::int4[]"
		if byPage && !pageDimension && containsMetric(req.Metrics, string(ExitRate)) {
			pathIDs = "array_agg(distinct pe.path_id)" + pageFilter
		}
		ctes = append(ctes, `page_event_stats as (
  select pe.site_id, pe.session_id, `+selectPath+`
         count(*)`+pageFilter+`::int8 as pageviews,
         `+engagement+` as engagement_ms,
         `+engagedN+` as engaged_n,
         `+scrollSum+` as scroll_sum,
         `+scrollN+` as scroll_n,
         `+pathIDs+` as path_ids
  from `+source+andSQL(conditions)+`
  group by `+group+`
  having count(*)`+pageFilter+`>0
)`)
		join := " join "
		if !byPage {
			join = " left join "
		}
		from += join + "page_event_stats pm on pm.site_id=s.site_id and pm.session_id=s.session_id"
	}

	resolver := func(dimension string) (string, *dict.Kind, error) {
		switch dimension {
		case "page", "path":
			if !byPage {
				return "", nil, fmt.Errorf("page dimension requires event rows")
			}
			return "pm.path_id", dictionaryKind(dict.Path), nil
		case "source":
			return "s.source_id", dictionaryKind(dict.Source), nil
		case "channel":
			return channelSQL("s.source_id", "s.medium_id"), nil, nil
		case "browser":
			return "s.browser_id", dictionaryKind(dict.Browser), nil
		case "browser_version":
			return "s.browser_ver_id", dictionaryKind(dict.BrowserVersion), nil
		case "os":
			return "s.os_id", dictionaryKind(dict.OS), nil
		case "os_version":
			return "s.os_ver_id", dictionaryKind(dict.OSVersion), nil
		case "screen_size":
			return "s.screen_bucket", nil, nil
		case "language":
			return "s.language_id", dictionaryKind(dict.Language), nil
		case "hostname":
			return "s.hostname_id", dictionaryKind(dict.Hostname), nil
		case "entry":
			return "s.entry_path", dictionaryKind(dict.Path), nil
		case "exit":
			return "s.exit_path", dictionaryKind(dict.Path), nil
		case "utm_source":
			return "s.utm_source_id", dictionaryKind(dict.Source), nil
		case "utm_medium":
			return "s.utm_medium_id", dictionaryKind(dict.Medium), nil
		case "utm_campaign":
			return "s.campaign_id", dictionaryKind(dict.Campaign), nil
		case "utm_content":
			return "s.utm_content_id", dictionaryKind(dict.UTMContent), nil
		case "utm_term":
			return "s.utm_term_id", dictionaryKind(dict.UTMTerm), nil
		case "country":
			return "s.country", nil, nil
		case "region":
			return "s.region_id", dictionaryKind(dict.Region), nil
		case "city":
			return "s.city_id", dictionaryKind(dict.City), nil
		case "device":
			return "s.device", nil, nil
		case "time":
			return "s.local_day", nil, nil
		case "hour":
			location := req.SQLZone()
			return "to_char(date_trunc('hour', s.start at time zone " + builder.arg(location) + "), 'YYYY-MM-DD\"T\"HH24:00:00')", nil, nil
		case "weekday":
			return "extract(dow from s.start at time zone " + builder.arg(req.SQLZone()) + ")::int", nil, nil
		case "hour_of_day":
			return "extract(hour from s.start at time zone " + builder.arg(req.SQLZone()) + ")::int", nil, nil
		default:
			return "", nil, dimensionUnavailable(dimension)
		}
	}
	dimensions, err := dimensionExpressions(req.Dimensions, resolver)
	if err != nil {
		return "", nil, err
	}
	conditions, err := filterConditions(builder, otherFilters, resolver)
	if err != nil {
		return "", nil, err
	}
	presentConditions, err := presentDimensionConditions(req.Dimensions, resolver)
	if err != nil {
		return "", nil, err
	}
	conditions = append(conditions, presentConditions...)
	eventStartArg, eventEndArg := "", ""
	if len(specialFilters) > 0 {
		eventStartArg, eventEndArg = hotEventRangeArgs(builder, part)
	}
	specialConditions, err := hotSpecialSemiJoinConditions(builder, specialFilters, req.GoalDefinitions, siteArg, eventStartArg, eventEndArg)
	if err != nil {
		return "", nil, err
	}
	conditions = append(conditions, specialConditions...)
	where := "s.site_id=" + siteArg + " and " + builder.inClasses("s") + " and s.local_day between " + builder.arg(dateParam(part.From)) + "::date and " + builder.arg(dateParam(part.To)) + "::date" + andSQL(conditions)

	pageviews := "s.pageviews"
	engagement := "s.engagement_ms"
	exits := "count(*) filter (where s.pageviews>0)::int8"
	engagedN := "0::int8"
	scrollSum := "0::int8"
	scrollN := "0::int8"
	if scroll {
		scrollSum = "coalesce(pm.scroll_sum,0)"
		scrollN = "coalesce(pm.scroll_n,0)"
	}
	if byPage || scroll {
		engagedN = "coalesce(sum(pm.engaged_n),0)::int8"
	} else if containsMetric(req.Metrics, string(TimeOnPage)) {
		startArg, endArg := hotEventRangeArgs(builder, part)
		ctes = append(ctes, `event_session_stats as (
  select es.site_id, es.session_id,
         case when count(*) filter (where es.engagement_ms>0)>0 then 1 else 0 end::int8 as engaged_n
  from events es
  where es.site_id=`+siteArg+` and `+builder.inClasses("es")+` and es.ts>=`+startArg+` and es.ts<`+endArg+` and es.kind=2
  group by es.site_id, es.session_id
)`)
		from += " left join event_session_stats es on es.site_id=s.site_id and es.session_id=s.session_id"
		engagedN = "coalesce(sum(es.engaged_n),0)::int8"
	}
	if byPage {
		pageviews = "pm.pageviews"
		engagement = "pm.engagement_ms"
		exits = "count(*) filter (where s.exit_path=pm.path_id)::int8"
		if !pageDimension {
			// No page grouping: a session exits "on the filtered pages" when its
			// exit page is one of the pages that matched the filter.
			exits = "count(*) filter (where s.exit_path=any(pm.path_ids))::int8"
		}
	}
	if !byPage && containsAny(req.Dimensions, "entry") {
		exits = "count(*) filter (where s.exit_path=s.entry_path)::int8"
	}
	converted := "0::int8"
	if hasGoalIDFilter(specialFilters) {
		converted = "count(*)::int8"
	} else if hasEventFilter(specialFilters) {
		converted = "count(distinct (s.local_day, s.visitor_id))::int8"
	}
	sums := []string{
		"count(distinct (s.local_day, s.visitor_id))::int8",
		"count(*)::int8",
		"coalesce(sum(" + pageviews + "),0)::int8",
		"count(*) filter (where s.bounce)::int8",
		"coalesce(sum(round(extract(epoch from (s.last-s.start))*1000)),0)::int8",
		"coalesce(sum(" + engagement + "),0)::int8",
		exits,
		engagedN,
		"coalesce(sum(" + scrollSum + "),0)::int8",
		"coalesce(sum(" + scrollN + "),0)::int8",
		"coalesce(sum(s.events),0)::int8",
		converted,
		"0::int8",
		"0::int8",
	}
	querySQL := aggregateSQL(dimensions, sums, from, where)
	if len(ctes) > 0 {
		querySQL = "with " + strings.Join(ctes, ",\n") + " " + querySQL
	}
	return querySQL, builder.args, nil
}

func hotEventRangeArgs(builder *sqlBuilder, part Part) (string, string) {
	end := part.To.AddDate(0, 0, 2)
	if !part.Until.IsZero() {
		end = part.Until
	}
	start := part.From.AddDate(0, 0, -1)
	if part.Since.After(start) {
		start = part.Since
	}
	return builder.arg(start), builder.arg(end)
}

func hotCustomResolver(builder *sqlBuilder, req Normalized) dimensionResolver {
	baseResolver := customResolver("e", builder)
	return func(dimension string) (string, *dict.Kind, error) {
		switch dimension {
		case "browser_version":
			return "s.browser_ver_id", dictionaryKind(dict.BrowserVersion), nil
		case "os_version":
			return "s.os_ver_id", dictionaryKind(dict.OSVersion), nil
		case "screen_size":
			return "s.screen_bucket", nil, nil
		case "language":
			return "s.language_id", dictionaryKind(dict.Language), nil
		case "hostname":
			return "s.hostname_id", dictionaryKind(dict.Hostname), nil
		case "entry":
			return "s.entry_path", dictionaryKind(dict.Path), nil
		case "exit":
			return "s.exit_path", dictionaryKind(dict.Path), nil
		case "time":
			return "e.local_day", nil, nil
		case "hour":
			location := req.SQLZone()
			return "to_char(date_trunc('hour', e.ts at time zone " + builder.arg(location) + "), 'YYYY-MM-DD\"T\"HH24:00:00')", nil, nil
		case "weekday":
			return "extract(dow from e.ts at time zone " + builder.arg(req.SQLZone()) + ")::int", nil, nil
		case "hour_of_day":
			return "extract(hour from e.ts at time zone " + builder.arg(req.SQLZone()) + ")::int", nil, nil
		default:
			return baseResolver(dimension)
		}
	}
}

// hotCustomSessionJoin adds the visits to a query on "events e" that needs them.
func hotCustomSessionJoin(builder *sqlBuilder, req Normalized) string {
	if customQueryNeedsSession(req) {
		return " join sessions s on s.site_id=e.site_id and s.session_id=e.session_id and " + builder.inClasses("s")
	}
	return ""
}

func buildCustomHotSQL(req Normalized, part Part) (string, []any, error) {
	builder := &sqlBuilder{classes: req.classes}
	resolver := hotCustomResolver(builder, req)
	dimensions, err := dimensionExpressions(req.Dimensions, resolver)
	if err != nil {
		return "", nil, err
	}
	conditions, err := customReportConditions(builder, req, resolver, tierHot, part)
	if err != nil {
		return "", nil, err
	}
	presentConditions, err := presentDimensionConditions(req.Dimensions, resolver)
	if err != nil {
		return "", nil, err
	}
	conditions = append(conditions, presentConditions...)
	start, end := hotEventRangeArgs(builder, part)
	where := "e.site_id=" + builder.arg(req.SiteID) + " and " + builder.inClasses("e") + " and e.local_day between " + builder.arg(dateParam(part.From)) + "::date and " + builder.arg(dateParam(part.To)) + "::date and e.ts>=" + start + " and e.ts<" + end + " and e.kind=1" + andSQL(conditions)
	visitors := "count(distinct (e.local_day,e.visitor_id))::int8"
	sums := []string{
		visitors, "count(distinct e.session_id)::int8", "0::int8", "0::int8", "0::int8", "0::int8", "0::int8", "0::int8",
		"0::int8", "0::int8", "count(*)::int8", visitors,
		"least(coalesce(sum(e.revenue_micros),0),9223372036854775807)::int8",
		"count(*) filter (where e.revenue_micros>0)::int8",
	}
	from := "events e" + hotCustomSessionJoin(builder, req)
	if containsDimension(req.Dimensions, "goal") {
		join, err := goalRowsJoin(builder, req, "e")
		if err != nil {
			return "", nil, err
		}
		from, dimensions = from+join, []string{"g.goal_id"}
	}
	return aggregateSQL(dimensions, sums, from, where), builder.args, nil
}

func hotSpecialSemiJoinConditions(builder *sqlBuilder, filters []api.Filter, definitions map[int64]platformgoals.Goal, siteArg, startArg, endArg string) ([]string, error) {
	conditions := make([]string, 0, len(filters))
	for _, filter := range filters {
		var predicate string
		var err error
		switch {
		case filter.Dimension == "goal_id":
			id, parseErr := strconv.ParseInt(filter.Values[0], 10, 64)
			if parseErr != nil {
				return nil, inputError(`invalid filter "goal_id"`)
			}
			goal, ok := definitions[id]
			if !ok {
				return nil, inputError(`invalid filter "goal_id"`)
			}
			predicate, err = hotGoalEventPredicate(builder, goal, "fe")
		case filter.Dimension == "cohort":
			predicate, err = cohortMembership(builder, filter, "fe.profile_id")
		case filter.Dimension == "event" || filter.Dimension == "goal":
			filter.Dimension = "event"
			matches, matchErr := filterConditions(builder, []api.Filter{filter}, func(string) (string, *dict.Kind, error) {
				return "fe.name_id", dictionaryKind(dict.EventName), nil
			})
			err = matchErr
			if err == nil {
				predicate = "fe.kind=1 and " + matches[0]
			}
		case strings.HasPrefix(filter.Dimension, "prop:"):
			key := strings.TrimPrefix(filter.Dimension, "prop:")
			if key == "" {
				return nil, inputError("property filter requires a key")
			}
			keyArg := builder.arg(key)
			predicate, err = textMatch(builder, "fe.props ->> "+keyArg, filter)
			if err == nil {
				predicate = "fe.kind=1 and fe.props ? " + keyArg + " and " + predicate
			}
		case filter.Dimension == "utm_content" || filter.Dimension == "utm_term":
			column, kind := "fe.utm_content_id", dict.UTMContent
			if filter.Dimension == "utm_term" {
				column, kind = "fe.utm_term_id", dict.UTMTerm
			}
			matches, matchErr := filterConditions(builder, []api.Filter{filter}, func(string) (string, *dict.Kind, error) {
				return column, dictionaryKind(kind), nil
			})
			err = matchErr
			if err == nil {
				predicate = matches[0]
			}
		}
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, "s.session_id in (select fe.session_id from events fe where fe.site_id="+siteArg+" and "+builder.inClasses("fe")+" and fe.ts>="+startArg+" and fe.ts<"+endArg+" and "+predicate+")")
	}
	return conditions, nil
}

func customQueryNeedsSession(req Normalized) bool {
	for _, dimension := range req.Dimensions {
		if isSessionOnlyDimension(dimension) {
			return true
		}
	}
	for _, filter := range req.Filters {
		if isSessionOnlyDimension(filter.Dimension) {
			return true
		}
	}
	return false
}

func isSessionOnlyDimension(dimension string) bool {
	switch dimension {
	case "browser_version", "os_version", "screen_size", "language", "hostname", "entry", "exit":
		return true
	default:
		return false
	}
}

func hotSpecialConditions(builder *sqlBuilder, filters []api.Filter, goalDefinitions ...map[int64]platformgoals.Goal) ([]string, error) {
	conditions := make([]string, 0, len(filters))
	var definitions map[int64]platformgoals.Goal
	if len(goalDefinitions) > 0 {
		definitions = goalDefinitions[0]
	}
	for _, filter := range filters {
		switch {
		case filter.Dimension == "goal_id":
			condition, err := goalFilterCondition(builder, filter, tierHot, definitions)
			if err != nil {
				return nil, err
			}
			conditions = append(conditions, condition)
		case filter.Dimension == "cohort":
			member, err := cohortMembership(builder, filter, "ce.profile_id")
			if err != nil {
				return nil, err
			}
			conditions = append(conditions, "exists (select 1 from events ce where ce.site_id=s.site_id and "+builder.inClasses("ce")+" and ce.session_id=s.session_id and "+member+")")
		case filter.Dimension == "event" || filter.Dimension == "goal":
			filter.Dimension = "event"
			matches, err := filterConditions(builder, []api.Filter{filter}, func(string) (string, *dict.Kind, error) {
				return "ce.name_id", dictionaryKind(dict.EventName), nil
			})
			if err != nil {
				return nil, err
			}
			conditions = append(conditions, "exists (select 1 from events ce where ce.site_id=s.site_id and "+builder.inClasses("ce")+" and ce.session_id=s.session_id and ce.kind=1 and "+matches[0]+")")
		case strings.HasPrefix(filter.Dimension, "prop:"):
			key := strings.TrimPrefix(filter.Dimension, "prop:")
			if key == "" {
				return nil, inputError("property filter requires a key")
			}
			keyArg := builder.arg(key)
			match, err := textMatch(builder, "ce.props ->> "+keyArg, filter)
			if err != nil {
				return nil, err
			}
			conditions = append(conditions, "exists (select 1 from events ce where ce.site_id=s.site_id and "+builder.inClasses("ce")+" and ce.session_id=s.session_id and ce.kind=1 and ce.props ? "+keyArg+" and "+match+")")
		case filter.Dimension == "utm_content" || filter.Dimension == "utm_term":
			column, kind := "ce.utm_content_id", dict.UTMContent
			if filter.Dimension == "utm_term" {
				column, kind = "ce.utm_term_id", dict.UTMTerm
			}
			matches, err := filterConditions(builder, []api.Filter{filter}, func(string) (string, *dict.Kind, error) {
				return column, dictionaryKind(kind), nil
			})
			if err != nil {
				return nil, err
			}
			conditions = append(conditions, "exists (select 1 from events ce where ce.site_id=s.site_id and "+builder.inClasses("ce")+" and ce.session_id=s.session_id and "+matches[0]+")")
		}
	}
	return conditions, nil
}
