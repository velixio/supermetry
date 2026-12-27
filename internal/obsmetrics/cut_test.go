package obsmetrics

import (
	"reflect"
	"testing"
	"time"
)

// The queue keeps the array of a batch, so nothing may be left behind its end.
func TestPointsOverTheSeriesLimitAreNotKept(t *testing.T) {
	w := NewWriter(nil, NewRegistry(2), WriterConfig{Now: func() time.Time { return testNow }}, nil)
	a, b := gaugePoint("m", 0, 1), gaugePoint("m", 1, 2)
	over, again := gaugePoint("m", 2, 3), gaugePoint("m", 0, 4)
	if dropped, ok := w.Enqueue([]Point{a, b, over, again, over}); !ok || dropped != 2 {
		t.Fatalf("dropped %d, ok %v", dropped, ok)
	}
	got := w.queue[0]
	if want := []Point{a, b, again}; !reflect.DeepEqual(got, want) {
		t.Errorf("kept %+v, want %+v", got, want)
	}
	for i, p := range got[len(got):cap(got)] {
		if !reflect.DeepEqual(p, Point{}) {
			t.Errorf("a point is left %d behind the end", i+1)
		}
	}
}

func TestQuotaDoesNotReserveSeriesForSkippedPoints(t *testing.T) {
	w := NewWriter(nil, NewRegistry(2), WriterConfig{}, nil)
	a, b, c := gaugePoint("m", 0, 1), gaugePoint("m", 1, 2), gaugePoint("m", 2, 3)
	if accepted, dropped, ok := w.EnqueueLimited([]Point{a, b}, 1); !ok || accepted != 1 || dropped != 0 {
		t.Fatalf("accepted %d, series drops %d, ok %v", accepted, dropped, ok)
	}
	if dropped, ok := w.Enqueue([]Point{c}); !ok || dropped != 0 {
		t.Fatalf("skipped point took the last series slot: dropped %d, ok %v", dropped, ok)
	}
}
