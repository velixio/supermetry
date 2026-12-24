package siteexport_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/privacy"
	"supermetry/internal/siteexport"
)

// lazyPool never connects.
func lazyPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig("postgres://127.0.0.1:1/none")
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = maxConns
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestPlacesFollowTheConnections(t *testing.T) {
	ctx := context.Background()
	for maxConns, places := range map[int32]int{1: 1, 4: 1, 15: 1, 16: 2, 64: 2} {
		e := siteexport.New(lazyPool(t, maxConns))
		var release func()
		for range places {
			var err error
			if release, err = e.Begin(ctx, time.Minute); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.Begin(ctx, time.Millisecond); !errors.Is(err, siteexport.ErrBusy) {
			t.Errorf("%d connections, export %d: %v, want ErrBusy", maxConns, places+1, err)
		}
		short, cancel := context.WithTimeout(ctx, time.Millisecond)
		if _, err := e.Begin(short, 0); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%d connections, cancelled wait: %v", maxConns, err)
		}
		cancel()
		time.AfterFunc(10*time.Millisecond, release)
		if _, err := e.Begin(ctx, time.Minute); err != nil {
			t.Errorf("%d connections, after a release: %v", maxConns, err)
		}
	}
}

func TestFailedExportIsNoZIP(t *testing.T) {
	e := siteexport.New(lazyPool(t, 1))
	e.SetTrackingMode(privacy.Identified)
	var output bytes.Buffer
	if err := e.Write(context.Background(), &output, 7, day("2026-10-01"), day("2026-10-02")); err == nil {
		t.Fatal("want an error without a database")
	}
	if _, err := zip.NewReader(bytes.NewReader(output.Bytes()), int64(output.Len())); err == nil {
		t.Fatal("the failed export opens as a ZIP")
	}
}
