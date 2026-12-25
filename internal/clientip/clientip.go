// Package clientip resolves the effective client address behind configured
// trusted proxies without retaining or logging it.
package clientip

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Resolve returns the direct peer unless it belongs to a trusted proxy range.
// For trusted peers it walks X-Forwarded-For from the nearest hop outward and
// returns the first public, non-proxy address.
func Resolve(r *http.Request, trusted []netip.Prefix) (netip.Addr, bool) {
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	if !ok {
		return netip.Addr{}, false
	}
	peer = peer.Unmap()
	if contains(trusted, peer) {
		hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		for index := len(hops) - 1; index >= 0; index-- {
			hop, err := netip.ParseAddr(strings.TrimSpace(hops[index]))
			if err != nil {
				continue
			}
			hop = hop.Unmap().WithZone("") // a zone can be a text of any length
			if isPublic(hop) && !contains(trusted, hop) {
				return hop, true
			}
		}
	}
	return peer, true
}

// ResolveAccessClient resolves the client address for access-control
// decisions. Unlike Resolve, which skips non-public hops to find a useful
// geolocation address, it treats the nearest untrusted hop of any kind as the
// client, so a private client cannot hide behind a spoofed loopback hop. A
// malformed hop in a trusted chain is rejected rather than skipped.
func ResolveAccessClient(r *http.Request, trusted []netip.Prefix) (netip.Addr, bool) {
	peer, ok := parseRemoteAddr(r.RemoteAddr)
	if !ok {
		return netip.Addr{}, false
	}
	peer = peer.Unmap()
	if !contains(trusted, peer) {
		return peer, true
	}
	client := peer
	values := r.Header.Values("X-Forwarded-For")
	for valueIndex := len(values) - 1; valueIndex >= 0; valueIndex-- {
		hops := strings.Split(values[valueIndex], ",")
		for index := len(hops) - 1; index >= 0; index-- {
			text := strings.TrimSpace(hops[index])
			if text == "" {
				continue
			}
			hop, err := netip.ParseAddr(text)
			if err != nil {
				return netip.Addr{}, false
			}
			hop = hop.Unmap()
			if !contains(trusted, hop) {
				return hop, true
			}
			client = hop
		}
	}
	return client, true
}

func parseRemoteAddr(remote string) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	addr, err := netip.ParseAddr(host)
	return addr, err == nil
}

func contains(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func isPublic(addr netip.Addr) bool {
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !addr.IsLoopback() && !addr.IsLinkLocalUnicast()
}

// nat64 is the well-known prefix whose addresses embed an IPv4 address.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

func rateLimitAddr(addr netip.Addr) netip.Addr {
	if nat64.Contains(addr) {
		bytes := addr.As16()
		return netip.AddrFrom4([4]byte(bytes[12:]))
	}
	return addr.Unmap()
}

// RateLimitIdentity returns the text that identifies addr in per-client limits:
// an IPv4 address (also when written as IPv4-mapped or NAT64 IPv6), or the /64
// network of an IPv6 address, because one subscriber usually controls a whole
// /64. It is for limits only; do not use it where the exact address matters.
func RateLimitIdentity(addr netip.Addr) string {
	addr = rateLimitAddr(addr)
	if addr.Is6() {
		return masked(addr, 64)
	}
	return addr.String()
}

// RateLimitNetwork returns the /48 network of an IPv6 address, or "" for IPv4.
// One subscriber can hold up to a /48 and so many /64 identities, but unrelated
// subscribers can also share one: give it a looser limit than an identity.
func RateLimitNetwork(addr netip.Addr) string {
	addr = rateLimitAddr(addr)
	if !addr.Is6() {
		return ""
	}
	return masked(addr, 48)
}

// masked drops the host bits and any zone.
func masked(addr netip.Addr, bits int) string {
	return netip.PrefixFrom(addr.WithZone(""), bits).Masked().String()
}
