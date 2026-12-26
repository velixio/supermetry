package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/config"
	"supermetry/internal/health"
	"supermetry/internal/platform/admin"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authn"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	"supermetry/internal/realtime"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/testapi"
)

const streamPath = "/api/private/realtime/stream"

// streamRig is a real HTTP server whose hub advances only when told to.
type streamRig struct {
	t      *testing.T
	server *httptest.Server
	store  *session.Memory
	hub    *realtime.Hub
	ticks  chan time.Time

	mu  sync.Mutex
	now time.Time
}

func (rig *streamRig) clock() time.Time {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.now
}

// advance moves the clock and runs one tick. The unbuffered send returns once
// the hub has finished the tick before it.
func (rig *streamRig) advance(by time.Duration) {
	rig.mu.Lock()
	rig.now = rig.now.Add(by)
	now := rig.now
	rig.mu.Unlock()
	rig.ticks <- now
}

func (rig *streamRig) view(site int32, visitor int64) {
	now := rig.clock()
	rig.store.Touch(session.Hit{SiteID: site, TS: now, VisitorID: visitor, PathID: 5, Country: "FR"})
	rig.store.RecordActivity(session.Activity{SiteID: site, Timestamp: now, VisitorID: visitor, PathID: 5, Country: "FR"})
}

type rigOptions struct {
	auth      api.Authenticator
	sites     sites.Registry
	mode      privacy.Mode
	perUser   int
	max       int
	start     time.Time
	configure func(*http.Server)
}

func newStreamRig(t *testing.T, opts rigOptions) *streamRig {
	t.Helper()
	if opts.start.IsZero() {
		opts.start = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	}
	rig := &streamRig{t: t, store: session.NewMemory(4, nil), ticks: make(chan time.Time), now: opts.start}
	rig.hub = realtime.NewHub(realtime.HubOptions{
		Source: rig.store, Now: rig.clock, Ticks: rig.ticks, MaxStreamsPerOwner: opts.perUser, MaxStreams: opts.max, CountsOnly: opts.mode != privacy.Identified,
	})
	rig.server = httptest.NewUnstartedServer(api.NewRouter(api.Deps{
		Config:      config.Config{Tracking: config.TrackingMode{Mode: opts.mode}},
		PrivateAuth: opts.auth, Sites: opts.sites, Sessions: rig.store, Now: rig.clock, RealtimeStream: rig.hub,
	}))
	if opts.configure != nil {
		opts.configure(rig.server.Config)
	}
	rig.server.Start()
	t.Cleanup(func() {
		rig.hub.Close()
		rig.server.Close()
	})
	return rig
}

type streamFrame struct {
	id, event string
	data      map[string]any
}

type openStream struct {
	t        *testing.T
	response *http.Response
	reader   *bufio.Reader
	cancel   context.CancelFunc
}

func (rig *streamRig) open(query string, headers http.Header) *openStream {
	rig.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	rig.t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rig.server.URL+streamPath+"?"+query, nil)
	if err != nil {
		rig.t.Fatal(err)
	}
	for name, values := range headers {
		request.Header[name] = values
	}
	response, err := rig.server.Client().Do(request)
	if err != nil {
		rig.t.Fatal(err)
	}
	rig.t.Cleanup(func() { response.Body.Close() })
	return &openStream{t: rig.t, response: response, reader: bufio.NewReader(response.Body), cancel: cancel}
}

// connect opens a stream and reads the reconnect hint, after which the
// subscription is known to exist.
func (rig *streamRig) connect(query string, headers http.Header) *openStream {
	rig.t.Helper()
	stream := rig.open(query, headers)
	if stream.response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(stream.response.Body)
		rig.t.Fatalf("status=%d body=%s", stream.response.StatusCode, body)
	}
	if line, err := stream.reader.ReadString('\n'); err != nil || !strings.HasPrefix(line, "retry: ") {
		rig.t.Fatalf("first line=%q err=%v", line, err)
	}
	if _, err := stream.reader.ReadString('\n'); err != nil {
		rig.t.Fatal(err)
	}
	return stream
}

