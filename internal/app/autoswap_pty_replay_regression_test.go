package app

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestScreenTrackerDeduplicatesErrorIDAcrossRedraws(t *testing.T) {
	s := &screenTracker{}
	banner := "⬢ Gemini 4 Neon\n⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 103h53m45s.\nError ID: d97dc91c-688c-4a6d-afcb-c2e3b63a6adb-1601\n"
	if _, err := s.Write([]byte(banner)); err != nil {
		t.Fatal(err)
	}
	info, _, ok := s.scanQuotaBanner()
	if !ok || info.Class != agyErrClassQuota {
		t.Fatalf("first scanQuotaBanner = (%+v, ok=%v), want quota", info, ok)
	}

	// Simulate BubbleTea RerenderAll / resize redraw re-emitting the same banner
	// with the same Error ID into the PTY tail.
	if _, err := s.Write([]byte("\x1b[2J\x1b[H" + banner)); err != nil {
		t.Fatal(err)
	}
	if info2, _, again := s.scanQuotaBanner(); again {
		t.Fatalf("redraw of already-seen Error ID must not re-trigger: %+v", info2)
	}
}

func TestMaybeTriggerPTYQuotaBannerIgnoresStartupReplayBeforeUserTurn(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	b := &ptyBridge{
		screen: &screenTracker{now: func() time.Time { return now }},
	}
	model := &sessionModel{}
	model.set("Orchestrator (Neon)", "gemini")
	guardCache := newReactiveGuardCache()
	stop := make(chan struct{})
	close(stop)

	var assessCalls atomic.Int32
	assess := func(_ context.Context, _ agyErrorInfo, _, _ string) reactiveSwapDecision {
		assessCalls.Add(1)
		return reactiveSwapDecision{Feasible: true}
	}

	trig := &childTrigger{}
	replayedBanner := "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 103h54m8s.\nError ID: 8c2c1132-b71d-4ece-810d-a6108600e3d1-1306\n"
	_, _ = b.screen.Write([]byte(replayedBanner))

	launch := managedLaunch{SessionLogPath: "/tmp/nonexistent-session.log"}
	opts := managedRunOpts{}
	if a.maybeTriggerPTYQuotaBanner(context.Background(), stop, nil, nil, b, model, trig, guardCache, nil, assess, launch, opts, now) {
		t.Fatal("replayed -c startup banner before any user turn must NOT trigger PTY recovery")
	}
	if assessCalls.Load() != 0 || trig.snapshot().Class != agyErrClassNone {
		t.Fatalf("startup replay triggered assess=%d trig=%+v", assessCalls.Load(), trig.snapshot())
	}

	// Even if a user turn later begins and BubbleTea redraws that same startup Error ID,
	// it must still remain suppressed because it was seeded as startup history.
	if activity := opts.ptyActivity(); activity != nil {
		activity.markTurnStarted()
	}
	_, _ = b.screen.Write([]byte("\x1b[2J" + replayedBanner))
	if a.maybeTriggerPTYQuotaBanner(context.Background(), stop, nil, nil, b, model, trig, guardCache, nil, assess, launch, opts, now.Add(5*time.Second)) {
		t.Fatal("redraw of startup-seeded Error ID after turn started must NOT trigger recovery")
	}
}

