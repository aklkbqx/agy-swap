package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testPaths(t *testing.T) Paths {
	t.Helper()
	home := t.TempDir()
	config := filepath.Join(home, ".gemini", "agy-swap")
	return Paths{Home: home, ConfigDir: config, Accounts: filepath.Join(config, "accounts.json"), AccountsBackup: filepath.Join(config, "accounts.json.bak"), AccountsLock: filepath.Join(config, ".accounts.lock"), SessionLock: filepath.Join(config, ".session.lock"), LogCache: filepath.Join(config, "log-cache-v1.json"), Settings: filepath.Join(config, "config.json"), History: filepath.Join(config, "history-v1.jsonl"), RuntimeState: filepath.Join(config, "runtime-state.json"), JournalDir: filepath.Join(config, "journals"), OAuthToken: filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token"), IDEOAuthToken: filepath.Join(home, ".gemini", "antigravity", "antigravity-oauth-token"), OAuthCredentials: filepath.Join(home, ".gemini", "oauth_creds.json"), GoogleAccounts: filepath.Join(home, ".gemini", "google_accounts.json"), JetskiToken: filepath.Join(home, ".gemini", "jetski-standalone-oauth-token")}
}

func tokenBlob(t *testing.T, email string, verified bool, refresh string, expiry time.Time) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	claims := map[string]any{"iss": "https://accounts.google.com", "email_verified": verified}
	if email != "" {
		claims["email"] = email
	}
	claimData, _ := json.Marshal(claims)
	claim := base64.RawURLEncoding.EncodeToString(claimData)
	inner := map[string]any{"access_token": "access", "refresh_token": refresh, "id_token": header + "." + claim + ".signature"}
	if !expiry.IsZero() {
		inner["expiry"] = isoTime(expiry)
	}
	payload, _ := json.Marshal(map[string]any{"token": inner})
	return "go-keyring-base64:" + base64.StdEncoding.EncodeToString(payload)
}

func TestDecodeTokenAcceptsWrappedAndRawJSON(t *testing.T) {
	wrapped := tokenBlob(t, "user@example.com", true, "refresh", time.Time{})
	if getString(tokenObject(decodeToken(wrapped)), "access_token") != "access" {
		t.Fatal("wrapped token was not decoded")
	}
	raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(wrapped, "go-keyring-base64:"))
	if getString(tokenObject(decodeToken(string(raw))), "access_token") != "access" {
		t.Fatal("raw Windows token was not decoded")
	}
	if decodeToken("go-keyring-base64:not base64") != nil {
		t.Fatal("invalid token accepted")
	}
}

func TestVerifiedGoogleClaimIsStrict(t *testing.T) {
	if got := extractEmailHint(tokenBlob(t, "User@Example.com", true, "r", time.Time{})); got != "user@example.com" {
		t.Fatalf("unexpected claim: %q", got)
	}
	if got := extractEmailHint(tokenBlob(t, "user@example.com", false, "r", time.Time{})); got != "" {
		t.Fatal("unverified email accepted")
	}
}

func TestReadLinePreservesBufferedInput(t *testing.T) {
	var out bytes.Buffer
	a := &Application{In: strings.NewReader("first\nsecond\n"), Out: &out}
	if got, err := a.readLine(context.Background(), ""); err != nil || got != "first" {
		t.Fatalf("first line = %q, %v", got, err)
	}
	if got, err := a.readLine(context.Background(), ""); err != nil || got != "second" {
		t.Fatalf("second line = %q, %v", got, err)
	}
}