func (s *openStream) next() (streamFrame, error) {
	var frame streamFrame
	for {
		line, err := s.reader.ReadString('\n')
		if err != nil {
			return frame, err
		}
		line = strings.TrimSuffix(line, "\n")
		name, value, _ := strings.Cut(line, ": ")
		switch name {
		case "":
			return frame, nil
		case "id":
			frame.id = value
		case "event":
			frame.event = value
		case "data":
			if err := json.Unmarshal([]byte(value), &frame.data); err != nil {
				return frame, err
			}
		}
	}
}

// want reads up to the next frame of the given kind; heartbeats may come first.
func (s *openStream) want(event string) streamFrame {
	s.t.Helper()
	for {
		frame, err := s.next()
		if err != nil {
			s.t.Fatalf("waiting for %s: %v", event, err)
		}
		if frame.event == event {
			return frame
		}
		if frame.event != "heartbeat" {
			s.t.Fatalf("got %s %v, want %s", frame.event, frame.data, event)
		}
	}
}

// wantEnd reads until the server closes the stream and fails on any site data.
func (s *openStream) wantEnd() {
	s.t.Helper()
	for {
		frame, err := s.next()
		if err == io.EOF {
			return
		}
		if err != nil {
			s.t.Fatalf("stream did not end cleanly: %v", err)
		}
		if frame.event != "heartbeat" {
			s.t.Fatalf("got %s after access ended", frame.event)
		}
	}
}

type streamClock func() time.Time

func (c streamClock) Now() time.Time { return c() }

func bearer(headers ...string) http.Header {
	result := http.Header{"Authorization": {"Bearer test-key"}}
	for i := 0; i < len(headers); i += 2 {
		result.Set(headers[i], headers[i+1])
	}
	return result
}

type streamRegistry map[int32]sites.Site

func (r streamRegistry) ByPublicID(string) (sites.Site, bool) { return sites.Site{}, false }
func (r streamRegistry) Site(id int32) (sites.Site, bool)     { site, ok := r[id]; return site, ok }
func (r streamRegistry) All() []sites.Site                    { return nil }

var streamTestSites = streamRegistry{1: {ID: 1, OrgID: 1}, 2: {ID: 2, OrgID: 1}}

func TestRealtimeStreamDeliversFramesForSeveralSites(t *testing.T) {
	rig := newStreamRig(t, rigOptions{auth: api.StaticKey("test-key"), sites: streamTestSites, mode: privacy.Identified})
	stream := rig.connect("site_id=1&site_id=2&site_id=1", bearer())
	for name, want := range map[string]string{
		"Content-Type": "text/event-stream", "Cache-Control": "no-store, no-transform", "X-Accel-Buffering": "no", "Content-Encoding": "",
	} {
		if got := stream.response.Header.Get(name); got != want {
			t.Errorf("%s=%q, want %q", name, got, want)
		}
	}
	rig.view(1, 7)
	rig.advance(time.Second)
	// One for each site. The hub publishes the sites of a tick in any order, and
	// the stream may read between two of them.
	active := map[any]any{}
	for range 2 {
		snapshot := stream.want("snapshot")
		active[snapshot.data["site_id"]] = snapshot.data["active_visitors"]
	}
	if len(active) != 2 || active[1.0] != 1.0 || active[2.0] != 0.0 {
		t.Fatalf("active visitors by site: %v, want 1 for site 1 and 0 for site 2", active)
	}
	rig.view(2, 9)
	rig.advance(time.Second)
	event := stream.want("event")
	item := event.data["items"].([]any)[0].(map[string]any)
	if event.data["site_id"] != 2.0 || item["page"] != "5" || item["country_code"] != "FR" || item["kind"] != "pageview" {
		t.Fatalf("event=%v", event.data)
	}
	delta := stream.want("delta")
	if delta.data["active_visitors"] != 1.0 || delta.id == "" {
		t.Fatalf("delta=%+v", delta)
	}
	// The lists that come at most every five seconds were not due with the pageview.
	rig.advance(15 * time.Second)
	if lists := stream.want("delta"); delta.data["top_entry_pages"] != nil || len(lists.data["top_entry_pages"].([]any)) != 1 || lists.data["active_visitors"] != nil {
		t.Fatalf("delta=%v, then %v", delta.data, lists.data)
	}
	if beat, err := stream.next(); err != nil || beat.event != "heartbeat" {
		t.Fatalf("frame=%+v err=%v, want a heartbeat", beat, err)
	}

	// Resuming never replays a gap: the client starts from a full snapshot.
	resumed := rig.connect("site_id=2", bearer("Last-Event-ID", delta.id))
	rig.advance(time.Second)
	if got := resumed.want("snapshot"); got.data["active_visitors"] != 1.0 || len(got.data["recent_activity"].([]any)) != 1 {
		t.Fatalf("resumed snapshot=%v", got.data)
	}
}

