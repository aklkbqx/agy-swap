package app

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func seedDualFamilyAccount(email, tierID, tierName string, geminiPct float64, includeThirdParty bool, thirdPartyPct float64, observedAt time.Time) Account {
	groups := []any{
		map[string]any{
			"id":   poolGemini,
			"name": "Gemini Models",
			"buckets": []any{map[string]any{
				"id": "gemini-weekly", "name": "Weekly", "window": "weekly",
				"remaining_fraction": geminiPct / 100.0,
				"reset_at":           isoTime(observedAt.Add(5 * 24 * time.Hour)),
			}},
		},
	}
	if includeThirdParty {
		groups = append(groups, map[string]any{
			"id":   poolThirdParty,
			"name": "Claude and GPT models",
			"buckets": []any{map[string]any{
				"id": "3p-weekly", "name": "Weekly", "window": "weekly",
				"remaining_fraction": thirdPartyPct / 100.0,
				"reset_at":           isoTime(observedAt.Add(3 * 24 * time.Hour)),
			}},
		})
	}
	return Account{
		"email":      email,
		"name":       email,
		"token_data": sampleTokenWithRefresh("tok-"+email, "rt-"+email, time.Now().UTC().Add(time.Hour)),
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(observedAt.UTC()),
			"tier":        map[string]any{"id": tierID, "name": tierName},
			"groups":      groups,
		},
	}
}

func saveReactiveTestSettings(t *testing.T, a *Application, configure func(*AppSettings)) {
	t.Helper()
	settings, err := a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.MinDwellSeconds = 300
	settings.AutoSwap.MaxWaitSeconds = 7200
	settings.AutoSwap.SwitchInPct = 25
	settings.Quota.CandidateStaleSeconds = 600
	if configure != nil {
		configure(&settings)
	}
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
}

func TestReactiveSwapFeasibleProductionScenario(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	saveReactiveTestSettings(t, a, nil)

	accs := NewAccounts()
	accs.Set("tasekaya10@example.invalid", seedDualFamilyAccount("tasekaya10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 97.1, true, 0, now))
	accs.Set("tasekaya222@example.invalid", seedDualFamilyAccount("tasekaya222@example.invalid", "g1-ultra-tier", "Google AI Ultra", 46.5, true, 0, now))
	accs.Set("tasekaya05@example.invalid", seedDualFamilyAccount("tasekaya05@example.invalid", "g1-pro-tier", "Google AI Pro", 100, false, 0, now))
	accs.Set("tasekaya02@example.invalid", seedDualFamilyAccount("tasekaya02@example.invalid", "g1-pro-tier", "Google AI Pro", 0.5, false, 0, now))
	accs.Set("akalak@example.invalid", seedDualFamilyAccount("akalak@example.invalid", "g1-pro-tier", "Google AI Pro", 100, true, 0, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if !a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["tasekaya10@example.invalid"], "token_data"), "tasekaya10@example.invalid") {
		t.Fatal("failed to activate tasekaya10")
	}

	settings, _ := a.loadSettings()
	if a.reactiveSwapFeasible(context.Background(), settings, "tasekaya10@example.invalid", "", autoSwapNeed{Family: "claude"}, now) {
		t.Fatal("expected claude swap to be infeasible when all accounts have 0% or no third-party quota")
	}
	if !a.reactiveSwapFeasible(context.Background(), settings, "tasekaya10@example.invalid", "", autoSwapNeed{Family: "gemini"}, now) {
		t.Fatal("expected gemini swap to be feasible with healthy Ultra/Pro backups")
	}
}

func TestReactiveSwapFeasibleGatesAndNonMutation(t *testing.T) {
	now := time.Now().UTC()

	t.Run("circuit already open", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		saveReactiveTestSettings(t, a, nil)
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		a.saveAutoSwapState(AutoSwapState{CircuitOpen: true, CircuitReason: "manual halt"})
		settings, _ := a.loadSettings()
		if a.reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now) {
			t.Fatal("expected circuit_open to make swap infeasible")
		}
	})

	t.Run("daily budget exceeded", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.MaxSwapsPerDay = 2
			s.AutoSwap.MinDwellSeconds = 0
		})
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:     isoTime(now.Add(-2 * time.Hour)),
			LastSwapEmail:  "other@example.invalid",
			SwapTimestamps: []string{isoTime(now.Add(-3 * time.Hour)), isoTime(now.Add(-2 * time.Hour))},
		})
		settings, _ := a.loadSettings()
		if a.reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now) {
			t.Fatal("expected daily budget exceeded to make swap infeasible")
		}
	})

	t.Run("suspended account returns false without tripping circuit", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.HaltOnTosViolation = true
		})
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
		susp := seedDualFamilyAccount("banned@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 0, now)
		susp["eligibility"] = map[string]any{"state": "suspended", "reason": "TOS_VIOLATION"}
		accs.Set("banned@example.invalid", susp)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		settings, _ := a.loadSettings()
		if a.reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now) {
			t.Fatal("expected suspended account to make swap infeasible")
		}
		if a.loadAutoSwapState().CircuitOpen {
			t.Fatal("feasibility check must not trip persisted circuit breaker")
		}
	})

	t.Run("rapid exhaustion returns false without tripping circuit", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		saveReactiveTestSettings(t, a, nil)
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-20 * time.Second)),
			LastSwapEmail: "a@example.invalid",
		})
		settings, _ := a.loadSettings()
		if a.reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now) {
			t.Fatal("expected rapid post-swap exhaustion to make swap infeasible")
		}
		if a.loadAutoSwapState().CircuitOpen {
			t.Fatal("feasibility check must not mutate runtime circuit state")
		}
	})

	t.Run("cooldown wait length", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		saveReactiveTestSettings(t, a, func(s *AppSettings) { s.AutoSwap.MinDwellSeconds = 0 })
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		shortCool := seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now)
		shortCool["quota_limits"] = map[string]any{
			"auto429:claude": map[string]any{
				"family": "claude", "model": "Claude", "source": cooldown429Source,
				"observed_at": isoTime(now), "reset_at": isoTime(now.Add(5 * time.Minute)),
			},
		}
		accs.Set("b@example.invalid", shortCool)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		settings, _ := a.loadSettings()
		if !a.reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "claude"}, now) {
			t.Fatal("expected short 5m cooldown (<=30m and <=max_wait) to be feasible")
		}

		reloaded, err := a.store.Load(false)
		if err != nil {
			t.Fatal(err)
		}
		longCool := seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now)
		longCool["quota_limits"] = map[string]any{
			"auto429:claude": map[string]any{
				"family": "claude", "model": "Claude", "source": cooldown429Source,
				"observed_at": isoTime(now), "reset_at": isoTime(now.Add(90 * time.Hour)),
			},
		}
		reloaded.Set("b@example.invalid", longCool)
		if err := a.store.Save(reloaded); err != nil {
			t.Fatal(err)
		}
		if a.reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "claude"}, now) {
			t.Fatal("expected 90h cooldown to be infeasible")
		}
	})

	t.Run("dwell wait checks candidate availability", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		saveReactiveTestSettings(t, a, func(s *AppSettings) { s.AutoSwap.MinDwellSeconds = 300 })
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 0, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-2 * time.Minute)),
			LastSwapEmail: "other@example.invalid",
		})
		settings, _ := a.loadSettings()
		if dec := a.evaluateReactiveSwapFeasibilityWithHint(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, false, reactiveFeasibilityHint{class: agyErrClassQuota}, now); dec.Feasible || dec.Status != "dwell_wait" {
			t.Fatalf("expected dwell_wait to not kill child prematurely, got %+v", dec)
		}
		if a.reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "claude"}, now) {
			t.Fatal("expected dwell_wait with zero healthy claude backups to be infeasible")
		}
	})

	t.Run("early adoption when another session already switched", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		saveReactiveTestSettings(t, a, nil)
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		// Session started as a@, but another window already switched disk to b@.
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["b@example.invalid"], "token_data"), "b@example.invalid")
		settings, _ := a.loadSettings()
		if !a.reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "claude"}, now) {
			t.Fatal("expected already-switched healthy disk account to be adoptable")
		}
	})
}