func TestReadLineReturnsWhenContextIsCancelled(t *testing.T) {
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	var out bytes.Buffer
	a := &Application{In: reader, Out: &out}
	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		line string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		line, err := a.readLine(ctx, "Save? ")
		done <- result{line, err}
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case got := <-done:
		if !errors.Is(got.err, context.Canceled) || got.line != "" {
			t.Fatalf("readLine = %q, %v; want empty line and context.Canceled", got.line, got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("readLine ignored context cancellation")
	}
}

func TestReadLineHandlesCarriageReturnAndCRLF(t *testing.T) {
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	var out bytes.Buffer
	a := &Application{In: reader, Out: &out}
	done := make(chan string, 1)
	go func() {
		got, _ := a.readLine(context.Background(), "Save? ")
		done <- got
	}()
	if _, err := writer.Write([]byte("y\r")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got != "y" {
			t.Fatalf("carriage-return line = %q, want %q", got, "y")
		}
	case <-time.After(300 * time.Millisecond):
		_ = writer.Close()
		t.Fatal("readLine stalled waiting for \\n after \\r")
	}

	crlfApp := &Application{In: strings.NewReader("n\r\nsecond\r\n"), Out: &out}
	if got, _ := crlfApp.readLine(context.Background(), ""); got != "n" {
		t.Fatalf("first CRLF line = %q, want %q", got, "n")
	}
	if got, _ := crlfApp.readLine(context.Background(), ""); got != "second" {
		t.Fatalf("second CRLF line = %q, want %q", got, "second")
	}
}

func TestTokenIdentityMatchesTargetAccount(t *testing.T) {
	matching := tokenBlob(t, "User@Example.com", true, "r", time.Time{})
	if !tokenMatchesEmail(matching, "user@example.com") {
		t.Fatal("matching verified email was rejected")
	}
	if tokenMatchesEmail(matching, "other@example.com") {
		t.Fatal("mismatched verified email was accepted")
	}
	unverified := tokenBlob(t, "other@example.com", false, "r", time.Time{})
	if !tokenMatchesEmail(unverified, "user@example.com") {
		t.Fatal("token without a verified email claim was rejected")
	}
}

func TestNormalizedReleaseTag(t *testing.T) {
	for input, want := range map[string]string{"3.1.2": "v3.1.2", "v2.2.0": "v2.2.0", " 2.2.0 ": "v2.2.0", "": ""} { //nolint:gocritic // the padded key tests trimming
		if got := normalizedReleaseTag(input); got != want {
			t.Fatalf("%q normalized to %q, want %q", input, got, want)
		}
	}
}

func TestParseYesNoRequiresAnExplicitAnswerWhenDefaultIsNo(t *testing.T) {
	for _, input := range []string{"", "n", "no"} {
		if answer, valid := parseYesNo(input, false); !valid || answer {
			t.Fatalf("%q parsed as answer=%v valid=%v", input, answer, valid)
		}
	}
	for _, input := range []string{"y", "yes", " Y "} {
		if answer, valid := parseYesNo(input, false); !valid || !answer {
			t.Fatalf("%q parsed as answer=%v valid=%v", input, answer, valid)
		}
	}
	if answer, valid := parseYesNo("maybe", false); valid || answer {
		t.Fatalf("invalid confirmation accepted: answer=%v valid=%v", answer, valid)
	}
}

func TestOAuthClientIDAudienceForms(t *testing.T) {
	known := "884354919052-36trc1jjb3tguiac32ov6cod268c5blh.apps.googleusercontent.com"
	for _, audience := range []any{known, []any{"unknown", known}} {
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
		claims, _ := json.Marshal(map[string]any{"aud": audience})
		jwt := header + "." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"
		if got := oauthClientID(map[string]any{"token": map[string]any{"id_token": jwt}}); got != known {
			t.Fatalf("audience %v selected %s", audience, got)
		}
	}
	if got := oauthClientID(nil); got != defaultOAuthClientID {
		t.Fatal("default client id not selected")
	}
}

func TestDurationParserStrictAndBounded(t *testing.T) {
	cases := map[string]time.Duration{"4h30m": 4*time.Hour + 30*time.Minute, "6d": 6 * 24 * time.Hour, "90": 90 * time.Minute, "reset": 0, "1h 2m 3s": time.Hour + 2*time.Minute + 3*time.Second}
	for input, want := range cases {
		got, ok := parseDuration(input)
		if !ok || got != want {
			t.Fatalf("%q: got %s, %v", input, got, ok)
		}
	}
	for _, input := range []string{"", "4hours", "8d", "1h junk", "-1"} {
		if _, ok := parseDuration(input); ok {
			t.Fatalf("accepted %q", input)
		}
	}
	// The 7-day ceiling is inclusive and exact for every syntax.
	for input, want := range map[string]time.Duration{"7d": maxLimitDuration, "10080": maxLimitDuration, "168h": maxLimitDuration, "6d23h59m60s": maxLimitDuration} {
		if got, ok := parseDuration(input); !ok || got != want {
			t.Fatalf("%q at the ceiling: got %s, %v", input, got, ok)
		}
	}
	// Oversized values must be rejected, never wrapped into a short or negative cooldown.
	for _, input := range []string{"10081", "7d1s", "9223372036854775807", "153722867281", "153722867280912931", "213503982336d", "1067520d1h", "99999999999999999999h", "1d9223372036854775807s"} {
		if got, ok := parseDuration(input); ok {
			t.Fatalf("accepted oversized %q as %s", input, got)
		}
	}
}

func TestOrderedAccountStorePreservesOrderAndUnknownFields(t *testing.T) {
	paths := testPaths(t)
	store := NewStore(paths)
	data := `{"second@example.com":{"email":"second@example.com","name":"Second","custom":{"x":1}},"first@example.com":{"email":"first@example.com","name":"First","flag":true}}`
	if err := atomicWrite(paths.Accounts, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	accounts, err := store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(accounts.Order, ",") != "second@example.com,first@example.com" {
		t.Fatalf("order changed: %v", accounts.Order)
	}
	if getMap(accounts.ByEmail["second@example.com"]["custom"])["x"] == nil {
		t.Fatal("unknown field lost")
	}
	accounts.ByEmail["first@example.com"]["name"] = "Changed"
	if saveErr := store.Save(accounts); saveErr != nil {
		t.Fatal(saveErr)
	}
	reloaded, err := store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(reloaded.Order, ",") != "second@example.com,first@example.com" {
		t.Fatalf("saved order changed: %v", reloaded.Order)
	}
	if getMap(reloaded.ByEmail["second@example.com"]["custom"])["x"] == nil {
		t.Fatal("unknown field lost after save")
	}
	if runtime.GOOS != "windows" {
		stat, _ := os.Stat(paths.Accounts)
		if stat.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %o", stat.Mode().Perm())
		}
	}
}

func TestStoreFailsClosedOnCorruptionDuplicateAndTokenMismatch(t *testing.T) {
	paths := testPaths(t)
	store := NewStore(paths)
	for _, data := range []string{`[]`, `{"a@example.com":`, `{"A@example.com":{"email":"a@example.com"},"a@example.com":{"email":"a@example.com"}}`} {
		if err := atomicWrite(paths.Accounts, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Load(false); err == nil {
			t.Fatalf("accepted invalid store %s", data)
		}
	}
	token := tokenBlob(t, "other@example.com", true, "r", time.Time{})
	data := fmt.Sprintf(`{"user@example.com":{"email":"user@example.com","token_data":%q}}`, token)
	if err := atomicWrite(paths.Accounts, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(false); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatched identity accepted: %v", err)
	}
}

func TestStoreRevisionConflictAndBackup(t *testing.T) {
	paths := testPaths(t)
	store := NewStore(paths)
	accounts := NewAccounts()
	accounts.Set("user@example.com", Account{"email": "user@example.com", "name": "User"})
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	if err := os.WriteFile(paths.Accounts, []byte(`{"external@example.com":{"email":"external@example.com"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(loaded); !errors.Is(err, errStoreConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	fresh, _ := store.Load(false)
	fresh.ByEmail["external@example.com"]["name"] = "External"
	if err := store.Save(fresh); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(paths.AccountsBackup); err != nil {
		t.Fatal("backup not created")
	}
}

func TestLegacyQuotaMigrationKeepsLegacyData(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user@example.com", Account{"email": "user@example.com", "quota_schema": 1, "limit_reset_claude": "old"})
	if !migrateAndExpire(accounts, time.Now()) {
		t.Fatal("migration not reported")
	}
	account := accounts.ByEmail["user@example.com"]
	schema, _ := numberInt(account["quota_schema"])
	if schema != 2 {
		t.Fatalf("schema = %d", schema)
	}
	if getMap(account["legacy_quota"])["limit_reset_claude"] != "old" {
		t.Fatal("legacy data lost")
	}
}

func quotaAccount(email string, gemini, thirdParty float64, reset time.Time) Account {
	return Account{"email": email, "name": email, "quota_snapshot": map[string]any{"observed_at": isoTime(time.Now()), "tier": map[string]any{"id": "free-tier", "name": "Free"}, "groups": []any{map[string]any{"id": "gemini", "name": "Gemini Models", "buckets": []any{map[string]any{"id": "gemini-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": gemini, "reset_at": isoTime(reset)}}}, map[string]any{"id": "third_party", "name": "Third Party", "buckets": []any{map[string]any{"id": "3p-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": thirdParty, "reset_at": isoTime(reset)}}}}}}
}

func TestAccountAvailabilityKeepsFamiliesIndependent(t *testing.T) {
	reset := time.Now().Add(3 * time.Hour)
	account := quotaAccount("user@example.com", 0.9584, 0, reset)
	p := makePalette(false)
	if got := accountHealthCompact(account, time.Now()); got != "Gemini 96% ready" {
		t.Fatalf("compact health = %q, want Gemini ready state", got)
	}
	status := accountStatus(account, p, time.Now())
	if !strings.Contains(status, "Ready") || !strings.Contains(status, "Gemini") || !strings.Contains(status, "Claude/GPT limited") {
		t.Fatalf("family-aware status = %q", status)
	}

	allLimited := quotaAccount("limited@example.com", 0, 0, reset)
	if got := accountHealthCompact(allLimited, time.Now()); got != "limited" {
		t.Fatalf("all-limited compact health = %q", got)
	}
	if status := accountStatus(allLimited, p, time.Now()); !strings.Contains(status, "Limited") {
		t.Fatalf("all-limited status = %q", status)
	}
}

func TestTUILayoutRespondsToTerminalShape(t *testing.T) {
	if got := tuiLayoutFor(120, 30); got != tuiLayoutWide {
		t.Fatalf("wide layout = %v", got)
	}
	if got := tuiLayoutFor(92, 18); got != tuiLayoutWide {
		t.Fatalf("wide boundary layout = %v", got)
	}
	if got := tuiLayoutFor(91, 18); got != tuiLayoutStacked {
		t.Fatalf("stacked boundary layout = %v", got)
	}
	if got := tuiLayoutFor(80, 24); got != tuiLayoutStacked {
		t.Fatalf("stacked layout = %v", got)
	}
	if got := tuiLayoutFor(64, 16); got != tuiLayoutStacked {
		t.Fatalf("stacked minimum layout = %v", got)
	}
	if got := tuiLayoutFor(60, 24); got != tuiLayoutCompact {
		t.Fatalf("compact width layout = %v", got)
	}
	if got := tuiLayoutFor(63, 16); got != tuiLayoutCompact {
		t.Fatalf("compact boundary layout = %v", got)
	}
	if got := tuiLayoutFor(100, 12); got != tuiLayoutCompact {
		t.Fatalf("compact height layout = %v", got)
	}
}

func TestTUIStateSearchSelectionAndReducedMotion(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("alpha@example.com", Account{"email": "alpha@example.com", "name": "Alpha"})
	accounts.Set("beta@example.com", Account{"email": "beta@example.com", "name": "Beta"})
	state := newTUIState(accounts, "")
	state.selectedEmail = "beta@example.com"
	state.beginSearch()
	state.search = "alp"
	state.clampSelection()
	if got := state.visibleEmails(); len(got) != 1 || got[0] != "alpha@example.com" {
		t.Fatalf("filtered accounts = %v", got)
	}
	state.cancelSearch()
	if state.search != "" || state.selectedEmail != "beta@example.com" {
		t.Fatalf("search cancel changed browse state: search=%q selected=%q", state.search, state.selectedEmail)
	}

	t.Setenv("AGY_SWAP_REDUCED_MOTION", "1")
	reduced := newTUIState(accounts, "")
	reduced.beginAnimation("success", time.Second)
	if reduced.animation.active {
		t.Fatal("reduced-motion state started an animation")
	}
}

func TestTUIRenderProducesOneTerminalLinePerEntry(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user@example.com", quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour)))
	a := &Application{Version: "2.1.0", p: makePalette(false), color: false}
	state := newTUIState(accounts, "user@example.com")
	for _, testCase := range []struct {
		inner, height int
	}{
		{inner: 118, height: 30},
		{inner: 78, height: 24},
		{inner: 90, height: 18},
		{inner: 62, height: 24},
		{inner: 58, height: 14},
		{inner: 38, height: 20},
		{inner: 26, height: 12},
	} {
		lines := a.tuiLines(state, testCase.inner, testCase.height)
		if len(lines) != testCase.height {
			t.Fatalf("inner=%d height=%d produced %d lines", testCase.inner, testCase.height, len(lines))
		}
		for i, line := range lines {
			if strings.ContainsRune(line, '\n') || strings.ContainsRune(line, '\r') {
				t.Fatalf("inner=%d line %d contains an embedded newline: %q", testCase.inner, i, line)
			}
			if visibleWidth(line) != testCase.inner+2 {
				t.Fatalf("inner=%d line %d width=%d want=%d: %q", testCase.inner, i, visibleWidth(line), testCase.inner+2, line)
			}
		}
	}
}

func TestTUITopLineShowsCreditDuringSync(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user@example.com", quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour)))
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	state := newTUIState(accounts, "user@example.com")
	for _, refreshing := range []bool{false, true} {
		state.refreshing = refreshing
		lines := a.tuiTopLines(state, 118)
		joined := strings.Join(lines, "\n")
		if !strings.Contains(joined, "agy/swap") {
			t.Fatalf("refreshing=%v masthead missing wordmark: %q", refreshing, lines)
		}
		if refreshing && !strings.Contains(strings.ToLower(joined), "syncing") {
			t.Fatalf("refreshing=true masthead missing syncing: %q", lines)
		}
		if !refreshing && !strings.Contains(joined, "[L:EN]") {
			t.Fatalf("refreshing=false masthead missing language chip: %q", lines)
		}
		statusJoined := strings.Join(a.tuiStatusLines(state, 118), "\n")
		if !strings.Contains(statusJoined, "aklkbqx") {
			t.Fatalf("refreshing=%v statusline missing credit %q: %q", refreshing, tuiCredit, statusJoined)
		}
	}
}

func TestTUIResponsiveRenderersShareVisualContract(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user@example.com", quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour)))
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	state := newTUIState(accounts, "user@example.com")
	stacked := a.tuiAccountRows(state, 78, 2)
	wide := a.tuiAccountRowsFor(state, 56, 4, 2)
	wants := map[string][]string{
		"stacked": {tuiSelectionBar, "user@example.com", "READY", "Gem", " 85%"},
		"wide":    {tuiSelectionBar, "user@example.com", "READY", "Gem", " 85%"},
	}
	for name, rows := range map[string][]string{"stacked": stacked, "wide": wide} {
		joined := strings.Join(rows, "\n")
		for _, want := range wants[name] {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s renderer missing %q: %q", name, want, rows)
			}
		}
	}
	stackedDetail := a.tuiDetailLines(state, 62, 12)
	wideDetail := a.tuiDetailTableLines(state, 62, 12)
	for _, want := range []string{"user@example.com", "STATUS", "Gemini Models", "WEEKLY"} {
		if !strings.Contains(strings.Join(stackedDetail, "\n"), want) || !strings.Contains(strings.Join(wideDetail, "\n"), want) {
			t.Fatalf("detail renderers lost shared field %q:\nstacked=%q\nwide=%q", want, stackedDetail, wideDetail)
		}
	}
	if len(stackedDetail) > 12 || len(wideDetail) > 12 {
		t.Fatalf("detail renderers exceeded row budget: stacked=%d wide=%d", len(stackedDetail), len(wideDetail))
	}
}

func TestTUIResponsiveRenderersShareColorTokens(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	accounts := NewAccounts()
	accounts.Set("user@example.com", quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour)))
	p := makePalette(true)
	a := &Application{Version: "2.1.1", p: p, color: true}
	state := newTUIState(accounts, "user@example.com")
	state.active = "user@example.com"
	stacked := strings.Join(a.tuiAccountRows(state, 78, 2), "\n") + "\n" + strings.Join(a.tuiDetailLines(state, 62, 12), "\n")
	wide := strings.Join(a.tuiAccountRowsFor(state, 56, 4, 2), "\n") + "\n" + strings.Join(a.tuiDetailTableLines(state, 62, 12), "\n")
	for name, rendered := range map[string]string{"stacked": stacked, "wide": wide} {
		for token, want := range map[string]string{"blue": p.Blue, "green": p.Green, "cyan": p.Cyan} {
			if want == "" || !strings.Contains(rendered, want) {
				t.Fatalf("%s renderer missing %s semantic token", name, token)
			}
		}
	}
}

func TestTUIResponsiveDetailPreservesResetWindow(t *testing.T) {
	reset := time.Now().Add(6*24*time.Hour + 23*time.Hour + 59*time.Minute)
	bucket := map[string]any{"remaining_fraction": 1.0, "reset_at": isoTime(reset)}
	compact := formatQuotaBarResponsive(bucket, makePalette(false), time.Now(), 18, 40)
	if !strings.Contains(compact, "· 6d 23h") {
		t.Fatalf("compact quota value lost reset window: %q", compact)
	}
	minimum := formatQuotaBarResponsive(bucket, makePalette(false), time.Now(), 18, 24)
	if !strings.Contains(minimum, "100%") {
		t.Fatalf("minimum quota value lost percentage: %q", minimum)
	}
}

func TestTUINarrowQuotaValueKeepsResetWindow(t *testing.T) {
	now := time.Date(2026, time.September, 29, 12, 0, 0, 0, time.UTC)
	bucket := map[string]any{"remaining_fraction": 0.43, "reset_at": isoTime(now.Add(2*24*time.Hour + 4*time.Hour + 10*time.Minute))}
	got := formatQuotaBarResponsive(bucket, makePalette(false), now, 6, 21)
	if want := "[██▋░░░] 43% · 2d 4h"; got != want {
		t.Fatalf("narrow quota value = %q, want %q", got, want)
	}
	if visibleWidth(got) > 21 {
		t.Fatalf("narrow quota value is %d columns, want at most 21", visibleWidth(got))
	}
}

func TestTUINarrowQuotaValueWithoutResetOrDue(t *testing.T) {
	now := time.Date(2026, time.September, 29, 12, 0, 0, 0, time.UTC)
	noReset := map[string]any{"remaining_fraction": 0.43}
	if got := formatQuotaBarResponsive(noReset, makePalette(false), now, 6, 21); got != "[██▋░░░] 43%" {
		t.Fatalf("no-reset value = %q", got)
	}
	due := map[string]any{"remaining_fraction": 0.43, "reset_at": isoTime(now.Add(-time.Minute))}
	if got := formatQuotaBarResponsive(due, makePalette(false), now, 6, 21); got != "[██▋░░░] 43.0% · due" {
		t.Fatalf("due value = %q", got)
	}
}

func TestTUICompactTallViewportKeepsSelectedDetail(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user@example.com", quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour)))
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	state := newTUIState(accounts, "user@example.com")
	lines := a.tuiLines(state, 58, 24)
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"user@example.com", "Gem wk", "C/G wk", "Auto-swap armed"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("compact tall viewport missing %q: %q", want, lines)
		}
	}
	if strings.Index(joined, "Gem wk") > strings.Index(joined, "C/G wk") {
		t.Fatalf("expected Gem wk before C/G wk in compact tall viewport: %q", lines)
	}
}

func TestTUIWideAccountTableUsesStableColumns(t *testing.T) {
	accounts := NewAccounts()
	alpha := quotaAccount("alpha@example.com", 1, 0.4, time.Now().Add(time.Hour))
	alpha["name"] = "Alpha"
	accounts.Set("alpha@example.com", alpha)
	accounts.Set("beta@example.com", Account{"email": "beta@example.com", "name": "Beta"})
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	state := newTUIState(accounts, "")
	rows := a.tuiAccountRowsFor(state, 56, 5, 2)
	if len(rows) != 5 { // two lines for each of two accounts, and a blank line between them
		t.Fatalf("rows = %d, want 4: %q", len(rows), rows)
	}
	if !strings.HasPrefix(rows[0], tuiSelectionBar+"   Alpha") {
		t.Fatalf("selected row lost its identity: %q", rows[0])
	}
	for i, row := range rows {
		if visibleWidth(row) != 56 {
			t.Fatalf("row %d width=%d want=56: %q", i, visibleWidth(row), row)
		}
		if strings.ContainsRune(row, '\uFFFD') {
			t.Fatalf("row %d contains replacement glyph: %q", i, row)
		}
	}
}

func TestTUIAccountTableSurvivesInvalidUTF8(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("bad@example.com", Account{"email": "bad@example.com", "name": string([]byte{'B', 0xff, 'd'})})
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	state := newTUIState(accounts, "")
	rows := a.tuiAccountRowsFor(state, 42, 5, 2)
	for i, row := range rows {
		if strings.ContainsRune(row, '\uFFFD') {
			t.Fatalf("row %d contains replacement glyph: %q", i, row)
		}
	}
	if got := visibleWidth(avatar("Akalak Kruaboon", "user@example.com", false)); got != 4 {
		t.Fatalf("avatar width=%d want=4", got)
	}
}

func TestTUIDetailTableUsesKeyValueColumns(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user@example.com", quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour)))
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	state := newTUIState(accounts, "user@example.com")
	rows := a.tuiDetailTableLines(state, 52, 12)
	statusRow := ""
	for _, row := range rows {
		if strings.Contains(row, "STATUS") {
			statusRow = row
			break
		}
	}
	if statusRow == "" || !strings.Contains(statusRow, "│") {
		t.Fatalf("detail table missing status column: %q", rows)
	}
	for i, row := range rows {
		if visibleWidth(row) != 52 {
			t.Fatalf("row %d width=%d want=52: %q", i, visibleWidth(row), row)
		}
	}
}

func TestTUIDetailTableOmitsVaultStorageRow(t *testing.T) {
	accounts := NewAccounts()
	account := quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour))
	account["secret_ref"] = "account:user@example.com"
	groups := getSlice(getMap(account["quota_snapshot"])["groups"])
	buckets := getSlice(getMap(groups[0])["buckets"])
	getMap(buckets[0])["name"] = "Five Hour Limit Remaining"
	accounts.Set("user@example.com", account)
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	state := newTUIState(accounts, "user@example.com")
	rows := a.tuiDetailTableLines(state, 52, 12)
	detail := strings.Join(rows, "\n")

	if strings.Contains(detail, "SESSION TOKEN") || strings.Contains(detail, "Stored in OS vault") {
		t.Fatalf("detail table exposed vault storage row: %q", rows)
	}
	if !strings.Contains(detail, "FIVE HOUR LIMIT") {
		t.Fatalf("detail table lost quota rows while removing vault storage row: %q", rows)
	}
}

func TestTUIDetailShowsStoredTokenExpiryWithoutTokenData(t *testing.T) {
	accounts := NewAccounts()
	account := quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour))
	account["secret_ref"] = "account:user@example.com"
	delete(account, "token_data")
	expiry := isoTime(time.Now().Add(90*time.Minute + 30*time.Second))
	account["access_expires_at"] = expiry
	accounts.Set("user@example.com", account)
	label, ok := tokenResetFromExpiry(expiry)
	if !ok {
		t.Fatal("expected a reset label")
	}
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	state := newTUIState(accounts, "user@example.com")
	detail := strings.Join(a.tuiDetailTableLines(state, 52, 12), "\n")
	if !strings.Contains(detail, "SESSION TOKEN") || !strings.Contains(detail, label) {
		t.Fatalf("detail = %q, want SESSION TOKEN %q", detail, label)
	}
}

func TestTUIOverlayKeepsFrameGeometry(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user@example.com", quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour)))
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	for _, open := range []func(*tuiState){
		func(s *tuiState) { s.openHelp(a.tuiHelpLines(118)) },
		func(s *tuiState) { s.openDialog(confirmDialog("delete", "user@example.com", "User")) },
	} {
		state := newTUIState(accounts, "user@example.com")
		open(state)
		lines := a.tuiLines(state, 118, 30)
		if len(lines) != 30 {
			t.Fatalf("dialog %s produced %d lines", state.dialog.Kind, len(lines))
		}
		for i, line := range lines {
			if visibleWidth(line) != 120 {
				t.Fatalf("dialog %s line=%d width=%d", state.dialog.Kind, i, visibleWidth(line))
			}
		}
	}
}

func TestTUISuccessToastKeepsFrameGeometryAndExpires(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user@example.com", quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour)))
	a := &Application{Version: "3.1.2", p: makePalette(false), color: false}
	state := newTUIState(accounts, "user@example.com")
	state.showToast("Switched to user@example.com", "success")

	lines := a.tuiLines(state, 78, 24)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "✓ Switched to user@example.com") {
		t.Fatalf("success toast missing: %q", joined)
	}
	for i, line := range lines {
		if visibleWidth(line) != 80 {
			t.Fatalf("line %d width=%d want=80: %q", i, visibleWidth(line), line)
		}
	}

	if !state.expireToast(time.Now().Add(tuiToastDuration + time.Second)) {
		t.Fatal("expired toast was not cleared")
	}
	if state.toastActive(time.Now()) {
		t.Fatal("expired toast is still active")
	}
}

func TestTUIViewsPaletteFormsAndJobsKeepFrameGeometry(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user@example.com", quotaAccount("user@example.com", 0.85, 0.45, time.Now().Add(time.Hour)))
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	state := newTUIState(accounts, "user@example.com")
	state.settings = defaultSettings()
	state.settingsLoaded = true
	state.settings.Profiles["work"] = Profile{Account: "user@example.com", Family: "gemini", Policy: "sticky"}
	state.profileNames = []string{"work"}
	state.history = []historyEvent{{At: isoTime(time.Now()), Kind: "switch", Email: "user@example.com"}}
	state.doctorChecks = []doctorCheck{{Name: "config", Status: "ok", Message: "ready"}}
	state.doctorHealthy = true
	state.backupPath = "backup.json"

	views := []tuiView{tuiViewDashboard, tuiViewProfiles, tuiViewHistory, tuiViewSettings, tuiViewDoctor, tuiViewBackup}
	for _, view := range views {
		state.view = view
		state.mode = tuiBrowse
		lines := a.tuiLines(state, 78, 24)
		if len(lines) != 24 {
			t.Fatalf("view=%d produced %d lines", view, len(lines))
		}
		for index, line := range lines {
			if visibleWidth(line) != 80 {
				t.Fatalf("view=%d line=%d width=%d want=80", view, index, visibleWidth(line))
			}
		}
	}

	state.beginPalette()
	state.paletteQuery = "backup"
	state.view = tuiViewBackup
	items := state.paletteActions()
	if len(items) == 0 || items[0].ID != "backup" {
		t.Fatalf("backup palette filter = %#v", items)
	}
	if _, ok := state.selectedPaletteAction(); !ok {
		t.Fatal("selected backup action should be runnable")
	}
	state.form = &tuiFormState{Kind: "settings", Index: 1, Fields: []tuiFormField{{Key: "policy", Value: "sticky"}, {Key: "family", Options: []string{"", "gemini"}}}}
	state.mode = tuiForm
	if submit, cancel := state.formKey("right"); submit || cancel || state.form.Fields[1].Value != "gemini" {
		t.Fatalf("choice form key = submit=%v cancel=%v fields=%#v", submit, cancel, state.form.Fields)
	}
	if submit, cancel := state.formKey("esc"); submit || !cancel {
		t.Fatalf("form escape = submit=%v cancel=%v", submit, cancel)
	}
	foundUpdate := false
	for _, action := range tuiActions(state) {
		if action.ID == "update" {
			foundUpdate = action.Enabled && action.Shortcut == "u"
		}
	}
	if !foundUpdate {
		t.Fatal("TUI action palette does not expose the update action")
	}
}

func TestNextAccountSelectionPreservesUnknownAndCooldownSemantics(t *testing.T) {
	accounts := NewAccounts()
	reset := time.Now().Add(time.Hour)
	accounts.Set("one@example.com", quotaAccount("one@example.com", 0, 0, reset))
	accounts.Set("two@example.com", quotaAccount("two@example.com", 1, 0, reset))
	accounts.Set("three@example.com", Account{"email": "three@example.com", "name": "Three"})
	selected, state := selectNext(accounts, "one@example.com", "gemini")
	if getString(selected, "email") != "two@example.com" || state != 0 {
		t.Fatalf("selected %s state %d", getString(selected, "email"), state)
	}
	selected, state = selectNext(accounts, "one@example.com", "claude")
	if getString(selected, "email") != "three@example.com" || state != -1 {
		t.Fatalf("unknown fallback selected %s state %d", getString(selected, "email"), state)
	}
}

func TestQuotaFetchRoutesGroupsAndReusesAccessToken(t *testing.T) {
	var oauthCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth":
			oauthCalls.Add(1)
			fmt.Fprint(w, `{"access_token":"refreshed"}`)
		case "/loadCodeAssist":
			fmt.Fprint(w, `{"cloudaicompanionProject":"p","paidTier":{"id":"g1-pro-tier"}}`)
		case "/retrieveUserQuotaSummary":
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.4,"resetTime":"2030-01-01T00:00:00Z"}]},{"displayName":"Third Party","buckets":[{"bucketId":"3p-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.2,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	httpService := NewHTTPService(io.Discard)
	httpService.oauthURL = server.URL + "/oauth"
	httpService.cloudAPI = server.URL + "/"
	quota := NewQuotaService(httpService, nil)
	account := Account{"email": "user@example.com", "token_data": tokenBlob(t, "user@example.com", true, "r", time.Now().Add(time.Hour))}
	snapshot, err := quota.Fetch(context.Background(), account)
	if err != nil {
		t.Fatal(err)
	}
	if oauthCalls.Load() != 0 {
		t.Fatal("valid access token was unnecessarily refreshed")
	}
	groups := getSlice(snapshot["groups"])
	if len(groups) != 2 || getString(getMap(groups[0]), "id") != "gemini" || getString(getMap(groups[1]), "id") != "third_party" {
		t.Fatalf("groups = %#v", groups)
	}
}

func TestQuotaRefreshIsConcurrentAndKeepsCachedFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(15 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "loadCodeAssist") {
			fmt.Fprint(w, `{"cloudaicompanionProject":"p","currentTier":{"id":"free-tier"}}`)
		} else {
			fmt.Fprint(w, `{"groups":[{"buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.5,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		}
	}))
	defer server.Close()
	paths := testPaths(t)
	store := NewStore(paths)
	httpService := NewHTTPService(io.Discard)
	httpService.cloudAPI = server.URL + "/"
	service := NewQuotaService(httpService, store)
	accounts := NewAccounts()
	for i := 0; i < 8; i++ {
		email := fmt.Sprintf("user%d@example.com", i)
		accounts.Set(email, Account{"email": email, "name": email, "token_data": tokenBlob(t, email, true, "r", time.Now().Add(time.Hour))})
	}
	start := time.Now()
	failures := service.Refresh(context.Background(), accounts, true, nil)
	if len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	if elapsed := time.Since(start); elapsed > 2500*time.Millisecond {
		t.Fatalf("refresh not concurrent: %s", elapsed)
	}
	cached := accounts.ByEmail[accounts.Order[0]]["quota_snapshot"]
	httpService.cloudAPI = "http://127.0.0.1:1/"
	failures = service.Refresh(context.Background(), accounts, true, nil)
	if len(failures) != 8 {
		t.Fatalf("expected failures, got %d", len(failures))
	}
	if !reflect.DeepEqual(accounts.ByEmail[accounts.Order[0]]["quota_snapshot"], cached) {
		t.Fatal("cached snapshot was replaced on failure")
	}
}

func TestFetchRejectsMismatchedTokenWithoutReplacingSecret(t *testing.T) {
	vault := newMemoryVault()
	ref := "account:user@example.com"
	original := tokenBlob(t, "other@example.com", true, "r", time.Now().Add(time.Hour))
	if !vault.Set(context.Background(), ref, original) {
		t.Fatal("seed failed")
	}
	quota := NewQuotaService(NewHTTPService(io.Discard), nil)
	quota.SetVault(vault)
	account := Account{"email": "user@example.com", "secret_ref": ref}
	if _, err := quota.Fetch(context.Background(), account); err == nil {
		t.Fatal("expected identity mismatch")
	}
	if getString(account, "secret_ref") != ref || getString(account, "token_data") != "" {
		t.Fatalf("account mutated: %#v", account)
	}
	if got, ok := vault.Get(context.Background(), ref); !ok || got != original {
		t.Fatalf("vault token = %q ok=%v", got, ok)
	}
}

func TestQuotaRefreshPersistsTokenHash(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "oauth"):
			fmt.Fprint(w, `{"access_token":"refreshed-access","refresh_token":"r2","expires_in":3600,"token_type":"Bearer"}`)
		case strings.Contains(r.URL.Path, "loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"p","currentTier":{"id":"free-tier"}}`)
		default:
			fmt.Fprint(w, `{"groups":[{"buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.5,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		}
	}))
	defer server.Close()
	paths := testPaths(t)
	store := NewStore(paths)
	vault := NewFileAccountVault(filepath.Join(paths.ConfigDir, "vault.json"))
	httpService := NewHTTPService(io.Discard)
	httpService.oauthURL = server.URL + "/oauth"
	httpService.cloudAPI = server.URL + "/"
	service := NewQuotaService(httpService, store)
	service.SetVault(vault)
	email := "user@example.com"
	accounts := NewAccounts()
	accounts.Set(email, Account{"email": email, "name": email, "token_data": tokenBlob(t, email, true, "r", time.Now().Add(-time.Minute))})
	if failures := service.Refresh(context.Background(), accounts, true, nil); len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	account := accounts.ByEmail[email]
	ref := "account:" + email
	if getString(account, "secret_ref") != ref || getString(account, "token_data") != "" {
		t.Fatalf("stored account = %#v", account)
	}
	stored, ok := vault.Get(context.Background(), ref)
	if !ok {
		t.Fatal("refreshed token missing from vault")
	}
	if getString(account, "token_hash") != hashToken(stored) {
		t.Fatalf("token_hash = %q, vault token hash = %q", getString(account, "token_hash"), hashToken(stored))
	}
	if getString(account, "access_expires_at") == "" {
		t.Fatal("access expiry was not recorded")
	}
}

func TestNextKeepsFreshQuotaWhenRefreshFails(t *testing.T) {
	paths := testPaths(t)
	store := NewStore(paths)
	email := "user@example.com"
	accounts := NewAccounts()
	accounts.Set(email, quotaAccount(email, 0.85, 0.5, time.Now().Add(time.Hour)))
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	httpService := NewHTTPService(&output)
	httpService.cloudAPI = "http://127.0.0.1:1/"
	quota := NewQuotaService(httpService, store)
	app := &Application{
		paths:       paths,
		store:       store,
		credentials: NewCredentials(paths),
		quota:       quota,
		http:        httpService,
		vault:       NewFileAccountVault(filepath.Join(paths.ConfigDir, "vault.json")),
		Out:         &output,
		Err:         &output,
		p:           makePalette(false),
	}
	quota.SetVault(app.vault)
	code := app.cmdNext(context.Background(), cliArgs{})
	text := output.String()
	if strings.Contains(text, "No eligible account") || !strings.Contains(text, "Rotating to "+email) {
		t.Fatalf("code=%d output=%s", code, text)
	}
}

func TestPausedInputLeavesPendingByte(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()
	if _, writeErr := writer.Write([]byte{'x'}); writeErr != nil {
		t.Fatal(writeErr)
	}
	var paused atomic.Bool
	paused.Store(true)
	if _, readErr := readInputByteWithTimeout(reader, 200*time.Millisecond, &paused); !errors.Is(readErr, errInputPaused) {
		t.Fatalf("paused read returned %v", readErr)
	}
	paused.Store(false)
	got, err := readInputByteWithTimeout(reader, 200*time.Millisecond, &paused)
	if err != nil || got != 'x' {
		t.Fatalf("pending byte = %q err=%v", got, err)
	}
}

func TestStrictTLSAndExplicitInsecureFallback(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":true}`) }))
	defer server.Close()
	var stderr bytes.Buffer
	service := NewHTTPService(&stderr)
	if _, _, err := service.jsonRequest(context.Background(), http.MethodGet, server.URL, nil, nil, time.Second, 1024); err == nil {
		t.Fatal("strict TLS accepted self-signed server")
	}
	t.Setenv("AGY_SWAP_INSECURE_TLS", "1")
	result, _, err := service.jsonRequest(context.Background(), http.MethodGet, server.URL, nil, nil, time.Second, 1024)
	if err != nil || result["ok"] != true {
		t.Fatalf("insecure opt-in failed: %v %#v", err, result)
	}
	if !strings.Contains(stderr.String(), "verification is disabled") {
		t.Fatal("missing insecure warning")
	}
}

func TestLogScannerDetectsLimitsAndUsesPersistentCache(t *testing.T) {
	paths := testPaths(t)
	logDir := filepath.Dir(filepath.Join(paths.Home, ".gemini", "antigravity-cli", "cli.log"))
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logDir, "cli.log")
	now := time.Now()
	prefix := fmt.Sprintf("I%02d%02d %02d:%02d:%02d", int(now.Month()), now.Day(), now.Hour(), now.Minute(), now.Second())
	content := strings.Join([]string{prefix + " applyAuthResult: email=user@example.com", prefix + ` resolving model claude-sonnet-4`, prefix + ` label = "Claude Sonnet 4"`, prefix + " RESOURCE_EXHAUSTED Resets in 1h"}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	scanner := NewLogScanner(paths)
	limits, evidence, err := scanner.Scan()
	if err != nil {
		t.Fatal(err)
	}
	if limits["user@example.com"] == nil || len(evidence["user@example.com"]) != 1 {
		t.Fatalf("not detected: %#v %#v", limits, evidence)
	}
	cacheStat, err := os.Stat(paths.LogCache)
	if err != nil {
		t.Fatal("persistent cache not created")
	}
	if _, _, err := scanner.Scan(); err != nil {
		t.Fatal(err)
	}
	cacheStat2, _ := os.Stat(paths.LogCache)
	if cacheStat2.ModTime() != cacheStat.ModTime() {
		t.Fatal("unchanged cache was rewritten")
	}
}

func TestNewerSuccessfulLogEventClearsOlderCooldown(t *testing.T) {
	paths := testPaths(t)
	path := filepath.Join(paths.Home, ".gemini", "antigravity-cli", "cli.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	stamp := func(offset time.Duration) string {
		v := now.Add(offset)
		return fmt.Sprintf("I%02d%02d %02d:%02d:%02d", int(v.Month()), v.Day(), v.Hour(), v.Minute(), v.Second())
	}
	id := "123e4567-e89b-12d3-a456-426614174000"
	content := strings.Join([]string{stamp(-2*time.Minute) + " applyAuthResult: email=user@example.com", stamp(-2*time.Minute) + ` label = "Claude Sonnet 4"`, stamp(-2*time.Minute) + " RESOURCE_EXHAUSTED Resets in 1h", stamp(-time.Minute) + " Sending user message to conversation " + id, stamp(-time.Minute) + " streamGenerateContent ResponseID: ok", stamp(0) + " Stream completed for " + id}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	limits, evidence, err := NewLogScanner(paths).Scan()
	if err != nil {
		t.Fatal(err)
	}
	if len(limits["user@example.com"]) != 0 {
		t.Fatalf("old limit not cleared: %#v", limits)
	}
	for _, event := range evidence["user@example.com"] {
		if event.State != "available" {
			t.Fatalf("state = %s", event.State)
		}
	}
}

type fakeCredentialBackend struct {
	token   string
	failSet bool
	sets    int
}

func (f *fakeCredentialBackend) Get(context.Context) string { return f.token }
func (f *fakeCredentialBackend) Set(_ context.Context, value string) bool {
	f.sets++
	if f.failSet {
		return false
	}
	f.token = value
	return true
}
func (f *fakeCredentialBackend) Delete(context.Context) bool { f.token = ""; return true }

func TestStoredActiveEmailHint(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.GoogleAccounts), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(paths.GoogleAccounts, []byte(`{"active":"User@Example.com","old":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := NewCredentials(paths).StoredActiveEmail(); got != "user@example.com" {
		t.Fatalf("stored active email = %q", got)
	}
}

func TestCredentialFilesAndTransactionalRollback(t *testing.T) {
	paths := testPaths(t)
	backend := &fakeCredentialBackend{token: "previous"}
	credentials := NewCredentials(paths)
	credentials.backend = backend
	token := tokenBlob(t, "user@example.com", true, "r", time.Now().Add(time.Hour))
	if !credentials.Apply(context.Background(), token, "user@example.com") {
		t.Fatal("apply failed")
	}
	if backend.token != token {
		t.Fatal("secure credential not updated")
	}
	setCount := backend.sets
	if !credentials.Apply(context.Background(), token, "user@example.com") {
		t.Fatal("reapplying the active credential failed")
	}
	if backend.sets != setCount {
		t.Fatal("reapplying the active credential rewrote the keychain")
	}
	for _, path := range []string{paths.OAuthToken, paths.IDEOAuthToken, paths.JetskiToken, paths.OAuthCredentials, paths.GoogleAccounts} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("missing %s", path)
		}
	}
	previous := backend.token
	other := tokenBlob(t, "other@example.com", true, "r", time.Now().Add(time.Hour))
	if credentials.Apply(context.Background(), other, "user@example.com") {
		t.Fatal("token for another verified account was accepted")
	}
	if backend.token != previous {
		t.Fatal("identity-mismatched token changed the secure credential")
	}
	if err := os.Remove(paths.OAuthCredentials); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(paths.OAuthCredentials, 0o700); err != nil {
		t.Fatal(err)
	}
	if credentials.Apply(context.Background(), other, "other@example.com") {
		t.Fatal("partial write reported success")
	}
	if backend.token != previous {
		t.Fatal("secure credential was not rolled back")
	}
}

func TestJetskiTokenFallbackRollbackAndLoginRestore(t *testing.T) {
	paths := testPaths(t)
	backend := &fakeCredentialBackend{}
	credentials := NewCredentials(paths)
	credentials.backend = backend
	token := tokenBlob(t, "user@example.com", true, "r", time.Now().Add(time.Hour))
	if !credentials.Apply(context.Background(), token, "user@example.com") {
		t.Fatal("apply failed")
	}
	oauthBytes, err := os.ReadFile(paths.OAuthToken)
	if err != nil {
		t.Fatal(err)
	}
	ideBytes, err := os.ReadFile(paths.IDEOAuthToken)
	if err != nil || !bytes.Equal(oauthBytes, ideBytes) {
		t.Fatalf("IDEOAuthToken not synchronized with OAuthToken: err=%v", err)
	}
	jetskiBytes, err := os.ReadFile(paths.JetskiToken)
	if err != nil || !bytes.Equal(oauthBytes, jetskiBytes) {
		t.Fatalf("JetskiToken not synchronized with OAuthToken: err=%v", err)
	}
	// If a later write (OAuthCredentials) fails after OAuthToken, IDEOAuthToken, and JetskiToken are written,
	// all three token files must roll back to the previous account's bytes.
	other := tokenBlob(t, "other@example.com", true, "r2", time.Now().Add(time.Hour))
	badCredsPaths := paths
	badCredsPaths.OAuthCredentials = filepath.Join(paths.OAuthToken, "invalid-child.json")
	badCreds := NewCredentials(badCredsPaths)
	badCreds.backend = backend
	if badCreds.Apply(context.Background(), other, "other@example.com") {
		t.Fatal("apply with invalid OAuthCredentials parent succeeded")
	}
	afterOAuth, err := os.ReadFile(paths.OAuthToken)
	if err != nil || !bytes.Equal(afterOAuth, oauthBytes) {
		t.Fatalf("OAuthToken was not rolled back after OAuthCredentials failure: err=%v", err)
	}
	afterIDE, err := os.ReadFile(paths.IDEOAuthToken)
	if err != nil || !bytes.Equal(afterIDE, ideBytes) {
		t.Fatalf("IDEOAuthToken was not rolled back after OAuthCredentials failure: err=%v", err)
	}
	afterJetski, err := os.ReadFile(paths.JetskiToken)
	if err != nil || !bytes.Equal(afterJetski, jetskiBytes) {
		t.Fatalf("JetskiToken was not rolled back after OAuthCredentials failure: err=%v", err)
	}
	if backend.token != token {
		t.Fatal("secure credential was not rolled back after OAuthCredentials failure")
	}
	// If IDEOAuthToken write fails after OAuthToken is written, OAuthToken and secure store roll back.
	badIDEPaths := paths
	badIDEPaths.IDEOAuthToken = filepath.Join(paths.OAuthToken, "invalid-ide.json")
	badIDE := NewCredentials(badIDEPaths)
	badIDE.backend = backend
	if badIDE.Apply(context.Background(), other, "other@example.com") {
		t.Fatal("apply with invalid IDEOAuthToken parent succeeded")
	}
	afterOAuth, err = os.ReadFile(paths.OAuthToken)
	if err != nil || !bytes.Equal(afterOAuth, oauthBytes) {
		t.Fatalf("OAuthToken was not rolled back after IDEOAuthToken failure: err=%v", err)
	}
	if backend.token != token {
		t.Fatal("secure credential was not rolled back after IDEOAuthToken failure")
	}
	// If JetskiToken write itself fails after OAuthToken and IDEOAuthToken are written, both and secure store roll back.
	badJetskiPaths := paths
	badJetskiPaths.JetskiToken = filepath.Join(paths.OAuthToken, "invalid-jetski.json")
	badJetski := NewCredentials(badJetskiPaths)
	badJetski.backend = backend
	if badJetski.Apply(context.Background(), other, "other@example.com") {
		t.Fatal("apply with invalid JetskiToken parent succeeded")
	}
	afterOAuth, err = os.ReadFile(paths.OAuthToken)
	if err != nil || !bytes.Equal(afterOAuth, oauthBytes) {
		t.Fatalf("OAuthToken was not rolled back after JetskiToken failure: err=%v", err)
	}
	afterIDE, err = os.ReadFile(paths.IDEOAuthToken)
	if err != nil || !bytes.Equal(afterIDE, ideBytes) {
		t.Fatalf("IDEOAuthToken was not rolled back after JetskiToken failure: err=%v", err)
	}
	if backend.token != token {
		t.Fatal("secure credential was not rolled back after JetskiToken failure")
	}
	// When IDEOAuthToken has a fresher access token for the same refresh_token, readOAuthToken prefers it.
	fresherToken := tokenBlob(t, "user@example.com", true, "r", time.Now().Add(2*time.Hour))
	fresherRaw, err := json.Marshal(decodeToken(fresherToken))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.IDEOAuthToken, fresherRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := credentials.readOAuthToken(); got != fresherToken {
		t.Fatalf("readOAuthToken did not prefer fresher IDEOAuthToken for same refresh_token: got %q, want %q", got, fresherToken)
	}
	if err := os.Remove(paths.OAuthToken); err != nil {
		t.Fatal(err)
	}
	backend.token = ""
	if got := credentials.Current(context.Background()); got == "" || getString(tokenObject(decodeToken(got)), "refresh_token") != "r" {
		t.Fatalf("Current did not fall back to IDEOAuthToken when OAuthToken was missing: %q", got)
	}
	if err := os.Remove(paths.IDEOAuthToken); err != nil {
		t.Fatal(err)
	}
	if got := credentials.Current(context.Background()); got == "" || getString(tokenObject(decodeToken(got)), "refresh_token") != "r" {
		t.Fatalf("Current did not fall back to JetskiToken when OAuthToken and IDEOAuthToken were missing: %q", got)
	}
	if err := os.WriteFile(paths.OAuthToken, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.IDEOAuthToken, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := credentials.Current(context.Background()); got == "" || getString(tokenObject(decodeToken(got)), "refresh_token") != "r" {
		t.Fatalf("Current did not fall back to JetskiToken when OAuthToken and IDEOAuthToken were corrupt: %q", got)
	}
	if !credentials.Clear(context.Background()) {
		t.Fatal("Clear failed")
	}
	for _, p := range []string{paths.OAuthToken, paths.IDEOAuthToken, paths.JetskiToken} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s survived Clear: %v", p, err)
		}
	}
}

func TestCLIParsingLegacyAndSubcommands(t *testing.T) {
	cases := []struct {
		argv                     []string
		command, account, family string
		refresh                  bool
	}{{[]string{"switch", "2"}, "switch", "2", "", false}, {[]string{"next", "--family", "claude"}, "next", "", "claude", false}, {[]string{"limits", "--refresh", "--verbose"}, "limits", "", "", true}, {[]string{"limit", "set", "1", "6d", "--group", "gpt"}, "limit", "1", "", false}}
	for _, tc := range cases {
		parsed, err := parseCLI(tc.argv)
		if err != nil {
			t.Fatal(err)
		}
		if parsed.command != tc.command || parsed.account != tc.account || parsed.family != tc.family || parsed.refresh != tc.refresh {
			t.Fatalf("%v -> %#v", tc.argv, parsed)
		}
	}
	parsed, err := parseCLI([]string{"version"})
	if err != nil || parsed.command != "version" {
		t.Fatalf("version command parsed as %#v, err=%v", parsed, err)
	}
	if _, err := parseCLI([]string{"version", "extra"}); err == nil {
		t.Fatal("unexpected positional argument accepted by version command")
	}
	if _, err := parseCLI([]string{"add", "--token", "secret"}); err == nil {
		t.Fatal("inline token accepted")
	}
}

type fakeAccountVault map[string]string

func (f fakeAccountVault) Get(_ context.Context, ref string) (string, bool) {
	value, ok := f[ref]
	return value, ok
}
func (f fakeAccountVault) Set(_ context.Context, ref, token string) bool { f[ref] = token; return true }
func (f fakeAccountVault) Delete(_ context.Context, ref string) bool     { delete(f, ref); return true }

func TestExtendedSettingsAliasesAndEncryptedBackup(t *testing.T) {
	paths := testPaths(t)
	store := NewStore(paths)
	token := tokenBlob(t, "user@example.com", true, "refresh", time.Now().Add(time.Hour))
	accounts := NewAccounts()
	accounts.Set("user@example.com", newAccount("user@example.com", "User", token))
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	a := &Application{Version: "3.1.2", In: strings.NewReader(""), Out: &out, Err: &errOut, paths: paths, store: store, vault: fakeAccountVault{}, p: makePalette(false)}
	if code := a.Run(context.Background(), []string{"config", "set", "policy.min_remaining_pct", "25"}); code != 0 {
		t.Fatalf("config set code=%d err=%s", code, errOut.String())
	}
	if code := a.Run(context.Background(), []string{"alias", "set", "work", "user@example.com"}); code != 0 {
		t.Fatalf("alias set code=%d err=%s", code, errOut.String())
	}
	settings, err := store.LoadSettings()
	if err != nil || settings.Policy.MinRemainingPct != 25 || settings.Aliases["work"] != "user@example.com" {
		t.Fatalf("settings not persisted: %#v err=%v", settings, err)
	}
	resolved, err := resolveConfiguredTarget("work", accounts, settings)
	if err != nil || resolved != "user@example.com" {
		t.Fatalf("alias resolution = %q, %v", resolved, err)
	}
	metadata, err := a.backupDocument(context.Background(), false)
	if err != nil || strings.Contains(string(metadata), "token_data") || strings.Contains(string(metadata), token) {
		t.Fatalf("metadata backup leaked token: %v %s", err, metadata)
	}
	secret, err := a.backupDocument(context.Background(), true)
	if err != nil || !strings.Contains(string(secret), "token_data") {
		t.Fatalf("secret backup did not include token: %v", err)
	}
	envelope, err := encryptBackup("long-test-passphrase", secret)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(envelope)
	var decoded encryptedBackup
	if decodeErr := json.Unmarshal(encoded, &decoded); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	plaintext, err := decryptBackup("long-test-passphrase", decoded)
	if err != nil || !bytes.Equal(plaintext, secret) {
		t.Fatalf("encrypted backup round trip failed: %v", err)
	}
	if _, err := decryptBackup("wrong-passphrase", decoded); err == nil {
		t.Fatal("wrong backup passphrase accepted")
	}
}

func TestExtendedParserAcceptsGlobalOptionsBeforeCommand(t *testing.T) {
	command, opts, positional, err := parseExtended([]string{"--json", "--family", "gemini", "recommend", "--tag", "work"})
	if err != nil || command != "recommend" || !opts.JSON || opts.Family != "gemini" || opts.Tag != "work" || len(positional) != 0 {
		t.Fatalf("parsed command=%q opts=%#v positional=%v err=%v", command, opts, positional, err)
	}
}

func TestRunNowParserAndTargetResolution(t *testing.T) {
	command, opts, positional, err := parseExtended([]string{"run", "now", "--account", "work", "--target", "agy", "--", "-p", "hello"})
	if err != nil || command != "run" || opts.Account != "work" || opts.Target != "agy" || strings.Join(positional, " ") != "now" || strings.Join(opts.RunArgs, " ") != "-p hello" {
		t.Fatalf("run now parsed as command=%q opts=%#v positional=%v err=%v", command, opts, positional, err)
	}

	settings := defaultSettings()
	if command, err := resolveRunTarget(settings, ""); err != nil || command != "agy" {
		t.Fatalf("default target = %q, %v", command, err)
	}
	settings.Targets["local"] = TargetConfig{Command: "/usr/local/bin/agy", Enabled: true}
	if command, err := resolveRunTarget(settings, "local"); err != nil || command != "/usr/local/bin/agy" {
		t.Fatalf("configured target = %q, %v", command, err)
	}
	settings.Targets["disabled"] = TargetConfig{Command: "agy", Enabled: false}
	if _, err := resolveRunTarget(settings, "disabled"); err == nil {
		t.Fatal("disabled target was accepted")
	}
	if _, err := resolveRunTarget(settings, "missing"); err == nil {
		t.Fatal("unknown target was accepted")
	}
}

func TestRunNowCtrlCAtSwitchPromptPrintsCancelled(t *testing.T) {
	f := newCLIFixture(t, "personal@example.com", "work@example.com")
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	workAcc := quotaAccount("work@example.com", 0.9, 0.9, time.Now().Add(time.Hour))
	workAcc["token_data"] = f.tokens["work@example.com"]
	accounts.Set("work@example.com", workAcc)
	if err := f.a.store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	if !f.a.credentials.writeOAuthFiles(f.tokens["personal@example.com"], "personal@example.com") {
		t.Fatal("failed to seed active session")
	}
	fakeAgy := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	settings := defaultSettings()
	settings.Targets["agy"] = TargetConfig{Command: fakeAgy, Enabled: true}
	settings.Profiles["work"] = Profile{Account: "work@example.com", Policy: "sticky"}
	if err := f.a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	f.a.In = reader
	f.a.lineReader = nil
	f.a.stdinTTY = true

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		done <- f.a.cmdRunNow(ctx, extendedOptions{Profile: "work"}, []string{"now"})
	}()
	time.Sleep(80 * time.Millisecond)
	cancel()
	select {
	case code := <-done:
		if code != 1 {
			t.Fatalf("code = %d, want 1; out = %q; err = %q", code, f.out.String(), f.errOut.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cmdRunNow did not return after Ctrl+C at prompt")
	}
	if !strings.Contains(f.out.String(), "Cancelled.") {
		t.Fatalf("stdout missing 'Cancelled.': out=%q err=%q", f.out.String(), f.errOut.String())
	}
	if strings.Contains(f.errOut.String(), "context canceled") {
		t.Fatalf("stderr leaked 'context canceled': %q", f.errOut.String())
	}
}

func TestFinishRunExitContextCancellationPrintsCancelled(t *testing.T) {
	f := newCLIFixture(t, "personal@example.com", "work@example.com")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if code := f.a.finishRunExit(ctx, "agy", extendedOptions{}, ctx.Err()); code != 1 {
		t.Fatalf("finishRunExit code = %d, want 1; out=%q err=%q", code, f.out.String(), f.errOut.String())
	}
	if !strings.Contains(f.out.String(), "Cancelled.") {
		t.Fatalf("stdout missing 'Cancelled.': out=%q err=%q", f.out.String(), f.errOut.String())
	}
	if strings.Contains(f.errOut.String(), "context canceled") {
		t.Fatalf("stderr leaked 'context canceled': %q", f.errOut.String())
	}
}

func TestHistoryRetentionAndSecretVaultFallback(t *testing.T) {
	paths := testPaths(t)
	store := NewStore(paths)
	settings := defaultSettings()
	settings.History.MaxBytes = 64 * 1024
	if err := store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	vault := fakeAccountVault{"account:user@example.com": "vault-token"}
	a := &Application{paths: paths, store: store, vault: vault}
	account := Account{"email": "user@example.com", "secret_ref": "account:user@example.com"}
	if got, err := a.accountToken(context.Background(), account); err != nil || got != "vault-token" {
		t.Fatalf("vault token = %q, %v", got, err)
	}
	for i := 0; i < 5; i++ {
		if err := a.appendHistory("quota", "user@example.com", map[string]any{"remaining_pct": i}); err != nil {
			t.Fatal(err)
		}
	}
	events, err := a.readHistory(10)
	if err != nil || len(events) != 5 {
		t.Fatalf("history = %d, %v", len(events), err)
	}
	if events[0].Kind != "quota" || events[0].Email != "user@example.com" {
		t.Fatalf("unexpected history event: %#v", events[0])
	}
}

func TestVersionReportsBuildProvenance(t *testing.T) {
	for _, tc := range []struct{ build, want string }{
		{"release-v2.1.1", "agy-swap v2.1.1\n"},
		{"release", "agy-swap v2.1.1\n"},
		{"dev", "agy-swap v2.1.1-dev\n"},
		{"local-20260823", "agy-swap v2.1.1-local-20260823\n"},
		{"unknown", "agy-swap v2.1.1\n"},
		{"", "agy-swap v2.1.1\n"},
	} {
		t.Run(tc.build, func(t *testing.T) {
			var out bytes.Buffer
			a := &Application{Version: "2.1.1", BuildID: tc.build, Out: &out}
			for _, argv := range [][]string{{"--version"}, {"version"}} {
				out.Reset()
				if code := a.Run(context.Background(), argv); code != 0 || out.String() != tc.want {
					t.Fatalf("%v output = %q (code %d), want %q", argv, out.String(), code, tc.want)
				}
			}
		})
	}
}

func TestCompletionIncludesVersionCommand(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish", "powershell"} {
		var out bytes.Buffer
		a := &Application{Out: &out}
		if code := a.cmdCompletion(extendedOptions{}, []string{shell}); code != 0 {
			t.Fatalf("%s completion exit code = %d", shell, code)
		}
		if !strings.Contains(out.String(), "version") {
			t.Fatalf("%s completion omitted version: %q", shell, out.String())
		}
	}
}

func TestTerminalKeysAndDisplayWidth(t *testing.T) {
	cases := map[string]string{
		"\x1b[A":          "up",
		"\x1b[B":          "down",
		"\x1b[C":          "right",
		"\x1b[D":          "left",
		"\x1b[H":          "home",
		"\x1b[F":          "end",
		"\x1b[3~":         "delete",
		"\x1b[5~":         "page-up",
		"\x1b[6~":         "page-down",
		"\x1bOA":          "up",
		"\r":              "enter",
		"\x7f":            "backspace",
		"\x15":            "ctrl-u",
		"\x17":            "ctrl-w",
		"\x0b":            "ctrl-k",
		"\x1b":            "esc",
		"\x1b[1;3C":       "alt-right",
		"\x1b[1;5C":       "ctrl-right",
		"\x1b[1;3D":       "alt-left",
		"\x1b[1;5D":       "ctrl-left",
		"\x1b[<0;45;12M":  "mouse:down:45:12",
		"\x1b[<32;48;12M": "mouse:drag:48:12",
		"\x1b[<0;48;12m":  "mouse:up:48:12",
		"\x1b[<64;48;12M": "wheel-up:48:12",
		"\x1b[<65;48;12M": "wheel-down:48:12",
	}
	for input, want := range cases {
		if got := readTerminalKey(bytes.NewBufferString(input)); got != want {
			t.Fatalf("%q -> %q", input, got)
		}
	}
	if visibleWidth("A界e\u0301") != 4 {
		t.Fatalf("width = %d", visibleWidth("A界e\u0301"))
	}
	colored := "\x1b[31mlong colored account\x1b[0m"
	if got := truncateVisible(colored, 8, makePalette(true)); visibleWidth(got) != 8 {
		t.Fatalf("colored truncation width = %d: %q", visibleWidth(got), got)
	}
}

func TestExpectedChecksum(t *testing.T) {
	name := "agy-swap_v2.0.0_linux_amd64"
	sum := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	got, err := expectedChecksum([]byte(sum+"  "+name+"\n"), name)
	if err != nil || got != sum {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := expectedChecksum([]byte("bad"), name); err == nil {
		t.Fatal("invalid checksum accepted")
	}
}

func TestTUISplitResize(t *testing.T) {
	state := &tuiState{}
	if state.splitOffset != 0 {
		t.Fatalf("expected 0, got %d", state.splitOffset)
	}
	state.adjustSplit(10)
	if state.splitOffset != 10 {
		t.Fatalf("expected 10, got %d", state.splitOffset)
	}
	state.adjustSplit(50)
	if state.splitOffset != 40 {
		t.Fatalf("expected clamped 40, got %d", state.splitOffset)
	}
	state.adjustSplit(-100)
	if state.splitOffset != -40 {
		t.Fatalf("expected clamped -40, got %d", state.splitOffset)
	}
	state.resetSplit()
	if state.splitOffset != 0 {
		t.Fatalf("expected reset 0, got %d", state.splitOffset)
	}
}

func TestTUIWideSplitBoundsAndMouseDrag(t *testing.T) {
	state := &tuiState{width: 120, height: 24}
	baseLeft, minLeft, maxLeft, dividerCol, ok := state.wideSplitBounds()
	if !ok {
		t.Fatal("expected wide split bounds ok at 120x24")
	}
	if baseLeft < 42 {
		t.Fatalf("expected baseLeft >= 42, got %d", baseLeft)
	}
	// Two edge columns, the list, two columns of air, then the divider (1-based).
	if dividerCol != baseLeft+5 {
		t.Fatalf("expected dividerCol %d, got %d", baseLeft+5, dividerCol)
	}
	if minLeft >= maxLeft {
		t.Fatalf("expected minLeft < maxLeft, got %d vs %d", minLeft, maxLeft)
	}
	// Simulate dragging 6 columns right
	targetCol := dividerCol + 6
	targetLeft := targetCol - 5
	targetOffset := targetLeft - baseLeft
	state.adjustSplit(targetOffset)
	if state.splitOffset != 6 {
		t.Fatalf("expected splitOffset 6, got %d", state.splitOffset)
	}
	_, _, _, newDividerCol, _ := state.wideSplitBounds()
	if newDividerCol != targetCol {
		t.Fatalf("expected newDividerCol %d, got %d", targetCol, newDividerCol)
	}
	state.resetSplit()
	if state.splitOffset != 0 {
		t.Fatalf("expected splitOffset 0 after reset, got %d", state.splitOffset)
	}
}

func TestTUIWideBodySplitOffsetGeometry(t *testing.T) {
	a := &Application{p: makePalette(false)}
	accounts := NewAccounts()
	accounts.Set("user@example.com", Account{"email": "user@example.com", "name": "User"})
	state := newTUIState(accounts, "user@example.com")

	linesDefault := a.tuiPoolBody(state, 120, 22)
	if len(linesDefault) == 0 {
		t.Fatal("expected lines, got none")
	}

	state.adjustSplit(15)
	linesWider := a.tuiPoolBody(state, 120, 22)
	if len(linesWider) != len(linesDefault) {
		t.Fatalf("line count changed: %d vs %d", len(linesWider), len(linesDefault))
	}
	for i, line := range linesWider {
		if visibleWidth(line) != visibleWidth(linesDefault[i]) {
			t.Fatalf("row %d width mismatch: %d vs %d", i, visibleWidth(line), visibleWidth(linesDefault[i]))
		}
	}
}

func BenchmarkDecodeAndValidate100Accounts(b *testing.B) {
	var buffer strings.Builder
	buffer.WriteByte('{')
	for i := 0; i < 100; i++ {
		if i > 0 {
			buffer.WriteByte(',')
		}
		fmt.Fprintf(&buffer, "%q:{\"email\":%q,\"name\":%q}", fmt.Sprintf("user%03d@example.com", i), fmt.Sprintf("user%03d@example.com", i), fmt.Sprintf("User %d", i))
	}
	buffer.WriteByte('}')
	data := []byte(buffer.String())
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := decodeOrderedAccounts(data); err != nil {
			b.Fatal(err)
		}
	}
}

func benchmarkLogScanner(b *testing.B) *LogScanner {
	b.Helper()
	home := b.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		b.Fatal(err)
	}
	chunk := bytes.Repeat([]byte("2026-08-23T10:00:00Z ordinary diagnostic message without quota evidence\n"), 1024)
	for fileIndex := 0; fileIndex < 8; fileIndex++ {
		file, err := os.Create(filepath.Join(logDir, fmt.Sprintf("bench-%d.log", fileIndex)))
		if err != nil {
			b.Fatal(err)
		}
		for written := 0; written < 8*1024*1024; written += len(chunk) {
			remaining := min(len(chunk), 8*1024*1024-written)
			if _, err := file.Write(chunk[:remaining]); err != nil {
				b.Fatal(err)
			}
		}
		if err := file.Close(); err != nil {
			b.Fatal(err)
		}
	}
	config := filepath.Join(home, ".gemini", "agy-swap")
	paths := Paths{Home: home, ConfigDir: config, LogCache: filepath.Join(config, "log-cache-v1.json")}
	return NewLogScanner(paths)
}

func BenchmarkTUIFrame100Accounts(b *testing.B) {
	accounts := NewAccounts()
	for i := 0; i < 100; i++ {
		email := fmt.Sprintf("user-%03d@example.com", i)
		accounts.Set(email, Account{"email": email, "name": fmt.Sprintf("Operator %03d", i)})
	}
	a := &Application{Version: "2.1.1", p: makePalette(false), color: false}
	state := newTUIState(accounts, "user-050@example.com")
	state.selectedEmail = "user-050@example.com"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		state.selectedEmail = fmt.Sprintf("user-%03d@example.com", i%100)
		_ = a.tuiLines(state, 118, 30)
	}
}

func BenchmarkLogScan64MBCold(b *testing.B) {
	scanner := benchmarkLogScanner(b)
	b.SetBytes(logTotalBytes)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := os.Remove(scanner.paths.LogCache); err != nil && !errors.Is(err, os.ErrNotExist) {
			b.Fatal(err)
		}
		if _, _, err := scanner.Scan(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLogScan64MBCached(b *testing.B) {
	scanner := benchmarkLogScanner(b)
	if _, _, err := scanner.Scan(); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(logTotalBytes)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := scanner.Scan(); err != nil {
			b.Fatal(err)
		}
	}
}

func TestDescribeVaultFollowsVaultMode(t *testing.T) {
	paths := testPaths(t)
	file := filepath.Join(paths.ConfigDir, "vault.json")
	for mode, want := range map[string]string{
		"":         file + " (0600, not encrypted); OS credential store read only for older tokens",
		"file":     file + " (0600, not encrypted)",
		"keychain": "OS credential store (AGY_SWAP_VAULT=keychain)",
		"os":       "OS credential store (AGY_SWAP_VAULT=keychain)",
	} {
		t.Setenv("AGY_SWAP_VAULT", mode)
		if got := describeVault(NewAccountVault(paths)); got != want {
			t.Fatalf("AGY_SWAP_VAULT=%q: describeVault = %q, want %q", mode, got, want)
		}
	}
	if got := describeVault(fakeAccountVault{}); got != "custom vault" {
		t.Fatalf("fake vault = %q", got)
	}
}

func TestDoctorReportsWhereTokensLive(t *testing.T) {
	t.Setenv("AGY_SWAP_VAULT", "")
	paths := testPaths(t)
	var out, errOut bytes.Buffer
	a := &Application{Version: "test", In: strings.NewReader(""), Out: &out, Err: &errOut, paths: paths, store: NewStore(paths), credentials: NewCredentials(paths), vault: NewAccountVault(paths), p: makePalette(false)}
	a.Run(context.Background(), []string{"doctor", "--json"})
	var envelope struct {
		Data struct {
			Checks []doctorCheck `json:"checks"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatalf("doctor --json: %v\n%s", err, out.String())
	}
	for _, check := range envelope.Data.Checks {
		if check.Name == "vault" {
			if check.Status != "ok" || !strings.Contains(check.Message, "vault.json (0600, not encrypted)") {
				t.Fatalf("vault check = %+v", check)
			}
			return
		}
	}
	t.Fatalf("doctor has no vault check: %+v", envelope.Data.Checks)
}

func TestUserFacingCopyDoesNotPromiseTheOSVault(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	literal := regexp.MustCompile("\"[^\"\\n]*\"")
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range literal.FindAllString(string(data), -1) {
			if strings.Contains(text, "OS vault") || strings.Contains(text, "OS credential vault") {
				t.Errorf("%s: %s: saved tokens live in the vault chosen by AGY_SWAP_VAULT (vault.json by default)", name, text)
			}
		}
	}
	for _, action := range tuiActions(newTUIState(NewAccounts(), "")) {
		if action.ID == "migrate-vault" && action.Label != "Move tokens into the vault" {
			t.Fatalf("migrate-vault label = %q", action.Label)
		}
	}
}

func TestBackupExportReportsEnvelopeMarshalError(t *testing.T) {
	if _, err := encodeBackupEnvelope(map[string]any{"bad": make(chan int)}); err == nil {
		t.Fatal("marshal error was swallowed")
	}
	data, err := encodeBackupEnvelope(map[string]any{"ok": 1})
	if err != nil || !strings.Contains(string(data), "\"ok\": 1") {
		t.Fatalf("encodeBackupEnvelope = %q, %v", data, err)
	}
}

func TestTitleWordMatchesTheDeprecatedStringsTitle(t *testing.T) {
	for input, want := range map[string]string{
		"claude":         "Claude",
		"free-tier":      "Free-Tier",
		"g1-ultra-tier":  "G1-Ultra-Tier",
		"google ai pro":  "Google Ai Pro",
		"":               "",
		"already Title":  "Already Title",
		"snake_case one": "Snake_case One",
	} {
		if got := titleWord(input); got != want {
			t.Fatalf("titleWord(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPaletteTrueColor(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	t.Setenv("TERM", "xterm-256color")

	p := makePalette(true)
	// Brand orange #FF891A -> 255, 137, 26 (preserved for CLI warnings/accents)
	if want := "\x1b[38;2;255;137;26m"; p.Orange != want {
		t.Errorf("Orange = %q, want %q", p.Orange, want)
	}
	// Horizon v7 Antigravity Cobalt #5B9BFF -> 91, 155, 255
	if want := "\x1b[38;2;91;155;255m"; p.Cyan != want || p.Blue != want {
		t.Errorf("Cyan/Blue = %q/%q, want %q", p.Cyan, p.Blue, want)
	}
	// Horizon v7 Muted Sage #779C89 -> 119, 156, 137
	if want := "\x1b[38;2;119;156;137m"; p.Green != want {
		t.Errorf("Green = %q, want %q", p.Green, want)
	}
	// Horizon v7 Desaturated Amber #BFA373 -> 191, 163, 115
	if want := "\x1b[38;2;191;163;115m"; p.Yellow != want {
		t.Errorf("Yellow = %q, want %q", p.Yellow, want)
	}
	// Horizon v7 Muted Coral #BD7E7A -> 189, 126, 122
	if want := "\x1b[38;2;189;126;122m"; p.Red != want {
		t.Errorf("Red = %q, want %q", p.Red, want)
	}
}

func clearTrueColorEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"COLORTERM",
		"TERM_PROGRAM",
		"WT_SESSION",
		"KONSOLE_VERSION",
		"VTE_VERSION",
		"HC_TERMINAL_ID",
		"HC_TERMINAL_SOCKET",
		"AGY_SWAP_TRUECOLOR",
	} {
		t.Setenv(key, "")
	}
}

func TestPaletteFallback(t *testing.T) {
	clearTrueColorEnv(t)
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	p := makePalette(true)
	if want := "\x1b[38;5;208m"; p.Orange != want {
		t.Errorf("Fallback Orange = %q, want %q", p.Orange, want)
	}
}

func TestIsTrueColorSupportedMatrix(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{name: "colorterm truecolor", env: map[string]string{"TERM": "xterm-256color", "COLORTERM": "truecolor"}, want: true},
		{name: "colorterm 24bit", env: map[string]string{"TERM": "xterm-256color", "COLORTERM": "24bit"}, want: true},
		{name: "term xterm-direct", env: map[string]string{"TERM": "xterm-direct"}, want: true},
		{name: "term tmux-direct", env: map[string]string{"TERM": "tmux-direct"}, want: true},
		{name: "term wezterm", env: map[string]string{"TERM": "wezterm"}, want: true},
		{name: "term foot", env: map[string]string{"TERM": "foot"}, want: true},
		{name: "term_program iterm", env: map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "iTerm.app"}, want: true},
		{name: "term_program wezterm", env: map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "WezTerm"}, want: true},
		{name: "term_program ghostty", env: map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "ghostty"}, want: true},
		{name: "term_program vscode", env: map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "vscode"}, want: true},
		{name: "term_program warp", env: map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "WarpTerminal"}, want: true},
		{name: "wt_session", env: map[string]string{"TERM": "xterm-256color", "WT_SESSION": "1"}, want: true},
		{name: "konsole", env: map[string]string{"TERM": "xterm-256color", "KONSOLE_VERSION": "230800"}, want: true},
		{name: "vte modern", env: map[string]string{"TERM": "xterm-256color", "VTE_VERSION": "7400"}, want: true},
		{name: "herdr id", env: map[string]string{"TERM": "xterm-256color", "HC_TERMINAL_ID": "abc"}, want: true},
		{name: "override on", env: map[string]string{"TERM": "xterm-256color", "AGY_SWAP_TRUECOLOR": "1"}, want: true},
		{name: "bare xterm-256color", env: map[string]string{"TERM": "xterm-256color"}, want: false},
		{name: "apple terminal excluded", env: map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "Apple_Terminal"}, want: false},
		{name: "vte old", env: map[string]string{"TERM": "xterm-256color", "VTE_VERSION": "3200"}, want: false},
		{name: "override off beats colorterm", env: map[string]string{"TERM": "xterm-256color", "COLORTERM": "truecolor", "AGY_SWAP_TRUECOLOR": "0"}, want: false},
		{name: "no_color beats override", env: map[string]string{"TERM": "xterm-256color", "AGY_SWAP_TRUECOLOR": "1", "NO_COLOR": "1"}, want: false},
		{name: "dumb term", env: map[string]string{"TERM": "dumb", "COLORTERM": "truecolor"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearTrueColorEnv(t)
			t.Setenv("NO_COLOR", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if got := isTrueColorSupported(); got != tc.want {
				t.Fatalf("isTrueColorSupported() = %v, want %v (env=%v)", got, tc.want, tc.env)
			}
		})
	}
}

func TestPaletteNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	p := makePalette(true)
	if p.Orange != "" || p.Green != "" || p.Reset != "" {
		t.Errorf("NO_COLOR set but palette contains colors: %+v", p)
	}
}

func TestRenderFractionalBar(t *testing.T) {
	// 0% on 4-char bar: all empty blocks
	if got := renderFractionalBar(0.0, 4, "", "", ""); got != "░░░░" {
		t.Errorf("0%% = %q, want %q", got, "░░░░")
	}
	// 100% on 4-char bar: all full blocks
	if got := renderFractionalBar(1.0, 4, "", "", ""); got != "████" {
		t.Errorf("100%% = %q, want %q", got, "████")
	}
	// 50% on 4-char bar: 2 full, 2 empty
	if got := renderFractionalBar(0.5, 4, "", "", ""); got != "██░░" {
		t.Errorf("50%% = %q, want %q", got, "██░░")
	}
	// 43% on 6-char bar: 43% * 6 = 2.58 -> 2 full blocks (2.0), 0.58 remainder, 3 empty
	got := renderFractionalBar(0.43, 6, "", "", "")
	if len([]rune(got)) != 6 {
		t.Errorf("visible length of %q = %d, want 6", got, len([]rune(got)))
	}
}

func TestAccountRowSelection(t *testing.T) {
	app := &Application{p: makePalette(false)}
	view := tuiAccountView{name: "Alpha User", email: "alpha@example.invalid", selected: true}
	row := app.renderAccountRow(view, 40)
	if !strings.Contains(row, tuiSelectionBar) {
		t.Errorf("Selected row = %q, expected the selection bar", row)
	}
}

