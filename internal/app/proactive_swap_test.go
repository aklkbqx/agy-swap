package app

import (
	"context"
	"testing"
	"time"
)

func seedProactiveApp(t *testing.T, now time.Time, extra map[string]Account, state AutoSwapState) *Application {
	t.Helper()
	a, _, _ := newPhaseTestApp(t)
	accounts := NewAccounts()
	accounts.Set("active@example.invalid", seedQuotaAccount("active@example.invalid", "g1-pro-tier", "Google AI Pro", 3, now))
	for email, acc := range extra {
		accounts.Set(email, acc)
	}
	if err := a.store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.Quota.CandidateStaleSeconds = 600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	a.saveAutoSwapState(state)
	return a
}

func TestProactiveSwapPossible(t *testing.T) {
	now := time.Now().UTC()
	healthy := map[string]Account{"pro@example.invalid": seedQuotaAccount("pro@example.invalid", "g1-pro-tier", "Google AI Pro", 60, now)}
	need := autoSwapNeed{}

	cases := []struct {
		name  string
		extra map[string]Account
		state AutoSwapState
		want  bool
	}{
		{name: "fresh candidate above switch-in", extra: healthy, want: true},
		{name: "only candidate below switch-in", extra: map[string]Account{
			"low@example.invalid": seedQuotaAccount("low@example.invalid", "g1-pro-tier", "Google AI Pro", 20, now),
		}, want: false},
		{name: "stale candidate would be refreshed", extra: map[string]Account{
			"old@example.invalid": seedQuotaAccount("old@example.invalid", "g1-pro-tier", "Google AI Pro", 5, now.Add(-2*time.Hour)),
		}, want: true},
		{name: "no other account", want: false},
		{name: "circuit open", extra: healthy, state: AutoSwapState{CircuitOpen: true, CircuitReason: "test"}, want: false},
		{name: "dwell active", extra: healthy, state: AutoSwapState{
			LastSwapAt: isoTime(now.Add(-2 * time.Minute)), LastSwapEmail: "other@example.invalid",
		}, want: false},
		{name: "hourly budget used", extra: healthy, state: AutoSwapState{
			SwapTimestamps: []string{
				isoTime(now.Add(-50 * time.Minute)), isoTime(now.Add(-45 * time.Minute)), isoTime(now.Add(-40 * time.Minute)),
				isoTime(now.Add(-35 * time.Minute)), isoTime(now.Add(-30 * time.Minute)), isoTime(now.Add(-25 * time.Minute)),
			},
		}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := seedProactiveApp(t, now, tc.extra, tc.state)
			if got := a.proactiveSwapPossible("active@example.invalid", "", need, now); got != tc.want {
				t.Fatalf("proactiveSwapPossible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProactiveSwapPossibleNeverTripsCircuit(t *testing.T) {
	now := time.Now().UTC()
	susp := seedQuotaAccount("banned@example.invalid", "g1-pro-tier", "Google AI Pro", 0, now)
	susp["eligibility"] = map[string]any{"state": "suspended", "reason": "TOS_VIOLATION", "message": "ToS violation"}
	extra := map[string]Account{
		"pro@example.invalid":    seedQuotaAccount("pro@example.invalid", "g1-pro-tier", "Google AI Pro", 60, now),
		"banned@example.invalid": susp,
	}
	a := seedProactiveApp(t, now, extra, AutoSwapState{})
	if a.proactiveSwapPossible("active@example.invalid", "", autoSwapNeed{}, now) {
		t.Fatal("a suspended account must block a proactive swap")
	}
	if st := a.loadAutoSwapState(); st.CircuitOpen {
		t.Fatalf("dry run opened the circuit: %+v", st)
	}

	// A swap onto this account seconds ago: the real attempt would trip the
	// rapid-exhaustion breaker, the dry run only says no.
	a2 := seedProactiveApp(t, now, map[string]Account{"pro@example.invalid": extra["pro@example.invalid"]}, AutoSwapState{
		LastSwapAt: isoTime(now.Add(-20 * time.Second)), LastSwapEmail: "active@example.invalid",
	})
	if a2.proactiveSwapPossible("active@example.invalid", "", autoSwapNeed{}, now) {
		t.Fatal("rapid window must block a proactive swap")
	}
	if st := a2.loadAutoSwapState(); st.CircuitOpen {
		t.Fatalf("dry run opened the circuit: %+v", st)
	}
}

func TestProactiveSwapFallbackAwarenessForAllowFallbackAndAskTTY(t *testing.T) {
	now := time.Now().UTC()
	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}

	setup := func(t *testing.T, policy string, tty bool) (*Application, *Accounts, AppSettings) {
		t.Helper()
		a, _, _ := newPhaseTestApp(t)
		a.stdinTTY = tty
		a.stdoutTTY = tty
		a.quota = nil
		accs := NewAccounts()

		active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 8, 0, now)
		seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
		accs.Set("active@example.invalid", active)

		pro := seedFamilyQuotaAccount("tase05@example.invalid", "g1-pro-tier", "Google AI Pro", 73, 0, now)
		seedModelCatalog(pro, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)
		accs.Set("tase05@example.invalid", pro)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.ModelPolicy = policy
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		return a, accs, settings
	}

	cases := []struct {
		name   string
		policy string
		tty    bool
		want   bool
	}{
		{name: "allow-fallback non-TTY allows ready fallback", policy: "allow-fallback", tty: false, want: true},
		{name: "allow-fallback TTY allows ready fallback", policy: "allow-fallback", tty: true, want: true},
		{name: "ask on interactive TTY stays fail-closed without same-model backup", policy: "ask", tty: true, want: false},
		{name: "ask non-TTY stays fail-closed without same-model backup", policy: "ask", tty: false, want: false},
		{name: "same-model-only TTY stays fail-closed", policy: "same-model-only", tty: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, accs, settings := setup(t, tc.policy, tc.tty)
			if got := a.proactiveSwapPossible("active@example.invalid", "", need, now); got != tc.want {
				t.Fatalf("proactiveSwapPossible = %v, want %v", got, tc.want)
			}
			if got := a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "active@example.invalid", "", need, now); got != tc.want {
				t.Fatalf("ensureProactiveSwapReadyFor = %v, want %v", got, tc.want)
			}
		})
	}

	t.Run("ask on interactive TTY still allows proactive swap when same-model backup is ready", func(t *testing.T) {
		a, accs, settings := setup(t, "ask", true)
		ultra := seedFamilyQuotaAccount("ultra2@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
		seedModelCatalog(ultra, []string{"gemini-4-neon"}, nil, now)
		accs.Set("ultra2@example.invalid", ultra)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		if !a.proactiveSwapPossible("active@example.invalid", "", need, now) {
			t.Fatal("proactiveSwapPossible must be true when a same-model backup exists under ask policy")
		}
		if !a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "active@example.invalid", "", need, now) {
			t.Fatal("ensureProactiveSwapReadyFor must be true when a same-model backup exists under ask policy")
		}
	})
}
