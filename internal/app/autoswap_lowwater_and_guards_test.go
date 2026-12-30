package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLowWaterFallbackTwoPassSelection_Tase09Scenario(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	now := time.Now().UTC().Truncate(time.Second)

	t.Run("429 quota selects highest > switch_out_pct when none >= switch_in_pct (Tase 09 14.4%)", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		low3 := seedFamilyQuotaAccount("low3@example.invalid", "g1-ultra-tier", "Google AI Ultra", 5.0, 90, now)
		seedModelCatalog(low3, []string{"gemini-4-neon"}, nil, now)
		accs.Set("low3@example.invalid", low3)

		tase09 := seedFamilyQuotaAccount("tase09@example.invalid", "g1-ultra-tier", "Google AI Ultra", 14.4, 90, now)
		seedModelCatalog(tase09, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase09@example.invalid", tase09)

		zero := seedFamilyQuotaAccount("zero@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(zero, []string{"gemini-4-neon"}, nil, now)
		accs.Set("zero@example.invalid", zero)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.ModelPolicy = "ask"
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase10, "token_data"), "tase10@example.invalid")

		need := autoSwapNeed{
			Family:            "gemini",
			ActiveModelFamily: "gemini",
			Model:             "Orchestrator (Neon)",
			Class:             string(agyErrClassQuota),
		}
		dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tase10@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
		if !dec.Feasible {
			t.Fatalf("reactive feasibility must permit 14.4%% low-water fallback on 429 quota, got %+v", dec)
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
		if !res.Swapped || res.TargetEmail != "tase09@example.invalid" {
			t.Fatalf("resolveOrAttemptAutoSwapFor = %+v, want swapped to tase09@example.invalid", res)
		}
	})

	t.Run("Pass 1 prefers >= switch_in_pct before Pass 2 low-water fallback", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		tase09 := seedFamilyQuotaAccount("tase09@example.invalid", "g1-ultra-tier", "Google AI Ultra", 14.4, 90, now)
		seedModelCatalog(tase09, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase09@example.invalid", tase09)

		tase08 := seedFamilyQuotaAccount("tase08@example.invalid", "g1-ultra-tier", "Google AI Ultra", 40, 90, now)
		seedModelCatalog(tase08, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase08@example.invalid", tase08)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase10, "token_data"), "tase10@example.invalid")

		need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassQuota)}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
		if !res.Swapped || res.TargetEmail != "tase08@example.invalid" {
			t.Fatalf("Pass 1 must prefer >=25%% account tase08, got %+v", res)
		}
	})

	t.Run("0-5 pct candidates are never selected even on 429 quota", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		atFive := seedFamilyQuotaAccount("five@example.invalid", "g1-ultra-tier", "Google AI Ultra", 5.0, 90, now)
		seedModelCatalog(atFive, []string{"gemini-4-neon"}, nil, now)
		accs.Set("five@example.invalid", atFive)

		atThree := seedFamilyQuotaAccount("three@example.invalid", "g1-ultra-tier", "Google AI Ultra", 3.0, 90, now)
		seedModelCatalog(atThree, []string{"gemini-4-neon"}, nil, now)
		accs.Set("three@example.invalid", atThree)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase10, "token_data"), "tase10@example.invalid")

		need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassQuota)}
		dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tase10@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
		if dec.Feasible || dec.Status != "no_candidate" {
			t.Fatalf("reactive feasibility must reject <=5%% candidates, got %+v", dec)
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
		if res.Swapped || res.Status != "no_candidate" {
			t.Fatalf("resolveOrAttemptAutoSwapFor must reject <=5%% candidates, got %+v", res)
		}
	})

	t.Run("proactive class never uses low-water fallback below switch_in_pct", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 4, 90, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		tase09 := seedFamilyQuotaAccount("tase09@example.invalid", "g1-ultra-tier", "Google AI Ultra", 14.4, 90, now)
		seedModelCatalog(tase09, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase09@example.invalid", tase09)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase10, "token_data"), "tase10@example.invalid")

		need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassProactive)}
		dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tase10@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassProactive}, now)
		if dec.Feasible {
			t.Fatalf("proactive must not use low-water fallback below switch_in_pct, got %+v", dec)
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
		if res.Swapped {
			t.Fatalf("proactive must not swap below switch_in_pct, got %+v", res)
		}
	})
}

