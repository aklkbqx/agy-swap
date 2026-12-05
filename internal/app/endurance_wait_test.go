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

func seedDualWindowPoolAccount(
	email, tierID, tierName string,
	fiveHourPct float64, fiveHourReset time.Time,
	weeklyPct float64, weeklyReset time.Time,
	observedAt time.Time,
) Account {
	buckets := []any{}
	if !weeklyReset.IsZero() || weeklyPct >= 0 {
		b := map[string]any{
			"id":                 "gemini-weekly",
			"name":               "Weekly",
			"window":             "weekly",
			"remaining_fraction": weeklyPct / 100.0,
		}
		if !weeklyReset.IsZero() {
			b["reset_at"] = isoTime(weeklyReset.UTC())
		}
		buckets = append(buckets, b)
	}
	if !fiveHourReset.IsZero() || fiveHourPct >= 0 {
		b := map[string]any{
			"id":                 "gemini-5h",
			"name":               "5-Hour",
			"window":             "5h",
			"remaining_fraction": fiveHourPct / 100.0,
		}
		if !fiveHourReset.IsZero() {
			b["reset_at"] = isoTime(fiveHourReset.UTC())
		}
		buckets = append(buckets, b)
	}
	expiry := observedAt.Add(time.Hour)
	if future := time.Now().UTC().Add(24 * time.Hour); future.After(expiry) {
		expiry = future
	}
	return Account{
		"email":      email,
		"name":       email,
		"token_data": sampleTokenWithRefresh("tok-"+email, "rt-"+email, expiry),
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(observedAt.UTC()),
			"tier":        map[string]any{"id": tierID, "name": tierName},
			"groups": []any{
				map[string]any{
					"id":      poolGemini,
					"name":    "Gemini Models",
					"buckets": buckets,
				},
			},
		},
	}
}

func TestSettingsEnduranceDefaultsAndNonBypassableFloors(t *testing.T) {
	def := defaultSettings()
	if def.AutoSwap.MaxWaitSeconds != 21600 {
		t.Fatalf("default MaxWaitSeconds = %d, want 21600 (6h)", def.AutoSwap.MaxWaitSeconds)
	}
	if def.AutoSwap.PaceJitterMinMs != 3000 {
		t.Fatalf("default PaceJitterMinMs = %d, want 3000", def.AutoSwap.PaceJitterMinMs)
	}
	if !def.AutoSwap.BootGateEnabledOrDefault() {
		t.Fatal("default BootGateEnabledOrDefault() = false, want true")
	}
	if def.AutoSwap.BootGateMinGapMs != 1000 {
		t.Fatalf("default BootGateMinGapMs = %d, want 1000", def.AutoSwap.BootGateMinGapMs)
	}
	if def.AutoSwap.BootGateHoldCapMs != 3000 {
		t.Fatalf("default BootGateHoldCapMs = %d, want 3000", def.AutoSwap.BootGateHoldCapMs)
	}
	if def.AutoSwap.SwarmDrainDeadlineSeconds != 120 {
		t.Fatalf("default SwarmDrainDeadlineSeconds = %d, want 120", def.AutoSwap.SwarmDrainDeadlineSeconds)
	}

	// Zero AutoSwapConfig still defaults BootGateEnabledOrDefault to true.
	if !(AutoSwapConfig{}).BootGateEnabledOrDefault() {
		t.Fatal("zero AutoSwapConfig.BootGateEnabledOrDefault() = false, want true")
	}

	// Non-bypassable PaceJitterMinMs >= 3000 floor + clamps on all new fields.
	low := defaultSettings()
	low.AutoSwap.PaceJitterMinMs = 0
	low.AutoSwap.PaceJitterMaxMs = 500
	low.AutoSwap.MaxWaitSeconds = 60
	low.AutoSwap.BootGateMinGapMs = -100
	low.AutoSwap.BootGateHoldCapMs = 500
	low.AutoSwap.SwarmDrainDeadlineSeconds = 5
	normLow, err := normalizeSettings(low)
	if err != nil {
		t.Fatalf("normalizeSettings(low) error: %v", err)
	}
	if normLow.AutoSwap.PaceJitterMinMs != 3000 || normLow.AutoSwap.PaceJitterMaxMs != 3000 {
		t.Fatalf("PaceJitter low floor = (%d, %d), want (3000, 3000)", normLow.AutoSwap.PaceJitterMinMs, normLow.AutoSwap.PaceJitterMaxMs)
	}
	if normLow.AutoSwap.MaxWaitSeconds != 300 {
		t.Fatalf("MaxWaitSeconds low clamp = %d, want 300", normLow.AutoSwap.MaxWaitSeconds)
	}
	if normLow.AutoSwap.BootGateMinGapMs != 0 {
		t.Fatalf("BootGateMinGapMs low clamp = %d, want 0", normLow.AutoSwap.BootGateMinGapMs)
	}
	if normLow.AutoSwap.BootGateHoldCapMs != 2000 {
		t.Fatalf("BootGateHoldCapMs low clamp = %d, want 2000", normLow.AutoSwap.BootGateHoldCapMs)
	}
	if normLow.AutoSwap.SwarmDrainDeadlineSeconds != 15 {
		t.Fatalf("SwarmDrainDeadlineSeconds low clamp = %d, want 15", normLow.AutoSwap.SwarmDrainDeadlineSeconds)
	}

	high := defaultSettings()
	high.AutoSwap.PaceJitterMinMs = 99999
	high.AutoSwap.PaceJitterMaxMs = 99999
	high.AutoSwap.MaxWaitSeconds = 99999
	high.AutoSwap.BootGateMinGapMs = 99999
	high.AutoSwap.BootGateHoldCapMs = 99999
	high.AutoSwap.SwarmDrainDeadlineSeconds = 99999
	normHigh, err := normalizeSettings(high)
	if err != nil {
		t.Fatalf("normalizeSettings(high) error: %v", err)
	}
	if normHigh.AutoSwap.PaceJitterMinMs != 30000 || normHigh.AutoSwap.PaceJitterMaxMs != 60000 {
		t.Fatalf("PaceJitter high clamp = (%d, %d), want (30000, 60000)", normHigh.AutoSwap.PaceJitterMinMs, normHigh.AutoSwap.PaceJitterMaxMs)
	}
	if normHigh.AutoSwap.MaxWaitSeconds != 28800 {
		t.Fatalf("MaxWaitSeconds high clamp = %d, want 28800", normHigh.AutoSwap.MaxWaitSeconds)
	}
	if normHigh.AutoSwap.BootGateMinGapMs != 15000 {
		t.Fatalf("BootGateMinGapMs high clamp = %d, want 15000", normHigh.AutoSwap.BootGateMinGapMs)
	}
	if normHigh.AutoSwap.BootGateHoldCapMs != 30000 {
		t.Fatalf("BootGateHoldCapMs high clamp = %d, want 30000", normHigh.AutoSwap.BootGateHoldCapMs)
	}
	if normHigh.AutoSwap.SwarmDrainDeadlineSeconds != 600 {
		t.Fatalf("SwarmDrainDeadlineSeconds high clamp = %d, want 600", normHigh.AutoSwap.SwarmDrainDeadlineSeconds)
	}

	// Explicit BootGateEnabled=false and BootGateMinGapMs=0 survive SaveSettings -> LoadSettings.
	a, _, _ := newPhaseTestApp(t)
	s, loadErr := a.loadSettings()
	if loadErr != nil {
		t.Fatal(loadErr)
	}
	if setErr := setConfigValue(&s, "auto_swap.boot_gate_enabled", "false"); setErr != nil {
		t.Fatalf("set boot_gate_enabled=false: %v", setErr)
	}
	if setErr := setConfigValue(&s, "auto_swap.boot_gate_min_gap_ms", "0"); setErr != nil {
		t.Fatalf("set boot_gate_min_gap_ms=0: %v", setErr)
	}
	if saveErr := a.store.SaveSettings(s); saveErr != nil {
		t.Fatal(saveErr)
	}
	reloaded, reloadErr := a.loadSettings()
	if reloadErr != nil {
		t.Fatal(reloadErr)
	}
	if reloaded.AutoSwap.BootGateEnabledOrDefault() {
		t.Fatal("explicit boot_gate_enabled=false did not survive save/load")
	}
	if reloaded.AutoSwap.BootGateMinGapMs != 0 {
		t.Fatalf("explicit boot_gate_min_gap_ms=0 reloaded as %d, want 0", reloaded.AutoSwap.BootGateMinGapMs)
	}
}

