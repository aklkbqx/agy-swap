package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type sentPaneText struct {
	PaneID string
	Text   string
	Enter  bool
}

type statusCall struct {
	PaneID    string
	Status    string
	Agent     string
	SessionID string
	Detail    string
}

type notifyCall struct {
	Title string
	Body  string
	Level string
	Group string
}

type fakeRecoverDriver struct {
	mu       sync.Mutex
	panes    []sysHoldPaneInfo
	listErr  error
	sent     []sentPaneText
	captures map[string]string
	statuses []statusCall
	notifies []notifyCall
	onSend   func(sentPaneText)
}

func (f *fakeRecoverDriver) ListPanes(_ context.Context) ([]sysHoldPaneInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]sysHoldPaneInfo, len(f.panes))
	copy(out, f.panes)
	return out, nil
}

func (f *fakeRecoverDriver) SendText(_ context.Context, paneID, text string, enter bool) error {
	f.mu.Lock()
	call := sentPaneText{PaneID: paneID, Text: text, Enter: enter}
	f.sent = append(f.sent, call)
	cb := f.onSend
	f.mu.Unlock()
	if cb != nil {
		cb(call)
	}
	return nil
}

func (f *fakeRecoverDriver) CaptureScreen(_ context.Context, paneID string, _ int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.captures[paneID], nil
}

func (f *fakeRecoverDriver) SetPaneStatus(_ context.Context, paneID, status, agent, sessionID, detail string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = append(f.statuses, statusCall{
		PaneID: paneID, Status: status, Agent: agent, SessionID: sessionID, Detail: detail,
	})
	return nil
}

func (f *fakeRecoverDriver) Notify(_ context.Context, title, body, level, group string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notifies = append(f.notifies, notifyCall{
		Title: title, Body: body, Level: level, Group: group,
	})
	return nil
}

func TestClassifyRecoveryCandidatesBucketsPriorityAndSalvage(t *testing.T) {
	now := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	dirA := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()
	dirWait := t.TempDir()
	dirSalvage := t.TempDir()

	checkpoints := []PaneCheckpoint{
		{
			PaneID:         "p-recent",
			InSysHold:      true,
			ConversationID: "11111111-1111-1111-1111-111111111111",
			CWD:            dirA,
			TurnState:      "working",
			UpdatedAt:      isoTime(now.Add(-5 * time.Minute)),
		},
		{
			PaneID:         "p-subagents",
			InSysHold:      true,
			ConversationID: "22222222-2222-2222-2222-222222222222",
			CWD:            dirB,
			TurnState:      "idle",
			HasSubagents:   true,
			UpdatedAt:      isoTime(now.Add(-30 * time.Minute)),
		},
		{
			PaneID:         "p-tb",
			InSysHold:      true,
			ConversationID: "33333333-3333-3333-3333-333333333333",
			CWD:            dirC,
			TurnState:      "working",
			TBTaskID:       "task-123",
			UpdatedAt:      isoTime(now.Add(-2 * time.Hour)),
		},
		{
			PaneID:         "p-waiting",
			InSysHold:      true,
			ConversationID: "44444444-4444-4444-4444-444444444444",
			CWD:            dirWait,
			TurnState:      "waiting_user",
			WaitDetail:     "ask_question",
			UpdatedAt:      isoTime(now.Add(-10 * time.Minute)),
		},
		{
			PaneID:         "p-stale",
			InSysHold:      true,
			ConversationID: "55555555-5555-5555-5555-555555555555",
			CWD:            dirA,
			TurnState:      "working",
			UpdatedAt:      isoTime(now.Add(-25 * time.Hour)),
		},
		{
			PaneID:         "p-clean",
			InSysHold:      true,
			ConversationID: "66666666-6666-6666-6666-666666666666",
			CWD:            dirA,
			TurnState:      "working",
			CleanExit:      true,
			UpdatedAt:      isoTime(now.Add(-1 * time.Minute)),
		},
		{
			PaneID:         "p-idle",
			InSysHold:      true,
			ConversationID: "77777777-7777-7777-7777-777777777777",
			CWD:            dirA,
			TurnState:      "idle",
			UpdatedAt:      isoTime(now.Add(-1 * time.Minute)),
		},
	}

	panes := []sysHoldPaneInfo{
		{PaneID: "p-recent", FgName: "zsh", Cwd: dirA},
		{PaneID: "p-subagents", FgName: "zsh", Cwd: dirB},
		{PaneID: "p-tb", FgName: "zsh", Cwd: dirC},
		{PaneID: "p-waiting", FgName: "zsh", Cwd: dirWait},
		{PaneID: "p-stale", FgName: "zsh", Cwd: dirA},
		{PaneID: "p-clean", FgName: "zsh", Cwd: dirA},
		{PaneID: "p-idle", FgName: "zsh", Cwd: dirA},
		{
			PaneID:            "p-salvage",
			FgName:            "zsh",
			Cwd:               dirSalvage,
			StatusUpdatedAtMs: now.Add(-20 * time.Minute).UnixMilli(),
			Labels: map[string]string{
				"syshold.last_agent":   "agy",
				"syshold.last_session": "88888888-8888-8888-8888-888888888888",
				"syshold.last_state":   "working",
			},
		},
	}

	buckets := classifyRecoveryCandidates(
		checkpoints,
		panes,
		24*time.Hour,
		now,
		func(int) bool { return false },
		func(p string) error { _, err := os.Stat(p); return err },
	)

	if len(buckets.AutoResume) != 4 {
		t.Fatalf("expected 4 auto_resume candidates, got %d: %+v", len(buckets.AutoResume), buckets.AutoResume)
	}
	wantOrder := []string{"p-tb", "p-subagents", "p-recent", "p-salvage"}
	for i, want := range wantOrder {
		if buckets.AutoResume[i].PaneID != want {
			t.Fatalf("auto_resume[%d] = %s, want %s (full=%+v)", i, buckets.AutoResume[i].PaneID, want, buckets.AutoResume)
		}
	}
	if len(buckets.WaitingUser) != 1 || buckets.WaitingUser[0].PaneID != "p-waiting" {
		t.Fatalf("unexpected waiting_user bucket: %+v", buckets.WaitingUser)
	}
	if len(buckets.Skipped) != 3 {
		t.Fatalf("expected 3 skipped items (stale, clean, idle), got %d: %+v", len(buckets.Skipped), buckets.Skipped)
	}
}

