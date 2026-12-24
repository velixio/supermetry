package appingest

import (
	"context"
	"time"

	"supermetry/internal/appproduct"
	"supermetry/internal/dropstats"
	"supermetry/internal/sites"
)

// productRequest holds what the screens and custom events of one request have
// taken, so all of it can be given back when the request is refused.
type productRequest struct {
	h         *Handler
	site      sites.Site
	budgetKey string
	now       time.Time
	items     []*productItem // by index in the request; nil for other events
	keepSpent bool           // the budget is not given back
}

type productItem struct {
	key      dedupKey
	held     bool             // the claim on the id and one unit of the budget
	reason   dropstats.Reason // valid when not held
	prepared *appproduct.Prepared
}

func (h *Handler) newProducts(site sites.Site, budgetKey string, now time.Time, events int) *productRequest {
	return &productRequest{h: h, site: site, budgetKey: budgetKey, now: now, items: make([]*productItem, events)}
}

// prepare is false when a screen or custom event cannot be stored now but could be
// later. The names, which can cost a database write, come last: only for events that
// are new, within the budget and have a place in the queue.
func (p *productRequest) prepare(ctx context.Context, events []parsedEvent) bool {
	if p.h.product == nil {
		return true
	}
	in := p.h.intake
	own := map[dedupKey]bool{}
	reports := 0 // errors and other reports before this event; accept takes their budget later
	for i, ev := range events {
		if !ev.ok {
			continue
		}
		if !ev.IsProduct() {
			reports++
			continue
		}
		item := &productItem{key: dedupKey{p.site.ID, ev.ID}}
		p.items[i] = item
		if own[item.key] {
			item.reason = dropstats.AppDuplicate
			continue
		}
		switch in.dedup.claim(item.key, p.now) {
		case claimSeen:
			item.reason = dropstats.AppDuplicate
			continue
		case claimHeld:
			// The other request can still be refused, so this is not a duplicate yet.
			return false
		}
		if in.budgets.left(p.budgetKey, p.now) < float64(reports+1) || !in.budgets.take(p.budgetKey, p.now) {
			in.dedup.dropClaim(item.key)
			item.reason = dropstats.AppRateLimited
			continue
		}
		item.held, own[item.key] = true, true
	}
	for i, item := range p.items {
		if item == nil || !item.held {
			continue
		}
		ev := events[i]
		item.prepared = p.h.product.Prepare(p.site, appproduct.Hit{
			SiteID: p.site.ID, TS: ev.TS, InstallID: ev.InstallID, Screen: ev.Screen, Name: ev.Name, Props: ev.Props,
			Release: ev.Release, Platform: ev.Platform, OSVersion: ev.OSVersion, DeviceClass: ev.DeviceClass,
		})
		if item.prepared.QueueFull() {
			return false
		}
	}
	for _, item := range p.items {
		if item == nil || !item.held {
			continue
		}
		item.prepared.Resolve(ctx)
		if item.prepared.QueueFull() {
			// Names may have been stored already, so a request that its sender gave up
			// has used its budget.
			p.keepSpent = ctx.Err() != nil
			return false
		}
	}
	return true
}

// accept stores one prepared screen or custom event and returns the wire drop
// reason, or "" when it was accepted.
func (p *productRequest) accept(index int) string {
	in := p.h.intake
	drop := func(reason dropstats.Reason) string {
		in.Drop(p.site, p.now, reason)
		return WireReason(reason)
	}
	item := p.items[index]
	if item == nil {
		return drop(dropstats.AppInvalid)
	}
	if !item.held {
		return drop(item.reason)
	}
	item.held = false
	if !in.dedup.confirm(item.key, p.now) { // an error in this request has the same id
		return drop(dropstats.AppDuplicate)
	}
	if outcome := item.prepared.Commit(); outcome.Dropped {
		in.dedup.release(item.key)
		return WireReason(outcome.Reason)
	}
	return ""
}

// cancel gives back what accept has not used.
func (p *productRequest) cancel() {
	for _, item := range p.items {
		if item == nil {
			continue
		}
		if item.prepared != nil {
			item.prepared.Cancel()
		}
		if !item.held {
			continue
		}
		item.held = false
		p.h.intake.dedup.dropClaim(item.key)
		if !p.keepSpent {
			p.h.intake.budgets.give(p.budgetKey)
		}
	}
}
