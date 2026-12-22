package sentryingest

import (
	"errors"
	"sync/atomic"
)

// DefaultBodyBudget bounds the request body memory of all requests together:
// compressed bytes, decoded bytes, what decoders allocate, and the copies of
// attachments that outlive a request. The parsed form of an event is not part
// of it. The most one envelope can need is about 84 MiB: a 20 MiB compressed
// body, a 28 MiB step while the output buffer grows to 20 MiB, and 36 MiB for
// a brotli decoder with the largest window. 96 MiB admits that, and leaves a
// 512 MiB host room for the garbage collector (which lets the heap reach about
// twice the live bytes) and for everything else in the process. Ordinary
// requests hold well under 1 MiB outside the moment they are decoded.
const DefaultBodyBudget = 96 << 20

// maxDecoders bounds the bodies being decoded at once. Decoders are by far the
// largest part of an ordinary compressed request; with this limit a burst of
// them queues for a moment instead of using up the budget.
const maxDecoders = 4

// errBodyBudget means the shared body budget has no room left; the sender may
// retry.
var errBodyBudget = errors.New("request body budget exhausted")

// bodyBudget is the shared allowance. Taking from it never waits, so requests
// that each hold a part of it cannot block one another.
type bodyBudget struct {
	limit int64
	used  atomic.Int64
	peak  atomic.Int64 // highest use so far

	decoders chan struct{}
}

func newBodyBudget(limit int64) *bodyBudget {
	return &bodyBudget{limit: limit, decoders: make(chan struct{}, maxDecoders)}
}

func (b *bodyBudget) take(n int64) bool {
	for {
		used := b.used.Load()
		if n > b.limit-used {
			return false
		}
		if b.used.CompareAndSwap(used, used+n) {
			for peak := b.peak.Load(); used+n > peak && !b.peak.CompareAndSwap(peak, used+n); peak = b.peak.Load() {
			}
			return true
		}
	}
}

// lease starts one request's share. The caller must defer close.
func (b *bodyBudget) lease() *bodyLease { return &bodyLease{budget: b} }

// bodyLease is what one request holds of the budget. It is used by the
// request's goroutine only. A nil lease is unlimited.
type bodyLease struct {
	budget *bodyBudget
	held   int64
}

func (l *bodyLease) reserve(n int64) error {
	if l == nil || n <= 0 {
		return nil
	}
	if !l.budget.take(n) {
		return errBodyBudget
	}
	l.held += n
	return nil
}

// release returns n bytes early; it never returns more than the lease holds.
func (l *bodyLease) release(n int64) {
	if l == nil || n <= 0 {
		return
	}
	n = min(n, l.held)
	l.held -= n
	l.budget.used.Add(-n)
}

// startDecoding waits for a decoder slot and returns the function that frees
// it. Decoding works on bytes in memory and never waits for a client, another
// request or the budget, so a slot always becomes free.
func (l *bodyLease) startDecoding() (done func()) {
	if l == nil {
		return func() {}
	}
	l.budget.decoders <- struct{}{}
	return func() { <-l.budget.decoders }
}

// close returns whatever is still held; calling it again does nothing.
func (l *bodyLease) close() {
	if l != nil {
		l.release(l.held)
	}
}