func TestReactiveSwapFeasibleRefreshesStaleCandidate(t *testing.T) {
	now := time.Now().UTC()
	stale := now.Add(-2 * time.Hour)
	reset := now.Add(4 * time.Hour).Format(time.RFC3339)

	var respFrac float64
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/loadCodeAssist":
			fmt.Fprint(w, `{"cloudaicompanionProject":"p","paidTier":{"id":"g1-pro-tier"}}`)
		case "/retrieveUserQuotaSummary":
			fmt.Fprintf(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9,"resetTime":%q}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-weekly","window":"weekly","remainingFraction":%v,"resetTime":%q}]}]}`, reset, respFrac, reset)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a, _, _ := newPhaseTestApp(t)
	a.http.cloudAPI = srv.URL + "/"
	saveReactiveTestSettings(t, a, func(s *AppSettings) { s.AutoSwap.MinDwellSeconds = 0 })
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 0, now))
	accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 80, stale))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
	settings, _ := a.loadSettings()

	// Stale snapshot looked like 80%, but live server returns 0% -> infeasible.
	respFrac = 0.0
	if a.reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "claude"}, now) {
		t.Fatal("expected stale candidate returning 0% on live refresh to be infeasible")
	}
	firstHits := hits.Load()
	if firstHits == 0 {
		t.Fatal("expected live refresh to hit mock server during first feasibility check")
	}

	// Reset snapshot age back to stale and make server return 80% -> feasible.
	accs2, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	accs2.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 10, stale))
	if err := a.store.Save(accs2); err != nil {
		t.Fatal(err)
	}
	respFrac = 0.8
	if !a.reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "claude"}, now) {
		t.Fatal("expected stale candidate returning 80% on live refresh to be feasible")
	}
	if hits.Load() <= firstHits {
		t.Fatalf("expected second live refresh to hit mock server (hits=%d -> %d)", firstHits, hits.Load())
	}
}

