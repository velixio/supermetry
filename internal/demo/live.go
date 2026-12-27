package demo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	"supermetry/internal/closer"
	"supermetry/internal/enrich"
	"supermetry/internal/localday"
	"supermetry/internal/platform/store"
	"supermetry/internal/realtime"
	"supermetry/internal/replay"
	"supermetry/internal/salts"
	"supermetry/internal/scheduler"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/synth"
	"supermetry/internal/writer"
)

const (
	demoJobInterval    = 15 * time.Second
	demoActiveWindow   = 3 * time.Hour
	demoGapThreshold   = 30 * time.Minute
	demoLiveTail       = 5 * time.Minute
	demoViewedThrottle = 5 * time.Minute
	heartbeatTTL       = 60 * time.Second
	watchPruneAfter    = 10 * time.Minute
)

type pendingVisit struct {
	visit     synth.DemoVisit
	next      int
	sessionID int64
	localDay  time.Time
	pathID    int32
}

type liveHit struct {
	visit int
	hit   int
	at    time.Time
}

// Job returns the single-instance scheduler entry for live demo traffic.
func (s *Service) Job() scheduler.Job {
	return scheduler.Job{Name: "demo-live", Every: demoJobInterval, Run: s.Tick}
}

// Viewed records recent dashboard use at most once per five-minute window.
func (s *Service) Viewed(siteID int32) {
	if s == nil || s.deps.Pool == nil || siteID <= 0 {
		return
	}
	now := s.deps.Now()
	s.viewMu.Lock()
	if last, ok := s.viewed[siteID]; ok && now.Sub(last) < demoViewedThrottle {
		s.viewMu.Unlock()
		return
	}
	s.viewed[siteID] = now
	s.viewMu.Unlock()
	if err := store.TouchDemoViewed(s.ctx, s.deps.Pool, siteID, now); err != nil {
		s.viewMu.Lock()
		if s.viewed[siteID].Equal(now) {
			delete(s.viewed, siteID)
		}
		s.viewMu.Unlock()
	}
}

// Heartbeat marks a demo as actively watched and records the dashboard view.
func (s *Service) Heartbeat(siteID int32) {
	if s == nil || siteID <= 0 {
		return
	}
	now := s.deps.Now()
	s.viewMu.Lock()
	s.watched[siteID] = now
	s.viewMu.Unlock()
	s.Viewed(siteID)
}

// Demo realtime and busy traffic assume one scheduler instance: heartbeats
// received by another process are not visible to the process running this job.
func (s *Service) watching(siteID int32, now time.Time) bool {
	if s == nil {
		return false
	}
	s.viewMu.Lock()
	last, ok := s.watched[siteID]
	s.viewMu.Unlock()
	return ok && now.Sub(last) <= heartbeatTTL
}

func (s *Service) pruneWatched(now time.Time) {
	s.viewMu.Lock()
	for siteID, last := range s.watched {
		if now.Sub(last) > watchPruneAfter {
			delete(s.watched, siteID)
		}
	}
	s.viewMu.Unlock()
}

// Tick advances every recently viewed, fully seeded demo to the current time.
func (s *Service) Tick(ctx context.Context) error {
	if s == nil || s.deps.Pool == nil || s.deps.Registry == nil || s.deps.Dict == nil ||
		s.deps.Sessions == nil || s.deps.Writer == nil || s.deps.Blobs == nil || s.deps.Index == nil {
		return errors.New("demo live service is not configured")
	}
	s.tickMu.Lock()
	defer s.tickMu.Unlock()

	now := s.deps.Now()
	s.pruneWatched(now)
	states, err := store.ActiveDemoSites(ctx, s.deps.Pool, now.Add(-demoActiveWindow))
	if err != nil {
		return err
	}
	var tickErrs []error
	activeSites := make(map[int32]bool, len(states))
	for _, state := range states {
		activeSites[state.SiteID] = true
		if state.SeededAt == nil || state.LiveThrough == nil || (!now.After(*state.LiveThrough) && !s.watching(state.SiteID, now)) {
			continue
		}
		if err := s.tickSite(ctx, state, now); err != nil {
			wrapped := fmt.Errorf("advance demo site %d: %w", state.SiteID, err)
			slog.Error("demo live tick failed", "site_id", state.SiteID, "error", err)
			tickErrs = append(tickErrs, wrapped)
		}
	}
	trackedSites := make(map[int32]struct{}, len(s.pending)+len(s.busyPending))
	for siteID := range s.pending {
		trackedSites[siteID] = struct{}{}
	}
	for siteID := range s.busyPending {
		trackedSites[siteID] = struct{}{}
	}
	for siteID := range trackedSites {
		var active bool
		if err := s.deps.Pool.QueryRow(ctx, `select exists(select 1 from sites where id=$1 and is_demo and deleted_at is null)`, siteID).Scan(&active); err != nil {
			tickErrs = append(tickErrs, fmt.Errorf("check pending demo site %d: %w", siteID, err))
			continue
		}
		if !active {
			s.dropPending(siteID)
		} else if !activeSites[siteID] {
			if err := s.finishPending(ctx, siteID, now); err != nil {
				tickErrs = append(tickErrs, err)
			}
		}
	}
	return errors.Join(tickErrs...)
}