// The page shows the frames in the place of the polled answer, so they must agree.
func TestRealtimeStreamHasAllOfThePolledAnswer(t *testing.T) {
	rig := newStreamRig(t, rigOptions{auth: api.StaticKey("test-key"), sites: streamTestSites, mode: privacy.Identified})
	now := rig.clock()
	for i := range 60 {
		hit := session.Hit{SiteID: 1, TS: now, VisitorID: int64(i%17 + 1), Kind: int16(i % 2), PathID: int32(i%12 + 1), Country: "FR", Region: int32(i%3 + 1), City: int32(i%4 + 1),
			Device: int16(i % 4), Browser: int32(i%5 + 1), OS: int32(i%3 + 1), Source: int32(i % 6)}
		visit := rig.store.Touch(hit)
		rig.store.RecordActivity(session.Activity{SiteID: 1, Timestamp: now, VisitorID: visit.VisitorID, Kind: hit.Kind, PathID: hit.PathID, NameID: int32(i%7 + 1), Country: "FR",
			CityID: hit.City, Device: hit.Device, BrowserID: hit.Browser, SourceID: hit.Source})
	}
	stream := rig.connect("site_id=1", bearer())
	rig.advance(time.Second)
	frame := stream.want("snapshot").data
	request, err := http.NewRequest(http.MethodGet, rig.server.URL+"/api/private/realtime?site_id=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer test-key")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var polled map[string]any
	if err := json.NewDecoder(response.Body).Decode(&polled); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("status %d, %v", response.StatusCode, err)
	}
	for _, item := range frame["recent_activity"].([]any) {
		delete(item.(map[string]any), "seconds_ago")
	}
	for field, want := range polled {
		if list, ok := want.([]any); ok && len(list) == 0 {
			t.Errorf("%s is empty, so the test shows nothing", field)
		}
		if !reflect.DeepEqual(frame[field], want) {
			t.Errorf("%s=%v, want %v", field, frame[field], want)
		}
	}
}

func TestRealtimeStreamFramesMatchTheContract(t *testing.T) {
	rig := newStreamRig(t, rigOptions{auth: api.StaticKey("test-key"), sites: streamTestSites, mode: privacy.Identified})
	stream := rig.connect("site_id=1", bearer())
	rig.view(1, 1)
	rig.advance(time.Second)
	frames := []streamFrame{stream.want("snapshot")}
	rig.view(1, 2)
	rig.advance(time.Second)
	frames = append(frames, stream.want("event"), stream.want("delta"))
	rig.advance(15 * time.Second)
	beat, err := stream.next()
	if err != nil {
		t.Fatal(err)
	}
	frames = append(frames, beat)
	for _, frame := range frames {
		target := map[string]any{
			"snapshot": &api.RealtimeStreamSnapshot{}, "delta": &api.RealtimeStreamDelta{},
			"event": &api.RealtimeStreamEvent{}, "heartbeat": &api.RealtimeStreamHeartbeat{},
		}[frame.event]
		encoded, _ := json.Marshal(frame.data)
		decoder := json.NewDecoder(strings.NewReader(string(encoded)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(target); err != nil {
			t.Errorf("%s frame does not match its OpenAPI schema: %v", frame.event, err)
		}
	}
}

func TestRealtimeStreamRejectsBadRequests(t *testing.T) {
	rig := newStreamRig(t, rigOptions{auth: api.StaticKey("test-key"), sites: streamTestSites, mode: privacy.Identified, perUser: 1})
	for _, test := range []struct {
		name, query string
		headers     http.Header
		want        int
	}{
		{"no credentials", "site_id=1", nil, http.StatusUnauthorized},
		{"no site", "", bearer(), http.StatusBadRequest},
		{"bad site", "site_id=1&site_id=x", bearer(), http.StatusBadRequest},
		{"too many sites", strings.Repeat("site_id=1&", 51), bearer(), http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := rig.open(test.query, test.headers).response; got.StatusCode != test.want || got.Header.Get("Content-Type") != "application/problem+json" {
				t.Fatalf("status=%d type=%q, want %d", got.StatusCode, got.Header.Get("Content-Type"), test.want)
			}
		})
	}
	first := rig.connect("site_id=1", bearer())
	if got := rig.open("site_id=1", bearer()).response; got.StatusCode != http.StatusTooManyRequests || got.Header.Get("Retry-After") == "" {
		t.Fatalf("second stream: status=%d", got.StatusCode)
	}
	// Disconnecting frees the slot once the server notices.
	first.cancel()
	deadline := time.Now().Add(10 * time.Second)
	for rig.open("site_id=1", bearer()).response.StatusCode != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("the slot of a disconnected client was never freed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRealtimeStreamDisabled(t *testing.T) {
	router := api.NewRouter(api.Deps{Config: config.Config{Tracking: config.TrackingMode{Mode: privacy.Identified}}, PrivateAuth: api.StaticKey("test-key"), Sites: streamTestSites})
	request := httptest.NewRequest(http.MethodGet, streamPath+"?site_id=1", nil)
	request.Header = bearer()
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "realtime-stream-disabled") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body)
	}
}

