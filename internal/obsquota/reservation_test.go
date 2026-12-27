package obsquota

import (
	"testing"
	"time"
)

func TestDroppedPointsOnlyCountAsRejectedOnReservationDay(t *testing.T) {
	now := time.Date(2026, 1, 1, 23, 59, 59, 0, time.UTC)
	tr := New(nil, func() time.Time { return now })
	r := tr.Reserve(1, ClassMetrics, 12, 10)
	now = now.Add(time.Second)
	r.Reject(7)
	if got := tr.m[key{1, "2026-01-01", ClassMetrics}].pending; got != (delta{accepted: 3, rejected: 9}) {
		t.Fatalf("pending totals = %+v, want 3 accepted and 9 rejected", got)
	}
	if len(tr.m) != 1 {
		t.Fatal("drop counted on the next day")
	}
}
