package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const compactTestEmail = "a@example.invalid"

// newTestCompactor builds a compactor whose quota, swap check, and
// conversation lookups are fixed by the test; transcripts come from home.
func newTestCompactor(home, convID string, pct float64, possible bool) *proactiveCompactor {
	return &proactiveCompactor{
		cfg:                AutoSwapConfig{Mode: "turn-boundary", PreCompactPct: 12, PreCompactMinContextTokens: 50000},
		poll:               20 * time.Millisecond,
		checkpointDeadline: 3 * time.Second,
		timing:             injectTiming{Idle: 30 * time.Millisecond, Deadline: 2 * time.Second, Echo: time.Second, Poll: 5 * time.Millisecond},
		quotaPct:           func(string, string) (float64, bool) { return pct, true },
		contextSize:        func(id string) (int, bool) { return readTranscriptContextTokens(home, id) },
		swapPossible:       func(string, autoSwapNeed) bool { return possible },
		convID:             func(*monitorSession) string { return convID },
		checkpoints:        func(id string) ([]transcriptCheckpoint, error) { return readTranscriptCheckpoints(home, id) },
		attempted:          map[string]bool{},
		preemptions:        map[string]int{},
	}
}

const (
	bigContextTurn   = `{"type":"PLANNER_RESPONSE","status":"DONE","step_index":3,"input_tokens":120000,"cache_read_tokens":60000,"output_tokens":500}`
	smallContextTurn = `{"type":"PLANNER_RESPONSE","status":"DONE","step_index":5,"input_tokens":9000,"cache_read_tokens":1000,"output_tokens":200}`
	oldCheckpoint    = `{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":1,"created_at":"2026-11-30T10:00:00Z","content":"old"}`
)

func compactTestSession(b *ptyBridge, swaps *atomic.Int32) *monitorSession {
	model := &sessionModel{}
	model.set("Orchestrator (Neon)", "gemini")
	return &monitorSession{
		bridge: b,
		model:  model,
		email:  compactTestEmail,
		requestSwap: func(info agyErrorInfo, _, _ string) bool {
			if info.Class != agyErrClassProactive {
				return false
			}
			swaps.Add(1)
			return true
		},
	}
}

func TestReadTranscriptContextTokensUsesLatestTurn(t *testing.T) {
	home, convID := t.TempDir(), "conv-ctx"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","content":"hi"}`,
		bigContextTurn,
		oldCheckpoint,
		smallContextTurn,
	})
	got, ok := readTranscriptContextTokens(home, convID)
	if !ok || got != 10200 {
		t.Fatalf("context tokens = %d, %v; want 10200 from the latest turn", got, ok)
	}
	writeTranscriptFixture(t, home, "conv-empty", "transcript_full.jsonl", []string{`{"type":"USER_INPUT","content":"hi"}`})
	if got, ok := readTranscriptContextTokens(home, "conv-empty"); ok || got != 0 {
		t.Fatalf("no planner turns: got %d, %v", got, ok)
	}
}

