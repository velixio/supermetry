package replay

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/salts"
	"supermetry/internal/session"
	"supermetry/internal/sites"
)

// inPolicyVersion says for every setting whether a change ends the recordings that are
// running. The comment of policyVersion has the reasons. Whoever adds a setting decides it
// here: a setting that limits what is recorded, or who, must be true, unless the server
// checks it for every upload.
var inPolicyVersion = map[string]bool{
	"Enabled":           true,
	"ConfiguredEnabled": false,
	"InstanceEnabled":   false,
	"Restrictions":      false,

	"Mask.V": true, "Mask.Locked": false, "Mask.Configured": false, "Mask.Maximum": false, "Mask.Restriction": false,
	"SampleRate.V": false, "SampleRate.Locked": false, "SampleRate.Configured": false, "SampleRate.Maximum": false, "SampleRate.Restriction": false,
	"RetentionDays.V": false, "RetentionDays.Locked": false, "RetentionDays.Configured": false, "RetentionDays.Maximum": false, "RetentionDays.Restriction": false,
	"QuotaBytes.V": false, "QuotaBytes.Locked": false, "QuotaBytes.Configured": false, "QuotaBytes.Maximum": false, "QuotaBytes.Restriction": false,

	"Triggers.Error": true, "Triggers.RageClick": true, "Triggers.URL": true, "Triggers.Manual": true, "Triggers.URLPatterns": true,
	"Consent": true,
}

func TestEverySettingIsInThePolicyVersionOrLeftOutOnPurpose(t *testing.T) {
	var settings SiteSettings
	before := policyVersion(settings)
	seen := map[string]bool{}
	var walk func(name string, value reflect.Value)
	walk = func(name string, value reflect.Value) {
		if value.Kind() == reflect.Struct {
			for i := range value.NumField() {
				field := value.Type().Field(i).Name
				if name != "" {
					field = name + "." + field
				}
				walk(field, value.Field(i))
			}
			return
		}
		old := reflect.New(value.Type()).Elem()
		old.Set(value)
		switch value.Kind() {
		case reflect.Bool:
			value.SetBool(true)
		case reflect.Int, reflect.Int64:
			value.SetInt(7)
		case reflect.String:
			value.SetString("other")
		case reflect.Pointer:
			value.Set(reflect.New(value.Type().Elem()))
		case reflect.Slice:
			value.Set(reflect.MakeSlice(value.Type(), 1, 1))
		default:
			t.Fatalf("%s: teach this test to change a %s", name, value.Kind())
		}
		changes := policyVersion(settings) != before
		value.Set(old)
		seen[name] = true
		want, decided := inPolicyVersion[name]
		if !decided {
			t.Errorf("%s is new: does it limit what is recorded, or who? Decide it in inPolicyVersion", name)
		} else if changes != want {
			t.Errorf("%s: a change ends running recordings = %t, want %t", name, changes, want)
		}
	}
	walk("", reflect.ValueOf(&settings).Elem())
	for name := range inPolicyVersion {
		if !seen[name] {
			t.Errorf("%s is no setting any more", name)
		}
	}

	// What a project can set arrives in the fields above. A setting that does not is not seen
	// by this test, so it is decided here.
	for _, input := range []struct {
		of     any
		fields []string
	}{
		{sites.ReplaySiteInput{}, []string{"Enabled", "Mask", "SampleRate", "RetentionDays", "QuotaBytes", "Triggers", "Consent", "OrgRetentionCapDays"}},
		{sites.ReplayTriggersInput{}, []string{"Error", "RageClick", "URL", "Manual", "URLPatterns"}},
		{config.ReplayEnv{}, []string{"Enabled", "Mask", "SampleRate", "Retention", "QuotaBytes", "Dir", "S3"}},
	} {
		of := reflect.TypeOf(input.of)
		for i := range of.NumField() {
			if name := of.Field(i).Name; !slices.Contains(input.fields, name) {
				t.Errorf("%s.%s is new: does it reach SiteSettings, and policyVersion if it limits a recording?", of, name)
			}
		}
	}
}

// lowestRate is the lowest sample rate that chooses the visitor.
func lowestRate(t *testing.T, visitorID int64) int {
	t.Helper()
	for rate := 2; rate < 99; rate++ {
		if Sampled(visitorID, rate) {
			return rate
		}
	}
	t.Fatal("no rate with a lower and a higher one beside it for this visitor")
	return 0
}

