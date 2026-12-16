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

func TestProactiveSwapQuietTurnBoundaryGuards(t *testing.T) {
	origNow := autoSwapNow
	now := time.Date(2026, 12, 3, 23, 15, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() { autoSwapNow = origNow })

	t.Run("dual-family guard rejects 0 pct active-family backup both fresh and after stale refresh", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		accs := NewAccounts()

		active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 5, now)
		seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
		accs.Set("active@example.invalid", active)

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
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(active, "token_data"), "active@example.invalid")

		need := autoSwapNeed{
			Family:            "claude",
			ActiveModelFamily: "gemini",
			Model:             "Orchestrator (Neon)",
			Class:             string(agyErrClassProactive),
		}
		if a.proactiveSwapPossible("active@example.invalid", "", need, now) {
			t.Fatal("proactiveSwapPossible must reject 0 pct Gemini Akalak when ActiveModelFamily is gemini")
		}
		if a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "active@example.invalid", "", need, now) {
			t.Fatal("ensureProactiveSwapReadyFor must reject 0 pct Gemini Akalak when ActiveModelFamily is gemini")
		}

		// Stale backup claiming 90% Gemini / 95% Claude must fail ensureProactiveSwapReadyFor once refresh sees 0% Gemini.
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

		a2, _, _ := newPhaseTestApp(t)
		a2.http.cloudAPI = srv.URL + "/"
		a2.http.oauthURL = srv.URL + "/oauth"
		accs2 := NewAccounts()
		accs2.Set("active@example.invalid", active)
		staleAkalak := seedFamilyQuotaAccount("akalak@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 95, now.Add(-2*time.Hour))
		seedModelCatalog(staleAkalak, []string{"gemini-4-neon"}, nil, now)
		accs2.Set("akalak@example.invalid", staleAkalak)
		if err := a2.store.Save(accs2); err != nil {
			t.Fatal(err)
		}
		settings2, _ := a2.loadSettings()
		settings2.AutoSwap.SwitchInPct = 25
		settings2.AutoSwap.SwitchOutPct = 5
		settings2.Quota.CandidateStaleSeconds = 300
		if err := a2.store.SaveSettings(settings2); err != nil {
			t.Fatal(err)
		}
		_ = a2.credentials.ApplyWithoutReload(context.Background(), getString(active, "token_data"), "active@example.invalid")

		if a2.ensureProactiveSwapReadyFor(context.Background(), accs2, settings2, "active@example.invalid", "", need, now) {
			t.Fatal("ensureProactiveSwapReadyFor must reject stale backup that refreshes to 0% active family")
		}
	})

	t.Run("low-water guard keeps proactive mode quiet below switch_in_pct", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		accs := NewAccounts()

		active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 8, 90, now)
		seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
		accs.Set("active@example.invalid", active)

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
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(active, "token_data"), "active@example.invalid")

		need := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassProactive)}
		if a.proactiveSwapPossible("active@example.invalid", "", need, now) {
			t.Fatal("proactiveSwapPossible must stay quiet when only backup is 14.4% (< SwitchInPct)")
		}
		if a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "active@example.invalid", "", need, now) {
			t.Fatal("ensureProactiveSwapReadyFor must stay quiet when only backup is 14.4% (< SwitchInPct)")
		}
	})

	t.Run("manual-switch guard blocks clobbering disk switch and enforces dwell on manual target", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		accs := NewAccounts()

		active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 8, 90, now)
		seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
		accs.Set("active@example.invalid", active)

		manual := seedFamilyQuotaAccount("manual@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 90, now)
		seedModelCatalog(manual, []string{"gemini-4-neon"}, nil, now)
		accs.Set("manual@example.invalid", manual)

		third := seedFamilyQuotaAccount("third@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
		seedModelCatalog(third, []string{"gemini-4-neon"}, nil, now)
		accs.Set("third@example.invalid", third)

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

		// User manually switched disk to manual@example.invalid while session is on active@example.invalid.
		if !a.applyAccountWithMode(context.Background(), getString(manual, "token_data"), "manual@example.invalid", "manual") {
			t.Fatal("manual switch failed")
		}

		need := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassProactive)}
		if a.proactiveSwapPossible("active@example.invalid", "", need, now) {
			t.Fatal("proactiveSwapPossible must stay quiet when user manually switched disk to another account")
		}
		if a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "active@example.invalid", "", need, now) {
			t.Fatal("ensureProactiveSwapReadyFor must stay quiet when user manually switched disk to another account")
		}

		// When session is running ON the manually switched account within MinDwellSeconds (2m < 5m), stay quiet.
		if a.proactiveSwapPossible("manual@example.invalid", "", need, now.Add(2*time.Minute)) {
			t.Fatal("proactiveSwapPossible must honor MinDwellSeconds after manual switch")
		}
		if a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "manual@example.invalid", "", need, now.Add(2*time.Minute)) {
			t.Fatal("ensureProactiveSwapReadyFor must honor MinDwellSeconds after manual switch")
		}

		// After MinDwellSeconds elapses (6m > 5m) with fresh quota snapshots, proactive mode can use confirmed >= SwitchInPct backup.
		afterDwell := now.Add(6 * time.Minute)
		freshThird := seedFamilyQuotaAccount("third@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, afterDwell)
		seedModelCatalog(freshThird, []string{"gemini-4-neon"}, nil, afterDwell)
		if latest, loadErr := a.store.Load(false); loadErr == nil && latest != nil {
			accs = latest
		}
		accs.Set("third@example.invalid", freshThird)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		if !a.proactiveSwapPossible("manual@example.invalid", "", need, afterDwell) {
			t.Fatal("proactiveSwapPossible should allow swap after manual-switch dwell expires")
		}
		if !a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "manual@example.invalid", "", need, afterDwell) {
			t.Fatal("ensureProactiveSwapReadyFor should allow swap after manual-switch dwell expires")
		}
	})

	t.Run("proactiveCompactor attemptOutcome does not inject /compact when blocked by manual switch", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		accs := NewAccounts()

		active := seedFamilyQuotaAccount(compactTestEmail, "g1-ultra-tier", "Google AI Ultra", 8, 90, now)
		seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
		accs.Set(compactTestEmail, active)

		manual := seedFamilyQuotaAccount("manual@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 90, now)
		seedModelCatalog(manual, []string{"gemini-4-neon"}, nil, now)
		accs.Set("manual@example.invalid", manual)

		third := seedFamilyQuotaAccount("third@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
		seedModelCatalog(third, []string{"gemini-4-neon"}, nil, now)
		accs.Set("third@example.invalid", third)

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
		if !a.applyAccountWithMode(context.Background(), getString(manual, "token_data"), "manual@example.invalid", "manual") {
			t.Fatal("manual switch failed")
		}

		home, convID := a.paths.Home, "conv-quiet-manual"
		writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn})
		p := newTestCompactor(home, convID, 8, true)
		p.verifySwapReady = func(ctx context.Context, email string, need autoSwapNeed) bool {
			return a.ensureProactiveSwapReadyFor(ctx, nil, settings, email, "", need, now)
		}
		p.reverifyBeforeSwap = p.verifySwapReady
		b, term := newTestBridge(false)
		var swaps atomic.Int32
		sess := compactTestSession(b, &swaps)
		time.Sleep(2 * p.timing.Idle)
		plan, ok := p.eligible(sess)
		if !ok {
			t.Fatal("expected local conditions eligible before pre-inject verify")
		}
		p.attemptOutcome(context.Background(), make(chan struct{}), sess, plan)
		if strings.Contains(term.written(), "/compact") {
			t.Fatalf("proactiveCompactor must NOT inject /compact when manual-switch guard blocks swap, wrote %q", term.written())
		}
		if swaps.Load() != 0 {
			t.Fatalf("swaps = %d, want 0 when blocked by manual-switch guard", swaps.Load())
		}
	})

	t.Run("mid-session model change propagates ActiveModelFamily through requestSwap and assessDrainForRecovery", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		a.quota = nil
		accs := NewAccounts()

		active := seedFamilyQuotaAccount(compactTestEmail, "g1-ultra-tier", "Google AI Ultra", 4, 0, now)
		seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
		accs.Set(compactTestEmail, active)

		// Backup has 80% Gemini and 0% Claude: valid ONLY when ActiveModelFamily is "gemini" (not launch-arg "claude").
		gemBackup := seedFamilyQuotaAccount("gem-only@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 0, now)
		seedModelCatalog(gemBackup, []string{"gemini-4-neon"}, nil, now)
		accs.Set("gem-only@example.invalid", gemBackup)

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
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(active, "token_data"), compactTestEmail)

		home, convID := a.paths.Home, "conv-mid-session-model-change"
		writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{smallContextTurn})
		p := newTestCompactor(home, convID, 4, true)
		p.cfg.SwitchOutPct = 5
		p.verifySwapReady = func(ctx context.Context, email string, need autoSwapNeed) bool {
			return a.ensureProactiveSwapReadyFor(ctx, nil, settings, email, "", need, now)
		}
		p.reverifyBeforeSwap = p.verifySwapReady
		b, _ := newTestBridge(false)

		s := &runNowSession{
			settings:            settings,
			activeModelOverride: "claude-sonnet-4",
			opts:                extendedOptions{RunArgs: []string{"--model", "claude-sonnet-4"}},
		}
		var gotInfo agyErrorInfo
		var gotLabel, gotFam string
		var drainFeasible bool
		model := &sessionModel{}
		model.set("Gemini 4 Neon", "gemini")
		sess := &monitorSession{
			bridge: b,
			model:  model,
			email:  compactTestEmail,
			requestSwap: func(info agyErrorInfo, label, family string) bool {
				gotInfo, gotLabel, gotFam = info, label, family
				dec := a.assessDrainForRecovery(context.Background(), s, recoveryHistory{}, compactTestEmail, info, label, family, now)
				drainFeasible = dec.Feasible
				return drainFeasible
			},
		}
		time.Sleep(2 * p.timing.Idle)
		plan, ok := p.eligible(sess)
		if !ok {
			t.Fatal("expected mid-session Gemini 4 Neon switch to be eligible")
		}
		outcome := p.attemptOutcome(context.Background(), make(chan struct{}), sess, plan)
		if outcome != compactOutcomeSubmitted || !drainFeasible {
			t.Fatalf("expected proactive swap accepted via assessDrainForRecovery, outcome=%v feasible=%v", outcome, drainFeasible)
		}
		if gotInfo.ActiveModelFamily != "gemini" || gotLabel != "Gemini 4 Neon" || gotFam != "gemini" {
			t.Fatalf("requestSwap got info=%+v label=%q fam=%q, want ActiveModelFamily=gemini", gotInfo, gotLabel, gotFam)
		}

		// Even if an unpropagated proactive info omits ActiveModelFamily, assessDrainForRecovery prefers live label over RunArgs.
		decFallback := a.assessDrainForRecovery(context.Background(), s, recoveryHistory{}, compactTestEmail, agyErrorInfo{
			Class:  agyErrClassProactive,
			Action: agyErrActionSwitch,
			Family: "gemini",
		}, "Gemini 4 Neon", "gemini", now)
		if !decFallback.Feasible {
			t.Fatalf("assessDrainForRecovery must prefer live label family over RunArgs, got %+v", decFallback)
		}
	})
}