func TestRealtimeStreamInAnonymousModeCarriesOnlyCounts(t *testing.T) {
	rig := newStreamRig(t, rigOptions{auth: api.StaticKey("test-key"), sites: streamTestSites, mode: privacy.Anonymous})
	stream := rig.connect("site_id=1", bearer())
	rig.view(1, 1)
	rig.advance(time.Second)
	if got := stream.want("snapshot"); len(got.data) != 5 || got.data["active_visitors"] != 1.0 {
		t.Fatalf("snapshot=%v, want only the summary counts", got.data)
	}
}

// The server-wide timeouts are meant for ordinary requests and must not cut a
// stream, while graceful shutdown must not wait for one.
func TestRealtimeStreamOutlivesServerTimeoutsAndEndsOnShutdown(t *testing.T) {
	const timeout = 150 * time.Millisecond
	rig := newStreamRig(t, rigOptions{auth: api.StaticKey("test-key"), sites: streamTestSites, mode: privacy.Identified, configure: func(server *http.Server) {
		server.ReadTimeout, server.WriteTimeout, server.IdleTimeout = timeout, timeout, time.Minute
	}})
	stream := rig.connect("site_id=1", bearer())
	rig.advance(time.Second)
	stream.want("snapshot")
	time.Sleep(3 * timeout) // Real time: net/http enforces these deadlines itself.
	rig.view(1, 1)
	rig.advance(time.Second)
	stream.want("event")
	stream.want("delta")

	rig.hub.Close()
	stream.wantEnd()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rig.server.Config.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown waited for the stream: %v", err)
	}
	if response, err := net.Dial("tcp", rig.server.Listener.Addr().String()); err == nil {
		response.Close()
		t.Fatal("server still listens")
	}
}

// A client that stopped reading blocks its write. Shutdown must not wait for the
// ordinary write timeout: container runtimes kill the process after 10 seconds.
func TestRealtimeStreamShutdownDoesNotWaitForStalledClient(t *testing.T) {
	registry, query := streamRegistry{}, "site_id=1"
	for id := int32(1); id <= 50; id++ {
		registry[id] = sites.Site{ID: id, OrgID: 1}
		if id > 1 {
			query += fmt.Sprintf("&site_id=%d", id)
		}
	}
	rig := newStreamRig(t, rigOptions{auth: api.StaticKey("test-key"), sites: registry, mode: privacy.Identified, configure: func(server *http.Server) {
		server.ConnState = func(conn net.Conn, state http.ConnState) {
			if tcp, ok := conn.(*net.TCPConn); ok && state == http.StateNew {
				_ = tcp.SetWriteBuffer(4096)
			}
		}
	}})
	conn, err := net.Dial("tcp", rig.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.(*net.TCPConn).SetReadBuffer(4096)
	fmt.Fprintf(conn, "GET %s?%s HTTP/1.1\r\nHost: test\r\nAuthorization: Bearer test-key\r\n\r\n", streamPath, query)
	if _, err := io.ReadFull(conn, make([]byte, 16)); err != nil {
		t.Fatal(err)
	}
	// From here on the client reads nothing. Each tick sends 50 snapshots.
	before := health.RealtimeFramesDropped.Load()
	for deadline := time.Now().Add(20 * time.Second); health.RealtimeFramesDropped.Load() == before; {
		if time.Now().After(deadline) {
			t.Fatal("the client never fell behind, so no write is blocked")
		}
		rig.advance(realtime.SnapshotInterval)
	}

	started := time.Now()
	rig.hub.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
	defer cancel()
	if err := rig.server.Config.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("shutdown took %v", took)
	}
}