// What happens to a recording that is running when a setting changes.
func TestASettingChangesDuringARecording(t *testing.T) {
	_, _, _, _, visitorID := newReplayTestHandler(t, replayInput(100))
	lowest := lowestRate(t, visitorID)
	site := func(change func(*sites.ReplaySiteInput)) func(*sites.Site, *config.ReplayEnv) {
		return func(site *sites.Site, _ *config.ReplayEnv) { change(&site.Replay) }
	}
	instance := func(change func(*config.ReplayEnv)) func(*sites.Site, *config.ReplayEnv) {
		return func(_ *sites.Site, env *config.ReplayEnv) { change(env) }
	}
	const on, ends = http.StatusAccepted, http.StatusForbidden
	for name, test := range map[string]struct {
		change func(*sites.Site, *config.ReplayEnv)
		part   int
		css    int // a style sheet has no visitor
	}{
		"nothing":                       {func(*sites.Site, *config.ReplayEnv) {}, on, on},
		"retention":                     {site(func(in *sites.ReplaySiteInput) { in.RetentionDays = ptr(3) }), on, on},
		"quota":                         {site(func(in *sites.ReplaySiteInput) { in.QuotaBytes = ptr(int64(1)) }), on, on},
		"retention of the organization": {site(func(in *sites.ReplaySiteInput) { in.OrgRetentionCapDays = ptr(2) }), on, on},
		"retention of the instance":     {instance(func(env *config.ReplayEnv) { env.Retention = ptr(2) }), on, on},
		"quota of the instance":         {instance(func(env *config.ReplayEnv) { env.QuotaBytes = ptr(int64(1)) }), on, on},

		"a higher rate":                               {site(func(in *sites.ReplaySiteInput) { in.SampleRate = ptr(100) }), on, on},
		"a lower rate that chooses the visitor":       {site(func(in *sites.ReplaySiteInput) { in.SampleRate = ptr(lowest) }), on, on},
		"a lower rate that does not":                  {site(func(in *sites.ReplaySiteInput) { in.SampleRate = ptr(lowest - 1) }), ends, on},
		"a rate of the instance that does not":        {instance(func(env *config.ReplayEnv) { env.SampleRate = ptr(lowest - 1) }), ends, on},
		"rate 0":                                      {site(func(in *sites.ReplaySiteInput) { in.SampleRate = ptr(0) }), http.StatusBadRequest, ends},
		"rate 0 of the instance":                      {instance(func(env *config.ReplayEnv) { env.SampleRate = ptr(0) }), http.StatusBadRequest, ends},
		"masking":                                     {site(func(in *sites.ReplaySiteInput) { in.Mask = ptr(true) }), ends, ends},
		"masking of the instance":                     {instance(func(env *config.ReplayEnv) { env.Mask = ptr(true) }), ends, ends},
		"consent":                                     {site(func(in *sites.ReplaySiteInput) { in.Consent = ptr("always") }), ends, ends},
		"nobody is to be recorded":                    {site(func(in *sites.ReplaySiteInput) { in.Consent = ptr("never") }), http.StatusBadRequest, ends},
		"a trigger":                                   {site(func(in *sites.ReplaySiteInput) { in.Triggers.Manual = ptr(false) }), ends, ends},
		"the addresses of a trigger":                  {site(func(in *sites.ReplaySiteInput) { in.Triggers.URLPatterns = []string{"/a*"} }), ends, ends},
		"recordings are switched off":                 {site(func(in *sites.ReplaySiteInput) { in.Enabled = false }), http.StatusBadRequest, ends},
		"recordings are switched off on the instance": {instance(func(env *config.ReplayEnv) { env.Enabled = false }), http.StatusBadRequest, ends},
		"the project is deleted":                      {func(site *sites.Site, _ *config.ReplayEnv) { site.PublicID = "another" }, http.StatusBadRequest, ends},
		"the project is the read-only demo":           {func(site *sites.Site, _ *config.ReplayEnv) { site.Demo = true }, http.StatusBadRequest, ends},
		"the address is allowed no more":              {func(site *sites.Site, _ *config.ReplayEnv) { site.AllowedHosts = []string{"other.example"} }, http.StatusBadRequest, ends},
	} {
		t.Run(name, func(t *testing.T) {
			h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(lowest+1))
			touchReplaySession(t, sessions, visitorID)
			version := decodeStart(t, requestStart(t, h, "https://supermetry.com/page", "192.0.2.1:1234", "test-agent")).Version
			send := func(target string, handler http.Handler) int {
				request := httptest.NewRequest(http.MethodPost, target+"&v="+version, bytes.NewReader(gzipBody(t, []byte("{}\n"))))
				request.RemoteAddr = "192.0.2.1:1234"
				request.Header.Set("User-Agent", "test-agent")
				request.Header.Set("Origin", "https://supermetry.com")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response.Code
			}
			if code := send("/api/replay/chunk?s=site-public&q=0&p=1", http.HandlerFunc(h.Chunk)); code != on {
				t.Fatalf("the first part: status = %d", code)
			}
			registry := h.deps.Sites.(replayTestRegistry)
			test.change(&registry.site, &h.deps.Replay)
			h.deps.Sites = registry
			if code := send("/api/replay/chunk?s=site-public&q=1&p=0", http.HandlerFunc(h.Chunk)); code != test.part {
				t.Errorf("the next part: status = %d, want %d", code, test.part)
			}
			want := 1
			if test.part == on {
				want = 2
			}
			if len(blob.bodies) != want {
				t.Errorf("%d parts stored, want %d", len(blob.bodies), want)
			}
			css := CollectionGuard(registry, h.deps.Replay, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(on) }))
			if code := send("/api/replay/css/hash?s=site-public", css); code != test.css {
				t.Errorf("a style sheet: status = %d, want %d", code, test.css)
			}
		})
	}
}

