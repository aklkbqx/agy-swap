package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func seedIntegrationSwarmFixture(t *testing.T, home, convID string) {
	t.Helper()
	sysDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated")
	swarmDir := filepath.Join(sysDir, "swarm")
	if err := os.MkdirAll(swarmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(swarmDir, "swarm.json"), []byte(`{"swarm_id":"aaaaaaaa-1111-2222-3333-444444444444","title":"v3-wave"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(swarmDir, "plan.json"), []byte(`{"goal":"Ship v3.0 seamless continuity cleanly"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	members := `[
		{"name":"coordinator","role":"coordinator","conversation_id":"` + convID + `","status":"waiting","wake_mode":"waiting","last_read_seq":1},
		{"name":"monitor","role":"monitor","conversation_id":"bbbbbbbb-1111-2222-3333-444444444444","status":"waiting","wake_mode":"waiting","last_read_seq":2},
		{"name":"worker-api","role":"worker","conversation_id":"cccccccc-1111-2222-3333-444444444444","status":"working","wake_mode":"working","last_read_seq":1,"brief":"Implement API integration"}
	]`
	if err := os.WriteFile(filepath.Join(swarmDir, "members.json"), []byte(members), 0o600); err != nil {
		t.Fatal(err)
	}
	board := strings.Join([]string{
		`{"seq":1,"agent":"coordinator","text":"@worker-api Implement API integration","request_id":"dddddddd-1111-2222-3333-444444444444"}`,
		`{"seq":2,"agent":"worker-api","text":"Halfway done with handler wiring","request_id":"eeeeeeee-1111-2222-3333-444444444444"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(swarmDir, "board.jsonl"), []byte(board), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationV3ProactiveSwarmDrainThreeStage(t *testing.T) {
	home, convID := t.TempDir(), "conv-swarm-drain-v3"
	// Small context (< 50k min tokens) MUST still qualify because swarm is active.
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{smallContextTurn, oldCheckpoint})

	// Quota at 20% exceeds base PreCompactPct (10%), but qualifies under
	// computeSwarmDrainThresholdPct(10, active=4) = 22%.
	p := newTestCompactor(home, convID, 20, true)
	p.cfg.PreCompactPct = 10
	p.SwarmDrainDeadline = 2 * time.Second

	var activeWorkers atomic.Int32
	activeWorkers.Store(4)
	p.SwarmActivityFunc = func() SwarmActivitySnapshot {
		w := int(activeWorkers.Load())
		return SwarmActivitySnapshot{
			ActiveWorkers: w,
			HasSwarm:      true,
		}
	}

	var stagesMu sync.Mutex
	var stages []string
	var compactRecorded atomic.Int32
	p.onSwarmDrain = func(_, stage string, _ SwarmActivitySnapshot) {
		stagesMu.Lock()
		stages = append(stages, stage)
		stagesMu.Unlock()
		if stage == "drain_prompt" {
			activeWorkers.Store(0)
		}
	}
	p.onCompactDone = func(string) {
		compactRecorded.Add(1)
	}

	b, term := newTestBridge(false)
	fresh := transcriptCheckpoint{StepIndex: 12, Status: "DONE", Content: "# Compacted after swarm drain"}
	p.checkpoints = func(id string) ([]transcriptCheckpoint, error) {
		cps, err := readTranscriptCheckpoints(home, id)
		if strings.Contains(term.written(), "/compact\r") {
			fresh.CreatedAt = time.Now().UTC()
			cps = append(cps, fresh)
		}
		return cps, err
	}

	var swaps atomic.Int32
	runCompactorUntilDone(t, p, compactTestSession(b, &swaps))

	written := term.written()
	drainIdx := strings.Index(written, "Context budget is nearly exhausted")
	compactIdx := strings.Index(written, "/compact\r")
	if drainIdx < 0 || compactIdx < 0 || drainIdx >= compactIdx {
		t.Fatalf("expected Stage-1 drain prompt before Stage-3 /compact, got written=%q", written)
	}
	if swaps.Load() != 1 || compactRecorded.Load() != 1 {
		t.Fatalf("swaps=%d compactRecorded=%d, want 1, 1", swaps.Load(), compactRecorded.Load())
	}
	stagesMu.Lock()
	gotStages := append([]string(nil), stages...)
	stagesMu.Unlock()
	if !slices.Contains(gotStages, "drain_prompt") || !slices.Contains(gotStages, "quiesced") {
		t.Fatalf("swarm drain stages = %v, want drain_prompt and quiesced", gotStages)
	}
}

func TestIntegrationV3SameAccountResumeSwarmRevive(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	convID := "11111111-2222-3333-4444-555555555555"
	cwd := t.TempDir()

	seedIntegrationSwarmFixture(t, a.paths.Home, convID)
	writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"/swarm ช่วยตรวจสอบโค้ดและแก้บั๊กทั้งหมดให้เรียบร้อย"}`,
	})

	accs := NewAccounts()
	accs.Set("pro@example.invalid", seedDualFamilyAccount("pro@example.invalid", "g1-pro-tier", "Google AI Pro", 80, true, 80, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	a.recordConversationOwner(convID, "pro@example.invalid", now)

	s := &runNowSession{
		opts:        extendedOptions{RunArgs: []string{"--model", "gemini-4-neon"}},
		settings:    defaultSettings(),
		handoffMode: "clean-summary",
		cwd:         cwd,
		ui:          newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	rec := a.finishRecoveryRelaunch(context.Background(), s, accs, recoveryRelaunchSpec{
		class:         agyErrClassTransient,
		step:          recoveryRetry,
		convID:        convID,
		sessionEmail:  "pro@example.invalid",
		targetEmail:   "pro@example.invalid",
		targetFamily:  "gemini",
		targetAccount: accs.ByEmail["pro@example.invalid"],
		swapStart:     now,
	}, nil)

	joined := strings.Join(rec.Args, " ")
	for _, want := range []string{
		"--resume " + convID,
		"Session restarted on the same account.",
		`swarm{action:"status"}`,
		"read_board",
		"@monitor resume",
		"worker-api",
		"Thai",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("same-account swarm revive args missing %q:\n%s", want, joined)
		}
	}
}

func TestIntegrationV3CrossAccountSwarmForcedCleanSummaryAndPrefixDowngrade(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	convID := "22222222-3333-4444-5555-666666666666"
	cwd := t.TempDir()

	seedIntegrationSwarmFixture(t, a.paths.Home, convID)
	writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"/plan /swarm ช่วยสร้างระบบทั้งหมดให้เสร็จสมบูรณ์"}`,
		`{"type":"PLANNER_RESPONSE","step_index":2,"tool_calls":[{"name":"enter_plan_mode","args":{}}]}`,
	})

	accs := NewAccounts()
	accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, true, 0, now))
	accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, true, 95, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	a.recordConversationOwner(convID, "a@example.invalid", now)

	settings := defaultSettings()
	settings.AutoSwap.HandoffMode = "resume"
	settings.AutoSwap.AllowCrossAccountResume = true
	chain, err := LoadOrCreateHandoffChain(a.paths, "", cwd, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	s := &runNowSession{
		opts:        extendedOptions{RunArgs: []string{"--model", "gemini-4-neon"}},
		settings:    settings,
		handoffMode: "resume",
		cwd:         cwd,
		chain:       chain,
		ui:          newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}

	briefCh := a.startRecoveryHandoffBrief(context.Background(), s, accs, recoverySwitch, convID, "a@example.invalid", "")
	rec := a.finishRecoveryRelaunch(context.Background(), s, accs, recoveryRelaunchSpec{
		class:         agyErrClassQuota,
		step:          recoverySwitch,
		convID:        convID,
		sessionEmail:  "a@example.invalid",
		targetEmail:   "b@example.invalid",
		targetFamily:  "gemini",
		targetAccount: accs.ByEmail["b@example.invalid"],
		swapStart:     now,
	}, briefCh)

	if slices.Contains(rec.Args, "--resume") {
		t.Fatalf("cross-account swarm MUST hard-block --resume, got args=%v", rec.Args)
	}
	if !slices.Contains(rec.Args, "--mode") || !slices.Contains(rec.Args, "plan") {
		t.Fatalf("expected sticky --mode plan in relaunch args=%v", rec.Args)
	}
	prompt := extractInitialPromptFromArgs(rec.Args)
	if !strings.HasPrefix(prompt, "/swarm ") {
		t.Fatalf("expected /swarm leading prefix on confirmed-paid target, got prompt=%q", prompt)
	}
	if !strings.Contains(prompt, "Thai") {
		t.Fatalf("expected Thai language directive in prompt=%q", prompt)
	}
	if !rec.ResumeFallback.active || !rec.ResumeFallback.prefixDowngrade {
		t.Fatalf("expected 1-shot slash-prefix downgrade fallback armed, got %+v", rec.ResumeFallback)
	}

	// Simulate pre-first-turn failure: 1-shot downgrade strips /swarm prefix while
	// preserving --mode plan and Thai language directive.
	downRec, ok := a.runOneShotResumeFallback(s, &rec.ResumeFallback, "unknown slash command /swarm")
	if !ok {
		t.Fatal("expected runOneShotResumeFallback to succeed on first failure")
	}
	downPrompt := extractInitialPromptFromArgs(downRec.Args)
	if strings.HasPrefix(downPrompt, "/swarm ") {
		t.Fatalf("downgraded relaunch prompt must drop /swarm prefix, got %q", downPrompt)
	}
	if !slices.Contains(downRec.Args, "--mode") || !slices.Contains(downRec.Args, "plan") {
		t.Fatalf("downgraded relaunch must preserve --mode plan, got %v", downRec.Args)
	}
	if !strings.Contains(downPrompt, "Thai") {
		t.Fatalf("downgraded relaunch must preserve user language, got %q", downPrompt)
	}
	if _, again := a.runOneShotResumeFallback(s, &rec.ResumeFallback, "second failure"); again {
		t.Fatal("1-shot downgrade fallback must fire at most once")
	}
}

func TestIntegrationV3PeerAdoptStripsContinueAndForcesCleanSummary(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	convID := "33333333-4444-5555-6666-777777777777"
	cwd := t.TempDir()

	writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":1,"content":"Finish migration"}`,
	})
	histDir := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(histDir, 0o700); err != nil {
		t.Fatal(err)
	}
	histLine := fmt.Sprintf(`{"conversation_id":%q,"cwd":%q}`+"\n", convID, filepath.ToSlash(cwd))
	if err := os.WriteFile(filepath.Join(histDir, "history.jsonl"), []byte(histLine), 0o600); err != nil {
		t.Fatal(err)
	}

	accs := NewAccounts()
	accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 0, true, 0, now))
	accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 90, true, 90, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	// Peer switched disk to b@example.invalid while conversation belongs to a@example.invalid.
	tokB, _ := a.accountToken(context.Background(), accs.ByEmail["b@example.invalid"])
	if !a.credentials.ApplyWithoutReload(context.Background(), tokB, "b@example.invalid") {
		t.Fatal("failed to seed disk session for b@example.invalid")
	}
	a.recordConversationOwner(convID, "a@example.invalid", now)

	settings := defaultSettings()
	settings.AutoSwap.HandoffMode = "clean-summary"
	s := &runNowSession{
		opts:        extendedOptions{RunArgs: []string{"-c", "--model", "gemini-4-neon"}},
		settings:    settings,
		handoffMode: "clean-summary",
		cwd:         cwd,
		ui:          newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}

	rec, ok := a.tryAdoptAuthMismatchPeer(
		context.Background(),
		s,
		accs,
		runChildOutcome{Class: agyErrClassAuthMismatch, ActualEmail: "b@example.invalid", Family: "gemini"},
		0,
		[]string{"-c", "--model", "gemini-4-neon"},
		now,
	)
	if !ok {
		t.Fatal("expected peer adoption to succeed")
	}
	if !rec.CrossAccountPeer {
		t.Fatal("expected CrossAccountPeer=true for Boot Gate peer stagger")
	}
	if slices.Contains(rec.Args, "-c") || slices.Contains(rec.Args, "--continue") {
		t.Fatalf("peer adoption must strip -c/--continue, got args=%v", rec.Args)
	}
	if slices.Contains(rec.Args, "--resume") {
		t.Fatalf("cross-account peer adoption with clean-summary must not pass --resume, got args=%v", rec.Args)
	}
}

