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
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const compactTestEmail = "a@example.invalid"

// newTestCompactor builds a compactor whose quota, swap check, and
// conversation lookups are fixed by the test; transcripts come from home.
func newTestCompactor(home, convID string, pct float64, possible bool) *proactiveCompactor {
	return &proactiveCompactor{
		cfg:                AutoSwapConfig{Mode: "turn-boundary", SwitchOutPct: 5, PreCompactPct: 12, PreCompactMinContextTokens: 50000},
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
	settings.AutoSwap.PaceJitterMinMs = 3000
	settings.AutoSwap.PaceJitterMaxMs = 3500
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
	if d := sleepCalls[0]; d < 500*time.Millisecond || d > 1500*time.Millisecond {
		t.Fatalf("pre-compact jitter %v outside [500ms, 1500ms]", d)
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
	if d := sleepCalls[1]; d < 3000*time.Millisecond || d > 3500*time.Millisecond {
		t.Fatalf("pre-relaunch jitter %v outside [3000ms, 3500ms]", d)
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

	stubSelfIDEHubProcess(t)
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

func TestProactiveCompact429DuringAwaitAbortsQuicklyWithoutBurningAttempt(t *testing.T) {
	home, convID := t.TempDir(), "conv-429-compact"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})

	logPath := filepath.Join(t.TempDir(), "cli-swap-compact-429.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	p := newTestCompactor(home, convID, 8, true)
	p.checkpointDeadline = 5 * time.Second
	p.verifyBackoffFn = func() time.Duration { return 3 * time.Minute }
	p.paceSleep = func(context.Context, time.Duration) {}

	b, term := newTestBridge(false)
	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)
	sess.logPath = logPath

	// Once /compact is typed, confirm HandleUserInput and emit a real 429 line.
	wroteCh := make(chan struct{})
	go func() {
		defer close(wroteCh)
		deadline := time.Now().Add(2 * time.Second)
		for !strings.Contains(term.written(), "/compact\r") && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		lines := strings.Join([]string{
			`I1203 13:10:50.000000 100 input.go:10] HandleUserInput called with text: "/compact"`,
			`E1203 13:10:50.100000 100 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 4h44m15s.: RESOURCE_EXHAUSTED`,
		}, "\n") + "\n"
		_ = os.WriteFile(logPath, []byte(lines), 0o600)
	}()
	defer func() { <-wroteCh }()

	time.Sleep(2 * p.timing.Idle)
	start := time.Now()
	plan, ok := p.eligible(sess)
	if !ok {
		t.Fatal("expected session to be eligible for proactive compact")
	}
	stop := make(chan struct{})
	defer close(stop)
	outcome := p.attemptOutcome(context.Background(), stop, sess, plan)
	elapsed := time.Since(start)

	if outcome != compactOutcomeBackoff {
		t.Fatalf("outcome = %v, want compactOutcomeBackoff", outcome)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("awaitCheckpointWithLog took %v; expected quick abort on 429 instead of waiting for 5s deadline", elapsed)
	}
	if p.wasAttempted(compactTestEmail) {
		t.Fatal("429 during /compact must not permanently burn attempted")
	}
	if !p.inVerifyBackoff(compactTestEmail, p.nowUTC()) {
		t.Fatal("429 during /compact should place account in local backoff")
	}
	if swaps.Load() != 0 {
		t.Fatalf("swaps = %d, want 0 when /compact failed with 429", swaps.Load())
	}
}

func TestProactiveCompactUnconfirmedLogInjectBacksOffWithoutBurningAttempt(t *testing.T) {
	home, convID := t.TempDir(), "conv-unconfirmed"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})

	logPath := filepath.Join(t.TempDir(), "cli-swap-unconfirmed.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	p := newTestCompactor(home, convID, 8, true)
	p.timing.Deadline = 80 * time.Millisecond
	p.verifyBackoffFn = func() time.Duration { return 3 * time.Minute }
	p.paceSleep = func(context.Context, time.Duration) {}

	b, _ := newTestBridge(false)
	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)
	sess.logPath = logPath

	time.Sleep(2 * p.timing.Idle)
	plan, ok := p.eligible(sess)
	if !ok {
		t.Fatal("expected session to be eligible")
	}
	stop := make(chan struct{})
	defer close(stop)
	outcome := p.attemptOutcome(context.Background(), stop, sess, plan)
	if outcome != compactOutcomeBackoff {
		t.Fatalf("outcome = %v, want compactOutcomeBackoff", outcome)
	}
	if p.wasAttempted(compactTestEmail) {
		t.Fatal("unconfirmed /compact injection must not permanently burn attempted")
	}
	if !p.inVerifyBackoff(compactTestEmail, p.nowUTC()) {
		t.Fatal("unconfirmed /compact injection should enter local backoff")
	}
}