func TestTUIDisplayVersionDev(t *testing.T) {
	appDev := &Application{Version: "3.1.2", BuildID: "dev", p: makePalette(false)}
	linesDev := appDev.tuiTopLines(newTUIState(NewAccounts(), ""), 80)
	if !strings.Contains(strings.Join(linesDev, "\n"), "v"+appDev.Version+"-dev") {
		t.Fatalf("TUI header missing dev tag: %q", linesDev)
	}

	appRel := &Application{Version: "3.1.2", BuildID: "release-v3.1.2", p: makePalette(false)}
	linesRel := appRel.tuiTopLines(newTUIState(NewAccounts(), ""), 80)
	if !strings.Contains(strings.Join(linesRel, "\n"), "v"+appRel.Version) || strings.Contains(strings.Join(linesRel, "\n"), "v"+appRel.Version+"-") {
		t.Fatalf("TUI header should not have dev tag for release: %q", linesRel)
	}
}

func TestTUIAccountPartitioning(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user1@example.com", quotaAccount("user1@example.com", 0.9, 0.5, time.Now()))
	accounts.Set("user2@example.com", quotaAccount("user2@example.com", 0.8, 0.4, time.Now()))
	accounts.Set("user3@example.com", quotaAccount("user3@example.com", 0.7, 0.3, time.Now()))

	state := newTUIState(accounts, "")

	// Case 1: No errors -> all ready, 0 attention
	ready, attention := state.partitionedEmails()
	if len(ready) != 3 || len(attention) != 0 {
		t.Fatalf("expected 3 ready, 0 attention; got ready=%v attention=%v", ready, attention)
	}
	visible := state.visibleEmails()
	if len(visible) != 3 || visible[0] != "user1@example.com" {
		t.Fatalf("expected ordered visibleEmails=%v, got %v", accounts.Order, visible)
	}

	// Case 2: user2 has quotaError -> user2 moves to attention group
	state.quotaErrors["user2@example.com"] = "secret vault entry is unavailable"
	needs, reason := state.accountNeedsAttention("user2@example.com")
	if !needs || !strings.Contains(reason, "unavailable") {
		t.Fatalf("accountNeedsAttention(user2) = (%v, %q), want true and unavailable", needs, reason)
	}
	ready, attention = state.partitionedEmails()
	if len(ready) != 2 || len(attention) != 1 {
		t.Fatalf("expected 2 ready, 1 attention; got ready=%v attention=%v", ready, attention)
	}
	if attention[0] != "user2@example.com" {
		t.Fatalf("expected attention=[user2@example.com], got %v", attention)
	}

	// visibleEmails should have ready first, then attention
	visible = state.visibleEmails()
	expectedVisible := []string{"user1@example.com", "user3@example.com", "user2@example.com"}
	if len(visible) != 3 || visible[0] != expectedVisible[0] || visible[1] != expectedVisible[1] || visible[2] != expectedVisible[2] {
		t.Fatalf("expected visibleEmails=%v, got %v", expectedVisible, visible)
	}
}