func TestCanDrainForRecovery(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	saveReactiveTestSettings(t, a, nil)
	settings, _ := a.loadSettings()
	s := &runNowSession{settings: settings}

	// recoveryHalt (e.g. same error right after a switch) must NOT drain live session.
	prevSwitch := recoveryHistory{Class: agyErrClassModelUnavailable, At: now.Add(-10 * time.Second), Step: recoverySwitch}
	if a.canDrainForRecovery(context.Background(), s, prevSwitch, "a@example.invalid", agyErrorInfo{Class: agyErrClassModelUnavailable, Model: "MODEL_X"}, "Orchestrator (Neon)", "gemini", now) {
		t.Fatal("recoveryHalt must not drain a live session")
	}
	haltDec := a.assessDrainForRecovery(context.Background(), s, prevSwitch, "a@example.invalid", agyErrorInfo{Class: agyErrClassModelUnavailable, Model: "MODEL_X"}, "Orchestrator (Neon)", "gemini", now)
	if haltDec.Feasible || haltDec.Status != "halted" || haltDec.Reason == "" {
		t.Fatalf("unexpected recoveryHalt decision: %+v", haltDec)
	}

	// Strict account-only triggers never drain or restart on transient, unknown, or short rate_limit errors.
	for _, nonAccountClass := range []agyErrorClass{agyErrClassTransient, agyErrClassUnknown, agyErrClassRateLimit} {
		dec := a.assessDrainForRecovery(context.Background(), s, recoveryHistory{}, "a@example.invalid", agyErrorInfo{Class: nonAccountClass}, "", "", now)
		if dec.Feasible || dec.Status != "halted" {
			t.Fatalf("%q must not drain live session, got %+v", nonAccountClass, dec)
		}
	}

	// recoveryRefresh with sessionEmail and quota service is permitted.
	if !a.canDrainForRecovery(context.Background(), s, recoveryHistory{}, "a@example.invalid", agyErrorInfo{Class: agyErrClassAuth}, "", "", now) {
		t.Fatal("recoveryRefresh with active session email and quota client should be permitted")
	}
}

func TestEvaluateReactiveSwapFeasibilityReportsReasons(t *testing.T) {
	now := time.Now().UTC()

	t.Run("circuit open", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		saveReactiveTestSettings(t, a, nil)
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		a.saveAutoSwapState(AutoSwapState{CircuitOpen: true, CircuitReason: "rapid exhaustion"})
		settings, _ := a.loadSettings()
		dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
		if dec.Feasible || dec.Status != "circuit_open" || !strings.Contains(dec.Reason, "auto-swap reset") {
			t.Fatalf("unexpected circuit_open decision: %+v", dec)
		}
	})

	t.Run("daily budget exceeded", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.MaxSwapsPerDay = 2
			s.AutoSwap.MinDwellSeconds = 0
		})
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:     isoTime(now.Add(-2 * time.Hour)),
			LastSwapEmail:  "other@example.invalid",
			SwapTimestamps: []string{isoTime(now.Add(-3 * time.Hour)), isoTime(now.Add(-2 * time.Hour))},
		})
		settings, _ := a.loadSettings()
		dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
		if dec.Feasible || dec.Status != "daily_budget_exceeded" {
			t.Fatalf("unexpected daily_budget_exceeded decision: %+v", dec)
		}
	})

	t.Run("no candidate meets switch_in_pct", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.MinDwellSeconds = 0
			s.AutoSwap.SwitchInPct = 25
		})
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 10, true, 0, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		settings, _ := a.loadSettings()
		dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
		if dec.Feasible || dec.Status != "no_candidate" {
			t.Fatalf("unexpected no_candidate decision: %+v", dec)
		}
	})
}

func TestFormatAutoSwapCircuitOpenWarning(t *testing.T) {
	if got := formatAutoSwapCircuitOpenWarning(AutoSwapState{CircuitOpen: false}, false); got != "" {
		t.Fatalf("expected empty warning when circuit closed, got %q", got)
	}
	got := formatAutoSwapCircuitOpenWarning(AutoSwapState{
		CircuitOpen:   true,
		CircuitReason: "rapid exhaustion on a@example.invalid",
	}, false)
	for _, want := range []string{"circuit breaker OPEN", "rapid exhaustion on a@example.invalid", "agy-swap auto-swap reset"} {
		if !strings.Contains(got, want) {
			t.Fatalf("warning %q missing %q", got, want)
		}
	}
}

func TestWarnAutoSwapCircuitOpen(t *testing.T) {
	a, _, errOut := newPhaseTestApp(t)
	a.warnAutoSwapCircuitOpen()
	if errOut.Len() != 0 {
		t.Fatalf("expected no warning when circuit closed, got %q", errOut.String())
	}

	a.saveAutoSwapState(AutoSwapState{
		CircuitOpen:   true,
		CircuitReason: "rapid exhaustion on a@example.invalid",
	})
	a.warnAutoSwapCircuitOpen()
	got := errOut.String()
	for _, want := range []string{"circuit breaker OPEN", "agy-swap auto-swap reset"} {
		if !strings.Contains(got, want) {
			t.Fatalf("warnAutoSwapCircuitOpen() output %q missing %q", got, want)
		}
	}
}