func TestProactiveSwitchOutDirectSwapBypassesMinContextAndSkipsCompact(t *testing.T) {
	home := t.TempDir()
	writeTranscriptFixture(t, home, "big", "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})
	writeTranscriptFixture(t, home, "small", "transcript_full.jsonl", []string{smallContextTurn})
	writeTranscriptFixture(t, home, "empty", "transcript_full.jsonl", []string{`{"type":"USER_INPUT","content":"hi"}`})

	t.Run("eligibility matrix for switch_out_pct reserve floor", func(t *testing.T) {
		cases := []struct {
			name            string
			convID          string
			pct             float64
			switchOutPct    int
			preCompactPct   int
			foreignOwner    bool
			swarmSnap       SwarmActivitySnapshot
			wantEligible    bool
			wantSkipCompact bool
		}{
			{"short conv at 3.7% <= switch_out_pct 5% triggers direct swap", "small", 3.7, 5, 12, false, SwarmActivitySnapshot{}, true, true},
			{"short conv at exact switch_out_pct 5% triggers direct swap", "small", 5.0, 5, 12, false, SwarmActivitySnapshot{}, true, true},
			{"no planner turns yet at 4% <= switch_out_pct triggers direct swap", "empty", 4.0, 5, 12, false, SwarmActivitySnapshot{}, true, true},
			{"short conv at 8% above switch_out_pct stays ineligible", "small", 8.0, 5, 12, false, SwarmActivitySnapshot{}, false, false},
			{"short conv with switch_out_pct disabled (0) stays ineligible", "small", 3.0, 0, 12, false, SwarmActivitySnapshot{}, false, false},
			{"long conv at 3.7% still runs /compact", "big", 3.7, 5, 12, false, SwarmActivitySnapshot{}, true, false},
			{"long conv at 0% skips doomed /compact and swaps directly", "big", 0.0, 5, 12, false, SwarmActivitySnapshot{}, true, true},
			{"0% with only paused monitor and no active workers swaps directly", "small", 0.0, 5, 12, false, SwarmActivitySnapshot{PausedWorkers: 1, HasSwarm: true}, true, true},
			{"0% with active swarm workers still skips doomed compact and swaps directly", "small", 0.0, 5, 12, false, SwarmActivitySnapshot{ActiveWorkers: 1, HasSwarm: true}, true, true},
			{"foreign-owned conv stays blocked even below switch_out_pct", "small", 3.0, 5, 12, true, SwarmActivitySnapshot{}, false, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p := newTestCompactor(home, tc.convID, tc.pct, true)
				p.cfg.SwitchOutPct = tc.switchOutPct
				p.cfg.PreCompactPct = tc.preCompactPct
				p.timing.Idle = 0
				if tc.swarmSnap != (SwarmActivitySnapshot{}) {
					snap := tc.swarmSnap
					p.SwarmActivityFunc = func() SwarmActivitySnapshot { return snap }
				}
				if tc.foreignOwner {
					p.convOwner = func(string) string { return "other@example.invalid" }
				}
				b, _ := newTestBridge(false)
				var swaps atomic.Int32
				sess := compactTestSession(b, &swaps)

				plan, ok := p.eligible(sess)
				if ok != tc.wantEligible {
					t.Fatalf("eligible = %v (plan=%+v), want %v", ok, plan, tc.wantEligible)
				}
				if ok && plan.skipCompact != tc.wantSkipCompact {
					t.Fatalf("plan.skipCompact = %v, want %v", plan.skipCompact, tc.wantSkipCompact)
				}
			})
		}
	})

	t.Run("direct reserve-floor swap skips /compact, honors verify backoff and user preemption", func(t *testing.T) {
		p := newTestCompactor(home, "small", 3.7, true)
		p.cfg.SwitchOutPct = 5
		p.cfg.PreCompactPct = 12
		p.timing.Idle = 0
		p.verifyBackoffFn = func() time.Duration { return 25 * time.Millisecond }

		var verifyCalls atomic.Int32
		p.verifySwapReady = func(context.Context, string, autoSwapNeed) bool {
			return verifyCalls.Add(1) >= 2
		}
		var compactDoneCalls atomic.Int32
		p.onCompactDone = func(string) { compactDoneCalls.Add(1) }

		b, term := newTestBridge(false)
		var sleepCalls atomic.Int32
		p.paceSleep = func(_ context.Context, _ time.Duration) {
			if sleepCalls.Add(1) == 1 {
				// Simulate user typing and submitting during pre-swap check -> must preempt cleanly and retry on next idle tick.
				_ = b.input.forwardUser([]byte("hold\r"))
			}
		}

		var swaps atomic.Int32
		runCompactorUntilDone(t, p, compactTestSession(b, &swaps))

		if verifyCalls.Load() < 2 {
			t.Fatalf("expected verifySwapReady retry after backoff, got %d calls", verifyCalls.Load())
		}
		if sleepCalls.Load() < 2 {
			t.Fatalf("expected retry after user preemption, got %d paceSleep calls", sleepCalls.Load())
		}
		if strings.Contains(term.written(), "/compact") {
			t.Fatalf("direct switch_out_pct swap must NOT inject /compact, wrote %q", term.written())
		}
		if swaps.Load() != 1 {
			t.Fatalf("swaps = %d, want 1", swaps.Load())
		}
		if compactDoneCalls.Load() != 0 {
			t.Fatalf("onCompactDone calls = %d, want 0 when /compact was skipped", compactDoneCalls.Load())
		}
		if _, ok := p.takeCheckpoint(compactTestEmail); ok {
			t.Fatal("direct switch_out_pct swap must not record a fake checkpoint")
		}
		if !p.wasAttempted(compactTestEmail) {
			t.Fatal("direct switch_out_pct swap must mark account attempted")
		}
	})
}

