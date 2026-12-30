package sitesvc

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"supermetry/internal/apprules"
	"supermetry/internal/platform/store"
	coresites "supermetry/internal/sites"
)

type registrySnapshot struct {
	byPublic map[string]*coresites.Site
	byID     map[int32]*coresites.Site
	byDSN    map[string]int32 // DSN public key -> site id
}

func newRegistrySnapshot(size int) *registrySnapshot {
	return &registrySnapshot{
		byPublic: make(map[string]*coresites.Site, size),
		byID:     make(map[int32]*coresites.Site, size),
		byDSN:    make(map[string]int32),
	}
}

func (s *registrySnapshot) add(site coresites.Site) {
	s.byPublic[site.PublicID] = &site
	s.byID[site.ID] = &site
	if site.App != nil {
		for _, key := range site.App.DSNKeys {
			s.byDSN[key.PublicKey] = site.ID
		}
	}
}

// Registry is a periodically refreshed, DB-backed implementation of
// sites.Registry. Each published snapshot is immutable.
type Registry struct {
	store  *store.Store
	value  atomic.Pointer[registrySnapshot]
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
	failed string // the last error of a scheduled refresh; empty when it worked
}

func NewRegistry(data *store.Store, refresh time.Duration) *Registry {
	ctx, cancel := context.WithCancel(context.Background())
	registry := &Registry{store: data, cancel: cancel, done: make(chan struct{})}
	registry.value.Store(newRegistrySnapshot(0))
	registry.scheduledRefresh(ctx)
	go registry.run(ctx, refresh)
	return registry
}

func (r *Registry) ByPublicID(id string) (site coresites.Site, ok bool) {
	source := r.value.Load().byPublic[id]
	if source == nil {
		return coresites.Site{}, false
	}
	cloneSite(&site, source)
	return site, true
}

// ByDSNKey resolves a DSN public key to its app site and key. Revoked keys are
// not loaded; the caller checks expiry against its own clock.
func (r *Registry) ByDSNKey(publicKey string) (coresites.Site, coresites.DSNKey, bool) {
	snapshot := r.value.Load()
	id, ok := snapshot.byDSN[publicKey]
	if !ok {
		return coresites.Site{}, coresites.DSNKey{}, false
	}
	site, ok := snapshot.byID[id]
	if !ok || site.App == nil {
		return coresites.Site{}, coresites.DSNKey{}, false
	}
	for _, key := range site.App.DSNKeys {
		if key.PublicKey == publicKey {
			var result coresites.Site
			cloneSite(&result, site)
			return result, key, true
		}
	}
	return coresites.Site{}, coresites.DSNKey{}, false
}

func (r *Registry) Site(id int32) (site coresites.Site, ok bool) {
	source := r.value.Load().byID[id]
	if source == nil {
		return coresites.Site{}, false
	}
	cloneSite(&site, source)
	return site, true
}

func (r *Registry) All() []coresites.Site {
	snapshot := r.value.Load()
	sites := make([]coresites.Site, len(snapshot.byID))
	i := 0
	for _, site := range snapshot.byID {
		cloneSite(&sites[i], site)
		i++
	}
	return sites
}

// Invalidate immediately replaces the current snapshot from PostgreSQL.
func (r *Registry) Invalidate() error {
	return r.refresh(context.Background())
}

func (r *Registry) Close() {
	r.once.Do(func() {
		r.cancel()
		<-r.done
	})
}

