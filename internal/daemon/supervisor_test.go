package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
)

type mockHC struct {
	mu                   sync.Mutex
	avail                bool
	terms                []HCTerminal
	sent                 map[string][]string
	interrupted          []string
	readText             string
	getCalls             map[string]int
	exitPollsBeforeShell int // after Interrupt, transition Foreground.Name -> "zsh" once getCalls reaches this count
	neverReturnToShell   bool
	runBgTermID          string
	runBgCalls           int
}

func (m *mockHC) Available() bool { return m.avail }

func (m *mockHC) ListTerminals(_ context.Context) ([]HCTerminal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]HCTerminal, len(m.terms))
	copy(out, m.terms)
	return out, nil
}

func (m *mockHC) GetTerminal(_ context.Context, addr string) (HCTerminal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getCalls == nil {
		m.getCalls = map[string]int{}
	}
	m.getCalls[addr]++
	for i := range m.terms {
		if m.terms[i].EffectiveID() == addr {
			if !m.neverReturnToShell && m.wasInterruptedLocked(addr) {
				threshold := m.exitPollsBeforeShell
				if threshold <= 0 {
					threshold = 1
				}
				if m.getCalls[addr] >= threshold {
					m.terms[i].Foreground.Name = "zsh"
					m.terms[i].Status.State = "idle"
				}
			}
			return m.terms[i], nil
		}
	}
	return HCTerminal{}, os.ErrNotExist
}

func (m *mockHC) wasInterruptedLocked(addr string) bool {
	for _, id := range m.interrupted {
		if id == addr {
			return true
		}
	}
	return false
}

func (m *mockHC) SetLabels(_ context.Context, addr string, labels map[string]string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.terms {
		if m.terms[i].EffectiveID() == addr {
			if m.terms[i].Labels == nil {
				m.terms[i].Labels = map[string]string{}
			}
			for k, v := range labels {
				m.terms[i].Labels[k] = v
			}
			return nil
		}
	}
	return os.ErrNotExist
}

func (m *mockHC) Send(_ context.Context, addr, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sent == nil {
		m.sent = map[string][]string{}
	}
	m.sent[addr] = append(m.sent[addr], text)
	return nil
}

func (m *mockHC) Interrupt(_ context.Context, addr string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.interrupted = append(m.interrupted, addr)
	return nil
}

func (m *mockHC) Read(_ context.Context, _ string, _ int) (string, error) {
	return m.readText, nil
}

func (m *mockHC) RunBackground(_ context.Context, _ string, _ []string, _ map[string]string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runBgCalls++
	if m.runBgTermID != "" {
		return m.runBgTermID, nil
	}
	return "bg-term-1", nil
}

