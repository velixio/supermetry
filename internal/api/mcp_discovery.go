package api

import (
	"encoding/json"
	"net/http"

	"time"

	"supermetry/internal/sites"
)

var mcpDiscoveryToolNames = map[string]bool{
	"get_connection_info": true, "get_site_context": true, "get_metric_definitions": true,
}

func mcpDiscoveryTools() []MCPTool {
	empty := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{}}
	return []MCPTool{
		{Name: "get_connection_info", Description: "Check the authenticated connection, expiration, site access mode and tools available to this credential. Use list_sites for accessible projects.", InputSchema: empty},
		{Name: "get_site_context", Description: "Check project kind, timezone and local reporting dates before querying. last_complete_day is the previous calendar day, not a freshness guarantee. retention_days is the configured retention (0 means unlimited), not actual coverage.", InputSchema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"site"},
			"properties": map[string]any{"site": map[string]any{"type": "integer", "minimum": 1}},
		}},
		{Name: "get_metric_definitions", Description: "Explain web analytics metrics and units. Use full-query totals, not sums of daily visitors or averages of rates. A zero denominator produces zero, not evidence of performance.", InputSchema: empty},
	}
}

func (h *mcpHandler) runDiscoveryTool(r *http.Request, name string, arguments json.RawMessage) (any, error) {
	if name == "get_site_context" {
		var in struct {
			Site int32 `json:"site"`
		}
		if decodeMCPParams(arguments, &in) != nil || in.Site < 1 {
			return nil, invalidMCPParams{detail: "provide a positive site ID from list_sites"}
		}
		if err := requireSite(r, in.Site); err != nil {
			return nil, err
		}
		site, err := mcpSite(r, in.Site)
		if err != nil {
			return nil, err
		}
		today, _, err := mcpPeriodRange(Today, site.TZ, h.clock())
		if err != nil {
			return nil, err
		}
		kind := site.Kind
		if kind == "" {
			kind = sites.KindWeb
		}
		return map[string]any{
			"site": in.Site, "kind": kind, "timezone": site.TZ.String(), "retention_days": int(site.Retention),
			"today": today.Format(time.DateOnly), "last_complete_day": today.AddDate(0, 0, -1).Format(time.DateOnly),
		}, nil
	}
	if err := requireMCPScopes(r); err != nil {
		return nil, err
	}
	if decodeMCPParams(arguments, &struct{}{}) != nil {
		return nil, invalidMCPParams{detail: "this tool takes no arguments"}
	}
	switch name {
	case "get_connection_info":
		p, _ := r.Context().Value(principalContextKey{}).(Principal)
		access := "all"
		if !p.AllSites && p.SiteIDs != nil {
			access = "selected"
		}
		var expires *time.Time
		if p.KeyExpiresAt != nil {
			utc := p.KeyExpiresAt.UTC()
			expires = &utc
		}
		var names []string
		for _, tool := range h.visibleMCPTools(r) {
			names = append(names, tool.Name)
		}
		return map[string]any{
			"status": "connected", "read_only": true, "mcp_only": p.mcpOnly(), "expires_at": expires,
			"tools": names, "site_access": access,
		}, nil
	case "get_metric_definitions":
		return map[string]any{"metrics": mcpMetricDefinitions}, nil
	default:
		return nil, invalidMCPParams{detail: "unknown discovery tool"}
	}
}

type mcpMetricDefinition struct {
	Unit       string `json:"unit"`
	Definition string `json:"definition"`
}

// Match the calculations in query.Metric.Final. Rates are already scaled by 100.
var mcpMetricDefinitions = map[string]mcpMetricDefinition{
	"visitors":        {"count", "Visitors counted for the query under the site's tracking mode. Use the returned total, not a sum of rows."},
	"visits":          {"count", "Visits (sessions). A visitor can have multiple visits."},
	"pageviews":       {"count", "Page views, including repeat views."},
	"views_per_visit": {"ratio", "Page views divided by visits."},
	"bounce_rate":     {"percent", "Bounces divided by visits, multiplied by 100."},
	"visit_duration":  {"seconds", "Mean duration per visit."},
	"engagement_time": {"seconds", "Total engagement time divided by visits."},
	"scroll_depth":    {"percent", "Mean scroll depth across recorded scroll measurements."},
	"events":          {"count", "Recorded events matching the query."},
	"conversions":     {"count", "Conversions matching the query's goal and filters."},
	"conversion_rate": {"percent", "Conversions divided by visitors, multiplied by 100."},
}

func mcpMetricUnit(metric string) string {
	return mcpMetricDefinitions[metric].Unit
}
