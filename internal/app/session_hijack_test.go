package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseApplyAuthResultEmail(t *testing.T) {
	cases := []struct {
		line string
		want string
	}{
		{"I1128 13:10:43.773348 577 server_oauth.go:221] applyAuthResult: email=User@Example.COM, authMethod=consumer", "user@example.com"},
		{`applyAuthResult: email="alpha@example.com"`, "alpha@example.com"},
		{"applyAuthResult: email=<none>", ""},
		{"applyAuthResult: email=, authMethod=consumer", ""},
		{"unrelated log line email=user@example.com", ""},
	}
	for _, tc := range cases {
		if got := parseApplyAuthResultEmail(tc.line); got != tc.want {
			t.Fatalf("parseApplyAuthResultEmail(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}

func TestResolveOrAttemptAutoSwapForHijackedAndUnsavedDisk(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	ctx := context.Background()

	setup := func(t *testing.T, pctA, pctB, pctC float64) (*Application, time.Time, *Accounts) {
		t.Helper()
		a, _, _ := newPhaseTestApp(t)
		now := time.Now().UTC().Truncate(time.Second)
		accs := NewAccounts()
		accs.Set("acct-a@example.invalid", seedFamilyQuotaAccount("acct-a@example.invalid", "g1-ultra-tier", "Google AI Ultra", pctA, pctA, now))
		accs.Set("acct-b@example.invalid", seedFamilyQuotaAccount("acct-b@example.invalid", "g1-ultra-tier", "Google AI Ultra", pctB, pctB, now))
		accs.Set("acct-c@example.invalid", seedFamilyQuotaAccount("acct-c@example.invalid", "g1-ultra-tier", "Google AI Ultra", pctC, pctC, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.MinDwellSeconds = 900
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		return a, now, accs
	}

	t.Run("restores healthy LastSwapEmail when disk is hijacked to unsaved account within dwell", func(t *testing.T) {
		a, now, accs := setup(t, 5, 85, 70)
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:     isoTime(now),
			LastSwapEmail:  "acct-b@example.invalid",
			SwapTimestamps: []string{isoTime(now)},
		})
		unsavedRaw := sampleRawDiskTokenWithRefresh("at-deleted", "rt-deleted", now.Add(time.Hour))
		if err := os.MkdirAll(filepath.Dir(a.paths.OAuthToken), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.paths.OAuthToken, unsavedRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = atomicWriteJSON(a.paths.GoogleAccounts, map[string]any{"active": "deleted@example.invalid", "old": []any{}})

		res := a.resolveOrAttemptAutoSwapFor(ctx, "acct-a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now.Add(15*time.Second))
		if !res.Swapped || !res.Adopted || res.TargetEmail != "acct-b@example.invalid" {
			t.Fatalf("expected immediate restore of healthy LastSwapEmail acct-b, got %+v", res)
		}
		wantTok := getString(accs.ByEmail["acct-b@example.invalid"], "token_data")
		if gotTok := a.credentials.Current(ctx); !tokensMatchCredential(gotTok, wantTok) {
			t.Fatalf("disk token was not restored to acct-b: got %q", gotTok)
		}
		if st := a.loadAutoSwapState(); len(st.SwapTimestamps) != 1 {
			t.Fatalf("restoring LastSwapEmail must not burn swap budget, got %v", st.SwapTimestamps)
		}
	})

	t.Run("swaps off unsaved hintless disk token without dwell wait when LastSwapEmail is unhealthy", func(t *testing.T) {
		a, now, _ := setup(t, 5, 10, 80)
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:     isoTime(now),
			LastSwapEmail:  "acct-b@example.invalid",
			SwapTimestamps: []string{isoTime(now)},
		})
		unsavedRaw := sampleRawDiskTokenWithRefresh("at-unknown", "rt-unknown", now.Add(time.Hour))
		if err := os.MkdirAll(filepath.Dir(a.paths.OAuthToken), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.paths.OAuthToken, unsavedRaw, 0o600); err != nil {
			t.Fatal(err)
		}

		res := a.resolveOrAttemptAutoSwapFor(ctx, "acct-b@example.invalid", "", autoSwapNeed{Family: "gemini"}, now.Add(15*time.Second))
		if !res.Swapped || res.TargetEmail != "acct-c@example.invalid" {
			t.Fatalf("expected immediate swap off unsaved disk token to acct-c, got %+v", res)
		}
		if st := a.loadAutoSwapState(); st.CircuitOpen {
			t.Fatalf("unsaved hijack must not trip rapid-429 circuit breaker: %+v", st)
		}
	})

	t.Run("swaps off hijacked saved disk account without dwell wait", func(t *testing.T) {
		a, now, accs := setup(t, 5, 10, 80)
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:     isoTime(now),
			LastSwapEmail:  "acct-b@example.invalid",
			SwapTimestamps: []string{isoTime(now)},
		})
		_ = a.credentials.ApplyWithoutReload(ctx, getString(accs.ByEmail["acct-a@example.invalid"], "token_data"), "acct-a@example.invalid")

		res := a.resolveOrAttemptAutoSwapFor(ctx, "acct-b@example.invalid", "", autoSwapNeed{Family: "gemini"}, now.Add(15*time.Second))
		if !res.Swapped || res.TargetEmail != "acct-c@example.invalid" {
			t.Fatalf("expected immediate swap off hijacked acct-a to acct-c, got %+v", res)
		}
	})
}

func TestActiveSessionMovedOffRequiresAdoptableSavedAccount(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	origWait, origNow := autoSwapWaitSleep, autoSwapNow
	defer func() { autoSwapWaitSleep, autoSwapNow = origWait, origNow }()

	ctx := context.Background()
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC().Truncate(time.Second)
	var fakeNow atomic.Int64
	fakeNow.Store(now.UnixNano())
	autoSwapNow = func() time.Time { return time.Unix(0, fakeNow.Load()).UTC() }

	accs := NewAccounts()
	accs.Set("a@example.invalid", seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 1, 1, now))
	accs.Set("low@example.invalid", seedFamilyQuotaAccount("low@example.invalid", "g1-ultra-tier", "Google AI Ultra", 4, 4, now))
	accs.Set("mid@example.invalid", seedFamilyQuotaAccount("mid@example.invalid", "g1-ultra-tier", "Google AI Ultra", 10, 10, now))
	accs.Set("healthy@example.invalid", seedFamilyQuotaAccount("healthy@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.MinDwellSeconds = 300
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	// 1. Unsaved account on disk must NOT trigger early wakeup.
	if err := os.MkdirAll(filepath.Dir(a.paths.OAuthToken), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.paths.OAuthToken, sampleRawDiskTokenWithRefresh("at-unsaved", "rt-unsaved", now.Add(time.Hour)), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = atomicWriteJSON(a.paths.GoogleAccounts, map[string]any{"active": "unsaved@example.invalid", "old": []any{}})
	if a.activeSessionMovedOffFor(ctx, settings, "a@example.invalid", autoSwapNeed{Family: "gemini"}) {
		t.Fatal("unsaved account must not trigger activeSessionMovedOff early wakeup")
	}

	// 2. Saved account at/below SwitchOutPct (4%) must NOT trigger early wakeup.
	_ = a.credentials.ApplyWithoutReload(ctx, getString(accs.ByEmail["low@example.invalid"], "token_data"), "low@example.invalid")
	if a.activeSessionMovedOffFor(ctx, settings, "a@example.invalid", autoSwapNeed{Family: "gemini"}) {
		t.Fatal("low-quota account at/below switch_out_pct must not trigger activeSessionMovedOff early wakeup")
	}

	// 2b. Non-hijacked saved account above SwitchOutPct (10% > 5%, < 25%) DOES trigger early wakeup/adoption.
	_ = a.credentials.ApplyWithoutReload(ctx, getString(accs.ByEmail["mid@example.invalid"], "token_data"), "mid@example.invalid")
	if !a.activeSessionMovedOffFor(ctx, settings, "a@example.invalid", autoSwapNeed{Family: "gemini"}) {
		t.Fatal("saved disk-active account above switch_out_pct (10%) must trigger activeSessionMovedOff early wakeup")
	}

	// 3. Saved adoptable healthy account DOES trigger early wakeup.
	_ = a.credentials.ApplyWithoutReload(ctx, getString(accs.ByEmail["healthy@example.invalid"], "token_data"), "healthy@example.invalid")
	if !a.activeSessionMovedOffFor(ctx, settings, "a@example.invalid", autoSwapNeed{Family: "gemini"}) {
		t.Fatal("healthy adoptable saved account must trigger activeSessionMovedOff early wakeup")
	}

	// 4. Verify awaitAutoSwapTarget stays in dwell wait when unsaved account appears, only waking when healthy saved account appears.
	_ = a.credentials.ApplyWithoutReload(ctx, getString(accs.ByEmail["low@example.invalid"], "token_data"), "low@example.invalid")
	a.saveAutoSwapState(AutoSwapState{
		LastSwapAt:    isoTime(now.Add(-285 * time.Second)),
		LastSwapEmail: "low@example.invalid",
	})
	var ticks atomic.Int32
	autoSwapWaitSleep = func(_ context.Context, d time.Duration) {
		fakeNow.Add(int64(d))
		if ticks.Add(1) == 1 {
			_ = os.WriteFile(a.paths.OAuthToken, sampleRawDiskTokenWithRefresh("at-unsaved2", "rt-unsaved2", now.Add(time.Hour)), 0o600)
			_ = atomicWriteJSON(a.paths.GoogleAccounts, map[string]any{"active": "unsaved2@example.invalid", "old": []any{}})
		}
	}
	s := &runNowSession{settings: settings, ui: newAutoSwapTransitionUI(a.Err, false)}
	out, cancelled := a.awaitAutoSwapTarget(ctx, s, "a@example.invalid", autoSwapNeed{Family: "gemini"})
	if cancelled || !out.Swapped || out.TargetEmail != "healthy@example.invalid" {
		t.Fatalf("awaitAutoSwapTarget = (%+v, cancelled=%v), want healthy@example.invalid", out, cancelled)
	}
	if ticks.Load() < 3 {
		t.Fatalf("expected dwell wait not to wake early on unsaved account; ticks=%d", ticks.Load())
	}
}

func TestPopulateSupervisedSessionsEmailAndStaleAndRender(t *testing.T) {
	a, out, errOut := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()
	accs.Set("alpha@example.com", seedFamilyQuotaAccount("alpha@example.com", "g1-ultra-tier", "Google AI Ultra", 90, 90, now))
	accs.Set("beta@example.com", seedFamilyQuotaAccount("beta@example.com", "g1-ultra-tier", "Google AI Ultra", 80, 80, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["alpha@example.com"], "token_data"), "alpha@example.com")

	tmp := t.TempDir()
	log1 := filepath.Join(tmp, "cli-swap-100-0-1.log")
	log2 := filepath.Join(tmp, "cli-swap-200-1-2.log")
	log3 := filepath.Join(tmp, "cli-swap-300-0-3.log")
	_ = os.WriteFile(log1, []byte("I1128 13:10:43.773348 1 server_oauth.go:221] applyAuthResult: email=alpha@example.com\n"), 0o600)
	_ = os.WriteFile(log2, []byte("I1128 13:10:43.773348 1 server_oauth.go:221] applyAuthResult: email=beta@example.com\n"), 0o600)
	_ = os.WriteFile(log3, []byte("I1128 13:10:43.773348 1 server_oauth.go:221] applyAuthResult: email=deleted@example.com\n"), 0o600)

	psLines := strings.Join([]string{
		"  101     1 ttys001  Sat Nov 28 20:00:00 2026     /usr/local/libexec/agy --log-file " + log1,
		"  201     1 ttys002  Sat Nov 28 20:05:00 2026     /usr/local/libexec/agy --log-file " + log2,
		"  301     1 ttys003  Sat Nov 28 20:10:00 2026     /usr/local/libexec/agy --log-file " + log3,
	}, "\n")
	sessions := parseSupervisedSessions(psLines, map[int]string{101: "/work/a", 201: "/work/b", 301: "/work/c"})
	populateSupervisedSessionStatus(a.paths.Home, sessions)

	byPID := map[int]SupervisedSession{}
	for _, s := range sessions {
		byPID[s.PID] = s
	}
	if byPID[101].Email != "alpha@example.com" || byPID[101].Stale {
		t.Fatalf("pid 101 expected fresh alpha@example.com, got %+v", byPID[101])
	}
	if byPID[201].Email != "beta@example.com" || !byPID[201].Stale {
		t.Fatalf("pid 201 expected stale beta@example.com, got %+v", byPID[201])
	}
	if byPID[301].Email != "deleted@example.com" || !byPID[301].Stale {
		t.Fatalf("pid 301 expected stale deleted@example.com, got %+v", byPID[301])
	}

	table := renderAutoSwapSessionsTable(sessions, false)
	for _, want := range []string{"alpha@example.com", "beta@example.com", "deleted@example.com", "STALE", "2 stale"} {
		if !strings.Contains(table, want) {
			t.Fatalf("rendered sessions table missing %q:\n%s", want, table)
		}
	}

	origDiscover := discoverSupervisedSessionsFunc
	t.Cleanup(func() { discoverSupervisedSessionsFunc = origDiscover })
	discoverSupervisedSessionsFunc = func(string) ([]SupervisedSession, error) { return sessions, nil }

	if code := a.Run(context.Background(), []string{"auto-swap", "sessions", "--json"}); code != 0 {
		t.Fatalf("auto-swap sessions --json failed: code=%d err=%s", code, errOut.String())
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Sessions []SupervisedSession `json:"sessions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("decode JSON failed: %v", err)
	}
	if len(env.Data.Sessions) != 3 || !env.Data.Sessions[1].Stale || env.Data.Sessions[1].Email != "beta@example.com" {
		t.Fatalf("unexpected JSON sessions: %+v", env.Data.Sessions)
	}
}
