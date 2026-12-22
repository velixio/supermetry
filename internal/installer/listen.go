package installer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
)

func validateListen(value string) error {
	host, port, err := net.SplitHostPort(value)
	if err != nil || host == "" || !validPort(port) {
		return errors.New("listen address must be HOST:PORT")
	}
	return nil
}

func validPort(port string) bool {
	number, err := strconv.Atoi(port)
	return err == nil && number > 0 && number < 65536
}

// usableListen completes a listen address the server accepts, such as :8787, to
// HOST:PORT. It returns an empty string for an invalid address.
func usableListen(value string) string {
	host, port, err := net.SplitHostPort(value)
	if err != nil || !validPort(port) {
		return ""
	}
	if host == "" {
		host = "0.0.0.0"
	}
	return net.JoinHostPort(host, port)
}

func listensEverywhere(listen string) bool {
	host, _, _ := net.SplitHostPort(listen)
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

// checkLoopback stops for an address, such as a LAN address, that does not
// answer on this machine's loopback interface. The readiness check and the
// update helper only use loopback.
func checkLoopback(listen string, docker bool) error {
	host, port, _ := net.SplitHostPort(listen)
	if ip := net.ParseIP(host); host == "localhost" || (ip != nil && (ip.IsLoopback() || ip.IsUnspecified())) {
		return nil
	}
	return fmt.Errorf(`Supermetry cannot listen on %s only: it must also answer on 127.0.0.1, where the readiness check and dashboard updates reach it. Nothing was changed. Run the installer again with one of these:
  --listen 127.0.0.1:%[2]s   and a reverse proxy in front (recommended)
  --listen 0.0.0.0:%[2]s     opens the port on every network interface; %[3]s`, listen, port, firewallAdvice(docker))
}

func firewallAdvice(docker bool) string {
	if docker {
		return "limit access with a firewall outside this machine, because Docker's published ports bypass ufw"
	}
	return "limit access with a firewall rule"
}

func warnOpenListen(out io.Writer, opts Options) {
	if listensEverywhere(opts.Listen) {
		fmt.Fprintf(out, "Warning: %s opens the port on every network interface. Use 127.0.0.1 with a reverse proxy, or %s.\n", opts.Listen, firewallAdvice(opts.Mode == "docker"))
	}
}

var (
	composePort   = regexp.MustCompile(`(?m)^\s+- ["']?(?:([^"'\s]+):)?(\d+):8787(?:/tcp)?["']?\s*$`)
	composeAppRef = regexp.MustCompile(`(?m)^    image: (ghcr\.io/velixio/supermetry[:@]\S+)$`)
	composeGroup  = regexp.MustCompile(`(?m)^    group_add:\n      - "(\d+)"$`)
)

// composeListen returns the published address of an installed Compose file.
func composeListen(compose []byte) string {
	match := composePort.FindSubmatch(compose)
	if match == nil {
		return ""
	}
	return usableListen(string(match[1]) + ":" + string(match[2]))
}

// composeAddress splits a listen address for a Compose port mapping, which
// takes an IP address only, with IPv6 in brackets.
func composeAddress(listen string) (host, port string) {
	host, port, _ = net.SplitHostPort(listen)
	if host == "localhost" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return host, port
}

func dockerImage(version string) string { return "ghcr.io/velixio/supermetry:" + version }

// composeImage returns the Supermetry image of an installed Compose file. It is
// empty for a local build.
func composeImage(compose []byte) string {
	if match := composeAppRef.FindSubmatch(compose); match != nil {
		return string(match[1])
	}
	return ""
}

// composeEdited reports whether an installed Compose file differs from what this
// installer writes for the same version and address. A file from an installer
// with another template also counts, because its content is lost in the same way.
func composeEdited(installed []byte) bool {
	const placeholder = "installed-version"
	values := ComposeValues{Version: placeholder, Image: "build"}
	values.ListenHost, values.Port = composeAddress(composeListen(installed))
	image := composeImage(installed)
	if image != "" {
		values.Image = "download"
	}
	if group := composeGroup.FindSubmatch(installed); group != nil {
		values.Updater, values.UpdaterGID = true, string(group[1])
	}
	expected := bytes.Replace(RenderCompose(values), []byte(dockerImage(placeholder)), []byte(image), 1)
	return !bytes.Equal(installed, expected)
}