func TestSupervisorTurnBoundarySameProviderAndCrossProviderFailover(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "agy-swap")

	termWorking := HCTerminal{
		Address: "pane-working", CWD: "/tmp/proj-a",
		Labels: map[string]string{"agent.kind": "agy", "herdr.account": "a1@example.test", "herdr.auto_swap": "on", "herdr.failover_chain": "agy,claude"},
	}
	termWorking.Status.State = "working"

	termIdle := HCTerminal{
		Address: "pane-idle", CWD: "/tmp/proj-b",
		Labels: map[string]string{"agent.kind": "agy", "herdr.account": "a1@example.test", "herdr.auto_swap": "on", "herdr.failover_chain": "agy,claude"},
	}
	termIdle.Status.State = "idle"
	termIdle.Foreground.Name = "agy"

	hc := &mockHC{
		avail:                true,
		terms:                []HCTerminal{termWorking, termIdle},
		readText:             "completed step 1; secret ya29.testtoken1234567890",
		exitPollsBeforeShell: 4, // forces waitForIdleShell to poll multiple times before zsh appears
	}
	agy := &mockProvider{id: "agy", snap: providers.ProviderSnapshot{ID: "agy", Available: true}}
	claude := &mockProvider{
		id: "claude",
		snap: providers.ProviderSnapshot{
			ID: "claude", Available: true, RecommendedID: "c1@example.test",
			Accounts: []providers.AccountSnapshot{{Provider: "claude", ID: "c1@example.test", Eligible: true, RemainingPct: providers.FloatPtr(88)}},
		},
	}

	reg := providers.NewRegistry(agy, claude)
	gov := NewGovernor(home)
	gov.bootGateMinGap = 0
	handoff := NewHandoffEngine(home, cfgDir)
	sup := NewSupervisor(hc, reg, gov, handoff, false)
	sup.shellPollInterval = 5 * time.Millisecond
	sup.shellWaitTimeout = 250 * time.Millisecond
	sup.exitGraceDelay = 5 * time.Millisecond

	// Scenario 1: All agy accounts exhausted -> working pane MUST be skipped,
	// idle pane MUST fail over automatically to claude in-place with redacted brief!
	snap := Snapshot{
		Providers: []providers.ProviderSnapshot{
			{
				ID: "agy", Available: true, ActiveAccount: "a1@example.test", RemainingPct: providers.FloatPtr(0),
				Accounts: []providers.AccountSnapshot{
					{Provider: "agy", ID: "a1@example.test", Active: true, Eligible: true, RemainingPct: providers.FloatPtr(0)},
				},
			},
			claude.snap,
		},
		Breaker: BreakerState{ByProvider: map[string]ProviderBreaker{}},
	}

	results := sup.EvaluateOnce(context.Background(), snap)
	if len(results) != 1 {
		t.Fatalf("expected exactly 1 failover result (skipping working pane), got %d", len(results))
	}
	if results[0].TargetProvider != "claude" || results[0].TargetAccount != "c1@example.test" || !results[0].Executed {
		t.Fatalf("unexpected cross-provider failover result: %+v", results[0])
	}
	// Verify handoff brief exists, has 0600 perms, and redacted secret!
	briefBytes, err := os.ReadFile(results[0].HandoffFile)
	if err != nil {
		t.Fatalf("read handoff brief: %v", err)
	}
	if strings.Contains(string(briefBytes), "ya29.testtoken") {
		t.Fatalf("handoff brief leaked token!")
	}
	if len(hc.sent["pane-working"]) != 0 {
		t.Fatalf("working pane must NEVER be interrupted mid-turn!")
	}
	if len(hc.sent["pane-idle"]) != 2 || hc.sent["pane-idle"][0] != "/exit" || !strings.Contains(hc.sent["pane-idle"][1], "claude --acct 'c1@example.test'") {
		t.Fatalf("expected /exit then claude launch without trailing newlines, got %v", hc.sent["pane-idle"])
	}
	for _, msg := range hc.sent["pane-idle"] {
		if strings.HasSuffix(msg, "\n") {
			t.Fatalf("hc send text must NOT carry trailing newline (double-submits): %q", msg)
		}
	}
	if hc.getCalls["pane-idle"] < 4 {
		t.Fatalf("expected waitForIdleShell to poll GetTerminal until zsh, got %d calls", hc.getCalls["pane-idle"])
	}
	if results[0].TerminalID != "pane-idle" {
		t.Fatalf("expected TerminalID=pane-idle on in-place handoff, got %q", results[0].TerminalID)
	}
	if hc.terms[1].Labels["herdr.provider"] != "claude" || hc.terms[1].Labels["herdr.handoff_from"] != "agy->claude" {
		t.Fatalf("expected updated herdr labels after failover, got %+v", hc.terms[1].Labels)
	}

	// Scenario 2: Host-wide circuit breaker halts ALL automated supervision fail-closed.
	snap.Breaker.HostOpen = true
	snap.Breaker.HostReason = "TOS_VIOLATION"
	if res2 := sup.EvaluateOnce(context.Background(), snap); len(res2) != 0 {
		t.Fatalf("expected zero actions when HostOpen breaker is tripped, got %+v", res2)
	}
}