func TestManualSwitchAdoptionAndProtection(t *testing.T) {
	origSleep := autoSwapPaceSleep
	origNow := autoSwapNow
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	now := time.Date(2026, 12, 3, 23, 7, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	defer func() {
		autoSwapPaceSleep = origSleep
		autoSwapNow = origNow
	}()

	t.Run("adopts manual switch diskActive at 14.4 pct (< switch_in_pct)", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		tase09 := seedFamilyQuotaAccount("tase09@example.invalid", "g1-ultra-tier", "Google AI Ultra", 14.4, 90, now)
		seedModelCatalog(tase09, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase09@example.invalid", tase09)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}

		need := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassQuota)}
		if a.isAdoptableAccountForSession(context.Background(), settings, accs, "tase09@example.invalid", "tase10@example.invalid", "", need, false, now) {
			t.Fatal("non-manual isAdoptableAccountForSession must reject 14.4% (< SwitchInPct)")
		}
		if !a.isAdoptableAccountForSessionWithFloor(context.Background(), settings, accs, "tase09@example.invalid", "tase10@example.invalid", "", need, false, adoptFloorPositive, now) {
			t.Fatal("isAdoptableAccountForSessionWithFloor(adoptFloorPositive) must accept >0% model-compatible account")
		}

		// User manually switches disk to tase09 while session is still on tase10.
		if !a.applyAccountWithMode(context.Background(), getString(tase09, "token_data"), "tase09@example.invalid", "manual") {
			t.Fatal("manual switch failed")
		}
		if !a.activeSessionMovedOffForProfile(context.Background(), settings, "tase10@example.invalid", "", need) {
			t.Fatal("activeSessionMovedOffForProfile must recognize usable manual switch at 14.4%")
		}
		dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tase10@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
		if !dec.Feasible {
			t.Fatalf("reactive guard must permit adopting usable manual switch, got %+v", dec)
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
		if !res.Swapped || !res.Adopted || res.TargetEmail != "tase09@example.invalid" {
			t.Fatalf("resolveOrAttemptAutoSwapFor = %+v, want adopted tase09@example.invalid", res)
		}
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "tase09@example.invalid") {
			t.Fatalf("disk active = %q, want tase09@example.invalid", got)
		}
	})

	t.Run("pauses without overwriting disk when manual switch target is unusable", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		tase09 := seedFamilyQuotaAccount("tase09@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase09, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase09@example.invalid", tase09)

		backup := seedFamilyQuotaAccount("backup@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
		seedModelCatalog(backup, []string{"gemini-4-neon"}, nil, now)
		accs.Set("backup@example.invalid", backup)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-20 * time.Minute)),
			LastSwapEmail: "backup@example.invalid",
		})
		if !a.applyAccountWithMode(context.Background(), getString(tase09, "token_data"), "tase09@example.invalid", "manual") {
			t.Fatal("manual switch failed")
		}

		need := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassQuota)}
		dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tase10@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
		if dec.Feasible || dec.Status != "manual_switch_pause" {
			t.Fatalf("reactive guard must pause when manual switch target is 0%%, got %+v", dec)
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
		if res.Swapped || res.Status != "manual_switch_pause" {
			t.Fatalf("resolveOrAttemptAutoSwapFor must pause without clobbering manual switch, got %+v", res)
		}
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "tase09@example.invalid") {
			t.Fatalf("manual switch on disk was clobbered: got %q, want tase09@example.invalid", got)
		}
	})

	t.Run("superseded manual switch does not pause once later auto-swap happened", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		tase09 := seedFamilyQuotaAccount("tase09@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase09, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase09@example.invalid", tase09)

		backup := seedFamilyQuotaAccount("backup@example.invalid", "g1-ultra-tier", "Google AI Ultra", 85, 90, now)
		seedModelCatalog(backup, []string{"gemini-4-neon"}, nil, now)
		accs.Set("backup@example.invalid", backup)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.MinDwellSeconds = 0
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		// Manual switch happened earlier, then a newer auto-swap targeted backup@example.invalid.
		a.saveAutoSwapState(AutoSwapState{
			LastManualSwitchEmail: "tase09@example.invalid",
			LastManualSwitchAt:    isoTime(now.Add(-10 * time.Minute)),
			LastSwapEmail:         "backup@example.invalid",
			LastSwapAt:            isoTime(now.Add(-2 * time.Minute)),
		})
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase09, "token_data"), "tase09@example.invalid")

		need := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassQuota)}
		dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tase10@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
		if !dec.Feasible || dec.Status == "manual_switch_pause" {
			t.Fatalf("superseded manual switch must not pause auto-swap, got %+v", dec)
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
		if !res.Swapped || res.Status == "manual_switch_pause" || res.TargetEmail != "backup@example.invalid" {
			t.Fatalf("expected swap to backup@example.invalid after superseded manual switch, got %+v", res)
		}
	})

	t.Run("non-hijacked peer low-water disk account at 14.4 pct adopted in Pass 2 on 429 quota", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		tase09 := seedFamilyQuotaAccount("tase09@example.invalid", "g1-ultra-tier", "Google AI Ultra", 14.4, 90, now)
		seedModelCatalog(tase09, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase09@example.invalid", tase09)

		zero := seedFamilyQuotaAccount("zero@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(zero, []string{"gemini-4-neon"}, nil, now)
		accs.Set("zero@example.invalid", zero)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.MinDwellSeconds = 300
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		// Peer terminal auto-swapped to tase09 10 minutes ago (not manual, not hijacked, dwell elapsed).
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-10 * time.Minute)),
			LastSwapEmail: "tase09@example.invalid",
		})
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase09, "token_data"), "tase09@example.invalid")

		need := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassQuota)}
		dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tase10@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
		if !dec.Feasible {
			t.Fatalf("reactive guard must permit Pass-2 low-water adoption of non-hijacked disk account tase09, got %+v", dec)
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
		if !res.Swapped || !res.Adopted || res.TargetEmail != "tase09@example.invalid" {
			t.Fatalf("resolveOrAttemptAutoSwapFor must adopt low-water peer account tase09, got %+v", res)
		}
	})
}