func TestTUIAccountAttentionView(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("healthy@example.com", quotaAccount("healthy@example.com", 0.9, 0.5, time.Now()))
	accounts.Set("broken@example.com", quotaAccount("broken@example.com", 0.8, 0.4, time.Now()))

	state := newTUIState(accounts, "")
	state.quotaErrors["broken@example.com"] = "secret vault entry is unavailable"

	app := &Application{p: makePalette(false)}
	now := time.Now()

	healthyView := app.tuiAccountView(state, "healthy@example.com", now)
	if healthyView.needsAttention {
		t.Errorf("healthy account should not need attention")
	}
	if strings.Contains(app.tuiActiveMarker(healthyView), "⚠") {
		t.Errorf("healthy account marker should not be warning: %q", app.tuiActiveMarker(healthyView))
	}

	brokenView := app.tuiAccountView(state, "broken@example.com", now)
	if !brokenView.needsAttention {
		t.Fatalf("broken account should need attention")
	}
	if !strings.Contains(brokenView.health, "⚠") {
		t.Errorf("broken account health should have ⚠ override, got %q", brokenView.health)
	}
	if !strings.Contains(app.tuiActiveMarker(brokenView), "⚠") {
		t.Errorf("broken account marker should have ⚠, got %q", app.tuiActiveMarker(brokenView))
	}
}