func (s *Service) tickSite(ctx context.Context, state store.DemoState, now time.Time) error {
	site, err := s.site(state.SiteID)
	if err != nil {
		return err
	}
	from := *state.LiveThrough
	if cursor := s.cursors[site.ID]; cursor.After(from) {
		from = cursor
	}
	anchor := localMidnight(*state.SeededAt, site.TZ)
	model := synth.NewDemo(synth.DemoConfig{
		Seed: s.demoSeed(site.ID), TZ: site.TZ, Visitors: s.deps.Visitors, Anchor: anchor,
	})
	if now.Sub(from) > demoGapThreshold {
		gapEnd := now.Add(-demoLiveTail)
		if err := s.writeHistory(ctx, site, model.Visits(from, gapEnd), gapEnd); err != nil {
			return fmt.Errorf("backfill gap: %w", err)
		}
		s.cursors[site.ID] = gapEnd
		if err := s.closePastDays(ctx, site, from, gapEnd); err != nil {
			return err
		}
		from = gapEnd
	}
	if err := s.writeLive(ctx, site, model.Visits(from, now), now); err != nil {
		return err
	}
	if err := s.writeBusy(ctx, site, model, now); err != nil {
		return err
	}
	if err := s.setDemoLiveThrough(ctx, site.ID, now); err != nil {
		return err
	}
	delete(s.cursors, site.ID)
	return nil
}

func (s *Service) writeBusy(ctx context.Context, site sites.Site, model *synth.Demo, now time.Time) error {
	if !s.watching(site.ID, now) {
		delete(s.busyWatching, site.ID)
		return s.finishVisits(ctx, site.ID, s.busyPending, now, nil)
	}
	warm := !s.busyWatching[site.ID]
	// Do not resume an expired session as a new visit with the same identity.
	expired := func(p pendingVisit) bool {
		if p.sessionID == 0 {
			return false
		}
		hit := session.Hit{SiteID: site.ID, VisitorID: demoVisitorID(p.visit), TS: now}
		return s.deps.Sessions.Join(hit).SessionID != p.sessionID
	}
	if err := s.finishVisits(ctx, site.ID, s.busyPending, now, expired); err != nil {
		return err
	}
	if err := s.writePending(ctx, site, nil, now, true); err != nil {
		return err
	}
	active := s.deps.Sessions.ActiveVisitorsSince(site.ID, now.Add(-realtime.LiveWindow), now)
	// When the target falls, visitors age out of the live window as on a real site.
	need := synth.BusyTarget(now.In(site.TZ)) - active
	visits := s.busyVisits(site.ID, model, now.In(site.TZ), warm, need)
	s.busyWatching[site.ID] = true
	if len(visits) == 0 {
		return nil
	}
	return s.writePending(ctx, site, visits, now, true)
}

