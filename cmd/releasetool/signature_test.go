package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestSignAndVerifyChecksumsRoundtripAndTamper(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	checksums := filepath.Join(dir, "checksums.txt")
	if writeErr := os.WriteFile(checksums, []byte("abcd1234  agy-swap_v2.0.0_darwin_arm64\n"), 0o644); writeErr != nil {
		t.Fatal(writeErr)
	}
	keyPath := filepath.Join(dir, "signing.key")
	if writeErr := os.WriteFile(keyPath, []byte(base64.StdEncoding.EncodeToString(priv.Seed())), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	sigPath := filepath.Join(dir, "checksums.txt.sig")
	if signErr := run([]string{"sign-checksums", checksums, keyPath, sigPath}); signErr != nil {
		t.Fatalf("sign-checksums: %v", signErr)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	if verifyErr := run([]string{"verify-signature", checksums, sigPath, pubB64}); verifyErr != nil {
		t.Fatalf("verify-signature (base64): %v", verifyErr)
	}

	// PKCS8/PKIX PEM key formats must also work.
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pkix, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := filepath.Join(dir, "signing.pem")
	pemPub := filepath.Join(dir, "signing.pub")
	if err := os.WriteFile(pemKey, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pemPub, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pkix}), 0o644); err != nil {
		t.Fatal(err)
	}
	pemSig := filepath.Join(dir, "checksums-pem.sig")
	if err := run([]string{"sign-checksums", checksums, pemKey, pemSig}); err != nil {
		t.Fatalf("sign-checksums PEM: %v", err)
	}
	if err := run([]string{"verify-signature", checksums, pemSig, pemPub}); err != nil {
		t.Fatalf("verify-signature PEM: %v", err)
	}

	// Tampered manifest must fail verification.
	if err := os.WriteFile(checksums, []byte("ffff1234  agy-swap_v2.0.0_darwin_arm64\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"verify-signature", checksums, sigPath, pubB64}); err == nil {
		t.Fatal("expected tampered manifest to fail signature verification")
	}
}

func TestVerifyAssetsWithSignedChecksums(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, target := range releaseTargets {
		if err := os.WriteFile(filepath.Join(dir, "agy-swap_v2.0.0_"+target), []byte(target), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	checksums := filepath.Join(dir, "checksums.txt")
	if err := writeChecksums(dir, checksums); err != nil {
		t.Fatal(err)
	}
	keyDir := t.TempDir()
	keyPath := filepath.Join(keyDir, "signing.key")
	if err := os.WriteFile(keyPath, []byte(base64.StdEncoding.EncodeToString(priv)), 0o600); err != nil {
		t.Fatal(err)
	}
	sigPath := filepath.Join(dir, "checksums.txt.sig")
	if err := signChecksums(checksums, keyPath, sigPath); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AGY_SWAP_RELEASE_PUBKEY", base64.StdEncoding.EncodeToString(pub))
	if err := verifyAssets("2.0.0", dir); err != nil {
		t.Fatalf("verifyAssets with valid .sig failed: %v", err)
	}

	if err := os.WriteFile(sigPath, []byte(base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyAssets("2.0.0", dir); err == nil {
		t.Fatal("expected verifyAssets to reject invalid checksums.txt.sig")
	}
	if err := os.Remove(sigPath); err != nil {
		t.Fatal(err)
	}
	if err := verifyAssets("2.0.0", dir); err == nil {
		t.Fatal("expected verifyAssets with AGY_SWAP_RELEASE_PUBKEY set to fail closed when checksums.txt.sig is missing")
	}
}
