package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTriggerModelLabelForFamilyAndCrossFamilyHandleChildLogLine(t *testing.T) {
	cases := []struct {
		name               string
		currentLabel       string
		currentLabelFamily string
		errFamily          string
		want               string
	}{
		{"same gemini family preserves label", "Gemini 4 Neon (XHigh)", "gemini", "gemini", "Gemini 4 Neon (XHigh)"},
		{"gemini model with claude third-party error clears label", "Gemini 4 Neon (XHigh)", "gemini", "claude", ""},
		{"claude model with gemini error clears label", "Claude Opus 4.6", "claude", "gemini", ""},
		{"gpt model with claude third-party error shares third_party pool", "GPT-OSS 120B", "gpt", "claude", "GPT-OSS 120B"},
		{"empty error family preserves label", "Gemini 4 Neon (XHigh)", "gemini", "", "Gemini 4 Neon (XHigh)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := triggerModelLabelForFamily(tc.currentLabel, tc.currentLabelFamily, tc.errFamily); got != tc.want {
				t.Fatalf("triggerModelLabelForFamily(%q, %q, %q) = %q, want %q", tc.currentLabel, tc.currentLabelFamily, tc.errFamily, got, tc.want)
			}
		})
	}

	// End-to-end handleChildLogLine check: Gemini 4 Neon session hitting
	// Third-party quota reached must pass empty label and family="claude".
	a, _, _ := newPhaseTestApp(t)
	st := &childLogWatchState{}
	model := &sessionModel{}
	trig := &childTrigger{}
	retried := newRetriedErrorGate()
	swarmPaused := newSwarmWorkerQuotaTracker()
	guardCache := newReactiveGuardCache()
	launchTime := time.Now().Add(-10 * time.Second)

	var seenLabel, seenFamily string
	assess := func(_ context.Context, _ agyErrorInfo, label, family string) reactiveSwapDecision {
		seenLabel, seenFamily = label, family
		return reactiveSwapDecision{Feasible: true}
	}

	labelLine := `I1203 13:14:38.763376 622 model_config_manager.go:375] Propagating selected model override to backend: label="Gemini 4 Neon (XHigh)"`
	if a.handleChildLogLine(context.Background(), st, labelLine, launchTime, "tase10@example.invalid", model, trig, retried, swarmPaused, guardCache, assess) {
		t.Fatal("label metadata line must not trigger drain")
	}

	errLine := `E1203 13:15:57.869882 2229 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Third-party quota reached. Resets in 47h32m54s.: RESOURCE_EXHAUSTED`
	if !a.handleChildLogLine(context.Background(), st, errLine, launchTime, "tase10@example.invalid", model, trig, retried, swarmPaused, guardCache, assess) {
		t.Fatal("expected Third-party quota reached to trigger drain")
	}
	if seenFamily != "claude" || seenLabel != "" {
		t.Fatalf("assessRecover got (label=%q, family=%q), want (\"\", \"claude\")", seenLabel, seenFamily)
	}
	out := trig.snapshot()
	if out.Family != "claude" || out.Label != "" {
		t.Fatalf("outcome = (label=%q, family=%q), want (\"\", \"claude\")", out.Label, out.Family)
	}

	// Completing a healthy turn clears any previously blocked reactive trigger.
	trig2 := &childTrigger{}
	trig2.setBlockedTrigger(agyErrorInfo{Class: agyErrClassQuota}, "", "claude", "no_candidate", "none", time.Now())
	st2 := &childLogWatchState{sawTurnError: false}
	completeLine := `I1203 13:16:10.000000 100 conversation_manager.go:1515] Stream completed for eec5834c-7583-40f0-bf31-435b581bbb41, clearing ResponsePending`
	a.handleChildLogLine(context.Background(), st2, completeLine, launchTime, "tase10@example.invalid", model, trig2, retried, swarmPaused, guardCache, nil)
	if trig2.isBlocked() {
		t.Fatal("healthy completed turn should clear stale blocked reactive trigger")
	}
}

