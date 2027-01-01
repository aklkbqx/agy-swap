package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

const (
	publishedReleases      = "https://github.com/aklkbqx/agy-swap/releases/download"
	maxPublishedAssetBytes = 128 << 20
)

// verifyPublished downloads every file of a release and compares its SHA-256
// with checksums.txt. The site makes this version the default download, so this
// runs before a push.
func verifyPublished(version, baseURL string, client *http.Client) error {
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	base := strings.TrimRight(baseURL, "/") + "/v" + version + "/"
	status, manifest, _, err := fetch(client, base+"checksums.txt")
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("release v%s is not published: checksums.txt returned %d", version, status)
	}
	checksums, err := parseChecksums(bytes.NewReader(manifest))
	if err != nil {
		return err
	}
	var faults []string
	if pub := strings.TrimSpace(os.Getenv("AGY_SWAP_RELEASE_PUBKEY")); pub != "" {
		if sigErr := verifyPublishedSignature(base+"checksums.txt.sig", manifest, pub, client); sigErr != nil {
			faults = append(faults, sigErr.Error())
		}
	}
	for _, target := range releaseTargets {
		name := "agy-swap_v" + version + "_" + target
		wantSum, ok := checksums[name]
		if !ok {
			faults = append(faults, "checksum missing: "+name)
			continue
		}
		gotSum, statusCode, dlErr := downloadSHA256(client, base+name)
		if dlErr != nil {
			faults = append(faults, fmt.Sprintf("%s: %v", name, dlErr))
			continue
		}
		if statusCode != http.StatusOK {
			faults = append(faults, fmt.Sprintf("%s returned %d", name, statusCode))
			continue
		}
		if !strings.EqualFold(gotSum, wantSum) {
			faults = append(faults, fmt.Sprintf("checksum mismatch: %s (got %s, want %s)", name, gotSum, wantSum))
		}
	}
	if len(faults) > 0 {
		return errors.New("release v" + version + " is incomplete:\n  " + strings.Join(faults, "\n  "))
	}
	return nil
}

func downloadSHA256(client *http.Client, address string) (string, int, error) {
	resp, err := client.Get(address)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode, nil
	}
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(resp.Body, maxPublishedAssetBytes+1))
	if err != nil {
		return "", resp.StatusCode, err
	}
	if n > maxPublishedAssetBytes {
		return "", resp.StatusCode, fmt.Errorf("exceeds %d bytes", maxPublishedAssetBytes)
	}
	return hex.EncodeToString(digest.Sum(nil)), resp.StatusCode, nil
}

func verifyPublishedSignature(sigURL string, manifest []byte, pubSpec string, client *http.Client) error {
	pub, err := parseEd25519PublicKey(pubSpec)
	if err != nil {
		return err
	}
	status, rawSig, _, err := fetch(client, sigURL)
	if err != nil {
		return fmt.Errorf("checksums.txt.sig: %w", err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("checksums.txt.sig returned %d", status)
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(rawSig)))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("invalid signature encoding in checksums.txt.sig")
	}
	if !ed25519.Verify(pub, manifest, sig) {
		return errors.New("signature verification failed for checksums.txt.sig")
	}
	return nil
}
