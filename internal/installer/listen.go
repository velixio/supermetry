package installer

import (
	"bytes"
	"context"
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
	composeBuild  = regexp.MustCompile(`(?m)^        VERSION: "([^"]*)"$`)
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

// downloadImage returns the image to install. Where the update helper is
// installed too, it is the signed one: dashboard updates accept no other.
func downloadImage(ctx context.Context, opts Options, sys System) (string, error) {
	if sys.SignedImage == nil || !managedDocker(opts, sys.GOOS) {
		return dockerImage(opts.Version), nil
	}
	image, err := sys.SignedImage(ctx, opts.Version)
	if err != nil {
		return "", fmt.Errorf("could not check the signature of Supermetry %s. Nothing was changed: %w", opts.Version, err)
	}
	return image, nil
}

// composeImage returns the Supermetry image of an installed Compose file. It is
// empty for a local build.
func composeImage(compose []byte) string {
	if match := composeAppRef.FindSubmatch(compose); match != nil {
		return string(match[1])
	}
	return ""
}

// composeEdited reports whether an installed Compose file differs from what this
// or an earlier installer wrote for the same image, address and update helper.
func composeEdited(installed []byte) bool {
	const placeholder = "installed-version"
	// A local build of the latest version does not name one.
	values := ComposeValues{Version: "latest", Image: "build"}
	if match := composeBuild.FindSubmatch(installed); match != nil {
		values.Version = string(match[1])
	}
	if match := composePort.FindSubmatch(installed); match != nil {
		// As written: earlier installers did not turn localhost into an IP address.
		values.ListenHost, values.Port = string(match[1]), string(match[2])
	}
	image := composeImage(installed)
	if image != "" {
		values.Version, values.Image = placeholder, "download"
	}
	if group := composeGroup.FindSubmatch(installed); group != nil {
		values.Updater, values.UpdaterGID = true, string(group[1])
	}
	for _, source := range append([]string{composeTemplate}, earlierComposeTemplates...) {
		expected := bytes.Replace(renderCompose(source, values), []byte(dockerImage(placeholder)), []byte(image), 1)
		if bytes.Equal(installed, expected) {
			return false
		}
	}
	return true
}

// errComposeEdited stops an upgrade that would drop changes made by hand. It
// does not suggest an override file, because dashboard updates ignore one.
func errComposeEdited(path string, installed []byte, image string, opts Options) error {
	keep := "To keep your changes, do not use the installer for this upgrade: get the new version into your file yourself"
	if composeImage(installed) != "" {
		keep = fmt.Sprintf(`To keep your changes, set this line in the file yourself:
    image: %s
  and then run: sudo docker compose --project-directory %s up -d`, image, shellQuote(opts.Dir))
	}
	return fmt.Errorf(`%s was changed by hand, and the installer would replace it. Nothing was changed.
- %s
- To use the installer's file instead, run the installer again with --replace-compose. Your file is saved next to it.
  WARNING: the installer's file keeps the database in the Docker volume %s_postgres-data. If your file uses another volume or database, Supermetry would start with an empty one`, path, keep, composeProject(opts.Dir))
}