func (s *Service) busyVisits(siteID int32, model *synth.Demo, now time.Time, warm bool, need int) []synth.DemoVisit {
	var visits []synth.DemoVisit
	midnight := localMidnight(now, now.Location())
	var recent []time.Time
	if warm {
		cutoff := now.Add(-realtime.LiveWindow)
		for _, bucket := range realtime.RichSnapshot(s.deps.Sessions, siteID, now).VisitorsPerMinute {
			if bucket.Visitors != 0 || bucket.Minute.Before(midnight) {
				continue
			}
			if !bucket.Minute.Before(cutoff.Truncate(time.Minute)) {
				// The first new visits start one minute apart, newest first.
				if need >= -1 && int(now.Sub(bucket.Minute)/time.Minute) >= need {
					recent = append(recent, bucket.Minute)
				}
				continue
			}
			key := busyVisitKey(siteID, 1<<63|uint64(bucket.Minute.Unix()/60))
			start := bucket.Minute.Add(time.Duration(key%60) * time.Second)
			visit := model.BusyVisit(start, key)
			end := min(cutoff.Sub(start), time.Duration(4+key%7)*time.Minute)
			n := sort.Search(len(visit.Hits), func(i int) bool { return visit.Hits[i].Offset >= end })
			visit.Hits = visit.Hits[:n]
			visit.Replay = false
			visits = append(visits, visit)
		}
	}
	for i := range need {
		visitKey := s.nextBusyKey(siteID, now)
		age := min(busyVisitAge(visitKey, warm, i), now.Sub(midnight))
		visit := model.BusyVisit(now.Add(-age), visitKey)
		// The last hit can be an engagement beacon, which doesn't count as live.
		if duration := visit.Hits[len(visit.Hits)-1].Offset; age > duration {
			visit.Start = now.Add(-duration)
		}
		visits = append(visits, visit)
	}
	if len(recent) > 0 {
		// One visitor can cover every remaining gap without a burst in the live count.
		visit := model.BusyVisit(recent[0], s.nextBusyKey(siteID, now))
		pages := make([]synth.DemoHit, 0, len(recent))
		for _, hit := range visit.Hits {
			if hit.Kind == 0 {
				pages = append(pages, hit)
			}
		}
		visit.Hits = nil
		visit.Replay = false
		for i, minute := range recent {
			page := pages[i%len(pages)]
			page.Offset = minute.Sub(visit.Start)
			visit.Hits = append(visit.Hits, page)
		}
		visits = append(visits, visit)
	}
	return visits
}

func (s *Service) nextBusyKey(siteID int32, now time.Time) uint64 {
	sequence := s.busySeq[siteID]
	s.busySeq[siteID]++
	// Different watches may backdate visits to the same local midnight.
	return busyVisitKey(siteID, sequence) ^ uint64(now.UnixNano())
}

func busyVisitKey(siteID int32, sequence uint64) uint64 {
	x := uint64(uint32(siteID))<<32 ^ sequence
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func busyVisitAge(key uint64, warm bool, index int) time.Duration {
	if warm {
		if age := time.Duration(index) * time.Minute; age <= realtime.LiveWindow {
			return age
		}
		return time.Minute + time.Duration(key%841)*time.Second
	}
	return time.Duration(key%16) * time.Second
}

func (s *Service) setDemoLiveThrough(ctx context.Context, siteID int32, at time.Time) error {
	if s.deps.SetLiveThrough != nil {
		return s.deps.SetLiveThrough(ctx, siteID, at)
	}
	return store.SetDemoLiveThrough(ctx, s.deps.Pool, siteID, at)
}

func (s *Service) writeLive(ctx context.Context, site sites.Site, visits []synth.DemoVisit, through time.Time) error {
	s.cursors[site.ID] = through
	return s.writePending(ctx, site, visits, through, false)
}

func (s *Service) writePending(ctx context.Context, site sites.Site, visits []synth.DemoVisit, through time.Time, busy bool) error {
	pendingBySite := s.pending
	if busy {
		pendingBySite = s.busyPending
	}
	work := append([]pendingVisit(nil), pendingBySite[site.ID]...)
	for _, visit := range visits {
		work = append(work, pendingVisit{visit: visit})
	}
	if len(work) > 0 {
		pendingBySite[site.ID] = work
	}
	if len(work) == 0 {
		delete(pendingBySite, site.ID)
		return nil
	}
	dimensionVisits := make([]synth.DemoVisit, len(work))
	for i := range work {
		dimensionVisits[i] = work[i].visit
	}
	classifier, err := enrich.NewSourceClassifier()
	if err != nil {
		return fmt.Errorf("load source classifier: %w", err)
	}
	dims, sources, mediums, err := s.demoDimensions(ctx, site.ID, dimensionVisits, classifier)
	if err != nil {
		return err
	}

	hits := make([]liveHit, 0)
	for visitIndex := range work {
		for hitIndex := work[visitIndex].next; hitIndex < len(work[visitIndex].visit.Hits); hitIndex++ {
			at := work[visitIndex].visit.Start.Add(work[visitIndex].visit.Hits[hitIndex].Offset)
			if at.After(through) {
				break
			}
			hits = append(hits, liveHit{visit: visitIndex, hit: hitIndex, at: at})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].at.Before(hits[j].at) })
	for _, item := range hits {
		pending := &pendingBySite[site.ID][item.visit]
		syntheticHit := pending.visit.Hits[item.hit]
		result, err := s.enqueueLiveHit(ctx, site, pending.visit, syntheticHit, item.at, dims, sources[item.visit], mediums[item.visit])
		if err != nil {
			return err
		}
		pending.next = item.hit + 1
		if result.SessionID != 0 && pending.sessionID == 0 {
			pending.sessionID = result.SessionID
			pending.localDay = salts.LocalDay(item.at, site.TZ)
			pending.pathID = dims.path[syntheticHit.Path]
		}
		if !busy && pending.next == len(pending.visit.Hits) {
			s.deps.Sessions.FinishVisit(site.ID, demoVisitorID(pending.visit), pending.sessionID)
		}
		if err := s.writeLiveReplay(ctx, site.ID, pending); err != nil {
			return err
		}
	}

	remaining := pendingBySite[site.ID][:0]
	for _, pending := range pendingBySite[site.ID] {
		if pending.next < len(pending.visit.Hits) {
			remaining = append(remaining, pending)
		}
	}
	if len(remaining) == 0 {
		delete(pendingBySite, site.ID)
	} else {
		pendingBySite[site.ID] = append([]pendingVisit(nil), remaining...)
	}
	return nil
}