func TestConfigKeysEnduranceAndBootGate(t *testing.T) {
	s := defaultSettings()
	if err := setConfigValue(&s, "auto_swap.pace_jitter_min_ms", "2999"); err == nil {
		t.Fatal("expected pace_jitter_min_ms=2999 to be rejected")
	}
	if err := setConfigValue(&s, "auto_swap.pace_jitter_min_ms", "3000"); err != nil || s.AutoSwap.PaceJitterMinMs != 3000 {
		t.Fatalf("pace_jitter_min_ms=3000 failed: err=%v val=%d", err, s.AutoSwap.PaceJitterMinMs)
	}
	if err := setConfigValue(&s, "auto_swap.boot_gate_enabled", "false"); err != nil || s.AutoSwap.BootGateEnabledOrDefault() {
		t.Fatalf("boot_gate_enabled=false failed: err=%v val=%v", err, s.AutoSwap.BootGateEnabledOrDefault())
	}
	if err := setConfigValue(&s, "auto_swap.boot_gate_min_gap_ms", "5000"); err != nil || s.AutoSwap.BootGateMinGapMs != 5000 {
		t.Fatalf("boot_gate_min_gap_ms=5000 failed: err=%v val=%d", err, s.AutoSwap.BootGateMinGapMs)
	}
	if err := setConfigValue(&s, "auto_swap.boot_gate_hold_cap_ms", "12000"); err != nil || s.AutoSwap.BootGateHoldCapMs != 12000 {
		t.Fatalf("boot_gate_hold_cap_ms=12000 failed: err=%v val=%d", err, s.AutoSwap.BootGateHoldCapMs)
	}
	if err := setConfigValue(&s, "auto_swap.swarm_drain_deadline_seconds", "180"); err != nil || s.AutoSwap.SwarmDrainDeadlineSeconds != 180 {
		t.Fatalf("swarm_drain_deadline_seconds=180 failed: err=%v val=%d", err, s.AutoSwap.SwarmDrainDeadlineSeconds)
	}
}