func TestProactiveSwitchOutDirectSwapRecoveryPromptAndUI(t *testing.T) {
	origSleep := autoSwapPaceSleep
	var sleepCalls []time.Duration
	autoSwapPaceSleep = func(_ context.Context, d time.Duration) { sleepCalls = append(sleepCalls, d) }
	defer func() { autoSwapPaceSleep = origSleep }()

	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()
	accA := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 3, 50, now)
	accA["token_data"] = sampleTokenWithRefresh("at-a", "rt-a", now.Add(time.Hour))
	accB := seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now)
	accB["token_data"] = sampleTokenWithRefresh("at-b", "rt-b", now.Add(time.Hour))
	accs.Set("a@example.invalid", accA)
	accs.Set("b@example.invalid", accB)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "a@example.invalid")

	convID := "22222222-3333-4444-5555-666666666666"
	writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{
		`{"type":"USER_INPUT","source":"USER_EXPLICIT","step_index":0,"content":"Continue small task"}`,
		smallContextTurn,
	})

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.Mode = "turn-boundary"
	settings.AutoSwap.SwitchOutPct = 5
	settings.AutoSwap.HandoffMode = "clean-summary"
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	var uiBuf bytes.Buffer
	t.Setenv("AGY_SWAP_REDUCED_MOTION", "1")
	comp := a.newProactiveCompactor(&runNowSession{cwd: a.paths.Home, settings: settings})
	s := &runNowSession{
		opts:           extendedOptions{RunArgs: []string{"--resume", convID}},
		settings:       settings,
		command:        "agy",
		handoffMode:    "clean-summary",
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
	if strings.Contains(joined, "after compacting") {
		t.Fatalf("relaunch prompt must not claim compaction when /compact was skipped: %q", joined)
	}
	if !strings.Contains(joined, proactiveLowQuotaPromptLead) {
		t.Fatalf("relaunch prompt missing proactive low-quota lead: %q", joined)
	}
	uiText := uiBuf.String()
	if strings.Contains(uiText, "Low quota, compacted") {
		t.Fatalf("UI banner must not claim compacted when /compact was skipped:\n%s", uiText)
	}
	if !strings.Contains(uiText, "Low quota (Gemini)") {
		t.Fatalf("UI banner missing truthful 'Low quota (Gemini)' label:\n%s", uiText)
	}
	if strings.Contains(uiText, "clean+checkpoint") {
		t.Fatalf("UI switched line must not claim clean+checkpoint when no checkpoint exists:\n%s", uiText)
	}
	if len(sleepCalls) != 1 {
		t.Fatalf("expected 1 A->B pacing sleep, got %v", sleepCalls)
	}
}

