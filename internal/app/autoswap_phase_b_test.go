package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPhaseBCircuitBreakerPerAccountAndPoolReset(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	t.Run("A->B->A allowed after real pool reset", func(t *testing.T) {
		var st AutoSwapState
		if reason, tripped := st.recordSwapTransitionAndCheckPingPong("a@example.invalid", "b@example.invalid", "quota", 900, now); tripped {
			t.Fatalf("first swap should not trip: %q", reason)
		}
		accA := seedDualWindowPoolAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 100, now.Add(5*time.Minute), 100, now.Add(5*24*time.Hour), now.Add(6*time.Minute))
		reason, tripped := st.recordSwapTransitionAndCheckPingPongWithReset(
			"b@example.invalid", "a@example.invalid", "quota", 900, now.Add(10*time.Minute),
			func(prevAt time.Time) bool {
				return accountHadPoolResetSince(accA, "gemini", prevAt, now.Add(10*time.Minute))
			},
		)
		if tripped || st.CircuitOpen {
			t.Fatalf("A->B->A after real pool reset must not trip: tripped=%v reason=%q", tripped, reason)
		}
	})

	t.Run("recordZeroProgressSwapForAccount scopes per-account without global CircuitOpen", func(t *testing.T) {
		var st AutoSwapState
		if st.recordZeroProgressSwapForAccount("a@example.invalid", 0, 20*time.Second, false, now) {
			t.Fatal("must not trip global CircuitOpen")
		}
		if st.recordZeroProgressSwapForAccount("b@example.invalid", 0, 20*time.Second, false, now.Add(10*time.Second)) {
			t.Fatal("two different accounts failing <90s must not trip global CircuitOpen")
		}
		if st.CircuitOpen {
			t.Fatal("global CircuitOpen must remain false")
		}
		// Second failure on same account after zeroProgressMinChildLifetime sets per-account cooldown.
		if st.recordZeroProgressSwapForAccount("a@example.invalid", 0, 20*time.Second, false, now.Add(100*time.Second)) {
			t.Fatal("per-account zero-progress limit must not trip global CircuitOpen")
		}
		if st.accountCooldownRemaining("a@example.invalid", now.Add(110*time.Second)) <= 0 {
			t.Fatal("expected per-account cooldown for a@example.invalid after 2 zero-progress failures")
		}
		if st.accountCooldownRemaining("b@example.invalid", now.Add(110*time.Second)) != 0 {
			t.Fatal("b@example.invalid should not be cooled down after 1 failure")
		}
	})
}

func TestPhaseBRetriedRateLimitEscalatesToSwap(t *testing.T) {
	gate := newRetriedErrorGate()
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	line := `E1205 10:00:00.000000 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): MODEL_CAPACITY_EXHAUSTED`

	info, ended := supervisorTriggerForLine(line, true)
	if info.Class != agyErrClassRateLimit || ended {
		t.Fatalf("supervisorTriggerForLine = (%+v, ended=%v), want rate_limit/false", info, ended)
	}
	if gate.admitRateLimit(now) || gate.admitRateLimit(now.Add(10*time.Second)) {
		t.Fatal("retried rate-limit gate should not fire before 3rd hit")
	}
	if !gate.admitRateLimit(now.Add(20 * time.Second)) {
		t.Fatal("retried rate-limit gate should fire on 3rd hit within 2m")
	}
	info.Class = agyErrClassQuota
	if step := decideRecovery(info.Class, recoveryHistory{}, now.Add(20*time.Second)); step != recoverySwitch {
		t.Fatalf("escalated rate_limit -> quota decideRecovery = %q, want %q", step, recoverySwitch)
	}
}

func TestPhaseBManualSwitchTTLAndReadOnlyFeasibility(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	st := AutoSwapState{
		LastManualSwitchEmail: "a@example.invalid",
		LastManualSwitchAt:    isoTime(now),
	}
	if !isManualSwitchActiveOnDiskAt(st, "a@example.invalid", now.Add(5*time.Minute)) {
		t.Fatal("manual switch should be active within TTL")
	}
	if isManualSwitchActiveOnDiskAt(st, "a@example.invalid", now.Add(manualSwitchLockTTL)) {
		t.Fatal("manual switch should expire after manualSwitchLockTTL")
	}

	// Read-only feasibility check must never persist CircuitOpen=true.
	a, _, _ := newPhaseTestApp(t)
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 0, now))
	bAcc := seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 0, now)
	bAcc["eligibility"] = map[string]any{"state": "suspended", "reason": "TOS_VIOLATION"}
	accs.Set("b@example.invalid", bAcc)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.HaltOnTosViolation = true
	dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
	if dec.Status != "circuit_open" {
		t.Fatalf("expected circuit_open decision for suspended candidate, got %+v", dec)
	}
	if a.loadAutoSwapState().CircuitOpen {
		t.Fatal("read-only feasibility check must not trip persisted CircuitOpen")
	}
}

