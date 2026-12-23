package api

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"sync"
	"time"

	"supermetry/internal/health"
	"supermetry/internal/realtime"
)

const (
	maxStreamSites = 50
	// streamWriteTimeout ends a stream whose client stopped reading. It is set
	// again for each write and replaces the server-wide write timeout, which
	// would cut every stream after a minute.
	streamWriteTimeout = 10 * time.Second
	// streamCloseTimeout replaces it once the server stops, so that a client that
	// stopped reading does not hold up the shutdown.
	streamCloseTimeout  = time.Second
	streamAccessTimeout = 5 * time.Second
)

// organizationFromQuery lets an EventSource, which cannot send headers, select
// the organization with ?org=. Like the header, it only picks one of the
// caller's own memberships, and the header wins when both are present.
func organizationFromQuery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const header = "X-Supermetry-Org"
		if org := r.URL.Query().Get("org"); org != "" && r.Header.Get(header) == "" {
			r = r.Clone(r.Context())
			r.Header.Set(header, org)
		}
		next.ServeHTTP(w, r)
	})
}

// realtimeStreamHandler serves live updates as server-sent events. auth is
// asked again while the stream is open, see Subscriber.Next.
func realtimeStreamHandler(hub *realtime.Hub, auth Authenticator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if hub == nil {
			writeProblem(w, newProblem(http.StatusNotFound, "https://supermetry.com/problems/realtime-stream-disabled", "Not found", "realtime streaming is turned off on this server"))
			return
		}
		siteIDs, problem := streamSites(r)
		if problem != nil {
			writeProblem(w, *problem)
			return
		}
		principal, ok := r.Context().Value(principalContextKey{}).(Principal)
		if !ok {
			writeProblem(w, unauthorized())
			return
		}
		if problem := streamAccess(r, principal, siteIDs); problem != nil {
			writeProblem(w, *problem)
			return
		}
		header := w.Header()
		header.Set("Cache-Control", "no-store, no-transform")
		if r.Method == http.MethodHead {
			header.Set("Content-Type", "text/event-stream")
			return
		}
		sub, err := hub.Subscribe(streamOwner(principal), principal.OrgID, siteIDs)
		if err != nil {
			writeStreamRefusal(w, err)
			return
		}
		defer sub.Close()

		stream := newStreamWriter(w, hub.Context())
		defer stream.finish()
		header.Set("Content-Type", "text/event-stream")
		header.Set("X-Accel-Buffering", "no") // nginx: pass frames on at once
		// Spread reconnects, so a restart does not bring every client back at once.
		if !stream.write(fmt.Appendf(nil, "retry: %d\n\n", 2000+rand.IntN(3000))) {
			return
		}
		for {
			frames, recheck, err := sub.Next(r.Context())
			if err != nil {
				return
			}
			if recheck {
				if !streamStillAllowed(r, auth, principal, siteIDs) {
					return
				}
				continue
			}
			if !stream.write(frames...) {
				return
			}
			health.RealtimeFramesSent.Add(uint64(len(frames)))
		}
	}
}

// streamWriter writes frames with a deadline that starts again for each write
// and shrinks, also for a write that is already waiting, when closing ends.
type streamWriter struct {
	w           http.ResponseWriter
	control     *http.ResponseController
	stopWaiting func() bool
	shortened   chan struct{}

	mu      sync.Mutex // orders the deadline changes of the two goroutines
	timeout time.Duration
}

func newStreamWriter(w http.ResponseWriter, closing context.Context) *streamWriter {
	s := &streamWriter{w: w, control: http.NewResponseController(w), timeout: streamWriteTimeout, shortened: make(chan struct{})}
	s.stopWaiting = context.AfterFunc(closing, func() {
		defer close(s.shortened)
		s.mu.Lock()
		s.timeout = streamCloseTimeout
		s.mu.Unlock()
		s.extend()
	})
	return s
}

func (s *streamWriter) extend() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.control.SetWriteDeadline(time.Now().Add(s.timeout))
}

func (s *streamWriter) write(frames ...[]byte) bool {
	s.extend()
	for _, frame := range frames {
		if _, err := s.w.Write(frame); err != nil {
			return false
		}
	}
	return s.control.Flush() == nil
}

// finish must run before the handler returns, since the connection may then
// serve another request. The deadline of the last write may have passed; a new
// one lets the response end properly.
func (s *streamWriter) finish() {
	if !s.stopWaiting() {
		<-s.shortened
	}
	s.extend()
}

// streamSites reads the repeated site_id parameter.
func streamSites(r *http.Request) ([]int32, *Problem) {
	values := r.URL.Query()["site_id"]
	if len(values) == 0 || len(values) > maxStreamSites {
		problem := badRequest(fmt.Sprintf("site_id must be given 1 to %d times", maxStreamSites))
		return nil, &problem
	}
	siteIDs := make([]int32, 0, len(values))
	seen := make(map[int32]bool, len(values))
	for _, value := range values {
		id, err := strconv.ParseInt(value, 10, 32)
		if err != nil || id < 1 {
			problem := badRequest("site_id must be a positive integer")
			return nil, &problem
		}
		if !seen[int32(id)] {
			seen[int32(id)] = true
			siteIDs = append(siteIDs, int32(id))
		}
	}
	return siteIDs, nil
}

// streamAccess applies the checks of the realtime routes to every site. One
// denied site refuses the whole stream, in the same words as an unknown site.
func streamAccess(r *http.Request, principal Principal, siteIDs []int32) *Problem {
	for _, id := range siteIDs {
		if !siteAllowed(r, principal, id) {
			problem := notFound("site not found")
			return &problem
		}
	}
	if !principal.hasScope("stats:read") {
		problem := forbidden("the credential does not grant the required scope")
		return &problem
	}
	return nil
}

// streamStillAllowed repeats authentication and the site checks for an open
// stream. It fails closed: when the database cannot answer, the stream ends and
// the client's reconnect gets the definite status.
func streamStillAllowed(r *http.Request, auth Authenticator, opened Principal, siteIDs []int32) bool {
	ctx, cancel := context.WithTimeout(r.Context(), streamAccessTimeout)
	defer cancel()
	principal, ok, err := auth.Authenticate(r.WithContext(ctx))
	return err == nil && ok && principal.UserID == opened.UserID && streamAccess(r, principal, siteIDs) == nil
}

// streamOwner is the person a stream counts for: an admin who is signed in as
// another user uses their own limit, not that user's.
func streamOwner(principal Principal) string {
	person := principal.UserID
	if principal.ImpersonatedBy != 0 {
		person = principal.ImpersonatedBy
	}
	if person != 0 {
		return "user:" + strconv.FormatInt(person, 10)
	}
	return principal.CredentialID
}

func writeStreamRefusal(w http.ResponseWriter, err error) {
	w.Header().Set("Retry-After", "30")
	switch {
	case errors.Is(err, realtime.ErrOwnerLimit):
		writeProblem(w, newProblem(http.StatusTooManyRequests, "https://supermetry.com/problems/realtime-stream-limit", "Too many streams", "close another live view or use polling"))
	case errors.Is(err, realtime.ErrOrgLimit):
		writeProblem(w, newProblem(http.StatusTooManyRequests, "https://supermetry.com/problems/realtime-stream-limit", "Too many streams", "the organization has too many open live views; use polling"))
	default:
		writeProblem(w, newProblem(http.StatusServiceUnavailable, "https://supermetry.com/problems/realtime-stream-unavailable", "Service unavailable", "the server cannot open another stream now"))
	}
}