func TestPoolResetEarliestPoolRecoveryAllCases(t *testing.T) {
	now := time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC)
	cfg := defaultSettings().AutoSwap
	cfg.SwitchInPct = 25
	cfg.MaxWaitSeconds = 21600 // 6h

	t.Run("sub-SwitchInPct 5h bucket recovers when weekly is healthy and exceeds 30m cap", func(t *testing.T) {
		accs := NewAccounts()
		// Active is at 10% (< SwitchInPct=25, NOT 0%!) with 5h reset in 4h and weekly at 80%.
		accs.Set("active@example.invalid", seedDualWindowPoolAccount(
			"active@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			10, now.Add(4*time.Hour),
			80, now.Add(4*24*time.Hour),
			now,
		))
		// Backup resets later (5h).
		accs.Set("backup@example.invalid", seedDualWindowPoolAccount(
			"backup@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			5, now.Add(5*time.Hour),
			70, now.Add(4*24*time.Hour),
			now,
		))

		got := earliestPoolRecovery(accs, cfg, "active@example.invalid", "", "gemini", now)
		if !got.Found || got.Email != "active@example.invalid" || !got.SameAccountResume {
			t.Fatalf("got %+v, want active@example.invalid with SameAccountResume=true", got)
		}
		if got.Wait != 4*time.Hour {
			t.Fatalf("Wait = %v, want 4h", got.Wait)
		}
		if got.WaitSeconds != 4*3600+1 {
			t.Fatalf("WaitSeconds = %d, want %d", got.WaitSeconds, 4*3600+1)
		}
	})

	t.Run("weekly below SwitchInPct uses weekly reset for backup and SwitchOutPct for active", func(t *testing.T) {
		accs := NewAccounts()
		// Non-active backup: 5h resets in 1h, weekly is 15% (< SwitchInPct=25%) resetting in 5h -> must wait 5h!
		accs.Set("backup@example.invalid", seedDualWindowPoolAccount(
			"backup@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			5, now.Add(1*time.Hour),
			15, now.Add(5*time.Hour),
			now,
		))

		gotBackup := earliestPoolRecovery(accs, cfg, "other@example.invalid", "", "gemini", now)
		if !gotBackup.Found || gotBackup.Email != "backup@example.invalid" || gotBackup.SameAccountResume {
			t.Fatalf("got %+v, want backup@example.invalid", gotBackup)
		}
		if gotBackup.Wait != 5*time.Hour {
			t.Fatalf("Wait = %v, want 5h (weekly reset for backup below SwitchInPct)", gotBackup.Wait)
		}

		// Active same-account resume: weekly 15% (> SwitchOutPct=5%) uses 1h 5h-reset!
		accsActive := NewAccounts()
		accsActive.Set("active@example.invalid", seedDualWindowPoolAccount(
			"active@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(1*time.Hour),
			15, now.Add(5*time.Hour),
			now,
		))
		gotActive := earliestPoolRecovery(accsActive, cfg, "active@example.invalid", "", "gemini", now)
		if !gotActive.Found || !gotActive.SameAccountResume || gotActive.Wait != 1*time.Hour {
			t.Fatalf("got %+v, want SameAccountResume Wait=1h when weekly (15%%) > SwitchOutPct (5%%)", gotActive)
		}

		// Active same-account resume with weekly <= SwitchOutPct (4% <= 5%) must wait for weekly reset (5h).
		accsActiveLow := NewAccounts()
		accsActiveLow.Set("active@example.invalid", seedDualWindowPoolAccount(
			"active@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(1*time.Hour),
			4, now.Add(5*time.Hour),
			now,
		))
		gotActiveLow := earliestPoolRecovery(accsActiveLow, cfg, "active@example.invalid", "", "gemini", now)
		if !gotActiveLow.Found || !gotActiveLow.SameAccountResume || gotActiveLow.Wait != 5*time.Hour {
			t.Fatalf("got %+v, want SameAccountResume Wait=5h when weekly (4%%) <= SwitchOutPct (5%%)", gotActiveLow)
		}
	})

	t.Run("excludes ineligible reauth protected free and model-absent while keeping protected activeEmail", func(t *testing.T) {
		accs := NewAccounts()
		// Excluded candidates with earlier resets (10m..30m):
		susp := seedDualWindowPoolAccount("susp@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, now.Add(10*time.Minute), 90, now.Add(24*time.Hour), now)
		susp["eligibility"] = map[string]any{"state": "suspended", "reason": "tos"}
		accs.Set("susp@example.invalid", susp)

		ver := seedDualWindowPoolAccount("verify@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, now.Add(12*time.Minute), 90, now.Add(24*time.Hour), now)
		ver["eligibility"] = map[string]any{"state": "verify_required", "reason": "VALIDATION_REQUIRED"}
		accs.Set("verify@example.invalid", ver)

		reauth := seedDualWindowPoolAccount("reauth@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, now.Add(15*time.Minute), 90, now.Add(24*time.Hour), now)
		reauth["token_status"] = "reauth_required"
		accs.Set("reauth@example.invalid", reauth)

		freeAcc := seedDualWindowPoolAccount("free@example.invalid", "free-tier", "Free", 0, now.Add(18*time.Minute), 90, now.Add(24*time.Hour), now)
		accs.Set("free@example.invalid", freeAcc)

		protOther := seedDualWindowPoolAccount("prot@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, now.Add(20*time.Minute), 90, now.Add(24*time.Hour), now)
		protOther["protected"] = true
		accs.Set("prot@example.invalid", protOther)

		noModel := seedDualWindowPoolAccount("nomodel@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, now.Add(22*time.Minute), 90, now.Add(24*time.Hour), now)
		seedModelCatalog(noModel, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)
		accs.Set("nomodel@example.invalid", noModel)

		// Protected activeEmail resets at 2h -> MUST still be included as SameAccountResume!
		activeProt := seedDualWindowPoolAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, now.Add(2*time.Hour), 90, now.Add(24*time.Hour), now)
		activeProt["protected"] = true
		seedModelCatalog(activeProt, []string{"gemini-4-neon"}, nil, now)
		accs.Set("active@example.invalid", activeProt)

		settings := defaultSettings()
		settings.AutoSwap.ExcludeFreeTier = true
		settings.AutoSwap.MaxWaitSeconds = 21600
		need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}

		got := earliestPoolRecoveryFor(accs, settings, "active@example.invalid", "", need, now)
		if !got.Found || got.Email != "active@example.invalid" || !got.SameAccountResume {
			t.Fatalf("got %+v, want protected active@example.invalid as only eligible recovery target", got)
		}
		if got.Wait != 2*time.Hour {
			t.Fatalf("Wait = %v, want 2h", got.Wait)
		}
	})

	t.Run("combines bucket reset with longer poolCooldownRemaining and enforces MaxWaitSeconds ceiling", func(t *testing.T) {
		accs := NewAccounts()
		acc := seedDualWindowPoolAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 10, now.Add(30*time.Minute), 80, now.Add(24*time.Hour), now)
		acc["quota_limits"] = map[string]any{
			"auto_429:gemini": map[string]any{
				"family":   "gemini",
				"source":   "auto_429",
				"reset_at": isoTime(now.Add(90 * time.Minute)),
			},
		}
		accs.Set("active@example.invalid", acc)

		got := earliestPoolRecovery(accs, cfg, "active@example.invalid", "", "gemini", now)
		if !got.Found || got.Wait != 90*time.Minute {
			t.Fatalf("got %+v, want 90m wait combining cooldown > bucket reset", got)
		}

		// Exceeding MaxWaitSeconds (7h > 6h) must return Found=false, WaitSeconds=0.
		accsLong := NewAccounts()
		accsLong.Set("active@example.invalid", seedDualWindowPoolAccount(
			"active@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(7*time.Hour),
			80, now.Add(24*time.Hour),
			now,
		))
		tooLong := earliestPoolRecovery(accsLong, cfg, "active@example.invalid", "", "gemini", now)
		if tooLong.Found || tooLong.WaitSeconds != 0 {
			t.Fatalf("7h reset with 6h MaxWaitSeconds = %+v, want Found=false WaitSeconds=0", tooLong)
		}
	})
}

func TestPoolResetWakeTimeWithJitterAndClockSkewSchedule(t *testing.T) {
	resetAt := time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)
	if !wakeTimeWithJitter(time.Time{}, "a@example.invalid", 100).IsZero() {
		t.Fatal("zero resetAt must return zero wake time")
	}

	w1 := wakeTimeWithJitter(resetAt, "a@example.invalid", 1001)
	w1Repeat := wakeTimeWithJitter(resetAt, "A@EXAMPLE.INVALID", 1001)
	if !w1.Equal(w1Repeat) {
		t.Fatalf("wakeTimeWithJitter must be deterministic: %v vs %v", w1, w1Repeat)
	}
	for _, pid := range []int{0, 1, 1001, 2002, 54321, 99999} {
		w := wakeTimeWithJitter(resetAt, "a@example.invalid", pid)
		delta := w.Sub(resetAt)
		if delta < 30*time.Second || delta > 80*time.Second {
			t.Fatalf("pid=%d delta=%v outside [30s, 80s]", pid, delta)
		}
	}

	// Verify distinct PIDs produce spread across 0..20s.
	seen := map[time.Duration]bool{}
	for pid := 1000; pid < 1050; pid++ {
		seen[pidWakeJitter(pid)] = true
	}
	if len(seen) < 5 {
		t.Fatalf("pidWakeJitter had poor spread: only %d distinct values", len(seen))
	}

	// Bounded clock-skew retry schedule: 30s -> 60s -> 120s -> 300s -> stop.
	want := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 300 * time.Second}
	for i, w := range want {
		got, ok := clockSkewRetryDelay(i)
		if !ok || got != w {
			t.Fatalf("clockSkewRetryDelay(%d) = (%v, %v), want (%v, true)", i, got, ok, w)
		}
	}
	if got, ok := clockSkewRetryDelay(len(want)); ok || got != 0 {
		t.Fatalf("clockSkewRetryDelay(%d) = (%v, %v), want (0, false)", len(want), got, ok)
	}
	if got, ok := clockSkewRetryDelay(-1); ok || got != 0 {
		t.Fatalf("clockSkewRetryDelay(-1) = (%v, %v), want (0, false)", got, ok)
	}
}