func TestProactiveCompactEligibilityGates(t *testing.T) {
	home := t.TempDir()
	writeTranscriptFixture(t, home, "big", "transcript_full.jsonl", []string{bigContextTurn})
	writeTranscriptFixture(t, home, "small", "transcript_full.jsonl", []string{smallContextTurn})
	cases := []struct {
		name     string
		convID   string
		pct      float64
		possible bool
		prep     func(b *ptyBridge, sess *monitorSession)
		want     bool
	}{
		{"all conditions met", "big", 8, true, nil, true},
		{"quota still above pre-compact threshold", "big", 40, true, nil, false},
		{"context below minimum", "small", 8, true, nil, false},
		{"no account to swap to", "big", 8, false, nil, false},
		{"agent still working", "big", 8, true, func(b *ptyBridge, _ *monitorSession) { _, _ = b.screen.Write([]byte("WORKING")) }, false},
		{"user has a draft", "big", 8, true, func(b *ptyBridge, _ *monitorSession) { _ = b.input.forwardUser([]byte("half")) }, false},
		{"model family unknown", "big", 8, true, func(_ *ptyBridge, s *monitorSession) { s.model = &sessionModel{} }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestCompactor(home, tc.convID, tc.pct, tc.possible)
			b, _ := newTestBridge(false)
			var swaps atomic.Int32
			sess := compactTestSession(b, &swaps)
			if tc.prep != nil {
				tc.prep(b, sess)
			}
			time.Sleep(2 * p.timing.Idle)
			if _, got := p.eligible(sess); got != tc.want {
				t.Fatalf("eligible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProactiveCompactSucceedsOnFreshCheckpoint(t *testing.T) {
	home, convID := t.TempDir(), "conv-ok"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})
	p := newTestCompactor(home, convID, 8, true)
	b, term := newTestBridge(false)
	fresh := transcriptCheckpoint{StepIndex: 9, Status: "DONE", Content: "# Resuming from a compaction"}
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

	if swaps.Load() != 1 {
		t.Fatalf("requestSwap calls = %d, want 1", swaps.Load())
	}
	res, ok := p.takeCheckpoint(compactTestEmail)
	if !ok || res.ConvID != convID || res.Checkpoint.StepIndex != 9 {
		t.Fatalf("checkpoint = %+v, %v", res, ok)
	}
	if _, again := p.takeCheckpoint(compactTestEmail); again {
		t.Fatal("checkpoint must be handed over once")
	}
}

func TestProactiveCompactTimeoutDoesNotRetry(t *testing.T) {
	home, convID := t.TempDir(), "conv-timeout"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})
	p := newTestCompactor(home, convID, 8, true)
	p.checkpointDeadline = 120 * time.Millisecond
	b, term := newTestBridge(false)
	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)

	runCompactorUntilDone(t, p, sess)
	// A relaunch on the same account starts a new monitor; it must not
	// compact again.
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); p.run(context.Background(), stop, sess) }()
	time.Sleep(10 * p.poll)
	close(stop)
	<-done

	if n := strings.Count(term.written(), "/compact"); n != 1 {
		t.Fatalf("/compact typed %d times, want exactly once: %q", n, term.written())
	}
	if swaps.Load() != 0 {
		t.Fatalf("timed-out compact requested %d swaps", swaps.Load())
	}
	if _, ok := p.takeCheckpoint(compactTestEmail); ok {
		t.Fatal("timed-out compact recorded a checkpoint")
	}
	other := compactTestSession(b, &swaps)
	other.email = "b@example.invalid"
	time.Sleep(2 * p.timing.Idle)
	if _, ok := p.eligible(other); !ok {
		t.Fatal("a different account must still be eligible")
	}
}

// runCompactorUntilDone runs the monitor until it returns on its own after
// one attempt, failing the test if it keeps running.
func runCompactorUntilDone(t *testing.T, p *proactiveCompactor, sess *monitorSession) {
	t.Helper()
	stop := make(chan struct{})
	defer close(stop)
	done := make(chan struct{})
	go func() { defer close(done); p.run(context.Background(), stop, sess) }()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("compactor did not finish its single attempt")
	}
}

func TestProactiveCompactorMonitorIsNilSafe(t *testing.T) {
	var p *proactiveCompactor
	if p.monitor() != nil {
		t.Fatal("nil compactor must not install a monitor")
	}
	if _, ok := p.takeCheckpoint(compactTestEmail); ok {
		t.Fatal("nil compactor returned a checkpoint")
	}
}

func TestRenderAutoSwapSwitchedLinesCleanCheckpoint(t *testing.T) {
	line := renderAutoSwapSwitchedLines(
		"switched",
		"b@example.invalid",
		"Ultra",
		95,
		true,
		1200*time.Millisecond,
		handoffBriefResult{Markdown: "## Checkpoint Digest\n- next", StepCount: 1},
		"clean+checkpoint",
		false,
	)
	if !strings.Contains(line, "clean+checkpoint") {
		t.Fatalf("Switched() output = %q, want handoffMode clean+checkpoint", line)
	}
}

