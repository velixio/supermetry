package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"supermetry/internal/updater/release"
)

type fixedManifest struct{ manifest, signature []byte }

func (f fixedManifest) FetchManifest(context.Context, string) ([]byte, []byte, error) {
	return f.manifest, f.signature, nil
}

func TestSignedImage(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyring, err := updaterReleaseKeyring(base64.StdEncoding.EncodeToString(public))
	if err != nil {
		t.Fatal(err)
	}
	digest := "sha256:" + strings.Repeat("d", 64)
	manifest, err := release.MarshalCanonical(release.Manifest{
		FormatVersion: 1, Version: "v1.2.0", Commit: strings.Repeat("1", 40),
		PublishedAt: "2026-10-14T02:03:04Z", Stable: true, MinimumVersion: "v1.0.0",
		Schema:    release.Schema{Version: 42},
		Artifacts: []release.Artifact{{Name: "supermetry_1.2.0_linux_amd64.tar.gz", OS: "linux", Arch: "amd64", Size: 1, SHA256: strings.Repeat("b", 64)}},
		Container: &release.Container{Image: "ghcr.io/velixio/supermetry", Digest: "sha256:" + strings.Repeat("c", 64), Platforms: []release.ContainerPlatform{{OS: "linux", Arch: "amd64", Digest: digest}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := sha256.Sum256(public)
	signature, err := release.MarshalSignature(release.DetachedSignature{KeyID: "ed25519-" + hex.EncodeToString(id[:8]), Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(private, manifest))})
	if err != nil {
		t.Fatal(err)
	}
	signed := fixedManifest{manifest, signature}
	changed := fixedManifest{[]byte(strings.Replace(string(manifest), strings.Repeat("d", 64), strings.Repeat("e", 64), 1)), signature}
	for _, tt := range []struct {
		name, version, arch string
		client              fixedManifest
		want                string
	}{
		{"release", "1.2.0", "amd64", signed, "ghcr.io/velixio/supermetry@" + digest},
		{"with v", "v1.2.0", "amd64", signed, "ghcr.io/velixio/supermetry@" + digest},
		{"manifest of another version", "1.3.0", "amd64", signed, ""},
		{"no image for this machine", "1.2.0", "arm64", signed, ""},
		{"changed digest", "1.2.0", "amd64", changed, ""},
	} {
		files := http.NewServeMux()
		files.HandleFunc("/files/release-manifest.json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tt.client.manifest) })
		files.HandleFunc("/files/release-manifest.json.sig", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tt.client.signature) })
		server := httptest.NewServer(files)
		defer server.Close()
		if got, err := signedImageFrom(context.Background(), mirror{release.NewClient(nil), server.URL + "/files/"}, keyring, tt.version, tt.arch); got != tt.want || (err == nil) != (tt.want != "") {
			t.Errorf("%s from a mirror: image %q, error %v", tt.name, got, err)
		}
		got, err := signedImageFrom(context.Background(), tt.client, keyring, tt.version, tt.arch)
		if got != tt.want || (err == nil) != (tt.want != "") {
			t.Errorf("%s: image %q, error %v", tt.name, got, err)
		}
	}
}
