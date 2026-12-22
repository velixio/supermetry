package ingest

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/realtime"
	"supermetry/internal/session"
)

type benchmarkStore struct{}

func (benchmarkStore) Touch(session.Hit) session.Result            { return session.Result{} }
func (benchmarkStore) Dirty(int) []session.Snapshot                { return nil }
func (benchmarkStore) ActiveSince(int32, time.Time) (int, []int32) { return 0, nil }
func (benchmarkStore) Restore([]session.Snapshot)                  {}
func (benchmarkStore) Expire(time.Time) int                        { return 0 }

func BenchmarkRecordAcceptedActivity(b *testing.B) {
	hit := session.Hit{SiteID: 1, TS: time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC), Kind: 0, PathID: 1, Country: "US", City: 2, Browser: 3, Source: 4}
	b.Run("without_recorder", func(b *testing.B) {
		store := benchmarkStore{}
		b.ReportAllocs()
		for b.Loop() {
			recordAcceptedActivity(store, hit, 5, hit.TS)
		}
	})
	b.Run("with_recorder", func(b *testing.B) {
		store := session.NewMemory(16, nil)
		b.ReportAllocs()
		for b.Loop() {
			recordAcceptedActivity(store, hit, 5, hit.TS)
		}
	})
	b.Run("with_open_stream", func(b *testing.B) {
		store := session.NewMemory(16, nil)
		hub := realtime.NewHub(realtime.HubOptions{Source: store})
		defer hub.Close()
		stream, err := hub.Subscribe("bench", 0, []int32{1})
		if err != nil {
			b.Fatal(err)
		}
		go func() {
			for {
				if _, _, err := stream.Next(context.Background()); err != nil {
					return
				}
			}
		}()
		live := hit
		live.TS = time.Now()
		b.ReportAllocs()
		for b.Loop() {
			recordAcceptedActivity(store, live, 5, live.TS)
		}
	})
}
