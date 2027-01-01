package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyPublished(t *testing.T) {
	payloads := map[string][]byte{}
	for _, target := range releaseTargets {
		payloads["agy-swap_v2.0.0_"+target] = []byte("binary-" + target)
	}
	manifest := func(targets []string) string {
		var out strings.Builder
		for _, target := range targets {
			name := "agy-swap_v2.0.0_" + target
			sum := sha256.Sum256(payloads[name])
			fmt.Fprintf(&out, "%x  %s\n", sum, name)
		}
		return out.String()
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	validManifest := manifest(releaseTargets)
	validSig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(validManifest))) + "\n"
	badSig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte("tampered"))) + "\n"

	for name, tc := range map[string]struct {
		checksums string
		missing   string
		corrupt   string
		pubkey    string
		sig       string
		want      string
	}{
		"complete release":       {checksums: validManifest},
		"complete signed":        {checksums: validManifest, pubkey: pubB64, sig: validSig},
		"release does not exist": {missing: "checksums.txt", want: "checksums.txt"},
		"checksum not listed":    {checksums: manifest(releaseTargets[1:]), want: releaseTargets[0]},
		"file not uploaded":      {checksums: validManifest, missing: "windows_arm64.exe", want: "windows_arm64.exe"},
		"checksum mismatch":      {checksums: validManifest, corrupt: "windows_arm64.exe", want: "checksum mismatch"},
		"missing signature":      {checksums: validManifest, pubkey: pubB64, missing: "checksums.txt.sig", want: "checksums.txt.sig"},
		"invalid signature":      {checksums: validManifest, pubkey: pubB64, sig: badSig, want: "signature verification failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("AGY_SWAP_RELEASE_PUBKEY", tc.pubkey)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, "/v2.0.0/") || (tc.missing != "" && strings.HasSuffix(r.URL.Path, tc.missing)) {
					http.NotFound(w, r)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
					_, _ = w.Write([]byte(tc.checksums))
					return
				}
				if strings.HasSuffix(r.URL.Path, "/checksums.txt.sig") {
					_, _ = w.Write([]byte(tc.sig))
					return
				}
				if r.Method != http.MethodGet {
					t.Errorf("%s used %s; expected GET to verify SHA-256", r.URL.Path, r.Method)
					return
				}
				asset := strings.TrimPrefix(r.URL.Path, "/v2.0.0/")
				if tc.corrupt != "" && strings.HasSuffix(asset, tc.corrupt) {
					_, _ = w.Write([]byte("corrupted-bytes"))
					return
				}
				_, _ = w.Write(payloads[asset])
			}))
			defer server.Close()
			err := verifyPublished("v2.0.0", server.URL, server.Client())
			if tc.want == "" {
				if err != nil {
					t.Fatalf("complete release rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want mention of %s", err, tc.want)
			}
		})
	}
}

// The site makes its version the default download, so it must not be pushed
// before that version's files can be downloaded.
func TestSiteImagePushNeedsPublishedRelease(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "calls.log")
	for _, tool := range []string{"go", "git", "docker", "bun", "curl"} {
		stub := "#!/bin/sh\nprintf '%s %s\\n' " + tool + " \"$*\" >> \"$STUB_LOG\"\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, tool), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", "./scripts/site-image.sh", "release", "2.0.0", "--push")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_LOG="+log)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("push went ahead without a published release:\n%s", out)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(calls)); got != "go run ./cmd/releasetool verify-published 2.0.0" {
		t.Fatalf("calls before the release check failed:\n%s", got)
	}
}