func TestProactiveSwapStartsFreshSessionWithCheckpointDigestAndCleanCheckpointUI(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()
	accA := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 8, 50, now)
	accA["token_data"] = sampleTokenWithRefresh("at-a", "rt-a", now.Add(time.Hour))
	accB := seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now)
	accB["token_data"] = sampleTokenWithRefresh("at-b", "rt-b", now.Add(time.Hour))
	accs.Set("a@example.invalid", accA)
	accs.Set("b@example.invalid", accB)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "a@example.invalid")

	convID := "11111111-2222-3333-4444-555555555555"
	writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":0,"content":"Build feature X for a@example.invalid"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"update_steps","args":{"steps":[{"status":"in_progress","title":"Stale pre-compact step"}]}}]}`,
	})

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.HandoffMode = "resume"
	settings.AutoSwap.AllowCrossAccountResume = false
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	var uiBuf bytes.Buffer
	t.Setenv("AGY_SWAP_REDUCED_MOTION", "1")
	comp := a.newProactiveCompactor(&runNowSession{cwd: a.paths.Home, settings: settings})
	comp.recordCheckpoint(compactCheckpointResult{
		Email:  "a@example.invalid",
		ConvID: convID,
		Checkpoint: transcriptCheckpoint{
			StepIndex: 12,
			CreatedAt: now,
			Status:    "DONE",
			Content:   "# Resuming from a compaction\n\n## Task Overview\nShip proactive digest B\n\n## Next Steps\n- Continue safely on B\n\n# Conversation Logs\nraw internal dump for a@example.invalid",
		},
	})

	s := &runNowSession{
		opts:           extendedOptions{RunArgs: []string{"--resume", convID, "--model", "gemini"}},
		settings:       settings,
		command:        "agy",
		handoffMode:    "resume",
		cwd:            a.paths.Home,
		autoSwapActive: true,
		interactiveTTY: true,
		isAgyTarget:    true,
		ui:             newAutoSwapTransitionUI(&uiBuf, false),
		compactor:      comp,
	}
	child := runChildOutcome{
		Class:   agyErrClassProactive,
		Trigger: "proactive",
		Family:  "gemini",
		Label:   "Orchestrator (Neon)",
	}
	next, code, relaunch := a.recoverRunNow(context.Background(), s, child, recoveryHistory{}, 0, "a@example.invalid", "", s.opts.RunArgs)
	if !relaunch || code != 0 {
		t.Fatalf("recoverRunNow = (code=%d, relaunch=%v), want (0, true)", code, relaunch)
	}

	joined := strings.Join(next.Args, " ")
	if strings.Contains(joined, "--resume") || strings.Contains(joined, convID) {
		t.Fatalf("proactive swap must launch fresh session with no --resume or convID, got %q", next.Args)
	}
	if !strings.Contains(joined, "--model gemini") {
		t.Fatalf("expected user flags preserved, got %q", next.Args)
	}
	idx := strings.Index(joined, "Read ")
	if idx < 0 {
		t.Fatalf("relaunch args missing handoff brief path: %q", next.Args)
	}
	briefPath := strings.Fields(joined[idx+len("Read "):])[0]
	briefRaw, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatalf("read brief %s: %v", briefPath, err)
	}
	brief := string(briefRaw)
	if !strings.Contains(brief, "## Checkpoint Digest") || !strings.Contains(brief, "Ship proactive digest B") || !strings.Contains(brief, "Continue safely on B") {
		t.Fatalf("brief missing freshly compacted checkpoint digest:\n%s", brief)
	}
	if strings.Contains(brief, "Stale pre-compact step") || strings.Contains(brief, convID) || strings.Contains(brief, "a@example.invalid") {
		t.Fatalf("brief leaked pre-checkpoint or A trajectory metadata:\n%s", brief)
	}
	if !strings.Contains(uiBuf.String(), "clean+checkpoint") {
		t.Fatalf("Switched() UI must report clean+checkpoint, got:\n%s", uiBuf.String())
	}
}