func TestProactiveSwapPossibleZeroNetwork(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected network call", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	a.http.cloudAPI = srv.URL + "/v1internal:"

	accs := NewAccounts()
	accs.Set("active@example.invalid", seedFamilyQuotaAccount("active@example.invalid", "g1-pro-tier", "Google AI Pro", 8, 90, now))
	accs.Set("backup@example.invalid", seedFamilyQuotaAccount("backup@example.invalid", "g1-pro-tier", "Google AI Pro", 85, 90, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.SwitchInPct = 25
	settings.AutoSwap.SwitchOutPct = 5
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	if !a.proactiveSwapPossible("active@example.invalid", "", autoSwapNeed{Family: "gemini"}, now) {
		t.Fatal("expected proactiveSwapPossible to succeed locally")
	}
	if calls.Load() != 0 {
		t.Fatalf("proactiveSwapPossible made %d HTTP calls, want 0", calls.Load())
	}
}

func TestProactiveStaleSessionAdoptsDiskActiveBelowSwitchInPct(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	need := autoSwapNeed{
		Family:            "gemini",
		ActiveModelFamily: "gemini",
		Model:             "Orchestrator (Neon)",
		Class:             string(agyErrClassProactive),
	}

	setup := func(t *testing.T, diskPct float64) (*Application, *Accounts, AppSettings, *atomic.Int32) {
		t.Helper()
		a, _, _ := newPhaseTestApp(t)
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "unexpected network call", http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)
		a.http.cloudAPI = srv.URL + "/v1internal:"

		accs := NewAccounts()
		stale := seedFamilyQuotaAccount("stale@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(stale, []string{"gemini-4-neon"}, nil, now)
		accs.Set("stale@example.invalid", stale)

		disk := seedFamilyQuotaAccount("disk@example.invalid", "g1-ultra-tier", "Google AI Ultra", diskPct, 90, now)
		seedModelCatalog(disk, []string{"gemini-4-neon"}, nil, now)
		accs.Set("disk@example.invalid", disk)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.Enabled = true
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.MinDwellSeconds = 300
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-10 * time.Minute)),
			LastSwapEmail: "disk@example.invalid",
		})
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(disk, "token_data"), "disk@example.invalid")
		return a, accs, settings, &calls
	}

	t.Run("adopts non-hijacked diskActive at 20% even with no >= 25% third candidate", func(t *testing.T) {
		a, accs, settings, calls := setup(t, 20.0)
		if !a.proactiveSwapPossible("stale@example.invalid", "", need, now) {
			t.Fatal("proactiveSwapPossible must allow stale session to adopt healthy 20% diskActive")
		}
		if calls.Load() != 0 {
			t.Fatalf("proactiveSwapPossible made %d HTTP calls, want 0", calls.Load())
		}
		if !a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "stale@example.invalid", "", need, now) {
			t.Fatal("ensureProactiveSwapReadyFor must allow stale session to adopt healthy 20% diskActive")
		}
	})

	t.Run("stays quiet when diskActive is at switch_out_pct (5.0%)", func(t *testing.T) {
		a, accs, settings, _ := setup(t, 5.0)
		if a.proactiveSwapPossible("stale@example.invalid", "", need, now) {
			t.Fatal("proactiveSwapPossible must not adopt diskActive at 5.0% (<= switch_out_pct)")
		}
		if a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "stale@example.invalid", "", need, now) {
			t.Fatal("ensureProactiveSwapReadyFor must not adopt diskActive at 5.0% (<= switch_out_pct)")
		}
	})
}