// changingAuth returns whatever principal the test holds at the moment.
type changingAuth struct{ principal atomic.Pointer[api.Principal] }

func (a *changingAuth) Authenticate(*http.Request) (api.Principal, bool, error) {
	return *a.principal.Load(), true, nil
}

func TestRealtimeStreamNeedsTheStatsScope(t *testing.T) {
	auth := &changingAuth{}
	grant := func(scopes ...string) {
		auth.principal.Store(&api.Principal{OrgID: 1, SiteIDs: []int32{1}, CredentialID: "key:1", Scopes: scopes})
	}
	rig := newStreamRig(t, rigOptions{auth: auth, sites: streamTestSites, mode: privacy.Identified})
	grant("goals:write")
	if got := rig.open("site_id=1", nil).response.StatusCode; got != http.StatusForbidden {
		t.Fatalf("without the scope: status=%d, want 403", got)
	}
	grant("goals:write", "stats:read")
	stream := rig.connect("site_id=1", nil)
	rig.advance(time.Second)
	stream.want("snapshot")
	rig.advance(realtime.RecheckInterval) // still allowed
	rig.view(1, 1)
	rig.advance(time.Second)
	stream.want("event")
	stream.want("delta")
	grant("goals:write")
	rig.advance(realtime.RecheckInterval)
	stream.wantEnd()
}

func TestRealtimeStreamLimitsCountForTheRightPersonAndOrganization(t *testing.T) {
	auth := &changingAuth{}
	as := func(orgID, userID, impersonatedBy int64) {
		auth.principal.Store(&api.Principal{OrgID: orgID, UserID: userID, ImpersonatedBy: impersonatedBy, Scopes: []string{"stats:read"}})
	}
	rig := newStreamRig(t, rigOptions{auth: auth, sites: streamRegistry{1: {ID: 1, OrgID: 1}, 2: {ID: 2, OrgID: 2}}, mode: privacy.Identified, perUser: 1, max: 5})
	refused := func(name, query, detail string) {
		t.Helper()
		response := rig.open(query, nil).response
		body, _ := io.ReadAll(response.Body)
		if response.StatusCode != http.StatusTooManyRequests || response.Header.Get("Retry-After") == "" || !strings.Contains(string(body), detail) {
			t.Fatalf("%s: status=%d body=%s", name, response.StatusCode, body)
		}
	}
	as(1, 7, 99)
	rig.connect("site_id=1", nil)
	refused("second stream of the admin", "site_id=1", "another live view")
	as(1, 8, 99)
	refused("the admin as another user", "site_id=1", "another live view")
	as(1, 7, 0)
	rig.connect("site_id=1", nil) // the user's own limit is untouched
	refused("second stream of the user", "site_id=1", "another live view")

	as(1, 10, 0)
	rig.connect("site_id=1", nil) // third of five
	as(1, 11, 0)
	refused("over the share of the organization", "site_id=1", "organization")
	as(2, 12, 0)
	rig.connect("site_id=2", nil)
}