func TestPhaseBQuotaCacheBackoffFastPathAndSingleflight(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	bo := now.Add(5 * time.Minute)
	if err := a.store.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"a@example.invalid": {BackoffUntil: &bo},
	}); err != nil {
		t.Fatal(err)
	}
	got := a.store.LoadQuotaCacheBackoffs()
	if !got["a@example.invalid"].Equal(bo.Truncate(time.Second)) && got["a@example.invalid"].Sub(bo).Abs() > time.Second {
		t.Fatalf("LoadQuotaCacheBackoffs = %v, want %v", got["a@example.invalid"], bo)
	}
}

func TestPhaseBLogScannerMultiStreamAndQuotaMarkers(t *testing.T) {
	home := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDir, "session.log")
	ts1 := time.Now().Add(-2 * time.Second).Format("0102 15:04:05.000000")
	ts2 := time.Now().Add(-1 * time.Second).Format("0102 15:04:05.000000")
	content := strings.Join([]string{
		`I` + ts1 + ` 1 auth.go:10] applyAuthResult: email=a@example.invalid`,
		`I` + ts1 + ` 1 model.go:20] resolving model MODEL_PLACEHOLDER_M535`,
		`I` + ts1 + ` 1 model.go:30] label="Orchestrator (Neon)"`,
		`I` + ts1 + ` 1 conv.go:40] Sending user message to conversation conv-1`,
		`I` + ts1 + ` 1 conv.go:40] Sending user message to conversation conv-2`,
		`I` + ts1 + ` 1 stream.go:50] streamGenerateContent ResponseID: resp-2`,
		`I` + ts1 + ` 1 stream.go:60] stream completed for conv-2`,
		`E` + ts2 + ` 1 errorreport.go:282] Quota exceeded. Resets in 4h`,
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	paths := Paths{Home: home, ConfigDir: t.TempDir(), LogCache: filepath.Join(home, "log-cache.json")}
	scanner := NewLogScanner(paths)
	limits, evidence, err := scanner.Scan()
	if err != nil {
		t.Fatalf("Scan failed: %v", err)
	}
	if len(limits["a@example.invalid"]) == 0 {
		t.Fatalf("expected quota exceeded line with Resets in 4h to be recorded, got limits=%+v", limits)
	}
	if len(evidence["a@example.invalid"]) == 0 {
		t.Fatalf("expected evidence for a@example.invalid with >1 concurrent stream, got %+v", evidence)
	}
}

func TestPhaseBOAuthErrorBodyAndLocalClockExpiry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`))
			return
		}
		// Skewed Date header 2 hours in the past.
		w.Header().Set("Date", time.Now().UTC().Add(-2*time.Hour).Format(http.TimeFormat))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new-tok","expires_in":3600}`))
	}))
	defer srv.Close()

	h := NewHTTPService(io.Discard)
	h.client = srv.Client()
	h.oauthURL = srv.URL + "/fail"
	tok := encodeTestToken("old-access", "refresh-1", time.Now().UTC().Add(-time.Hour))
	_, _, err := h.accessTokenData(context.Background(), tok)
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("expected non-2xx OAuth error body to preserve invalid_grant, got %v", err)
	}

	h.oauthURL = srv.URL + "/ok"
	access, updatedTok, err := h.accessTokenData(context.Background(), tok)
	if err != nil || access != "new-tok" {
		t.Fatalf("refresh failed: access=%q err=%v", access, err)
	}
	inner := tokenObject(decodeToken(updatedTok))
	expiry, ok := tokenExpiry(inner)
	if !ok || time.Until(expiry) < 50*time.Minute {
		t.Fatalf("expected local-clock expiry ~1h from now, got %v (until=%v)", expiry, time.Until(expiry))
	}
}

func TestPhaseBBackupExportStdoutJSONAndWorktreeChunking(t *testing.T) {
	a, out, _ := newPhaseTestApp(t)
	code := a.cmdBackup(context.Background(), extendedOptions{JSON: true}, []string{"export", "-"})
	if code != 0 {
		t.Fatalf("cmdBackup export - --json exited %d: %s", code, out.String())
	}
	var env map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &env); err != nil {
		t.Fatalf("expected valid JSON envelope, got %q: %v", out.String(), err)
	}
	if env["ok"] != true {
		t.Fatalf("expected ok=true in JSON envelope, got %+v", env)
	}

	chunks := chunkGitPathArgs([]string{"a.go", "b.go", "c.go", "d.go", "e.go"}, 2, 100)
	if len(chunks) != 3 {
		t.Fatalf("expected 3 chunks, got %d (%+v)", len(chunks), chunks)
	}
}

func encodeTestToken(access, refresh string, expiry time.Time) string {
	payload := map[string]any{
		"token": map[string]any{
			"access_token":  access,
			"refresh_token": refresh,
			"expiry":        isoTime(expiry),
		},
	}
	b, _ := json.Marshal(payload)
	return "go-keyring-base64:" + base64.StdEncoding.EncodeToString(b)
}