// A lower rate counts too when it arrives while the part is on its way.
func TestALowerRateDuringAnUpload(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	version := decodeStart(t, requestStart(t, h, "https://supermetry.com/page", "192.0.2.1:1234", "test-agent")).Version
	body := gzipBody(t, []byte("{}\n"))
	request := httptest.NewRequest(http.MethodPost, "/api/replay/chunk?s=site-public&q=0&p=1&v="+version, &replayReadHook{Reader: bytes.NewReader(body), before: func() {
		registry := h.deps.Sites.(replayTestRegistry)
		registry.site.Replay.SampleRate = ptr(lowestRate(t, visitorID) - 1)
		h.deps.Sites = registry
	}})
	request.ContentLength = int64(len(body))
	request.RemoteAddr = "192.0.2.1:1234"
	request.Header.Set("User-Agent", "test-agent")
	response := httptest.NewRecorder()
	h.Chunk(response, request)
	if response.Code != http.StatusForbidden || len(blob.bodies) != 0 {
		t.Fatalf("status = %d, %d parts stored; want 403, 0", response.Code, len(blob.bodies))
	}
}

// The quota and the retention that change during a recording apply to it as well: the job
// deletes by the settings of the day, once the recording has ended.
func TestALowerLimitAppliesToARecordingThatWasRunning(t *testing.T) {
	for name, limit := range map[string]struct {
		settings string // of the project
		env      config.ReplayEnv
		after    time.Duration
	}{
		"quota":                     {`{"enabled":true,"quota_bytes":1}`, config.ReplayEnv{Enabled: true}, 2 * time.Hour},
		"quota of the instance":     {`{"enabled":true}`, config.ReplayEnv{Enabled: true, QuotaBytes: ptr(int64(1))}, 2 * time.Hour},
		"retention":                 {`{"enabled":true,"retention_days":1}`, config.ReplayEnv{Enabled: true}, 3 * 24 * time.Hour},
		"retention of the instance": {`{"enabled":true}`, config.ReplayEnv{Enabled: true, Retention: ptr(1)}, 3 * 24 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pool, store, siteID, now := newRetentionFixture(t, 30, 1<<20)
			h, sessions, _, _, _ := newReplayTestHandler(t, replayInput(100))
			index := NewIndexWriter(pool, time.Hour, func() { t.Error("unexpected drop") })
			running, stop := context.WithCancel(ctx)
			defer stop()
			stopped := make(chan error, 1)
			go func() { stopped <- index.Run(running) }()
			registry := h.deps.Sites.(replayTestRegistry)
			registry.site.ID = siteID
			h.deps.Sites, h.deps.Blobs, h.deps.Index = registry, store, index
			salt, _ := h.deps.Salts.For(salts.LocalDay(now, time.UTC))
			visitorID := salts.VisitorID(salt, siteID, "192.0.2.1", "test-agent")
			visit := sessions.Touch(session.Hit{SiteID: siteID, Retention: 30, TS: now, LocalDay: salts.LocalDay(now, time.UTC), VisitorID: visitorID})
			version := decodeStart(t, requestStart(t, h, "https://supermetry.com/page", "192.0.2.1:1234", "test-agent")).Version
			part := func(target string) {
				t.Helper()
				request := httptest.NewRequest(http.MethodPost, target+"&v="+version, bytes.NewReader(gzipBody(t, []byte("{}\n"))))
				request.RemoteAddr = "192.0.2.1:1234"
				request.Header.Set("User-Agent", "test-agent")
				response := httptest.NewRecorder()
				h.Chunk(response, request)
				if response.Code != http.StatusAccepted {
					t.Fatalf("status = %d, want 202", response.Code)
				}
			}
			part("/api/replay/chunk?s=site-public&q=0&p=1")
			if _, err := pool.Exec(ctx, `update sites set settings = jsonb_build_object('replay', $2::jsonb) where id=$1`, siteID, limit.settings); err != nil {
				t.Fatal(err)
			}
			input, err := sites.ParseReplaySiteInput([]byte(limit.settings))
			if err != nil {
				t.Fatal(err)
			}
			input.SampleRate = ptr(100)
			registry.site.Replay = input
			h.deps.Sites, h.deps.Replay = registry, limit.env
			part("/api/replay/chunk?s=site-public&q=1&p=0")
			stop()
			if err := <-stopped; err != nil {
				t.Fatal(err)
			}

			key := SessionKey(siteID, now, visit.SessionID)
			run := func(at time.Time) {
				t.Helper()
				if err := RunRetentionConfigured(ctx, pool, store, at, limit.env); err != nil {
					t.Fatal(err)
				}
			}
			run(now.Add(time.Minute))
			assertBlobPresent(t, store, key) // it can still go on
			run(now.Add(limit.after))
			assertRetainedBlobMissing(t, store, key)
			assertReplaySessions(t, pool, siteID, nil)
		})
	}
}