func TestProactiveSwapBudgetAccountingJitterAndSafetyGates(t *testing.T) {
	origSleep, origNow := autoSwapPaceSleep, autoSwapNow
	var sleepCalls []time.Duration
	autoSwapPaceSleep = func(_ context.Context, d time.Duration) {
		sleepCalls = append(sleepCalls, d)
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }
	defer func() { autoSwapPaceSleep, autoSwapNow = origSleep, origNow }()

	a, _, _ := newPhaseTestApp(t)
	accs := NewAccounts()
	accA := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 8, 50, now)
	accA["token_data"] = sampleTokenWithRefresh("at-a", "rt-a", now.Add(time.Hour))
	accB := seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now)
	accB["token_data"] = sampleTokenWithRefresh("at-b", "rt-b", now.Add(time.Hour))
	accC := seedFamilyQuotaAccount("c@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now)
	accC["token_data"] = sampleTokenWithRefresh("at-c", "rt-c", now.Add(time.Hour))
	accs.Set("a@example.invalid", accA)
	accs.Set("b@example.invalid", accB)
	accs.Set("c@example.invalid", accC)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "a@example.invalid")

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.MinDwellSeconds = 0
	settings.AutoSwap.MaxSwapsPerHour = 2
	settings.AutoSwap.MaxSwapsPerDay = 6
	settings.AutoSwap.PaceJitterMinMs = 45
	settings.AutoSwap.PaceJitterMaxMs = 95
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	// One expired (>25h) timestamp plus one recent reactive swap timestamp.
	a.saveAutoSwapState(AutoSwapState{
		SwapTimestamps: []string{
			isoTime(now.Add(-25 * time.Hour)),
			isoTime(now.Add(-10 * time.Minute)),
		},
	})

	convID := "conv-q7e9"
	writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})
	comp := a.newProactiveCompactor(&runNowSession{cwd: a.paths.Home, settings: settings})
	comp.convID = func(*monitorSession) string { return convID }
	comp.timing = fastInject
	comp.poll = 20 * time.Millisecond
	b, term := newTestBridge(false)
	comp.checkpoints = func(id string) ([]transcriptCheckpoint, error) {
		cps, err := readTranscriptCheckpoints(a.paths.Home, id)
		if strings.Contains(term.written(), "/compact\r") {
			cps = append(cps, transcriptCheckpoint{StepIndex: 9, CreatedAt: time.Now().UTC(), Status: "DONE", Content: "## Task Overview\nReady"})
		}
		return cps, err
	}
	var swaps atomic.Int32
	runCompactorUntilDone(t, comp, compactTestSession(b, &swaps))
	if len(sleepCalls) != 1 {
		t.Fatalf("expected 1 jitter pause before compact, got %v", sleepCalls)
	}
	if d := sleepCalls[0]; d < 45*time.Millisecond || d > 95*time.Millisecond {
		t.Fatalf("pre-compact jitter %v outside [45ms, 95ms]", d)
	}

	s := &runNowSession{
		settings:       settings,
		handoffMode:    "clean-summary",
		cwd:            a.paths.Home,
		autoSwapActive: true,
		compactor:      comp,
	}
	child := runChildOutcome{Class: agyErrClassProactive, Trigger: "proactive", Family: "gemini", Label: "Orchestrator (Neon)"}
	_, code, relaunch := a.recoverRunNow(context.Background(), s, child, recoveryHistory{}, 0, "a@example.invalid", "", nil)
	if !relaunch || code != 0 {
		t.Fatalf("proactive swap recovery failed: code=%d relaunch=%v", code, relaunch)
	}
	if len(sleepCalls) != 2 {
		t.Fatalf("expected 2 jitter pauses (before compact + before relaunch), got %v", sleepCalls)
	}
	if d := sleepCalls[1]; d < 45*time.Millisecond || d > 95*time.Millisecond {
		t.Fatalf("pre-relaunch jitter %v outside [45ms, 95ms]", d)
	}

	st := a.loadAutoSwapState()
	if len(st.SwapTimestamps) != 2 {
		t.Fatalf("expected stale timestamp pruned and proactive swap recorded (len=2), got %v", st.SwapTimestamps)
	}

	// Hourly budget (2/2) is now exhausted by the proactive swap.
	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}
	if a.proactiveSwapPossible("b@example.invalid", "", need, now) {
		t.Fatal("proactiveSwapPossible must be false when MaxSwapsPerHour is reached after proactive swap")
	}

	// Daily budget (MaxSwapsPerDay) also blocks proactive swaps once timestamps reach cap.
	settings, _ = a.loadSettings()
	settings.AutoSwap.MaxSwapsPerHour = 4
	settings.AutoSwap.MaxSwapsPerDay = 2
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if a.proactiveSwapPossible("b@example.invalid", "", need, now) {
		t.Fatal("proactiveSwapPossible must be false when MaxSwapsPerDay is reached")
	}

	// HaltOnTosViolation blocks proactive swap when a suspended account exists.
	settings, _ = a.loadSettings()
	settings.AutoSwap.MaxSwapsPerDay = 12
	settings.AutoSwap.HaltOnTosViolation = true
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	accs, _ = a.store.Load(false)
	accs.ByEmail["c@example.invalid"]["eligibility"] = map[string]any{"state": "suspended", "reason": "tos"}
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if a.proactiveSwapPossible("b@example.invalid", "", need, now) {
		t.Fatal("proactiveSwapPossible must halt/block when a suspended account triggers HaltOnTosViolation")
	}

	// Open circuit still halts proactive swaps.
	accs, _ = a.store.Load(false)
	delete(accs.ByEmail["c@example.invalid"], "eligibility")
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	st.CircuitOpen = true
	a.saveAutoSwapState(st)
	outCircuit := a.resolveOrAttemptAutoSwapFor(context.Background(), "b@example.invalid", "", need, now)
	if outCircuit.Swapped || outCircuit.Status != "circuit_open" {
		t.Fatalf("expected circuit_open halt on proactive budget test, got %+v", outCircuit)
	}
}