func TestProactiveCompactorReverifiesBeforeRequestSwapAndKeepsChildAlive(t *testing.T) {
	home, convID := t.TempDir(), "conv-toctou"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})

	now := time.Date(2026, 12, 3, 19, 6, 0, 0, time.UTC)
	p := newTestCompactor(home, convID, 8, true)
	p.timing.Idle = 0
	p.paceSleep = func(context.Context, time.Duration) {}
	p.now = func() time.Time { return now }
	p.verifyBackoffFn = func() time.Duration { return 3 * time.Minute }
	p.verifySwapReady = func(context.Context, string, autoSwapNeed) bool { return true }
	var reverifyCalls atomic.Int32
	p.reverifyBeforeSwap = func(context.Context, string, autoSwapNeed) bool {
		reverifyCalls.Add(1)
		return false // backup vanished while /compact was running!
	}

	b, term := newTestBridge(false)
	p.checkpoints = func(id string) ([]transcriptCheckpoint, error) {
		cps, err := readTranscriptCheckpoints(home, id)
		if strings.Contains(term.written(), "/compact\r") {
			cps = append(cps, transcriptCheckpoint{StepIndex: 14, CreatedAt: time.Now().UTC(), Status: "DONE", Content: "# Compacted"})
		}
		return cps, err
	}

	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)
	plan, ok := p.eligible(sess)
	if !ok {
		t.Fatal("expected eligible before /compact")
	}
	outcome := p.attemptOutcome(context.Background(), make(chan struct{}), sess, plan)
	if reverifyCalls.Load() != 1 {
		t.Fatalf("reverifyBeforeSwap calls = %d, want 1", reverifyCalls.Load())
	}
	if swaps.Load() != 0 {
		t.Fatalf("requestSwap calls = %d, want 0 when backup became unavailable during /compact", swaps.Load())
	}
	if outcome != compactOutcomeBackoff {
		t.Fatalf("outcome = %v, want compactOutcomeBackoff", outcome)
	}
	if !p.inVerifyBackoff(compactTestEmail, now) {
		t.Fatal("expected local verify backoff when post-compact reverify failed")
	}
	if _, hasCP := p.takeCheckpoint(compactTestEmail); hasCP {
		t.Fatal("must not leave dangling checkpoint when drain was aborted")
	}
}

func TestProactiveCompactorIgnoresAndDoesNotHijackManualCompact(t *testing.T) {
	home, convID := t.TempDir(), "conv-manual-compact"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn})

	logPath := filepath.Join(t.TempDir(), "cli-swap-manual.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 3, 16, 58, 0, 0, time.UTC)
	p := newTestCompactor(home, convID, 8, true)
	p.timing.Idle = 0
	p.paceSleep = func(context.Context, time.Duration) {}
	p.now = func() time.Time { return now }
	p.manualCompactCooldown = 5 * time.Minute

	b, term := newTestBridge(false)
	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)
	sess.logPath = logPath

	// User manually types /compact + Enter -> logged in session log while compactor is NOT injecting.
	_ = b.input.forwardUser([]byte("/compact\r"))
	manualLine := "I1203 16:58:15.942994 68495 input_loop.go:104] HandleUserInput called with text: \"/compact\"\n"
	if err := os.WriteFile(logPath, []byte(manualLine), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, ok := p.eligible(sess); ok {
		t.Fatal("proactiveCompactor must NOT be eligible while manual /compact is in flight or in cooldown")
	}

	// Even after manual /compact writes a DONE checkpoint 58s later, proactiveCompactor must NOT
	// inject a duplicate /compact or call requestSwap.
	now = now.Add(63 * time.Second)
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
		bigContextTurn,
		`{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":4,"created_at":"2026-12-03T16:59:13Z","content":"# Manual compact"}`,
	})
	if _, ok := p.eligible(sess); ok {
		t.Fatal("proactiveCompactor must NOT fire right after manual /compact completes")
	}
	if swaps.Load() != 0 {
		t.Fatalf("swaps = %d, want 0 after manual /compact", swaps.Load())
	}
	if strings.Contains(term.written(), "\x15/compact") {
		t.Fatalf("must not inject proactive /compact after manual /compact, wrote %q", term.written())
	}
}

func TestProactiveCompactorClearsVerifyBackoffOnPoolWake(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Date(2026, 12, 3, 19, 8, 0, 0, time.UTC)
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 8, 50, now))
	accs.Set("b@example.invalid", seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.Mode = "turn-boundary"
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	convID := "conv-pool-wake"
	writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{bigContextTurn})
	comp := a.newProactiveCompactor(&runNowSession{
		opts:     extendedOptions{RunArgs: []string{"--resume", convID}},
		cwd:      a.paths.Home,
		settings: settings,
	})
	if comp == nil {
		t.Fatal("expected non-nil compactor")
	}
	comp.now = func() time.Time { return now }
	comp.verifyBackoffFn = func() time.Duration { return 5 * time.Minute }
	comp.timing.Idle = 0
	comp.quotaPct = func(string, string) (float64, bool) { return 8, true }

	b, _ := newTestBridge(false)
	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)

	// Place account in 5m verify backoff -> ineligible.
	comp.setVerifyBackoff(compactTestEmail, now)
	if !comp.inVerifyBackoff(compactTestEmail, now) {
		t.Fatal("expected verify backoff active")
	}
	if _, ok := comp.eligible(sess); ok {
		t.Fatal("must stay ineligible while in verify backoff before pool wake")
	}

	// Touching .pool-wake clears verify backoff immediately without waiting 5m!
	touchPoolWake(a.paths, "account_added")
	if _, ok := comp.eligible(sess); !ok {
		t.Fatal("expected .pool-wake change to clear verify backoff and re-enable eligibility immediately")
	}
	if comp.inVerifyBackoff(compactTestEmail, now) {
		t.Fatal("verifyBackoff must be cleared after pool wake")
	}
}

