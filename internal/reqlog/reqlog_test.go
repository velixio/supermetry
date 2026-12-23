package reqlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestFailureIsQuietOnlyWhenTheClientHasLeft(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	gone, leave := context.WithCancel(context.Background())
	leave()
	for _, c := range []struct {
		name   string
		ctx    context.Context
		cause  error
		logged bool
	}{
		{"canceled, client left", gone, fmt.Errorf("read: %w", context.Canceled), false},
		{"connection closed, client left", gone, fmt.Errorf("read: %w", pgconn.ErrConnClosed), false},
		{"other error, client left", gone, errors.New("broken"), true},
		{"canceled, client waits", context.Background(), context.Canceled, true},
		{"connection closed, client waits", context.Background(), pgconn.ErrConnClosed, true},
	} {
		var log bytes.Buffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
		Failure(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil).WithContext(c.ctx), "failed", c.cause)
		if (log.Len() > 0) != c.logged {
			t.Errorf("%s: log = %q", c.name, &log)
		}
	}
}
