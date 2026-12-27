package otlpingest

import (
	"reflect"
	"testing"
	"time"

	"supermetry/internal/obsmetrics"
	"supermetry/internal/obsquota"
	"supermetry/internal/spans"
)

type spanBatches [][]spans.Span

func (s *spanBatches) Enqueue(b []spans.Span) bool { *s = append(*s, b); return true }

type pointBatches [][]obsmetrics.Point

func (s *pointBatches) EnqueueLimited(b []obsmetrics.Point, limit int) (int, int, bool) {
	w := obsmetrics.NewWriter(nil, nil, obsmetrics.WriterConfig{}, nil)
	accepted, dropped, ok := w.EnqueueLimited(b, limit)
	*s = append(*s, b[:accepted])
	return accepted, dropped, ok
}

// checkCut fails unless got holds the first n items of all and nothing behind
// its end, where the queue would keep it in memory.
func checkCut[T any](t *testing.T, got, all []T, n int) {
	t.Helper()
	if len(all) <= n {
		t.Fatalf("only %d items without a limit", len(all))
	}
	if !reflect.DeepEqual(got, all[:n]) {
		t.Errorf("kept %+v, want %+v", got, all[:n])
	}
	var zero T
	for i, v := range got[len(got):cap(got)] {
		if !reflect.DeepEqual(v, zero) {
			t.Errorf("an item is left %d behind the end", i+1)
		}
	}
}

func TestSpansOverTheBudgetAreNotKept(t *testing.T) {
	send := func(budget int) []spans.Span {
		r, got := newRig(t, budget), &spanBatches{}
		r.h.sink = got
		if w := r.post(path42, marshalRequest(goHTTP()), nil); w.Code != 200 || len(*got) != 1 {
			t.Fatalf("status %d, %d batches", w.Code, len(*got))
		}
		return (*got)[0]
	}
	checkCut(t, send(2), send(0), 2)
}

func TestPointsOverTheQuotaAreNotKept(t *testing.T) {
	send := func(quota int64) []obsmetrics.Point {
		r, _ := metricsRig(t, quota)
		got := &pointBatches{}
		r.h.WithMetrics(got, obsquota.New(nil, func() time.Time { return testNow }), r.stats)
		if w := r.post(pathMetrics42, javaAgent(6), nil); w.Code != 200 || len(*got) != 1 {
			t.Fatalf("status %d, %d batches", w.Code, len(*got))
		}
		return (*got)[0]
	}
	checkCut(t, send(4), send(0), 4)
}
