package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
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
	Park      bool
}

type notifyCall struct {
	Title string
	Body  string
	Level string
	Group string
}

type fakeRecoverDriver struct {
	mu         sync.Mutex
	panes      []sysHoldPaneInfo
	listErr    error
	captureErr error
	sent       []sentPaneText
	captures   map[string]string
	statuses   []statusCall
	notifies   []notifyCall
	onSend     func(sentPaneText)
	onNotify   func() error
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
	if f.captureErr != nil {
		return "", f.captureErr
	}
	// A pane without a scripted screen shows the empty prompt of an idle agy.
	if screen, ok := f.captures[paneID]; ok {
		return screen, nil
	}
	return emptyPromptScreen, nil
}

func (f *fakeRecoverDriver) SetPaneStatus(_ context.Context, paneID, status, agent, sessionID, detail string, park bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = append(f.statuses, statusCall{
		PaneID: paneID, Status: status, Agent: agent, SessionID: sessionID, Detail: detail, Park: park,
	})
	return nil
}

func (f *fakeRecoverDriver) Notify(_ context.Context, title, body, level, group string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onNotify != nil {
		if err := f.onNotify(); err != nil {
			return err
		}
	}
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
			"pane1": agyScreen("All tests passed.", ">"),
			"pane2": agyScreen("Antigravity CLI", ">"),
			"pane3": agyScreen("Build complete.", ">"),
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

	// Parked panes must call syshold pane status --park done --session ...
	doneCount := 0
	for _, st := range drv.statuses {
		if st.Status == "done" && st.Agent == "agy" && st.SessionID != "" && st.Park {
			doneCount++
		}
	}
	if doneCount != 3 {
		t.Fatalf("expected 3 syshold --park done status calls for parked panes, got %d (%+v)", doneCount, drv.statuses)
	}
	args := paneStatusArgs("p1", "done", "agy", "conv-1", "parked", true)
	if len(args) < 4 || args[2] != "--park" {
		t.Fatalf("paneStatusArgs missing --park: %v", args)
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
	if sum.Parked != 0 || len(drv.statuses) != 0 || len(drv.notifies) != 0 {
		t.Fatalf("must not record parked, notify, or set done status on exit timeout: sum=%+v statuses=%+v notifies=%+v", sum, drv.statuses, drv.notifies)
	}
	after, _ := ReadPaneCheckpoint(paths, "stubborn")
	if after.CleanExit || after.ParkedByRecover {
		t.Fatalf("must not mark CleanExit/ParkedByRecover on exit timeout: %+v", after)
	}
}

func TestRecoverWaveLoopLeavesPanesTakenWhileQueued(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	drv := &fakeRecoverDriver{panes: []sysHoldPaneInfo{
		{PaneID: "p-editor", FgName: "vim"},
		{PaneID: "p-other-pane", FgName: "zsh"},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sleeps := 0
	deps := recoverDeps{
		paths:  paths,
		driver: drv,
		now:    func() time.Time { return now },
		sleep: func(_ context.Context, d time.Duration) error {
			now = now.Add(d)
			sleeps++
			if sleeps >= 3 {
				cancel()
			}
			return nil
		},
		isProcessAlive:   func(int) bool { return false },
		probeBudget:      func(int, int64) LocalSessionBudget { return LocalSessionBudget{} },
		pollInterval:     10 * time.Second,
		readinessTimeout: 40 * time.Millisecond,
		readinessPoll:    20 * time.Millisecond,
		fallbackAfter:    20 * time.Millisecond,
	}
	if err := requireFreeRecoveryPane(ctx, deps, "p-editor"); !errors.Is(err, errRecoveryPaneInUse) {
		t.Fatalf("want errRecoveryPaneInUse for vim pane, got %v", err)
	}
	if err := requireFreeRecoveryPane(ctx, deps, "p-closed"); !errors.Is(err, errRecoveryPaneClosed) {
		t.Fatalf("want errRecoveryPaneClosed for missing pane, got %v", err)
	}
	conv := "11111111-1111-1111-1111-111111111111"
	queue := []recoveryCandidate{
		{PaneID: "p-editor", ConversationID: conv, CWD: t.TempDir()},
		{PaneID: "p-closed", ConversationID: conv, CWD: t.TempDir()},
	}
	var summary RecoveryRunSummary
	(&Application{paths: paths}).runRecoveryWaveLoop(ctx, recoverOptions{MaxSlots: 2}, deps, queue, &summary)
	if len(drv.sent) != 0 {
		t.Fatalf("typed into a pane that is no longer an idle shell: %+v", drv.sent)
	}
	if summary.Skipped != 2 || summary.Launched != 0 || summary.Failed != 0 {
		t.Fatalf("want 2 skipped, got %+v", summary)
	}
}

func TestLaunchRecoveredPaneNoFallbackOnWaitingUserCleanExitOrStalePID(t *testing.T) {
	t.Run("waiting_user returns alive without fallback text", func(t *testing.T) {
		paths := testPaths(t)
		now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
		if err := WritePaneCheckpoint(paths, PaneCheckpoint{
			PaneID:    "p-wait",
			InSysHold: true,
			TurnState: "waiting_user",
			UpdatedAt: isoTime(now),
		}); err != nil {
			t.Fatal(err)
		}
		drv := &fakeRecoverDriver{panes: []sysHoldPaneInfo{{PaneID: "p-wait", FgName: "zsh"}}}
		deps := recoverDeps{
			paths:            paths,
			driver:           drv,
			now:              func() time.Time { return now },
			sleep:            func(context.Context, time.Duration) error { return nil },
			isProcessAlive:   func(int) bool { return false },
			readinessTimeout: 50 * time.Millisecond,
			readinessPoll:    10 * time.Millisecond,
			fallbackAfter:    20 * time.Millisecond,
		}
		slot, err := launchRecoveredPane(context.Background(), deps, recoveryCandidate{PaneID: "p-wait", ConversationID: "11111111-1111-1111-1111-111111111111", CWD: t.TempDir()})
		if err != nil || slot == nil || len(drv.sent) != 1 {
			t.Fatalf("expected immediate alive without fallback SendText, err=%v sent=%+v", err, drv.sent)
		}
	})

	t.Run("fresh CleanExit returns false without fallback text", func(t *testing.T) {
		paths := testPaths(t)
		now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
		if err := WritePaneCheckpoint(paths, PaneCheckpoint{
			PaneID:    "p-clean",
			InSysHold: true,
			CleanExit: true,
			TurnState: "idle",
			UpdatedAt: isoTime(now.Add(time.Second)),
		}); err != nil {
			t.Fatal(err)
		}
		drv := &fakeRecoverDriver{panes: []sysHoldPaneInfo{{PaneID: "p-clean", FgName: "zsh"}}}
		deps := recoverDeps{
			paths:            paths,
			driver:           drv,
			now:              func() time.Time { return now },
			sleep:            func(context.Context, time.Duration) error { return nil },
			isProcessAlive:   func(int) bool { return true },
			readinessTimeout: 50 * time.Millisecond,
			readinessPoll:    10 * time.Millisecond,
			fallbackAfter:    20 * time.Millisecond,
		}
		if slot, err := launchRecoveredPane(context.Background(), deps, recoveryCandidate{PaneID: "p-clean", ConversationID: "11111111-1111-1111-1111-111111111111", CWD: t.TempDir()}); err == nil || slot != nil || len(drv.sent) != 1 {
			t.Fatalf("CleanExit must fail launch without fallback, err=%v sent=%+v", err, drv.sent)
		}
	})

	t.Run("stale pre-launch checkpoint PID never triggers fallback", func(t *testing.T) {
		paths := testPaths(t)
		now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
		if err := WritePaneCheckpoint(paths, PaneCheckpoint{
			PaneID:    "p-stale",
			InSysHold: true,
			PID:       99999,
			TurnState: "idle",
			UpdatedAt: isoTime(now.Add(-time.Hour)),
		}); err != nil {
			t.Fatal(err)
		}
		drv := &fakeRecoverDriver{panes: []sysHoldPaneInfo{{PaneID: "p-stale", FgName: "zsh"}}}
		var mu sync.Mutex
		deps := recoverDeps{
			paths:            paths,
			driver:           drv,
			now:              func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
			sleep:            func(_ context.Context, d time.Duration) error { mu.Lock(); now = now.Add(d); mu.Unlock(); return nil },
			isProcessAlive:   func(pid int) bool { return pid == 99999 },
			readinessTimeout: 40 * time.Millisecond,
			readinessPoll:    20 * time.Millisecond,
			fallbackAfter:    20 * time.Millisecond,
		}
		if _, err := launchRecoveredPane(context.Background(), deps, recoveryCandidate{PaneID: "p-stale", ConversationID: "11111111-1111-1111-1111-111111111111", CWD: t.TempDir()}); err == nil || len(drv.sent) != 1 {
			t.Fatalf("stale checkpoint PID must not inject fallback prompt, err=%v sent=%+v", err, drv.sent)
		}
	})
}

func TestRecoverWaveLoopExitsCleanlyWhenIdleParkDisabled(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	cwd := t.TempDir()
	if err := WritePaneCheckpoint(paths, PaneCheckpoint{
		PaneID:         "p-idlepark-off",
		InSysHold:      true,
		ConversationID: "11111111-1111-1111-1111-111111111111",
		CWD:            cwd,
		TurnState:      "working",
		PID:            7777,
		UpdatedAt:      isoTime(now.Add(-time.Minute)),
	}); err != nil {
		t.Fatal(err)
	}
	drv := &fakeRecoverDriver{
		panes: []sysHoldPaneInfo{{PaneID: "p-idlepark-off", FgName: "zsh"}},
		onSend: func(s sentPaneText) {
			_ = WritePaneCheckpoint(paths, PaneCheckpoint{
				PaneID:         s.PaneID,
				InSysHold:      true,
				ConversationID: "11111111-1111-1111-1111-111111111111",
				CWD:            cwd,
				TurnState:      "idle",
				PID:            7778,
				UpdatedAt:      isoTime(now.Add(time.Second)),
			})
		},
	}
	var mu sync.Mutex
	a, _, errOut := newPhaseTestApp(t)
	a.paths = paths
	a.store = NewStore(paths)
	if err := a.store.Save(NewAccounts()); err != nil {
		t.Fatal(err)
	}
	deps := a.defaultRecoverDeps("")
	deps.paths = paths
	deps.driver = drv
	deps.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	deps.sleep = func(_ context.Context, d time.Duration) error { mu.Lock(); now = now.Add(d); mu.Unlock(); return nil }
	deps.bootID = func() string { return "boot-idle-0" }
	deps.isProcessAlive = func(int) bool { return false }
	deps.acquireBootGate = nil
	deps.probeBudget = func(maxS int, maxC int64) LocalSessionBudget {
		return LocalSessionBudget{Supported: true, MaxLocalSessions: maxS, MaxCompressorMB: maxC}
	}
	deps.readinessTimeout = 50 * time.Millisecond
	deps.readinessPoll = 10 * time.Millisecond
	deps.fallbackAfter = 20 * time.Millisecond
	deps.pollInterval = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if code := a.runRecover(ctx, recoverOptions{Auto: true, MaxSlots: 2, MaxAge: 24 * time.Hour, IdlePark: 0}, deps); code != 0 {
		t.Fatalf("runRecover failed: %d stderr=%q", code, errOut.String())
	}
	ledger, _ := readRecoveryLedger(paths)
	if ledger.LastCompletedBootID != "boot-idle-0" {
		t.Fatalf("expected LastCompletedBootID=boot-idle-0, got %+v", ledger)
	}
}

func TestRecoverDeferredResourcePressureDoesNotMarkBootCompleted(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	cwd := t.TempDir()
	if err := WritePaneCheckpoint(paths, PaneCheckpoint{
		PaneID:         "p-pressure",
		InSysHold:      true,
		ConversationID: "11111111-1111-1111-1111-111111111111",
		CWD:            cwd,
		TurnState:      "working",
		UpdatedAt:      isoTime(now.Add(-time.Minute)),
	}); err != nil {
		t.Fatal(err)
	}
	drv := &fakeRecoverDriver{panes: []sysHoldPaneInfo{{PaneID: "p-pressure", FgName: "zsh"}}}
	a, _, errOut := newPhaseTestApp(t)
	a.paths = paths
	a.store = NewStore(paths)
	if err := a.store.Save(NewAccounts()); err != nil {
		t.Fatal(err)
	}
	deps := a.defaultRecoverDeps("")
	deps.paths = paths
	deps.driver = drv
	deps.now = func() time.Time { return now }
	deps.sleep = func(context.Context, time.Duration) error { return nil }
	deps.bootID = func() string { return "boot-deferred" }
	deps.isProcessAlive = func(int) bool { return false }
	deps.acquireBootGate = nil
	deps.probeBudget = func(int, int64) LocalSessionBudget {
		return LocalSessionBudget{Supported: true, VMPressureLevel: vmPressureWarn, OverBudget: true, Reasons: []string{"swap"}}
	}
	deps.sleep = func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }
	deps.readinessTimeout = 20 * time.Millisecond
	deps.readinessPoll = 10 * time.Millisecond
	deps.fallbackAfter = 10 * time.Millisecond
	deps.pollInterval = time.Millisecond
	if code := a.runRecover(context.Background(), recoverOptions{Auto: true, MaxSlots: 2, MaxAge: 24 * time.Hour, IdlePark: time.Minute}, deps); code != 0 {
		t.Fatalf("code = %d stderr=%q", code, errOut.String())
	}
	ledger, _ := readRecoveryLedger(paths)
	if ledger.LastCompletedBootID != "" {
		t.Fatalf("deferred_resource_pressure must not mark boot completed: %+v", ledger)
	}
	for _, n := range drv.notifies {
		if n.Title == "Session Recovery Complete" {
			t.Fatalf("must not notify Session Recovery Complete when deferred: %+v", drv.notifies)
		}
	}
}

func TestWaitExitForPaneChecksAtDeadline(t *testing.T) {
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	exited := false
	drv := &fakeRecoverDriver{}
	drv.panes = []sysHoldPaneInfo{{PaneID: "p-dead", FgName: "agy"}}
	deps := recoverDeps{
		driver: drv,
		now:    func() time.Time { return now },
		sleep: func(_ context.Context, d time.Duration) error {
			now = now.Add(d)
			exited = true
			drv.mu.Lock()
			drv.panes = []sysHoldPaneInfo{{PaneID: "p-dead", FgName: "zsh"}}
			drv.mu.Unlock()
			return nil
		},
		isProcessAlive:   func(int) bool { return !exited },
		exitWaitTimeout:  50 * time.Millisecond,
		exitPollInterval: 50 * time.Millisecond,
	}
	if !waitExitForPane(context.Background(), deps, "p-dead", 9001) {
		t.Fatal("waitExitForPane must observe exit completed at deadline")
	}
}

func TestExtractTailSummaryUTF8AndSmallMaxChars(t *testing.T) {
	in := "บรรทัดภาษาไทยยาวมากเลยนะครับ"
	for _, m := range []int{1, 2, 3, 10} {
		out := extractTailSummary(in, m)
		if !utf8.ValidString(out) {
			t.Fatalf("maxChars=%d produced invalid UTF-8: %q", m, out)
		}
		if len([]rune(out)) > m {
			t.Fatalf("maxChars=%d rune length=%d exceeds limit: %q", m, len([]rune(out)), out)
		}
	}
}
