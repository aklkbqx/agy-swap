//go:build !windows

package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCmdRunNowRepairsPoisonedOAuthTokenToStoredActiveEmail(t *testing.T) {
	_ = securityStub(t, 0)
	ctx := context.Background()

	setupApp := func(t *testing.T) (*Application, string, string) {
		t.Helper()
		app, _, _ := newSessionGuardTestApp(t)
		tokA := sampleTokenWithRefresh("at-alpha", "rt-alpha", time.Now().Add(time.Hour))
		tokB := sampleTokenWithRefresh("at-beta", "rt-beta", time.Now().Add(time.Hour))
		accs := NewAccounts()
		accA := Account{"email": "alpha@example.com", "name": "Alpha", "added_at": "2026-03-01T00:00:00Z", "last_used": "2026-03-01T00:00:00Z"}
		accB := Account{"email": "beta@example.com", "name": "Beta", "added_at": "2026-03-01T00:00:00Z", "last_used": "2026-03-02T00:00:00Z"}
		app.saveAccountSecret(ctx, accA, tokA)
		app.saveAccountSecret(ctx, accB, tokB)
		accs.Set("alpha@example.com", accA)
		accs.Set("beta@example.com", accB)
		if err := app.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		if !app.credentials.ApplyWithoutReload(ctx, tokA, "alpha@example.com") {
			t.Fatal("failed to apply alpha@example.com")
		}
		return app, tokA, tokB
	}

	writeFakeAgy := func(t *testing.T, app *Application, outTokenLog string) {
		t.Helper()
		fakeAgy := filepath.Join(t.TempDir(), "fake-agy")
		script := "#!/bin/sh\ncat " + shellQuoteDouble(app.paths.OAuthToken) + " > " + shellQuoteDouble(outTokenLog) + "\nexit 0\n"
		if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		settings, _ := app.loadSettings()
		settings.AutoSwap.Enabled = false
		settings.Targets["agy"] = TargetConfig{Command: fakeAgy, Enabled: true}
		if err := app.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("repairs unsaved poisoned oauth token before launch while sync-session keeps it", func(t *testing.T) {
		app, tokA, _ := setupApp(t)
		seenLog := filepath.Join(t.TempDir(), "seen-token.json")
		writeFakeAgy(t, app, seenLog)

		unsavedRaw := sampleRawDiskTokenWithRefresh("at-deleted", "rt-deleted", time.Now().Add(time.Hour))
		if err := os.WriteFile(app.paths.OAuthToken, unsavedRaw, 0o600); err != nil {
			t.Fatal(err)
		}

		if code := app.Run(ctx, []string{"--sync-session"}); code != 0 {
			t.Fatalf("--sync-session exited %d", code)
		}
		gotAfterSync, _ := os.ReadFile(app.paths.OAuthToken)
		if string(gotAfterSync) != string(unsavedRaw) {
			t.Fatalf("--sync-session overwrote unsaved token: %s", gotAfterSync)
		}

		if code := app.Run(ctx, []string{"run", "--", "-p", "hello"}); code != 0 {
			t.Fatalf("agy-swap run exited %d", code)
		}
		seenToken := readOAuthTokenFromFile(seenLog)
		if !tokensMatchCredential(seenToken, tokA) {
			t.Fatalf("child launched with token %q, want repaired alpha token %q", seenToken, tokA)
		}
		if got := readOAuthTokenFromFile(app.paths.OAuthToken); !tokensMatchCredential(got, tokA) {
			t.Fatalf("OAuthToken on disk = %q, want %q", got, tokA)
		}
	})

	t.Run("repairs oauth token poisoned by another saved account even if IDE has unsaved token", func(t *testing.T) {
		app, tokA, _ := setupApp(t)
		seenLog := filepath.Join(t.TempDir(), "seen-token.json")
		writeFakeAgy(t, app, seenLog)

		betaRaw := sampleRawDiskTokenWithRefresh("at-beta", "rt-beta", time.Now().Add(time.Hour))
		unsavedIDE := sampleRawDiskTokenWithRefresh("at-unsaved-ide", "rt-unsaved-ide", time.Now().Add(time.Hour))
		if err := os.WriteFile(app.paths.OAuthToken, betaRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(app.paths.IDEOAuthToken, unsavedIDE, 0o600); err != nil {
			t.Fatal(err)
		}

		if code := app.Run(ctx, []string{"run", "--", "-p", "hello"}); code != 0 {
			t.Fatalf("agy-swap run exited %d", code)
		}
		if seen := readOAuthTokenFromFile(seenLog); !tokensMatchCredential(seen, tokA) {
			t.Fatalf("child saw token %q, want repaired alpha token %q", seen, tokA)
		}
	})

	t.Run("does not overwrite when StoredActiveEmail is not in accounts.json", func(t *testing.T) {
		app, _, _ := setupApp(t)
		seenLog := filepath.Join(t.TempDir(), "seen-token.json")
		writeFakeAgy(t, app, seenLog)

		unsavedRaw := sampleRawDiskTokenWithRefresh("at-gamma", "rt-gamma", time.Now().Add(time.Hour))
		if err := os.WriteFile(app.paths.OAuthToken, unsavedRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := atomicWriteJSON(app.paths.GoogleAccounts, map[string]any{"active": "gamma@example.com", "old": []any{}}); err != nil {
			t.Fatal(err)
		}

		if code := app.Run(ctx, []string{"run", "--", "-p", "hello"}); code != 0 {
			t.Fatalf("agy-swap run exited %d", code)
		}
		rawSeen, _ := os.ReadFile(seenLog)
		if !strings.Contains(string(rawSeen), "at-gamma") {
			t.Fatalf("unsaved StoredActiveEmail token was overwritten: %s", rawSeen)
		}
	})
}

func TestAuthMismatchHelperProcess(t *testing.T) {
	if os.Getenv("AGY_SWAP_TEST_HELPER") != "auth-mismatch" {
		return
	}
	logPath, _ := hasLogFileFlag(os.Args[1:])
	counterPath := os.Getenv("AGY_SWAP_MISMATCH_COUNTER")
	failCount, _ := strconv.Atoi(os.Getenv("AGY_SWAP_MISMATCH_FAILS"))
	oauthPath := os.Getenv("AGY_SWAP_MISMATCH_OAUTH")
	tokenRecordPath := os.Getenv("AGY_SWAP_MISMATCH_TOKENS")

	attempt := 0
	if raw, err := os.ReadFile(counterPath); err == nil {
		attempt, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
	}
	_ = os.WriteFile(counterPath, []byte(strconv.Itoa(attempt+1)), 0o600)

	if tokenRecordPath != "" && oauthPath != "" {
		rawTok, _ := os.ReadFile(oauthPath)
		f, err := os.OpenFile(tokenRecordPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d:%s\n", attempt, strings.TrimSpace(string(rawTok)))
			_ = f.Close()
		}
	}

	writeLog := func(line string) {
		if logPath == "" {
			return
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = f.WriteString(line + "\n")
			_ = f.Close()
		}
	}

	if attempt < failCount {
		if oauthPath != "" {
			_ = os.WriteFile(oauthPath, sampleRawDiskTokenWithRefresh("at-rogue", "rt-rogue", time.Now().Add(time.Hour)), 0o600)
		}
		writeLog("I1128 13:10:43.773348   577 server_oauth.go:221] applyAuthResult: email=rogue@example.invalid, authMethod=consumer, quotaProject=")
		time.Sleep(3 * time.Second)
		os.Exit(0)
	}
	writeLog("I1128 13:10:43.773348   577 server_oauth.go:221] applyAuthResult: email=alpha@example.com, authMethod=consumer, quotaProject=")
	fmt.Println("MATCHED_OK")
	os.Exit(0)
}

func TestWatchChildLogFileAuthMismatchHealsUpTo3TimesWithoutDwellOrBudgetBurn(t *testing.T) {
	origPoll, origSettle, origGrace, origCap := autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap
	origPace, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	t.Cleanup(func() {
		autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origSettle, origGrace, origCap
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origPace, origWait, origNow
	})
	autoSwapPollInterval = 15 * time.Millisecond
	autoSwapSettleDelay = 15 * time.Millisecond
	autoSwapFlushGrace = 40 * time.Millisecond
	autoSwapDrainHardCap = 400 * time.Millisecond
	autoSwapPaceSleep = func(context.Context, time.Duration) {}

	var fakeNow atomic.Int64
	baseNow := time.Now().UTC().Truncate(time.Second)
	fakeNow.Store(baseNow.UnixNano())
	autoSwapNow = func() time.Time { return time.Unix(0, fakeNow.Load()).UTC() }
	autoSwapWaitSleep = func(_ context.Context, _ time.Duration) {
		t.Fatal("auth mismatch heal must not sleep in dwell_wait or budget_wait")
	}

	runCase := func(t *testing.T, failCount int) (int, string, string, []string, AutoSwapState) {
		t.Helper()
		a, out, errOut := newPhaseTestApp(t)
		a.stdinTTY, a.stdoutTTY = true, true

		tokA := sampleTokenWithRefresh("at-alpha", "rt-alpha", baseNow.Add(time.Hour))
		accs := NewAccounts()
		accA := seedFamilyQuotaAccount("alpha@example.com", "g1-ultra-tier", "Google AI Ultra", 90, 90, baseNow)
		accA["token_data"] = tokA
		a.saveAccountSecret(context.Background(), accA, tokA)
		accs.Set("alpha@example.com", accA)
		accs.Set("beta@example.com", seedFamilyQuotaAccount("beta@example.com", "g1-ultra-tier", "Google AI Ultra", 90, 90, baseNow))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		if !a.credentials.ApplyWithoutReload(context.Background(), tokA, "alpha@example.com") {
			t.Fatal("failed to apply alpha")
		}
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:     isoTime(baseNow.Add(-5 * time.Second)),
			LastSwapEmail:  "alpha@example.com",
			SwapTimestamps: []string{isoTime(baseNow.Add(-5 * time.Second))},
		})

		tmp := t.TempDir()
		counterPath := filepath.Join(tmp, "counter")
		tokensPath := filepath.Join(tmp, "tokens")
		fakeAgy := filepath.Join(tmp, "agy")
		wrapperScript := "#!/bin/sh\nexec " + shellQuoteDouble(os.Args[0]) + " -test.run=^TestAuthMismatchHelperProcess$ -- \"$@\"\n"
		if err := os.WriteFile(fakeAgy, []byte(wrapperScript), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AGY_SWAP_TEST_HELPER", "auth-mismatch")
		t.Setenv("AGY_SWAP_MISMATCH_COUNTER", counterPath)
		t.Setenv("AGY_SWAP_MISMATCH_FAILS", strconv.Itoa(failCount))
		t.Setenv("AGY_SWAP_MISMATCH_OAUTH", a.paths.OAuthToken)
		t.Setenv("AGY_SWAP_MISMATCH_TOKENS", tokensPath)

		settings, _ := a.loadSettings()
		settings.AutoSwap.Enabled = true
		settings.AutoSwap.MinDwellSeconds = 900
		settings.AutoSwap.MaxSwapsPerHour = 1
		settings.Targets["agy"] = TargetConfig{Command: fakeAgy, Enabled: true}
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}

		code := a.Run(context.Background(), []string{
			"run", "now", "--auto-swap", "--", "-p", "continue",
		})
		rawTokens, _ := os.ReadFile(tokensPath)
		lines := strings.Split(strings.TrimSpace(string(rawTokens)), "\n")
		return code, out.String(), errOut.String(), lines, a.loadAutoSwapState()
	}

	t.Run("heals and relaunches up to 3 times without dwell or budget burn", func(t *testing.T) {
		code, outStr, errStr, seenTokens, state := runCase(t, 2)
		if code != 0 || !strings.Contains(outStr, "MATCHED_OK") {
			t.Fatalf("expected recovery after 2 mismatches, code=%d out=%q err=%q", code, outStr, errStr)
		}
		if len(seenTokens) != 3 {
			t.Fatalf("expected 3 launches (1 initial + 2 relaunches), got %d: %v", len(seenTokens), seenTokens)
		}
		for i, line := range seenTokens {
			if !strings.Contains(line, "at-alpha") {
				t.Fatalf("launch %d did not see restored alpha token: %s", i, line)
			}
		}
		if state.CircuitOpen || len(state.SwapTimestamps) != 1 {
			t.Fatalf("heal must not trip circuit or burn swap budget, got state=%+v", state)
		}
	})

	t.Run("halts after 3 relaunches naming conflicting account", func(t *testing.T) {
		code, _, errStr, seenTokens, state := runCase(t, 99)
		if code == 0 {
			t.Fatalf("expected non-zero halt after 3 failed relaunches, err=%q", errStr)
		}
		if len(seenTokens) != 4 {
			t.Fatalf("expected 4 launches (1 initial + 3 relaunches) before halt, got %d: %v", len(seenTokens), seenTokens)
		}
		if !strings.Contains(errStr, "rogue@example.invalid") {
			t.Fatalf("halt output must name conflicting account rogue@example.invalid, got %q", errStr)
		}
		if len(state.SwapTimestamps) != 1 {
			t.Fatalf("halted mismatch must not burn swap budget, got %v", state.SwapTimestamps)
		}
	})
}

func TestCmdRunNowInteractiveWarnsOneLineWithPIDsOnStaleBackgroundSessions(t *testing.T) {
	ctx := context.Background()
	a, _, errOut := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = true, true
	now := time.Now().UTC()
	accs := NewAccounts()
	accs.Set("alpha@example.com", seedFamilyQuotaAccount("alpha@example.com", "g1-ultra-tier", "Google AI Ultra", 90, 90, now))
	accs.Set("beta@example.com", seedFamilyQuotaAccount("beta@example.com", "g1-ultra-tier", "Google AI Ultra", 80, 80, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(ctx, getString(accs.ByEmail["alpha@example.com"], "token_data"), "alpha@example.com")

	fakeAgy := filepath.Join(t.TempDir(), "fake-agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = false
	settings.Targets["agy"] = TargetConfig{Command: fakeAgy, Enabled: true}
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	origDiscover := discoverSupervisedSessionsFunc
	t.Cleanup(func() { discoverSupervisedSessionsFunc = origDiscover })
	discoverSupervisedSessionsFunc = func(string) ([]SupervisedSession, error) {
		return []SupervisedSession{
			{PID: 4111, Email: "beta@example.com", Stale: true},
			{PID: 4222, Email: "deleted@example.com", Stale: true},
			{PID: 4333, Email: "alpha@example.com", Stale: false},
			{PID: 4444, Email: "beta@example.com", IsHub: true, Stale: true},
		}, nil
	}

	if code := a.Run(ctx, []string{"run", "now"}); code != 0 {
		t.Fatalf("run now failed: code=%d err=%s", code, errOut.String())
	}
	var warnLines []string
	for _, line := range strings.Split(strings.TrimSpace(errOut.String()), "\n") {
		if strings.Contains(line, "4111") || strings.Contains(line, "4222") || strings.Contains(strings.ToLower(line), "background") {
			warnLines = append(warnLines, line)
		}
	}
	if len(warnLines) != 1 {
		t.Fatalf("expected exactly 1 warning line for stale background sessions, got %d in %q", len(warnLines), errOut.String())
	}
	warn := warnLines[0]
	for _, want := range []string{"4111", "4222", "beta@example.com", "deleted@example.com"} {
		if !strings.Contains(warn, want) {
			t.Fatalf("warning line missing %q: %q", want, warn)
		}
	}
	if strings.Contains(warn, "4333") || strings.Contains(warn, "4444") {
		t.Fatalf("warning line must not list fresh active or hub PIDs: %q", warn)
	}

	// No warning when all background sessions hold the active account.
	errOut.Reset()
	discoverSupervisedSessionsFunc = func(string) ([]SupervisedSession, error) {
		return []SupervisedSession{{PID: 4333, Email: "alpha@example.com", Stale: false}}, nil
	}
	if code := a.Run(ctx, []string{"run", "now"}); code != 0 {
		t.Fatalf("run now failed: code=%d err=%s", code, errOut.String())
	}
	if strings.Contains(strings.ToLower(errOut.String()), "background") {
		t.Fatalf("unexpected background warning when all sessions match active account: %q", errOut.String())
	}
}
