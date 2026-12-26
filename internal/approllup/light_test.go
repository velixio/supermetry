package approllup

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestLightChoice(t *testing.T) {
	now := time.Unix(10000, 0)
	l := NewLight(nil, nil, func() time.Time { return now })
	var got []int32
	l.rebuild = func(ctx context.Context, id int32, _ time.Time) error {
		got = append(got, id)
		now = now.Add(cheapDay)
		switch id {
		case 2:
			now = now.Add(time.Nanosecond)
		case 3:
			return errors.New("failed")
		case 4:
			l.Stored(id)
		}
		return nil
	}
	check := func(want ...int32) {
		t.Helper()
		got = nil
		l.Refresh(t.Context())
		if !slices.Equal(got, want) {
			t.Fatalf("refreshed %v, want %v", got, want)
		}
	}
	check()
	for _, id := range []int32{1, 1, 2, 3, 4} {
		l.Stored(id)
	}
	check(1, 2, 3, 4)
	for _, id := range []int32{1, 2, 3} {
		l.Stored(id)
	}
	check(4, 1)
	l.fullDay(4, func() error { return nil })
	check()
	l.fullDay(2, func() error { l.Stored(2); return nil })
	l.fullDay(1, func() error { now = now.Add(time.Second); return nil })
	l.Stored(1)
	check(2)
	check()
}

func TestLightBudgetAndRotation(t *testing.T) {
	now := time.Unix(10000, 0)
	l := NewLight(nil, nil, func() time.Time { return now })
	var got []int32
	l.rebuild = func(ctx context.Context, id int32, _ time.Time) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded rebuild")
		}
		got = append(got, id)
		l.Stored(id)
		now = now.Add(cheapDay)
		return nil
	}
	for id := int32(1); id <= 30; id++ {
		l.Stored(id)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	l.Refresh(ctx)
	if len(got) != 0 {
		t.Fatal("ran after stop")
	}
	for range 2 {
		l.Refresh(t.Context())
		now = now.Add(time.Minute)
	}
	if len(got) != 50 {
		t.Fatalf("ran %d rebuilds", len(got))
	}
	for i, id := range got {
		if id != int32(i%30+1) {
			t.Fatalf("rotation %v", got)
		}
	}
}

func TestLightBusyAndQuiet(t *testing.T) {
	now := time.Unix(10000, 0)
	l := NewLight(nil, nil, func() time.Time { return now })
	count := 0
	l.rebuild = func(context.Context, int32, time.Time) error { count++; return nil }
	for range 62 {
		l.Stored(7)
		l.Refresh(t.Context())
		now = now.Add(time.Minute)
	}
	if count != 60 {
		t.Fatalf("first 62 minutes: %d", count)
	}
	l.Refresh(t.Context())
	if count != 61 {
		t.Fatal("pending app lost")
	}
	for range 15 {
		now = now.Add(time.Minute)
		l.Refresh(t.Context())
	}
	if count != 61 || len(l.wake) != 0 {
		t.Fatal("work while idle")
	}
	l.Stored(7)
	l.Refresh(t.Context())
	now = now.Add(time.Minute)
	l.Stored(7)
	l.Refresh(t.Context())
	if count != 63 {
		t.Fatal("did not resume minute refreshes")
	}
}

func TestLightSleepsUntilWorkAndStopsDuringRebuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		l := NewLight(nil, nil, time.Now)
		started := make(chan int32, 1)
		l.rebuild = func(ctx context.Context, id int32, _ time.Time) error {
			started <- id
			<-ctx.Done()
			if !errors.Is(ctx.Err(), context.Canceled) {
				t.Errorf("rebuild: %v", ctx.Err())
			}
			return ctx.Err()
		}
		done := make(chan error, 1)
		go func() { done <- l.Run(ctx) }()
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("idle rebuild")
		}
		l.Stored(7)
		l.Stored(8)
		start := time.Now()
		if id := <-started; id != 7 || time.Since(start) != time.Minute {
			t.Fatal("first turn", id, time.Since(start))
		}
		stop()
		if err := <-done; err != nil || len(started) != 0 {
			t.Fatal("stop", err)
		}
	})
}

func TestLightBudgetInterruptsSlowApp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := NewLight(nil, nil, time.Now)
		var got []int32
		l.rebuild = func(ctx context.Context, id int32, _ time.Time) error {
			got = append(got, id)
			if id == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}
		l.Stored(1)
		l.Stored(2)
		start := time.Now()
		l.Refresh(t.Context())
		if time.Since(start) != lightBudget || !slices.Equal(got, []int32{1}) {
			t.Fatal(time.Since(start), got)
		}
		l.Stored(1)
		l.Refresh(t.Context())
		if !slices.Equal(got, []int32{1, 2}) {
			t.Fatal(got)
		}
	})
}
