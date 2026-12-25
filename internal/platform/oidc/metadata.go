package oidc

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"

	jose "github.com/go-jose/go-jose/v4"
)

// signingAlgorithms are the accepted ID token algorithms: public keys only.
var signingAlgorithms = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512,
	jose.PS256, jose.PS384, jose.PS512,
	jose.ES256, jose.ES384, jose.ES512,
	jose.EdDSA,
}

type metadata struct {
	authorization *url.URL
	token         string
	keys          string
	userInfo      string // empty if the provider has none
	algorithms    []jose.SignatureAlgorithm
	secretInBody  bool // client_secret_post instead of client_secret_basic
	responseIss   bool // RFC 9207: every response names the issuer
}

func (p *Provider) metadata(ctx context.Context) (*metadata, error) {
	return p.discovered.get(ctx, false, p.discover)
}

func (p *Provider) discover(ctx context.Context) (*metadata, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimSuffix(p.opts.Issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, fail(StepDiscovery, ClassMetadata)
	}
	status, body, err := p.fetch(StepDiscovery, request)
	if err != nil {
		return nil, err
	}
	failure := fail(StepDiscovery, ClassMetadata)
	failure.Status, failure.Host = status, request.URL.Host
	if status != http.StatusOK {
		return nil, failure
	}
	result, class, hint := p.parseMetadata(body)
	if class != "" {
		failure.Class, failure.Hint = class, hint
		return nil, failure
	}
	return result, nil
}

func (p *Provider) parseMetadata(body []byte) (*metadata, Class, string) {
	var document struct {
		Issuer        string    `json:"issuer"`
		Authorization string    `json:"authorization_endpoint"`
		Token         string    `json:"token_endpoint"`
		Keys          string    `json:"jwks_uri"`
		UserInfo      string    `json:"userinfo_endpoint"`
		Algorithms    []string  `json:"id_token_signing_alg_values_supported"`
		ClientAuth    *[]string `json:"token_endpoint_auth_methods_supported"`
		ResponseIss   bool      `json:"authorization_response_iss_parameter_supported"`
	}
	if json.Unmarshal(body, &document) != nil {
		return nil, ClassMetadata, "the discovery document is not valid JSON"
	}
	if document.Issuer != p.opts.Issuer {
		return nil, ClassIssuerMismatch, issuerHint(p.opts.Issuer, document.Issuer)
	}
	result := &metadata{token: document.Token, keys: document.Keys, userInfo: document.UserInfo, responseIss: document.ResponseIss}
	var ok bool
	if result.authorization, ok = p.parseEndpoint(document.Authorization); !ok {
		return nil, ClassMetadata, "authorization_endpoint is missing or not allowed"
	}
	if _, ok = p.parseEndpoint(document.Token); !ok {
		return nil, ClassMetadata, "token_endpoint is missing or not allowed"
	}
	if _, ok = p.parseEndpoint(document.Keys); !ok {
		return nil, ClassMetadata, "jwks_uri is missing or not allowed"
	}
	if _, ok = p.parseEndpoint(document.UserInfo); !ok && document.UserInfo != "" {
		return nil, ClassMetadata, "userinfo_endpoint is not allowed"
	}
	if len(document.Algorithms) == 0 {
		// The provider must support RS256 (OpenID Connect Discovery, section 3).
		result.algorithms = []jose.SignatureAlgorithm{jose.RS256}
	}
	for _, algorithm := range signingAlgorithms {
		if slices.Contains(document.Algorithms, string(algorithm)) {
			result.algorithms = append(result.algorithms, algorithm)
		}
	}
	if len(result.algorithms) == 0 {
		return nil, ClassMetadata, "no supported ID token signing algorithm"
	}
	if methods := document.ClientAuth; methods != nil && !slices.Contains(*methods, "client_secret_basic") {
		if !slices.Contains(*methods, "client_secret_post") {
			return nil, ClassMetadata, "the token endpoint does not accept a client secret"
		}
		result.secretInBody = true
	}
	return result, "", ""
}

// issuerHint says how two issuers differ without quoting the provider.
func issuerHint(configured, discovered string) string {
	ours, theirs := strings.TrimSuffix(configured, "/"), strings.TrimSuffix(discovered, "/")
	_, ourRest, _ := strings.Cut(ours, "://")
	_, theirRest, _ := strings.Cut(theirs, "://")
	switch {
	case discovered == "":
		return "the discovery document names no issuer"
	case ours == theirs:
		return "the configured issuer and the provider's differ only in the trailing slash"
	case strings.EqualFold(ours, theirs):
		return "the configured issuer and the provider's differ only in upper and lower case"
	case ourRest == theirRest:
		return "the configured issuer and the provider's differ only in http and https"
	}
	return "the provider's discovery document names another issuer"
}
