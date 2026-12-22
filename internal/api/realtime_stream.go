package api

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"supermetry/internal/health"
	"supermetry/internal/realtime"
)

const (
	maxStreamSites = 50
	// streamWriteTimeout ends a stream whose client stopped reading. It is set
	// again for each write and replaces the server-wide write timeout, which
	// would cut every stream after a minute.
	streamWriteTimeout  = 10 * time.Second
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
		sub, err := hub.Subscribe(streamOwner(principal), siteIDs)
		if err != nil {
			writeStreamRefusal(w, err)
			return
		}
		defer sub.Close()

		control := http.NewResponseController(w)
		// The deadline of the last write may have passed; let the response end properly.
		defer func() { _ = control.SetWriteDeadline(time.Now().Add(streamWriteTimeout)) }()
		header.Set("Content-Type", "text/event-stream")
		header.Set("X-Accel-Buffering", "no") // nginx: pass frames on at once
		// Spread reconnects, so a restart does not bring every client back at once.
		if !writeStream(w, control, fmt.Appendf(nil, "retry: %d\n\n", 2000+rand.IntN(3000))) {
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
			if !writeStream(w, control, frames...) {
				return
			}
			health.RealtimeFramesSent.Add(uint64(len(frames)))
		}
	}
}

func writeStream(w http.ResponseWriter, control *http.ResponseController, frames ...[]byte) bool {
	_ = control.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	for _, frame := range frames {
		if _, err := w.Write(frame); err != nil {
			return false
		}
	}
	return control.Flush() == nil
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
	principal, ok := auth.Authenticate(r.WithContext(ctx))
	return ok && principal.UserID == opened.UserID && streamAccess(r, principal, siteIDs) == nil
}

func streamOwner(principal Principal) string {
	if principal.UserID != 0 {
		return "user:" + strconv.FormatInt(principal.UserID, 10)
	}
	return principal.CredentialID
}

func writeStreamRefusal(w http.ResponseWriter, err error) {
	w.Header().Set("Retry-After", "30")
	switch {
	case errors.Is(err, realtime.ErrOwnerLimit):
		writeProblem(w, newProblem(http.StatusTooManyRequests, "https://supermetry.com/problems/realtime-stream-limit", "Too many streams", "close another live view or use polling"))
	default:
		writeProblem(w, newProblem(http.StatusServiceUnavailable, "https://supermetry.com/problems/realtime-stream-unavailable", "Service unavailable", "the server cannot open another stream now"))
	}
}
