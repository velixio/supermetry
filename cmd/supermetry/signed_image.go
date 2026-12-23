package main

import (
	"context"
	"errors"
	"runtime"
	"strings"

	"supermetry/internal/updater/release"
)

type manifestFetcher interface {
	FetchManifest(ctx context.Context, version string) (manifest, signature []byte, err error)
}

// signedImage returns the image of a release by the digest that its signed
// manifest names for this machine.
func signedImage(ctx context.Context, version string) (string, error) {
	keyring, err := updaterReleaseKeyring(releaseTrustedPublicKeys)
	if err != nil {
		return "", err
	}
	return signedImageFrom(ctx, release.NewClient(nil), keyring, version, runtime.GOARCH)
}

func signedImageFrom(ctx context.Context, client manifestFetcher, keyring release.Keyring, version, goarch string) (string, error) {
	version = "v" + strings.TrimPrefix(version, "v")
	manifestBytes, signature, err := client.FetchManifest(ctx, version)
	if err != nil {
		return "", err
	}
	manifest, err := keyring.Verify(manifestBytes, signature)
	if err != nil {
		return "", err
	}
	if manifest.Version != version {
		return "", errors.New("the signed manifest is for another version")
	}
	container, err := release.ContainerFor(manifest, "linux", goarch)
	if err != nil {
		return "", err
	}
	return container.Image + "@" + container.Digest, nil
}
