package replay

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

// restarted is the handler of a new server that has the visits and the entries of h.
func restarted(h *Handler) *Handler { return NewHandler(h.deps, WithClock(h.clock)) }

func sendPart(t *testing.T, h *Handler, sequence int, page bool) int {
	t.Helper()
	return requestChunk(h, sequence, page, "", gzipBody(t, []byte("chunk")), "192.0.2.1:1234", "test-agent").Code
}

func TestARecordingGoesOnAfterARestart(t *testing.T) {
	h, sessions, blob, index, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	for part := range 6 {
		if part == 2 {
			h = restarted(h)
		}
		if code := sendPart(t, h, part, part == 0); code != http.StatusAccepted {
			t.Fatalf("part %d: status = %d, want 202", part, code)
		}
	}
	if len(blob.keys) != 6 || len(slices.Compact(blob.keys)) != 1 || index.looks != 1 {
		t.Fatalf("parts stored in %v after %d looks, want 6 in one file after 1", blob.keys, index.looks)
	}
	if code := sendPart(t, h, 3, false); code != http.StatusBadRequest {
		t.Fatalf("a repeated part: status = %d, want 400", code)
	}
}

// What a server refuses for a page that it knows, it refuses after a restart too, and
// without a look at the database.
func TestARestartOpensNoRecordingThatWasNotAllowed(t *testing.T) {
	_, _, _, _, visitorID := newReplayTestHandler(t, replayInput(100))
	for _, test := range []struct {
		name  string
		input sites.ReplaySiteInput
		setup func(*session.Memory, session.Result, *http.Request)
		code  int
	}{
		{"not chosen by the sample rate", replayInput(lowestRate(t, visitorID) - 1), nil, http.StatusForbidden},
		{"a sample rate of zero", replayInput(0), nil, http.StatusBadRequest},
		{"switched off", sites.ReplaySiteInput{}, nil, http.StatusBadRequest},
		{"GPC", replayInput(100), func(_ *session.Memory, _ session.Result, r *http.Request) { r.Header.Set("Sec-GPC", "1") }, http.StatusForbidden},
		{"DNT", replayInput(100), func(_ *session.Memory, _ session.Result, r *http.Request) { r.Header.Set("DNT", "1") }, http.StatusForbidden},
		{"without the consent that the project asks for", func() sites.ReplaySiteInput {
			input := replayInput(100)
			consent := "always"
			input.Consent = &consent
			return input
		}(), nil, http.StatusForbidden},
		{"other settings", replayInput(100), func(_ *session.Memory, _ session.Result, r *http.Request) {
			query := r.URL.Query()
			query.Set("v", "other")
			r.URL.RawQuery = query.Encode()
		}, http.StatusForbidden},
		{"another visitor", replayInput(100), func(_ *session.Memory, _ session.Result, r *http.Request) { r.RemoteAddr = "192.0.2.9:1" }, http.StatusAccepted},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, sessions, blob, index, visitorID := newReplayTestHandler(t, test.input)
			visit := touchReplaySession(t, sessions, visitorID)
			index.updates = []IndexUpdate{{SiteID: 7, SessionID: visit.SessionID, Day: time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)}}
			request := newChunkRequest(t, h, gzipBody(t, []byte("chunk")))
			request.URL.RawQuery = strings.Replace(request.URL.RawQuery, "&q=0&p=1", "&q=5&p=0", 1)
			if test.setup != nil {
				test.setup(sessions, visit, request)
			}
			response := httptest.NewRecorder()
			h.Chunk(response, request)
			if response.Code != test.code || len(blob.keys) != 0 || index.looks != 0 {
				t.Fatalf("status = %d, %d parts stored, %d looks; want %d, 0, 0", response.Code, len(blob.keys), index.looks, test.code)
			}
		})
	}
}

// A part of a page that the server never saw begins no recording. The recorder begins a
// new page, and then it goes on.
func TestAPartWithoutARecordingIsRefused(t *testing.T) {
	h, sessions, blob, index, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	for range 3 {
		if code := sendPart(t, h, 5, false); code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", code)
		}
	}
	if len(blob.keys) != 0 || index.looks != 1 {
		t.Fatalf("%d parts stored after %d looks, want 0 after 1", len(blob.keys), index.looks)
	}
	h.clock = replayTestClock{now: h.clock.Now().Add(unrecordedKept)}
	if code := sendPart(t, h, 5, false); code != http.StatusBadRequest || index.looks != 2 {
		t.Fatalf("status = %d after %d looks, want 400 after 2", code, index.looks)
	}
	for part, page := range []bool{true, false} {
		if code := sendPart(t, h, 6+part, page); code != http.StatusAccepted {
			t.Fatalf("part %d: status = %d, want 202", 6+part, code)
		}
	}
}

