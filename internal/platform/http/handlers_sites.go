package platformhttp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/demo"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/privacy"
	"supermetry/internal/querylimit"
	"supermetry/internal/refusedhosts"
	coresites "supermetry/internal/sites"
	"supermetry/internal/tracker"
)

type siteResponse struct {
	TrackingPolicy        trackingPolicyResponse         `json:"tracking_policy"`
	ID                    int32                          `json:"id"`
	OrgID                 int64                          `json:"org_id"`
	PublicID              string                         `json:"public_id"`
	Kind                  string                         `json:"kind"`
	Slug                  string                         `json:"slug"`
	Name                  string                         `json:"name"`
	Timezone              string                         `json:"timezone"`
	RetentionDays         int                            `json:"retention_days"`
	AllowedHosts          []string                       `json:"allowed_hosts"`
	ExcludeIPs            []string                       `json:"exclude_ips"`
	ExcludePaths          []string                       `json:"exclude_paths"`
	ExcludeCountries      []string                       `json:"exclude_countries"`
	Tracker               coresites.TrackerSettings      `json:"tracker"`
	TrackerURL            string                         `json:"tracker_url"`
	ProfilesEnabled       bool                           `json:"profiles_enabled"`
	HeatmapsEnabled       bool                           `json:"heatmaps_enabled"`
	RespectPrivacySignals bool                           `json:"respect_privacy_signals"`
	StrictOrigin          bool                           `json:"strict_origin"`
	BlockedReferrers      []string                       `json:"blocked_referrers"`
	IconURL               string                         `json:"icon_url"`
	RevenueCurrency       string                         `json:"revenue_currency,omitempty"`
	RevenueCurrencyState  coresites.RevenueCurrencyState `json:"revenue_currency_state"`
	InstallStatus         coresites.InstallStatus        `json:"install_status"`
	HasCompletedImport    *bool                          `json:"has_completed_import,omitempty"`
	LastSeenAt            *time.Time                     `json:"last_seen_at"`
	IsDemo                *bool                          `json:"is_demo,omitempty"`
	DemoReady             *bool                          `json:"demo_ready,omitempty"`
	DemoFailed            *bool                          `json:"demo_failed,omitempty"`
	DemoExpiresAt         *time.Time                     `json:"demo_expires_at,omitempty"`
	detailResponse
}

// detailResponse says what the project keeps of the days after its retention period. Without a
// value of DetailRetention the server could not read it.
type detailResponse struct {
	DetailRetention string `json:"detail_retention,omitempty"`
	// DetailRemovalStartsAt is when the first details can be removed, after somebody has chosen
	// that or a shorter period. DetailAvailableFrom is the first day after those with totals only.
	DetailRemovalStartsAt *time.Time `json:"detail_removal_starts_at,omitempty"`
	DetailAvailableFrom   *string    `json:"detail_available_from,omitempty"`
}

// detailColumns are for a query with the table sites as s, and detailRow for what it returns.
// Each marked day has a row in detail_removal_day.
const detailColumns = `s.detail_retention,s.detail_removal_since,s.retention_class,
	(select to_char(max(day)+1,'YYYY-MM-DD') from detail_removal_day where site_id=s.id)`

type detailRow struct {
	detailResponse
	since *time.Time
	days  int
}

func (d *detailRow) targets() []any {
	return []any{&d.DetailRetention, &d.since, &d.days, &d.DetailAvailableFrom}
}

func (d *detailRow) response() detailResponse {
	response := d.detailResponse
	response.DetailRemovalStartsAt = sitesvc.RemovalStarts(d.DetailRetention, d.days, d.since)
	return response
}

