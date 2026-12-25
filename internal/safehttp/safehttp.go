// Package safehttp provides HTTP dialing primitives that reject destinations
// unsuitable for server-side requests, including private and link-local nets.
package safehttp

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
)

type Resolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

type DialContextFunc func(context.Context, string, string) (net.Conn, error)

// AddressRule decides whether a connection to host may use address. The host
// is the name or literal the caller dials, in lower case and without a port.
type AddressRule func(host string, address netip.Addr) bool

// ErrBlockedAddress is returned when a destination resolves to an address the
// caller may not reach.
var ErrBlockedAddress = errors.New("destination resolves to a blocked address")

// GuardedDial resolves the complete address set before dialing and rejects the
// destination if any answer is blocked. This prevents mixed-answer rebinding.
func GuardedDial(resolver Resolver, dial DialContextFunc, allowPrivate bool) DialContextFunc {
	return guardedDial(resolver, dial, func(_ string, address netip.Addr) bool {
		return allowPrivate || !BlockedAddress(address)
	})
}

// GuardedDialRule is GuardedDial with a rule instead of a switch. Every
// resolved address must be public or a PrivateNetworkAddress, and the rule must
// accept it. No rule can open link-local, metadata, multicast or reserved
// addresses.
func GuardedDialRule(resolver Resolver, dial DialContextFunc, rule AddressRule) DialContextFunc {
	return guardedDial(resolver, dial, func(host string, address netip.Addr) bool {
		// Only link-local addresses need a zone, and those are never allowed.
		if address.Zone() != "" || BlockedAddress(address) && !PrivateNetworkAddress(address) {
			return false
		}
		return rule(strings.ToLower(host), address.Unmap())
	})
}

func guardedDial(resolver Resolver, dial DialContextFunc, allowed AddressRule) DialContextFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, errors.New("invalid destination address")
		}
		var addresses []netip.Addr
		if literal, parseErr := netip.ParseAddr(host); parseErr == nil {
			addresses = []netip.Addr{literal}
		} else {
			addresses, err = resolver.LookupNetIP(ctx, "ip", host)
			if err != nil || len(addresses) == 0 {
				return nil, errors.New("resolve destination host")
			}
		}
		for _, resolved := range addresses {
			if !allowed(host, resolved) {
				return nil, ErrBlockedAddress
			}
		}
		for _, resolved := range addresses {
			connection, dialErr := dial(ctx, network, net.JoinHostPort(resolved.String(), port))
			if dialErr == nil {
				return connection, nil
			}
		}
		return nil, errors.New("connect to destination host")
	}
}

var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

// Metadata services that live inside otherwise private ranges. The IPv4 ones
// at 169.254.0.0/16 are link-local and need no entry.
var metadataPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.100.100.200/32"),     // Alibaba Cloud
	netip.MustParsePrefix("fd00:ec2::/32"),          // AWS
	netip.MustParsePrefix("fd20:ce::254/128"),       // Google Cloud
	netip.MustParsePrefix("fd00:c1::a9fe:a9fe/128"), // Oracle Cloud
	netip.MustParsePrefix("fd00:42::42/128"),        // Scaleway
}

// PrivateNetworkAddress reports whether an address belongs to a network an
// operator can run services in: private ranges, loopback and shared address
// space (100.64.0.0/10, used by Tailscale), without known metadata services.
func PrivateNetworkAddress(address netip.Addr) bool {
	address = address.Unmap()
	if address.Zone() != "" || !address.IsPrivate() && !address.IsLoopback() && !sharedAddressSpace.Contains(address) {
		return false
	}
	for _, prefix := range metadataPrefixes {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}

var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("5f00::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

// BlockedAddress reports whether an address is private or otherwise unsafe
// for a server-side request target.
func BlockedAddress(address netip.Addr) bool {
	// A prefix never contains an address with a zone.
	address = address.Unmap().WithZone("")
	if !address.IsValid() || address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() ||
		address.IsLinkLocalMulticast() || address.IsInterfaceLocalMulticast() || address.IsMulticast() || address.IsUnspecified() {
		return true
	}
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}