func TestReactiveGuardBlocksHourlyAndDailyBudgetWithoutDrain(t *testing.T) {
	now := time.Now().UTC()

	for _, tc := range []struct {
		name       string
		maxHour    int
		maxDay     int
		timestamps []string
		wantStatus string
	}{
		{
			name:    "hourly_budget_exceeded within MaxWaitSeconds does not drain",
			maxHour: 4,
			maxDay:  20,
			timestamps: []string{
				isoTime(now.Add(-45 * time.Minute)),
				isoTime(now.Add(-30 * time.Minute)),
				isoTime(now.Add(-20 * time.Minute)),
				isoTime(now.Add(-10 * time.Minute)),
			},
			wantStatus: "hourly_budget_exceeded",
		},
		{
			name:    "daily_budget_exceeded within MaxWaitSeconds does not drain",
			maxHour: 10,
			maxDay:  2,
			timestamps: []string{
				isoTime(now.Add(-23 * time.Hour)),
				isoTime(now.Add(-2 * time.Hour)),
			},
			wantStatus: "daily_budget_exceeded",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _, _ := newPhaseTestApp(t)
			a.quota = nil
			saveReactiveTestSettings(t, a, func(s *AppSettings) {
				s.AutoSwap.MinDwellSeconds = 300
				s.AutoSwap.MaxWaitSeconds = 7200
				s.AutoSwap.MaxSwapsPerHour = tc.maxHour
				s.AutoSwap.MaxSwapsPerDay = tc.maxDay
			})
			accs := NewAccounts()
			accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, true, 0, now))
			accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, true, 90, now))
			if err := a.store.Save(accs); err != nil {
				t.Fatal(err)
			}
			_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
			a.saveAutoSwapState(AutoSwapState{
				LastSwapAt:     isoTime(now.Add(-20 * time.Minute)),
				LastSwapEmail:  "a@example.invalid",
				SwapTimestamps: tc.timestamps,
			})
			settings, _ := a.loadSettings()
			dec := a.evaluateReactiveSwapFeasibilityWithTTY(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, true, now)
			if dec.Feasible || dec.Status != tc.wantStatus {
				t.Fatalf("got decision %+v, want Feasible=false Status=%q", dec, tc.wantStatus)
			}
		})
	}
}

func TestBackgroundTokenRefreshHijackNotAdopted(t *testing.T) {
	now := time.Now().UTC()
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	saveReactiveTestSettings(t, a, func(s *AppSettings) {
		s.AutoSwap.MinDwellSeconds = 0
	})
	accs := NewAccounts()
	aAcc := seedDualFamilyAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, true, 0, now)
	bAcc := seedDualFamilyAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 60, true, 0, now)
	accs.Set("a@example.invalid", aAcc)
	accs.Set("b@example.invalid", bAcc)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	// Normal switch puts BOTH google_accounts.json and antigravity-oauth-token on a@.
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(aAcc, "token_data"), "a@example.invalid")
	// Simulate an idle background agy process refreshing b@'s token directly into
	// antigravity-oauth-token WITHOUT updating google_accounts.json (which still says a@).
	_ = a.credentials.Set(context.Background(), getString(bAcc, "token_data"))

	if got := a.credentials.StoredActiveEmail(); got != "a@example.invalid" {
		t.Fatalf("StoredActiveEmail = %q, want a@example.invalid", got)
	}
	settings, _ := a.loadSettings()
	need := autoSwapNeed{Family: "gemini"}
	if a.activeSessionMovedOffForProfile(context.Background(), settings, "a@example.invalid", "", need) {
		t.Fatal("activeSessionMovedOffForProfile must NOT adopt a background OAuth token hijack when google_accounts.json still says a@")
	}
	state := a.loadAutoSwapState()
	diskTok := a.credentials.Current(context.Background())
	if _, handled := a.resolveManualOrDiskAdoption(context.Background(), settings, accs, state, "a@example.invalid", "b@example.invalid", "", need, now); handled {
		t.Fatal("resolveManualOrDiskAdoption must NOT adopt hijacked disk token when google_accounts.json disagrees")
	}
	if !isDiskTokenHijackedForSession(accs, state, diskTok, "b@example.invalid", "a@example.invalid") {
		t.Fatal("isDiskTokenHijackedForSession must flag disk oauth token mismatch against StoredActiveEmail")
	}
}