func TestBuildRelaunchArgsCrossFamilyTargetAvoidsExhaustedGeminiModel(t *testing.T) {
	now := time.Now().UTC()
	settings := defaultSettings()
	settings.AutoSwap.SwitchInPct = 25

	t.Run("cross-family claude swap onto 0%-gemini account selects target claude catalog model", func(t *testing.T) {
		targetAcc := withModelCatalog(
			seedDualFamilyAccount("akalak@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 93, now),
			[]any{"claude-opus-4-6-thinking", "claude-sonnet-4-6-thinking", "gemini-4-neon"},
			nil,
		)
		s := &runNowSession{
			opts:     extendedOptions{RunArgs: []string{"--dangerously-skip-permissions"}},
			settings: settings,
		}
		spec := recoveryRelaunchSpec{
			class:            agyErrClassQuota,
			step:             recoverySwitch,
			targetEmail:      "akalak@example.invalid",
			targetFamily:     "claude",
			targetAccount:    targetAcc,
			activeModelLabel: "Gemini 4 Neon (XHigh)",
		}
		args, _ := buildRelaunchArgsAndFallbackWithHints(s, spec, "clean-summary", "/tmp/brief.md", handoffBriefResult{ActiveWork: true}, handoffModeState{}, "", sessionResumeReviveHints{})
		gotModel := extractModelFlagValue(args)
		if !strings.HasPrefix(gotModel, "claude-") {
			t.Fatalf("expected --model claude-* on 0%%-gemini target, got %q (args=%v)", gotModel, args)
		}
	})

	t.Run("cross-family claude swap onto 0%-gemini account without catalog strips mismatched --model flag", func(t *testing.T) {
		targetAcc := seedDualFamilyAccount("akalak@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 93, now)
		s := &runNowSession{
			opts:                extendedOptions{RunArgs: []string{"--model", "gemini-4-neon-xhigh", "--dangerously-skip-permissions"}},
			settings:            settings,
			activeModelOverride: "gemini-4-neon",
		}
		spec := recoveryRelaunchSpec{
			class:            agyErrClassQuota,
			step:             recoverySwitch,
			targetEmail:      "akalak@example.invalid",
			targetFamily:     "claude",
			targetAccount:    targetAcc,
			activeModelLabel: "Gemini 4 Neon (XHigh)",
		}
		args, _ := buildRelaunchArgsAndFallbackWithHints(s, spec, "clean-summary", "/tmp/brief.md", handoffBriefResult{ActiveWork: true}, handoffModeState{}, "", sessionResumeReviveHints{})
		if gotModel := extractModelFlagValue(args); gotModel != "" {
			t.Fatalf("expected mismatched gemini --model flag stripped when target has 0%% gemini and no catalog, got %q (args=%v)", gotModel, args)
		}
		if s.activeModelOverride != "" {
			t.Fatalf("expected activeModelOverride cleared, got %q", s.activeModelOverride)
		}
	})

	t.Run("cross-family claude swap onto target with usable gemini quota preserves gemini model", func(t *testing.T) {
		targetAcc := withModelCatalog(
			seedDualFamilyAccount("ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", 85, true, 90, now),
			[]any{"claude-opus-4-6-thinking", "gemini-4-neon"},
			nil,
		)
		s := &runNowSession{
			opts:     extendedOptions{RunArgs: []string{"--dangerously-skip-permissions"}},
			settings: settings,
		}
		spec := recoveryRelaunchSpec{
			class:            agyErrClassQuota,
			step:             recoverySwitch,
			targetEmail:      "ultra@example.invalid",
			targetFamily:     "claude",
			targetAccount:    targetAcc,
			activeModelLabel: "Gemini 4 Neon (XHigh)",
		}
		args, _ := buildRelaunchArgsAndFallbackWithHints(s, spec, "clean-summary", "/tmp/brief.md", handoffBriefResult{ActiveWork: true}, handoffModeState{}, "", sessionResumeReviveHints{})
		if gotModel := extractModelFlagValue(args); gotModel != "gemini-4-neon" {
			t.Fatalf("expected gemini-4-neon preserved when target has usable gemini quota, got %q (args=%v)", gotModel, args)
		}
	})
}

func TestTryAdoptAuthMismatchPeerDoesNotLeakEmptyStagingDir(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	saveReactiveTestSettings(t, a, func(s *AppSettings) {
		s.AutoSwap.HandoffMode = "clean-summary"
	})

	accs := NewAccounts()
	accs.Set("owner@example.invalid", seedDualFamilyAccount("owner@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 0, now))
	accs.Set("actual@example.invalid", seedDualFamilyAccount("actual@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if !a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["actual@example.invalid"], "token_data"), "actual@example.invalid") {
		t.Fatal("failed to activate actual@example.invalid")
	}

	convID := "11111111-2222-3333-4444-555555555555"
	a.recordConversationOwner(convID, "owner@example.invalid", now)
	settings, _ := a.loadSettings()
	s := &runNowSession{
		opts:        extendedOptions{RunArgs: []string{"--dangerously-skip-permissions"}},
		settings:    settings,
		handoffMode: "clean-summary",
		cwd:         t.TempDir(),
		ui:          newAutoSwapTransitionUI(a.Err, false),
	}

	_, adopted := a.tryAdoptAuthMismatchPeer(
		context.Background(),
		s,
		accs,
		runChildOutcome{Class: agyErrClassAuthMismatch, ActualEmail: "actual@example.invalid", Family: "gemini"},
		0,
		[]string{"--resume", convID},
		now,
	)
	if !adopted {
		t.Fatal("expected peer adoption to succeed")
	}
	mediaDir := filepath.Join(a.paths.Home, ".gemini", "handoffs", "media")
	entries, err := os.ReadDir(mediaDir)
	if err == nil && len(entries) > 0 {
		t.Fatalf("expected zero leaked empty staging dirs under %s, got %d", mediaDir, len(entries))
	}
}

func TestHandleChildLogLineDisarmsResumeFallbackWithoutStreamCompleted(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	launchTime := time.Now().Add(-10 * time.Second)
	model := &sessionModel{}
	retried := newRetriedErrorGate()
	swarmPaused := newSwarmWorkerQuotaTracker()
	guardCache := newReactiveGuardCache()

	t.Run("healthy streamGenerateContent followed by doRefreshQuota disarms ResumeFallbackArmed", func(t *testing.T) {
		st := &childLogWatchState{}
		completedCount := 0
		st.onCompletedTurn = func() { completedCount++ }
		trig := &childTrigger{}
		trig.armResumeFallback(true)

		lines := []string{
			`I1203 19:00:44.582862 145908 input_loop.go:104] HandleUserInput called with text: "hello"`,
			`I1203 19:00:44.584471 145800 server.go:1887] Sending user message to conversation dc41262e-c6e4-4d0b-97ab-52fdb3119761 (items=1, media=0)`,
			`I1203 19:01:01.430342 145801 http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x1 ResponseID: resp1`,
			`I1203 19:01:24.113250 255 quota_manager.go:69] doRefreshQuota: starting reload (force=false)`,
		}
		for _, line := range lines {
			if a.handleChildLogLine(context.Background(), st, line, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, nil) {
				t.Fatalf("healthy turn line triggered drain: %s", line)
			}
		}
		if trig.resumeFallbackArmed() {
			t.Fatal("ResumeFallbackArmed must disarm after healthy turn even without Stream completed")
		}
		if completedCount != 1 || trig.snapshot().CompletedTurns != 1 {
			t.Fatalf("completedCount=%d CompletedTurns=%d, want 1", completedCount, trig.snapshot().CompletedTurns)
		}

		// Later 400 error during a manual /compact must NOT trigger post-resume fallback drain!
		errLine := `E1203 19:06:20.000000 147891 errorreport.go:282] agent executor error: HTTP 400 INVALID_ARGUMENT`
		if a.handleChildLogLine(context.Background(), st, errLine, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, nil) {
			t.Fatal("post-first-turn 400 must not trigger post-resume fallback drain")
		}
	})

	t.Run("subsequent HandleUserInput after healthy streamGenerateContent also disarms ResumeFallbackArmed", func(t *testing.T) {
		st := &childLogWatchState{}
		trig := &childTrigger{}
		trig.armResumeFallback(true)

		lines := []string{
			`I1203 19:00:44.584471 100 server.go:1887] Sending user message to conversation dc41262e-c6e4-4d0b-97ab-52fdb3119761 (items=1, media=0)`,
			`I1203 19:01:01.430342 100 http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x1 ResponseID: resp1`,
			`I1203 19:02:00.000000 100 input_loop.go:104] HandleUserInput called with text: "/compact"`,
		}
		for _, line := range lines {
			a.handleChildLogLine(context.Background(), st, line, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, nil)
		}
		if trig.resumeFallbackArmed() {
			t.Fatal("second user turn after healthy LLM call must disarm ResumeFallbackArmed")
		}
		if trig.snapshot().CompletedTurns != 1 {
			t.Fatalf("CompletedTurns = %d, want 1", trig.snapshot().CompletedTurns)
		}
	})

	t.Run("doRefreshQuota after a turn error does NOT disarm ResumeFallbackArmed", func(t *testing.T) {
		st := &childLogWatchState{}
		trig := &childTrigger{}
		trig.armResumeFallback(true)
		blockedAssess := func(context.Context, agyErrorInfo, string, string) reactiveSwapDecision {
			return reactiveSwapDecision{Feasible: false, Reason: "blocked in test"}
		}

		lines := []string{
			`I1203 19:00:44.584471 100 server.go:1887] Sending user message to conversation dc41262e-c6e4-4d0b-97ab-52fdb3119761 (items=1, media=0)`,
			`I1203 19:01:01.430342 100 http_helpers.go:816] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x1 ResponseID: resp1`,
			`E1203 19:01:02.000000 100 errorreport.go:282] agent executor error: transport error (Unavailable, HTTP 503)`,
			`I1203 19:01:02.100000 255 quota_manager.go:69] doRefreshQuota: starting reload (force=false)`,
		}
		for _, line := range lines {
			a.handleChildLogLine(context.Background(), st, line, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, blockedAssess)
		}
		if !trig.resumeFallbackArmed() {
			t.Fatal("doRefreshQuota after turn error must NOT mark first turn completed")
		}
		snap := trig.snapshot()
		if snap.FirstTurnCompleted || snap.CompletedTurns != 0 {
			t.Fatalf("FirstTurnCompleted=%v CompletedTurns=%d, want false / 0 after errored turn", snap.FirstTurnCompleted, snap.CompletedTurns)
		}
	})
}

func TestHandleChildLogLineWorkerTurnDoesNotResetSwarmDeadlock(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	launchTime := time.Now().Add(-10 * time.Second)
	st := &childLogWatchState{}
	model := &sessionModel{}
	trig := &childTrigger{}
	retried := newRetriedErrorGate()
	swarmPaused := newSwarmWorkerQuotaTracker()
	guardCache := newReactiveGuardCache()
	assess := func(context.Context, agyErrorInfo, string, string) reactiveSwapDecision {
		return reactiveSwapDecision{Feasible: true}
	}

	// Coordinator starts on coord-conv.
	coordSend := `I1203 19:00:00.000000 100 server.go:1887] Sending user message to conversation 11111111-1111-1111-1111-111111111111 (items=1, media=0)`
	if a.handleChildLogLine(context.Background(), st, coordSend, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, assess) {
		t.Fatal("coord send must not drain")
	}

	// Worker-1 hits quota pause -> suppressed (first worker).
	w1Pause := `I1203 19:00:01.000000 201 quota_pause.go:49] native swarm: worker-1 ran out of quota; it sits out until the swarm moves past #10`
	w1Err := `E1203 19:00:01.005000 201 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 1h30m.`
	a.handleChildLogLine(context.Background(), st, w1Pause, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, assess)
	if a.handleChildLogLine(context.Background(), st, w1Err, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, assess) {
		t.Fatal("single paused worker should stay suppressed")
	}

	// Another worker's conversation sends a message -> MUST NOT wipe worker-1's deadlock tracking!
	workerSend := `I1203 19:00:02.000000 202 server.go:1887] Sending user message to conversation 22222222-2222-2222-2222-222222222222 (items=1, media=0)`
	a.handleChildLogLine(context.Background(), st, workerSend, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, assess)

	// Worker-2 hits quota pause -> now 2 distinct workers paused -> deadlock MUST disarm suppression and drain!
	w2Pause := `I1203 19:00:03.000000 203 quota_pause.go:49] native swarm: worker-2 ran out of quota; it sits out until the swarm moves past #10`
	w2Err := `E1203 19:00:03.005000 203 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 1h30m.`
	a.handleChildLogLine(context.Background(), st, w2Pause, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, assess)
	if !a.handleChildLogLine(context.Background(), st, w2Err, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, assess) {
		t.Fatal("second distinct worker pause must deadlock and trigger drain (worker send must NOT have reset deadlock state)")
	}
}

func TestCrossFamilyActiveModelFamilyPropagationEndToEnd(t *testing.T) {
	origSleep := autoSwapPaceSleep
	origNow := autoSwapNow
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	now := time.Date(2026, 12, 3, 23, 14, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() {
		autoSwapPaceSleep = origSleep
		autoSwapNow = origNow
	})

	labelLine := `I1203 23:14:01.000000 622 model_config_manager.go:375] Propagating selected model override to backend: label="Gemini 4 Neon (XHigh)"`
	errLine := `E1203 23:14:15.000000 2229 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Third-party quota reached. Resets in 47h32m54s.: RESOURCE_EXHAUSTED`

	t.Run("handleChildLogLine propagates ActiveModelFamily into assessRecover and outcome", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		st := &childLogWatchState{}
		model := &sessionModel{}
		trig := &childTrigger{}
		retried := newRetriedErrorGate()
		swarmPaused := newSwarmWorkerQuotaTracker()
		guardCache := newReactiveGuardCache()
		launchTime := now.Add(-10 * time.Second)

		var gotInfo agyErrorInfo
		var gotLabel, gotFamily string
		assess := func(_ context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision {
			gotInfo, gotLabel, gotFamily = info, label, family
			return reactiveSwapDecision{Feasible: true}
		}
		if a.handleChildLogLine(context.Background(), st, labelLine, launchTime, "tase10@example.invalid", model, trig, retried, swarmPaused, guardCache, assess) {
			t.Fatal("label line must not trigger drain")
		}
		if !a.handleChildLogLine(context.Background(), st, errLine, launchTime, "tase10@example.invalid", model, trig, retried, swarmPaused, guardCache, assess) {
			t.Fatal("expected Third-party quota reached to trigger drain")
		}
		if gotInfo.ActiveModelFamily != "gemini" || gotLabel != "" || gotFamily != "claude" {
			t.Fatalf("assessRecover saw (ActiveModelFamily=%q, label=%q, family=%q), want (\"gemini\", \"\", \"claude\")", gotInfo.ActiveModelFamily, gotLabel, gotFamily)
		}
		snap := trig.snapshot()
		if snap.ActiveModelFamily != "gemini" || snap.Family != "claude" {
			t.Fatalf("outcome = (ActiveModelFamily=%q, Family=%q), want (\"gemini\", \"claude\")", snap.ActiveModelFamily, snap.Family)
		}
	})

	t.Run("handleChildLogLine wired to assessDrainForRecovery blocks 0 pct Gemini Akalak and drains when dual-family healthy backup exists", func(t *testing.T) {
		runScenario := func(withHealthy bool) bool {
			a, _, _ := newPhaseTestApp(t)
			accs := NewAccounts()
			tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 0, now)
			seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
			accs.Set("tase10@example.invalid", tase10)

			akalak := seedFamilyQuotaAccount("akalak@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 95, now)
			seedModelCatalog(akalak, []string{"gemini-4-neon"}, nil, now)
			accs.Set("akalak@example.invalid", akalak)

			if withHealthy {
				healthy := seedFamilyQuotaAccount("healthy@example.invalid", "g1-ultra-tier", "Google AI Ultra", 60, 80, now)
				seedModelCatalog(healthy, []string{"gemini-4-neon"}, nil, now)
				accs.Set("healthy@example.invalid", healthy)
			}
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
			_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase10, "token_data"), "tase10@example.invalid")

			s := &runNowSession{
				opts:     extendedOptions{RunArgs: []string{"--model", "gemini-4-neon"}},
				settings: settings,
				cwd:      t.TempDir(),
			}
			st := &childLogWatchState{}
			model := &sessionModel{}
			trig := &childTrigger{}
			retried := newRetriedErrorGate()
			swarmPaused := newSwarmWorkerQuotaTracker()
			guardCache := newReactiveGuardCache()
			assess := func(checkCtx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision {
				return a.assessDrainForRecovery(checkCtx, s, recoveryHistory{}, "tase10@example.invalid", info, label, family, now)
			}
			a.handleChildLogLine(context.Background(), st, labelLine, now.Add(-10*time.Second), "tase10@example.invalid", model, trig, retried, swarmPaused, guardCache, assess)
			return a.handleChildLogLine(context.Background(), st, errLine, now.Add(-10*time.Second), "tase10@example.invalid", model, trig, retried, swarmPaused, guardCache, assess)
		}
		if runScenario(false) {
			t.Fatal("must NOT drain live Gemini session when only 0 pct Gemini Akalak has Claude quota")
		}
		if !runScenario(true) {
			t.Fatal("must drain once dual-family healthy backup (60% Gemini, 80% Claude) exists")
		}
	})

	t.Run("recoverRunNow propagates child ActiveModelFamily to reject Akalak and pick healthy backup", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()
		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 0, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		akalak := seedFamilyQuotaAccount("akalak@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 95, now)
		seedModelCatalog(akalak, []string{"gemini-4-neon"}, nil, now)
		accs.Set("akalak@example.invalid", akalak)

		healthy := seedFamilyQuotaAccount("healthy@example.invalid", "g1-ultra-tier", "Google AI Ultra", 60, 80, now)
		seedModelCatalog(healthy, []string{"gemini-4-neon"}, nil, now)
		accs.Set("healthy@example.invalid", healthy)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.Enabled = true
		settings.AutoSwap.MinDwellSeconds = 0
		settings.AutoSwap.SwitchInPct = 25
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.HandoffMode = "clean-summary"
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(tase10, "token_data"), "tase10@example.invalid")

		s := &runNowSession{
			opts:           extendedOptions{RunArgs: []string{"-p", "continue task"}},
			settings:       settings,
			command:        "agy",
			handoffMode:    "clean-summary",
			cwd:            a.paths.Home,
			autoSwapActive: true,
			ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
		}
		child := runChildOutcome{
			Class:             agyErrClassQuota,
			Trigger:           string(agyErrClassQuota),
			Family:            "claude",
			ActiveModelLabel:  "Gemini 4 Neon (XHigh)",
			ActiveModelFamily: "gemini",
		}
		_, code, relaunch := a.recoverRunNow(context.Background(), s, child, recoveryHistory{}, 0, "tase10@example.invalid", "", s.opts.RunArgs)
		if !relaunch || code != 0 {
			t.Fatalf("recoverRunNow = (code=%d, relaunch=%v), want (0, true)", code, relaunch)
		}
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "healthy@example.invalid") {
			t.Fatalf("expected recovery swap to healthy@example.invalid (not 0%%-Gemini akalak), got %q", got)
		}
	})
}

func TestHandleChildLogLineKeepsWorkingOnRedrawAndResumesAfterMidTurnQuotaReload(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	launchTime := time.Now().Add(-10 * time.Second)
	model := &sessionModel{}
	retried := newRetriedErrorGate()
	swarmPaused := newSwarmWorkerQuotaTracker()
	guardCache := newReactiveGuardCache()

	t.Run("RerenderAll during active turn never flips turnState to idle", func(t *testing.T) {
		var states []string
		st := &childLogWatchState{
			onTurnStateChange: func(_, turnState, _, _ string) { states = append(states, turnState) },
		}
		trig := &childTrigger{}
		lines := []string{
			`I1223 22:47:09.000000 100 server.go:1887] Sending user message to conversation a4ec7dfb-b3f3-4303-968d-4725d69fead9 (items=1, media=0)`,
			`I1223 22:47:12.000000 100 http_helpers.go:930] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x1 ResponseID: resp1`,
			`I1223 22:47:56.150211 14120 manager.go:1599] Full redraw completed (RerenderAll) for conversation a4ec7dfb-b3f3-4303-968d-4725d69fead9`,
		}
		for _, line := range lines {
			a.handleChildLogLine(context.Background(), st, line, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, nil)
		}
		if !st.turnActive || st.turnState != "working" {
			t.Fatalf("after RerenderAll turnActive=%v turnState=%q, want true / working (states=%v)", st.turnActive, st.turnState, states)
		}
		if trig.snapshot().CompletedTurns != 0 {
			t.Fatalf("CompletedTurns=%d after RerenderAll, want 0", trig.snapshot().CompletedTurns)
		}
	})

	t.Run("streamGenerateContent after mid-turn doRefreshQuota restores working state", func(t *testing.T) {
		var states []string
		st := &childLogWatchState{
			onTurnStateChange: func(_, turnState, _, _ string) { states = append(states, turnState) },
		}
		trig := &childTrigger{}
		trig.armResumeFallback(true)
		lines := []string{
			`I1223 22:35:00.000000 100 server.go:1887] Sending user message to conversation e6910628-e48c-47b0-8f80-52e6635204ff (items=1, media=0)`,
			`I1223 22:35:02.213256 9654 http_helpers.go:930] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x1 ResponseID: resp1`,
			`I1223 22:35:02.214261 243 quota_manager.go:74] doRefreshQuota: starting reload (force=false)`,
			`I1223 22:35:24.398273 9654 http_helpers.go:930] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x2 ResponseID: resp2`,
		}
		for _, line := range lines {
			a.handleChildLogLine(context.Background(), st, line, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, nil)
		}
		if trig.resumeFallbackArmed() {
			t.Fatal("ResumeFallbackArmed must still disarm on healthy doRefreshQuota")
		}
		if !st.turnActive || !st.sawStreamGen || st.turnState != "working" {
			t.Fatalf("after resumed streamGenerateContent turnActive=%v sawStreamGen=%v turnState=%q, want true / true / working (states=%v)", st.turnActive, st.sawStreamGen, st.turnState, states)
		}
		if len(states) == 0 || states[len(states)-1] != "working" {
			t.Fatalf("expected final emitted state working, got states=%v", states)
		}
	})

	t.Run("streamGenerateContent does not clobber waiting_user", func(t *testing.T) {
		var states []string
		st := &childLogWatchState{
			onTurnStateChange: func(_, turnState, _, _ string) { states = append(states, turnState) },
		}
		trig := &childTrigger{}
		lines := []string{
			`I1223 22:35:00.000000 100 server.go:1887] Sending user message to conversation e6910628-e48c-47b0-8f80-52e6635204ff (items=1, media=0)`,
			`I1223 22:35:01.000000 100 http_helpers.go:930] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x1 ResponseID: resp1`,
			`I1223 22:35:02.000000 100 prompt.go:42] surfacing ask_question for user input`,
			`I1223 22:35:02.100000 243 quota_manager.go:74] doRefreshQuota: starting reload (force=false)`,
			`I1223 22:35:03.000000 100 http_helpers.go:930] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse Trace: 0x2 ResponseID: resp2`,
		}
		for _, line := range lines {
			a.handleChildLogLine(context.Background(), st, line, launchTime, "a@example.invalid", model, trig, retried, swarmPaused, guardCache, nil)
		}
		if st.turnState != "waiting_user" {
			t.Fatalf("turnState=%q, want waiting_user (states=%v)", st.turnState, states)
		}
	})
}