func TestRealtimeStreamAccessIsCheckedAgain(t *testing.T) {
	env := testapi.New(t)
	org, otherOrg := env.Org(t), env.Org(t)
	site, secondSite, foreignSite := env.Site(t, org), env.Site(t, org), env.Site(t, otherOrg)
	deletedSite, movedSite := env.Site(t, org), env.Site(t, org)
	// The production services on the clock of the stream, with the two-factor policy.
	var rig *streamRig
	data := &store.Store{Pool: env.Pool}
	box, err := platformcrypto.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"), "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	accounts := admin.New(data)
	authService := platformauth.New(data, nil, box, "https://supermetry.example", platformauth.WithClock(streamClock(func() time.Time { return rig.clock() })), platformauth.WithPolicySource(accounts))
	t.Cleanup(func() { _ = authService.Shutdown(context.Background()) })
	rig = newStreamRig(t, rigOptions{auth: authn.New(authService, nil, nil, orgs.New(data)), sites: env.Sites(), mode: privacy.Identified, start: env.Now})
	impersonator := env.Org(t).Owner
	exec := func(t *testing.T, query string, args ...any) {
		t.Helper()
		if tag, err := env.Pool.Exec(context.Background(), query, args...); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s: %v (%d rows)", query, err, tag.RowsAffected())
		}
	}
	exec(t, `update users set is_admin=true,totp_enabled=true,totp_secret_enc='x' where id=$1`, impersonator.ID)
	impersonate := func(t *testing.T, member testapi.User, expires time.Time) *http.Cookie {
		t.Helper()
		token := fmt.Sprintf("impersonation-%d", member.ID)
		if err := store.CreateSession(context.Background(), env.Pool, store.UserSession{
			IDHash: platformcrypto.HashToken(token), UserID: member.ID, CreatedAt: rig.clock(), ExpiresAt: rig.clock().Add(time.Hour),
			ImpersonatedBy: impersonator.ID, HardExpiresAt: &expires,
		}); err != nil {
			t.Fatal(err)
		}
		return &http.Cookie{Name: platformauth.CookieName, Value: token}
	}
	// Each case below re-checks 17 s after the start, still allowed, and at 32 s.
	const between = 25 * time.Second
	cookies := func(cookie *http.Cookie) http.Header { return http.Header{"Cookie": {cookie.String()}} }
	query := func(sites ...testapi.Site) string {
		var parts []string
		for _, site := range sites {
			parts = append(parts, fmt.Sprintf("site_id=%d", site.ID))
		}
		return strings.Join(parts, "&")
	}

	t.Run("foreign site", func(t *testing.T) {
		owner := cookies(env.Session(t, org.Owner))
		for _, sites := range [][]testapi.Site{{foreignSite}, {site, foreignSite}} {
			if got := rig.open(query(sites...), owner).response.StatusCode; got != http.StatusNotFound {
				t.Fatalf("status=%d, want 404", got)
			}
		}
		if got := rig.open(query(site), http.Header{}).response.StatusCode; got != http.StatusUnauthorized {
			t.Fatalf("without a session: status=%d", got)
		}
	})

	t.Run("organization parameter", func(t *testing.T) {
		member := env.Member(t, org, "viewer", nil)
		exec(t, `insert into memberships(org_id,user_id,role) values ($1,$2,'viewer')`, otherOrg.ID, member.ID)
		headers := cookies(env.Session(t, member))
		if got := rig.open(query(site), headers).response.StatusCode; got != http.StatusUnauthorized {
			t.Fatalf("ambiguous organization: status=%d", got)
		}
		stream := rig.connect(fmt.Sprintf("%s&org=%d", query(site), org.ID), headers)
		stream.cancel()
		if got := rig.open(fmt.Sprintf("%s&org=%d", query(site), otherOrg.ID), headers).response.StatusCode; got != http.StatusNotFound {
			t.Fatalf("site of another selected organization: status=%d", got)
		}
	})

	for _, test := range []struct {
		name   string
		sites  []testapi.Site
		signIn func(t *testing.T, member testapi.User) *http.Cookie // an ordinary session when nil
		revoke func(t *testing.T, member testapi.User, session *http.Cookie)
	}{
		{"logout", []testapi.Site{site}, nil, func(t *testing.T, _ testapi.User, session *http.Cookie) {
			got := env.Do(t, testapi.Req{Method: http.MethodPost, Path: "/api/private/auth/logout", Headers: testapi.SessionHeaders(session)})
			if got.Status != http.StatusNoContent {
				t.Fatalf("logout status=%d body=%s", got.Status, got.Body)
			}
		}},
		{"session revoked", []testapi.Site{site}, nil, func(t *testing.T, member testapi.User, _ *http.Cookie) {
			exec(t, `delete from user_sessions where user_id=$1`, member.ID)
		}},
		{"user disabled", []testapi.Site{site}, nil, func(t *testing.T, member testapi.User, _ *http.Cookie) {
			exec(t, `update users set disabled_at=now() where id=$1`, member.ID)
		}},
		{"one of two sites lost", []testapi.Site{site, secondSite}, nil, func(t *testing.T, member testapi.User, _ *http.Cookie) {
			exec(t, `update memberships set site_ids=$2 where user_id=$1`, member.ID, []int32{site.ID})
		}},
		{"removed from the organization", []testapi.Site{site}, nil, func(t *testing.T, member testapi.User, _ *http.Cookie) {
			exec(t, `delete from memberships where user_id=$1`, member.ID)
		}},
		{"session expired", []testapi.Site{site}, func(t *testing.T, member testapi.User) *http.Cookie {
			session := env.Session(t, member)
			exec(t, `update user_sessions set expires_at=$2 where user_id=$1`, member.ID, rig.clock().Add(between))
			return session
		}, nil},
		{"password reset required", []testapi.Site{site}, nil, func(t *testing.T, member testapi.User, _ *http.Cookie) {
			exec(t, `update users set password_reset_required=true where id=$1`, member.ID)
		}},
		{"site deleted", []testapi.Site{site, deletedSite}, nil, func(t *testing.T, _ testapi.User, _ *http.Cookie) {
			got := env.Do(t, testapi.Req{Method: http.MethodDelete, Path: "/api/private/sites/" + deletedSite.String(), Headers: testapi.SessionHeaders(env.Session(t, org.Owner))})
			if got.Status != http.StatusOK {
				t.Fatalf("delete status=%d body=%s", got.Status, got.Body)
			}
		}},
		{"site moved to another organization", []testapi.Site{movedSite}, nil, func(t *testing.T, _ testapi.User, _ *http.Cookie) {
			exec(t, `update sites set org_id=$2 where id=$1`, movedSite.ID, otherOrg.ID)
			env.RefreshSites(t)
		}},
		{"impersonation expired", []testapi.Site{site}, func(t *testing.T, member testapi.User) *http.Cookie {
			return impersonate(t, member, rig.clock().Add(between))
		}, nil},
		{"impersonator lost admin rights", []testapi.Site{site}, func(t *testing.T, member testapi.User) *http.Cookie {
			return impersonate(t, member, rig.clock().Add(time.Hour))
		}, func(t *testing.T, _ testapi.User, _ *http.Cookie) {
			exec(t, `update users set is_admin=false where id=$1`, impersonator.ID)
			t.Cleanup(func() { exec(t, `update users set is_admin=true where id=$1`, impersonator.ID) })
		}},
		// These two are last: the policy applies to the whole instance, and the
		// organization is the one of every case.
		{"two-factor grace expired", []testapi.Site{site}, func(t *testing.T, member testapi.User) *http.Cookie {
			if err := accounts.UpdateTwoFactorPolicy(context.Background(), impersonator.ID, admin.TwoFactorPolicy{Scope: admin.ScopeEveryone, GraceDays: 1}); err != nil {
				t.Fatal(err)
			}
			exec(t, `update users set two_factor_grace_started_at=$2 where id=$1`, member.ID, rig.clock().Add(between-24*time.Hour))
			return env.Session(t, member)
		}, nil},
		{"organization deleted", []testapi.Site{site}, nil, func(t *testing.T, _ testapi.User, _ *http.Cookie) {
			owner := authz.Principal{UserID: org.Owner.ID, OrgID: org.ID, Role: authz.RoleOwner}
			if err := (platformhttp.Services{Store: data}).DeleteOrg(context.Background(), owner, org.ID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var granted []int32
			for _, site := range test.sites {
				granted = append(granted, site.ID)
			}
			member := env.Member(t, org, "viewer", granted)
			signIn := test.signIn
			if signIn == nil {
				signIn = func(t *testing.T, member testapi.User) *http.Cookie { return env.Session(t, member) }
			}
			session := signIn(t, member)
			stream := rig.connect(query(test.sites...), cookies(session))
			rig.advance(2 * time.Second)
			for range test.sites {
				stream.want("snapshot")
			}
			// Still authorized: the re-check passes and data keeps flowing.
			rig.view(test.sites[0].ID, time.Now().UnixNano())
			rig.advance(realtime.RecheckInterval)
			stream.want("event")

			if test.revoke != nil {
				test.revoke(t, member, session)
			}
			rig.view(test.sites[0].ID, time.Now().UnixNano())
			rig.advance(realtime.RecheckInterval)
			for {
				frame, err := stream.next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				// Only what was sent before the re-check fell due may still arrive.
				if at, _ := time.Parse(time.RFC3339Nano, frame.data["at"].(string)); !at.Before(rig.clock()) {
					t.Fatalf("%s frame from after the revocation was delivered", frame.event)
				}
			}
		})
	}
}