func TestAutoSwapDailyBudgetOutcomeAndOvernightNoCandidateWait(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	now := time.Date(2026, 12, 3, 4, 0, 0, 0, time.UTC)

	// 1. dailyBudgetOutcome computes exact wait until oldest timestamp exits 24h window.
	stampsWithin := []string{
		isoTime(now.Add(-20 * time.Hour)), // ages out in 4h (14400s <= 21600s)
		isoTime(now.Add(-2 * time.Hour)),
	}
	outWait := dailyBudgetOutcome(stampsWithin, 2, 2, 21600, now)
	if outWait.Status != "daily_budget_exceeded" || outWait.WaitSeconds != 4*3600 {
		t.Fatalf("dailyBudgetOutcome(4h left) = %+v, want WaitSeconds=14400", outWait)
	}

	stampsTooFar := []string{
		isoTime(now.Add(-10 * time.Hour)), // ages out in 14h (> 21600s)
		isoTime(now.Add(-2 * time.Hour)),
	}
	outNoWait := dailyBudgetOutcome(stampsTooFar, 2, 2, 21600, now)
	if outNoWait.Status != "daily_budget_exceeded" || outNoWait.WaitSeconds != 0 {
		t.Fatalf("dailyBudgetOutcome(14h left > 6h cap) = %+v, want WaitSeconds=0", outNoWait)
	}

	// 2. attemptGuardrailedAutoSwap uses earliestPoolRecovery without 30m hard cap.
	a, _, _ := newPhaseTestApp(t)
	accs := NewAccounts()
	accs.Set("active@example.invalid", seedDualWindowPoolAccount(
		"active@example.invalid", "g1-ultra-tier", "Google AI Ultra",
		8, now.Add(3*time.Hour),
		90, now.Add(4*24*time.Hour),
		now,
	))
	accs.Set("backup@example.invalid", seedDualWindowPoolAccount(
		"backup@example.invalid", "g1-ultra-tier", "Google AI Ultra",
		5, now.Add(5*time.Hour),
		90, now.Add(4*24*time.Hour),
		now,
	))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.MaxWaitSeconds = 21600
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	res := a.attemptGuardrailedAutoSwap(context.Background(), "active@example.invalid", "", "gemini", now)
	if res.Swapped || res.Status != "no_candidate" {
		t.Fatalf("expected no_candidate wait outcome, got %+v", res)
	}
	if res.WaitSeconds != 3*3600+1 {
		t.Fatalf("WaitSeconds = %d, want %d (no 30m cap)", res.WaitSeconds, 3*3600+1)
	}
	if !res.SameAccountResume || res.RecoveryEmail != "active@example.invalid" {
		t.Fatalf("expected SameAccountResume=true for active@example.invalid, got %+v", res)
	}
}