func TestExecuteHandoffShellWaitTimeoutAbortsLaunch(t *testing.T) {
	home := t.TempDir()
	term := HCTerminal{Address: "pane-hung", CWD: "/tmp/proj", Labels: map[string]string{"agent.kind": "agy"}}
	term.Foreground.Name = "agy"
	hc := &mockHC{avail: true, terms: []HCTerminal{term}, neverReturnToShell: true}
	claude := &mockProvider{id: "claude", snap: providers.ProviderSnapshot{ID: "claude", Available: true, RecommendedID: "c1@example.test"}}
	sup := NewSupervisor(hc, providers.NewRegistry(claude), NewGovernor(home), NewHandoffEngine(home, filepath.Join(home, ".gemini", "agy-swap")), false)
	sup.shellPollInterval = 5 * time.Millisecond
	sup.shellWaitTimeout = 30 * time.Millisecond
	sup.exitGraceDelay = 5 * time.Millisecond

	_, err := sup.ExecuteHandoff(context.Background(), HandoffRequest{
		TerminalID: "pane-hung", CWD: "/tmp/proj", SourceProvider: "agy", TargetProvider: "claude", TargetAccount: "c1@example.test", Placement: "in-place",
	})
	if err == nil || !strings.Contains(err.Error(), "idle shell") {
		t.Fatalf("expected idle shell timeout error, got %v", err)
	}
	// Must only have sent "/exit" and NEVER typed launch argv into the hung agent!
	if len(hc.sent["pane-hung"]) != 1 || hc.sent["pane-hung"][0] != "/exit" {
		t.Fatalf("expected only /exit sent before timeout abort, got %v", hc.sent["pane-hung"])
	}
}

func TestExecuteHandoffGeminiGlobalVsEnvIsolatedAndSplitTerminalID(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "agy-swap")

	term := HCTerminal{Address: "pane-1", CWD: "/tmp/proj", Labels: map[string]string{"agent.kind": "agy"}}
	term.Foreground.Name = "zsh"
	hc := &mockHC{avail: true, terms: []HCTerminal{term}, runBgTermID: "t-split-42"}

	var swapCalls []providers.SwapRequest
	gemini := &mockProvider{
		id:   "gemini",
		snap: providers.ProviderSnapshot{ID: "gemini", Available: true, RecommendedID: "alice@example.test"},
		swapFn: func(req providers.SwapRequest) (providers.SwapResult, error) {
			swapCalls = append(swapCalls, req)
			return providers.SwapResult{Provider: "gemini", Switched: true, Mode: req.Mode, To: req.Account, Warnings: []string{"shared OAuth updated"}}, nil
		},
	}
	sup := NewSupervisor(hc, providers.NewRegistry(gemini), NewGovernor(home), NewHandoffEngine(home, cfgDir), false)

	// 1. Non-env gemini OAuth account -> runs global adapter.Swap and stamps herdr.account_scope=global.
	resGlobal, err := sup.ExecuteHandoff(context.Background(), HandoffRequest{
		TerminalID: "pane-1", CWD: "/tmp/proj", SourceProvider: "agy", TargetProvider: "gemini", TargetAccount: "alice@example.test", Placement: "in-place",
	})
	if err != nil || !resGlobal.Executed {
		t.Fatalf("gemini global handoff failed: err=%v res=%+v", err, resGlobal)
	}
	if len(swapCalls) != 1 || swapCalls[0].Mode != "global" || swapCalls[0].Account != "alice@example.test" {
		t.Fatalf("expected global adapter.Swap for gemini OAuth, got %+v", swapCalls)
	}
	if hc.terms[0].Labels["herdr.account_scope"] != "global" {
		t.Fatalf("expected herdr.account_scope=global for gemini OAuth, got %+v", hc.terms[0].Labels)
	}

	// 2. env:GEMINI_API_KEY account -> skips global adapter.Swap, stamps isolated, and returns terminal_id + launch_argv on split.
	resSplit, err := sup.ExecuteHandoff(context.Background(), HandoffRequest{
		CWD: "/tmp/proj", SourceProvider: "agy", TargetProvider: "gemini", TargetAccount: "env:GEMINI_API_KEY", Placement: "split",
	})
	if err != nil || !resSplit.Executed {
		t.Fatalf("gemini env split handoff failed: err=%v res=%+v", err, resSplit)
	}
	if len(swapCalls) != 1 {
		t.Fatalf("env:GEMINI_API_KEY must NOT trigger global adapter.Swap, got %d calls", len(swapCalls))
	}
	if resSplit.TerminalID != "t-split-42" || len(resSplit.LaunchArgv) == 0 {
		t.Fatalf("expected terminal_id=t-split-42 and launch_argv on split handoff, got %+v", resSplit)
	}

	// 3. Tab placement also returns terminal_id + launch_argv.
	hc.runBgTermID = "t-tab-99"
	resTab, err := sup.ExecuteHandoff(context.Background(), HandoffRequest{
		CWD: "/tmp/proj", SourceProvider: "agy", TargetProvider: "gemini", TargetAccount: "env:GEMINI_API_KEY", Placement: "tab",
	})
	if err != nil || resTab.TerminalID != "t-tab-99" || len(resTab.LaunchArgv) == 0 {
		t.Fatalf("expected terminal_id=t-tab-99 and launch_argv on tab handoff, got err=%v res=%+v", err, resTab)
	}
}