func TestRecoverBootIdempotencyAnd15MinCrashLoopBreaker(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.Accounts), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Accounts, []byte(`{"order":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	a, out, errOut := newPhaseTestApp(t)
	a.paths = paths
	drv := &fakeRecoverDriver{}

	baseTime := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	now := baseTime

	deps := a.defaultRecoverDeps("")
	deps.paths = paths
	deps.driver = drv
	deps.now = func() time.Time { return now }
	deps.bootID = func() string { return "BOOT-AAA" }
	deps.probeBudget = func(maxSessions int, maxCompMB int64) LocalSessionBudget {
		return evaluateLocalSessionBudgetWithMemory(0, 0, HostMemorySnapshot{Supported: true, TotalMemMB: 16384}, maxSessions, maxCompMB)
	}

	// 1. First --auto run on BOOT-AAA completes and records LastCompletedBootID.
	if code := a.runRecover(context.Background(), recoverOptions{Auto: true, MaxSlots: 5, MaxAge: 24 * time.Hour, PreflightTimeout: 2 * time.Second}, deps); code != 0 {
		t.Fatalf("first recover failed: code=%d stderr=%q", code, errOut.String())
	}

	// 2. Second --auto run on same BOOT-AAA is an idempotent no-op.
	out.Reset()
	if code := a.runRecover(context.Background(), recoverOptions{Auto: true, JSON: true, MaxSlots: 5, MaxAge: 24 * time.Hour, PreflightTimeout: 2 * time.Second}, deps); code != 0 {
		t.Fatalf("second recover failed: code=%d", code)
	}
	if !strings.Contains(out.String(), "already_completed_for_boot") {
		t.Fatalf("expected already_completed_for_boot, got %s", out.String())
	}

	// 3. Simulate an incomplete boot BOOT-BBB that crashed within 15m -> BOOT-CCC must trip circuit breaker!
	if err := writeRecoveryLedger(paths, RecoveryLedger{
		SchemaVersion:     recoveryLedgerSchemaVersion,
		LastStartedBootID: "BOOT-BBB",
		LastStartedAt:     isoTime(now.Add(-5 * time.Minute)),
	}); err != nil {
		t.Fatal(err)
	}
	deps.bootID = func() string { return "BOOT-CCC" }
	out.Reset()
	if code := a.runRecover(context.Background(), recoverOptions{Auto: true, JSON: true, MaxSlots: 5, MaxAge: 24 * time.Hour, PreflightTimeout: 2 * time.Second}, deps); code != 0 {
		t.Fatalf("auto mode safe trip returned %d, want 0", code)
	}
	if !strings.Contains(out.String(), "circuit_open_safe_mode") {
		t.Fatalf("expected circuit_open_safe_mode, got %s", out.String())
	}
	if len(drv.notifies) == 0 || drv.notifies[len(drv.notifies)-1].Level != "urgent" {
		t.Fatalf("expected urgent safe-mode notification, got %+v", drv.notifies)
	}

	// 4. Manual non-auto run while breaker open returns exit 2 until reset-breaker runs.
	if code := a.runRecover(context.Background(), recoverOptions{Auto: false, JSON: true, MaxSlots: 5, MaxAge: 24 * time.Hour, PreflightTimeout: 2 * time.Second}, deps); code != 2 {
		t.Fatalf("expected manual run with open breaker to exit 2, got %d", code)
	}
	if code := a.cmdRecoverResetBreaker(recoverOptions{JSON: true}); code != 0 {
		t.Fatalf("reset-breaker failed: code=%d", code)
	}
	ledger, err := readRecoveryLedger(paths)
	if err != nil || ledger.CircuitOpen {
		t.Fatalf("expected breaker cleared after reset-breaker, got %+v err=%v", ledger, err)
	}
}

func TestRecoverSlotWaveGateAutoParkPromoteAndPromptFallback(t *testing.T) {
	paths := testPaths(t)
	if err := os.MkdirAll(filepath.Dir(paths.Accounts), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.Accounts, []byte(`{"order":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	a, out, errOut := newPhaseTestApp(t)
	a.paths = paths

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	workDir := t.TempDir()
	// 4 candidates: p1, p2, p3 (will complete & auto-park), p4 (waiting_user during recovery -> never /exit!)
	paneIDs := []string{"pane1", "pane2", "pane3", "pane4"}
	panes := make([]sysHoldPaneInfo, 0, len(paneIDs))
	for i, pid := range paneIDs {
		convID := fmt.Sprintf("%d1111111-1111-1111-1111-111111111111", i+1)
		if err := WritePaneCheckpoint(paths, PaneCheckpoint{
			PaneID:         pid,
			InSysHold:      true,
			ConversationID: convID,
			CWD:            workDir,
			Project:        "proj-" + pid,
			TurnState:      "working",
			UpdatedAt:      isoTime(curTime.Add(-time.Duration(i+1) * time.Minute)),
		}); err != nil {
			t.Fatal(err)
		}
		panes = append(panes, sysHoldPaneInfo{PaneID: pid, FgName: "zsh", Cwd: workDir})
	}

	var memMu sync.Mutex
	pressureLevel := vmPressureNormal
	livePIDs := map[int]bool{}
	pidByPane := map[string]int{
		"pane1": 90001,
		"pane2": 90002,
		"pane3": 90003,
		"pane4": 90004,
	}

	drv := &fakeRecoverDriver{
		panes: panes,
		captures: map[string]string{
			"pane1": "All tests passed.",
			"pane2": "Antigravity CLI · Ask anything...",
			"pane3": "Build complete.",
		},
	}

	// Track per-pane launch & fallback injections:
	// - pane1: starts working immediately -> finishes -> idles 4m -> auto-parks -> unlocks pane3
	// - pane2: starts idle (simulating -i failure!), gets fallback prompt once, then turns working -> finishes -> idles -> auto-parks -> unlocks pane4
	// - pane3: finishes -> idles -> auto-parks
	// - pane4: transitions to waiting_user -> handed off cleanly without /exit!
	drv.onSend = func(call sentPaneText) {
		drv.mu.Lock()
		defer drv.mu.Unlock()
		if call.Text == "/exit" {
			memMu.Lock()
			pid := pidByPane[call.PaneID]
			delete(livePIDs, pid)
			delete(livePIDs, pid+100)
			memMu.Unlock()
			for i := range drv.panes {
				if drv.panes[i].PaneID == call.PaneID {
					drv.panes[i].FgName = "zsh"
				}
			}
			return
		}
		// Initial command launch vs fallback prompt injection.
		if strings.Contains(call.Text, "--resume") {
			for i := range drv.panes {
				if drv.panes[i].PaneID == call.PaneID {
					drv.panes[i].FgName = "agy"
				}
			}
			cp, _ := ReadPaneCheckpoint(paths, call.PaneID)
			pid := pidByPane[call.PaneID]
			cp.PID = pid
			cp.ChildPID = pid + 100
			memMu.Lock()
			livePIDs[pid] = true
			livePIDs[pid+100] = true
			memMu.Unlock()
			cp.UpdatedAt = isoTime(nowFn().Add(time.Second))
			if call.PaneID == "pane2" {
				// Simulate -i failing on TUI boot!
				cp.TurnState = "idle"
			} else {
				cp.TurnState = "working"
			}
			_ = WritePaneCheckpoint(paths, cp)
			return
		}
		// Fallback prompt injected into pane2!
		if call.PaneID == "pane2" && strings.Contains(call.Text, "[agy-swap recover]") {
			cp, _ := ReadPaneCheckpoint(paths, "pane2")
			cp.TurnState = "working"
			cp.UpdatedAt = isoTime(nowFn().Add(time.Second))
			_ = WritePaneCheckpoint(paths, cp)
		}
	}

	tickCount := 0
	deps := a.defaultRecoverDeps("")
	deps.paths = paths
	deps.driver = drv
	deps.now = nowFn
	deps.bootID = func() string { return "BOOT-WAVE-1" }
	deps.isProcessAlive = func(pid int) bool {
		memMu.Lock()
		defer memMu.Unlock()
		return livePIDs[pid] || livePIDs[pid-100]
	}
	deps.acquireBootGate = nil
	deps.readinessTimeout = 300 * time.Millisecond
	deps.fallbackAfter = 100 * time.Millisecond
	deps.readinessPoll = 50 * time.Millisecond
	deps.pollInterval = 30 * time.Second
	deps.exitWaitTimeout = 200 * time.Millisecond
	deps.exitPollInterval = 50 * time.Millisecond
	deps.sleep = func(_ context.Context, d time.Duration) error {
		advance(d)
		// Orchestrate deterministic state changes across ticks & RAM gate check.
		if d == deps.pollInterval {
			tickCount++
			switch tickCount {
			case 1:
				// Hold pane3 promotion behind RAM pressure for 1 tick!
				memMu.Lock()
				pressureLevel = vmPressureWarn
				memMu.Unlock()
				for _, pid := range []string{"pane1", "pane2"} {
					cp, _ := ReadPaneCheckpoint(paths, pid)
					cp.TurnState = "idle"
					cp.UpdatedAt = isoTime(nowFn())
					_ = WritePaneCheckpoint(paths, cp)
				}
			case 2:
				// After idle-park ticks, relieve RAM pressure so pane3/pane4 promote!
				memMu.Lock()
				pressureLevel = vmPressureNormal
				memMu.Unlock()
			case 12:
				// Transition pane3 -> idle (will auto-park) and pane4 -> waiting_user!
				cp3, _ := ReadPaneCheckpoint(paths, "pane3")
				cp3.TurnState = "idle"
				cp3.UpdatedAt = isoTime(nowFn())
				_ = WritePaneCheckpoint(paths, cp3)

				cp4, _ := ReadPaneCheckpoint(paths, "pane4")
				cp4.TurnState = "waiting_user"
				cp4.WaitDetail = "ask_question"
				cp4.UpdatedAt = isoTime(nowFn())
				_ = WritePaneCheckpoint(paths, cp4)
			}
		}
		return nil
	}
	deps.probeBudget = func(maxSessions int, maxCompMB int64) LocalSessionBudget {
		memMu.Lock()
		p := pressureLevel
		memMu.Unlock()
		return evaluateLocalSessionBudgetWithMemory(0, 0, HostMemorySnapshot{
			Supported:       true,
			TotalMemMB:      16384,
			CompressorMB:    1000,
			SwapUsedMB:      256,
			VMPressureLevel: p,
		}, maxSessions, maxCompMB)
	}

	opts := recoverOptions{
		Auto:             true,
		JSON:             true,
		MaxSlots:         2,
		MaxAge:           24 * time.Hour,
		IdlePark:         4 * time.Minute,
		PreflightTimeout: 2 * time.Second,
	}
	if code := a.runRecover(context.Background(), opts, deps); code != 0 {
		t.Fatalf("wave recover failed: code=%d stderr=%q", code, errOut.String())
	}

	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Summary RecoveryRunSummary `json:"summary"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("decode recover json: %v (%s)", err, out.String())
	}
	sum := env.Data.Summary
	if sum.Launched != 4 || sum.Parked != 3 || sum.Failed != 0 {
		t.Fatalf("unexpected recovery summary (want launched=4 parked=3 failed=0): %+v", sum)
	}

	// Verify pane2 got fallback prompt ONCE, and pane4 NEVER received /exit!
	drv.mu.Lock()
	defer drv.mu.Unlock()
	pane2FallbackCount := 0
	pane1FallbackCount := 0
	pane4ExitCount := 0
	for _, s := range drv.sent {
		if s.PaneID == "pane2" && strings.HasPrefix(s.Text, "[agy-swap recover]") {
			pane2FallbackCount++
		}
		if s.PaneID == "pane1" && strings.HasPrefix(s.Text, "[agy-swap recover]") {
			pane1FallbackCount++
		}
		if s.PaneID == "pane4" && s.Text == "/exit" {
			pane4ExitCount++
		}
	}
	if pane2FallbackCount != 1 {
		t.Fatalf("expected exactly 1 fallback prompt injection for pane2, got %d", pane2FallbackCount)
	}
	if pane1FallbackCount != 0 {
		t.Fatalf("expected 0 fallback prompt injections for pane1, got %d", pane1FallbackCount)
	}
	if pane4ExitCount != 0 {
		t.Fatalf("waiting_user pane4 must NEVER receive /exit, got %d", pane4ExitCount)
	}

	// Parked panes must call syshold pane status done --session ...
	doneCount := 0
	for _, st := range drv.statuses {
		if st.Status == "done" && st.Agent == "agy" && st.SessionID != "" {
			doneCount++
		}
	}
	if doneCount != 3 {
		t.Fatalf("expected 3 syshold done status calls for parked panes, got %d (%+v)", doneCount, drv.statuses)
	}
}

func TestRecoverAndWatchdogLaunchAgentPlistXML(t *testing.T) {
	a, out, errOut := newPhaseTestApp(t)
	code := a.Run(context.Background(), []string{
		"recover", "install-agent", "--dry-run",
		"--wait-path", "/Volumes/DataMount",
		"--max-slots", "5",
		"--idle-park", "4m",
	})
	if code != 0 {
		t.Fatalf("recover install-agent --dry-run failed: code=%d err=%q", code, errOut.String())
	}
	recXML := out.String()
	for _, want := range []string{
		"com.agy-swap.recover",
		"<string>recover</string>",
		"<string>--auto</string>",
		"<string>--wait-path</string>",
		"<string>/Volumes/DataMount</string>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<false/>",
	} {
		if !strings.Contains(recXML, want) {
			t.Fatalf("recover plist missing %q:\n%s", want, recXML)
		}
	}

	out.Reset()
	errOut.Reset()
	code = a.Run(context.Background(), []string{
		"watchdog", "install-agent", "--dry-run",
		"--interval", "10s",
		"--dwell", "30s",
		"--swap-mb", "6144",
	})
	if code != 0 {
		t.Fatalf("watchdog install-agent --dry-run failed: code=%d err=%q", code, errOut.String())
	}
	wdXML := out.String()
	for _, want := range []string{
		"com.agy-swap.watchdog",
		"<string>watchdog</string>",
		"<string>--swap-mb</string>",
		"<string>6144</string>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<true/>",
	} {
		if !strings.Contains(wdXML, want) {
			t.Fatalf("watchdog plist missing %q:\n%s", want, wdXML)
		}
	}

	// Verify --no-load writes plist without running launchctl.
	plistOut := filepath.Join(t.TempDir(), "com.agy-swap.recover.plist")
	out.Reset()
	code = a.Run(context.Background(), []string{
		"recover", "install-agent", "--no-load", "--plist-path", plistOut,
	})
	if code != 0 {
		t.Fatalf("recover install-agent --no-load failed: code=%d err=%q", code, errOut.String())
	}
	if _, err := os.Stat(plistOut); err != nil {
		t.Fatalf("expected plist written to %s: %v", plistOut, err)
	}
}

func TestRecoverControlCharInjectionGuardAndExitVerification(t *testing.T) {
	// 1. Control chars rejected by buildRecoveryShellCommand and sysHoldCLIDriver.SendText.
	if _, err := buildRecoveryShellCommand("/usr/local/bin/agy-swap", recoveryCandidate{
		PaneID:         "p1",
		ConversationID: "11111111-1111-1111-1111-111111111111",
		CWD:            "/tmp/dir\nwhoami",
	}, "hello"); err == nil {
		t.Fatal("expected newline in CWD to be rejected")
	}
	if _, err := buildRecoveryShellCommand("/usr/local/bin/agy-swap", recoveryCandidate{
		PaneID:         "p1",
		ConversationID: "bad\x03conv",
		CWD:            "/tmp/ok",
	}, "hello"); err == nil {
		t.Fatal("expected control char in ConversationID to be rejected")
	}
	cliDrv := newSysHoldCLIDriver(t.TempDir(), "/nonexistent/syshold")
	if err := cliDrv.SendText(context.Background(), "p1", "/exit\x03rm -rf /", true); err == nil || !strings.Contains(err.Error(), "control characters") {
		t.Fatalf("expected SendText to reject control chars, got %v", err)
	}

	// 2. parkRecoveredSlot must return false and NOT mark parked/clean when process refuses to exit!
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	if err := WritePaneCheckpoint(paths, PaneCheckpoint{
		PaneID:         "stubborn",
		InSysHold:      true,
		ConversationID: "11111111-1111-1111-1111-111111111111",
		TurnState:      "idle",
		PID:            55501,
		ChildPID:       55502,
	}); err != nil {
		t.Fatal(err)
	}
	drv := &fakeRecoverDriver{
		panes: []sysHoldPaneInfo{{PaneID: "stubborn", FgName: "agy"}},
	}
	var mu sync.Mutex
	deps := recoverDeps{
		paths:            paths,
		driver:           drv,
		now:              func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		sleep:            func(_ context.Context, d time.Duration) error { mu.Lock(); now = now.Add(d); mu.Unlock(); return nil },
		isProcessAlive:   func(int) bool { return true }, // refuses to exit
		exitWaitTimeout:  200 * time.Millisecond,
		exitPollInterval: 50 * time.Millisecond,
	}
	slot := &activeRecoveredSlot{
		Candidate: recoveryCandidate{PaneID: "stubborn", ConversationID: "11111111-1111-1111-1111-111111111111", Project: "stubborn"},
	}
	cp, _ := ReadPaneCheckpoint(paths, "stubborn")
	sum := &RecoveryRunSummary{}
	if parkRecoveredSlot(context.Background(), deps, slot, cp, sum) {
		t.Fatal("expected parkRecoveredSlot to return false when process stays alive past exitWaitTimeout")
	}
	if sum.Parked != 0 || len(drv.statuses) != 0 {
		t.Fatalf("must not record parked or set done status on exit timeout: sum=%+v statuses=%+v", sum, drv.statuses)
	}
	after, _ := ReadPaneCheckpoint(paths, "stubborn")
	if after.CleanExit || after.ParkedByRecover {
		t.Fatalf("must not mark CleanExit/ParkedByRecover on exit timeout: %+v", after)
	}
}