func TestProactiveCompactDefaultMinContextTokensAndModeGate(t *testing.T) {
	defaults := defaultSettings().AutoSwap
	if defaults.PreCompactMinContextTokens != 50000 {
		t.Fatalf("default PreCompactMinContextTokens = %d, want 50000", defaults.PreCompactMinContextTokens)
	}

	home := t.TempDir()
	mediumTurn := `{"type":"PLANNER_RESPONSE","status":"DONE","step_index":2,"input_tokens":45000,"cache_read_tokens":15000,"output_tokens":300}`
	writeTranscriptFixture(t, home, "med", "transcript_full.jsonl", []string{mediumTurn})

	p := newTestCompactor(home, "med", 8, true)
	b, _ := newTestBridge(false)
	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)
	time.Sleep(2 * p.timing.Idle)
	if _, ok := p.eligible(sess); !ok {
		t.Fatal("60k context session must be eligible under 50k default threshold")
	}

	// reactive-only mode must skip proactive pre-compact completely.
	a, _, _ := newPhaseTestApp(t)
	reactiveSettings := defaultSettings()
	reactiveSettings.AutoSwap.Mode = "reactive-only"
	if comp := a.newProactiveCompactor(&runNowSession{cwd: home, settings: reactiveSettings}); comp != nil {
		t.Fatal("newProactiveCompactor must return nil in reactive-only mode")
	}
	p.cfg.Mode = "reactive-only"
	if _, ok := p.eligible(sess); ok {
		t.Fatal("eligible must return false in reactive-only mode")
	}
	runCompactorUntilDone(t, p, sess)
	if swaps.Load() != 0 {
		t.Fatalf("reactive-only compactor triggered %d swaps, want 0", swaps.Load())
	}
}

