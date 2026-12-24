package outage

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestLogHasOneLineAtTheStartEachMinuteAndAtTheEnd(t *testing.T) {
	var out bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(before)

	l := Log{Start: "begins", Still: "goes-on", End: "is-over"}
	l.Ended()
	for range 3 {
		l.Failed(errors.New("no database"))
	}
	l.logged = l.logged.Add(-logEvery)
	l.Failed(errors.New("no database"))
	l.Failed(errors.New("no database"))
	l.Ended()
	l.Ended()
	l.Failed(errors.New("no database"))

	for text, want := range map[string]int{"msg=begins": 2, "msg=goes-on": 1, "msg=is-over": 1} {
		if got := strings.Count(out.String(), text); got != want {
			t.Errorf("%d lines with %q, want %d:\n%s", got, text, want, &out)
		}
	}
	if l.since.IsZero() || time.Since(l.since) > time.Minute {
		t.Error("the second outage does not count from its own start")
	}
}
