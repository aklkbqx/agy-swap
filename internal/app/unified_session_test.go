package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestUnifiedSessionPrecedenceSwitchAndClear(t *testing.T) {
	p := testPaths(t)
	c := NewCredentials(p)
	path := p.OAuthToken + "-unified"
	marker := path + "-session"
	old := tokenBlob(t, "old@example.com", true, "legacy", time.Time{})
	if !c.writeOAuthFiles(old, "old@example.com") {
		t.Fatal("seed legacy")
	}
	fresh := decodeToken(tokenBlob(t, "new@example.com", true, "new", time.Time{}))
	fresh["unified"] = true
	fresh["id_token_email"] = "new@example.com"
	if err := atomicWriteJSON(path, fresh); err != nil {
		t.Fatal(err)
	}
	if tokenRefreshToken(c.readOAuthToken()) != "legacy" {
		t.Fatal("inactive unified file selected")
	}
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if tokenRefreshToken(c.readOAuthToken()) != "new" {
		t.Error("legacy token won over active unified session")
	}
	snap, err := snapshotFiles(c.loginBackupPaths()...)
	if err != nil {
		t.Fatal(err)
	}
	if !c.writeOAuthFiles(old, "old@example.com") {
		t.Fatal("switch")
	}
	got := decodeToken(readOAuthTokenFromFile(path))
	if got["id_token_email"] != "old@example.com" || got["unified"] != true || tokenRefreshToken(readOAuthTokenFromFile(path)) != "legacy" {
		t.Error("wrong unified identity after switch")
	}
	if !c.deleteOAuthFiles() {
		t.Fatal("clear")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("credential survived logout")
	}
	if !restoreFiles(snap) || tokenRefreshToken(c.readOAuthToken()) != "new" {
		t.Error("rollback failed")
	}
}

func TestUnifiedFirstLoginRollback(t *testing.T) {
	c := NewCredentials(testPaths(t))
	path := c.paths.OAuthToken + "-unified"
	targets := append([]string{path}, c.unifiedMarkerPaths()...)
	snap, err := snapshotFiles(c.loginBackupPaths()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range targets {
		if err := atomicWrite(name, []byte("new"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !restoreFiles(snap) {
		t.Fatal("restore")
	}
	for _, name := range targets {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Errorf("cancelled login left unified state: %s", name)
		}
	}
}

func TestUnifiedRefreshClientMismatch(t *testing.T) {
	f := newCLIFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("client_id") != gcpOAuthClientID {
			http.Error(w, `{"error":"unauthorized_client"}`, http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"fresh","id_token":"renewed","expires_in":3600}`))
	}))
	defer srv.Close()
	f.a.http.oauthURL = srv.URL
	access, token, err := f.a.http.accessTokenData(t.Context(), `{"unified":true,"token":{"access_token":"expired","refresh_token":"old","expiry":"2020-01-01T00:00:00Z"}}`)
	if err != nil || access != "fresh" || getString(tokenObject(decodeToken(token)), "id_token") != "renewed" {
		t.Fatalf("refresh failed: %v", err)
	}
}

func TestUnifiedQuotaWithoutProject(t *testing.T) {
	f := newCLIFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loadCodeAssist":
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-pro-tier"}}`))
		case "/retrieveUserQuotaSummary":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if _, ok := body["project"]; ok {
				t.Error("unexpected project in unified request")
			}
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"All Models","buckets":[{"bucketId":"gemini-4-carbon-high","remainingFraction":0.7}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	f.a.http.cloudAPI = srv.URL + "/"
	q := NewQuotaService(f.a.http, f.a.store)
	q.vault = f.a.vault
	email := "plan@example.com"
	ref := accountSecretRef(email)
	token := normalizeSessionToken(`{"unified":true,"token":{"access_token":"access","refresh_token":"refresh","expiry":"2099-01-01T00:00:00Z"}}`)
	f.a.vault.Set(t.Context(), ref, token)
	acc := Account{"email": email, "secret_ref": ref, "token_hash": hashToken(token)}
	snap, err := q.fetchCloudWithOptions(t.Context(), acc, email, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if tier := getMap(snap["tier"]); tier["id"] != "g1-pro-tier" || tier["paid"] != true {
		t.Error("lost paid tier")
	}
	acc["quota_snapshot"] = snap
	if pct, _, reset, ok := snapshotMinimum(acc); !ok || pct != 70 || !reset.IsZero() {
		t.Errorf("unexpected minimum %v reset %v known %v", pct, reset, ok)
	}
	views := poolViews(acc, time.Now())
	if len(views) != 1 || views[0].limiting.fraction != 0.7 {
		t.Fatal("plan quota missing")
	}
}

func TestUnifiedLoginOffersExistingSession(t *testing.T) {
	f := newCLIFixture(t)
	path := f.paths.OAuthToken + "-unified"
	email := "new@example.com"
	f.userInfo = email
	if err := atomicWrite(path+"-session", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(path, []byte(`{"unified":true,"id_token_email":"new@example.com","token":{"access_token":"access","refresh_token":"refresh","expiry":"2099-01-01T00:00:00Z"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	f.a.In = strings.NewReader("y\n")
	f.a.lineReader = nil
	if code := f.a.addLoginFlow(t.Context()); code != 0 {
		t.Fatalf("add exited %d", code)
	}
	accounts, err := f.a.store.Load(false)
	if err != nil || accounts.ByEmail[email] == nil {
		t.Fatal("session not saved")
	}
}

func TestUnifiedEmailOnlyRejectsConflicts(t *testing.T) {
	token := normalizeSessionToken(`{"unified":true,"id_token_email":"One@Example.com","token":{"access_token":"access","refresh_token":"refresh"}}`)
	if !tokenMatchesEmail(token, "one@example.com") || tokenMatchesEmail(token, "two@example.com") {
		t.Fatal("unified account mismatch was not rejected")
	}
	if extractEmailHint(token) != "" {
		t.Fatal("unsigned metadata must not establish identity")
	}
}

// agy 1.5.32 writes the unified session marker to ~/.gemini instead of beside the token file.
func TestUnifiedSessionMarkerOfNewerAgy(t *testing.T) {
	c := NewCredentials(testPaths(t))
	path := c.paths.OAuthToken + "-unified"
	marker := c.unifiedMarkerPaths()[1]
	fresh := decodeToken(tokenBlob(t, "new@example.com", true, "new", time.Time{}))
	if err := atomicWriteJSON(path, fresh); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := snapshotFiles(c.loginBackupPaths()...)
	if err != nil {
		t.Fatal(err)
	}
	if !c.writeOAuthFiles(tokenBlob(t, "old@example.com", true, "legacy", time.Time{}), "old@example.com") {
		t.Fatal("switch")
	}
	if got := decodeToken(readOAuthTokenFromFile(path)); got["id_token_email"] != "old@example.com" {
		t.Error("switch left the previous account in the unified file")
	}
	if !c.deleteOAuthFiles() {
		t.Fatal("clear")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s survived logout", path)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("marker %s must persist across logout for subsequent use: %v", marker, err)
	}
	if !c.writeOAuthFiles(tokenBlob(t, "again@example.com", true, "again", time.Time{}), "again@example.com") {
		t.Fatal("use after logout")
	}
	if got := decodeToken(readOAuthTokenFromFile(path)); got["id_token_email"] != "again@example.com" {
		t.Errorf("use after logout did not write unified file with 1.5.32 marker: %v", got)
	}
	if !restoreFiles(snap) || tokenRefreshToken(c.readOAuthToken()) != "new" {
		t.Fatal("rollback did not restore original new token")
	}
}