func TestAPartIsNotRefusedWhileTheDatabaseIsAway(t *testing.T) {
	h, sessions, blob, index, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	index.recorded = func(IndexUpdate) (bool, error) { return false, errors.New("away") }
	if code := sendPart(t, h, 5, false); code != http.StatusServiceUnavailable || len(blob.keys) != 0 {
		t.Fatalf("status = %d, want 503", code)
	}
	index.recorded = func(IndexUpdate) (bool, error) { return true, nil }
	if code := sendPart(t, h, 6, false); code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", code)
	}
}

func TestTheVisitsWithoutARecordingAreLimited(t *testing.T) {
	h, _, _, index, _ := newReplayTestHandler(t, replayInput(100))
	now := h.clock.Now()
	for visit := range int64(maxUnrecorded + 50) {
		if found, err := h.recorded(context.Background(), uploadKey{7, visit}, now, now); found || err != nil {
			t.Fatal(found, err)
		}
	}
	if len(h.unrecorded) != maxUnrecorded {
		t.Fatalf("%d visits remembered, want %d", len(h.unrecorded), maxUnrecorded)
	}
	later := now.Add(unrecordedKept)
	if _, err := h.recorded(context.Background(), uploadKey{7, -1}, now, later); err != nil || len(h.unrecorded) != 1 {
		t.Fatalf("%d visits remembered after their time, want 1", len(h.unrecorded))
	}
	if index.looks != maxUnrecorded+51 {
		t.Fatalf("%d looks", index.looks)
	}
}

func restartFixture(t *testing.T) (*pgxpool.Pool, time.Time) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day.AddDate(0, -1, 0), day.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	return pool, day
}

// runWriter stores updates as a server does that starts and stops.
func runWriter(t *testing.T, pool *pgxpool.Pool, updates ...IndexUpdate) {
	t.Helper()
	writer := NewIndexWriter(pool, time.Hour, func() { t.Error("unexpected drop") })
	for _, update := range updates {
		writer.Add(update)
	}
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if err := writer.Run(stopped); err != nil {
		t.Fatal(err)
	}
}

func TestARecordingKeepsItsEntryAfterARestart(t *testing.T) {
	pool, day := restartFixture(t)
	ctx := context.Background()
	// The visit began in a time zone where the day began in the month before.
	at := day.Add(-10 * time.Hour)
	update := func(session int64, day time.Time, after time.Duration) IndexUpdate {
		return IndexUpdate{SiteID: 1, SessionID: session, Day: day, At: at.Add(after), Bytes: 10, Page: true}
	}
	runWriter(t, pool, update(7, day, 0), update(8, day, 0))
	runWriter(t, pool, update(7, day, 11*time.Hour), update(9, day, 11*time.Hour))
	runWriter(t, pool, update(7, day, 12*time.Hour), update(8, day.AddDate(0, 0, 1), 30*time.Hour)) // that is another file
	var got string
	if err := pool.QueryRow(ctx, `select string_agg(concat_ws(' ',session_id,extract(epoch from started_at-$1)::int/3600,extract(epoch from last_seen_at-$1)::int/3600,bytes,pages),', ' order by session_id,started_at)
from replay_sessions`, at).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "7 0 12 30 3, 8 0 0 10 1, 8 30 30 10 1, 9 11 11 10 1"; got != want {
		t.Fatalf("entries: %s, want %s", got, want)
	}

	writer := NewIndexWriter(pool, time.Hour, nil)
	for _, look := range []struct {
		site    int32
		session int64
		day     time.Time
		want    bool
	}{{1, 7, day, true}, {1, 7, day.AddDate(0, 0, 1), false}, {2, 7, day, false}, {1, 10, day, false}} {
		if found, err := writer.Recorded(ctx, look.site, look.session, look.day); err != nil || found != look.want {
			t.Errorf("Recorded(%d, %d, %s) = %v, %v; want %v", look.site, look.session, look.day.Format(time.DateOnly), found, err, look.want)
		}
	}
}
