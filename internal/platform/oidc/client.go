package oidc

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"supermetry/internal/safehttp"
)

const (
	connectTimeout  = 5 * time.Second
	requestTimeout  = 10 * time.Second
	maxResponse     = 1 << 20
	maxHeaderBytes  = 64 << 10
	maxURLLength    = 2048
	idleConnTimeout = 30 * time.Second
)

// schemeTransport sends plain HTTP through a transport with a stricter dial
// rule, because a dialer cannot see the scheme.
type schemeTransport struct {
	secure, plain http.RoundTripper
}

func (t schemeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	switch request.URL.Scheme {
	case "https":
		return t.secure.RoundTrip(request)
	case "http":
		return t.plain.RoundTrip(request)
	}
	return nil, errors.New("unsupported scheme")
}

func newClient(issuerHost string, opts Options) *http.Client {
	private := func(host string, address netip.Addr) bool {
		return opts.AllowPrivate && host == issuerHost && safehttp.PrivateNetworkAddress(address)
	}
	public := func(host string, address netip.Addr) bool {
		return !safehttp.BlockedAddress(address) || private(host, address)
	}
	return &http.Client{
		Timeout:       opts.requestTimeout,
		Transport:     schemeTransport{secure: newTransport(public, opts), plain: newTransport(private, opts)},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func newTransport(rule safehttp.AddressRule, opts Options) *http.Transport {
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            safehttp.GuardedDialRule(opts.resolver, opts.dial, rule),
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: opts.rootCAs},
		TLSHandshakeTimeout:    connectTimeout,
		MaxResponseHeaderBytes: maxHeaderBytes,
		MaxIdleConns:           4,
		IdleConnTimeout:        idleConnTimeout,
		// A compressed answer could grow past the limit before we count it.
		DisableCompression: true,
	}
}

// fetch is the only place that talks to the provider. It returns the body of
// any complete answer that is not a redirect or a server error.
func (p *Provider) fetch(step Step, request *http.Request) (int, []byte, error) {
	failure := fail(step, ClassUnavailable)
	failure.Host = request.URL.Host
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "Supermetry")
	response, err := p.client.Do(request)
	if err != nil {
		failure.Class = networkClass(err)
		if failure.Class == ClassBlockedAddress && !p.opts.AllowPrivate && strings.EqualFold(request.URL.Hostname(), p.issuer.Hostname()) {
			failure.Hint = "access to a provider in a private network is not allowed by the configuration"
		}
		return 0, nil, failure
	}
	defer response.Body.Close()
	failure.Status = response.StatusCode
	switch {
	case response.StatusCode >= 300 && response.StatusCode < 400:
		failure.Class = ClassRedirect
		return 0, nil, failure
	case response.StatusCode >= 500:
		return 0, nil, failure
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err != nil {
		failure.Class = networkClass(err)
		return 0, nil, failure
	}
	if len(body) > maxResponse {
		failure.Class = ClassTooLarge
		return 0, nil, failure
	}
	return response.StatusCode, body, nil
}

// parseEndpoint accepts absolute https URLs. Plain http is accepted only for
// the host of an issuer that itself uses plain http.
func (p *Provider) parseEndpoint(raw string) (*url.URL, bool) {
	parsed, ok := parseHTTPURL(raw)
	if !ok || parsed.Scheme == "http" && (p.issuer.Scheme != "http" || !strings.EqualFold(parsed.Hostname(), p.issuer.Hostname())) {
		return nil, false
	}
	return parsed, true
}

func parseHTTPURL(raw string) (*url.URL, bool) {
	if raw == "" || len(raw) > maxURLLength || strings.Contains(raw, "#") {
		return nil, false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" && parsed.Scheme != "http" || parsed.User != nil || parsed.Opaque != "" {
		return nil, false
	}
	return parsed, validHost(parsed.Hostname())
}

// validHost keeps host names safe to log and to compare: international names
// must be written in their ASCII form.
func validHost(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return !strings.Contains(host, "%")
	}
	for _, c := range []byte(host) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '.' && c != '_' {
			return false
		}
	}
	return host != "" && len(host) <= 253
}

func defaultDialer() safehttp.DialContextFunc {
	return (&net.Dialer{Timeout: connectTimeout}).DialContext
}