func (s *Service) enqueueLiveHit(
	ctx context.Context,
	site sites.Site,
	visit synth.DemoVisit,
	syntheticHit synth.DemoHit,
	timestamp time.Time,
	dims visitDimensions,
	source, medium string,
) (session.Result, error) {
	visitorID := demoVisitorID(visit)
	nameID := int32(0)
	if syntheticHit.Kind == 1 {
		nameID = dims.name[syntheticHit.Name]
	}
	hit := session.Hit{
		SiteID: site.ID, Retention: site.Retention, TS: timestamp, LocalDay: salts.LocalDay(timestamp, site.TZ),
		VisitorID: visitorID, Kind: syntheticHit.Kind, PathID: dims.path[syntheticHit.Path], NameID: nameID,
		Source: dims.source[source], UTMSource: dims.utmSource[visit.UTMSource], UTMMedium: dims.medium[visit.UTMMedium], Medium: dims.medium[medium], Campaign: dims.campaign[visit.UTMCampaign],
		UTMContent: dims.content[visit.UTMContent], UTMTerm: dims.term[visit.UTMTerm],
		Country: visit.Country, Region: dims.region[visit.Region], City: dims.city[visit.City],
		Browser: dims.browser[visit.Browser], OS: dims.os[visit.OS], BrowserVer: dims.browserVersion[visit.BrowserVer], OSVer: dims.osVersion[visit.OSVer],
		Language: dims.language[visit.Language], Hostname: dims.hostname[visit.Host], ScreenBucket: enrich.ScreenBucket(visit.ScreenW), Device: visit.Device,
		EngagementMS: syntheticHit.EngagementMS, ScrollPct: syntheticHit.ScrollPct, JoinOnly: syntheticHit.Name == "Web Vitals",
	}
	result := s.deps.Sessions.Touch(hit)
	if hit.JoinOnly && result.SessionID == 0 {
		return result, nil
	}
	event := writer.Event{
		Hit: hit, SessionID: result.SessionID, Screen: int16(visit.ScreenW), ReferrerID: dims.referrer[visit.Referrer],
		RevenueMicros: syntheticHit.RevenueMicros, Props: syntheticHit.Props,
	}
	event.VisitorID = result.VisitorID
	if event.RevenueMicros > 0 {
		event.RevenueCurrency = "USD"
	}
	if visit.Profile != nil {
		event.ProfileExternalID = visit.Profile.ExternalID
		event.ProfileTraits = visit.Profile.Traits
		if linker, ok := s.deps.Sessions.(session.ProfileLinker); ok {
			_ = linker.LinkProfile(site.ID, result.SessionID, visit.Profile.ExternalID)
		}
	}
	if s.deps.Activity != nil && syntheticHit.Kind != 2 && !hit.JoinOnly {
		s.deps.Activity.RecordActivity(session.Activity{
			SiteID: site.ID, Timestamp: timestamp, VisitorID: result.VisitorID, Kind: syntheticHit.Kind,
			PathID: hit.PathID, NameID: hit.NameID, Country: hit.Country, CityID: hit.City,
			Device: hit.Device, BrowserID: hit.Browser, SourceID: hit.Source,
		})
	}
	if err := enqueueEvent(ctx, s.deps.Writer, event); err != nil {
		return session.Result{}, err
	}
	if syntheticHit.Kind == 0 && len(syntheticHit.Clicks) > 0 {
		if err := enqueueHeatmap(ctx, s.deps.Writer, writer.HeatmapEvent{
			SiteID: site.ID, LocalDay: hit.LocalDay, PathID: hit.PathID, Device: hit.Device, Clicks: heatmapClicks(visit.ScreenW, syntheticHit.Clicks),
		}); err != nil {
			return session.Result{}, err
		}
	}
	return result, nil
}