func TestProactiveQuotaPollerUsesLiveHubThrottledAndFallsBack(t *testing.T) {
	var hubCalls atomic.Int32
	var hubRemaining atomic.Int64
	hubRemaining.Store(8) // 8%

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/exa.language_server_pb.LanguageServerService/GetAuthStatus":
			fmt.Fprint(w, `{"email":"a@example.invalid","tier":{"id":"g1-ultra-tier","name":"Google AI Ultra"}}`)
		case "/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary":
			hubCalls.Add(1)
			frac := float64(hubRemaining.Load()) / 100.0
			fmt.Fprintf(w, `{"groups":[{"buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":%.2f,"resetTime":"2030-01-01T00:00:00Z"}]}]}`, frac)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())

	a, _, _ := newPhaseTestApp(t)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	accs := NewAccounts()
	// Disk snapshot is stale at 90% while live hub reports 8%!
	accs.Set("a@example.invalid", seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now))
	accs.Set("b@example.invalid", seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 42, 42, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	daemonDir := filepath.Join(a.paths.Home, ".gemini", "antigravity", "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hubRaw, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "httpPort": port, "csrfToken": "tok"})
	if err := os.WriteFile(filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", os.Getpid())), hubRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	curNow := now
	poller := newProactiveQuotaPoller(a.paths.Home, 60*time.Second, fetchLocalHubQuota, a.storedFamilyRemainingPct)
	poller.now = func() time.Time { return curNow }

	// 1. First poll hits live hub and sees 8% despite stale 90% on disk.
	pct, ok := poller.remainingPct(context.Background(), "a@example.invalid", "gemini")
	if !ok || pct != 8 {
		t.Fatalf("first live poll = (%.1f, %v), want (8.0, true)", pct, ok)
	}
	if hubCalls.Load() != 1 {
		t.Fatalf("hubCalls = %d, want 1", hubCalls.Load())
	}

	// 2. Second poll inside ActiveMinGapSeconds uses cached live snapshot without another RPC.
	hubRemaining.Store(5)
	curNow = curNow.Add(30 * time.Second)
	pct, ok = poller.remainingPct(context.Background(), "a@example.invalid", "gemini")
	if !ok || pct != 8 {
		t.Fatalf("throttled poll = (%.1f, %v), want cached (8.0, true)", pct, ok)
	}
	if hubCalls.Load() != 1 {
		t.Fatalf("hubCalls during throttle = %d, want 1", hubCalls.Load())
	}

	// 3. After minGap elapses, live hub is polled again and reflects updated 5%.
	curNow = curNow.Add(35 * time.Second)
	pct, ok = poller.remainingPct(context.Background(), "a@example.invalid", "gemini")
	if !ok || pct != 5 {
		t.Fatalf("post-gap poll = (%.1f, %v), want (5.0, true)", pct, ok)
	}
	if hubCalls.Load() != 2 {
		t.Fatalf("hubCalls after gap = %d, want 2", hubCalls.Load())
	}

	// 4. Mismatched account email falls back cleanly to storedFamilyRemainingPct (42%).
	pct, ok = poller.remainingPct(context.Background(), "b@example.invalid", "gemini")
	if !ok || pct != 42 {
		t.Fatalf("fallback poll for b = (%.1f, %v), want (42.0, true)", pct, ok)
	}
}

func TestProactiveCompactPreemptionDoesNotBurnAttemptAndRespectsRetryCap(t *testing.T) {
	home, convID := t.TempDir(), "conv-preempt"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})

	// 1. User types during pre-sleep -> attempt is NOT burned; once user submits
	// and goes idle again, the retry succeeds!
	p := newTestCompactor(home, convID, 8, true)
	b, term := newTestBridge(false)
	var sleepCount atomic.Int32
	p.paceSleep = func(_ context.Context, _ time.Duration) {
		if sleepCount.Add(1) == 1 {
			// User starts typing while pre-sleep is running!
			_ = b.input.forwardUser([]byte("wait"))
			go func() {
				time.Sleep(40 * time.Millisecond)
				_ = b.input.forwardUser([]byte("\r"))
			}()
		}
	}
	p.checkpoints = func(id string) ([]transcriptCheckpoint, error) {
		cps, err := readTranscriptCheckpoints(home, id)
		if strings.Contains(term.written(), "/compact\r") {
			cps = append(cps, transcriptCheckpoint{StepIndex: 11, CreatedAt: time.Now().UTC(), Status: "DONE", Content: "## Task Overview\nCompacted"})
		}
		return cps, err
	}
	var swaps atomic.Int32
	runCompactorUntilDone(t, p, compactTestSession(b, &swaps))
	if sleepCount.Load() < 2 {
		t.Fatalf("expected compactor to retry after pre-sleep user preemption, sleepCount=%d", sleepCount.Load())
	}
	if swaps.Load() != 1 {
		t.Fatalf("swaps = %d, want 1 after retry succeeded", swaps.Load())
	}
	if !p.wasAttempted(compactTestEmail) {
		t.Fatal("account should be marked attempted once /compact is actually submitted")
	}

	// 2. Repeated preemptions past cap (3 preemptions when maxPreemptions=2) stop
	// nagging the user and mark attempted without ever typing /compact.
	pCap := newTestCompactor(home, convID, 8, true)
	bCap, termCap := newTestBridge(false)
	var capSleeps atomic.Int32
	pCap.paceSleep = func(_ context.Context, _ time.Duration) {
		capSleeps.Add(1)
		_ = bCap.input.forwardUser([]byte("x\r"))
	}
	var capSwaps atomic.Int32
	runCompactorUntilDone(t, pCap, compactTestSession(bCap, &capSwaps))
	if capSleeps.Load() != 3 {
		t.Fatalf("expected 3 attempts (initial + 2 retries on preemption), got %d", capSleeps.Load())
	}
	if strings.Contains(termCap.written(), "/compact") {
		t.Fatalf("must not inject /compact when user preempted during sleep, got %q", termCap.written())
	}
	if !pCap.wasAttempted(compactTestEmail) {
		t.Fatal("expected retry cap to mark account attempted after repeated preemptions")
	}

	// 3. Mid-inject preemption (errInjectInterrupted) does NOT burn the attempt:
	// user types while echo is pending, then submits and goes idle, and retry succeeds.
	pMid := newTestCompactor(home, convID, 8, true)
	pMid.timing = injectTiming{Idle: 20 * time.Millisecond, Deadline: 400 * time.Millisecond, Echo: 300 * time.Millisecond, Poll: 5 * time.Millisecond}
	bMid, termMid := newTestBridge(true) // muted initially so inject waits for echo
	var midSwaps atomic.Int32
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for !strings.Contains(termMid.written(), "/compact") && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		_ = bMid.input.forwardUser([]byte("user-typed"))
		time.Sleep(25 * time.Millisecond)
		termMid.mu.Lock()
		termMid.mute = false
		termMid.mu.Unlock()
		_ = bMid.input.forwardUser([]byte("\r"))
	}()
	pMid.checkpoints = func(id string) ([]transcriptCheckpoint, error) {
		cps, err := readTranscriptCheckpoints(home, id)
		if strings.Contains(termMid.written(), "/compact\r") {
			cps = append(cps, transcriptCheckpoint{StepIndex: 12, CreatedAt: time.Now().UTC(), Status: "DONE", Content: "## Task Overview\nRetry ok"})
		}
		return cps, err
	}
	runCompactorUntilDone(t, pMid, compactTestSession(bMid, &midSwaps))
	if midSwaps.Load() != 1 {
		t.Fatalf("mid-inject preemption retry swaps = %d, want 1; written=%q", midSwaps.Load(), termMid.written())
	}
}

