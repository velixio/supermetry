package config

import (
	"encoding/binary"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"testing"

	"supermetry/internal/clientip"
	"supermetry/internal/salts"
)

func defaultRoute(ip string) string {
	addr := netip.MustParseAddr(ip).As4()
	return fmt.Sprintf("eth0\t00000000\t%08X\t0003\t0\t0\t0\t00000000\t0\t0\t0\n", binary.NativeEndian.Uint32(addr[:]))
}

func TestDockerGatewayVisitors(t *testing.T) {
	for _, host := range []string{"172.19.0.1", "10.33.1.254"} {
		routes := "Iface Destination Gateway Flags RefCnt Use Metric Mask\neth0 000013AC 00000000 0001 0 0 0 0000FFFF\n" + defaultRoute(host)
		gateway, err := dockerGateway([]byte(routes))
		if err != nil || gateway != netip.MustParsePrefix(host+"/32") {
			t.Fatalf("expected one gateway host (%v)", err)
		}
		trusted := []netip.Prefix{gateway}
		req := httptest.NewRequest("POST", "/", nil)
		req.RemoteAddr = host + ":1234"
		var ids []int64
		for _, visitor := range []string{"192.0.2.1", "198.51.100.1"} {
			req.Header.Set("X-Forwarded-For", visitor)
			ip, ok := clientip.Resolve(req, trusted)
			if !ok || ip.String() != visitor {
				t.Fatal("lost forwarded visitor address")
			}
			ids = append(ids, salts.VisitorID([]byte("same day"), 1, ip.String(), "same browser"))
		}
		if ids[0] == ids[1] {
			t.Fatal("distinct visitors merged")
		}
		req.RemoteAddr = gateway.Addr().Next().String() + ":1234"
		if ip, ok := clientip.Resolve(req, trusted); !ok || ip != gateway.Addr().Next() {
			t.Fatal("trusted another container")
		}
	}
}

func TestDockerGatewayRejectsInvalidRoutes(t *testing.T) {
	good := defaultRoute("172.20.0.1")
	for _, routes := range []string{"", "eth0 00000000", "eth0 00000000 XXXXXXXX 0003 0 0 0 00000000", defaultRoute("0.0.0.0"), defaultRoute("127.0.0.1"), defaultRoute("192.0.2.1"), good + defaultRoute("172.21.0.1")} {
		if prefix, err := dockerGateway([]byte(routes)); err == nil || prefix.IsValid() {
			t.Error("accepted missing, invalid or ambiguous gateway")
		}
	}
}