func TestTUIGroupedSectionRendering(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("user1@example.com", quotaAccount("user1@example.com", 0.9, 0.5, time.Now()))
	accounts.Set("user2@example.com", quotaAccount("user2@example.com", 0.8, 0.4, time.Now()))

	app := &Application{p: makePalette(false)}
	state := newTUIState(accounts, "")

	// 1. Without errors: No section dividers should be present
	rowsClean := app.tuiAccountRowsFor(state, 60, 8, 2)
	cleanJoined := strings.Join(rowsClean, "\n")
	if strings.Contains(cleanJoined, "READY (") || strings.Contains(cleanJoined, "ATTENTION") {
		t.Fatalf("clean accounts should not render section headers: %s", cleanJoined)
	}

	// 2. With error on user2: Should render READY (1) and ATTENTION REQUIRED (1)
	state.quotaErrors["user2@example.com"] = "secret vault entry is unavailable"
	rowsGrouped := app.tuiAccountRowsFor(state, 60, 10, 2)
	groupedJoined := strings.Join(rowsGrouped, "\n")

	if !strings.Contains(groupedJoined, "READY (1)") {
		t.Fatalf("expected READY (1) section header in table:\n%s", groupedJoined)
	}
	if !strings.Contains(groupedJoined, "ATTENTION REQUIRED (1)") {
		t.Fatalf("expected ATTENTION REQUIRED (1) section header in table:\n%s", groupedJoined)
	}

	// The READY divider opens the list: no plain ─ rule row may stack above it.
	if len(rowsGrouped) < 1 || !strings.Contains(rowsGrouped[0], "READY (1)") {
		t.Fatalf("grouped list should open with the READY divider:\n%s", groupedJoined)
	}
	for i, row := range rowsGrouped {
		if strings.Contains(row, "─") && strings.Trim(row, "─ ") == "" {
			t.Fatalf("grouped table row %d is a bare rule stacked with section dividers:\n%s", i, groupedJoined)
		}
	}

	// Verify all rows strictly conform to width
	for i, row := range rowsGrouped {
		if visibleWidth(row) != 60 {
			t.Fatalf("row %d visibleWidth=%d, want 60: %q", i, visibleWidth(row), row)
		}
	}

	// 3. Stacked layout also renders section headers when attention accounts exist
	stackedGrouped := app.tuiAccountRows(state, 60, 12)
	stackedJoined := strings.Join(stackedGrouped, "\n")
	if !strings.Contains(stackedJoined, "READY (1)") || !strings.Contains(stackedJoined, "ATTENTION REQUIRED (1)") {
		t.Fatalf("expected stacked layout to contain section headers:\n%s", stackedJoined)
	}
	for i, row := range stackedGrouped {
		if visibleWidth(row) != 60 {
			t.Fatalf("stacked row %d visibleWidth=%d, want 60: %q", i, visibleWidth(row), row)
		}
	}
}