func TestProactivePreCompactJitterTrimmedAndPassesRunArgsToConvID(t *testing.T) {
	defaults := defaultSettings().AutoSwap
	for range 50 {
		d := proactivePreCompactJitter(defaults)
		if d < 500*time.Millisecond || d > 1500*time.Millisecond {
			t.Fatalf("proactivePreCompactJitter(defaults) = %v, want within [500ms, 1500ms]", d)
		}
	}
	if d := proactivePreCompactJitter(AutoSwapConfig{}); d != 0 {
		t.Fatalf("zero jitter config produced %v, want 0", d)
	}

	// Full A->B jitter stays 3-8s.
	for range 20 {
		d := autoSwapJitter(defaults)
		if d < 3000*time.Millisecond || d > 8000*time.Millisecond {
			t.Fatalf("autoSwapJitter(defaults) = %v, want within [3s, 8s]", d)
		}
	}

	// newProactiveCompactor passes s.opts.RunArgs (and sess.args on relaunch) to sessionConversationID.
	a, _, _ := newPhaseTestApp(t)
	settings := defaultSettings()
	comp := a.newProactiveCompactor(&runNowSession{
		opts:     extendedOptions{RunArgs: []string{"--resume", "conv-from-runargs"}},
		cwd:      t.TempDir(),
		settings: settings,
	})
	if comp == nil {
		t.Fatal("expected non-nil compactor in turn-boundary mode")
	}
	if got := comp.convID(&monitorSession{}); got != "conv-from-runargs" {
		t.Fatalf("convID from RunArgs = %q, want conv-from-runargs", got)
	}
	if got := comp.convID(&monitorSession{args: []string{"--resume", "conv-from-relaunch"}}); got != "conv-from-relaunch" {
		t.Fatalf("convID from sess.args = %q, want conv-from-relaunch", got)
	}
}