func TestProactiveCompactorKeepsVerifyBackoffAcrossRoutineWrites(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()
	accs.Set(compactTestEmail, seedFamilyQuotaAccount(compactTestEmail, "g1-ultra-tier", "Google AI Ultra", 8, 50, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, err := a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.Mode = "turn-boundary"
	if err = a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	comp := a.newProactiveCompactor(&runNowSession{cwd: a.paths.Home, settings: settings})
	if comp == nil {
		t.Fatal("expected non-nil compactor")
	}
	comp.verifyBackoffFn = func() time.Duration { return 5 * time.Minute }
	comp.setVerifyBackoff(compactTestEmail, now)

	loaded, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	acc, ok := loaded.Get(compactTestEmail)
	if !ok {
		t.Fatal("seeded account is missing")
	}
	before := StatFingerprint(a.store.QuotaCachePath())
	if err := a.store.SaveQuotaCache(map[string]QuotaCacheUpdate{
		compactTestEmail: {Snapshot: getMap(acc["quota_snapshot"]), HasSnapshot: true},
	}); err != nil {
		t.Fatal(err)
	}
	if StatFingerprint(a.store.QuotaCachePath()).Equal(before) {
		t.Fatal("the quota cache write did not change the file")
	}
	comp.refreshPoolWatch()
	if !comp.inVerifyBackoff(compactTestEmail, now) {
		t.Fatal("a routine quota cache write must not cancel the backoff")
	}

	acc["note"] = "routine save"
	if err := a.store.Save(loaded); err != nil {
		t.Fatal(err)
	}
	comp.refreshPoolWatch()
	if !comp.inVerifyBackoff(compactTestEmail, now) {
		t.Fatal("a routine accounts save must not cancel the backoff")
	}
}

func TestProactiveCompactorIgnoresAuto429CooldownAndExpiredResetMaskingHealthyQuota(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Date(2026, 12, 9, 2, 47, 16, 0, time.UTC)
	prevNow := autoSwapNow
	autoSwapNow = func() time.Time { return now }
	defer func() { autoSwapNow = prevNow }()

	accs := NewAccounts()
	healthyWith429 := Account{
		"email": "a@example.invalid",
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now.Add(-5 * time.Minute)),
			"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra"},
			"groups": []any{
				map[string]any{
					"id":   "gemini",
					"name": "Gemini Models",
					"buckets": []any{
						map[string]any{"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.41, "reset_at": isoTime(now.Add(72 * time.Hour))},
						map[string]any{"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 0.98, "reset_at": isoTime(now.Add(280 * time.Minute))},
					},
				},
				map[string]any{
					"id":   "third_party",
					"name": "Claude and GPT models",
					"buckets": []any{
						map[string]any{"id": "3p-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.0, "reset_at": isoTime(now.Add(72 * time.Hour))},
					},
				},
			},
		},
		"quota_limits": map[string]any{
			cooldown429Key("gemini"): map[string]any{
				"family":      "gemini",
				"model":       "Orchestrator (Neon)",
				"observed_at": now.Add(-4 * time.Minute).Format(time.RFC3339Nano),
				"reset_at":    now.Add(55 * time.Minute).Format(time.RFC3339Nano),
				"source":      cooldown429Source,
			},
		},
	}
	accs.Set("a@example.invalid", healthyWith429)
	accs.Set("b@example.invalid", seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now))

	// Expired 0% 5h snapshot with no weekly headroom -> post-reset unknown, not 0%.
	expiredAcc := scheduledAccount(now.Add(-3*time.Hour), 0.0, 0.0, now.Add(-10*time.Minute))
	expiredAcc["email"] = "expired@example.invalid"
	accs.Set("expired@example.invalid", expiredAcc)

	// Sub-0.5% (0.3%) expired reset snapshot also counts as used-up/post-reset unknown.
	expiredTinyAcc := scheduledAccount(now.Add(-3*time.Hour), 0.003, 0.0, now.Add(-10*time.Minute))
	expiredTinyAcc["email"] = "expired-tiny@example.invalid"
	accs.Set("expired-tiny@example.invalid", expiredTinyAcc)

	// Mixed-window A: expired 5h reset with genuine 0% weekly whose reset is in the future -> still 0% (weekly is limiting).
	mixedWeeklyZeroAcc := Account{
		"email": "mixed-weekly@example.invalid",
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now.Add(-10 * time.Minute)),
			"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra"},
			"groups": []any{
				map[string]any{
					"id":   "gemini",
					"name": "Gemini Models",
					"buckets": []any{
						map[string]any{"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.0, "reset_at": isoTime(now.Add(24 * time.Hour))},
						map[string]any{"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 0.0, "reset_at": isoTime(now.Add(-5 * time.Minute))},
					},
				},
			},
		},
	}
	accs.Set("mixed-weekly@example.invalid", mixedWeeklyZeroAcc)

	// Mixed-window B: genuine 0% 5h (future reset) with stale expired 80% weekly -> still 0% (5h is limiting).
	mixedFiveHourZeroAcc := Account{
		"email": "mixed-5h@example.invalid",
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now.Add(-10 * time.Minute)),
			"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra"},
			"groups": []any{
				map[string]any{
					"id":   "gemini",
					"name": "Gemini Models",
					"buckets": []any{
						map[string]any{"id": "gemini-weekly", "name": "Weekly Limit Remaining", "window": "weekly", "remaining_fraction": 0.80, "reset_at": isoTime(now.Add(-5 * time.Minute))},
						map[string]any{"id": "gemini-5h", "name": "Five Hour Limit Remaining", "window": "5h", "remaining_fraction": 0.0, "reset_at": isoTime(now.Add(2 * time.Hour))},
					},
				},
			},
		},
	}
	accs.Set("mixed-5h@example.invalid", mixedFiveHourZeroAcc)

	// Genuine low quota (3% remaining, future reset) -> still triggers proactive compact/swap.
	lowAcc := scheduledAccount(now.Add(-1*time.Minute), 0.03, 0.50, now.Add(24*time.Hour))
	lowAcc["email"] = "low@example.invalid"
	accs.Set("low@example.invalid", lowAcc)

	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.Mode = "turn-boundary"
	settings.AutoSwap.PreCompactPct = 12
	settings.AutoSwap.SwitchOutPct = 5
	settings.AutoSwap.PreCompactMinContextTokens = 1000
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	reader := newCachedStoreQuotaReader(a.store)
	if pct, ok := reader.familyRemainingPct("a@example.invalid", "gemini"); !ok || pct < 40 || pct > 42 {
		t.Fatalf("healthy account with sibling auto_429 got (%v, ok=%v), want (~41, true)", pct, ok)
	}
	if pct, ok := reader.familyRemainingPct("expired@example.invalid", "gemini"); ok {
		t.Fatalf("expired reset 0%% account got (%v, ok=true), want unknown (ok=false)", pct)
	}
	if pct, ok := reader.familyRemainingPct("expired-tiny@example.invalid", "gemini"); ok {
		t.Fatalf("expired reset 0.3%% account got (%v, ok=true), want unknown (ok=false)", pct)
	}
	if pct, ok := reader.familyRemainingPct("mixed-weekly@example.invalid", "gemini"); !ok || pct != 0 {
		t.Fatalf("expired 5h + future 0%% weekly got (%v, ok=%v), want (0, true)", pct, ok)
	}
	if pct, ok := reader.familyRemainingPct("mixed-5h@example.invalid", "gemini"); !ok || pct != 0 {
		t.Fatalf("future 0%% 5h + expired 80%% weekly got (%v, ok=%v), want (0, true)", pct, ok)
	}
	if pct, ok := reader.familyRemainingPct("low@example.invalid", "gemini"); !ok || pct != 3 {
		t.Fatalf("genuinely low account got (%v, ok=%v), want (3, true)", pct, ok)
	}

	convID := "conv-auto429-mask"
	writeTranscriptFixture(t, a.paths.Home, convID, "transcript_full.jsonl", []string{bigContextTurn})
	comp := a.newProactiveCompactor(&runNowSession{
		opts:     extendedOptions{RunArgs: []string{"--resume", convID}},
		cwd:      a.paths.Home,
		settings: settings,
	})
	if comp == nil {
		t.Fatal("expected non-nil compactor")
	}
	comp.now = func() time.Time { return now }
	comp.timing.Idle = 0
	comp.quotaPoller.now = func() time.Time { return now }
	comp.quotaPoller.fetchHub = func(context.Context, string, string) (map[string]any, bool) { return nil, false }

	b, _ := newTestBridge(false)
	var swaps atomic.Int32
	sessHealthy := &monitorSession{
		bridge: b,
		model:  func() *sessionModel { m := &sessionModel{}; m.set("Orchestrator (Neon)", "gemini"); return m }(),
		email:  "a@example.invalid",
		requestSwap: func(agyErrorInfo, string, string) bool {
			swaps.Add(1)
			return true
		},
	}
	if _, ok := comp.eligible(sessHealthy); ok {
		t.Fatal("sibling session on healthy 98%/41% account with auto_429 must NOT trigger proactive Low quota")
	}

	sessExpired := &monitorSession{
		bridge: b,
		model:  sessHealthy.model,
		email:  "expired@example.invalid",
		requestSwap: func(agyErrorInfo, string, string) bool {
			swaps.Add(1)
			return true
		},
	}
	if _, ok := comp.eligible(sessExpired); ok {
		t.Fatal("expired reset 0%% account must NOT trigger proactive Low quota")
	}

	sessLow := &monitorSession{
		bridge: b,
		model:  sessHealthy.model,
		email:  "low@example.invalid",
		requestSwap: func(agyErrorInfo, string, string) bool {
			swaps.Add(1)
			return true
		},
	}
	if _, ok := comp.eligible(sessLow); !ok {
		t.Fatal("genuinely low 3%% account must still trigger proactive compactor")
	}
}