func TestChildTriggerBlockedRecordedAndClearedOnTrigger(t *testing.T) {
	trig := &childTrigger{}
	trig.setBlocked("circuit_open", "auto-swap circuit breaker is open")
	snap := trig.snapshot()
	if snap.Class != agyErrClassNone || snap.BlockedStatus != "circuit_open" || snap.BlockedReason == "" {
		t.Fatalf("unexpected blocked snapshot: %+v", snap)
	}
	if !trig.set(agyErrorInfo{Class: agyErrClassQuota}, "Orchestrator (Neon)", "gemini") {
		t.Fatal("expected set to succeed after setBlocked")
	}
	snap = trig.snapshot()
	if snap.Class != agyErrClassQuota || snap.BlockedStatus != "" || snap.BlockedReason != "" {
		t.Fatalf("expected set to clear blocked status/reason, got %+v", snap)
	}
}

func TestReactiveSwapGuardAllowFallbackFeasible(t *testing.T) {
	now := time.Now().UTC()
	neon := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}

	t.Run("ready fallback is feasible under allow-fallback", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.MinDwellSeconds = 0
			s.AutoSwap.ModelPolicy = "allow-fallback"
		})
		accs := NewAccounts()
		accs.Set("a@example.invalid", withModelCatalog(seedDualFamilyAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, true, 0, now), []any{"gemini-4-neon"}, nil))
		accs.Set("fb@example.invalid", withModelCatalog(seedDualFamilyAccount("fb@example.invalid", "g1-pro-tier", "Google AI Pro", 85, true, 85, now), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"}))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		settings, _ := a.loadSettings()

		dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "a@example.invalid", "", neon, now)
		if !dec.Feasible {
			t.Fatalf("allow-fallback with ready fallback must be feasible, got %+v", dec)
		}
	})

	t.Run("low quota fallback is infeasible under allow-fallback", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.MinDwellSeconds = 0
			s.AutoSwap.ModelPolicy = "allow-fallback"
			s.AutoSwap.SwitchInPct = 25
		})
		accs := NewAccounts()
		accs.Set("a@example.invalid", withModelCatalog(seedDualFamilyAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, true, 0, now), []any{"gemini-4-neon"}, nil))
		accs.Set("fb@example.invalid", withModelCatalog(seedDualFamilyAccount("fb@example.invalid", "g1-pro-tier", "Google AI Pro", 10, true, 10, now), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"}))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		settings, _ := a.loadSettings()

		dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "a@example.invalid", "", neon, now)
		if dec.Feasible {
			t.Fatalf("fallback below switch_in_pct must be infeasible, got %+v", dec)
		}
	})

	t.Run("diskActive fallback is adoptably feasible under allow-fallback", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.MinDwellSeconds = 0
			s.AutoSwap.ModelPolicy = "allow-fallback"
		})
		accs := NewAccounts()
		accs.Set("a@example.invalid", withModelCatalog(seedDualFamilyAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, true, 0, now), []any{"gemini-4-neon"}, nil))
		accs.Set("fb@example.invalid", withModelCatalog(seedDualFamilyAccount("fb@example.invalid", "g1-pro-tier", "Google AI Pro", 85, true, 85, now), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"}))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		// Another terminal already switched disk to fb@.
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["fb@example.invalid"], "token_data"), "fb@example.invalid")
		settings, _ := a.loadSettings()

		dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "a@example.invalid", "", neon, now)
		if !dec.Feasible {
			t.Fatalf("already-active healthy fallback must be feasible under allow-fallback, got %+v", dec)
		}
	})
}

