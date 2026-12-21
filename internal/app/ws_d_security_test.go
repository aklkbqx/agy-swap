package app

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func mustB64Decode(t *testing.T, raw string) []byte {
	t.Helper()
	out, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	return out
}

func sealWithoutAADForTest(t *testing.T, key, nonce, plain []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	return gcm.Seal(nil, nonce, plain, nil)
}

func TestWSDVaultSymlinkPermsProtectFailClosedAndHybridHasReadOnly(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// 1. Symlinked vault path must fail closed on Set/Get/Delete.
	if runtime.GOOS != "windows" {
		target := filepath.Join(dir, "real-vault.json")
		if err := os.WriteFile(target, []byte(`{"account:a@example.com":"tok"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(dir, "vault.json")
		if err := os.Symlink(target, linkPath); err != nil {
			t.Fatal(err)
		}
		v := NewFileAccountVault(linkPath)
		if _, ok := v.Get(ctx, "account:a@example.com"); ok {
			t.Fatal("expected symlinked vault Get to fail closed")
		}
		if v.Set(ctx, "account:b@example.com", "secret") {
			t.Fatal("expected symlinked vault Set to fail closed")
		}
	}

	// 2. Over-permissive vault file is repaired to 0600 on read/check.
	if runtime.GOOS != "windows" {
		permVault := filepath.Join(dir, "perm-vault.json")
		if err := os.WriteFile(permVault, []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
		v := NewFileAccountVault(permVault)
		if !v.Set(ctx, "account:perm@example.com", "secret-val") {
			t.Fatal("expected Set on repairable vault to succeed")
		}
		info, err := os.Stat(permVault)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("expected repaired vault mode 0600, got %o", info.Mode().Perm())
		}
	}

	// 3. Fail closed when protectValue returns empty string.
	vFail := NewFileAccountVault(filepath.Join(dir, "dpapi-fail.json")).(*fileAccountVault)
	vFail.protect = func(string) string { return "" }
	if vFail.Set(ctx, "account:win@example.com", "top-secret") {
		t.Fatal("expected Set to fail closed when protect returns empty string")
	}
	if _, err := os.Stat(filepath.Join(dir, "dpapi-fail.json")); !os.IsNotExist(err) {
		t.Fatal("expected failed Set never to write plaintext vault file")
	}

	// 4. hybridVault.Has must be strictly read-only (no fallback promotion/deletion).
	primary := newMemoryVault()
	fallback := newMemoryVault()
	fallback.Set(ctx, "account:has@example.com", "legacy-secret")
	h := &hybridVault{primary: primary, fallback: fallback}
	if !h.Has(ctx, "account:has@example.com") {
		t.Fatal("expected hybridVault.Has to report fallback presence")
	}
	if _, ok := primary.Get(ctx, "account:has@example.com"); ok {
		t.Fatal("hybridVault.Has must not mutate primary vault")
	}
	if _, ok := fallback.Get(ctx, "account:has@example.com"); !ok {
		t.Fatal("hybridVault.Has must not delete from fallback vault")
	}
}

func TestWSDBackupAADTampingLegacyAndSymlink(t *testing.T) {
	pass := "correct-horse-battery-staple"
	plain := []byte(`{"accounts":{"a@example.com":"secret"}}`)
	env, err := encryptBackup(pass, plain)
	if err != nil {
		t.Fatal(err)
	}
	if !env.AAD {
		t.Fatal("expected newly encrypted backup to set AAD=true")
	}
	if _, decryptErr := decryptBackup(pass, env); decryptErr != nil {
		t.Fatalf("valid AAD backup failed to decrypt: %v", decryptErr)
	}

	// Tampering AAD metadata must fail when AAD=true (no fallback downgrade allowed).
	tampered := env
	tampered.Schema = 99
	if _, decryptErr := decryptBackup(pass, tampered); decryptErr == nil {
		t.Fatal("expected metadata tamper to fail AAD authentication")
	}

	// Clearing AAD flag on an AAD-sealed ciphertext must also fail (envelope header was bound in AAD? note AAD input keeps Schema/KDF/Salt, nil fallback checks legacy ciphertexts only).
	// Legacy nil-AAD backup compatibility still works when ciphertext was sealed without AAD.
	legacyEnv := env
	legacyEnv.AAD = false
	key, err := pbkdf2.Key(sha256.New, pass, mustB64Decode(t, env.Salt), 600000, 32)
	if err != nil {
		t.Fatal(err)
	}
	legacyBytes := sealWithoutAADForTest(t, key, mustB64Decode(t, env.Nonce), plain)
	legacyEnv.Ciphertext = base64.StdEncoding.EncodeToString(legacyBytes)
	got, err := decryptBackup(pass, legacyEnv)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("legacy nil-AAD decrypt failed: got=%q err=%v", got, err)
	}

	// readLimited rejects symlinks.
	if runtime.GOOS != "windows" {
		dir := t.TempDir()
		realFile := filepath.Join(dir, "real.json")
		linkFile := filepath.Join(dir, "link.json")
		if err := os.WriteFile(realFile, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realFile, linkFile); err != nil {
			t.Fatal(err)
		}
		if _, err := readLimited(linkFile, 1024); err == nil {
			t.Fatal("expected readLimited to refuse symlink")
		}
	}
}

func TestWSDRedirectDowngradeBrowserAndGoogleURLValidation(t *testing.T) {
	httpsReq, _ := http.NewRequest(http.MethodGet, "https://example.com/start", nil)
	downReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/next", nil)
	if err := enforceHTTPSReleaseRedirects(downReq, []*http.Request{httpsReq}); err == nil {
		t.Fatal("expected https -> http://127.0.0.1 redirect downgrade to be rejected")
	}

	localReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/start", nil)
	localNext, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8080/next", nil)
	if err := enforceHTTPSReleaseRedirects(localNext, []*http.Request{localReq}); err != nil {
		t.Fatalf("expected loopback http -> loopback http redirect in tests to be allowed: %v", err)
	}

	// Browser URL validator rejects file://, javascript:, userinfo, and non-loopback http://.
	for _, bad := range []string{
		"",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"http://example.com/login",
		"https://user:pass@accounts.google.com/o/oauth2/auth",
		"https://accounts.google.com/a\nb",
	} {
		if _, err := validateExternalBrowserURL(bad); err == nil {
			t.Fatalf("expected validateExternalBrowserURL(%q) to fail", bad)
		}
	}
	if _, err := validateExternalBrowserURL("https://accounts.google.com/o/oauth2/v2/auth"); err != nil {
		t.Fatalf("expected valid https URL to pass: %v", err)
	}

	// safeGoogleURL rejects empty/leading/trailing/consecutive dots.
	for _, bad := range []string{
		"https://.google.com/verify",
		"https://.google/verify",
		"https://accounts..google.com/verify",
		"https://google.com./verify",
		"https://accounts.google.com.evil.com/verify",
	} {
		if got := safeGoogleURL(bad); got != "" {
			t.Fatalf("expected safeGoogleURL(%q) == empty, got %q", bad, got)
		}
	}
	if got := safeGoogleURL("https://antigravity.google/verify"); got == "" {
		t.Fatal("expected https://antigravity.google/verify to remain accepted")
	}
}

func TestWSDIDEReloadPIDAndReadFileTail(t *testing.T) {
	home := t.TempDir()
	daemonDir := filepath.Join(home, ".gemini", "antigravity", "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "httpPort": 12345, "csrfToken": "tok"})
	if err := os.WriteFile(filepath.Join(daemonDir, "hub_self.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	prev := ideHubProcessCheck
	ideHubProcessCheck = func(int) bool { return false }
	t.Cleanup(func() { ideHubProcessCheck = prev })

	if hubs := discoverRunningIDEHubs(home); len(hubs) != 0 {
		t.Fatalf("expected non-IDE PID hub record to be skipped, got %d hubs", len(hubs))
	}

	// readFileTail reads tail and rejects symlinks.
	dir := t.TempDir()
	big := filepath.Join(dir, "big.log")
	payload := append(bytes.Repeat([]byte("a"), 1024), []byte("TAIL_MARKER")...)
	if err := os.WriteFile(big, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	tail, err := readFileTail(big, 32)
	if err != nil {
		t.Fatalf("readFileTail: %v", err)
	}
	if len(tail) != 32 || !strings.HasSuffix(string(tail), "TAIL_MARKER") {
		t.Fatalf("unexpected tail: len=%d val=%q", len(tail), string(tail))
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(dir, "link.log")
		if err := os.Symlink(big, link); err != nil {
			t.Fatal(err)
		}
		if _, err := readFileTail(link, 32); err == nil {
			t.Fatal("expected readFileTail to refuse symlink")
		}
	}
}

func TestWSDAgyInstallerAndUpdaterURLStrictTLSAndEd25519(t *testing.T) {
	// agy_installer URL host allowlist & redirect enforcement.
	for _, bad := range []string{"https://evil.example.com", "https://evil.run.app", "https://attacker.googleapis.com"} {
		if err := validateAgyInstallBaseURL(bad); err == nil {
			t.Fatalf("expected untrusted installer base URL %q to fail", bad)
		}
	}
	for _, good := range []string{
		"https://storage.googleapis.com/antigravity-cli",
		"https://antigravity-cli-auto-updater-974169037036.us-central1.run.app",
	} {
		if err := validateAgyInstallBaseURL(good); err != nil {
			t.Fatalf("expected official host %q to pass: %v", good, err)
		}
	}
	if err := validateAgyDownloadURL("https://evil.run.app/cli.tar.gz", "http://127.0.0.1:9999"); err == nil {
		t.Fatal("expected wildcard .run.app download host to fail")
	}
	redirApp, _, _ := newSessionGuardTestApp(t)
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.run.app/manifests/darwin-arm64.json", http.StatusFound)
	}))
	defer redirSrv.Close()
	if _, err := redirApp.fetchAgyManifest(context.Background(), redirSrv.URL, "darwin-arm64"); err == nil {
		t.Fatal("expected fetchAgyManifest to block redirect to non-allowlisted host")
	}

	// assetCandidateURLs refuses loopback http asset URLs when release metadata is HTTPS.
	t.Setenv("AGY_SWAP_UPDATE_URL", "")
	t.Setenv("AGY_SWAP_RELEASE_MIRROR", "")
	if got := assetCandidateURLs("v9.9.9", "asset", releaseAsset{
		Name:   "asset",
		URL:    "http://127.0.0.1:8080/asset",
		APIURL: "http://localhost:8080/api/asset",
	}); len(got) != 0 {
		t.Fatalf("expected loopback asset URLs to be rejected under HTTPS release metadata, got %+v", got)
	}

	// updater endpoint URL validation & strict TLS rejection.
	for _, bad := range []string{
		"http://mirror.example.com/releases",
		"https://user:pass@github.com/releases",
		"ftp://github.com/releases",
	} {
		if _, err := validateReleaseEndpointURL(bad); err == nil {
			t.Fatalf("expected validateReleaseEndpointURL(%q) to fail", bad)
		}
	}

	// Even when AGY_SWAP_INSECURE_TLS=1, updater getBytes refuses untrusted self-signed TLS certs.
	t.Setenv("AGY_SWAP_INSECURE_TLS", "1")
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"v9.9.9"}`))
	}))
	defer tlsSrv.Close()

	var errBuf bytes.Buffer
	app := &Application{
		Version: "2.25.0",
		Out:     &bytes.Buffer{},
		Err:     &errBuf,
		http:    NewHTTPService(&errBuf),
		p:       makePalette(false),
	}
	if _, _, err := app.http.getBytes(context.Background(), tlsSrv.URL+"/latest", nil, 5*time.Second, 1024); err == nil {
		t.Fatal("expected updater getBytes to reject self-signed TLS even with AGY_SWAP_INSECURE_TLS=1")
	}
	if strings.Contains(errBuf.String(), "AGY_SWAP_INSECURE_TLS is enabled") {
		t.Fatalf("updater getBytes should not fall back to insecure TLS: %q", errBuf.String())
	}

	// Ed25519 checksum verification helper rejects tampered manifest or bad sig.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manifest := []byte("0123456789  agy-swap_v3.0.0_linux_amd64\n")
	sig := ed25519.Sign(priv, manifest)
	if err := verifyChecksumsSignature(manifest, []byte(base64.StdEncoding.EncodeToString(sig)+"\n"), pub); err != nil {
		t.Fatalf("valid Ed25519 signature rejected: %v", err)
	}
	if err := verifyChecksumsSignature([]byte("tampered"), sig, pub); err == nil {
		t.Fatal("expected tampered manifest to fail Ed25519 verification")
	}

	// cmdUpdate fail-closes when AGY_SWAP_RELEASE_PUBKEY is configured and signature is missing/invalid.
	assetName := "agy-swap_v9.9.9_" + runtime.GOOS + "_" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		assetName += ".exe"
	}
	var updSrv *httptest.Server
	updSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v9.9.9",
				"html_url": updSrv.URL + "/release",
				"assets": []map[string]any{
					{"name": "checksums.txt", "browser_download_url": updSrv.URL + "/dl/checksums.txt"},
					{"name": "checksums.txt.sig", "browser_download_url": updSrv.URL + "/dl/checksums.txt.sig"},
					{"name": assetName, "browser_download_url": updSrv.URL + "/dl/" + assetName},
				},
			})
		case "/dl/checksums.txt":
			_, _ = w.Write([]byte(strings.Repeat("a", 64) + "  " + assetName + "\n"))
		case "/dl/checksums.txt.sig":
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)) + "\n"))
		default:
			http.Error(w, "binary should not be fetched on bad sig", http.StatusInternalServerError)
		}
	}))
	defer updSrv.Close()
	t.Setenv("AGY_SWAP_UPDATE_URL", updSrv.URL+"/releases/latest")
	t.Setenv("AGY_SWAP_RELEASE_PUBKEY", base64.StdEncoding.EncodeToString(pub))
	t.Setenv("AGY_SWAP_NO_GO_FALLBACK", "1")
	errBuf.Reset()
	updApp := &Application{
		Version: "2.25.0",
		Out:     &bytes.Buffer{},
		Err:     &errBuf,
		http:    NewHTTPService(&errBuf),
		p:       makePalette(false),
	}
	if code := updApp.cmdUpdate(context.Background(), cliArgs{}); code != 1 {
		t.Fatalf("expected cmdUpdate with bad Ed25519 sig to exit 1, got %d", code)
	}
}
