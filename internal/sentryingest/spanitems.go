package sentryingest

import (
	"errors"
	"time"

	"supermetry/internal/dropstats"
	"supermetry/internal/salts"
	"supermetry/internal/sites"
	"supermetry/internal/spans"
)

type spanParser func(raw []byte, ctx EventContext, site sites.Site, now time.Time, st *SpanStats) ([]spans.Span, error)

// ingestSpans parses one transaction or span container item and hands its
// spans to the writer. dedupID, when set, is the envelope event id of a
// transaction: a retry of the same transaction is stored once. Spans are not
// events: they never touch the spike guard or the per-key event budget.
// perSpan marks a container without an event id (span v2): its spans are
// deduplicated one by one against the in-memory recent-key set.
func (h *Handler) ingestSpans(out *outcome, site sites.Site, it Item, ctx EventContext, now time.Time, dedupID string, perSpan bool, parse spanParser) {
	if len(it.Payload) > MaxEventBytes {
		h.stats.Add("too_large", 1)
		h.intake.Drop(site, now, dropstats.AppInvalid)
		return
	}
	dedupKey := ""
	if dedupID != "" {
		dedupKey = "tx:" + dedupID
		if h.intake.Seen(site.ID, dedupKey, now) {
			h.intake.Drop(site, now, dropstats.AppDuplicate)
			h.stats.Add("transaction_duplicate", 1)
			return
		}
	}
	forget := func() {
		if dedupKey != "" {
			h.intake.Forget(site.ID, dedupKey)
		}
	}
	var st SpanStats
	batch, err := parse(it.Payload, ctx, site, now, &st)
	h.countSpanStats(&st)
	if err != nil {
		forget()
		if errors.Is(err, ErrTooOld) {
			h.intake.Drop(site, now, dropstats.TooOld)
			h.stats.Add("span_too_old", 1)
		} else {
			h.intake.Drop(site, now, dropstats.AppInvalid)
			h.stats.Add("span_item_invalid", 1)
		}
		return
	}
	var claimed []spans.SpanKey
	if perSpan && h.recent != nil {
		kept := batch[:0]
		for i := range batch {
			k := spans.KeyOf(&batch[i])
			if h.recent.Claim(k, now) {
				kept = append(kept, batch[i])
				claimed = append(claimed, k)
			}
		}
		if dup := len(batch) - len(kept); dup > 0 {
			h.stats.Add("span_duplicate", uint64(dup))
		}
		clear(batch[len(kept):]) // the queue keeps the array
		if batch = kept; len(batch) == 0 {
			h.intake.Drop(site, now, dropstats.AppDuplicate)
			return
		}
	}
	release := func(from int) {
		for _, k := range claimed[min(from, len(claimed)):] {
			h.recent.Release(k)
		}
	}
	if h.names != nil {
		day := salts.LocalDay(now, site.TZ)
		for i := range batch {
			if !batch[i].IsSegment {
				continue
			}
			name, over := h.names.Admit(site.ID, day, batch[i].Name)
			batch[i].Name = name
			if over {
				h.stats.Add("transaction_name_overflow", 1)
			}
		}
	}
	n := h.budget.Take(site.ID, len(batch), now)
	if n < len(batch) {
		dropped := len(batch) - n
		h.stats.Add("span_rate_limited", uint64(dropped))
		spans.HealthStats{}.Add("span_rate_limited", dropped)
		if out.spanLimited == 0 { // once for each request, as for OTLP
			h.intake.Drop(site, now, dropstats.AppSpansRateLimited)
		}
		out.spanLimited++
		release(n)
		if n == 0 {
			forget()
			out.rateLimited++
			return
		}
		clear(batch[n:]) // the queue keeps the array
		batch = batch[:n]
	}
	if !h.spans.Enqueue(batch) {
		release(0)
		forget()
		out.queueFull++
		out.spansFull++
		out.unstored += len(batch)
		return
	}
	out.accepted++
}

func (h *Handler) countSpanStats(st *SpanStats) {
	h.stats.Add("span_clamped", uint64(st.Clamped))
	h.stats.Add("span_truncated", uint64(st.Truncated))
	h.stats.Add("span_invalid", uint64(st.Invalid))
}