func TestAutoSwapReauthRequiredExcludedAndRapid429NoSilentBypass(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	ctx := context.Background()
	now := time.Date(2026, 12, 3, 5, 0, 0, 0, time.UTC)

	t.Run("reauth_required excluded from candidates and adoption", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()
		accs.Set("active@example.invalid", seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 2, 2, now))
		poisoned := seedFamilyQuotaAccount("poisoned@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now)
		poisoned["token_status"] = "reauth_required"
		accs.Set("poisoned@example.invalid", poisoned)
		accs.Set("healthy@example.invalid", seedFamilyQuotaAccount("healthy@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}

		// Even if disk switched to poisoned@example.invalid, isAdoptableAccount MUST refuse it.
		_ = a.credentials.ApplyWithoutReload(ctx, getString(poisoned, "token_data"), "poisoned@example.invalid")
		if a.isAdoptableAccount(ctx, settings, accs, "poisoned@example.invalid", autoSwapNeed{Family: "gemini"}, now) {
			t.Fatal("reauth_required account must never be adoptable")
		}
		res := a.resolveOrAttemptAutoSwap(ctx, "active@example.invalid", "", "gemini", now)
		if !res.Swapped || res.Adopted || res.TargetEmail != "healthy@example.invalid" {
			t.Fatalf("expected swap to healthy@example.invalid (skipping poisoned), got %+v", res)
		}
	})

	t.Run("missing disk token does not bypass rapidPostSwap429Window", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()
		accs.Set("acct-a@example.invalid", seedFamilyQuotaAccount("acct-a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 5, 5, now))
		accs.Set("acct-b@example.invalid", seedFamilyQuotaAccount("acct-b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 5, 5, now))
		accs.Set("acct-c@example.invalid", seedFamilyQuotaAccount("acct-c@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:     isoTime(now),
			LastSwapEmail:  "acct-b@example.invalid",
			LastSwapFamily: "gemini",
			SwapTimestamps: []string{isoTime(now)},
		})
		// Ensure no token file exists on disk (diskToken == "", diskActive == "").
		_ = os.Remove(a.paths.OAuthToken)

		res := a.resolveOrAttemptAutoSwap(ctx, "acct-b@example.invalid", "", "gemini", now.Add(15*time.Second))
		st := a.loadAutoSwapState()
		if st.CircuitOpen || st.AccountCooldowns["acct-b@example.invalid"] == "" {
			t.Fatalf("missing disk token must apply per-account rapidPostSwap429Window cooldown without tripping global circuit, got res=%+v state=%+v", res, st)
		}
	})

	t.Run("unsaved sessionEmail matching LastSwapEmail does not bypass rapidPostSwap429Window on skipDwell or drift", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()
		accs.Set("acct-a@example.invalid", seedFamilyQuotaAccount("acct-a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 10, 10, now))
		accs.Set("acct-c@example.invalid", seedFamilyQuotaAccount("acct-c@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		// deleted@example.invalid was swapped to 15s ago, then removed from store; disk drifted to low acct-a.
		_ = a.credentials.ApplyWithoutReload(ctx, getString(accs.ByEmail["acct-a@example.invalid"], "token_data"), "acct-a@example.invalid")
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:     isoTime(now),
			LastSwapEmail:  "deleted@example.invalid",
			LastSwapFamily: "gemini",
			SwapTimestamps: []string{isoTime(now)},
		})

		res := a.resolveOrAttemptAutoSwap(ctx, "deleted@example.invalid", "", "gemini", now.Add(15*time.Second))
		st := a.loadAutoSwapState()
		if st.CircuitOpen || st.AccountCooldowns["deleted@example.invalid"] == "" {
			t.Fatalf("skipDwell/diskActive drift on LastSwapEmail must apply per-account rapidPostSwap429Window cooldown without tripping global circuit, got res=%+v state=%+v", res, st)
		}
	})
}

func TestAutoSwapPingPongCascadeAndZeroProgressBreakers(t *testing.T) {
	now := time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)

	t.Run("ping-pong A->B->A within 2*MinDwellSeconds trips circuit and bounds history to 8", func(t *testing.T) {
		var st AutoSwapState
		if reason, tripped := st.recordSwapTransitionAndCheckPingPong("a@example.invalid", "b@example.invalid", "quota", 900, now); tripped {
			t.Fatalf("first transition should not trip: %q", reason)
		}
		if reason, tripped := st.recordSwapTransitionAndCheckPingPong("b@example.invalid", "a@example.invalid", "quota", 900, now.Add(20*time.Minute)); !tripped || !st.CircuitOpen || !strings.Contains(reason, "ping-pong") {
			t.Fatalf("A->B->A in 20m (< 2*900s=30m) must trip: tripped=%v open=%v reason=%q", tripped, st.CircuitOpen, reason)
		}

		// Outside 2*MinDwellSeconds (35m >= 30m) must NOT trip.
		var stOK AutoSwapState
		_, _ = stOK.recordSwapTransitionAndCheckPingPong("a@example.invalid", "b@example.invalid", "quota", 900, now)
		if reason, tripped := stOK.recordSwapTransitionAndCheckPingPong("b@example.invalid", "a@example.invalid", "quota", 900, now.Add(35*time.Minute)); tripped {
			t.Fatalf("A->B->A at 35m (>= 30m) must not trip: %q", reason)
		}

		// Same-account resume A->A must NOT trip ping-pong.
		var stSame AutoSwapState
		if reason, tripped := stSame.recordSwapTransitionAndCheckPingPong("a@example.invalid", "a@example.invalid", "quota", 900, now); tripped {
			t.Fatalf("same-account A->A must not trip: %q", reason)
		}

		// Ring buffer caps at 8 entries.
		var stRing AutoSwapState
		for i := 0; i < 12; i++ {
			from := string(rune('a'+(i%4))) + "@example.invalid"
			to := string(rune('a'+((i+1)%4))) + "@example.invalid"
			_, _ = stRing.recordSwapTransitionAndCheckPingPong(from, to, "proactive", 300, now.Add(time.Duration(i)*time.Hour))
		}
		if len(stRing.RecentTransitions) != 8 {
			t.Fatalf("RecentTransitions len = %d, want 8", len(stRing.RecentTransitions))
		}
	})

	t.Run("3 distinct non-quota account failures within 10m trips cascade breaker, quota excluded", func(t *testing.T) {
		var stQuota AutoSwapState
		_, _ = stQuota.recordSwapTransitionAndCheckPingPong("a@example.invalid", "b@example.invalid", "quota", 300, now)
		_, _ = stQuota.recordSwapTransitionAndCheckPingPong("b@example.invalid", "c@example.invalid", "quota", 300, now.Add(3*time.Minute))
		if reason, tripped := stQuota.recordSwapTransitionAndCheckPingPong("c@example.invalid", "d@example.invalid", "quota", 300, now.Add(6*time.Minute)); tripped {
			t.Fatalf("normal quota exhaustion must not trip cascade breaker: %q", reason)
		}

		var st AutoSwapState
		if _, tripped := st.recordSwapTransitionAndCheckPingPong("a@example.invalid", "b@example.invalid", "permission", 300, now); tripped {
			t.Fatal("1st failure must not trip")
		}
		if _, tripped := st.recordSwapTransitionAndCheckPingPong("b@example.invalid", "c@example.invalid", "rate_limit", 300, now.Add(3*time.Minute)); tripped {
			t.Fatal("2nd failure must not trip")
		}
		if reason, tripped := st.recordSwapTransitionAndCheckPingPong("c@example.invalid", "d@example.invalid", "auth", 300, now.Add(6*time.Minute)); !tripped || !st.CircuitOpen {
			t.Fatalf("3rd distinct account failure within 10m must trip: tripped=%v open=%v reason=%q", tripped, st.CircuitOpen, reason)
		}

		// Proactive swaps do NOT count as failures for cascade detection.
		var stPro AutoSwapState
		_, _ = stPro.recordSwapTransitionAndCheckPingPong("a@example.invalid", "b@example.invalid", "proactive", 300, now)
		_, _ = stPro.recordSwapTransitionAndCheckPingPong("b@example.invalid", "c@example.invalid", "proactive", 300, now.Add(2*time.Minute))
		if reason, tripped := stPro.recordSwapTransitionAndCheckPingPong("c@example.invalid", "d@example.invalid", "proactive", 300, now.Add(4*time.Minute)); tripped {
			t.Fatalf("proactive swaps must not trip failure cascade: %q", reason)
		}
	})

	t.Run("zero-progress circuit breaker trips on 2 consecutive, excludes one-shot fallback, resets on healthy turn or >=90s lifetime", func(t *testing.T) {
		var st AutoSwapState
		// 1st zero-turn <90s swap: count=1, not tripped.
		if tripped := st.recordZeroProgressSwap(0, 45*time.Second, false); tripped || st.ConsecutiveZeroProgress != 1 || st.CircuitOpen {
			t.Fatalf("1st zero-turn <90s swap = (tripped=%v, state=%+v), want false & count=1", tripped, st)
		}
		// 1-shot pendingResumeFallback is excluded (neither increments nor clears).
		if tripped := st.recordZeroProgressSwap(0, 10*time.Second, true); tripped || st.ConsecutiveZeroProgress != 1 || st.CircuitOpen {
			t.Fatalf("one-shot fallback must be excluded: tripped=%v state=%+v", tripped, st)
		}
		// Healthy turn resets to 0 even with lifetime < 90s.
		if tripped := st.recordZeroProgressSwap(1, 45*time.Second, false); tripped || st.ConsecutiveZeroProgress != 0 || st.CircuitOpen {
			t.Fatalf("completed turn must reset count to 0: tripped=%v state=%+v", tripped, st)
		}
		// Long lifetime (>= 90s) resets to 0 even with 0 completed turns.
		if tripped := st.recordZeroProgressSwap(0, 120*time.Second, false); tripped || st.ConsecutiveZeroProgress != 0 || st.CircuitOpen {
			t.Fatalf(">=90s lifetime must reset count to 0: tripped=%v state=%+v", tripped, st)
		}
		// 2 consecutive zero-turn <90s swaps trip CircuitOpen.
		if tripped := st.recordZeroProgressSwap(0, 45*time.Second, false); tripped || st.ConsecutiveZeroProgress != 1 {
			t.Fatalf("1st <90s zero-turn swap = (tripped=%v, count=%d), want false & 1", tripped, st.ConsecutiveZeroProgress)
		}
		if tripped := st.recordZeroProgressSwap(0, 30*time.Second, false); !tripped || !st.CircuitOpen || st.ConsecutiveZeroProgress != 2 {
			t.Fatalf("2nd consecutive zero-progress swap must trip: tripped=%v state=%+v", tripped, st)
		}
	})

	t.Run("JSON round-trip and Application persistence plus reset", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		_, tripped := a.recordSwapTransitionAndCheckPingPong("a@example.invalid", "b@example.invalid", "quota", 900, now)
		if tripped {
			t.Fatal("first transition must not trip")
		}
		if a.recordZeroProgressSwap(0, 20*time.Second, false) {
			t.Fatal("first zero-progress must not trip")
		}
		raw, readErr := os.ReadFile(filepath.Join(a.paths.ConfigDir, "runtime-state.json"))
		if readErr != nil {
			t.Fatalf("read runtime-state.json: %v", readErr)
		}
		var decoded map[string]any
		if unmarshalErr := json.Unmarshal(raw, &decoded); unmarshalErr != nil {
			t.Fatalf("unmarshal runtime-state.json: %v", unmarshalErr)
		}
		loaded := a.loadAutoSwapState()
		if len(loaded.RecentTransitions) != 1 || loaded.ConsecutiveZeroProgress != 1 {
			t.Fatalf("persisted state = %+v, want 1 transition and ConsecutiveZeroProgress=1", loaded)
		}

		// Second zero-progress trips & persists CircuitOpen=true.
		if !a.recordZeroProgressSwap(0, 15*time.Second, false) {
			t.Fatal("second zero-progress swap must trip circuit")
		}
		if !a.loadAutoSwapState().CircuitOpen {
			t.Fatal("expected CircuitOpen persisted on disk")
		}

		// Reset clears circuit, transitions, and zero-progress counter.
		if code := a.Run(context.Background(), []string{"auto-swap", "reset"}); code != 0 {
			t.Fatalf("auto-swap reset exited %d", code)
		}
		afterReset := a.loadAutoSwapState()
		if afterReset.CircuitOpen || afterReset.ConsecutiveZeroProgress != 0 || len(afterReset.RecentTransitions) != 0 {
			t.Fatalf("auto-swap reset left stale breaker state: %+v", afterReset)
		}
	})

	t.Run("commitAutoSwapTarget blocks A->B->A ping-pong before switching credentials", func(t *testing.T) {
		origSleep := autoSwapPaceSleep
		autoSwapPaceSleep = func(context.Context, time.Duration) {}
		defer func() { autoSwapPaceSleep = origSleep }()

		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now))
		accs.Set("b@example.invalid", seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now))
		if saveErr := a.store.Save(accs); saveErr != nil {
			t.Fatal(saveErr)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.MinDwellSeconds = 900
		settings.Quota.CandidateStaleSeconds = 3600
		if saveErr := a.store.SaveSettings(settings); saveErr != nil {
			t.Fatal(saveErr)
		}

		// Swap 1: A -> B at t=0.
		first := a.attemptGuardrailedAutoSwap(context.Background(), "a@example.invalid", "", "gemini", now)
		if !first.Swapped || first.TargetEmail != "b@example.invalid" {
			t.Fatalf("first swap = %+v, want b@example.invalid", first)
		}
		// Swap 2: B -> A at t=20m (dwell 15m passed, but < 2*MinDwellSeconds = 30m!) must trip ping-pong!
		second := a.attemptGuardrailedAutoSwap(context.Background(), "b@example.invalid", "", "gemini", now.Add(20*time.Minute))
		if second.Swapped || second.Status != "circuit_open" || !strings.Contains(second.Reason, "ping-pong") {
			t.Fatalf("second swap B->A within 2*MinDwellSeconds = %+v, want circuit_open ping-pong", second)
		}
		if !a.loadAutoSwapState().CircuitOpen {
			t.Fatal("expected ping-pong circuit breaker persisted on disk")
		}
	})
}

func TestProactiveCompactorLifecycleRearmsBackoffAndSwarmInterface(t *testing.T) {
	home, convID := t.TempDir(), "conv-endurance"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})

	t.Run("rearms revisited email on new attemptIdx only after MinDwellSeconds and >=1 completed turn", func(t *testing.T) {
		baseNow := time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC)
		curNow := baseNow

		p := newTestCompactor(home, convID, 8, true)
		p.cfg.MinDwellSeconds = 900
		p.now = func() time.Time { return curNow }
		p.paceSleep = func(context.Context, time.Duration) {}

		b, term := newTestBridge(false)
		p.checkpoints = func(id string) ([]transcriptCheckpoint, error) {
			cps, err := readTranscriptCheckpoints(home, id)
			compacts := strings.Count(term.written(), "/compact\r")
			for i := 0; i < compacts; i++ {
				cps = append(cps, transcriptCheckpoint{
					StepIndex: 9 + i*10,
					CreatedAt: time.Now().UTC(),
					Status:    "DONE",
					Content:   "# Resuming from a compaction",
				})
			}
			return cps, err
		}

		var swaps atomic.Int32
		sess := compactTestSession(b, &swaps)

		// Attempt 0 on A succeeds and burns A#0.
		p.SetAttempt(0)
		runCompactorUntilDone(t, p, sess)
		if swaps.Load() != 1 {
			t.Fatalf("attempt 0 swaps = %d, want 1", swaps.Load())
		}
		if !p.wasAttempted(compactTestEmail) {
			t.Fatal("A#0 must be marked attempted")
		}

		// Rotate through B (attempt 1) and C (attempt 2), then return to A (attempt 3).
		p.SetAttempt(3)
		time.Sleep(2 * p.timing.Idle)

		// Immediately on revisit (0 turns, 0 dwell): MUST stay blocked.
		if _, ok := p.eligible(sess); ok {
			t.Fatal("revisited email must not re-arm with 0 turns and 0 dwell")
		}

		// After >= MinDwellSeconds (20m) but still 0 completed turns: MUST stay blocked.
		curNow = baseNow.Add(20 * time.Minute)
		if _, ok := p.eligible(sess); ok {
			t.Fatal("revisited email must not re-arm before >= 1 completed turn")
		}

		// With 1 completed turn but < MinDwellSeconds (5m): MUST stay blocked.
		curNow = baseNow.Add(5 * time.Minute)
		p.RecordCompletedTurn(compactTestEmail)
		if _, ok := p.eligible(sess); ok {
			t.Fatal("revisited email must not re-arm before MinDwellSeconds elapsed")
		}

		// With >= MinDwellSeconds (20m) AND >= 1 completed turn: MUST re-arm and compact on attempt 3!
		curNow = baseNow.Add(20 * time.Minute)
		if _, ok := p.eligible(sess); !ok {
			t.Fatal("revisited email must re-arm after MinDwellSeconds + >= 1 completed turn")
		}
		runCompactorUntilDone(t, p, sess)
		if swaps.Load() != 2 {
			t.Fatalf("attempt 3 swaps = %d, want 2 after re-arm", swaps.Load())
		}
	})

	t.Run("verifySwapReady false applies local 2m-5m backoff without burning attempt or killing run", func(t *testing.T) {
		baseNow := time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC)
		var nowUnix atomic.Int64
		nowUnix.Store(baseNow.UnixNano())

		p := newTestCompactor(home, convID, 8, true)
		p.now = func() time.Time { return time.Unix(0, nowUnix.Load()).UTC() }
		p.paceSleep = func(context.Context, time.Duration) {}

		// Verify default backoff range is 2m..5m.
		for range 30 {
			d := proactiveVerifyBackoffDelay()
			if d < 2*time.Minute || d > 5*time.Minute {
				t.Fatalf("proactiveVerifyBackoffDelay() = %v, want within [2m, 5m]", d)
			}
		}
		p.verifyBackoffFn = func() time.Duration { return 3 * time.Minute }

		var verifyCalls atomic.Int32
		p.verifySwapReady = func(context.Context, string, autoSwapNeed) bool {
			return verifyCalls.Add(1) >= 2
		}

		b, term := newTestBridge(false)
		p.checkpoints = func(id string) ([]transcriptCheckpoint, error) {
			cps, err := readTranscriptCheckpoints(home, id)
			if strings.Contains(term.written(), "/compact\r") {
				cps = append(cps, transcriptCheckpoint{StepIndex: 25, CreatedAt: time.Now().UTC(), Status: "DONE", Content: "# Resuming"})
			}
			return cps, err
		}

		var swaps atomic.Int32
		sess := compactTestSession(b, &swaps)
		stop := make(chan struct{})
		defer close(stop)
		done := make(chan struct{})
		go func() {
			defer close(done)
			p.run(context.Background(), stop, sess)
		}()

		// Wait for 1st verifySwapReady call (returns false).
		deadline := time.Now().Add(2 * time.Second)
		for verifyCalls.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if verifyCalls.Load() != 1 {
			t.Fatalf("verifyCalls = %d, want 1", verifyCalls.Load())
		}
		// Give several poll ticks: run() must stay alive, NOT burn attempt, and NOT spam verifySwapReady during backoff.
		time.Sleep(5 * p.poll)
		select {
		case <-done:
			t.Fatal("run() must NOT exit after transient verifySwapReady == false")
		default:
		}
		if p.wasAttempted(compactTestEmail) {
			t.Fatal("verifySwapReady == false must NOT burn attempted")
		}
		if verifyCalls.Load() != 1 {
			t.Fatalf("verifySwapReady called %d times during 3m backoff, want 1", verifyCalls.Load())
		}

		// Advance clock past 3m backoff -> run() retries verifySwapReady (returns true) and completes compact + swap!
		nowUnix.Store(baseNow.Add(3*time.Minute + time.Second).UnixNano())
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("compactor did not retry and finish after verify backoff expired")
		}
		if verifyCalls.Load() != 2 || swaps.Load() != 1 {
			t.Fatalf("post-backoff verifyCalls=%d swaps=%d, want 2 and 1", verifyCalls.Load(), swaps.Load())
		}
	})

	t.Run("SwarmActivitySnapshot hook and SwarmDrainDeadline wired cleanly", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		settings := defaultSettings()
		settings.AutoSwap.SwarmDrainDeadlineSeconds = 180
		comp := a.newProactiveCompactor(&runNowSession{cwd: home, settings: settings})
		if comp == nil {
			t.Fatal("expected non-nil compactor")
		}
		if comp.SwarmDrainDeadline != 180*time.Second {
			t.Fatalf("SwarmDrainDeadline = %v, want 180s", comp.SwarmDrainDeadline)
		}
		if snap := comp.swarmActivity(); snap != (SwarmActivitySnapshot{}) {
			t.Fatalf("default swarmActivity = %+v, want zero snapshot", snap)
		}
		comp.SwarmActivityFunc = func() SwarmActivitySnapshot {
			return SwarmActivitySnapshot{
				ActiveWorkers:   2,
				ActiveSubagents: 1,
				PausedWorkers:   1,
				HasSwarm:        true,
			}
		}
		got := comp.swarmActivity()
		if !got.HasSwarm || got.ActiveWorkers != 2 || got.ActiveSubagents != 1 || got.PausedWorkers != 1 {
			t.Fatalf("swarmActivity() = %+v, want {2,1,1,true}", got)
		}
		var nilComp *proactiveCompactor
		if snap := nilComp.swarmActivity(); snap != (SwarmActivitySnapshot{}) {
			t.Fatalf("nil compactor swarmActivity = %+v, want zero snapshot", snap)
		}
	})
}