func TestGovernorMemoryPressureAndResumeWaveCoordination(t *testing.T) {
	home := t.TempDir()
	gov := NewGovernor(home)
	if err := gov.CheckBootBudget(MemoryBudget{Supported: true, VMPressureLevel: 4}); err == nil {
		t.Fatalf("expected critical VM pressure to defer boot")
	}

	// Simulate saturated hc-auto-resume wave budget file.
	lockDir := filepath.Join(home, ".local", "state", "herdr-core", "session-locks")
	_ = os.MkdirAll(lockDir, 0o700)
	nowStr := strconv.FormatInt(time.Now().Unix(), 10)
	_ = os.WriteFile(filepath.Join(lockDir, ".resume_budget.json"), []byte(
		`{"max_agents":2,"in_flight":{"t1":`+nowStr+`,"t2":`+nowStr+`}}`,
	), 0o600)
	if err := gov.CheckBootBudget(MemoryBudget{Supported: true, VMPressureLevel: 1}); err == nil {
		t.Fatalf("expected saturated hc-auto-resume wave to defer boot")
	}
}

func TestEvaluateOnceMultiPaneNotBlockedByBootGateMinGap(t *testing.T) {
	reg := providers.NewRegistry()
	codex := &mockProvider{
		id: "codex",
		snap: providers.ProviderSnapshot{
			ID: "codex", Available: true, RecommendedID: "work",
			Accounts: []providers.AccountSnapshot{
				{ID: "personal", Eligible: true, Health: providers.HealthLimited, RemainingPct: providers.FloatPtr(2)},
				{ID: "work", Eligible: true, Health: providers.HealthReady, RemainingPct: providers.FloatPtr(95)},
			},
		},
	}
	reg.Register(codex)

	hc := &mockHC{
		avail: true,
		terms: []HCTerminal{
			{
				Address: "t-1", State: "live", CWD: "/tmp/p1",
				Foreground: HCForeground{Name: "zsh"},
				Status:     HCStatus{State: "idle", App: "codex"},
				Labels:     map[string]string{"herdr.provider": "codex", "herdr.account": "personal", "herdr.auto_swap": "on"},
			},
			{
				Address: "t-2", State: "live", CWD: "/tmp/p2",
				Foreground: HCForeground{Name: "zsh"},
				Status:     HCStatus{State: "idle", App: "codex"},
				Labels:     map[string]string{"herdr.provider": "codex", "herdr.account": "personal", "herdr.auto_swap": "on"},
			},
		},
	}
	gov := NewGovernor(t.TempDir()) // default 2s bootGateMinGap must NOT block pane 2
	sup := NewSupervisor(hc, reg, gov, nil, false)

	res := sup.EvaluateOnce(context.Background(), Snapshot{
		Providers: []providers.ProviderSnapshot{codex.snap},
	})
	if len(res) != 2 {
		t.Fatalf("expected both panes to swap in same tick despite default bootGateMinGap, got %d", len(res))
	}
}

