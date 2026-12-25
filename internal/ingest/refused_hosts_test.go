package ingest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"supermetry/internal/dropstats"
	"supermetry/internal/refusedhosts"
)

func postEvent(h http.Handler, body string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/event", strings.NewReader(body))
	req.Header.Set("User-Agent", testUA)
	req.RemoteAddr = "198.51.100.7:5555"
	response := httptest.NewRecorder()
	h.ServeHTTP(response, req)
	return response.Code
}

func eventFrom(host string) string {
	return fmt.Sprintf(`{"site":"abc123","name":"pageview","url":"https://%s/account?email=a@b.example"}`, host)
}

func TestRefusedHostsAreRemembered(t *testing.T) {
	f := newHandlerFixture(t, 32, nil)
	f.h.RefusedHosts = refusedhosts.New()
	for _, host := range []string{"WWW.Supermetry.com:8443", "www.supermetry.com", "127.0.0.1", "localhost:3000", "[::1]", "intranet"} {
		if status := postEvent(f.h, eventFrom(host)); status != http.StatusBadRequest {
			t.Fatalf("%s: status = %d", host, status)
		}
	}
	if status := postEvent(f.h, okBody); status != http.StatusAccepted {
		t.Fatalf("status = %d", status)
	}
	hosts := f.h.RefusedHosts.List(1, fakeNow())
	if len(hosts) != 1 || hosts[0].Name != "www.supermetry.com" || !hosts[0].LastSeen.Equal(fakeNow()) {
		t.Fatalf("hosts = %+v", hosts)
	}
}

// BenchmarkHandlerRefusedHost compares a refused event with and without the memory of names.
func BenchmarkHandlerRefusedHost(b *testing.B) {
	random := make([]string, 4096)
	for i := range random {
		random[i] = eventFrom(fmt.Sprintf("random-%d.example", i))
	}
	for _, test := range []struct {
		name   string
		hosts  *refusedhosts.Recorder
		bodies []string
	}{
		{"not remembered", nil, []string{eventFrom("www.supermetry.com")}},
		{"one name", refusedhosts.New(), []string{eventFrom("www.supermetry.com")}},
		{"random names", refusedhosts.New(), random},
	} {
		b.Run(test.name, func(b *testing.B) {
			h := newBenchmarkHandler(b, b.N+1)
			h.DropStats, h.RefusedHosts = dropstats.New(nil, dropstats.Options{}), test.hosts
			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for i := 0; pb.Next(); i++ {
					if status := postEvent(h, test.bodies[i%len(test.bodies)]); status != http.StatusBadRequest {
						b.Errorf("status = %d", status)
					}
				}
			})
		})
	}
}