func TestDualFamilyGuard_CrossFamilyAkalakScenario(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	now := time.Now().UTC().Truncate(time.Second)

	t.Run("rejects Akalak with 95 pct Claude and 0 pct Gemini when ActiveModelFamily is gemini", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 0, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		akalak := seedFamilyQuotaAccount("akalak@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 95, now)
		seedModelCatalog(akalak, []string{"gemini-4-neon"}, nil, now)
		accs.Set("akalak@example.invalid", akalak)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase10, "token_data"), "tase10@example.invalid")

		need := autoSwapNeed{
			Family:            "claude",
			ActiveModelFamily: "gemini",
			Model:             "Orchestrator (Neon)",
			Class:             string(agyErrClassQuota),
		}
		if a.isAdoptableAccountForSession(context.Background(), settings, accs, "akalak@example.invalid", "tase10@example.invalid", "", need, false, now) {
			t.Fatal("must reject adopting 0% Gemini account when ActiveModelFamily is gemini")
		}
		dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tase10@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
		if dec.Feasible {
			t.Fatalf("reactive feasibility must reject Akalak (0%% Gemini), got %+v", dec)
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
		if res.Swapped {
			t.Fatalf("resolveOrAttemptAutoSwapFor must reject Akalak (0%% Gemini), got %+v", res)
		}
	})

	t.Run("picks healthy dual-family candidate over Akalak after stale refresh too", func(t *testing.T) {
		reset := isoTime(now.Add(4 * time.Hour))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
				_, _ = w.Write([]byte(`{"cloudaicompanionProject":"p","paidTier":{"id":"g1-ultra-tier"}}`))
			case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
				// Refreshed snapshot for Akalak reveals 0% Gemini, 95% Claude.
				_, _ = w.Write([]byte(`{"groups":[
					{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0,"resetTime":"` + reset + `"}]},
					{"displayName":"Claude","buckets":[{"bucketId":"claude-5h","window":"5h","remainingFraction":0.95,"resetTime":"` + reset + `"}]}
				]}`))
			case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
				_, _ = w.Write([]byte(`{"models":{"gemini-4-neon":{}}}`))
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		}))
		defer srv.Close()

		a, _, _ := newPhaseTestApp(t)
		a.http.cloudAPI = srv.URL + "/"
		a.http.oauthURL = srv.URL + "/oauth"
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 0, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		// Akalak claims 90% Gemini in an old stale snapshot, so refresh must catch 0% Gemini.
		akalak := seedFamilyQuotaAccount("akalak@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 95, now.Add(-2*time.Hour))
		seedModelCatalog(akalak, []string{"gemini-4-neon"}, nil, now)
		accs.Set("akalak@example.invalid", akalak)

		healthy := seedFamilyQuotaAccount("healthy@example.invalid", "g1-ultra-tier", "Google AI Ultra", 60, 80, now)
		seedModelCatalog(healthy, []string{"gemini-4-neon"}, nil, now)
		accs.Set("healthy@example.invalid", healthy)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.Quota.CandidateStaleSeconds = 300
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase10, "token_data"), "tase10@example.invalid")

		need := autoSwapNeed{
			Family:            "claude",
			ActiveModelFamily: "gemini",
			Model:             "Orchestrator (Neon)",
			Class:             string(agyErrClassQuota),
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
		if !res.Swapped || res.TargetEmail != "healthy@example.invalid" {
			t.Fatalf("expected swap to dual-family healthy@example.invalid, got %+v", res)
		}
	})

	t.Run("earliestPoolRecoveryFor skips cross-family SameAccountResume and dual-family unhealthy backup", func(t *testing.T) {
		accs := NewAccounts()
		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 0, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		// Akalak has 0% Gemini (and a 2h Claude cooldown) so it cannot run ActiveModelFamily=gemini.
		akalak := seedFamilyQuotaAccount("akalak@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
		seedModelCatalog(akalak, []string{"gemini-4-neon"}, nil, now)
		accs.Set("akalak@example.invalid", akalak)

		settings := defaultSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5

		need := autoSwapNeed{
			Family:            "claude",
			ActiveModelFamily: "gemini",
			Model:             "Orchestrator (Neon)",
			Class:             string(agyErrClassQuota),
		}
		if rec := earliestPoolRecoveryFor(accs, settings, "tase10@example.invalid", "", need, now); rec.Found {
			t.Fatalf("earliestPoolRecoveryFor must skip cross-family SameAccountResume and 0%%-Gemini Akalak, got %+v", rec)
		}

		// Once healthy backup has > SwitchOutPct Gemini and a Claude reset within MaxWaitSeconds, pick healthy backup.
		healthy := seedFamilyQuotaAccount("healthy@example.invalid", "g1-ultra-tier", "Google AI Ultra", 70, 0, now)
		seedModelCatalog(healthy, []string{"gemini-4-neon"}, nil, now)
		accs.Set("healthy@example.invalid", healthy)
		rec := earliestPoolRecoveryFor(accs, settings, "tase10@example.invalid", "", need, now)
		if !rec.Found || rec.SameAccountResume || rec.Email != "healthy@example.invalid" {
			t.Fatalf("expected earliestPoolRecoveryFor to choose dual-family healthy@example.invalid, got %+v", rec)
		}
	})
}

