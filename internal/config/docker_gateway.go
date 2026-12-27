package config

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// DockerGateway selects the host on the installer's single Docker bridge.
// Compose can assign a different subnet when it recreates the network.
const DockerGateway = "docker-gateway"

func loadDockerGateway() (netip.Prefix, error) {
	routes, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return netip.Prefix{}, err
	}
	return dockerGateway(routes)
}

func dockerGateway(routes []byte) (netip.Prefix, error) {
	const upAndGateway = 0x1 | 0x2 // RTF_UP | RTF_GATEWAY
	var gateway netip.Prefix
	invalid := errors.New("docker-gateway requires one private IPv4 default gateway on the Docker bridge")
	for line := range strings.SplitSeq(string(routes), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] != "00000000" {
			continue
		}
		if len(fields) < 8 {
			return netip.Prefix{}, invalid
		}
		if fields[7] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(fields[3], 16, 16)
		if err != nil || flags&upAndGateway != upAndGateway || len(fields[2]) != 8 || gateway.IsValid() {
			return netip.Prefix{}, invalid
		}
		value, err := strconv.ParseUint(fields[2], 16, 32)
		if err != nil {
			return netip.Prefix{}, invalid
		}
		// Linux prints /proc/net/route addresses as native-endian integers.
		var octets [4]byte
		binary.NativeEndian.PutUint32(octets[:], uint32(value))
		addr := netip.AddrFrom4(octets)
		if !addr.IsPrivate() {
			return netip.Prefix{}, invalid
		}
		gateway = netip.PrefixFrom(addr, 32)
	}
	if !gateway.IsValid() {
		return netip.Prefix{}, invalid
	}
	return gateway, nil
}
