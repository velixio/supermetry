package platformhttp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"testing"
)

func TestAppServiceErrorKeepsQuietOnlyForAClientThatLeft(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	canceled := fmt.Errorf("read: %w", context.Canceled)
	for _, c := range []struct {
		name  string
		left  bool
		err   error
		quiet bool
	}{
		{"the client left", true, canceled, true},
		{"the client left, but something else failed", true, errors.New("disk full"), false},
		{"canceled while the client waits", false, canceled, false},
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