func TestLowWaterSinglePassVerificationDoesNotDoubleCountBadCandidate(t *testing.T) {
	origSleep := autoSwapPaceSleep
	origNow := autoSwapNow
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	now := time.Date(2026, 12, 3, 23, 30, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	defer func() {
		autoSwapPaceSleep = origSleep
		autoSwapNow = origNow
	}()

	newServer := func(badHits *atomic.Int32) *httptest.Server {
		reset := isoTime(now.Add(4 * time.Hour))
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Header.Get("Authorization") == "Bearer tok-bad@example.invalid" {
				if strings.HasSuffix(r.URL.Path, "loadCodeAssist") {
					badHits.Add(1)
				}
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":403,"message":"VALIDATION_REQUIRED","status":"PERMISSION_DENIED"}}`))
				return
			}
			switch {
			case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
				_, _ = w.Write([]byte(`{"cloudaicompanionProject":"p","paidTier":{"id":"g1-ultra-tier"}}`))
			case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
				_, _ = w.Write([]byte(`{"groups":[
					{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.144,"resetTime":"` + reset + `"}]},
					{"displayName":"Claude","buckets":[{"bucketId":"claude-5h","window":"5h","remainingFraction":0.90,"resetTime":"` + reset + `"}]}
				]}`))
			case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
				_, _ = w.Write([]byte(`{"models":{"gemini-4-neon":{}}}`))
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		}))
	}

	setup := func(t *testing.T, srvURL string) (*Application, AppSettings) {
		t.Helper()
		a, _, _ := newPhaseTestApp(t)
		a.http.cloudAPI = srvURL + "/"
		a.http.oauthURL = srvURL + "/oauth"
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		// Stale high-pct account that fails refresh with 403 VALIDATION_REQUIRED sorts before tase09.
		bad := seedFamilyQuotaAccount("bad@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 90, now.Add(-2*time.Hour))
		seedModelCatalog(bad, []string{"gemini-4-neon"}, nil, now)
		accs.Set("bad@example.invalid", bad)

		tase09 := seedFamilyQuotaAccount("tase09@example.invalid", "g1-ultra-tier", "Google AI Ultra", 14.4, 90, now)
		seedModelCatalog(tase09, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase09@example.invalid", tase09)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.MinDwellSeconds = 0
		settings.Quota.CandidateStaleSeconds = 300
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase10, "token_data"), "tase10@example.invalid")
		return a, settings
	}

	need := autoSwapNeed{
		Family:            "gemini",
		ActiveModelFamily: "gemini",
		Model:             "Orchestrator (Neon)",
		Class:             string(agyErrClassQuota),
	}

	var reactiveBadHits atomic.Int32
	srvReactive := newServer(&reactiveBadHits)
	defer srvReactive.Close()
	aReact, settingsReact := setup(t, srvReactive.URL)
	dec := aReact.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settingsReact, "tase10@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
	if !dec.Feasible {
		t.Fatalf("reactive guard must find tase09 after bad candidate fails once, got %+v", dec)
	}
	if reactiveBadHits.Load() != 1 {
		t.Fatalf("reactive guard hit bad candidate %d times, want 1 (no Pass-2 re-verify)", reactiveBadHits.Load())
	}

	var resolveBadHits atomic.Int32
	srvResolve := newServer(&resolveBadHits)
	defer srvResolve.Close()
	aRes, _ := setup(t, srvResolve.URL)
	res := aRes.resolveOrAttemptAutoSwapFor(context.Background(), "tase10@example.invalid", "", need, now)
	if !res.Swapped || res.TargetEmail != "tase09@example.invalid" {
		t.Fatalf("resolveOrAttemptAutoSwapFor = %+v, want swapped to tase09@example.invalid", res)
	}
	if resolveBadHits.Load() != 1 {
		t.Fatalf("resolveOrAttemptAutoSwapFor hit bad candidate %d times, want 1 (no Pass-2 re-verify)", resolveBadHits.Load())
	}
	st := aRes.loadAutoSwapState()
	if st.CircuitOpen || st.ConsecutiveFailures >= 2 {
		t.Fatalf("single bad candidate must not trip circuit or hit ConsecutiveFailures=2: %+v", st)
	}
}