func (r *Registry) run(ctx context.Context, interval time.Duration) {
	defer close(r.done)
	if interval <= 0 {
		<-ctx.Done()
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			r.scheduledRefresh(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// scheduledRefresh logs an error once, until it changes or a refresh works again.
func (r *Registry) scheduledRefresh(ctx context.Context) {
	err := r.refresh(ctx)
	switch {
	case ctx.Err() != nil:
	case err != nil && err.Error() != r.failed:
		slog.Error("refresh of the project list failed; changes and new projects do not take effect", "error", err)
		r.failed = err.Error()
	case err == nil && r.failed != "":
		slog.Info("refresh of the project list works again")
		r.failed = ""
	}
}

func (r *Registry) refresh(ctx context.Context) error {
	stored, err := store.ActiveSites(ctx, r.store)
	if err != nil {
		return err
	}
	replayBySite, err := r.loadReplaySettings(ctx)
	if err != nil {
		return err
	}
	appKeys, err := r.store.ActiveAppKeys(ctx)
	if err != nil {
		return err
	}
	dsnRows, err := r.store.ActiveDSNKeys(ctx)
	if err != nil {
		return err
	}
	appSettings, err := r.store.AppSettingsBySite(ctx)
	if err != nil {
		return err
	}
	hashSecrets, err := r.store.AppHashSecrets(ctx)
	if err != nil {
		return err
	}
	appLinks, err := r.store.AppLinksBySite(ctx)
	if err != nil {
		return err
	}
	ownership, err := r.store.AppOwnershipRulesBySite(ctx)
	if err != nil {
		return err
	}
	grouping, err := r.store.AppGroupingRulesBySite(ctx)
	if err != nil {
		return err
	}
	keysBySite := make(map[int32][]coresites.AppKey)
	for _, key := range appKeys {
		entry := coresites.AppKey{Hash: key.Hash, Saved: key.Saved}
		if key.ExpiresAt != nil {
			entry.ExpiresAt = *key.ExpiresAt
		}
		keysBySite[key.SiteID] = append(keysBySite[key.SiteID], entry)
	}
	dsnBySite := make(map[int32][]coresites.DSNKey)
	for _, key := range dsnRows {
		entry := coresites.DSNKey{
			PublicKey: key.PublicKey, AllowedOrigins: key.AllowedOrigins, ExpiresAt: key.ExpiresAt,
		}
		if key.RatePerMin != nil {
			entry.RatePerMin = int(*key.RatePerMin)
		}
		dsnBySite[key.SiteID] = append(dsnBySite[key.SiteID], entry)
	}
	next := newRegistrySnapshot(len(stored))
	// Scope sharing to this refresh so changes to zone data take effect on the next one.
	zones := make(map[string]*time.Location)
	for _, row := range stored {
		site, err := coreSiteWithZones(row, zones)
		if err != nil {
			return err
		}
		site.Replay = replayBySite[site.ID]
		site.LinkedAppID = appLinks[site.ID]
		if site.Kind == coresites.KindApp {
			parsed, err := coresites.ParseAppSettings(appSettings[site.ID])
			if err != nil {
				return fmt.Errorf("site %d: %w", site.ID, err)
			}
			site.App = &coresites.AppConfig{
				Keys: keysBySite[site.ID], DSNKeys: dsnBySite[site.ID], TagAllowlist: parsed.TagAllowlist,
				MaxReportAgeDays: parsed.MaxReportAgeDays, Environments: parsed.Environments,
				HashSecret: hashSecrets[site.ID], FilterExtensions: parsed.FilterExtensions,
				FilterCrawlers: parsed.FilterCrawlers, FilterLocalhost: parsed.FilterLocalhost,
				PerformanceEnabled: parsed.PerformanceEnabled, SpanRetentionDays: parsed.SpanRetentionDays, ElectronSymbols: parsed.ElectronSymbols,
				LogDailyQuota: *parsed.LogDailyQuota, MetricDailyQuota: *parsed.MetricDailyQuota,
			}
			site.App.Rules = compileSiteRules(site.ID, ownership[site.ID], grouping[site.ID])
		}
		next.add(site)
	}
	r.value.Store(next)
	return nil
}

func (r *Registry) loadReplaySettings(ctx context.Context) (map[int32]coresites.ReplaySiteInput, error) {
	rows, err := r.store.Pool.Query(ctx, `
		select s.id, coalesce(s.settings->'replay', '{}'::jsonb), o.replay_retention_cap_days
		from sites s
		join orgs o on o.id = s.org_id
		where s.deleted_at is null and o.deleted_at is null`)
	if err != nil {
		return nil, fmt.Errorf("query replay site settings: %w", err)
	}
	defer rows.Close()
	result := make(map[int32]coresites.ReplaySiteInput)
	for rows.Next() {
		var id int32
		var raw []byte
		var orgCap *int
		if err := rows.Scan(&id, &raw, &orgCap); err != nil {
			return nil, fmt.Errorf("scan replay site settings: %w", err)
		}
		settings, err := coresites.ParseReplaySiteInput(raw)
		if err != nil {
			return nil, fmt.Errorf("parse replay settings for site %d: %w", id, err)
		}
		settings.OrgRetentionCapDays = orgCap
		result[id] = settings
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate replay site settings: %w", err)
	}
	return result, nil
}

func cloneSite(site, source *coresites.Site) {
	*site = *source
	site.AllowedHosts = append([]string(nil), site.AllowedHosts...)
	site.BlockedReferrers = append([]string(nil), site.BlockedReferrers...)
	site.Exclusions = site.Exclusions.Clone()
	site.Tracker = cloneTrackerSettings(site.Tracker)
	site.Replay = cloneReplaySettings(site.Replay)
	if site.App != nil {
		app := *site.App
		app.Keys = append([]coresites.AppKey(nil), app.Keys...)
		app.DSNKeys = append([]coresites.DSNKey(nil), app.DSNKeys...)
		for i := range app.DSNKeys {
			app.DSNKeys[i].AllowedOrigins = append([]string(nil), app.DSNKeys[i].AllowedOrigins...)
		}
		app.TagAllowlist = append([]string(nil), app.TagAllowlist...)
		app.Environments = append([]string(nil), app.Environments...)
		site.App = &app
	}
}

func cloneReplaySettings(settings coresites.ReplaySiteInput) coresites.ReplaySiteInput {
	cloneBool := func(value *bool) *bool {
		if value == nil {
			return nil
		}
		copied := *value
		return &copied
	}
	cloneInt := func(value *int) *int {
		if value == nil {
			return nil
		}
		copied := *value
		return &copied
	}
	cloneInt64 := func(value *int64) *int64 {
		if value == nil {
			return nil
		}
		copied := *value
		return &copied
	}
	cloneString := func(value *string) *string {
		if value == nil {
			return nil
		}
		copied := *value
		return &copied
	}
	settings.Mask = cloneBool(settings.Mask)
	settings.SampleRate = cloneInt(settings.SampleRate)
	settings.RetentionDays = cloneInt(settings.RetentionDays)
	settings.OrgRetentionCapDays = cloneInt(settings.OrgRetentionCapDays)
	settings.QuotaBytes = cloneInt64(settings.QuotaBytes)
	settings.Consent = cloneString(settings.Consent)
	settings.Triggers.Error = cloneBool(settings.Triggers.Error)
	settings.Triggers.RageClick = cloneBool(settings.Triggers.RageClick)
	settings.Triggers.URL = cloneBool(settings.Triggers.URL)
	settings.Triggers.Manual = cloneBool(settings.Triggers.Manual)
	settings.Triggers.URLPatterns = append([]string(nil), settings.Triggers.URLPatterns...)
	return settings
}

func cloneTrackerSettings(settings coresites.TrackerSettingsInput) coresites.TrackerSettingsInput {
	clone := func(value *bool) *bool {
		if value == nil {
			return nil
		}
		copied := *value
		return &copied
	}
	return coresites.TrackerSettingsInput{
		Outbound: clone(settings.Outbound), Downloads: clone(settings.Downloads), Forms: clone(settings.Forms),
		Vitals: clone(settings.Vitals), NotFound: clone(settings.NotFound), Hash: clone(settings.Hash), Clicks: clone(settings.Clicks),
	}
}

var _ coresites.DSNRegistry = (*Registry)(nil)

// compileSiteRules compiles a project's rules for the ingest path. Rules are
// validated when saved, so a failure here means a hand-edited row: that rule
// kind is skipped (and logged) rather than failing the whole registry refresh.
func compileSiteRules(siteID int32, own []apprules.OwnershipRule, grp []apprules.GroupingRule) *apprules.Set {
	if len(own) == 0 && len(grp) == 0 {
		return nil
	}
	set := &apprules.Set{}
	var err error
	if set.Ownership, err = apprules.CompileOwnership(own); err != nil {
		slog.Error("invalid stored ownership rules ignored", "site_id", siteID, "error", err)
		set.Ownership = apprules.OwnershipMatcher{}
	}
	if set.Grouping, err = apprules.CompileGrouping(grp); err != nil {
		slog.Error("invalid stored grouping rules ignored", "site_id", siteID, "error", err)
		set.Grouping = apprules.GroupingMatcher{}
	}
	return set
}
