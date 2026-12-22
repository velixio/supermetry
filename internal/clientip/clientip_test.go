package clientip

import (
	"net/netip"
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