func TestCrossFamilyPoolOverlapAndEmptyFamilyPoolResetWait(t *testing.T) {
	now := time.Date(2026, 12, 3, 23, 35, 0, 0, time.UTC)

	t.Run("GPT active family with claude third-party error shares third_party pool", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		accs := NewAccounts()

		active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 0, now)
		active["quota_snapshot"].(map[string]any)["groups"].([]any)[1].(map[string]any)["buckets"].([]any)[0].(map[string]any)["reset_at"] = isoTime(now.Add(20 * time.Minute))
		accs.Set("active@example.invalid", active)

		// Backup at 3% third-party quota (<= SwitchOutPct=5%) with 0% unused manual floor check.
		manual := seedFamilyQuotaAccount("manual3@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 3, now)
		accs.Set("manual3@example.invalid", manual)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.MaxWaitSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}

		need := autoSwapNeed{Family: "claude", ActiveModelFamily: "gpt", Class: string(agyErrClassQuota)}
		rec := earliestPoolRecoveryFor(accs, settings, "active@example.invalid", "", need, now)
		if !rec.Found || !rec.SameAccountResume || rec.Email != "active@example.invalid" {
			t.Fatalf("GPT + claude shared pool must allow SameAccountResume, got %+v", rec)
		}
		if !a.applyAccountWithMode(context.Background(), getString(manual, "token_data"), "manual3@example.invalid", "manual") {
			t.Fatal("manual switch failed")
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "active@example.invalid", "", need, now)
		if !res.Swapped || !res.Adopted || res.TargetEmail != "manual3@example.invalid" {
			t.Fatalf("manual 3%% third-party switch must adopt under shared pool, got %+v", res)
		}
	})

	t.Run("empty error family with ActiveModelFamily=gemini preserves reset wait while guarding 0 pct backups", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		accs := NewAccounts()

		active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		active["quota_snapshot"].(map[string]any)["groups"].([]any)[0].(map[string]any)["buckets"].([]any)[0].(map[string]any)["reset_at"] = isoTime(now.Add(20 * time.Minute))
		accs.Set("active@example.invalid", active)

		akalak := seedFamilyQuotaAccount("akalak@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 95, now)
		accs.Set("akalak@example.invalid", akalak)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.MaxWaitSeconds = 3600
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}

		need := autoSwapNeed{Family: "", ActiveModelFamily: "gemini", Class: string(agyErrClassQuota)}
		rec := earliestPoolRecoveryFor(accs, settings, "active@example.invalid", "", need, now)
		if !rec.Found || !rec.SameAccountResume || rec.Email != "active@example.invalid" {
			t.Fatalf("empty error family with ActiveModelFamily=gemini must allow Gemini SameAccountResume, got %+v", rec)
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "active@example.invalid", "", need, now)
		if res.Swapped {
			t.Fatalf("empty error family must still reject 0%%-Gemini akalak, got %+v", res)
		}
	})
}

func TestSupersededManualSwitchDoesNotResurrectOnCycleBack(t *testing.T) {
	origSleep := autoSwapPaceSleep
	origNow := autoSwapNow
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	t0 := time.Date(2026, 12, 3, 23, 0, 0, 0, time.UTC)
	curNow := t0
	autoSwapNow = func() time.Time { return curNow }
	defer func() {
		autoSwapPaceSleep = origSleep
		autoSwapNow = origNow
	}()

	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	accs := NewAccounts()
	accA := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 90, t0)
	accB := seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, t0)
	accs.Set("a@example.invalid", accA)
	accs.Set("b@example.invalid", accB)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.MinDwellSeconds = 60
	settings.AutoSwap.MaxSwapsPerHour = 20
	settings.AutoSwap.MaxSwapsPerDay = 20
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	if !a.applyAccountWithMode(context.Background(), getString(accA, "token_data"), "a@example.invalid", "manual") {
		t.Fatal("manual switch to A failed")
	}

	// Keep quota current as the simulated session advances by three hours.
	refresh := func(email string) {
		snap := deepCopyMap(getMap(accs.ByEmail[email]["quota_snapshot"]))
		snap["observed_at"] = isoTime(curNow)
		if err := a.store.SaveQuotaCache(map[string]QuotaCacheUpdate{email: {Snapshot: snap, HasSnapshot: true}}); err != nil {
			t.Fatal(err)
		}
	}
	curNow = t0.Add(10 * time.Minute)
	need := autoSwapNeed{Family: "gemini", Class: string(agyErrClassQuota)}
	refresh("b@example.invalid")
	outAB := a.commitAutoSwapTarget(context.Background(), settings.AutoSwap, "", accs, a.loadAutoSwapState(), "a@example.invalid", "b@example.invalid", need, curNow, time.Now(), false)
	if !outAB.Swapped || outAB.TargetEmail != "b@example.invalid" {
		t.Fatalf("auto-swap A->B failed: %+v", outAB)
	}

	curNow = t0.Add(3 * time.Hour)
	refresh("a@example.invalid")
	outBA := a.commitAutoSwapTarget(context.Background(), settings.AutoSwap, "", accs, a.loadAutoSwapState(), "b@example.invalid", "a@example.invalid", need, curNow, time.Now(), false)
	if !outBA.Swapped || outBA.TargetEmail != "a@example.invalid" {
		t.Fatalf("auto-swap B->A failed: %+v", outBA)
	}

	st := a.loadAutoSwapState()
	if isManualSwitchActiveOnDisk(st, "a@example.invalid") {
		t.Fatalf("stale manual switch on A resurrected after cycle-back auto-swap: %+v", st)
	}
	if st.LastManualSwitchEmail != "" || st.LastManualSwitchAt != "" {
		t.Fatalf("commitAutoSwapTarget must clear stale manual switch metadata, got %+v", st)
	}
}