func TestReactiveSwapGuardSerializesConcurrentRefreshes(t *testing.T) {
	now := time.Now().UTC()
	stale := now.Add(-2 * time.Hour)
	reset := now.Add(4 * time.Hour).Format(time.RFC3339)

	const workers = 6
	allStarted := make(chan struct{})
	var startedCount atomic.Int32
	var quotaHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/loadCodeAssist":
			fmt.Fprint(w, `{"cloudaicompanionProject":"p","paidTier":{"id":"g1-pro-tier"}}`)
		case "/retrieveUserQuotaSummary":
			quotaHits.Add(1)
			<-allStarted
			fmt.Fprintf(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9,"resetTime":%q}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.8,"resetTime":%q}]}]}`, reset, reset)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a, _, _ := newPhaseTestApp(t)
	a.http.cloudAPI = srv.URL + "/"
	saveReactiveTestSettings(t, a, func(s *AppSettings) { s.AutoSwap.MinDwellSeconds = 0 })
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 0, now))
	accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 10, stale))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
	settings, _ := a.loadSettings()

	// Spawn independent Application instances over the same disk paths to
	// simulate separate concurrent terminals (no shared in-process singleflight).
	apps := make([]*Application, workers)
	for i := 0; i < workers; i++ {
		var outBuf, errBuf bytes.Buffer
		st := NewStore(a.paths)
		httpSvc := NewHTTPService(&errBuf)
		httpSvc.cloudAPI = srv.URL + "/"
		v := NewAccountVault(a.paths)
		qs := NewQuotaService(httpSvc, st)
		qs.SetVault(v)
		apps[i] = &Application{
			Version:     a.Version,
			In:          strings.NewReader(""),
			Out:         &outBuf,
			Err:         &errBuf,
			paths:       a.paths,
			store:       st,
			credentials: NewCredentials(a.paths),
			vault:       v,
			http:        httpSvc,
			quota:       qs,
		}
	}

	var wg sync.WaitGroup
	wg.Add(workers)
	results := make([]bool, workers)
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			if startedCount.Add(1) == workers {
				close(allStarted)
			}
			results[i] = apps[i].reactiveSwapFeasible(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "claude"}, now)
		}()
	}
	wg.Wait()

	for i, ok := range results {
		if !ok {
			t.Fatalf("worker %d got infeasible, want feasible", i)
		}
	}
	if got := quotaHits.Load(); got != 1 {
		t.Fatalf("expected concurrent reactive probes to coalesce to 1 live quota refresh, got %d", got)
	}
}

func TestReactiveBlockedNotifierRateLimitsAndFormatsRawTTY(t *testing.T) {
	base := time.Date(2026, 12, 3, 13, 10, 0, 0, time.UTC)

	var rawBuf bytes.Buffer
	n := newReactiveBlockedNotifier(&rawBuf, false, true)
	if !n.notify("model_mismatch", "no backup account can run Gemini 4 Neon (XHigh)", base) {
		t.Fatal("first blocked notice must emit")
	}
	if !strings.HasPrefix(rawBuf.String(), "\r\n") || !strings.HasSuffix(rawBuf.String(), "\r\n") {
		t.Fatalf("rawTTY notice must wrap with CRLF to avoid raw-mode staircase corruption: %q", rawBuf.String())
	}
	if !strings.Contains(rawBuf.String(), "model_mismatch") || !strings.Contains(rawBuf.String(), "Gemini 4 Neon") {
		t.Fatalf("unexpected notice text: %q", rawBuf.String())
	}

	// Same status+reason within 60s must be rate-limited.
	if n.notify("model_mismatch", "no backup account can run Gemini 4 Neon (XHigh)", base.Add(30*time.Second)) {
		t.Fatal("duplicate blocked notice within 60s must be suppressed")
	}

	// Reason change emits immediately even within 60s.
	if !n.notify("no_candidate", "no candidate meets switch_in_pct (>= 25%)", base.Add(35*time.Second)) {
		t.Fatal("changed status/reason must emit immediately")
	}

	// Same status+reason after >= 60s emits again.
	if !n.notify("no_candidate", "no candidate meets switch_in_pct (>= 25%)", base.Add(96*time.Second)) {
		t.Fatal("repeated notice after >=60s should re-emit")
	}

	// Non-rawTTY uses plain LF without leading CRLF.
	var plainBuf bytes.Buffer
	plain := newReactiveBlockedNotifier(&plainBuf, false, false)
	if !plain.notify("circuit_open", "safety halt", base) {
		t.Fatal("plain notifier must emit")
	}
	if strings.Contains(plainBuf.String(), "\r\n") || !strings.HasSuffix(plainBuf.String(), "\n") {
		t.Fatalf("non-rawTTY notice should use plain LF: %q", plainBuf.String())
	}
}

func TestAdmitReactiveRecoveryWithNotifierSavesPayloadAndClearsOnFeasible(t *testing.T) {
	base := time.Date(2026, 12, 3, 13, 10, 0, 0, time.UTC)
	cache := newReactiveGuardCache()
	var errBuf bytes.Buffer
	notifier := newReactiveBlockedNotifier(&errBuf, false, false)
	trig := &childTrigger{}

	info := agyErrorInfo{
		Class:   agyErrClassQuota,
		Action:  agyErrActionSwitch,
		Family:  "gemini",
		ResetIn: 4*time.Hour + 44*time.Minute,
	}
	feasible := false
	assess := func(_ context.Context, _ agyErrorInfo, _, _ string) reactiveSwapDecision {
		if !feasible {
			return reactiveSwapDecision{Feasible: false, Status: "model_mismatch", Reason: "no backup account can run Gemini 4 Neon (XHigh)"}
		}
		return reactiveSwapDecision{Feasible: true}
	}

	if admitReactiveRecoveryWithNotifier(context.Background(), cache, notifier, assess, trig, info, "Gemini 4 Neon (XHigh)", "gemini", base) {
		t.Fatal("expected first call to be blocked")
	}
	if !trig.isBlocked() {
		t.Fatal("expected trig.isBlocked() to be true")
	}
	blocked, ok := trig.blockedSnapshot()
	if !ok || blocked.info.ResetIn != info.ResetIn || blocked.label != "Gemini 4 Neon (XHigh)" || blocked.family != "gemini" {
		t.Fatalf("unexpected blocked snapshot: %+v, ok=%v", blocked, ok)
	}
	if !strings.Contains(errBuf.String(), "model_mismatch") {
		t.Fatalf("expected live warning in stderr, got %q", errBuf.String())
	}

	// Clearing the negative cache entry (simulating disk change) lets the
	// immediate re-evaluation pass once a backup becomes feasible.
	feasible = true
	cache.clear(reactiveGuardKey{class: info.Class, family: "gemini", model: "Gemini 4 Neon (XHigh)"})
	if !admitReactiveRecoveryWithNotifier(context.Background(), cache, notifier, assess, trig, info, "Gemini 4 Neon (XHigh)", "gemini", base.Add(2*time.Second)) {
		t.Fatal("expected re-evaluation after cache clear to admit recovery")
	}
	if trig.isBlocked() {
		t.Fatal("expected admitted recovery to clear blocked state")
	}
}

func TestEvaluateReactiveSwapFeasibilityAskAdmitsDiskActiveFallback(t *testing.T) {
	now := time.Now().UTC()
	neon := autoSwapNeed{Family: "gemini", Model: "Gemini 4 Neon (XHigh)"}

	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	saveReactiveTestSettings(t, a, func(s *AppSettings) {
		s.AutoSwap.MinDwellSeconds = 0
		s.AutoSwap.ModelPolicy = "ask"
	})
	accs := NewAccounts()
	accs.Set("a@example.invalid", withModelCatalog(seedDualFamilyAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, true, 0, now), []any{"gemini-4-neon"}, nil))
	accs.Set("fb@example.invalid", withModelCatalog(seedDualFamilyAccount("fb@example.invalid", "g1-pro-tier", "Google AI Pro", 73, false, 0, now), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"}))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	// Another terminal switched disk to the Pro fallback fb@.
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["fb@example.invalid"], "token_data"), "fb@example.invalid")
	settings, _ := a.loadSettings()

	dec := a.evaluateReactiveSwapFeasibilityWithTTY(context.Background(), settings, "a@example.invalid", "", neon, true, now)
	if !dec.Feasible {
		t.Fatalf("interactive ask policy must admit ready diskActive fallback, got %+v", dec)
	}
}

func TestEvaluateReactiveSwapFeasibilityDoesNotRestoreStaleLastSwapOnManualSavedSession(t *testing.T) {
	now := time.Now().UTC()
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	saveReactiveTestSettings(t, a, func(s *AppSettings) {
		s.AutoSwap.MaxSwapsPerDay = 2
		s.AutoSwap.MinDwellSeconds = 0
		s.AutoSwap.MaxWaitSeconds = 300
	})
	accs := NewAccounts()
	accs.Set("manual@example.invalid", seedDualFamilyAccount("manual@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 0, now))
	accs.Set("older@example.invalid", seedDualFamilyAccount("older@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	// Disk and running session both agree on saved account manual@example.invalid,
	// while runtime-state.json still points at older@example.invalid and daily budget is spent.
	if !a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["manual@example.invalid"], "token_data"), "manual@example.invalid") {
		t.Fatal("failed to activate manual@example.invalid")
	}
	a.saveAutoSwapState(AutoSwapState{
		LastSwapAt:     isoTime(now.Add(-2 * time.Hour)),
		LastSwapEmail:  "older@example.invalid",
		SwapTimestamps: []string{isoTime(now.Add(-3 * time.Hour)), isoTime(now.Add(-2 * time.Hour))},
	})
	settings, _ := a.loadSettings()

	dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "manual@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
	if dec.Feasible || dec.Status != "daily_budget_exceeded" {
		t.Fatalf("expected manual saved session not to short-circuit Feasible via stale LastSwapEmail, got %+v", dec)
	}
}

func TestReactiveGuardStaleSnapshotWithResetInAdmitsWaitScreen(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 8, 19, 0, time.UTC)
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	saveReactiveTestSettings(t, a, func(s *AppSettings) {
		s.AutoSwap.MinDwellSeconds = 0
		s.AutoSwap.MaxWaitSeconds = 7200 // 2h
		s.AutoSwap.ModelPolicy = "same-model-only"
		s.AutoSwap.SwitchInPct = 25
	})
	accs := NewAccounts()
	// Active Ultra account has STALE non-zero snapshot (50%!) because accounts.json
	// has not refreshed yet when the 429 "Resets in 1h33m45s" hits.
	accs.Set("ultra@example.invalid", withModelCatalog(seedDualFamilyAccount("ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", 50, true, 0, now.Add(-2*time.Minute)), []any{"gemini-4-neon-xhigh"}, nil))
	// Standby Pro has Neon disabled; standby Pro 2 is below SwitchInPct (12% < 25%).
	accs.Set("pro-disabled@example.invalid", withModelCatalog(seedDualFamilyAccount("pro-disabled@example.invalid", "g1-pro-tier", "Google AI Pro", 73, false, 0, now), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"}))
	accs.Set("pro-low@example.invalid", withModelCatalog(seedDualFamilyAccount("pro-low@example.invalid", "g1-pro-tier", "Google AI Pro", 12, true, 90, now), []any{"gemini-4-neon-xhigh"}, nil))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["ultra@example.invalid"], "token_data"), "ultra@example.invalid")

	settings, _ := a.loadSettings()
	s := &runNowSession{settings: settings, interactiveTTY: true}
	info := agyErrorInfo{
		Class:   agyErrClassQuota,
		Action:  agyErrActionSwitch,
		Family:  "gemini",
		ResetIn: 93*time.Minute + 45*time.Second,
	}
	dec := a.assessDrainForRecovery(context.Background(), s, recoveryHistory{}, "ultra@example.invalid", info, "Gemini 4 Neon (XHigh)", "gemini", now)
	if !dec.Feasible {
		t.Fatalf("expected stale-snapshot active account with ResetIn=1h33m45s <= 2h to admit wait screen, got %+v", dec)
	}
	// Disk accounts.json must NOT be mutated by feasibility check.
	reloaded, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if getMap(reloaded.ByEmail["ultra@example.invalid"]["quota_limits"]) != nil {
		t.Fatalf("assessDrainForRecovery must not persist virtual 429 cooldown to disk")
	}
}

func TestReactiveGuardDiskActiveDiffersFromSessionEmailUsesTriggerEmailForRecoveryAndTier(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 8, 19, 0, time.UTC)
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	saveReactiveTestSettings(t, a, func(s *AppSettings) {
		s.AutoSwap.MinDwellSeconds = 0
		s.AutoSwap.MaxWaitSeconds = 7200
		s.AutoSwap.TierPolicy = "same-tier-only"
		s.AutoSwap.ModelPolicy = "same-model-only"
		s.AutoSwap.SwitchInPct = 25
	})
	accs := NewAccounts()
	// Session runs on protected Ultra account resetting in 1h30m.
	ultra := seedDualWindowPoolAccount("ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, now.Add(90*time.Minute), 28, now.Add(6*24*time.Hour), now)
	ultra["protected"] = true
	accs.Set("ultra@example.invalid", withModelCatalog(ultra, []any{"gemini-4-neon-xhigh"}, nil))
	// Another terminal left diskActive on low Pro account (9% < 25%, resets in 6d).
	accs.Set("pro-disk@example.invalid", withModelCatalog(seedDualFamilyAccount("pro-disk@example.invalid", "g1-pro-tier", "Google AI Pro", 9, true, 90, now), []any{"gemini-4-neon-xhigh"}, nil))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["pro-disk@example.invalid"], "token_data"), "pro-disk@example.invalid")

	settings, _ := a.loadSettings()
	s := &runNowSession{settings: settings, interactiveTTY: true}
	info := agyErrorInfo{Class: agyErrClassQuota, Action: agyErrActionSwitch, Family: "gemini", ResetIn: 90 * time.Minute}
	dec := a.assessDrainForRecovery(context.Background(), s, recoveryHistory{}, "ultra@example.invalid", info, "Gemini 4 Neon (XHigh)", "gemini", now)
	if !dec.Feasible {
		t.Fatalf("expected protected Ultra sessionEmail to remain eligible for same-account reset wait when diskActive is Pro, got %+v", dec)
	}
}

func TestReactiveGuardDwellLookaheadUsesCheckNowForPct(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	saveReactiveTestSettings(t, a, func(s *AppSettings) {
		s.AutoSwap.MinDwellSeconds = 300
		s.AutoSwap.MaxWaitSeconds = 7200
		s.AutoSwap.SwitchInPct = 25
	})
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 0, now))
	// Backup b@ has 5h=0% resetting in 60s (before dwell ends in 240s!), weekly=80%.
	// At now (t=0), b@ is 0%; at checkNow (t=+240s), b@ has rebounded to weekly=80%!
	b := seedDualWindowPoolAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 0, now.Add(60*time.Second), 80, now.Add(5*24*time.Hour), now)
	accs.Set("b@example.invalid", b)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
	// Last swap was 60s ago -> 240s dwell remaining -> checkNow = now + 240s.
	a.saveAutoSwapState(AutoSwapState{
		LastSwapAt:    isoTime(now.Add(-60 * time.Second)),
		LastSwapEmail: "other@example.invalid",
	})
	settings, _ := a.loadSettings()

	dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
	if dec.Feasible || dec.Status != "dwell_wait" {
		t.Fatalf("expected dwell_wait during active dwell instead of premature child kill, got %+v", dec)
	}
}

func TestReactiveGuardPreChecksPingPongCascadeAndZeroProgressWithoutMutatingCircuit(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	t.Run("ping-pong loop blocked before drain without tripping persisted circuit", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.MinDwellSeconds = 300
			s.AutoSwap.MaxWaitSeconds = 300
		})
		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
		// Previous transition b -> a occurred 400s ago (< 2*minDwell=600s, > minDwell=300s).
		// Swapping a -> b now would immediately trip ping-pong!
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-400 * time.Second)),
			LastSwapEmail: "a@example.invalid",
			RecentTransitions: []AutoSwapTransition{
				{From: "b@example.invalid", To: "a@example.invalid", At: isoTime(now.Add(-400 * time.Second)), Class: "quota"},
			},
		})
		settings, _ := a.loadSettings()
		dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
		if dec.Feasible || dec.Status != "circuit_open" || !strings.Contains(dec.Reason, "ping-pong") {
			t.Fatalf("expected ping-pong pre-check block, got %+v", dec)
		}
		if a.loadAutoSwapState().CircuitOpen {
			t.Fatal("reactive feasibility check must not mutate persisted CircuitOpen")
		}
	})

	t.Run("cascade-3 distinct failures blocked before drain", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.MinDwellSeconds = 300
			s.AutoSwap.MaxWaitSeconds = 300
		})
		accs := NewAccounts()
		accs.Set("c@example.invalid", seedDualFamilyAccount("c@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 0, now))
		accs.Set("d@example.invalid", seedDualFamilyAccount("d@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["c@example.invalid"], "token_data"), "c@example.invalid")
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-350 * time.Second)),
			LastSwapEmail: "c@example.invalid",
			RecentTransitions: []AutoSwapTransition{
				{From: "a@example.invalid", To: "b@example.invalid", At: isoTime(now.Add(-500 * time.Second)), Class: "permission"},
				{From: "b@example.invalid", To: "c@example.invalid", At: isoTime(now.Add(-350 * time.Second)), Class: "permission"},
			},
		})
		settings, _ := a.loadSettings()
		dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "c@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
		if dec.Feasible || dec.Status != "circuit_open" || !strings.Contains(dec.Reason, "distinct accounts failed") {
			t.Fatalf("expected cascade-3 pre-check block, got %+v", dec)
		}
		if a.loadAutoSwapState().CircuitOpen {
			t.Fatal("reactive feasibility check must not mutate persisted CircuitOpen")
		}
	})
}

func TestReactiveGuardAdoptionRespectsTierPolicyAndProfile(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 8, 19, 0, time.UTC)

	t.Run("same-tier-only rejects mismatched-tier diskActive and LastSwapEmail adoption", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.TierPolicy = "same-tier-only"
			s.AutoSwap.ModelPolicy = "allow-fallback"
			s.AutoSwap.MinDwellSeconds = 0
			s.AutoSwap.MaxWaitSeconds = 300
		})
		accs := NewAccounts()
		accs.Set("ultra@example.invalid", withModelCatalog(seedDualFamilyAccount("ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, true, 0, now), []any{"gemini-4-neon-xhigh"}, nil))
		accs.Set("pro-disk@example.invalid", withModelCatalog(seedDualFamilyAccount("pro-disk@example.invalid", "g1-pro-tier", "Google AI Pro", 85, true, 85, now), []any{"gemini-4-neon-xhigh"}, nil))
		accs.Set("pro-last@example.invalid", withModelCatalog(seedDualFamilyAccount("pro-last@example.invalid", "g1-pro-tier", "Google AI Pro", 80, true, 80, now), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"}))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		// Peer terminal moved disk active to Pro while this session is Ultra.
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["pro-disk@example.invalid"], "token_data"), "pro-disk@example.invalid")
		a.saveAutoSwapState(AutoSwapState{LastSwapAt: isoTime(now.Add(-10 * time.Second)), LastSwapEmail: "pro-last@example.invalid"})
		settings, _ := a.loadSettings()

		dec := a.evaluateReactiveSwapFeasibilityWithTTY(context.Background(), settings, "ultra@example.invalid", "", autoSwapNeed{Model: "Gemini 4 Neon (XHigh)", Family: "gemini"}, true, now)
		if dec.Feasible {
			t.Fatalf("same-tier-only must not adopt mismatched-tier Pro diskActive/LastSwapEmail, got %+v", dec)
		}
	})

	t.Run("scoped profile rejects out-of-profile diskActive and LastSwapEmail adoption", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.TierPolicy = "same-tier-first"
			s.AutoSwap.ModelPolicy = "ask"
			s.AutoSwap.MinDwellSeconds = 0
			s.AutoSwap.MaxWaitSeconds = 300
			s.Profiles = map[string]Profile{
				"work": {Account: "work@example.invalid"},
			}
		})
		accs := NewAccounts()
		accs.Set("work@example.invalid", withModelCatalog(seedDualFamilyAccount("work@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 0, now), []any{"gemini-4-neon-xhigh"}, nil))
		accs.Set("personal-disk@example.invalid", withModelCatalog(seedDualFamilyAccount("personal-disk@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"}))
		accs.Set("personal-last@example.invalid", withModelCatalog(seedDualFamilyAccount("personal-last@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now), []any{"gemini-4-neon-xhigh"}, nil))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["personal-disk@example.invalid"], "token_data"), "personal-disk@example.invalid")
		a.saveAutoSwapState(AutoSwapState{LastSwapAt: isoTime(now.Add(-10 * time.Second)), LastSwapEmail: "personal-last@example.invalid"})
		settings, _ := a.loadSettings()

		dec := a.evaluateReactiveSwapFeasibilityWithTTY(context.Background(), settings, "work@example.invalid", "work", autoSwapNeed{Model: "Gemini 4 Neon (XHigh)", Family: "gemini"}, true, now)
		if dec.Feasible {
			t.Fatalf("scoped profile 'work' must not adopt out-of-profile diskActive/LastSwapEmail, got %+v", dec)
		}
	})
}

func TestReactiveGuardCacheConcurrentAccess(t *testing.T) {
	cache := newReactiveGuardCache()
	now := time.Date(2026, 12, 15, 18, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 300; i++ {
				key := reactiveGuardKey{
					class:  agyErrClassQuota,
					family: fmt.Sprintf("fam-%d", (id+i)%4),
					model:  fmt.Sprintf("model-%d", i%3),
				}
				ts := now.Add(time.Duration(i) * 100 * time.Millisecond)
				cache.block(key, ts)
				_ = cache.isBlocked(key, ts.Add(time.Duration(i%20)*time.Second))
				if i%5 == 0 {
					cache.clear(key)
				}
			}
		}(g)
	}
	wg.Wait()
}