func TestIntegrationV3VerifyHaltPersistsGlobalCircuitOpen(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()

	accs := NewAccounts()
	accs.Set("verify@example.invalid", seedDualFamilyAccount("verify@example.invalid", "g1-pro-tier", "Google AI Pro", 80, true, 80, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	a.handleFatalHaltPersistence("verify@example.invalid", agyErrClassVerify, "VALIDATION_REQUIRED: https://accounts.google.com/verify")

	st := a.loadAutoSwapState()
	if !st.CircuitOpen || !strings.Contains(st.CircuitReason, "VALIDATION_REQUIRED") {
		t.Fatalf("expected global CircuitOpen=true on VALIDATION_REQUIRED, got %+v", st)
	}
	reloaded, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if _, inelig := accountEligibility(reloaded.ByEmail["verify@example.invalid"]); !inelig {
		t.Fatalf("expected verify@example.invalid marked verify_required")
	}
}

func TestIntegrationV3OvernightWaitForResetAndSameAccountResume(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	baseNow := time.Now().UTC().Truncate(time.Second)
	var clockMu sync.Mutex
	curNow := baseNow

	origNow := autoSwapNow
	origSleep := autoSwapWaitSleep
	defer func() {
		autoSwapNow = origNow
		autoSwapWaitSleep = origSleep
	}()
	autoSwapNow = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	var totalSlept time.Duration
	autoSwapWaitSleep = func(_ context.Context, d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		totalSlept += d
		clockMu.Unlock()
	}

	var probeHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "oauth"):
			fmt.Fprint(w, `{"access_token":"tok-refreshed","expires_in":3600}`)
		case strings.Contains(r.URL.Path, "loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-wait","currentTier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`)
		case strings.Contains(r.URL.Path, "fetchAvailableModels"):
			probeHits.Add(1)
			fmt.Fprintf(w, `{"models":{"gemini-4-neon":{"displayName":"Orchestrator (Neon)","quotaInfo":{"remainingFraction":0.95,"resetTime":%q}}}}`, isoTime(baseNow.Add(5*time.Hour)))
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()

	a, _, _ := newPhaseTestApp(t)
	a.http.cloudAPI = srv.URL + "/"
	a.http.oauthURL = srv.URL + "/oauth"
	a.quota = NewQuotaService(a.http, a.store)

	settings := defaultSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.MaxWaitSeconds = 21600
	settings.AutoSwap.SwitchInPct = 20
	if _, err := a.store.UpdateSettings(func(s *AppSettings) error {
		*s = settings
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	resetAt := baseNow.Add(20 * time.Minute)
	activeAcc := seedDualWindowPoolAccount("active@example.invalid", "g1-pro-tier", "Google AI Pro", 0, resetAt, 85, baseNow.Add(24*time.Hour), baseNow)
	apply429Cooldown(activeAcc, "gemini", "", 20*time.Minute, baseNow)
	accs := NewAccounts()
	accs.Set("active@example.invalid", activeAcc)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	tok, _ := a.accountToken(context.Background(), activeAcc)
	if !a.credentials.ApplyWithoutReload(context.Background(), tok, "active@example.invalid") {
		t.Fatal("failed to apply initial active token")
	}

	// Reactive guard MUST treat pool reset within MaxWaitSeconds as feasible
	// instead of leaving the user stuck on a dead 429 screen.
	dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "active@example.invalid", "", autoSwapNeed{Family: "gemini"}, baseNow)
	if !dec.Feasible {
		t.Fatalf("expected reactiveSwapFeasible=true for 20m same-account pool reset, got %+v", dec)
	}

	s := &runNowSession{
		opts:           extendedOptions{},
		settings:       settings,
		cwd:            t.TempDir(),
		interactiveTTY: false,
		ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	outcome, cancelled := a.awaitAutoSwapTarget(context.Background(), s, "active@example.invalid", autoSwapNeed{Family: "gemini"})
	if cancelled || !outcome.Swapped || !outcome.SameAccountResume || outcome.TargetEmail != "active@example.invalid" {
		t.Fatalf("awaitAutoSwapTarget = (%+v, cancelled=%v), want Swapped=true SameAccountResume=true on active@example.invalid", outcome, cancelled)
	}
	if totalSlept < 20*time.Minute {
		t.Fatalf("expected wait sleep >= 20m, slept %v", totalSlept)
	}
	if probeHits.Load() < 1 {
		t.Fatal("expected post-wake serialized probe to query backend")
	}
	// Same-account post-reset resume must NOT burn cross-account SwapTimestamps.
	if st := a.loadAutoSwapState(); len(st.SwapTimestamps) != 0 {
		t.Fatalf("same-account post-reset resume burned SwapTimestamps: %v", st.SwapTimestamps)
	}
	// Expired auto_429 limit must be cleared and sessions/<pid>.json cleaned up.
	reloaded, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(getMap(reloaded.ByEmail["active@example.invalid"]["quota_limits"])) != 0 {
		t.Fatalf("expected expired auto_429 limit cleared, got %#v", reloaded.ByEmail["active@example.invalid"]["quota_limits"])
	}
	if _, statErr := os.Stat(filepath.Join(a.paths.SessionsDirPath(), fmt.Sprintf("%d.json", os.Getpid()))); !os.IsNotExist(statErr) {
		t.Fatalf("expected session state file cleaned up after wait, statErr=%v", statErr)
	}
}

func TestIntegrationV3BootGateAuthReadyAndLiveLogPruning(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)

	// 1. Verify Boot Gate options forwarding + OnAuthReady -> NotifyAuthReady wiring.
	var capturedOpts BootGateOptions
	origAcquire := acquireBootGateFunc
	defer func() { acquireBootGateFunc = origAcquire }()
	acquireBootGateFunc = func(ctx context.Context, paths Paths, opts BootGateOptions) (*BootGateLease, error) {
		capturedOpts = opts
		return noopBootGateLease(), nil
	}

	// Write valid MCP OAuth token file so sawHealthyMCPTokens flips true.
	mcpPath := a.paths.MCPOAuthTokensPath()
	if err := os.MkdirAll(filepath.Dir(mcpPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mcpPath, []byte(`{"srv":{"access_token":"placeholder"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &runNowSession{
		settings:         defaultSettings(),
		isAgyTarget:      true,
		execPath:         "/usr/local/bin/agy",
		nextCrossAccount: true,
		ui:               newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	lease, err := a.acquireSessionBootGate(context.Background(), s, 1, "b@example.invalid")
	if err != nil || lease == nil {
		t.Fatalf("acquireSessionBootGate = (%v, %v)", lease, err)
	}
	if !capturedOpts.Enabled || !capturedOpts.CrossAccountPeer || !capturedOpts.AllowMissingMCPRestore {
		t.Fatalf("unexpected BootGateOptions: %+v", capturedOpts)
	}

	// Verify observeMetadata fires OnAuthReady + captures HandleUserInput slash modes.
	var authReadyCount int
	st := childLogWatchState{
		onAuthReady: func() { authReadyCount++ },
	}
	trig := &childTrigger{}
	model := &sessionModel{}
	st.observeMetadata(a, `I1203 04:00:00.000000 1 input.go:10] HandleUserInput called with text: "/goal /plan ship v3"`, "b@example.invalid", model, trig)
	st.observeMetadata(a, `I1203 04:00:01.000000 1 auth.go:20] applyAuthResult: email=b@example.invalid`, "b@example.invalid", model, trig)
	st.observeMetadata(a, `I1203 04:00:02.000000 1 auth.go:20] applyAuthResult: email=b@example.invalid`, "b@example.invalid", model, trig)
	if authReadyCount != 1 {
		t.Fatalf("onAuthReady called %d times, want 1", authReadyCount)
	}
	snap := trig.snapshot()
	if len(snap.ObservedUserInputs) != 1 || snap.ObservedUserInputs[0] != "/goal /plan ship v3" {
		t.Fatalf("ObservedUserInputs = %v", snap.ObservedUserInputs)
	}

	// 2. Verify finishChildAttemptCleanup retains only the latest 2 attempts per live supPID.
	logDir := t.TempDir()
	pid := os.Getpid()
	var paths []string
	for att := 0; att < 4; att++ {
		p := filepath.Join(logDir, fmt.Sprintf("cli-swap-%d-%d-%d.log", pid, att, 1000+att))
		if err := os.WriteFile(p, []byte("log\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	a.finishChildAttemptCleanup("b@example.invalid", paths[3], true, time.Now().UTC())
	for i, p := range paths {
		_, statErr := os.Stat(p)
		if i < 2 && !os.IsNotExist(statErr) {
			t.Fatalf("expected old attempt log %d pruned, still exists", i)
		}
		if i >= 2 && statErr != nil {
			t.Fatalf("expected recent attempt log %d retained, err=%v", i, statErr)
		}
	}

	// Verify pruneOldCLISwapLogs prunes live PID logs beyond latest 2 when >10m old.
	oldLog := filepath.Join(logDir, fmt.Sprintf("cli-swap-%d-0-999.log", pid))
	if err := os.WriteFile(oldLog, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-20 * time.Minute)
	if err := os.Chtimes(oldLog, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	pruneOldCLISwapLogs(logDir, 20, 24*time.Hour)
	if _, statErr := os.Stat(oldLog); !os.IsNotExist(statErr) {
		t.Fatalf("expected >10m old attempt log for live PID pruned, statErr=%v", statErr)
	}
	if _, statErr := os.Stat(paths[3]); statErr != nil {
		t.Fatalf("expected highest attempt log retained, err=%v", statErr)
	}
}

func TestIntegrationV3HistoryAsyncReloadWaitsForBootGate(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()

	// Verify WaitBootGateIdle blocks until an active .boot-gate.lock is released.
	lockPath := a.paths.BootGateLockPath()
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := tryAcquireFileLock(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(80 * time.Millisecond)
		_ = lock.Close()
		close(released)
	}()
	start := time.Now()
	if waitErr := WaitBootGateIdle(context.Background(), a.paths, 2*time.Second); waitErr != nil {
		t.Fatalf("WaitBootGateIdle failed: %v", waitErr)
	}
	<-released
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
		t.Fatalf("WaitBootGateIdle returned too early (%v) before lock release", elapsed)
	}

	// Verify reconcileActiveSessionLoaded passively snapshots healthy MCP OAuth
	// tokens outside SessionLock (while agy-swap doctor remains non-mutating).
	mcpPath := a.paths.MCPOAuthTokensPath()
	if err := os.MkdirAll(filepath.Dir(mcpPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mcpPath, []byte(`{"mcp":{"token":"opaque"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 80, true, 80, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	tok, _ := a.accountToken(context.Background(), accs.ByEmail["a@example.invalid"])
	_ = a.credentials.ApplyWithoutReload(context.Background(), tok, "a@example.invalid")
	_ = a.reconcileActiveSessionLoaded(context.Background())

	var backupMap map[string]any
	rawBak, bakErr := os.ReadFile(a.paths.MCPOAuthTokensBackupPath())
	if bakErr != nil || json.Unmarshal(rawBak, &backupMap) != nil || len(backupMap) == 0 {
		t.Fatalf("expected passive MCP backup snapshot from reconcileActiveSessionLoaded, err=%v raw=%q", bakErr, string(rawBak))
	}
}

func TestIntegrationV3PeerCacheEarlyWakeSkipsClockSkewBackoff(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	baseNow := time.Now().UTC().Truncate(time.Second)
	var clockMu sync.Mutex
	curNow := baseNow

	origNow := autoSwapNow
	origSleep := autoSwapWaitSleep
	defer func() {
		autoSwapNow = origNow
		autoSwapWaitSleep = origSleep
	}()
	autoSwapNow = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	a, _, _ := newPhaseTestApp(t)
	a.http.oauthURL = "http://127.0.0.1:1/oauth"
	settings := defaultSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.MaxWaitSeconds = 21600
	settings.AutoSwap.SwitchInPct = 20
	settings.AutoSwap.MinDwellSeconds = 0
	if _, err := a.store.UpdateSettings(func(s *AppSettings) error {
		*s = settings
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	resetAt := baseNow.Add(2 * time.Hour)
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedDualWindowPoolAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 0, resetAt, 80, baseNow.Add(24*time.Hour), baseNow))
	accs.Set("b@example.invalid", seedDualWindowPoolAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 0, baseNow.Add(3*time.Hour), 80, baseNow.Add(24*time.Hour), baseNow))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	tokA, _ := a.accountToken(context.Background(), accs.ByEmail["a@example.invalid"])
	if !a.credentials.ApplyWithoutReload(context.Background(), tokA, "a@example.invalid") {
		t.Fatal("failed to seed active session")
	}

	// On the first sleep tick, simulate a peer terminal refreshing b@example.invalid
	// to 95% in accounts.json. Early wake MUST switch to b@ immediately without
	// sleeping through clock-skew retries (30s+60s+120s+300s = 510s).
	var ticks int
	var totalSlept time.Duration
	autoSwapWaitSleep = func(_ context.Context, d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		totalSlept += d
		ticks++
		shouldRefreshPeer := ticks == 1
		nowSnap := curNow
		clockMu.Unlock()

		if shouldRefreshPeer {
			updated, loadErr := a.store.Load(false)
			if loadErr == nil {
				updated.Set("b@example.invalid", seedDualWindowPoolAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 95, nowSnap.Add(5*time.Hour), 95, nowSnap.Add(24*time.Hour), nowSnap))
				_ = a.store.Save(updated)
			}
		}
	}

	s := &runNowSession{
		settings:       settings,
		cwd:            t.TempDir(),
		interactiveTTY: true,
		ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	outcome, cancelled := a.awaitAutoSwapTarget(context.Background(), s, "a@example.invalid", autoSwapNeed{Family: "gemini"})
	if cancelled || !outcome.Swapped || outcome.TargetEmail != "b@example.invalid" {
		t.Fatalf("awaitAutoSwapTarget = (%+v, cancelled=%v), want immediate swap to b@example.invalid", outcome, cancelled)
	}
	if totalSlept > 30*time.Second {
		t.Fatalf("peerCacheReady early wake slept %v (>30s), indicating clock-skew backoff stall", totalSlept)
	}
}

func TestIntegrationV3Stage3PreemptionDoesNotReinjectSwarmDrainPrompt(t *testing.T) {
	home, convID := t.TempDir(), "conv-stage3-preempt"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{smallContextTurn, oldCheckpoint})

	p := newTestCompactor(home, convID, 18, true)
	p.cfg.PreCompactPct = 10
	p.SwarmDrainDeadline = 40 * time.Millisecond
	p.timing.Deadline = 100 * time.Millisecond
	p.SwarmActivityFunc = func() SwarmActivitySnapshot {
		return SwarmActivitySnapshot{ActiveWorkers: 3, HasSwarm: true}
	}

	b, term := newTestBridge(false)
	var drainEvents atomic.Int32
	p.onSwarmDrain = func(_, stage string, _ SwarmActivitySnapshot) {
		if stage == "drain_prompt" {
			drainEvents.Add(1)
		}
		if stage == "deadline_elapsed" {
			// Preempt Stage 3 /compact once by simulating a user draft in progress.
			_ = b.input.forwardUser([]byte("draft"))
		}
	}
	fresh := transcriptCheckpoint{StepIndex: 15, Status: "DONE", Content: "# Compacted on Stage 3 retry"}
	p.checkpoints = func(id string) ([]transcriptCheckpoint, error) {
		cps, err := readTranscriptCheckpoints(home, id)
		if strings.Contains(term.written(), "/compact\r") {
			fresh.CreatedAt = time.Now().UTC()
			cps = append(cps, fresh)
		}
		return cps, err
	}

	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)
	// First attempt: Stage 1 injects drain prompt, Stage 2 expires, Stage 3 /compact
	// is preempted because the user started typing a draft.
	time.Sleep(2 * p.timing.Idle)
	plan, ok := p.eligible(sess)
	if !ok {
		t.Fatal("expected initial plan to be eligible")
	}
	outcome1 := p.attemptOutcome(context.Background(), make(chan struct{}), sess, plan)
	if outcome1 != compactOutcomePreempted {
		t.Fatalf("first attempt outcome = %v, want compactOutcomePreempted", outcome1)
	}

	// Submit/clear the user draft so Stage 3 retry succeeds; Stage 1 drain prompt MUST NOT re-fire.
	_ = b.input.forwardUser([]byte("\r"))
	time.Sleep(2 * p.timing.Idle)
	plan2, ok := p.eligible(sess)
	if !ok {
		t.Fatal("expected retry plan to be eligible after Stage 3 preemption")
	}
	outcome2 := p.attemptOutcome(context.Background(), make(chan struct{}), sess, plan2)
	if outcome2 != compactOutcomeSubmitted || swaps.Load() != 1 {
		t.Fatalf("second attempt = (outcome=%v, swaps=%d), want submitted and 1 swap", outcome2, swaps.Load())
	}
	if n := strings.Count(term.written(), "Context budget is nearly exhausted"); n != 1 {
		t.Fatalf("swarm drain prompt injected %d times, want exactly 1; written=%q", n, term.written())
	}
	if drainEvents.Load() != 1 {
		t.Fatalf("drain_prompt events = %d, want 1", drainEvents.Load())
	}
}

func TestIntegrationV3StrictAccountOnlyTriggersAndActiveModelFamily(t *testing.T) {
	origSleep := autoSwapPaceSleep
	origNow := autoSwapNow
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	now := time.Date(2026, 12, 3, 23, 20, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() {
		autoSwapPaceSleep = origSleep
		autoSwapNow = origNow
	})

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
	launchTime := now.Add(-10 * time.Second)
	assess := func(checkCtx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision {
		return a.assessDrainForRecovery(checkCtx, s, recoveryHistory{}, "tase10@example.invalid", info, label, family, now)
	}

	// Select Gemini 4 Neon in active session.
	a.handleChildLogLine(context.Background(), st, `I1203 23:20:01.000000 622 model_config_manager.go:375] Propagating selected model override to backend: label="Gemini 4 Neon (XHigh)"`, launchTime, "tase10@example.invalid", model, trig, retried, swarmPaused, guardCache, assess)

	// Non-account transient 5xx, unknown executor errors, and short/capacity 429 lines must NEVER drain or set trigger class.
	ignoredLines := []string{
		`E1203 23:20:02.000000 100 errorreport.go:282] agent executor error: transport error (Unavailable, HTTP 503)`,
		`E1203 23:20:03.000000 100 errorreport.go:282] failed to construct executor: failed to resolve components: unknown component: tool "call_mcp_tool" not found in registry`,
		`E1203 23:20:04.000000 100 errorreport.go:282] agent executor error: unexpected internal error during turn`,
		`E1203 23:20:05.000000 100 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): RESOURCE_EXHAUSTED (code 429): Resets in 45s`,
		`E1203 23:20:06.000000 100 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): MODEL_CAPACITY_EXHAUSTED: Resets in 30m`,
	}
	for _, line := range ignoredLines {
		if a.handleChildLogLine(context.Background(), st, line, launchTime, "tase10@example.invalid", model, trig, retried, swarmPaused, guardCache, assess) {
			t.Fatalf("non-account error line must NOT trigger drain: %s", line)
		}
		if snap := trig.snapshot(); snap.Class != agyErrClassNone {
			t.Fatalf("non-account line set trigger class %q: %s", snap.Class, line)
		}
	}

	// Account-level Third-party 429 with only 0%-Gemini Akalak must propagate ActiveModelFamily="gemini" and refuse drain.
	thirdPartyQuotaLine := `E1203 23:20:07.000000 2229 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Third-party quota reached. Resets in 47h32m54s.: RESOURCE_EXHAUSTED`
	if a.handleChildLogLine(context.Background(), st, thirdPartyQuotaLine, launchTime, "tase10@example.invalid", model, trig, retried, swarmPaused, guardCache, assess) {
		t.Fatal("must not drain when only 0 pct Gemini Akalak has Claude quota")
	}

	// Adding a dual-family healthy backup allows clean drain with ActiveModelFamily="gemini" preserved.
	if latest, loadErr := a.store.Load(false); loadErr == nil && latest != nil {
		accs = latest
	}
	healthy := seedFamilyQuotaAccount("healthy@example.invalid", "g1-ultra-tier", "Google AI Ultra", 60, 80, now)
	seedModelCatalog(healthy, []string{"gemini-4-neon"}, nil, now)
	accs.Set("healthy@example.invalid", healthy)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	trig2 := &childTrigger{}
	retried2 := newRetriedErrorGate()
	guardCache2 := newReactiveGuardCache()
	if !a.handleChildLogLine(context.Background(), st, thirdPartyQuotaLine, launchTime, "tase10@example.invalid", model, trig2, retried2, swarmPaused, guardCache2, assess) {
		t.Fatal("expected account-level quota 429 to drain once dual-family healthy backup exists")
	}
	snap := trig2.snapshot()
	if snap.Class != agyErrClassQuota || snap.Family != "claude" || snap.ActiveModelFamily != "gemini" {
		t.Fatalf("expected (Class=quota, Family=claude, ActiveModelFamily=gemini), got %+v", snap)
	}
}
