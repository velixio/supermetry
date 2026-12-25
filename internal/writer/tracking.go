package writer

import (
	"supermetry/internal/privacy"
	"supermetry/internal/session"
	"supermetry/internal/sites"
)

// SetTrackingPolicy sets the process permission ceiling and cached project
// registry. Production sets this before Run; environment changes require a
// maintenance restart. It does not synchronize an already-running transaction
// with a site edit or other server processes.
func (w *Writer) SetTrackingPolicy(mode privacy.Mode, registry sites.Registry) {
	w.trackingMu.Lock()
	w.trackingMode, w.trackingSites = mode, registry
	w.trackingMu.Unlock()
}

// IdentityAllowed reports whether a site may store what can point to a person:
// profiles, properties, and where a visit came from (referrer, source, campaign).
// Code that looks up dictionary ids asks first, because a lookup stores the text.
func (w *Writer) IdentityAllowed(siteID int32) bool {
	w.trackingMu.RLock()
	mode, registry := w.trackingMode, w.trackingSites
	w.trackingMu.RUnlock()
	if registry == nil {
		return false
	}
	site, ok := registry.Site(siteID)
	if !ok {
		return false
	}
	if site.Demo {
		return true
	}
	return mode == privacy.Identified && site.ProfilesEnabled
}

// PathsAllowed reports whether real paths may be stored for a site: the
// instance is in identified mode and the site is known. A site's profile
// setting does not matter; unknown or deleted sites fail closed.
func (w *Writer) PathsAllowed(siteID int32) bool {
	w.trackingMu.RLock()
	mode, registry := w.trackingMode, w.trackingSites
	w.trackingMu.RUnlock()
	if registry == nil {
		return false
	}
	site, ok := registry.Site(siteID)
	if !ok {
		return false
	}
	if site.Demo {
		return true
	}
	return mode == privacy.Identified
}

// Recheck on every flush attempt: accepting a hit is not permission to persist
// identity later. Unknown/deleted projects fail closed. Already interned URL
// and campaign dimensions cannot be safely reconstructed here, so omit them.
func (w *Writer) suppressRestrictedIdentity(events []Event) {
	for i := range events {
		e := &events[i]
		w.enforceRevenueCurrency(e)
		identityAllowed := w.IdentityAllowed(e.SiteID)
		w.validatePathProvenance(e, w.PathsAllowed(e.SiteID))
		if identityAllowed {
			continue
		}
		if e.ProfileExternalID != "" {
			e.erase()
		}
		e.ProfileExternalID, e.ProfileID, e.ProfileTraits, e.Props = "", 0, nil, nil
		e.ReferrerID, e.Source, e.UTMSource, e.UTMMedium, e.Medium, e.Campaign = 0, 0, 0, 0, 0, 0
		e.UTMContent, e.UTMTerm = 0, 0
	}
}

// Recheck queued events against the latest local registry snapshot. This
// fails closed during initial configuration, conflicts, deletion, and rollout.
func (w *Writer) enforceRevenueCurrency(event *Event) {
	if event.RevenueMicros == 0 {
		return
	}
	w.trackingMu.RLock()
	registry := w.trackingSites
	w.trackingMu.RUnlock()
	if registry == nil {
		event.RevenueMicros, event.RevenueCurrency = 0, ""
		return
	}
	site, ok := registry.Site(event.SiteID)
	if !ok || site.RevenueCurrencyState != sites.RevenueCurrencyConfigured || event.RevenueCurrency != site.RevenueCurrency {
		event.RevenueMicros, event.RevenueCurrency = 0, ""
	}
}

func (w *Writer) suppressRestrictedSessions(snapshots []session.Snapshot) {
	for i := range snapshots {
		s := &snapshots[i]
		if w.IdentityAllowed(s.SiteID) {
			continue
		}
		s.Source, s.UTMSource, s.UTMMedium, s.Medium, s.Campaign = 0, 0, 0, 0, 0
		s.UTMContent, s.UTMTerm = 0, 0
	}
}
