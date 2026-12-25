package safehttp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
)

func TestPrivateNetworkAddress(t *testing.T) {
	for _, addr := range []string{
		"10.0.0.1", "172.16.0.1", "192.168.1.1", "127.0.0.1", "::1", "fd12:3456::1", "100.64.0.1", "100.101.102.103",
		"::ffff:10.0.0.1",
	} {
		if !PrivateNetworkAddress(netip.MustParseAddr(addr)) {
			t.Errorf("PrivateNetworkAddress(%s) = false, want true", addr)
		}
	}
	for _, addr := range neverAllowed {
		if PrivateNetworkAddress(netip.MustParseAddr(addr)) {
			t.Errorf("PrivateNetworkAddress(%s) = true, want false", addr)
		}
	}
	if PrivateNetworkAddress(netip.MustParseAddr("93.184.216.34")) || PrivateNetworkAddress(netip.Addr{}) {
		t.Error("a public or invalid address counts as private")
	}
}

var neverAllowed = []string{
	"169.254.169.254", "::ffff:169.254.169.254", "169.254.170.2", "100.100.100.200", "::ffff:100.100.100.200",
	"fd00:ec2::254", "fd00:ec2::23", "fd20:ce::254", "fd00:c1::a9fe:a9fe", "fd00:42::42",
	"fe80::1", "fe80::1%eth0", "fd12:3456::1%eth0", "64:ff9b::a9fe:a9fe%eth0",
	"0.0.0.0", "::", "224.0.0.1", "ff02::1", "255.255.255.255", "240.0.0.1", "192.0.0.192",
	"168.63.129.16", "::ffff:0:7f00:1", "2001:2::1", "5f00::1", "fec0::1",
	"::7f00:1", "2002:7f00:1::1", "64:ff9b::a9fe:a9fe",
}

func TestGuardedDialRuleNeverOpensReservedAddresses(t *testing.T) {
	for _, addr := range neverAllowed {
		for _, destination := range []string{"named.test:443", net.JoinHostPort(addr, "443")} {
			dial := GuardedDialRule(fakeResolver{addresses: []netip.Addr{netip.MustParseAddr(addr)}}, failIfDialed(t),
				func(string, netip.Addr) bool { return true })
			if _, err := dial(context.Background(), "tcp", destination); !errors.Is(err, ErrBlockedAddress) {
				t.Errorf("dial %s (%s) error = %v, want ErrBlockedAddress", destination, addr, err)
			}
		}
	}
}

func TestGuardedDialRuleChecksEveryAnswer(t *testing.T) {
	private, public := netip.MustParseAddr("::ffff:10.0.0.1"), netip.MustParseAddr("93.184.216.34")
	publicOnly := func(_ string, address netip.Addr) bool { return !BlockedAddress(address) }
	privateOnly := func(_ string, address netip.Addr) bool { return PrivateNetworkAddress(address) }
	for name, rule := range map[string]AddressRule{"public only": publicOnly, "private only": privateOnly} {
		for _, answers := range [][]netip.Addr{{public, private}, {private, public}} {
			dial := GuardedDialRule(fakeResolver{addresses: answers}, failIfDialed(t), rule)
			if _, err := dial(context.Background(), "tcp", "mixed.test:443"); !errors.Is(err, ErrBlockedAddress) {
				t.Errorf("%s with %v: error = %v, want ErrBlockedAddress", name, answers, err)
			}
		}
	}
}

func TestGuardedDialRuleSeesHostAndUnmappedAddress(t *testing.T) {
	var host, dialed string
	var address netip.Addr
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	dial := GuardedDialRule(fakeResolver{addresses: []netip.Addr{netip.MustParseAddr("::ffff:10.0.0.1")}},
		func(_ context.Context, _, target string) (net.Conn, error) {
			dialed = target
			return client, nil
		},
		func(h string, a netip.Addr) bool {
			host, address = h, a
			return h == "issuer.test"
		})
	if _, err := dial(context.Background(), "tcp", "Issuer.TEST:8443"); err != nil {
		t.Fatal(err)
	}
	if host != "issuer.test" || address != netip.MustParseAddr("10.0.0.1") || dialed != "[::ffff:10.0.0.1]:8443" {
		t.Fatalf("rule saw %q %v, dialed %q", host, address, dialed)
	}
	if _, err := dial(context.Background(), "tcp", "other.test:8443"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("other host error = %v, want ErrBlockedAddress", err)
	}
}

// The boolean form keeps its meaning: true opens everything.
func TestGuardedDialAllowPrivateIsUnchanged(t *testing.T) {
	var dialed string
	dial := GuardedDial(fakeResolver{}, func(_ context.Context, _, target string) (net.Conn, error) {
		dialed = target
		return nil, errors.New("stop")
	}, true)
	_, err := dial(context.Background(), "tcp", "169.254.169.254:80")
	if dialed != "169.254.169.254:80" || err == nil || err.Error() != "connect to destination host" {
		t.Fatalf("dialed %q, error %v", dialed, err)
	}
}

func failIfDialed(t *testing.T) DialContextFunc {
	return func(_ context.Context, _, target string) (net.Conn, error) {
		t.Errorf("dialed %s", target)
		return nil, errors.New("unexpected dial")
	}
}