func TestTUIDetailAttentionGuidance(t *testing.T) {
	accounts := NewAccounts()
	accounts.Set("broken@example.com", quotaAccount("broken@example.com", 0.8, 0.4, time.Now()))

	state := newTUIState(accounts, "")
	state.selectedEmail = "broken@example.com"
	state.quotaErrors["broken@example.com"] = "secret vault entry is unavailable"

	app := &Application{p: makePalette(false)}
	rows := app.tuiDetailTableLines(state, 60, 10)
	joined := strings.Join(rows, "\n")

	if !strings.Contains(joined, "Needs Re-auth") {
		t.Fatalf("expected STATUS to reflect [Needs Re-auth], got:\n%s", joined)
	}
	if !strings.Contains(joined, "ACTION") || !strings.Contains(joined, "agy-swap add") {
		t.Fatalf("expected ACTION row with re-auth guidance, got:\n%s", joined)
	}
}

func TestStatuslineRenderDoesNotHangOnInteractiveTTY(t *testing.T) {
	f := newCLIFixture(t, "user@example.com")
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	defer func() { _ = pw.Close() }()

	f.a.In = pr
	f.a.stdinTTY = true

	done := make(chan int, 1)
	go func() {
		done <- f.a.cmdStatusline(context.Background(), extendedOptions{}, []string{"render"})
	}()

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("expected exit code 0, got %d (err: %s)", code, f.errOut.String())
		}
		if !strings.Contains(f.out.String(), "agy-swap") {
			t.Fatalf("expected statusline output containing agy-swap, got %q", f.out.String())
		}
	case <-time.After(250 * time.Millisecond):
		_ = pw.Close()
		t.Fatal("cmdStatusline hung waiting for EOF on interactive TTY stdin")
	}
}