func TestReconcileLogLimitsIdempotentAndPreservesManual(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	t.Run("active log limit and superseded log limit are idempotent on repeated Loads", func(t *testing.T) {
		acc := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
		logTime := now.Add(-1 * time.Hour)
		resetAt := now.Add(24 * time.Hour)
		rec := LimitRecord{
			Model:      "Gemini 4 Neon",
			Family:     "gemini",
			ResetAt:    isoTime(resetAt),
			ObservedAt: isoTime(logTime),
			Source:     "log",
			SourceFile: "cli-old.log",
		}
		detected := map[string]LimitRecord{"gemini-4-neon": rec}

		// Snapshot is newer (now > logTime) and 90% >= 5%: superseded!
		// Must not mutate or return changed=true repeatedly when already absent.
		if changed := reconcileLogLimits(acc, detected, nil); changed {
			t.Fatalf("inserting already-superseded log limit and deleting it must not return changed=true; limits=%v", acc["quota_limits"])
		}
		if _, has := acc["quota_limits"]; has {
			t.Fatalf("superseded log limit must not stay stored: %v", acc["quota_limits"])
		}

		// Active (fresher than snapshot) log limit must return changed=false on 2nd pass.
		freshLog := LimitRecord{
			Model:      "Gemini 4 Neon",
			Family:     "gemini",
			ResetAt:    isoTime(resetAt),
			ObservedAt: isoTime(now.Add(1 * time.Minute)),
			Source:     "log",
			SourceFile: "cli-cur.log",
		}
		limitedEv := map[string]EvidenceRecord{
			"gemini-4-neon": {ObservedAt: isoTime(now.Add(1 * time.Minute)), State: "limited"},
		}
		if !reconcileLogLimits(acc, map[string]LimitRecord{"gemini-4-neon": freshLog}, limitedEv) {
			t.Fatal("first insert of active log limit must return changed=true")
		}
		if changed := reconcileLogLimits(acc, map[string]LimitRecord{"gemini-4-neon": freshLog}, limitedEv); changed {
			t.Fatal("second reconcileLogLimits with identical active log limit and limited evidence must be idempotent (changed=false)")
		}

		// Manual limit under same key must NEVER be overwritten by detected log limit.
		accManual := seedFamilyQuotaAccount("m@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
		accManual["quota_limits"] = map[string]any{
			"gemini-4-neon": map[string]any{
				"family":      "gemini",
				"model":       "Gemini 4 Neon",
				"observed_at": isoTime(now.Add(-2 * time.Hour)),
				"reset_at":    isoTime(now.Add(48 * time.Hour)),
				"source":      "manual",
			},
		}
		if reconcileLogLimits(accManual, map[string]LimitRecord{"gemini-4-neon": freshLog}, nil) {
			t.Fatal("reconcileLogLimits must never overwrite source=manual limit")
		}
		if src := getString(getMap(getMap(accManual["quota_limits"])["gemini-4-neon"]), "source"); src != "manual" {
			t.Fatalf("source = %q, want manual", src)
		}
	})
}

func TestCompletedTurnsIgnoresShutdownTeardownAndMultiStepDoRefreshQuota(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	launchTime := time.Now().Add(-10 * time.Second)
	model := &sessionModel{}
	retried := newRetriedErrorGate()
	swarmPaused := newSwarmWorkerQuotaTracker()
	guardCache := newReactiveGuardCache()

	// 1. SIGTERM teardown emitting Stream goroutine exited + Stream completed on zero-turn session
	// must NOT increment CompletedTurns.
	st := &childLogWatchState{}
	trig := &childTrigger{}
	teardownLines := []string{
		`I1209 00:27:03.625000 100 main.go:100] Got signal terminated, shutting down`,
		`I1209 00:27:03.626000 100 server.go:1900] Stream goroutine exited for 0d0f3975-5cf4-4dfd-b623-9b5d52029c4c`,
		`I1209 00:27:03.627000 100 conversation_manager.go:1515] Stream completed for 0d0f3975-5cf4-4dfd-b623-9b5d52029c4c, clearing ResponsePending`,
	}
	for _, line := range teardownLines {
		a.handleChildLogLine(context.Background(), st, line, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, nil)
	}
	if snap := trig.snapshot(); snap.CompletedTurns != 0 {
		t.Fatalf("shutdown teardown incremented CompletedTurns to %d, want 0", snap.CompletedTurns)
	}

	// 2. Single turn emitting BOTH Stream goroutine exited + Stream completed must count at most 1 turn.
	st2 := &childLogWatchState{}
	trig2 := &childTrigger{}
	oneTurnLines := []string{
		`I1209 00:27:10.000000 100 server.go:1887] Sending user message to conversation 11111111-1111-1111-1111-111111111111 (items=1, media=0)`,
		`I1209 00:27:11.000000 100 http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse`,
		`I1209 00:27:20.000000 100 server.go:1900] Stream goroutine exited for 11111111-1111-1111-1111-111111111111`,
		`I1209 00:27:20.001000 100 conversation_manager.go:1515] Stream completed for 11111111-1111-1111-1111-111111111111, clearing ResponsePending`,
	}
	for _, line := range oneTurnLines {
		a.handleChildLogLine(context.Background(), st2, line, launchTime, "a@example.invalid", model, trig2, retried, swarmPaused, guardCache, nil)
	}
	if snap := trig2.snapshot(); snap.CompletedTurns != 1 {
		t.Fatalf("single turn counted CompletedTurns=%d, want 1", snap.CompletedTurns)
	}
}

func TestExecuteRecoverySwitchPreservesActiveModelLabel(t *testing.T) {
	now := time.Now().UTC()
	a, _, errOut := newPhaseTestApp(t)
	a.quota = nil
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	accs := NewAccounts()
	aAcc := withModelCatalog(seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 0, now), []any{"gemini-4-neon-xhigh", "gemini-4-hydrogen-high"}, nil)
	tase05 := withModelCatalog(seedDualFamilyAccount("tase05@example.invalid", "g1-pro-tier", "Google AI Pro", 100, false, 0, now), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"})
	accs.Set("a@example.invalid", aAcc)
	accs.Set("tase05@example.invalid", tase05)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(aAcc, "token_data"), "a@example.invalid")

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.MinDwellSeconds = 0
	settings.AutoSwap.ModelPolicy = "ask"
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	s := &runNowSession{
		settings:       settings,
		interactiveTTY: false, // non-TTY "ask" fails closed with model_mismatch instead of prompting or silently downgrading!
		ui:             newAutoSwapTransitionUI(errOut, false),
	}
	child := runChildOutcome{
		Class:             agyErrClassQuota,
		Trigger:           string(agyErrClassQuota),
		Family:            "gemini",
		ActiveModelFamily: "gemini",
		ActiveModelLabel:  "Orchestrator (Neon)",
		ResetIn:           2 * time.Hour,
	}
	outcome, ok := a.executeRecoverySwitch(context.Background(), s, child, "a@example.invalid", "gemini", "")
	if ok || outcome.Status != "model_mismatch" {
		t.Fatalf("executeRecoverySwitch must preserve ActiveModelLabel and return model_mismatch instead of downgrading to tase05, got ok=%v outcome=%+v", ok, outcome)
	}
}