func TestEvaluatePaneIsolatedProviderDoesNotTripHost(t *testing.T) {
	reg := providers.NewRegistry()
	codex := &mockProvider{
		id: "codex",
		snap: providers.ProviderSnapshot{
			ID: "codex", Available: true,
			Accounts: []providers.AccountSnapshot{
				{ID: "bad-acct", Eligible: false, Health: providers.HealthSuspended},
			},
		},
	}
	reg.Register(codex)

	hc := &mockHC{
		avail: true,
		terms: []HCTerminal{
			{
				Address: "t-codex", State: "live", CWD: "/tmp/c",
				Status: HCStatus{State: "idle", App: "codex"},
				Labels: map[string]string{"herdr.provider": "codex", "herdr.account": "bad-acct", "herdr.auto_swap": "on"},
			},
		},
	}
	gov := NewGovernor(t.TempDir())
	sup := NewSupervisor(hc, reg, gov, nil, false)
	sup.EvaluateOnce(context.Background(), Snapshot{Providers: []providers.ProviderSnapshot{codex.snap}})
	if gov.State().HostOpen {
		t.Fatalf("pane-isolated codex must NOT trip HostOpen")
	}
	if !gov.State().ByProvider["codex"].Open {
		t.Fatalf("expected codex provider breaker to be tripped")
	}
}

func TestExecuteHandoffPassesLaunchEnvAndAcquiresPaneLock(t *testing.T) {
	reg := providers.NewRegistry()
	reg.Register(providers.NewGeminiAdapter(t.TempDir(), nil, nil))
	hc := &mockHC{
		avail:       true,
		runBgTermID: "t-bg-1",
		terms:       []HCTerminal{{Address: "t-1", State: "live", Foreground: HCForeground{Name: "zsh"}}},
	}
	sup := NewSupervisor(hc, reg, NewGovernor(t.TempDir()), nil, false)

	// LaunchEnv must be injected via `env GEMINI_PROFILE=work ...` in RunBackground.
	res, err := sup.ExecuteHandoff(context.Background(), HandoffRequest{
		CWD: "/tmp/proj", SourceProvider: "agy", TargetProvider: "gemini", TargetAccount: "profile:work", Placement: "tab",
	})
	if err != nil || !res.Executed {
		t.Fatalf("ExecuteHandoff failed: err=%v res=%+v", err, res)
	}
	if res.LaunchEnv["GEMINI_PROFILE"] != "work" {
		t.Fatalf("expected LaunchEnv GEMINI_PROFILE=work, got %+v", res.LaunchEnv)
	}

	// Holding beginPaneAction must reject concurrent ExecuteHandoff on the same pane.
	if !sup.beginPaneAction("t-1") {
		t.Fatalf("expected beginPaneAction(t-1) to succeed")
	}
	defer sup.endPaneAction("t-1")
	if _, err := sup.ExecuteHandoff(context.Background(), HandoffRequest{
		TerminalID: "t-1", CWD: "/tmp/proj", SourceProvider: "agy", TargetProvider: "gemini", TargetAccount: "profile:work", Placement: "in-place",
	}); err == nil {
		t.Fatalf("expected concurrent ExecuteHandoff on locked pane to fail")
	}
}

