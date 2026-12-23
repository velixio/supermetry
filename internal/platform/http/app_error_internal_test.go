package platformhttp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"supermetry/internal/testpg"
)

// closedConnError is what pgx really returns for a closed connection.
func closedConnError(t *testing.T) error {
	t.Helper()
	pool, _ := testpg.New(t)
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	_ = conn.Conn().Close(context.Background())
	_, err = conn.Exec(context.Background(), "select 1")
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("closed connection: %v", err)
	}
	return fmt.Errorf("list issues: %w", err)
}

func TestAppServiceErrorKeepsQuietOnlyForAClientThatLeft(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	canceled := fmt.Errorf("read: %w", context.Canceled)
	closed := closedConnError(t)
	ended := &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
	for _, c := range []struct {
		name  string
		left  bool
		err   error
		quiet bool
	}{
		{"the client left", true, canceled, true},
		{"the client left, but something else failed", true, errors.New("disk full"), false},
		{"canceled while the client waits", false, canceled, false},
		{"the client left, and pgx found its connection closed", true, closed, true},
		{"the connection closed while the client waits", false, closed, false},
		{"an administrator ended the read while the client waits", false, ended, false},
	} {
		log.Reset()
		ctx, cancel := context.WithCancel(context.Background())
		if c.left {
			cancel()
		}
		res := httptest.NewRecorder()
		appServiceError(res, httptest.NewRequest("GET", "/", nil).WithContext(ctx), c.err)
		cancel()
		if quiet := log.Len() == 0 && res.Body.Len() == 0; quiet != c.quiet {
			t.Errorf("%s: quiet = %v, log %q, answer %q", c.name, quiet, log.String(), res.Body)
		}
	}
}
