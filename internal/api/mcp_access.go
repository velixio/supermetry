package api

import (
	"errors"
	"net/http"
	"slices"

	"supermetry/internal/privacy"
)

func (p Principal) mcpOnly() bool {
	// A wildcard grants capabilities but does not impose a restriction.
	return slices.Contains(p.Scopes, "mcp:only")
}

func mcpToolAllowed(r *http.Request, name string) bool {
	p, ok := r.Context().Value(principalContextKey{}).(Principal)
	if !ok {
		return false
	}
	if !p.mcpOnly() {
		return true
	}
	switch name {
	case "get_connection_info", "get_metric_definitions", "get_site_context", "list_sites", "get_summary", "get_timeseries", "get_breakdown", "list_goals", "run_funnel":
		return true
	case "get_realtime":
		return p.hasScope("mcp:realtime")
	case "search_logs", "get_trace_logs":
		return p.hasScope("mcp:logs")
	case "get_app_overview", "list_app_issues", "get_app_issue", "search_app_events", "get_app_compatibility",
		"get_release_health", "compare_releases", "find_regression_release", "list_app_releases", "get_issue_timeline", "get_issue_impact",
		"get_performance_overview", "list_slow_transactions", "get_transaction", "get_trace",
		"get_product_overview", "get_active_users", "get_retention", "get_funnel", "get_event_breakdown", "get_user_journey":
		return p.hasScope("mcp:app")
	default:
		return false
	}
}

func (h *mcpHandler) visibleMCPTools(r *http.Request) []MCPTool {
	out := make([]MCPTool, 0, len(h.tools))
	for _, tool := range h.tools {
		if h.deps.TrackingMode != privacy.Identified {
			switch tool.Name {
			case "list_goals", "run_funnel", "get_realtime", "get_retention", "get_funnel", "get_user_journey":
				continue
			}
		}
		if mcpToolAllowed(r, tool.Name) {
			out = append(out, tool)
		}
	}
	return out
}

// Keep settings such as IP exclusions out of project discovery.
func mcpSiteList(result any) (any, error) {
	page, ok := result.(map[string]any)
	if !ok {
		return nil, errors.New("invalid sites response")
	}
	rows, ok := page["data"].([]any)
	if !ok && page["data"] != nil {
		return nil, errors.New("invalid site list")
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		site, ok := row.(map[string]any)
		if !ok {
			return nil, errors.New("invalid site")
		}
		item := map[string]any{}
		for _, field := range []string{"id", "public_id", "name", "slug", "kind", "timezone", "retention_days"} {
			if v, ok := site[field]; ok {
				item[field] = v
			}
		}
		out = append(out, item)
	}
	return map[string]any{"data": out, "next_cursor": page["next_cursor"]}, nil
}

func validateMCPDimensions(q QueryRequest) error {
	for _, metric := range q.Metrics {
		if mcpMetricUnit(string(metric)) == "" {
			return invalidMCPParams{detail: "choose a metric from get_metric_definitions"}
		}
	}
	// New dimensions in the query engine must be reviewed before they
	// become available to dedicated keys.
	if q.Dimensions != nil {
		for _, dim := range *q.Dimensions {
			if !slices.Contains(mcpBreakdownDimensions, dim) {
				return invalidMCPParams{detail: "choose a dimension listed by get_breakdown"}
			}
		}
	}
	if q.Filters != nil {
		for _, filter := range *q.Filters {
			if filter.Dimension != "goal_id" && filter.Dimension != "cohort" && !slices.Contains(mcpBreakdownDimensions, filter.Dimension) {
				return invalidMCPParams{detail: "choose a listed breakdown dimension, goal_id or cohort for filters"}
			}
		}
	}
	return nil
}
