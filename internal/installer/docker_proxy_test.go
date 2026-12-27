package installer

import (
	"bufio"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"supermetry/internal/clientip"
	"supermetry/internal/config"
	"supermetry/internal/salts"
)

func TestDockerProxyTrust(t *testing.T) {
	for _, tt := range []struct{ proxy, listen, want string }{
		{"nginx", "127.0.0.1:8787", "docker-gateway"},
		{"caddy", "localhost:9000", "docker-gateway"},
		{"caddy", "[::1]:8787", "docker-gateway"},
		{"nginx", "0.0.0.0:8787", "none"},
		{"caddy", "[::]:8787", "none"},
		{"none", "127.0.0.1:8787", ""},
	} {
		plan := installPlan{Options: Options{Mode: "docker", Proxy: tt.proxy, Listen: tt.listen}}
		fresh, err := planSettings(plan, settingsFile{reader: composeDialect})
		if err != nil {
			t.Fatal(err)
		}
		if got := fresh.value(keyTrustedProxies); got != tt.want {
			t.Errorf("%s on %s trusts %q, want %q", tt.proxy, tt.listen, got, tt.want)
		}
	}
}

func TestDockerProxyUpgrade(t *testing.T) {
	plan := installPlan{Options: Options{Mode: "docker", Proxy: "nginx", Listen: "127.0.0.1:8787"}}
	for _, value := range []string{"127.0.0.1", "none", "10.2.3.4", "docker-gateway", ""} {
		installed := settingsFile{reader: composeDialect, exists: true, data: []byte(keyTrustedProxies + "=" + value + "\n")}
		if err := installed.parse(); err != nil {
			t.Fatal(err)
		}
		next, err := planSettings(plan, installed)
		if err != nil {
			t.Fatal(err)
		}
		if got := next.value(keyTrustedProxies); got != value {
			t.Errorf("upgrade changed %q to %q", value, got)
		}
		if value == "docker-gateway" {
			wide := plan
			wide.Options.Listen = "0.0.0.0:8787"
			if _, err := planSettings(wide, installed); err == nil {
				t.Error("kept gateway trust while publishing to every interface")
			}
		}
	}
}

// TestDockerPublishedProxy runs inside a bridge container. The host sends
// two requests through its loopback port, just as the installed proxy does.
func TestDockerPublishedProxy(t *testing.T) {
	if os.Getenv("SUPERMETRY_TEST_DOCKER_PROXY") != "1" {
		t.Skip("requires Docker and two requests from its host")
	}
	opts := Options{Mode: "docker", Proxy: "nginx", Listen: "127.0.0.1:8787", BaseURL: "https://analytics.example.com"}
	settings, err := planSettings(installPlan{Options: opts}, settingsFile{reader: composeDialect})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(func(key string) string {
		if key == keyDatabaseURL {
			return "postgres://example/db"
		}
		return settings.value(key)
	})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{Port: 8787})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	listener.SetDeadline(time.Now().Add(time.Minute))
	var first int64
	for i, want := range []string{"192.0.2.1", "198.51.100.1"} {
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal("missing host request")
		}
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		req, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			conn.Close()
			t.Fatal("invalid host request")
		}
		req.RemoteAddr = conn.RemoteAddr().String()
		ip, ok := clientip.Resolve(req, cfg.TrustedProxies)
		id := salts.VisitorID([]byte("same day"), 1, ip.String(), req.UserAgent())
		if !ok || ip.String() != want || (i == 1 && first == id) {
			conn.Close()
			t.Fatal("host proxy did not preserve distinct visitors")
		}
		first = id
		conn.Write([]byte("HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n"))
		conn.Close()
	}
}

func TestDockerProxyWidePort(t *testing.T) {
	host := newFakeHost()
	opts := Options{Mode: "docker", Proxy: "nginx", Listen: "0.0.0.0:9000", Dir: "/srv/supermetry", Image: "download", BaseURL: "https://analytics.example.com", Yes: true}
	if err := host.install(t, true, "", opts); err != nil {
		t.Fatal(err)
	}
	if composeListen(host.files[opts.Dir+"/docker-compose.yml"]) != opts.Listen || !strings.Contains(string(host.files[opts.Dir+"/.env"]), "SUPERMETRY_TRUSTED_PROXIES=none\n") {
		t.Fatal("wide publication must disable proxy trust")
	}
}