func TestWriteKeyringBypassMarkerSkipsRedundantSyscallsWhenFresh(t *testing.T) {
	paths := testPaths(t)
	creds := NewCredentials(paths)
	creds.writeKeyringBypassMarker()

	marker := creds.keyringMarkerPath()
	wantTime := time.Now().Add(8 * 365 * 24 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(marker, wantTime, wantTime); err != nil {
		t.Fatalf("chtimes marker: %v", err)
	}

	creds.writeKeyringBypassMarker()
	info, err := os.Stat(marker)
	if err != nil {
		t.Fatalf("stat marker: %v", err)
	}
	if !info.ModTime().Equal(wantTime) {
		t.Fatalf("expected writeKeyringBypassMarker to skip Chtimes when marker mtime is already far in future (%v), got %v", wantTime, info.ModTime())
	}
}

func TestTUISwitchAccountSnapshotAndConcurrentActivityPoll(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.com", "beta@example.com")
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	snap := copyAccount(accounts.ByEmail["beta@example.com"])
	message, kind := f.a.tuiSwitchAccount(context.Background(), "beta@example.com", snap)
	if kind != "success" || !strings.Contains(message, "Switched to beta@example.com") {
		t.Fatalf("tuiSwitchAccount returned %q (%s)", message, kind)
	}

	path := filepath.Join(t.TempDir(), "cli.log")
	if err := os.WriteFile(path, []byte("start\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &tuiActivity{list: func() []string { return []string{path} }}
	now := time.Now().UTC()
	w.poll(now)
	w.markRead(now)
	if w.due(now.Add(time.Minute)) {
		t.Fatal("expected markRead to clear due state")
	}
}

func TestTUIRenderMemoizesVaultLookupsAcrossFrames(t *testing.T) {
	f := newCLIFixture(t)
	cv := &countingVault{AccountVault: f.a.vault}
	f.a.vault = cv

	accounts := NewAccounts()
	email := "memo@example.com"
	ref := accountSecretRef(email)
	tok := tokenBlob(t, email, true, "ref-memo", time.Now().Add(time.Hour))
	f.a.vault.Set(context.Background(), ref, tok)
	accounts.Set(email, Account{
		"email":      email,
		"name":       "Memo User",
		"secret_ref": ref,
		"token_hash": hashToken(tok),
	})

	state := newTUIState(accounts, tok)
	state.vault = cv
	state.selectedEmail = email

	for i := 0; i < 20; i++ {
		_ = f.a.tuiLines(state, 118, 30)
	}
	if got := atomic.LoadInt32(&cv.gets); got > 1 {
		t.Fatalf("expected at most 1 vault.Get call across 20 TUI frames for %s, got %d", email, got)
	}

	state.setAccounts(accounts)
	_ = f.a.tuiLines(state, 118, 30)
	if got := atomic.LoadInt32(&cv.gets); got != 2 {
		t.Fatalf("expected setAccounts to invalidate vault cache and trigger 1 fresh lookup (total 2), got %d", got)
	}
}

func TestCmdSwitchSkipsLogScanOnDirectSwitch(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.com", "beta@example.com")
	logPath := filepath.Join(f.paths.Home, ".gemini", "antigravity-cli", "cli.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	prefix := fmt.Sprintf("I%02d%02d %02d:%02d:%02d", int(now.Month()), now.Day(), now.Hour(), now.Minute(), now.Second())
	content := strings.Join([]string{
		prefix + " applyAuthResult: email=alpha@example.com",
		prefix + ` resolving model claude-sonnet-4`,
		prefix + ` label = "Claude Sonnet 4"`,
		prefix + " RESOURCE_EXHAUSTED Resets in 1h",
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := f.run("", "switch", "2"); code != 0 {
		t.Fatalf("switch 2 failed with code %d: %s", code, f.errOut.String())
	}
	if _, err := os.Stat(f.paths.LogCache); !os.IsNotExist(err) {
		t.Fatalf("expected direct switch not to scan logs or create %s, got err=%v", f.paths.LogCache, err)
	}
}

func TestCopyAccountDeepCopiesNestedMapsAndSlices(t *testing.T) {
	orig := Account{
		"email": "deep@example.com",
		"quota_limits": map[string]any{
			"gemini": map[string]any{"family": "gemini", "reset_at": "2030-01-01T00:00:00Z"},
		},
		"quota_snapshot": map[string]any{
			"groups": []any{
				map[string]any{"id": "gemini", "name": "Gemini"},
			},
		},
		"tags": []string{"prod", "team"},
	}
	cloned := copyAccount(orig)

	clonedLimits := getMap(getMap(cloned["quota_limits"])["gemini"])
	clonedLimits["family"] = "mutated"
	origLimits := getMap(getMap(orig["quota_limits"])["gemini"])
	if getString(origLimits, "family") != "gemini" {
		t.Fatalf("mutating cloned quota_limits mutated orig: %#v", origLimits)
	}

	clonedGroup := getMap(getSlice(getMap(cloned["quota_snapshot"])["groups"])[0])
	clonedGroup["name"] = "Mutated Group"
	origGroup := getMap(getSlice(getMap(orig["quota_snapshot"])["groups"])[0])
	if getString(origGroup, "name") != "Gemini" {
		t.Fatalf("mutating cloned quota_snapshot group mutated orig: %#v", origGroup)
	}

	clonedTags := cloned["tags"].([]string)
	clonedTags[0] = "changed"
	if orig["tags"].([]string)[0] != "prod" {
		t.Fatalf("mutating cloned tags slice mutated orig: %#v", orig["tags"])
	}
}

func TestDemoModeBlocksDirectKeyShortcuts(t *testing.T) {
	a, state := listApp()
	a.demo = true
	var notices int
	c := &tuiController{
		app:        a,
		state:      state,
		ctx:        context.Background,
		demoNotice: func() { notices++; state.message, state.messageType = errDemoUnavailable.Error(), "info" },
		finish:     func() {},
	}

	state.view = tuiViewDashboard
	c.handleKeyEvent("w", "w", func() {})
	if notices != 1 || state.message != errDemoUnavailable.Error() {
		t.Fatalf("expected 'w' in demo mode to trigger demoNotice, got notices=%d msg=%q", notices, state.message)
	}

	c.handleKeyEvent("u", "u", func() {})
	if notices != 2 || state.dialog != nil {
		t.Fatalf("expected 'u' in demo mode to trigger demoNotice without opening dialog, got notices=%d dialog=%#v", notices, state.dialog)
	}

	state.view = tuiViewSettings
	c.handleKeyEvent("f", "f", func() {})
	if notices != 3 || state.form != nil {
		t.Fatalf("expected 'f' in Settings view in demo mode to trigger demoNotice, got notices=%d form=%#v", notices, state.form)
	}

	c.handleKeyEvent("t", "t", func() {})
	if notices != 4 || state.form != nil {
		t.Fatalf("expected 't' in Settings view in demo mode to trigger demoNotice, got notices=%d form=%#v", notices, state.form)
	}

	state.view = tuiViewBackup
	for i, k := range []string{"v", "x", "i", "e"} {
		c.handleKeyEvent(k, k, func() {})
		if notices != 5+i || state.form != nil {
			t.Fatalf("expected %q in Backup view in demo mode to trigger demoNotice, got notices=%d form=%#v", k, notices, state.form)
		}
	}
}

func TestCopyAccountsIsolatesConcurrentActiveEmailResolution(t *testing.T) {
	f := newCLIFixture(t)
	tok := tokenBlob(t, "", true, "refresh-1", time.Now().Add(time.Hour))
	ref := accountSecretRef("race@example.com")
	f.a.vault.Set(context.Background(), ref, tok)
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	accounts.Set("race@example.com", Account{
		"email":      "race@example.com",
		"name":       "Race User",
		"secret_ref": ref,
	})
	if err := f.a.store.Save(accounts); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	snapshot := copyAccounts(accounts)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 20 {
			_ = f.a.activeEmail(context.Background(), snapshot, tok)
		}
	}()
	for range 20 {
		for _, email := range accounts.Order {
			_ = getString(accounts.ByEmail[email], "token_hash")
			_ = getString(accounts.ByEmail[email], "email")
		}
	}
	<-done
}