func TestDualFamilyDeadCandidateCooldownDoesNotTriggerWaitDrain(t *testing.T) {
	now := time.Date(2026, 12, 3, 23, 40, 0, 0, time.UTC)
	reset := isoTime(now.Add(4 * time.Hour))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"p","paidTier":{"id":"g1-ultra-tier"}}`))
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			_, _ = w.Write([]byte(`{"groups":[
				{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0,"resetTime":"` + reset + `"}]},
				{"displayName":"Claude","buckets":[{"bucketId":"claude-5h","window":"5h","remainingFraction":0.95,"resetTime":"` + reset + `"}]}
			]}`))
		case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
			_, _ = w.Write([]byte(`{"models":{"gemini-4-neon":{}}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	a, _, _ := newPhaseTestApp(t)
	a.http.cloudAPI = srv.URL + "/"
	a.http.oauthURL = srv.URL + "/oauth"
	accs := NewAccounts()

	tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 0, now)
	seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
	accs.Set("tase10@example.invalid", tase10)

	// Stale snapshot has 90% Gemini + 2m Claude cooldown; refresh reveals 0% Gemini.
	akalak := seedFamilyQuotaAccount("akalak@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 0, now.Add(-2*time.Hour))
	akalak["limits"] = []any{map[string]any{
		"model":    "claude",
		"family":   "claude",
		"reset_at": isoTime(now.Add(2 * time.Minute)),
	}}
	seedModelCatalog(akalak, []string{"gemini-4-neon"}, nil, now)
	accs.Set("akalak@example.invalid", akalak)

	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.SwitchInPct = 25
	settings.AutoSwap.SwitchOutPct = 5
	settings.AutoSwap.MaxWaitSeconds = 1800
	settings.Quota.CandidateStaleSeconds = 300
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase10, "token_data"), "tase10@example.invalid")

	need := autoSwapNeed{
		Family:            "claude",
		ActiveModelFamily: "gemini",
		Model:             "Orchestrator (Neon)",
		Class:             string(agyErrClassQuota),
	}
	dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tase10@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
	if dec.Feasible {
		t.Fatalf("must not drain live Gemini session to wait for 0%%-Gemini akalak's 2m Claude cooldown, got %+v", dec)
	}
}

func TestPoolWakeAndExplicitFallbackDualFamilyParity(t *testing.T) {
	now := time.Date(2026, 12, 3, 23, 45, 0, 0, time.UTC)

	t.Run("poolChangeRevealedViableCandidate enforces cross-family guards and low-water wake", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		accs := NewAccounts()

		// Cross-family self with >50% Claude still cannot resume when error=claude and active=gemini;
		// Akalak with 0% Gemini / 95% Claude must also be ignored.
		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 60, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		akalak := seedFamilyQuotaAccount("akalak@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 95, now)
		seedModelCatalog(akalak, []string{"gemini-4-neon"}, nil, now)
		accs.Set("akalak@example.invalid", akalak)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.Quota.CandidateStaleSeconds = 3600

		crossNeed := autoSwapNeed{Family: "claude", ActiveModelFamily: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassQuota)}
		if a.poolChangeRevealedViableCandidate(context.Background(), settings, "tase10@example.invalid", "", crossNeed, false, false, now, nil) {
			t.Fatal("poolChangeRevealedViableCandidate must reject cross-family isSelf and 0 pct Gemini akalak")
		}

		// Adding a 14.4% Gemini low-water candidate wakes on Class=quota.
		tase09 := seedFamilyQuotaAccount("tase09@example.invalid", "g1-ultra-tier", "Google AI Ultra", 14.4, 90, now)
		seedModelCatalog(tase09, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase09@example.invalid", tase09)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		sameNeed := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassQuota)}
		if !a.poolChangeRevealedViableCandidate(context.Background(), settings, "tase10@example.invalid", "", sameNeed, false, false, now, nil) {
			t.Fatal("poolChangeRevealedViableCandidate must wake on 14.4% low-water candidate for quota class")
		}
	})

	t.Run("attemptExplicitFallbackSwap rejects stale fallback refreshing to 0 pct active family", func(t *testing.T) {
		reset := isoTime(now.Add(4 * time.Hour))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
				_, _ = w.Write([]byte(`{"cloudaicompanionProject":"p","paidTier":{"id":"g1-ultra-tier"}}`))
			case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
				_, _ = w.Write([]byte(`{"groups":[
					{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0,"resetTime":"` + reset + `"}]},
					{"displayName":"Claude","buckets":[{"bucketId":"claude-5h","window":"5h","remainingFraction":0.95,"resetTime":"` + reset + `"}]}
				]}`))
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		}))
		defer srv.Close()

		a, _, _ := newPhaseTestApp(t)
		a.http.cloudAPI = srv.URL + "/"
		a.http.oauthURL = srv.URL + "/oauth"
		accs := NewAccounts()

		active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 0, now)
		accs.Set("active@example.invalid", active)

		fb := seedFamilyQuotaAccount("fallback@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 95, now.Add(-2*time.Hour))
		accs.Set("fallback@example.invalid", fb)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.MinDwellSeconds = 0
		settings.Quota.CandidateStaleSeconds = 300
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(active, "token_data"), "active@example.invalid")

		need := autoSwapNeed{Family: "claude", ActiveModelFamily: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassQuota)}
		out := a.attemptExplicitFallbackSwap(context.Background(), "active@example.invalid", "fallback@example.invalid", "", need, now)
		if out.Swapped || out.Status != "no_candidate" {
			t.Fatalf("attemptExplicitFallbackSwap must reject 0%% Gemini fallback when ActiveModelFamily is gemini, got %+v", out)
		}
	})
}