func TestProactiveCompactorSwarmDrainInjectNoEchoDoesNotSwap(t *testing.T) {
	home, convID := t.TempDir(), "conv-swarm-no-echo"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{smallContextTurn, oldCheckpoint})

	// Quota at 20% only enters proactive path via swarm drain threshold boost (base=12, active=3 -> 21%).
	p := newTestCompactor(home, convID, 20, true)
	p.cfg.PreCompactPct = 12
	p.cfg.SwitchOutPct = 5
	p.cfg.PreCompactMinContextTokens = 150000
	p.timing = injectTiming{Idle: 0, Echo: 25 * time.Millisecond, Poll: 5 * time.Millisecond, Deadline: 100 * time.Millisecond}

	snap := SwarmActivitySnapshot{ActiveWorkers: 3, HasSwarm: true}
	p.SwarmActivityFunc = func() SwarmActivitySnapshot { return snap }

	var stages []string
	p.onSwarmDrain = func(_, stage string, _ SwarmActivitySnapshot) {
		stages = append(stages, stage)
	}

	// Simulate terminal that does NOT echo the 242-char drain prompt back (errInjectNoEcho),
	// so Stage 1 fails before any /compact happens.
	b, term := newTestBridge(true)

	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)
	plan, ok := p.eligible(sess)
	if !ok {
		t.Fatal("expected swarm-active session at 20% (<= 21%) to be eligible for Stage 1 drain")
	}
	outcome := p.attemptOutcome(context.Background(), make(chan struct{}), sess, plan)
	if outcome != compactOutcomeBackoff {
		t.Fatalf("attemptOutcome on drain errInjectNoEcho = %v, want compactOutcomeBackoff", outcome)
	}
	if swaps.Load() != 0 {
		t.Fatalf("swaps = %d, want 0 when Stage 1 drain prompt failed echo", swaps.Load())
	}
	if strings.Contains(term.written(), "/compact") {
		t.Fatalf("unexpected /compact sent after drain inject failure: written=%q", term.written())
	}
	hasInjectFailed := false
	for _, s := range stages {
		if s == "inject_failed" {
			hasInjectFailed = true
			break
		}
	}
	if !hasInjectFailed {
		t.Fatalf("swarm drain stages = %v, want inject_failed recorded", stages)
	}
	if !p.inVerifyBackoff(plan.email, p.nowUTC()) {
		t.Fatal("expected verifyBackoff to be set after Stage 1 drain inject failure")
	}

	// Standalone subagents without an active swarm must NOT inflate threshold or bypass min context tokens.
	p2 := newTestCompactor(home, convID, 24, true)
	p2.cfg.PreCompactPct = 12
	p2.cfg.SwitchOutPct = 5
	p2.cfg.PreCompactMinContextTokens = 150000
	p2.timing = p.timing
	p2.SwarmActivityFunc = func() SwarmActivitySnapshot {
		return SwarmActivitySnapshot{ActiveSubagents: 5, HasSwarm: false}
	}
	if _, ok := p2.eligible(sess); ok {
		t.Fatal("non-swarm session with standalone ActiveSubagents at 24% and <150k tokens must NOT trigger proactive compact/swap")
	}

	// Standalone subagents without an active swarm also must NOT bypass PreCompactMinContextTokens
	// when quota is between SwitchOutPct and PreCompactPct (e.g. 10%).
	p3 := newTestCompactor(home, convID, 10, true)
	p3.cfg.PreCompactPct = 12
	p3.cfg.SwitchOutPct = 5
	p3.cfg.PreCompactMinContextTokens = 150000
	p3.timing = p.timing
	p3.SwarmActivityFunc = func() SwarmActivitySnapshot {
		return SwarmActivitySnapshot{ActiveSubagents: 5, HasSwarm: false}
	}
	if _, ok := p3.eligible(sess); ok {
		t.Fatal("non-swarm session with standalone ActiveSubagents at 10% and <150k tokens must NOT bypass min context tokens")
	}
}

