package oidc

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"slices"

	jose "github.com/go-jose/go-jose/v4"
)

const (
	maxKeys       = 100
	minRSABits    = 2048
	maxRSABits    = 4096             // enforced by go-jose, see jose.MaxRSAModulusBits
	maxKeyMember  = maxRSABits/6 + 4 // base64url length of the longest modulus
	maxRSAExpSize = 8

	// ed25519Name is the name RFC 9864 gives to EdDSA with an Ed25519 key. We
	// accept it on keys. Tokens must say EdDSA: go-jose does not verify tokens
	// with the new name.
	ed25519Name = "Ed25519"
)

type keySet struct {
	url  string
	keys []jose.JSONWebKey
}

// loadKeys returns the provider's keys, from memory unless they are old, come
// from another address or reload is set.
func (p *Provider) loadKeys(ctx context.Context, address string, reload bool) ([]jose.JSONWebKey, error) {
	load := func(ctx context.Context) (keySet, error) {
		keys, err := p.fetchKeys(ctx, address)
		return keySet{url: address, keys: keys}, err
	}
	set, err := p.keys.get(ctx, reload, load)
	if err == nil && set.url != address {
		set, err = p.keys.get(ctx, true, load)
	}
	return set.keys, err
}

func (p *Provider) fetchKeys(ctx context.Context, address string) ([]jose.JSONWebKey, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, fail(StepKeys, ClassKeys)
	}
	request.Header.Set("Cache-Control", "no-cache")
	status, body, err := p.fetch(StepKeys, request)
	if err != nil {
		return nil, err
	}
	keys := []jose.JSONWebKey(nil)
	if status == http.StatusOK {
		keys = parseKeys(body, p.opts.decodeKey)
	}
	if len(keys) == 0 {
		failure := fail(StepKeys, ClassKeys)
		failure.Status, failure.Host = status, request.URL.Host
		return nil, failure
	}
	return keys, nil
}

// publicKey holds the members that describe a public signing key. Private
// members and certificates never reach the key parser.
type publicKey struct {
	Type      string `json:"kty"`
	ID        string `json:"kid,omitempty"`
	Use       string `json:"use,omitempty"`
	Algorithm string `json:"alg,omitempty"`
	N         string `json:"n,omitempty"`
	E         string `json:"e,omitempty"`
	Curve     string `json:"crv,omitempty"`
	X         string `json:"x,omitempty"`
	Y         string `json:"y,omitempty"`
}

// parseKeys returns the usable signing keys. As RFC 7517 section 5 asks, it
// skips keys it does not understand instead of refusing the whole set. The set
// is therefore read leniently and each key strictly. Only a set that is not
// JSON at all, or has too many keys, is refused as a whole.
func parseKeys(body []byte, decode func([]byte) (jose.JSONWebKey, error)) []jose.JSONWebKey {
	var document struct {
		Keys []jsontext.Value `json:"keys"`
	}
	lenient := json.JoinOptions(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if json.Unmarshal(body, &document, lenient) != nil || len(document.Keys) > maxKeys {
		return nil
	}
	var keys []jose.JSONWebKey
	for _, raw := range document.Keys {
		var public publicKey
		if json.Unmarshal(raw, &public) != nil {
			continue
		}
		if public.Algorithm == ed25519Name {
			public.Algorithm = string(jose.EdDSA)
		}
		if !public.plausible() {
			continue
		}
		member, err := json.Marshal(public)
		if err != nil {
			continue
		}
		if key, err := decode(member); err == nil && usableKey(key.Key) {
			keys = append(keys, key)
		}
	}
	return keys
}

func (k publicKey) plausible() bool {
	return (k.Type == "RSA" || k.Type == "EC" || k.Type == "OKP") &&
		(k.Use == "" || k.Use == "sig") &&
		(k.Algorithm == "" || slices.Contains(signingAlgorithms, jose.SignatureAlgorithm(k.Algorithm))) &&
		len(k.N) <= maxKeyMember && len(k.E) <= maxRSAExpSize && len(k.X) <= maxKeyMember && len(k.Y) <= maxKeyMember
}

func usableKey(key any) bool {
	switch key := key.(type) {
	case *rsa.PublicKey:
		return key.N.BitLen() >= minRSABits
	case *ecdsa.PublicKey, ed25519.PublicKey:
		return true
	}
	return false
}

func decodeKey(data []byte) (jose.JSONWebKey, error) {
	var key jose.JSONWebKey
	err := key.UnmarshalJSON(data)
	return key, err
}

// verifySignature returns the signed payload. If no known key fits, it loads
// the keys once more, because the provider may have changed them.
func (p *Provider) verifySignature(ctx context.Context, provider *metadata, raw string) ([]byte, error) {
	token, err := jose.ParseSignedCompact(raw, provider.algorithms)
	if err != nil || len(token.Signatures) != 1 {
		return nil, fail(StepIDToken, ClassSignature)
	}
	header := token.Signatures[0].Header
	// We understand no critical extension. go-jose would accept b64, even when
	// it is not marked critical; RFC 7797 section 7 forbids it in a JWT.
	for _, name := range []jose.HeaderKey{"crit", "b64"} {
		if _, found := header.ExtraHeaders[name]; found {
			return nil, fail(StepIDToken, ClassSignature)
		}
	}
	for _, reload := range []bool{false, true} {
		keys, err := p.loadKeys(ctx, provider.keys, reload)
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			if header.KeyID != "" && key.KeyID != header.KeyID || key.Algorithm != "" && key.Algorithm != header.Algorithm {
				continue
			}
			if payload, err := token.Verify(key.Key); err == nil {
				return payload, nil
			}
		}
	}
	return nil, fail(StepIDToken, ClassSignature)
}
