package app

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func sessionTestJWT(email, padding string) string {
	claims, _ := json.Marshal(map[string]any{"iss": "https://accounts.google.com", "email": email, "email_verified": true, "padding": padding})
	return "header." + base64.RawURLEncoding.EncodeToString(claims) + ".signature"
}

func sessionTestPayload() string {
	data, _ := json.Marshal(map[string]any{
		"auth_method": "oauth", "id_token": sessionTestJWT("old@example.invalid", strings.Repeat("o", 850)),
		"provider_extension": map[string]any{"count": json.Number("9007199254740993")},
		"token":              map[string]any{"access_token": "access", "refresh_token": "refresh", "scope": "openid", "token_type": "Bearer", "expiry_date": int64(1893456000000), "expiry": "2030-01-01T00:00:00Z", "id_token": sessionTestJWT("user@example.invalid", strings.Repeat("n", 850))},
	})
	return string(data)
}

func TestWindowsSessionNormalizesWrappedCredential(t *testing.T) {
	raw := sessionTestPayload()
	wrapped := "go-keyring-base64:" + base64.StdEncoding.EncodeToString([]byte(raw))
	if len(wrapped) <= 2560 {
		t.Fatal("fixture does not reproduce oversized credential")
	}
	got, err := windowsSessionCredential(wrapped)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 2560 || strings.HasPrefix(got, "go-keyring-base64:") {
		t.Fatal("credential was not converted to compact session JSON")
	}
	decoded := decodeToken(got)
	original := decodeToken(raw)
	inner := tokenObject(decoded)
	if getString(decoded, "id_token") != getString(tokenObject(original), "id_token") {
		t.Fatal("stale root identity overrode refreshed nested identity")
	}
	if _, exists := inner["id_token"]; exists {
		t.Fatal("duplicated ID token remains")
	}
	for _, key := range []string{"access_token", "refresh_token", "scope", "token_type", "expiry_date", "expiry"} {
		want, _ := json.Marshal(tokenObject(original)[key])
		actual, _ := json.Marshal(inner[key])
		if string(actual) != string(want) {
			t.Fatalf("authentication field %s changed", key)
		}
	}
	if getString(decoded, "auth_method") != "oauth" || getMap(decoded["provider_extension"])["count"].(json.Number).String() != "9007199254740993" {
		t.Fatal("provider fields or numeric precision lost")
	}
	if extractEmailHint(got) != "user@example.invalid" {
		t.Fatal("prepared credential changed account identity")
	}
	second, err := windowsSessionCredential(got)
	if err != nil || second != got {
		t.Fatal("session preparation is not idempotent")
	}
}