func TestPoolResetProfileScopeFailClosedAndDualWindowMax(t *testing.T) {
	now := time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC)

	t.Run("profile scope fails closed when all profile accounts are ineligible", func(t *testing.T) {
		accs := NewAccounts()
		workPrimary := seedDualWindowPoolAccount(
			"work@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(30*time.Minute),
			80, now.Add(24*time.Hour),
			now,
		)
		workPrimary["eligibility"] = map[string]any{"state": "suspended", "reason": "tos"}
		accs.Set("work@example.invalid", workPrimary)

		workReserve := seedDualWindowPoolAccount(
			"work-reserve@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(40*time.Minute),
			80, now.Add(24*time.Hour),
			now,
		)
		workReserve["eligibility"] = map[string]any{"state": "verify_required", "reason": "VALIDATION_REQUIRED"}
		accs.Set("work-reserve@example.invalid", workReserve)

		// Non-profile account is eligible and resets soon — must NEVER leak under profile "work".
		personal := seedDualWindowPoolAccount(
			"personal@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(20*time.Minute),
			80, now.Add(24*time.Hour),
			now,
		)
		accs.Set("personal@example.invalid", personal)

		settings := defaultSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.MaxWaitSeconds = 21600
		settings.Profiles = map[string]Profile{
			"work": {
				Account:         "work@example.invalid",
				ReserveAccounts: []string{"work-reserve@example.invalid"},
			},
		}
		need := autoSwapNeed{Family: "gemini"}

		// With activeEmail = suspended work account, must NOT leak personal@example.invalid.
		got := earliestPoolRecoveryFor(accs, settings, "work@example.invalid", "work", need, now)
		if got.Found {
			t.Fatalf("expected Found=false when all profile accounts are ineligible, leaked %+v", got)
		}
		// Even with empty activeEmail, must NOT leak personal@example.invalid.
		gotNoActive := earliestPoolRecoveryFor(accs, settings, "", "work", need, now)
		if gotNoActive.Found {
			t.Fatalf("expected Found=false with empty activeEmail under ineligible profile, leaked %+v", gotNoActive)
		}
		// Unscoped (no profileName) still finds personal@example.invalid normally.
		gotUnscoped := earliestPoolRecoveryFor(accs, settings, "work@example.invalid", "", need, now)
		if !gotUnscoped.Found || gotUnscoped.Email != "personal@example.invalid" {
			t.Fatalf("expected unscoped lookup to find personal@example.invalid, got %+v", gotUnscoped)
		}
	})

	t.Run("dual-window below SwitchInPct waits for max of Weekly and FiveHour reset", func(t *testing.T) {
		cfg := defaultSettings().AutoSwap
		cfg.SwitchInPct = 25
		cfg.MaxWaitSeconds = 21600

		// Both Weekly (10%) and FiveHour (5%) on a backup account are < SwitchInPct=25, and FiveHour resets LATER (2h > 30m).
		accs := NewAccounts()
		accs.Set("backup@example.invalid", seedDualWindowPoolAccount(
			"backup@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			5, now.Add(2*time.Hour),
			10, now.Add(30*time.Minute),
			now,
		))
		got := earliestPoolRecovery(accs, cfg, "other@example.invalid", "", "gemini", now)
		if !got.Found || got.Wait != 2*time.Hour {
			t.Fatalf("got %+v, want Wait=2h (max of 30m weekly and 2h 5h reset)", got)
		}

		// When Weekly resets LATER than FiveHour (3h > 1h), still wait 3h.
		accsWeeklyLater := NewAccounts()
		accsWeeklyLater.Set("backup@example.invalid", seedDualWindowPoolAccount(
			"backup@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			5, now.Add(1*time.Hour),
			10, now.Add(3*time.Hour),
			now,
		))
		gotWeekly := earliestPoolRecovery(accsWeeklyLater, cfg, "other@example.invalid", "", "gemini", now)
		if !gotWeekly.Found || gotWeekly.Wait != 3*time.Hour {
			t.Fatalf("got %+v, want Wait=3h (weekly later than 5h)", gotWeekly)
		}

		// When Weekly is < SwitchInPct with unknown (zero) resetAt, must NOT wake early on FiveHour.resetAt.
		accsUnknownWeekly := NewAccounts()
		accsUnknownWeekly.Set("backup@example.invalid", seedDualWindowPoolAccount(
			"backup@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			5, now.Add(1*time.Hour),
			10, time.Time{},
			now,
		))
		gotUnknown := earliestPoolRecovery(accsUnknownWeekly, cfg, "other@example.invalid", "", "gemini", now)
		if gotUnknown.Found {
			t.Fatalf("expected Found=false when limiting Weekly reset_at is unknown, got %+v", gotUnknown)
		}
	})
}