func TestCleanExitWhileBlockedDoesNotHijackIntoWait(t *testing.T) {
	now := time.Now().UTC()
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, true, 0, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	child := runChildOutcome{
		BlockedStatus: "hourly_budget_exceeded",
		BlockedReason: "hourly auto-swap budget reached (4/4)",
		WaitErr:       nil, // user pressed Ctrl+D / /exit cleanly
	}
	if shouldHijackBlockedExit(context.Background(), true, child) {
		t.Fatal("clean exit (WaitErr == nil && Trigger == \"\") must NOT hijack into quota recovery wait loop")
	}
}

func TestAccountHadPoolResetSinceRequiresBucketResetCrossing(t *testing.T) {
	now := time.Date(2026, 12, 8, 17, 54, 25, 0, time.UTC)
	prevSwap := now.Add(-10 * time.Minute)
	// Routine snapshot observed_at is AFTER prevSwap, but bucket reset_at is 5 days in the future.
	acc := seedDualWindowPoolAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 60, now.Add(4*time.Hour), 60, now.Add(5*24*time.Hour), now)
	if accountHadPoolResetSince(acc, "gemini", prevSwap, now) {
		t.Fatal("routine snapshot refresh without any bucket reset_at crossing (prevSwap, now] must return false")
	}
}

func TestInferExhaustedFamilyAndStrictGlogPrefix(t *testing.T) {
	if got := inferExhaustedFamilyFromLine("Individual quota reached. Resets in 10h."); got != "gemini" {
		t.Fatalf("inferExhaustedFamilyFromLine(individual quota) = %q, want gemini", got)
	}
	if got := resolveEffectiveTriggerFamily("gemini", "Individual quota reached. Resets in 10h.", "argon"); got != "argon" {
		t.Fatalf("resolveEffectiveTriggerFamily on active argon session = %q, want argon", got)
	}
	if !strings.EqualFold(inferExhaustedFamilyFromLine("Third-party quota reached."), "claude") {
		t.Fatal("expected Third-party quota reached -> claude")
	}
	if isRealAgyLogErrorLine("Error: normal informational prose starting with E") {
		t.Fatal("plain text starting with E must not match isRealAgyLogErrorLine without glog Emmdd prefix")
	}
	if !isRealAgyLogErrorLine("E1209 00:26:42.051113 1 errorreport.go:282] agent executor error: Individual quota reached") {
		t.Fatal("glog E1209 line must match isRealAgyLogErrorLine")
	}
}