func TestWindowsSessionByteLimitsAndInvalidInput(t *testing.T) {
	// Literal JSON overhead is 14 bytes; Unicode payloads must be counted in bytes.
	for _, tc := range []struct {
		name, value string
		tooLarge    bool
	}{
		{"boundary", `{"padding":"` + strings.Repeat("x", 2546) + `"}`, false},
		{"over", `{"padding":"` + strings.Repeat("x", 2547) + `"}`, true},
		{"unicode", `{"padding":"` + strings.Repeat("界", 850) + `"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := windowsSessionCredential(tc.value)
			if tc.tooLarge {
				if !errors.Is(err, errWindowsCredentialTooLarge) || got != "" {
					t.Fatal("oversized payload accepted or returned")
				}
				return
			}
			if err != nil || len(got) != 2560 {
				t.Fatalf("exact boundary: %d bytes, %v", len(got), err)
			}
		})
	}
	for _, value := range []string{"", "null", "[]", "not-json", "go-keyring-base64:%%%", `{"token":{}} trailing`, `{"token":{}} {}`} {
		if got, err := windowsSessionCredential(value); err == nil || got != "" {
			t.Fatal("invalid or trailing credential data accepted")
		}
	}
	for _, raw := range []string{`{"id_token":"root","token":{"access_token":"access"}}`, `{"token":{"id_token":"nested","access_token":"access"}}`} {
		got, err := windowsSessionCredential(raw)
		if err != nil {
			t.Fatal(err)
		}
		if getString(decodeToken(got), "id_token") == "" {
			t.Fatal("sole identity token lost")
		}
	}
}

type preparedSessionBackend struct {
	value        string
	sets         int
	fail, mutate bool
	prepareErr   error
	afterSet     func()
}

func (b *preparedSessionBackend) Get(context.Context) string  { return b.value }
func (b *preparedSessionBackend) Delete(context.Context) bool { b.value = ""; return true }
func (b *preparedSessionBackend) PrepareSession(value string) (string, error) {
	if b.prepareErr != nil {
		return "", b.prepareErr
	}
	return windowsSessionCredential(value)
}
func (b *preparedSessionBackend) Set(_ context.Context, value string) bool {
	b.sets++
	if b.fail && !b.mutate {
		return false
	}
	b.value = value
	if b.afterSet != nil {
		b.afterSet()
	}
	return !b.fail
}

func TestPreparedSessionApplyKeepsOriginalOAuthMirrors(t *testing.T) {
	paths := testPaths(t)
	backend := &preparedSessionBackend{}
	c := NewCredentials(paths)
	c.backend = backend
	raw := sessionTestPayload()
	if !c.Apply(context.Background(), raw, "user@example.invalid") {
		t.Fatal("prepared session apply failed")
	}
	if strings.Contains(backend.value, `"id_token"`) == false || len(backend.value) > 2560 {
		t.Fatal("store did not receive compact session")
	}
	if _, exists := tokenObject(decodeToken(backend.value))["id_token"]; exists {
		t.Fatal("store still received duplicated ID")
	}
	data, err := os.ReadFile(paths.OAuthToken)
	if err != nil {
		t.Fatal(err)
	}
	if getString(tokenObject(decodeToken(string(data))), "id_token") != getString(tokenObject(decodeToken(raw)), "id_token") {
		t.Fatal("OAuth mirror lost original nested ID")
	}
	data, err = os.ReadFile(paths.OAuthCredentials)
	if err != nil {
		t.Fatal(err)
	}
	if getString(decodeToken(string(data)), "id_token") != getString(tokenObject(decodeToken(raw)), "id_token") {
		t.Fatal("OAuth credentials lost refreshed identity")
	}
	if !c.Apply(context.Background(), raw, "user@example.invalid") || backend.sets != 1 {
		t.Fatal("repeat apply did not compare prepared session representation")
	}
}

func TestPreparedSessionRejectsBeforeWrites(t *testing.T) {
	for _, name := range []string{"preparation", "identity", "oversized"} {
		t.Run(name, func(t *testing.T) {
			paths := testPaths(t)
			backend := &preparedSessionBackend{value: "previous raw bytes"}
			c := NewCredentials(paths)
			c.backend = backend
			raw, email := sessionTestPayload(), "user@example.invalid"
			switch name {
			case "preparation":
				backend.prepareErr = errors.New("preflight failed")
			case "identity":
				email = "other@example.invalid"
			case "oversized":
				raw = `{"token":{"access_token":"` + strings.Repeat("x", 3000) + `"}}`
			}
			if c.Apply(context.Background(), raw, email) || backend.sets != 0 || backend.value != "previous raw bytes" {
				t.Fatal("rejected credential mutated active session")
			}
			for _, path := range []string{paths.OAuthToken, paths.OAuthCredentials, paths.GoogleAccounts} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("preflight rejection wrote OAuth files")
				}
			}
		})
	}
}

func TestPreparedSessionFailedStoreCannotSucceedFromFiles(t *testing.T) {
	paths := testPaths(t)
	backend := &preparedSessionBackend{fail: true}
	c := NewCredentials(paths)
	c.backend = backend
	if c.Apply(context.Background(), sessionTestPayload(), "user@example.invalid") {
		t.Fatal("failed authoritative store was reported as a successful switch")
	}
	if _, err := os.Stat(paths.OAuthToken); !os.IsNotExist(err) {
		t.Fatal("failed store left a file-only session")
	}
}

func TestPreparedSessionRecoversWriteThenFalse(t *testing.T) {
	paths := testPaths(t)
	backend := &preparedSessionBackend{fail: true, mutate: true}
	c := NewCredentials(paths)
	c.backend = backend
	if !c.Apply(context.Background(), sessionTestPayload(), "user@example.invalid") {
		t.Fatal("successful write with false result was not detected")
	}
	if _, exists := tokenObject(decodeToken(backend.value))["id_token"]; exists {
		t.Fatal("write-then-false compared unprepared representation")
	}
}

func TestPreparedSessionRestoresExactPreviousBytes(t *testing.T) {
	paths := testPaths(t)
	previous := "go-keyring-base64:" + base64.StdEncoding.EncodeToString([]byte(`{ "previous": "unchanged" }`))
	backend := &preparedSessionBackend{value: previous}
	c := NewCredentials(paths)
	c.backend = backend
	if err := os.MkdirAll(filepath.Dir(paths.OAuthCredentials), 0o700); err != nil {
		t.Fatal(err)
	}
	backend.afterSet = func() {
		if backend.sets == 1 {
			if err := os.Mkdir(paths.OAuthCredentials, 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	if c.Apply(context.Background(), sessionTestPayload(), "user@example.invalid") {
		t.Fatal("OAuth snapshot failure accepted")
	}
	if backend.value != previous || backend.sets != 2 {
		t.Fatal("rollback did not restore exact previous credential bytes")
	}
	if _, err := os.Stat(paths.OAuthToken); !os.IsNotExist(err) {
		t.Fatal("failed OAuth snapshot left token mirror")
	}
}

func TestPreparedSessionRollsBackAfterFirstOAuthWrite(t *testing.T) {
	paths := testPaths(t)
	// Initially both paths are absent, so snapshot succeeds. The first write
	// creates OAuthToken as a file, making the second path's parent invalid.
	// This forces failure after a real OAuth write, without test-only hooks.
	paths.OAuthCredentials = filepath.Join(paths.OAuthToken, "credentials.json")
	previous := "go-keyring-base64:" + base64.StdEncoding.EncodeToString([]byte(`{ "previous": "exact bytes" }`))
	backend := &preparedSessionBackend{value: previous}
	c := NewCredentials(paths)
	c.backend = backend
	if err := os.MkdirAll(filepath.Dir(paths.GoogleAccounts), 0o700); err != nil {
		t.Fatal(err)
	}
	oldAccounts := []byte("{\"active\":\"previous@example.invalid\",\"old\":[]}\n")
	if err := os.WriteFile(paths.GoogleAccounts, oldAccounts, 0o600); err != nil {
		t.Fatal(err)
	}
	if c.Apply(context.Background(), sessionTestPayload(), "user@example.invalid") {
		t.Fatal("later OAuth write failure accepted")
	}
	if backend.sets != 2 || backend.value != previous {
		t.Fatal("later-write failure did not restore exact secure credential")
	}
	if _, err := os.Stat(paths.OAuthToken); !os.IsNotExist(err) {
		t.Fatal("first OAuth write was not rolled back")
	}
	if _, err := os.Stat(paths.OAuthCredentials); !os.IsNotExist(err) {
		t.Fatal("failed OAuth credentials path remains")
	}
	accounts, err := os.ReadFile(paths.GoogleAccounts)
	if err != nil || string(accounts) != string(oldAccounts) {
		t.Fatal("previous account mirror changed after rollback")
	}
}

func encodeUTF16LE(s string, withBOM bool) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, 0, len(u)*2+2)
	if withBOM {
		out = append(out, 0xFF, 0xFE)
	}
	for _, r := range u {
		var b [2]byte
		binary.LittleEndian.PutUint16(b[:], r)
		out = append(out, b[0], b[1])
	}
	return out
}

func TestDecodeWindowsCredentialBlob(t *testing.T) {
	payload := `{"token":{"access_token":"ya29.win","refresh_token":"1//win"}}`
	wrapped := "go-keyring-base64:" + base64.StdEncoding.EncodeToString([]byte(payload))

	cases := []struct {
		name string
		blob []byte
		want string
	}{
		{name: "plain utf8", blob: []byte(payload), want: payload},
		{name: "utf8 bom and trailing nul", blob: append(append([]byte{0xEF, 0xBB, 0xBF}, []byte(payload)...), 0, 0), want: payload},
		{name: "utf16le without bom", blob: encodeUTF16LE(payload, false), want: payload},
		{name: "utf16le with bom", blob: encodeUTF16LE(payload, true), want: payload},
		{name: "utf16le wrapped keyring", blob: encodeUTF16LE(wrapped, false), want: wrapped},
		{name: "empty", blob: nil, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeWindowsCredentialBlob(tc.blob)
			if got != tc.want {
				t.Fatalf("decodeWindowsCredentialBlob(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

func TestCurrentDetectsFlatOAuthCredentialsAndBOMTokenFiles(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.OAuthCredentials), 0o700); err != nil {
		t.Fatal(err)
	}
	flatCreds := `{"access_token":"ya29.flat","refresh_token":"1//flat-refresh","token_type":"Bearer","scope":"openid email"}`
	if err := os.WriteFile(paths.OAuthCredentials, append([]byte{0xEF, 0xBB, 0xBF}, []byte(flatCreds)...), 0o600); err != nil {
		t.Fatal(err)
	}

	c := NewCredentials(paths)
	c.backend = &preparedSessionBackend{}
	got := c.Current(context.Background())
	if !hasOAuthSession(got) {
		t.Fatalf("Current() did not detect flat oauth_creds.json session: got %q", got)
	}
	decoded := decodeToken(got)
	inner := tokenObject(decoded)
	if inner == nil || getString(inner, "access_token") != "ya29.flat" || getString(inner, "refresh_token") != "1//flat-refresh" {
		t.Fatalf("normalized oauth_creds.json missing nested token fields: %#v", decoded)
	}

	// OAuthToken with UTF-8 BOM or go-keyring-base64 wrapper must be read and take precedence.
	if err := os.MkdirAll(filepath.Dir(paths.OAuthToken), 0o700); err != nil {
		t.Fatal(err)
	}
	wrappedJSON := `{"token":{"access_token":"ya29.bom","refresh_token":"1//bom-refresh"}}`
	wrappedFile := "go-keyring-base64:" + base64.StdEncoding.EncodeToString([]byte(wrappedJSON))
	if err := os.WriteFile(paths.OAuthToken, append([]byte{0xEF, 0xBB, 0xBF}, []byte(wrappedFile)...), 0o600); err != nil {
		t.Fatal(err)
	}
	got2 := c.Current(context.Background())
	if tokenAccessToken(got2) != "ya29.bom" || tokenRefreshToken(got2) != "1//bom-refresh" {
		t.Fatalf("Current() did not decode BOM go-keyring-base64 OAuthToken file: got %q", got2)
	}

	// Clearing removes both and Current() returns empty.
	if !c.Clear(context.Background()) {
		t.Fatal("Clear() returned false")
	}
	if after := c.Current(context.Background()); after != "" {
		t.Fatalf("Current() after Clear() = %q, want empty", after)
	}
}

func TestSurfaceSessionDetectsUnsavedFlatOAuthCredentials(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.OAuthCredentials), 0o700); err != nil {
		t.Fatal(err)
	}
	flatCreds := `{"access_token":"ya29.win-existing","refresh_token":"1//win-existing"}`
	if err := os.WriteFile(paths.OAuthCredentials, []byte(flatCreds), 0o600); err != nil {
		t.Fatal(err)
	}
	creds := NewCredentials(paths)
	creds.backend = &preparedSessionBackend{}
	app := &Application{paths: paths, credentials: creds}
	if !app.hasAnySurfaceSession() {
		t.Fatal("hasAnySurfaceSession() returned false when oauth_creds.json holds a valid session")
	}
	accounts := NewAccounts()
	unsaved := app.unsavedSurfaceSession(context.Background(), accounts)
	if !hasOAuthSession(unsaved) || tokenRefreshToken(unsaved) != "1//win-existing" {
		t.Fatalf("unsavedSurfaceSession() = %q, want normalized oauth_creds.json session", unsaved)
	}
}

func TestWindowsCredentialTargetFilterAndPriority(t *testing.T) {
	cases := []struct {
		target string
		user   string
		wantOK bool
		minPri int
	}{
		{"gemini:antigravity", "antigravity", true, 3},
		{"gemini/antigravity", "antigravity", true, 3},
		{"antigravity-cli:default", "antigravity", true, 2},
		{"LegacyGeneric:target=google-antigravity", "", true, 2},
		{"custom-service", "antigravity", true, 2},
		{"jetski:standalone", "user", true, 2},
		{"gemini-cli-oauth:main-account", "main-account", true, 1},
		{"gemini:custom-user", "custom-user", true, 1},
		// Must strictly exclude agy-swap's own vault credentials and unrelated OS credentials.
		{"agy-swap:account:user@example.com", "agy-swap", false, 0},
		{"agy-swap-vault:antigravity", "antigravity", false, 0},
		{"git:https://github.com", "antigravity-user@example.com", false, 0},
		{"other-app:oauth", "antigravity-fan@example.com", false, 0},
		{"git:https://github.com", "alice", false, 0},
		{"", "", false, 0},
	}
	for _, tc := range cases {
		gotOK := isAntigravityWindowsCredentialTarget(tc.target, tc.user)
		if gotOK != tc.wantOK {
			t.Errorf("isAntigravityWindowsCredentialTarget(%q, %q) = %v, want %v", tc.target, tc.user, gotOK, tc.wantOK)
		}
		gotPri := windowsCredentialTargetPriority(tc.target, tc.user)
		if gotPri != tc.minPri {
			t.Errorf("windowsCredentialTargetPriority(%q, %q) = %d, want %d", tc.target, tc.user, gotPri, tc.minPri)
		}
	}
}

func TestWindowsSecureSessionNormalizationAndSurfaceDetection(t *testing.T) {
	paths := testPaths(t)
	ctx := context.Background()

	// 1. Flat OAuth JSON in Windows Credential Manager (no files on disk) must be normalized and detected.
	flatWinCred := `{"access_token":"ya29.wincred-flat","refresh_token":"1//wincred-flat","token_type":"Bearer"}`
	backend := &preparedSessionBackend{value: flatWinCred}
	creds := NewCredentials(paths)
	creds.backend = backend
	app := &Application{paths: paths, credentials: creds}

	cur := creds.Current(ctx)
	if !hasOAuthSession(cur) {
		t.Fatalf("Current() failed to detect flat Windows Credential Manager token: %q", cur)
	}
	if inner := tokenObject(decodeToken(cur)); inner == nil || getString(inner, "access_token") != "ya29.wincred-flat" || getString(inner, "refresh_token") != "1//wincred-flat" {
		t.Fatalf("Current() did not normalize flat WinCred blob into canonical nested token: %#v", decodeToken(cur))
	}
	if !app.hasAnySurfaceSession() {
		t.Fatal("hasAnySurfaceSession() returned false when session lives only in Windows Credential Manager")
	}
	accounts := NewAccounts()
	if unsaved := app.unsavedSurfaceSession(ctx, accounts); !hasOAuthSession(unsaved) || tokenRefreshToken(unsaved) != "1//wincred-flat" {
		t.Fatalf("unsavedSurfaceSession() = %q, want normalized WinCred session", unsaved)
	}

	// 2. Even when a different saved account exists on disk in antigravity-oauth-token,
	//    unsavedSurfaceSession must still detect an unsaved Windows Credential Manager login.
	savedTok := tokenBlob(t, "saved@example.invalid", true, "1//saved-refresh", time.Now().Add(time.Hour))
	if err := os.MkdirAll(filepath.Dir(paths.OAuthToken), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.OAuthToken, []byte(savedTok), 0o600); err != nil {
		t.Fatal(err)
	}
	savedAcc := Account{"email": "saved@example.invalid", "token_hash": hashToken(savedTok), "refresh_hash": hashToken("1//saved-refresh")}
	accounts.Set("saved@example.invalid", savedAcc)
	if unsaved := app.unsavedSurfaceSession(ctx, accounts); !hasOAuthSession(unsaved) || tokenRefreshToken(unsaved) != "1//wincred-flat" {
		t.Fatalf("unsavedSurfaceSession() missed unsaved WinCred session while disk held saved account: %q", unsaved)
	}

	// 3. Non-OAuth junk in Windows Credential Manager must not block fallback to oauth_creds.json.
	if err := os.Remove(paths.OAuthToken); err != nil {
		t.Fatal(err)
	}
	backend.value = "{}"
	if err := os.MkdirAll(filepath.Dir(paths.OAuthCredentials), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.OAuthCredentials, []byte(`{"access_token":"ya29.fallback","refresh_token":"1//fallback"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := creds.Current(ctx); tokenRefreshToken(got) != "1//fallback" {
		t.Fatalf("Current() with junk WinCred blob = %q, want oauth_creds.json fallback", got)
	}

	// 4. Root-level ~/.gemini/antigravity-oauth-token fallback file must be detected AND cleared cleanly by Clear().
	if err := os.Remove(paths.OAuthCredentials); err != nil {
		t.Fatal(err)
	}
	rootTokenPath := filepath.Join(paths.Home, ".gemini", "antigravity-oauth-token")
	if err := os.WriteFile(rootTokenPath, []byte(`{"access_token":"ya29.root-file","refresh_token":"1//root-file"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := creds.Current(ctx); tokenRefreshToken(got) != "1//root-file" {
		t.Fatalf("Current() failed to detect root ~/.gemini/antigravity-oauth-token: %q", got)
	}
	if !creds.Clear(ctx) {
		t.Fatal("Clear() returned false when clearing root ~/.gemini/antigravity-oauth-token")
	}
	if after := creds.Current(ctx); after != "" {
		t.Fatalf("Current() after Clear() on root token file = %q, want empty", after)
	}

	// 5. Inner UTF-8 BOM inside go-keyring-base64 must be re-encoded without BOM so decodeToken succeeds,
	//    and trailing garbage after JSON must be rejected.
	innerBOM := "go-keyring-base64:" + base64.StdEncoding.EncodeToString(append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{"token":{"access_token":"ya29.innerbom","refresh_token":"1//innerbom"}}`)...))
	normBOM := normalizeSessionToken(innerBOM)
	if decodeToken(normBOM) == nil || tokenRefreshToken(normBOM) != "1//innerbom" {
		t.Fatalf("normalizeSessionToken did not strip inner BOM cleanly: got %q decoded=%v", normBOM, decodeToken(normBOM))
	}
	if bad := normalizeSessionToken(`{"token":{"access_token":"ya29.ok"}} trailing-garbage`); bad != "" {
		t.Fatalf("normalizeSessionToken accepted trailing garbage: %q", bad)
	}
}