func TestStaleSessionAdoptsHealthyDiskActiveBelowSwitchInPct(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	now := time.Now().UTC().Truncate(time.Second)

	setupIncidentApp := func(t *testing.T, pctTase10 float64) (*Application, *Accounts, AppSettings) {
		t.Helper()
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		accs := NewAccounts()

		tase222 := seedFamilyQuotaAccount("tasekaya222@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
		seedModelCatalog(tase222, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tasekaya222@example.invalid", tase222)

		tase10 := seedFamilyQuotaAccount("tasekaya10@example.invalid", "g1-ultra-tier", "Google AI Ultra", pctTase10, 2.28, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tasekaya10@example.invalid", tase10)

		akalak := seedFamilyQuotaAccount("akalak@example.invalid", "g1-pro-tier", "Google AI Pro", 96.97, 0, now)
		seedModelCatalog(akalak, []string{"gemini-4-neon"}, nil, now)
		accs.Set("akalak@example.invalid", akalak)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.MinDwellSeconds = 300
		settings.AutoSwap.TierPolicy = "same-tier-first"
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		return a, accs, settings
	}

	need := autoSwapNeed{
		Family:            "gemini",
		ActiveModelFamily: "gemini",
		Model:             "Orchestrator (Neon)",
		Class:             string(agyErrClassQuota),
	}

	t.Run("adopts non-hijacked diskActive at 24.26% instead of overwriting disk to lower-tier 96.97% Pro", func(t *testing.T) {
		a, accs, settings := setupIncidentApp(t, 24.26)
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-2 * time.Hour)),
			LastSwapEmail: "tasekaya10@example.invalid",
		})
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["tasekaya10@example.invalid"], "token_data"), "tasekaya10@example.invalid")

		dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tasekaya222@example.invalid", "", need, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
		if !dec.Feasible {
			t.Fatalf("evaluateReactiveSwapFeasibilityWithHint = %+v, want Feasible=true", dec)
		}
		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tasekaya222@example.invalid", "", need, now)
		if !res.Swapped || !res.Adopted || res.TargetEmail != "tasekaya10@example.invalid" {
			t.Fatalf("resolveOrAttemptAutoSwapFor = %+v, want Adopted=true TargetEmail=tasekaya10@example.invalid", res)
		}
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "tasekaya10@example.invalid") {
			t.Fatalf("disk StoredActiveEmail = %q, want tasekaya10@example.invalid (must not clobber disk to akalak)", got)
		}
	})

	t.Run("boundary at switch_out_pct (5.0%) swaps disk to healthy backup", func(t *testing.T) {
		a, accs, _ := setupIncidentApp(t, 5.0)
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-2 * time.Hour)),
			LastSwapEmail: "tasekaya10@example.invalid",
		})
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["tasekaya10@example.invalid"], "token_data"), "tasekaya10@example.invalid")

		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tasekaya222@example.invalid", "", need, now)
		if !res.Swapped || res.Adopted || res.TargetEmail != "akalak@example.invalid" {
			t.Fatalf("resolveOrAttemptAutoSwapFor = %+v, want non-adopted swap to akalak@example.invalid", res)
		}
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "akalak@example.invalid") {
			t.Fatalf("disk StoredActiveEmail = %q, want akalak@example.invalid", got)
		}
	})

	t.Run("manual switch past 15m TTL is not flagged as hijack and is adopted without reverting to older LastSwapEmail", func(t *testing.T) {
		a, accs, _ := setupIncidentApp(t, 20.0)
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["tasekaya10@example.invalid"], "token_data"), "tasekaya10@example.invalid")
		state := AutoSwapState{
			LastSwapEmail:         "akalak@example.invalid",
			LastSwapAt:            isoTime(now.Add(-30 * time.Minute)),
			LastManualSwitchEmail: "tasekaya10@example.invalid",
			LastManualSwitchAt:    isoTime(now.Add(-20 * time.Minute)),
		}
		a.saveAutoSwapState(state)

		diskTok := a.credentials.Current(context.Background())
		stored := a.credentials.StoredActiveEmail()
		if isDiskTokenHijackedForSession(accs, state, diskTok, "tasekaya10@example.invalid", stored) {
			t.Fatal("post-15m manual switch newer than LastSwapAt must not be flagged as hijacked")
		}

		res := a.resolveOrAttemptAutoSwapFor(context.Background(), "tasekaya222@example.invalid", "", need, now)
		if !res.Swapped || !res.Adopted || res.TargetEmail != "tasekaya10@example.invalid" {
			t.Fatalf("resolveOrAttemptAutoSwapFor = %+v, want Adopted=true TargetEmail=tasekaya10@example.invalid", res)
		}
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "tasekaya10@example.invalid") {
			t.Fatalf("disk StoredActiveEmail = %q, want tasekaya10@example.invalid (must not revert to akalak)", got)
		}

		// When a newer auto-swap supersedes that manual switch, disk lingering on tasekaya10 MUST still be flagged as hijacked.
		superseded := AutoSwapState{
			LastManualSwitchEmail: "tasekaya10@example.invalid",
			LastManualSwitchAt:    isoTime(now.Add(-20 * time.Minute)),
			LastSwapEmail:         "akalak@example.invalid",
			LastSwapAt:            isoTime(now.Add(-5 * time.Minute)),
		}
		if !isDiskTokenHijackedForSession(accs, superseded, diskTok, "tasekaya10@example.invalid", stored) {
			t.Fatal("stale manual account lingering after newer auto-swap must still be flagged as hijacked")
		}
	})

	t.Run("interactiveTTY ModelPolicy ask never prematurely drains for 20% diskActive lacking need.Model", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		accs := NewAccounts()

		tase222 := seedFamilyQuotaAccount("tasekaya222@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(tase222, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tasekaya222@example.invalid", tase222)

		hydroOnly := seedFamilyQuotaAccount("hydro@example.invalid", "g1-pro-tier", "Google AI Pro", 20.0, 90, now)
		seedModelCatalog(hydroOnly, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)
		accs.Set("hydro@example.invalid", hydroOnly)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.ModelPolicy = "ask"
		settings.AutoSwap.TierPolicy = "same-tier-first"
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-20 * time.Minute)),
			LastSwapEmail: "hydro@example.invalid",
		})
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(hydroOnly, "token_data"), "hydro@example.invalid")

		dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "tasekaya222@example.invalid", "", need, true, reactiveFeasibilityHint{class: agyErrClassQuota}, now)
		if dec.Feasible || dec.Status != "model_mismatch" {
			t.Fatalf("ask interactiveTTY must not report Feasible=true for model-mismatched 20%% diskActive, got %+v", dec)
		}
	})

	t.Run("storedActive mismatch within <15m manual switch is flagged hijacked and rejected", func(t *testing.T) {
		a, accs, settings := setupIncidentApp(t, 40.0)
		state := AutoSwapState{
			LastManualSwitchEmail: "tasekaya10@example.invalid",
			LastManualSwitchAt:    isoTime(now.Add(-5 * time.Minute)),
		}
		a.saveAutoSwapState(state)
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["tasekaya10@example.invalid"], "token_data"), "tasekaya222@example.invalid")

		diskTok := a.credentials.Current(context.Background())
		stored := a.credentials.StoredActiveEmail()
		if !isDiskTokenHijackedForSessionAt(accs, state, diskTok, "tasekaya10@example.invalid", stored, now) {
			t.Fatal("storedActive disagreement with diskToken during <15m manual switch must be flagged hijacked")
		}
		if res, handled := a.resolveManualOrDiskAdoption(context.Background(), settings, accs, state, "tasekaya222@example.invalid", "tasekaya10@example.invalid", "", need, now); handled {
			t.Fatalf("resolveManualOrDiskAdoption must refuse mismatched storedActive, got handled=%v res=%+v", handled, res)
		}
	})

	t.Run("empty or corrupt LastManualSwitchAt returns false instead of overriding LastSwapAt", func(t *testing.T) {
		badCases := []AutoSwapState{
			{LastManualSwitchEmail: "tasekaya10@example.invalid", LastManualSwitchAt: "", LastSwapEmail: "akalak@example.invalid", LastSwapAt: isoTime(now.Add(-5 * time.Minute))},
			{LastManualSwitchEmail: "tasekaya10@example.invalid", LastManualSwitchAt: "not-a-timestamp", LastSwapEmail: "akalak@example.invalid", LastSwapAt: isoTime(now.Add(-5 * time.Minute))},
		}
		for _, st := range badCases {
			if isManualSwitchActiveOnDiskAt(st, "tasekaya10@example.invalid", now) {
				t.Fatalf("isManualSwitchActiveOnDiskAt must return false on invalid LastManualSwitchAt=%q", st.LastManualSwitchAt)
			}
			if isManualSwitchSupersedingLastSwap(st, "tasekaya10@example.invalid") {
				t.Fatalf("isManualSwitchSupersedingLastSwap must return false on invalid LastManualSwitchAt=%q", st.LastManualSwitchAt)
			}
		}
	})
}