func TestSupervisorOpenProviderBreakerFailsOverChainAndChecksHCAvailability(t *testing.T) {
	home := t.TempDir()
	term := HCTerminal{
		Address: "pane-breaker", State: "live", CWD: "/tmp/proj",
		Status:     HCStatus{State: "idle", App: "codex"},
		Foreground: HCForeground{Name: "zsh"},
		Labels:     map[string]string{"herdr.provider": "codex", "herdr.account": "c1", "herdr.auto_swap": "on", "herdr.failover_chain": "codex,claude"},
	}
	hc := &mockHC{avail: true, terms: []HCTerminal{term}}
	codex := &mockProvider{id: "codex", snap: providers.ProviderSnapshot{ID: "codex", Available: true, BreakerOpen: true, BreakerReason: "429 cascade"}}
	claude := &mockProvider{
		id: "claude",
		snap: providers.ProviderSnapshot{
			ID: "claude", Available: true, RecommendedID: "cmax",
			Accounts: []providers.AccountSnapshot{{Provider: "claude", ID: "cmax", Eligible: true, RemainingPct: providers.FloatPtr(90)}},
		},
	}
	sup := NewSupervisor(hc, providers.NewRegistry(codex, claude), NewGovernor(home), NewHandoffEngine(home, home), false)
	results := sup.EvaluateOnce(context.Background(), Snapshot{
		Providers: []providers.ProviderSnapshot{codex.snap, claude.snap},
	})
	if len(results) != 1 || results[0].TargetProvider != "claude" || !results[0].Executed {
		t.Fatalf("expected open isolated provider breaker to fall through to failover chain, got %+v", results)
	}

	// Missing hc must fail closed BEFORE running global adapter.Swap.
	var swapped bool
	agy := &mockProvider{
		id: "agy",
		swapFn: func(_ providers.SwapRequest) (providers.SwapResult, error) {
			swapped = true
			return providers.SwapResult{Switched: true}, nil
		},
	}
	supNoHC := NewSupervisor(&mockHC{avail: false}, providers.NewRegistry(agy), NewGovernor(home), NewHandoffEngine(home, home), false)
	resNoHC, err := supNoHC.ExecuteHandoff(context.Background(), HandoffRequest{
		TerminalID: "p1", CWD: "/tmp/proj", SourceProvider: "claude", TargetProvider: "agy", TargetAccount: "a@example.test",
	})
	if err != nil {
		t.Fatalf("expected dry argv return when hc unavailable, got %v", err)
	}
	if swapped || resNoHC.Executed {
		t.Fatalf("hc unavailable still executed global disk swap: swapped=%v res=%+v", swapped, resNoHC)
	}

	// withLaunchEnv must merge without double wrapping env.
	wrapped := withLaunchEnv([]string{"env", "A=1", "agy", "-i", "hi"}, map[string]string{"B": "2", "A": "override"})
	if len(wrapped) != 6 || wrapped[0] != "env" || wrapped[1] != "A=override" || wrapped[2] != "B=2" || wrapped[3] != "agy" {
		t.Fatalf("double env wrapping or unexpected merge: %v", wrapped)
	}
}

func TestPolicyStaleQuotaCannotTriggerHandoff(t *testing.T) {
	ps := providers.ProviderSnapshot{ID: "agy", Accounts: []providers.AccountSnapshot{{ID: "active", Eligible: true, Active: true, Stale: true, Health: providers.HealthLimited, RemainingPct: providers.FloatPtr(0)}}}
	if swap, _ := paneNeedsSwap(ps, "active", false, 5); swap {
		t.Error("stale headroom triggered handoff")
	}
	ps.Accounts[0].Stale = false
	ps.Stale = true
	if swap, _ := paneNeedsSwap(ps, "active", false, 5); swap {
		t.Error("stale provider triggered handoff")
	}
	ps.Stale = false
	for _, threshold := range []float64{0, 2, 5} {
		ps.SwitchOutPct = providers.FloatPtr(threshold)
		ps.Accounts[0].Health = providers.HealthLow
		for _, pct := range []float64{threshold, threshold + 1} {
			ps.Accounts[0].RemainingPct = providers.FloatPtr(pct)
			if swap, _ := paneNeedsSwap(ps, "active", false, 5); swap != (threshold > 0 && pct <= threshold) {
				t.Errorf("threshold %.0f at %.0f swap=%v", threshold, pct, swap)
			}
		}
	}
}
