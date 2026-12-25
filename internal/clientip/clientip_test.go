package clientip

import (
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestRateLimitIdentity(t *testing.T) {
	for _, tt := range []struct{ addr, want string }{
		{"192.0.2.1", "192.0.2.1"},
		{"::ffff:192.0.2.1", "192.0.2.1"},
		{"::ffff:192.0.2.2", "192.0.2.2"},
		{"64:ff9b::192.0.2.1", "192.0.2.1"},
		{"2001:db8:1:2::1", "2001:db8:1:2::/64"},
		{"2001:db8:1:2:ffff:ffff:ffff:ffff", "2001:db8:1:2::/64"},
		{"2001:db8:1:3::1", "2001:db8:1:3::/64"},
		{"fe80::1%eth0", "fe80::/64"},
	} {
		if got := RateLimitIdentity(netip.MustParseAddr(tt.addr)); got != tt.want {
			t.Errorf("RateLimitIdentity(%s) = %s, want %s", tt.addr, got, tt.want)
		}
	}
}

func TestRateLimitNetwork(t *testing.T) {
	for _, tt := range []struct{ addr, want string }{
		{"192.0.2.1", ""},
		{"::ffff:192.0.2.1", ""},
		{"64:ff9b::192.0.2.1", ""},
		{"2001:db8:1:2::1", "2001:db8:1::/48"},
		{"2001:db8:1:ffff::1", "2001:db8:1::/48"},
		{"2001:db8:2::1", "2001:db8:2::/48"},
	} {
		if got := RateLimitNetwork(netip.MustParseAddr(tt.addr)); got != tt.want {
			t.Errorf("RateLimitNetwork(%s) = %q, want %q", tt.addr, got, tt.want)
		}
	}
}

func TestResolveDropsTheZoneOfAForwardedAddress(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8:ffff::/48")}
	for name, forwarded := range map[string]string{
		"client": "2001:db8::1%" + strings.Repeat("a", 100_000),
		"proxy":  "2001:db8::1, 2001:db8:ffff::1%zone",
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "192.0.2.1:4000"
		r.Header.Set("X-Forwarded-For", forwarded)
		if got, ok := Resolve(r, trusted); !ok || got != netip.MustParseAddr("2001:db8::1") {
			t.Errorf("%s: %.60s, %v", name, got, ok)
		}
	}
}