func TestProactiveCompactorMarkAttemptedForNextAttemptUpdateConfigAndSwarm429(t *testing.T) {
	t.Run("markAttemptedForNextAttempt suppresses compact on SetAttempt(attempt+1)", func(t *testing.T) {
		p := newTestCompactor(t.TempDir(), "conv-next", 5, true)
		p.SetAttempt(0)
		p.markAttemptedForNextAttempt(compactTestEmail)
		if p.wasAttempted(compactTestEmail) {
			t.Fatal("attempt 0 must remain unmarked when marking next attempt")
		}
		p.SetAttempt(1)
		if !p.wasAttempted(compactTestEmail) {
			t.Fatal("attempt 1 must be marked attempted after markAttemptedForNextAttempt")
		}
	})

	t.Run("UpdateConfig is race-safe with concurrent eligible ticks", func(t *testing.T) {
		home, convID := t.TempDir(), "conv-cfg-race"
		writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})
		p := newTestCompactor(home, convID, 8, true)
		b, _ := newTestBridge(true)
		var swaps atomic.Int32
		sess := compactTestSession(b, &swaps)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				cfg := AutoSwapConfig{Mode: "turn-boundary", PreCompactPct: 12 + (i % 5), SwitchOutPct: 5, PreCompactMinContextTokens: 50000}
				p.UpdateConfig(cfg)
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				_, _ = p.eligible(sess)
				_ = p.manualCompactCooldownDuration()
			}
		}()
		wg.Wait()
	})

	t.Run("awaitCheckpointWithLog ignores suppressed swarm worker 429 and aborts on coordinator 429", func(t *testing.T) {
		home, convID := t.TempDir(), "conv-swarm-429"
		writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{oldCheckpoint})
		logPath := filepath.Join(t.TempDir(), "cli.log")
		if err := os.WriteFile(logPath, []byte(
			"I1203 19:00:01.000000 201 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out until the swarm moves past #4\n"+
				"E1203 19:00:01.005000 201 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 1h30m.\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		p := newTestCompactor(home, convID, 8, true)
		p.poll = 5 * time.Millisecond
		p.checkpointDeadline = 250 * time.Millisecond
		p.swarmProbe = newSwarmActivityProbe(home, newSwarmWorkerQuotaTracker())
		now := time.Now().UTC()
		p.now = func() time.Time { return now }

		stop := make(chan struct{})
		done := make(chan compactWaitStatus, 1)
		go func() {
			_, st := p.awaitCheckpointWithLog(context.Background(), stop, convID, 1, now.Add(-time.Second), logPath, 0)
			done <- st
		}()
		time.Sleep(25 * time.Millisecond)
		writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
			oldCheckpoint,
			`{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":2,"created_at":"` + isoTime(now) + `","content":"done"}`,
		})
		if st := <-done; st != compactWaitFound {
			t.Fatalf("suppressed worker 429 status = %v, want compactWaitFound", st)
		}

		// Coordinator 429 (unassociated GID) still returns compactWaitQuotaError.
		logPath2 := filepath.Join(t.TempDir(), "cli-coord.log")
		if err := os.WriteFile(logPath2, []byte(
			"E1203 19:00:02.005000 999 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 1h30m.\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		p2 := newTestCompactor(home, convID+"2", 8, true)
		p2.poll = 5 * time.Millisecond
		p2.checkpointDeadline = 200 * time.Millisecond
		_, st2 := p2.awaitCheckpointWithLog(context.Background(), stop, convID+"2", 1, now.Add(-time.Second), logPath2, 0)
		if st2 != compactWaitQuotaError {
			t.Fatalf("coordinator 429 status = %v, want compactWaitQuotaError", st2)
		}
	})
}