func enqueueEvent(ctx context.Context, output *writer.Writer, event writer.Event) error {
	retry := time.NewTicker(time.Millisecond)
	defer retry.Stop()
	for !output.Enqueue(event) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry.C:
		}
	}
	return nil
}

func enqueueHeatmap(ctx context.Context, output *writer.Writer, event writer.HeatmapEvent) error {
	retry := time.NewTicker(time.Millisecond)
	defer retry.Stop()
	for !output.EnqueueHeatmap(event) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry.C:
		}
	}
	return nil
}

// Pending visits are demo data only, so a crash can lose their recordings.
func (s *Service) finishPending(ctx context.Context, siteID int32, now time.Time) error {
	delete(s.busyWatching, siteID)
	return errors.Join(s.finishVisits(ctx, siteID, s.pending, now, nil), s.finishVisits(ctx, siteID, s.busyPending, now, nil))
}

func (s *Service) finishVisits(ctx context.Context, siteID int32, visits map[int32][]pendingVisit, now time.Time, finish func(pendingVisit) bool) error {
	var errs []error
	remaining := slices.DeleteFunc(visits[siteID], func(p pendingVisit) bool {
		if finish != nil && !finish(p) {
			return false
		}
		if err := s.finishReplay(ctx, siteID, p, now); err != nil {
			errs = append(errs, err)
			return false
		}
		return true
	})
	if len(remaining) == 0 {
		delete(visits, siteID)
	} else {
		visits[siteID] = remaining
	}
	return errors.Join(errs...)
}

func (s *Service) finishReplay(ctx context.Context, siteID int32, p pendingVisit, now time.Time) error {
	if !p.visit.Replay || p.sessionID == 0 || p.next == 0 || p.next == len(p.visit.Hits) {
		return nil
	}
	recording := demoReplay{visit: p.visit}
	recording.visit.Hits = recording.visit.Hits[:p.next]
	recording.trimAfter(now)
	if len(recording.visit.Hits) == 0 {
		return nil
	}
	p.visit = recording.visit
	p.next = len(p.visit.Hits)
	return s.writeLiveReplay(ctx, siteID, &p)
}

func (s *Service) writeLiveReplay(ctx context.Context, siteID int32, pending *pendingVisit) error {
	if !pending.visit.Replay || pending.sessionID == 0 || pending.next < len(pending.visit.Hits) {
		return nil
	}
	key := replay.SessionKey(siteID, pending.localDay, pending.sessionID)
	written, err := s.deps.Blobs.Append(ctx, key, bytes.NewReader(synth.DemoRecording(pending.visit)))
	if err != nil {
		return fmt.Errorf("write live demo replay: %w", err)
	}
	s.indexRecording(pending.visit, replay.IndexUpdate{
		SiteID: siteID, SessionID: pending.sessionID, Day: pending.localDay,
		Bytes: written, Page: pending.pathID != 0, Trigger: "manual",
	})
	return nil
}

func (s *Service) closePastDays(ctx context.Context, site sites.Site, from, through time.Time) error {
	end := salts.LocalDay(through, site.TZ)
	for civilDay := salts.LocalDay(from, site.TZ); civilDay.Before(end); civilDay = civilDay.AddDate(0, 0, 1) {
		if _, err := closer.CloseDay(ctx, s.deps.Pool, []int32{site.ID}, civilDay); err != nil {
			return fmt.Errorf("close demo day %s: %w", civilDay.Format(time.DateOnly), err)
		}
	}
	return nil
}

func (s *Service) demoSeed(siteID int32) int64 {
	if s.deps.Seed != 0 {
		return s.deps.Seed
	}
	return int64(siteID)
}

func localMidnight(at time.Time, location *time.Location) time.Time {
	if location == nil {
		location = time.UTC
	}
	return localday.Start(at.In(location), location)
}
