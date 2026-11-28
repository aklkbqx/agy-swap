package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAutoSwapMultiTerminalStaleSessionDoesNotTripRapidCircuit(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()
	// acct-a is the stale session account on Terminal B, even if its stale cached snapshot still claims 95%.
	accs.Set("acct-a@example.invalid", seedFamilyQuotaAccount("acct-a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now))
	// acct-b was just activated by Terminal A 15s ago, and is now at 10% (< SwitchInPct=25) so adopt declines it.
	accs.Set("acct-b@example.invalid", seedFamilyQuotaAccount("acct-b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 10, 10, now))
	// acct-c is the healthy backup.
	accs.Set("acct-c@example.invalid", seedFamilyQuotaAccount("acct-c@example.invalid", "g1-ultra-tier", "Google AI Ultra", 70, 70, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.MinDwellSeconds = 300
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if !a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["acct-b@example.invalid"], "token_data"), "acct-b@example.invalid") {
		t.Fatal("failed to activate acct-b")
	}
	a.saveAutoSwapState(AutoSwapState{
		LastSwapAt:     isoTime(now),
		LastSwapEmail:  "acct-b@example.invalid",
		SwapTimestamps: []string{isoTime(now)},
	})

	// Terminal B (still running stale acct-a) hits 429 15s after Terminal A switched to acct-b.
	// It must NOT trip the rapidPostSwap429 circuit breaker on acct-b; it should enter normal dwell_wait.
	res := a.resolveOrAttemptAutoSwap(context.Background(), "acct-a@example.invalid", "", "gemini", now.Add(15*time.Second))
	if res.Status == "circuit_open" || a.loadAutoSwapState().CircuitOpen {
		t.Fatalf("stale session 429 must not trip rapid-429 circuit breaker: res=%+v state=%+v", res, a.loadAutoSwapState())
	}
	if res.Status != "dwell_wait" {
		t.Fatalf("expected dwell_wait when adopt declines low diskActive within dwell, got %+v", res)
	}

	// Once dwell expires, fallback swap must exclude the just-exhausted sessionEmail (acct-a) and pick acct-c.
	res2 := a.resolveOrAttemptAutoSwap(context.Background(), "acct-a@example.invalid", "", "gemini", now.Add(10*time.Minute))
	if !res2.Swapped || res2.TargetEmail != "acct-c@example.invalid" {
		t.Fatalf("expected swap to acct-c@example.invalid (excluding acct-a), got %+v", res2)
	}
}

func TestAutoSwapLastSwapAtReflectsPostSwapCompletion(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(_ context.Context, _ time.Duration) {
		time.Sleep(25 * time.Millisecond)
	}
	defer func() { autoSwapPaceSleep = origSleep }()

	a, _, _ := newPhaseTestApp(t)
	baseNow := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	accs := NewAccounts()
	accs.Set("active@example.invalid", seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 1, 1, baseNow))
	accs.Set("backup@example.invalid", seedFamilyQuotaAccount("backup@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, baseNow))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	res := a.attemptGuardrailedAutoSwap(context.Background(), "active@example.invalid", "", "gemini", baseNow)
	if !res.Swapped || res.TargetEmail != "backup@example.invalid" {
		t.Fatalf("expected swap to backup@example.invalid, got %+v", res)
	}
	state := a.loadAutoSwapState()
	lastAt, err := parseUTC(state.LastSwapAt)
	if err != nil {
		t.Fatalf("parse LastSwapAt %q failed: %v", state.LastSwapAt, err)
	}
	if !lastAt.After(baseNow) || lastAt.Sub(baseNow) >= 2*time.Second {
		t.Fatalf("expected LastSwapAt to reflect post-swap completion just after baseNow (%s), got %s", isoTime(baseNow), state.LastSwapAt)
	}
}

func TestAutoSwapCLIStatusIncludesSessionsAndLatestHandoff(t *testing.T) {
	a, out, errOut := newPhaseTestApp(t)
	handoffDir := filepath.Join(a.paths.Home, ".gemini", "agy-swap", "handoffs")
	if err := os.MkdirAll(handoffDir, 0o700); err != nil {
		t.Fatal(err)
	}
	handoffPath := filepath.Join(handoffDir, "handoff-demo-1795870630000000000.md")
	if err := os.WriteFile(handoffPath, []byte(strings.Repeat("H", 512)), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := a.Run(context.Background(), []string{"auto-swap", "status", "--json"}); code != 0 {
		t.Fatalf("auto-swap status --json failed: code=%d err=%s", code, errOut.String())
	}
	var statusEnv struct {
		OK   bool           `json:"ok"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &statusEnv); err != nil {
		t.Fatalf("unmarshal auto-swap status JSON failed: %v\nraw=%s", err, out.String())
	}
	for _, key := range []string{"handoff_max_bytes", "max_wait_seconds", "active_sessions", "supervised_sessions", "latest_handoff"} {
		if _, ok := statusEnv.Data[key]; !ok {
			t.Fatalf("auto-swap status JSON missing %q: %+v", key, statusEnv.Data)
		}
	}
	latest := getMap(statusEnv.Data["latest_handoff"])
	if got := getString(latest, "file"); got != "handoff-demo-1795870630000000000.md" {
		t.Fatalf("latest_handoff.file = %q, want handoff-demo-1795870630000000000.md", got)
	}

	out.Reset()
	errOut.Reset()
	if code := a.Run(context.Background(), []string{"auto-swap", "status"}); code != 0 {
		t.Fatalf("auto-swap status text failed: code=%d err=%s", code, errOut.String())
	}
	textStatus := out.String()
	if !strings.Contains(textStatus, "Handoff:") || !strings.Contains(textStatus, "Sessions:") {
		t.Fatalf("expected Handoff: and Sessions: in status output:\n%s", textStatus)
	}

	out.Reset()
	errOut.Reset()
	if code := a.Run(context.Background(), []string{"auto-swap", "sessions", "--json"}); code != 0 {
		t.Fatalf("auto-swap sessions --json failed: code=%d err=%s", code, errOut.String())
	}
	var sessionsEnv struct {
		OK   bool           `json:"ok"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &sessionsEnv); err != nil {
		t.Fatalf("unmarshal auto-swap sessions JSON failed: %v\nraw=%s", err, out.String())
	}
	for _, key := range []string{"sessions", "count", "auto_count"} {
		if _, ok := sessionsEnv.Data[key]; !ok {
			t.Fatalf("auto-swap sessions JSON missing %q: %+v", key, sessionsEnv.Data)
		}
	}

	out.Reset()
	errOut.Reset()
	if code := a.Run(context.Background(), []string{"auto-swap", "sessions"}); code != 0 {
		t.Fatalf("auto-swap sessions text failed: code=%d err=%s", code, errOut.String())
	}
}

func TestLogScannerSkipsOldDeadCLISwapLogsButKeepsRecentOrAlive(t *testing.T) {
	home := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	liveOld := filepath.Join(logDir, fmt.Sprintf("cli-swap-%d-0-1.log", os.Getpid()))
	deadRecent := filepath.Join(logDir, "cli-swap-999999-0-2.log")
	deadOld := filepath.Join(logDir, "cli-swap-999998-0-3.log")

	for _, p := range []string{liveOld, deadRecent, deadOld} {
		if err := os.WriteFile(p, []byte("log\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chtimes(liveOld, now.Add(-4*time.Hour), now.Add(-4*time.Hour))
	_ = os.Chtimes(deadRecent, now.Add(-30*time.Minute), now.Add(-30*time.Minute))
	_ = os.Chtimes(deadOld, now.Add(-4*time.Hour), now.Add(-4*time.Hour))

	scanner := NewLogScanner(Paths{Home: home})
	found := scanner.discover()
	seen := map[string]bool{}
	for _, cand := range found {
		seen[filepath.Clean(cand.path)] = true
	}
	if !seen[filepath.Clean(liveOld)] {
		t.Fatalf("expected live PID cli-swap log %q to be kept even at 4h age", liveOld)
	}
	if !seen[filepath.Clean(deadRecent)] {
		t.Fatalf("expected recent dead cli-swap log %q (30m) to be kept", deadRecent)
	}
	if seen[filepath.Clean(deadOld)] {
		t.Fatalf("expected old dead cli-swap log %q (4h) to be skipped", deadOld)
	}
}