func TestProactiveCompactNeverCompactsForeignOwnedConversation(t *testing.T) {
	home, convID := t.TempDir(), "conv-owned-by-a"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})

	// 1. Direct compactor with convOwner pointing to Account A must refuse to
	// compact when Account B is running on that conversation, while still
	// allowing Account A (and unrecorded owner "").
	p := newTestCompactor(home, convID, 8, true)
	p.convOwner = func(id string) string {
		if id == convID {
			return "a@example.invalid"
		}
		return ""
	}
	b, term := newTestBridge(false)
	var swaps atomic.Int32
	sessB := compactTestSession(b, &swaps)
	sessB.email = "b@example.invalid"
	time.Sleep(2 * p.timing.Idle)

	if _, ok := p.eligible(sessB); ok {
		t.Fatal("Account B must NEVER be eligible for /compact on a conversation owned by Account A")
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); p.run(context.Background(), stop, sessB) }()
	time.Sleep(5 * p.poll)
	close(stop)
	<-done
	if strings.Contains(term.written(), "/compact") {
		t.Fatalf("proactive compactor injected /compact on foreign-owned conversation: %q", term.written())
	}

	sessA := compactTestSession(b, &swaps)
	sessA.email = "a@example.invalid"
	if _, ok := p.eligible(sessA); !ok {
		t.Fatal("owning Account A must remain eligible for proactive /compact")
	}

	p.convOwner = func(string) string { return "" }
	if _, ok := p.eligible(sessB); !ok {
		t.Fatal("unrecorded conversation owner must preserve normal proactive eligibility")
	}

	// 2. Application.newProactiveCompactor wires a.conversationOwner by default.
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 8, 50, now))
	accs.Set("b@example.invalid", seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 8, 50, now))
	accs.Set("c@example.invalid", seedFamilyQuotaAccount("c@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	a.recordConversationOwner(convID, "a@example.invalid", now)
	writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{bigContextTurn})

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.Mode = "turn-boundary"
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	comp := a.newProactiveCompactor(&runNowSession{
		opts:     extendedOptions{RunArgs: []string{"--resume", convID}},
		cwd:      a.paths.Home,
		settings: settings,
	})
	if comp == nil {
		t.Fatal("expected non-nil compactor")
	}
	comp.timing = fastInject
	b2, _ := newTestBridge(false)
	time.Sleep(2 * comp.timing.Idle)

	sessAppB := compactTestSession(b2, &swaps)
	sessAppB.email = "b@example.invalid"
	if _, ok := comp.eligible(sessAppB); ok {
		t.Fatal("newProactiveCompactor must wire a.conversationOwner and block Account B on Account A's conversation")
	}
	sessAppA := compactTestSession(b2, &swaps)
	sessAppA.email = "a@example.invalid"
	if _, ok := comp.eligible(sessAppA); !ok {
		t.Fatal("newProactiveCompactor must still allow owner Account A to compact")
	}
}