func (h *handler) listSites(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.resourcePrincipal(w, r)
	if !ok {
		return
	}
	limit, valid := parseLimit(r)
	if !valid {
		writeProblem(w, http.StatusBadRequest, "Bad request", "limit must be between 1 and 100")
		return
	}
	if h.deps.Store != nil {
		result, next, err := h.listStoredSites(r, principal, limit)
		if errors.Is(err, errInvalidSiteCursor) {
			writeProblem(w, http.StatusBadRequest, "Bad request", "cursor is invalid")
			return
		}
		if err != nil {
			serviceError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": result, "next_cursor": nullableCursor(next)})
		return
	}
	if lister, ok := h.deps.Mutations.(interface {
		ListSites(context.Context, authz.Principal, string, int) ([]coresites.Site, string, error)
	}); ok {
		sites, next, err := lister.ListSites(r.Context(), principal, r.URL.Query().Get("cursor"), limit)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, "Bad request", "cursor or limit is invalid")
			return
		}
		result := make([]siteResponse, 0, len(sites))
		for _, site := range sites {
			result = append(result, h.responseSite(r, site))
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": result, "next_cursor": nullableCursor(next)})
		return
	}
	result := make([]siteResponse, 0, limit)
	if h.deps.Sites != nil {
		for _, site := range h.deps.Sites.All() {
			if site.OrgID == principal.OrgID && allowsSite(principal.SiteIDs, site.ID) &&
				(authz.Can(principal, authz.ActionStatsRead, site.ID) || authz.Can(principal, authz.ActionSiteEdit, site.ID)) {
				result = append(result, h.responseSite(r, site))
				if len(result) == limit {
					break
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": result, "next_cursor": nil})
}

type siteCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        int32     `json:"id"`
}

var errInvalidSiteCursor = errors.New("invalid site cursor")

func (h *handler) listStoredSites(r *http.Request, principal authz.Principal, limit int) ([]siteResponse, string, error) {
	cursor, hasCursor, err := decodeSiteCursor(r.URL.Query().Get("cursor"))
	if err != nil {
		return nil, "", err
	}
	query := `select id,org_id,public_id,kind,slug,name,allowed_hosts,timezone,retention_class,
		coalesce(settings->'exclude_ips','[]'::jsonb),coalesce(settings->'exclude_paths','[]'::jsonb),
		coalesce(settings->'exclude_countries','[]'::jsonb),coalesce(settings->'tracker','{}'::jsonb),
		coalesce(settings->'profiles_enabled'='true'::jsonb,false),
		coalesce(settings->'heatmaps_enabled'='true'::jsonb,false),
		coalesce(settings->'respect_privacy_signals'='true'::jsonb,true),
		coalesce(settings->'strict_origin'='true'::jsonb,false),coalesce(settings->'blocked_referrers','[]'::jsonb),
		coalesce(settings->>'icon_url',''),coalesce(revenue_currency::text,''),revenue_currency_state,
		is_demo,demo_seeded_at is not null,settings ? 'demo_seed_failed_at',coalesce(demo_started_at,created_at),
		(select last_event_at from site_last_event where site_id=s.id),created_at,` + detailColumns + `
		from sites s where org_id=$1 and deleted_at is null and ($2::integer[] is null or id=any($2))
		order by created_at,id limit $3`
	args := []any{principal.OrgID, principal.SiteIDs, limit + 1}
	if hasCursor {
		query = `select id,org_id,public_id,kind,slug,name,allowed_hosts,timezone,retention_class,
			coalesce(settings->'exclude_ips','[]'::jsonb),coalesce(settings->'exclude_paths','[]'::jsonb),
			coalesce(settings->'exclude_countries','[]'::jsonb),coalesce(settings->'tracker','{}'::jsonb),
			coalesce(settings->'profiles_enabled'='true'::jsonb,false),
			coalesce(settings->'heatmaps_enabled'='true'::jsonb,false),
			coalesce(settings->'respect_privacy_signals'='true'::jsonb,true),
			coalesce(settings->'strict_origin'='true'::jsonb,false),coalesce(settings->'blocked_referrers','[]'::jsonb),
			coalesce(settings->>'icon_url',''),coalesce(revenue_currency::text,''),revenue_currency_state,
			is_demo,demo_seeded_at is not null,settings ? 'demo_seed_failed_at',coalesce(demo_started_at,created_at),
			(select last_event_at from site_last_event where site_id=s.id),created_at,` + detailColumns + `
			from sites s where org_id=$1 and deleted_at is null and ($2::integer[] is null or id=any($2))
			and (created_at,id)>($3,$4) order by created_at,id limit $5`
		args = []any{principal.OrgID, principal.SiteIDs, cursor.CreatedAt, cursor.ID, limit + 1}
	}
	rows, err := h.deps.Store.Pool.Query(r.Context(), query, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	type row struct {
		response  siteResponse
		createdAt time.Time
	}
	items := make([]row, 0, limit+1)
	search := coresites.NewEventSearch()
	for rows.Next() {
		var item row
		var timezone string
		var retention int16
		var trackerRaw []byte
		var isDemo, demoReady, demoFailed bool
		var demoStartedAt *time.Time
		var details detailRow
		if err := rows.Scan(append([]any{&item.response.ID, &item.response.OrgID, &item.response.PublicID, &item.response.Kind, &item.response.Slug, &item.response.Name,
			&item.response.AllowedHosts, &timezone, &retention, &item.response.ExcludeIPs,
			&item.response.ExcludePaths, &item.response.ExcludeCountries, &trackerRaw,
			&item.response.ProfilesEnabled, &item.response.HeatmapsEnabled,
			&item.response.RespectPrivacySignals,
			&item.response.StrictOrigin, &item.response.BlockedReferrers,
			&item.response.IconURL, &item.response.RevenueCurrency, &item.response.RevenueCurrencyState,
			&isDemo, &demoReady, &demoFailed, &demoStartedAt, &item.response.LastSeenAt, &item.createdAt}, details.targets()...)...); err != nil {
			return nil, "", err
		}
		item.response.detailResponse = details.response()
		item.response.Timezone = timezone
		item.response.RetentionDays = int(db.RetentionClass(retention))
		if item.response.LastSeenAt == nil {
			item.response.LastSeenAt, err = coresites.LastEventAt(r.Context(), h.deps.Store.Pool, item.response.ID, db.RetentionClass(retention), search)
			if err != nil {
				return nil, "", err
			}
		}
		tracker := sitesvc.ParseStoredTracker(item.response.ID, trackerRaw)
		item.response.Tracker = tracker.Resolve(item.response.HeatmapsEnabled)
		item.response.TrackerURL = h.trackerURL(item.response.PublicID)
		item.response.InstallStatus = coresites.InstallStatusAt(item.response.LastSeenAt, h.deps.Now())
		if !strings.HasPrefix(r.URL.Path, "/api/public/v1/") {
			item.response.IsDemo = boolPointer(isDemo)
			item.response.DemoReady = boolPointer(demoReady)
			item.response.DemoFailed = boolPointer(demoFailed)
			if isDemo && demoStartedAt != nil {
				expiresAt := demoStartedAt.Add(demo.DemoLifetime)
				item.response.DemoExpiresAt = &expiresAt
			}
		}
		if !authz.Can(principal, authz.ActionStatsRead, item.response.ID) && !authz.Can(principal, authz.ActionSiteEdit, item.response.ID) {
			continue
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > limit {
		last := items[limit-1]
		next = encodeSiteCursor(siteCursor{CreatedAt: last.createdAt, ID: last.response.ID})
		items = items[:limit]
	}
	result := make([]siteResponse, len(items))
	for index := range items {
		result[index] = items[index].response
		result[index].TrackingPolicy = h.trackingPolicy(result[index].ProfilesEnabled)
	}
	return result, next, nil
}

func encodeSiteCursor(cursor siteCursor) string {
	encoded, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeSiteCursor(value string) (siteCursor, bool, error) {
	if value == "" {
		return siteCursor{}, false, nil
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return siteCursor{}, false, errInvalidSiteCursor
	}
	var cursor siteCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || cursor.CreatedAt.IsZero() || cursor.ID <= 0 {
		return siteCursor{}, false, errInvalidSiteCursor
	}
	return cursor, true, nil
}

func (s Services) ListSites(ctx context.Context, principal authz.Principal, cursor string, limit int) ([]coresites.Site, string, error) {
	if s.Sites == nil {
		return nil, "", errors.New("site service is unavailable")
	}
	return s.Sites.List(ctx, principal, cursor, limit)
}

func (h *handler) createSite(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.resourcePrincipal(w, r)
	if !ok {
		return
	}
	if !authz.Can(principal, authz.ActionSiteCreate, 0) {
		writeProblem(w, http.StatusForbidden, "Forbidden", "the principal cannot create sites")
		return
	}
	var request CreateSiteRequest
	if !decodeJSON(w, r, &request) {
		return
	}
	if h.deps.Mutations == nil {
		unavailable(w, "site")
		return
	}
	site, err := h.deps.Mutations.CreateSite(r.Context(), principal, request)
	if err != nil {
		serviceError(w, err)
		return
	}
	response := h.responseSite(r, site)
	if response.Name == "" {
		response.Name = request.Name
	}
	h.startIconDiscovery(principal, site.ID)
	writeJSON(w, http.StatusCreated, response)
}

func (h *handler) getSite(w http.ResponseWriter, r *http.Request) {
	roles := []authz.Role{authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer}
	if !strings.HasPrefix(r.URL.Path, "/api/public/v1/") {
		_, site, ok := h.sitePrincipal(w, r, authz.ActionStatsRead, roles...)
		if ok {
			writeJSON(w, http.StatusOK, h.responseSite(r, site))
		}
		return
	}
	principal, ok := h.principal(w, r)
	if !ok {
		return
	}
	siteID, err := parseInt32(r.PathValue("site"))
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "site must be a positive integer")
		return
	}
	_, site, ok := h.visibleSite(w, principal, siteID)
	if !ok {
		return
	}
	if principal.Role != authz.RoleKey ||
		(!authz.Can(principal, authz.ActionStatsRead, siteID) && !authz.Can(principal, authz.ActionSiteEdit, siteID)) {
		writeProblem(w, http.StatusForbidden, "Forbidden", "the principal cannot perform this action")
		return
	}
	writeJSON(w, http.StatusOK, h.responseSite(r, site))
}

func (h *handler) updateSite(w http.ResponseWriter, r *http.Request) {
	roles := []authz.Role{authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer}
	if strings.HasPrefix(r.URL.Path, "/api/public/v1/") {
		roles = []authz.Role{authz.RoleKey}
	}
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionSiteEdit, roles...)
	if !ok {
		return
	}
	var request struct {
		Name                  *string         `json:"name"`
		Hosts                 *[]string       `json:"hosts"`
		Timezone              *string         `json:"timezone"`
		RetentionDays         *int            `json:"retention_days"`
		ExcludeIPs            *[]string       `json:"exclude_ips"`
		ExcludePaths          *[]string       `json:"exclude_paths"`
		ExcludeCountries      *[]string       `json:"exclude_countries"`
		Tracker               json.RawMessage `json:"tracker"`
		ProfilesEnabled       *bool           `json:"profiles_enabled"`
		HeatmapsEnabled       *bool           `json:"heatmaps_enabled"`
		RespectPrivacySignals *bool           `json:"respect_privacy_signals"`
		StrictOrigin          *bool           `json:"strict_origin"`
		BlockedReferrers      *[]string       `json:"blocked_referrers"`
		RevenueCurrency       *string         `json:"revenue_currency"`
		IsDemo                *bool           `json:"is_demo"`
		Slug                  *string         `json:"slug"`
		DetailRetention       *string         `json:"detail_retention"`
		ConfirmDetailRemoval  bool            `json:"confirm_detail_removal"`
		SeenRetentionDays     *int            `json:"seen_retention_days"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.ProfilesEnabled != nil && principal.Role != authz.RoleOwner && principal.Role != authz.RoleAdmin {
		writeProblem(w, http.StatusForbidden, "Forbidden", "only owners and admins can change profiles")
		return
	}
	if request.RevenueCurrency != nil && principal.Role != authz.RoleOwner && principal.Role != authz.RoleAdmin {
		writeProblem(w, http.StatusForbidden, "Forbidden", "only owners and admins can set the permanent revenue currency")
		return
	}
	if request.ProfilesEnabled != nil && *request.ProfilesEnabled && h.deps.TrackingMode != privacy.Identified {
		writeProblem(w, http.StatusConflict, "Conflict", "profiles require SUPERMETRY_TRACKING_MODE=identified")
		return
	}
	if (request.Tracker != nil || request.ExcludeCountries != nil || request.StrictOrigin != nil || request.BlockedReferrers != nil) && principal.Role != authz.RoleOwner && principal.Role != authz.RoleAdmin {
		writeProblem(w, http.StatusForbidden, "Forbidden", "only owners and admins can change tracker settings and country exclusions")
		return
	}
	var tracker *coresites.TrackerSettingsInput
	if request.Tracker != nil {
		if len(request.Tracker) == 0 || request.Tracker[0] != '{' {
			writeProblem(w, http.StatusBadRequest, "Bad request", "tracker must be a JSON object of booleans")
			return
		}
		parsed, err := coresites.ParseTrackerSettings(request.Tracker)
		if err != nil {
			writeProblem(w, http.StatusBadRequest, "Bad request", "tracker settings are invalid")
			return
		}
		tracker = &parsed
	}
	if h.deps.Mutations == nil {
		unavailable(w, "site")
		return
	}
	patch := sitesvc.SitePatch{
		Name: request.Name, Hosts: request.Hosts, TZ: request.Timezone, RetentionDays: request.RetentionDays,
		ExcludeIPs: request.ExcludeIPs, ExcludePaths: request.ExcludePaths,
		ExcludeCountries: request.ExcludeCountries, Tracker: tracker,
		ProfilesEnabled: request.ProfilesEnabled, HeatmapsEnabled: request.HeatmapsEnabled,
		RespectPrivacySignals: request.RespectPrivacySignals,
		StrictOrigin:          request.StrictOrigin,
		BlockedReferrers:      request.BlockedReferrers,
		RevenueCurrency:       request.RevenueCurrency,
		Slug:                  request.Slug,
		DetailRetention:       request.DetailRetention,
		Confirmed:             sitesvc.Confirmation{Removal: request.ConfirmDetailRemoval, SeenDays: request.SeenRetentionDays},
	}
	updated, err := h.deps.Mutations.UpdateSite(r.Context(), principal, site.ID, patch)
	if errors.Is(err, sitesvc.ErrRecentSignIn) {
		if !h.requireRecentAuth(w, r, principal) {
			return
		}
		patch.RecentSignIn = true
		updated, err = h.deps.Mutations.UpdateSite(r.Context(), principal, site.ID, patch)
	}
	if err != nil {
		serviceError(w, err)
		return
	}
	response := h.responseSite(r, updated)
	if response.Name == "" && request.Name != nil {
		response.Name = *request.Name
	}
	writeJSON(w, http.StatusOK, response)
}

func (h *handler) deleteSite(w http.ResponseWriter, r *http.Request) {
	roles := []authz.Role{authz.RoleOwner, authz.RoleAdmin}
	if strings.HasPrefix(r.URL.Path, "/api/public/v1/") {
		roles = []authz.Role{authz.RoleKey}
	}
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionSiteDelete, roles...)
	if !ok || !h.requireRecentAuth(w, r, principal) {
		return
	}
	if h.deps.Mutations == nil {
		unavailable(w, "site")
		return
	}
	if err := h.deps.Mutations.DeleteSite(r.Context(), principal, site.ID); err != nil {
		serviceError(w, err)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/public/v1/") {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if h.deps.Store == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	response, err := h.deletedSiteResult(r.Context(), principal.OrgID, site.ID)
	if err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (response *siteResponse) lookupActivity(ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, time.Second) // with the wait for a connection
	defer cancel()
	_ = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		app := response.Kind == coresites.KindApp
		// Each statement ends before the context does, which would close the connection.
		limit := func(statements time.Duration) error {
			deadline, _ := ctx.Deadline()
			left := time.Until(deadline) - 100*time.Millisecond
			if left <= 0 {
				return context.DeadlineExceeded
			}
			return querylimit.SetTimeout(ctx, tx, left/statements)
		}
		statements := time.Duration(1)
		if app {
			statements = 2 // leaves time for the app event even if the imports table is locked
		}
		if err := limit(statements); err != nil {
			return err
		}
		if app {
			if _, err := tx.Exec(ctx, "savepoint before_import"); err != nil {
				return err
			}
		}
		var imported bool
		err := tx.QueryRow(ctx, `select exists(select 1 from imports where site_id=$1 and status='completed')`, response.ID).Scan(&imported)
		if err == nil {
			response.HasCompletedImport = &imported
		}
		if !app {
			return err
		}
		if err != nil {
			if _, err := tx.Exec(ctx, "rollback to savepoint before_import"); err != nil {
				return err
			}
		}
		if err := limit(1); err != nil {
			return err
		}
		var last *time.Time
		if err := tx.QueryRow(ctx, `
			select (select max(e.ts) from app_events e where e.site_id=s.id
			        and e.ts >= coalesce($2::timestamptz - nullif(s.retention_class,0) * interval '24 hours', '-infinity'))
			from sites s where s.id=$1`, response.ID, now).Scan(&last); err != nil {
			return err
		}
		if last != nil && (response.LastSeenAt == nil || last.After(*response.LastSeenAt)) {
			response.LastSeenAt = last
		}
		return nil
	})
}

func (h *handler) responseSite(r *http.Request, site coresites.Site) siteResponse {
	timezone := ""
	if site.TZ != nil {
		timezone = site.TZ.String()
	}
	response := siteResponse{
		TrackingPolicy: h.trackingPolicy(site.ProfilesEnabled),
		ID:             site.ID, OrgID: site.OrgID, PublicID: site.PublicID, Kind: site.Kind, Slug: site.Slug, Timezone: timezone,
		RetentionDays: int(site.Retention), AllowedHosts: append([]string{}, site.AllowedHosts...),
		ExcludeIPs: append([]string{}, site.Exclusions.IPRules...), ExcludePaths: append([]string{}, site.Exclusions.PathRules...),
		ExcludeCountries: append([]string{}, site.Exclusions.CountryRules...),
		Tracker:          site.Tracker.Resolve(site.HeatmapsEnabled), TrackerURL: h.trackerURL(site.PublicID),
		ProfilesEnabled:       site.ProfilesEnabled,
		HeatmapsEnabled:       site.HeatmapsEnabled,
		RespectPrivacySignals: site.RespectPrivacySignals,
		StrictOrigin:          site.StrictOrigin,
		BlockedReferrers:      append([]string{}, site.BlockedReferrers...),
		IconURL:               site.IconURL,
		RevenueCurrency:       site.RevenueCurrency,
		RevenueCurrencyState:  site.RevenueCurrencyState,
		InstallStatus:         coresites.InstallWaiting,
	}
	if !strings.HasPrefix(r.URL.Path, "/api/public/v1/") {
		response.IsDemo = boolPointer(site.Demo)
		response.DemoReady = boolPointer(false)
		response.DemoFailed = boolPointer(false)
	}
	if h.deps.Store != nil {
		var isDemo, demoReady, demoFailed bool
		var demoStartedAt *time.Time
		var details detailRow
		now := h.deps.Now().UTC()
		_ = h.deps.Store.Pool.QueryRow(r.Context(), `
			select s.name,coalesce(s.settings->>'icon_url',''),s.is_demo,s.demo_seeded_at is not null,
			       s.settings ? 'demo_seed_failed_at',coalesce(s.demo_started_at,s.created_at),
			       (select last_event_at from site_last_event where site_id=s.id),`+detailColumns+`
			from sites s where s.id=$1 and s.org_id=$2 and s.deleted_at is null`, site.ID, site.OrgID).
			Scan(append([]any{&response.Name, &response.IconURL, &isDemo, &demoReady, &demoFailed, &demoStartedAt, &response.LastSeenAt}, details.targets()...)...)
		response.detailResponse = details.response()
		response.lookupActivity(r.Context(), h.deps.Store.Pool, now)
		if response.LastSeenAt == nil {
			response.LastSeenAt, _ = coresites.LastEventAt(r.Context(), h.deps.Store.Pool, site.ID, site.Retention, coresites.NewEventSearch())
		}
		response.InstallStatus = coresites.InstallStatusAt(response.LastSeenAt, now)
		if !strings.HasPrefix(r.URL.Path, "/api/public/v1/") {
			response.IsDemo = boolPointer(isDemo)
			response.DemoReady = boolPointer(demoReady)
			response.DemoFailed = boolPointer(demoFailed)
			if isDemo && demoStartedAt != nil {
				expiresAt := demoStartedAt.Add(demo.DemoLifetime)
				response.DemoExpiresAt = &expiresAt
			}
		}
	}
	return response
}

func boolPointer(value bool) *bool { return &value }

func (h *handler) trackerURL(publicID string) string {
	return strings.TrimRight(h.deps.BaseURL, "/") + tracker.SitePath(h.deps.TrackerPath, publicID)
}

func (h *handler) startIconDiscovery(principal authz.Principal, siteID int32) {
	service, ok := h.deps.Mutations.(siteIconMutationService)
	if !ok {
		return
	}
	select {
	case h.iconDiscoveries <- struct{}{}:
	default:
		slog.Debug("site icon discovery skipped; capacity reached", "site_id", siteID)
		return
	}
	h.iconDiscoveryWG.Add(1)
	go func() {
		defer h.iconDiscoveryWG.Done()
		defer func() { <-h.iconDiscoveries }()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := service.RefreshSiteIcon(ctx, principal, siteID); err != nil {
			slog.Warn("site icon discovery failed", "site_id", siteID, "error", err)
		}
	}()
}

func (h *handler) refetchSiteIcon(w http.ResponseWriter, r *http.Request) {
	roles := []authz.Role{authz.RoleOwner, authz.RoleAdmin}
	principal, site, ok := h.sitePrincipal(w, r, authz.ActionSiteEdit, roles...)
	if !ok {
		return
	}
	service, ok := h.deps.Mutations.(siteIconMutationService)
	if !ok {
		unavailable(w, "site icon")
		return
	}
	now := time.Now()
	h.iconRefetchMu.Lock()
	last := h.iconRefetched[site.ID]
	if remaining := 30*time.Second - now.Sub(last); !last.IsZero() && remaining > 0 {
		retry := int((remaining + time.Second - 1) / time.Second)
		h.iconRefetchMu.Unlock()
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeProblem(w, http.StatusTooManyRequests, "Rate limit exceeded", "retry after the indicated delay")
		return
	}
	h.iconRefetched[site.ID] = now
	h.iconRefetchMu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	updated, err := service.RefreshSiteIcon(ctx, principal, site.ID)
	if err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h.responseSite(r, updated))
}

func parseLimit(r *http.Request) (int, bool) {
	if value := r.URL.Query().Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		return limit, err == nil && limit >= 1 && limit <= 100
	}
	return 50, true
}

// listRefusedHosts names the hosts this server refused events from in the last 24 hours.
// Anybody can send such names, so only people who may change the allowed domains see them.
func (h *handler) listRefusedHosts(w http.ResponseWriter, r *http.Request) {
	_, site, ok := h.sitePrincipal(w, r, authz.ActionSiteEdit, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor)
	if !ok {
		return
	}
	hosts := []refusedhosts.Host{}
	for _, host := range h.deps.RefusedHosts.List(site.ID, h.deps.Now()) {
		if !site.Allows(host.Name) { // it can be allowed since
			hosts = append(hosts, host)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hosts": hosts})
}

// siteSnippet returns the installation snippet for a site the caller can read.
func (h *handler) siteSnippet(w http.ResponseWriter, r *http.Request) {
	roles := []authz.Role{authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer}
	_, site, ok := h.sitePrincipal(w, r, authz.ActionStatsRead, roles...)
	if !ok {
		return
	}
	if h.deps.Snippet == nil {
		unavailable(w, "snippet")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"tracker_path": h.deps.TrackerPath,
		"event_path":   h.deps.EventPath,
		"snippet":      h.deps.Snippet(site.PublicID, false),
		"full_snippet": h.deps.Snippet(site.PublicID, true),
	})
}
