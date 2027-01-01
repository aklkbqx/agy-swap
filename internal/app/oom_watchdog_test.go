package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseTopMemMBAndSimctlJSON(t *testing.T) {
	topOut := strings.Join([]string{
		"Processes: 500 total, 2 running",
		"PID    MEM",
		"1234   512M+",
		"5678   1.5G",
		"9012   2048K",
	}, "\n")
	if mb, ok := parseTopMemMB(topOut, 1234); !ok || mb != 512 {
		t.Fatalf("parseTopMemMB(1234) = (%d, %v), want (512, true)", mb, ok)
	}
	if mb, ok := parseTopMemMB(topOut, 5678); !ok || mb != 1536 {
		t.Fatalf("parseTopMemMB(5678) = (%d, %v), want (1536, true)", mb, ok)
	}
	if mb, ok := parseTopMemMB(topOut, 9012); !ok || mb != 2 {
		t.Fatalf("parseTopMemMB(9012) = (%d, %v), want (2, true)", mb, ok)
	}
	if _, ok := parseTopMemMB(topOut, 9999); ok {
		t.Fatal("expected missing PID to return ok=false")
	}

	simJSON := []byte(`{
		"devices": {
			"com.apple.CoreSimulator.SimRuntime.iOS-18-0": [
				{"udid": "U-2", "name": "iPhone 16", "state": "Booted"},
				{"udid": "U-1", "name": "iPhone 15", "state": "Shutdown"}
			]
		}
	}`)
	sims, err := parseSimctlBootedJSON(simJSON)
	if err != nil {
		t.Fatalf("parseSimctlBootedJSON: %v", err)
	}
	if len(sims) != 1 || sims[0].UDID != "U-2" {
		t.Fatalf("unexpected booted simulators: %+v", sims)
	}
}

func TestWatchdogDwellAndCriticalImmediateRemediation(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)

	simShutdownCalled := 0
	mem := HostMemorySnapshot{Supported: true, TotalMemMB: 16384, VMPressureLevel: vmPressureWarn, SwapUsedMB: 2048}

	deps := watchdogDeps{
		paths:    paths,
		now:      func() time.Time { return now },
		sleep:    sleepWithContext,
		probeMem: func() HostMemorySnapshot { return mem },
		listSimulators: func(_ context.Context) ([]bootedSimulatorDevice, error) {
			if simShutdownCalled > 0 {
				return nil, nil
			}
			return []bootedSimulatorDevice{{UDID: "SIM-1", Name: "iPhone 16", State: "Booted"}}, nil
		},
		shutdownSimulators: func(_ context.Context) error {
			simShutdownCalled++
			mem.VMPressureLevel = vmPressureNormal
			return nil
		},
		isProcessAlive: func(int) bool { return true },
	}
	opts := watchdogOptions{Once: true, Dwell: 30 * time.Second, SwapMB: 6144, IdleMin: 5 * time.Minute, ShutdownSimulators: true}

	// First tick at T+0: starts dwell, must NOT shut down simulator yet.
	rep1 := runWatchdogTick(context.Background(), opts, deps)
	if rep1.Status != "pressure_dwell_pending" || simShutdownCalled != 0 {
		t.Fatalf("expected dwell pending at T+0, got %+v simCalls=%d", rep1, simShutdownCalled)
	}

	// At T+20s (< 30s): still dwell pending.
	now = now.Add(20 * time.Second)
	rep2 := runWatchdogTick(context.Background(), opts, deps)
	if rep2.Status != "pressure_dwell_pending" || simShutdownCalled != 0 {
		t.Fatalf("expected dwell pending at T+20s, got %+v simCalls=%d", rep2, simShutdownCalled)
	}

	// At T+31s (>= 30s): shuts down simulator and recovers without touching panes!
	now = now.Add(11 * time.Second)
	rep3 := runWatchdogTick(context.Background(), opts, deps)
	if rep3.Status != "remediated" || simShutdownCalled != 1 {
		t.Fatalf("expected remediated via simulator shutdown at T+31s, got %+v simCalls=%d", rep3, simShutdownCalled)
	}

	// Critical pressure (level 4) triggers immediately without waiting for dwell.
	mem.VMPressureLevel = vmPressureCritical
	simShutdownCalled = 0
	repCrit := runWatchdogTick(context.Background(), opts, deps)
	if repCrit.Status != "remediated" || simShutdownCalled != 1 {
		t.Fatalf("expected immediate remediation on critical pressure=4, got %+v simCalls=%d", repCrit, simShutdownCalled)
	}
}

func TestWatchdogRemediationOrderLargestIdleOnlyAndDryRun(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC)
	drv := &fakeRecoverDriver{
		panes: []sysHoldPaneInfo{
			{PaneID: "idle-small", FgName: "agy"},
			{PaneID: "idle-large", FgName: "agy"},
			{PaneID: "working-huge", FgName: "agy"},
			{PaneID: "waiting-huge", FgName: "agy"},
			{PaneID: "subagent-huge", FgName: "agy"},
		},
		captures: map[string]string{
			"idle-small": emptyPromptScreen,
			"idle-large": emptyPromptScreen,
		},
	}

	seed := func(paneID, turnState string, pid int, hasSub bool, age time.Duration) {
		if err := WritePaneCheckpoint(paths, PaneCheckpoint{
			PaneID:         paneID,
			InSysHold:      true,
			ConversationID: "conv-" + paneID,
			Project:        paneID,
			TurnState:      turnState,
			HasSubagents:   hasSub,
			PID:            pid,
			LastTurnAt:     isoTime(now.Add(-age)),
			UpdatedAt:      isoTime(now.Add(-age)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("idle-small", "idle", 1001, false, 15*time.Minute)
	seed("idle-large", "idle", 1002, false, 8*time.Minute)
	seed("working-huge", "working", 1003, false, 20*time.Minute)
	seed("waiting-huge", "waiting_user", 1004, false, 20*time.Minute)
	seed("subagent-huge", "idle", 1005, true, 20*time.Minute)

	footprints := map[int]int64{
		1001: 400,
		1002: 1800,
		1003: 4000,
		1004: 3500,
		1005: 3200,
	}

	var stateMu sync.Mutex
	deadPIDs := map[int]bool{}
	mem := HostMemorySnapshot{Supported: true, TotalMemMB: 16384, VMPressureLevel: vmPressureCritical, SwapUsedMB: 7000}
	deps := watchdogDeps{
		paths: paths,
		now: func() time.Time {
			stateMu.Lock()
			defer stateMu.Unlock()
			return now
		},
		sleep: func(_ context.Context, d time.Duration) error {
			stateMu.Lock()
			now = now.Add(d)
			stateMu.Unlock()
			return nil
		},
		probeMem: func() HostMemorySnapshot {
			stateMu.Lock()
			defer stateMu.Unlock()
			return mem
		},
		probeFootprint: func(pid int) (int64, string) {
			return footprints[pid], "phys_footprint"
		},
		driver: drv,
		isProcessAlive: func(pid int) bool {
			stateMu.Lock()
			defer stateMu.Unlock()
			return !deadPIDs[pid]
		},
	}
	drv.onSend = func(call sentPaneText) {
		if call.Text == "/exit" && call.PaneID == "idle-large" {
			// Parking largest idle pane relieves host memory immediately!
			stateMu.Lock()
			deadPIDs[1002] = true
			mem.VMPressureLevel = vmPressureNormal
			mem.SwapUsedMB = 3000
			stateMu.Unlock()
			drv.mu.Lock()
			for i := range drv.panes {
				if drv.panes[i].PaneID == "idle-large" {
					drv.panes[i].FgName = "zsh"
				}
			}
			drv.mu.Unlock()
		}
	}

	// 1. Dry-run reports planned actions (idle-large before idle-small) and mutates NOTHING.
	a, out, errOut := newPhaseTestApp(t)
	a.paths = paths
	dryOpts := watchdogOptions{Once: true, DryRun: true, JSON: true, Dwell: 30 * time.Second, SwapMB: 6144, IdleMin: 5 * time.Minute}
	if code := a.runWatchdog(context.Background(), dryOpts, deps); code != 0 {
		t.Fatalf("dry-run watchdog failed: code=%d err=%q", code, errOut.String())
	}
	var dryEnv struct {
		OK   bool               `json:"ok"`
		Data watchdogTickReport `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &dryEnv); err != nil {
		t.Fatalf("decode dry-run json: %v (%s)", err, out.String())
	}
	if dryEnv.Data.Status != "dry_run_action_planned" || len(dryEnv.Data.Actions) != 2 {
		t.Fatalf("expected 2 planned actions (idle-large, idle-small), got %+v", dryEnv.Data)
	}
	if dryEnv.Data.Actions[0].Target != "idle-large" || dryEnv.Data.Actions[0].FootprintMB != 1800 || dryEnv.Data.Actions[0].Executed {
		t.Fatalf("expected largest idle victim first with Executed=false, got %+v", dryEnv.Data.Actions[0])
	}
	if len(drv.sent) != 0 {
		t.Fatalf("dry-run must not send /exit, sent=%+v", drv.sent)
	}

	// 2. Live execution parks idle-large, stops once pressure clears, leaves idle-small/working/waiting/subagent untouched!
	liveOpts := watchdogOptions{Once: true, Dwell: 30 * time.Second, SwapMB: 6144, IdleMin: 5 * time.Minute}
	rep := runWatchdogTick(context.Background(), liveOpts, deps)
	if rep.Status != "remediated" || len(rep.Actions) != 1 || rep.Actions[0].Target != "idle-large" || !rep.Actions[0].Executed {
		t.Fatalf("expected single live park of idle-large, got %+v", rep)
	}
	drv.mu.Lock()
	defer drv.mu.Unlock()
	if len(drv.sent) != 1 || drv.sent[0].PaneID != "idle-large" || drv.sent[0].Text != "/exit" {
		t.Fatalf("unexpected sent commands: %+v", drv.sent)
	}
}

func TestWatchdogMeasuresChildPIDFootprintAndRejectsTimedOutPark(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	if err := WritePaneCheckpoint(paths, PaneCheckpoint{
		PaneID:         "p-child",
		InSysHold:      true,
		ConversationID: "conv-child",
		Project:        "p-child",
		TurnState:      "idle",
		PID:            1001, // supervisor PID
		ChildPID:       2001, // real heavy child PID
		LastTurnAt:     isoTime(now.Add(-15 * time.Minute)),
		UpdatedAt:      isoTime(now.Add(-15 * time.Minute)),
	}); err != nil {
		t.Fatal(err)
	}

	var probedPIDs []int
	var mu sync.Mutex
	drv := &fakeRecoverDriver{
		panes:    []sysHoldPaneInfo{{PaneID: "p-child", FgName: "agy"}},
		captures: map[string]string{"p-child": emptyPromptScreen},
	}
	deps := watchdogDeps{
		paths: paths,
		now:   func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		sleep: func(_ context.Context, d time.Duration) error { mu.Lock(); now = now.Add(d); mu.Unlock(); return nil },
		probeMem: func() HostMemorySnapshot {
			return HostMemorySnapshot{Supported: true, VMPressureLevel: vmPressureCritical, SwapUsedMB: 7000}
		},
		probeFootprint: func(pid int) (int64, string) {
			probedPIDs = append(probedPIDs, pid)
			if pid == 2001 {
				return 2400, "phys_footprint"
			}
			return 25, "phys_footprint"
		},
		driver:         drv,
		isProcessAlive: func(int) bool { return true }, // stubborn child never exits
	}

	rep := runWatchdogTick(context.Background(), watchdogOptions{Once: true, Dwell: 30 * time.Second, SwapMB: 6144, IdleMin: 5 * time.Minute}, deps)
	if len(probedPIDs) != 1 || probedPIDs[0] != 2001 {
		t.Fatalf("expected watchdog to measure ChildPID 2001 instead of supervisor PID 1001, got %v", probedPIDs)
	}
	if len(rep.Actions) < 1 || rep.Actions[0].Executed || !strings.Contains(rep.Actions[0].Detail, "park_failed") {
		t.Fatalf("expected park_failed when child refused to exit, got %+v", rep.Actions)
	}
	after, _ := ReadPaneCheckpoint(paths, "p-child")
	if after.CleanExit || after.ParkedByRecover {
		t.Fatalf("must not mark CleanExit/ParkedByRecover when watchdog park timed out: %+v", after)
	}
}

func TestWatchdogFailedSimShutdownNotRemediated(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	deps := watchdogDeps{
		paths: paths,
		now:   func() time.Time { return now },
		sleep: sleepWithContext,
		probeMem: func() HostMemorySnapshot {
			return HostMemorySnapshot{Supported: true, VMPressureLevel: vmPressureCritical, SwapUsedMB: 7000}
		},
		listSimulators: func(context.Context) ([]bootedSimulatorDevice, error) {
			return []bootedSimulatorDevice{{UDID: "SIM-1", Name: "iPhone", State: "Booted"}}, nil
		},
		shutdownSimulators: func(context.Context) error {
			return errors.New("simctl exited 1")
		},
		isProcessAlive: func(int) bool { return false },
	}
	rep := runWatchdogTick(context.Background(), watchdogOptions{Once: true, Dwell: 30 * time.Second, SwapMB: 6144, ShutdownSimulators: true}, deps)
	if len(rep.Actions) != 1 || rep.Actions[0].Kind != "shutdown_simulators" || rep.Actions[0].Executed {
		t.Fatalf("expected Executed=false for failed shutdown_simulators, got %+v", rep.Actions)
	}
	if rep.Status != "high_pressure_no_victims" {
		t.Fatalf("status = %q, want high_pressure_no_victims", rep.Status)
	}
}

func TestWatchdogBackwardClockSkewResetsDwellAndAllowsNotify(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	if err := writeWatchdogState(paths, WatchdogState{
		HighPressureSince: isoTime(now.Add(time.Hour)),
		LastNotifyAt:      isoTime(now.Add(time.Hour)),
	}); err != nil {
		t.Fatal(err)
	}
	drv := &fakeRecoverDriver{}
	deps := watchdogDeps{
		paths: paths,
		now:   func() time.Time { return now },
		sleep: sleepWithContext,
		probeMem: func() HostMemorySnapshot {
			return HostMemorySnapshot{Supported: true, VMPressureLevel: vmPressureWarn, SwapUsedMB: 7000}
		},
		driver:         drv,
		isProcessAlive: func(int) bool { return false },
	}
	opts := watchdogOptions{Once: true, Dwell: 30 * time.Second, SwapMB: 6144}
	rep1 := runWatchdogTick(context.Background(), opts, deps)
	if rep1.Status != "pressure_dwell_pending" || rep1.State.HighPressureSince != isoTime(now) {
		t.Fatalf("expected backward clock skew to reset HighPressureSince to %s, got status=%q state=%+v", isoTime(now), rep1.Status, rep1.State)
	}
	now = now.Add(35 * time.Second)
	rep2 := runWatchdogTick(context.Background(), opts, deps)
	if len(drv.notifies) != 1 || len(rep2.Actions) != 1 || !rep2.Actions[0].Executed || rep2.Actions[0].Kind != "notify_pressure" {
		t.Fatalf("expected dwell remediation and urgent alert allowed despite future LastNotifyAt, notifies=%d actions=%+v", len(drv.notifies), rep2.Actions)
	}
}

func TestWatchdogNotifyFailureDoesNotAdvanceRateLimit(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	failNext := true
	drv := &fakeRecoverDriver{
		onNotify: func() error {
			if failNext {
				return errors.New("osascript timed out")
			}
			return nil
		},
	}
	deps := watchdogDeps{
		paths: paths,
		now:   func() time.Time { return now },
		sleep: sleepWithContext,
		probeMem: func() HostMemorySnapshot {
			return HostMemorySnapshot{Supported: true, VMPressureLevel: vmPressureCritical, SwapUsedMB: 7000}
		},
		driver:         drv,
		isProcessAlive: func(int) bool { return false },
	}
	opts := watchdogOptions{Once: true, Dwell: 0, SwapMB: 6144}
	rep1 := runWatchdogTick(context.Background(), opts, deps)
	if rep1.State.LastNotifyAt != "" || len(rep1.Actions) != 1 || rep1.Actions[0].Executed || rep1.Status != "high_pressure_no_victims" {
		t.Fatalf("failed notify must leave LastNotifyAt empty and Executed=false, got rep=%+v", rep1)
	}
	failNext = false
	rep2 := runWatchdogTick(context.Background(), opts, deps)
	if rep2.State.LastNotifyAt != isoTime(now) || len(rep2.Actions) != 1 || !rep2.Actions[0].Executed || rep2.Actions[0].Kind != "notify_pressure" {
		t.Fatalf("retry notify should succeed immediately at same now, got rep=%+v", rep2)
	}
}

func TestWatchdogSkipsNonSysHoldAndFallsBackFromDeadChildPID(t *testing.T) {
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	if err := WritePaneCheckpoint(paths, PaneCheckpoint{
		PaneID:     "pid-999",
		InSysHold:  false,
		TurnState:  "idle",
		PID:        3001,
		LastTurnAt: isoTime(now.Add(-20 * time.Minute)),
		UpdatedAt:  isoTime(now.Add(-20 * time.Minute)),
	}); err != nil {
		t.Fatal(err)
	}
	if err := WritePaneCheckpoint(paths, PaneCheckpoint{
		PaneID:     "p-syshold",
		InSysHold:  true,
		Project:    "p-syshold",
		TurnState:  "idle",
		PID:        4001,
		ChildPID:   4002, // dead
		LastTurnAt: isoTime(now.Add(-15 * time.Minute)),
		UpdatedAt:  isoTime(now.Add(-15 * time.Minute)),
	}); err != nil {
		t.Fatal(err)
	}
	var probed []int
	drv := &fakeRecoverDriver{panes: []sysHoldPaneInfo{{PaneID: "p-syshold", FgName: "agy"}}}
	deps := watchdogDeps{
		paths: paths,
		now:   func() time.Time { return now },
		sleep: sleepWithContext,
		probeMem: func() HostMemorySnapshot {
			return HostMemorySnapshot{Supported: true, VMPressureLevel: vmPressureCritical, SwapUsedMB: 7000}
		},
		probeFootprint: func(pid int) (int64, string) {
			probed = append(probed, pid)
			return 512, "rss_fallback"
		},
		driver: drv,
		isProcessAlive: func(pid int) bool {
			return pid == 3001 || pid == 4001
		},
	}
	rep := runWatchdogTick(context.Background(), watchdogOptions{Once: true, DryRun: true, SwapMB: 6144, IdleMin: 5 * time.Minute}, deps)
	if len(probed) != 1 || probed[0] != 4001 {
		t.Fatalf("probed PIDs = %v, want [4001] (skipping non-SysHold 3001 and dead ChildPID 4002)", probed)
	}
	if len(rep.Actions) != 1 || rep.Actions[0].Target != "p-syshold" {
		t.Fatalf("dry-run planned actions = %+v, want single p-syshold", rep.Actions)
	}
}

func TestProbeProcessFootprintFallbackGetsFreshContext(t *testing.T) {
	var topErr, psErr error
	mb, src := probeProcessFootprintWithRunners(
		context.Background(),
		4242,
		func(ctx context.Context, _ int) ([]byte, error) {
			<-ctx.Done()
			topErr = ctx.Err()
			return nil, topErr
		},
		func(ctx context.Context, _ int) ([]byte, error) {
			psErr = ctx.Err()
			if psErr != nil {
				return nil, psErr
			}
			return []byte("262144\n"), nil
		},
	)
	if !errors.Is(topErr, context.DeadlineExceeded) {
		t.Fatalf("expected topErr DeadlineExceeded, got %v", topErr)
	}
	if psErr != nil || mb != 256 || src != "rss_fallback" {
		t.Fatalf("ps fallback failed with stale context: psErr=%v mb=%d src=%q", psErr, mb, src)
	}
}

func TestWatchdogLeavesSimulatorsAloneByDefault(t *testing.T) {
	opts, err := parseWatchdogOptions([]string{"--once"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.ShutdownSimulators {
		t.Fatal("simulator shutdown must be opt-in")
	}
	listed, stopped := 0, 0
	now := time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC)
	deps := watchdogDeps{
		paths: testPaths(t),
		now:   func() time.Time { return now },
		sleep: sleepWithContext,
		probeMem: func() HostMemorySnapshot {
			return HostMemorySnapshot{Supported: true, VMPressureLevel: vmPressureCritical}
		},
		listSimulators: func(context.Context) ([]bootedSimulatorDevice, error) {
			listed++
			return []bootedSimulatorDevice{{UDID: "SIM-1", Name: "iPhone 16", State: "Booted"}}, nil
		},
		shutdownSimulators: func(context.Context) error { stopped++; return nil },
		isProcessAlive:     func(int) bool { return true },
	}
	runWatchdogTick(context.Background(), opts, deps)
	if listed != 0 || stopped != 0 {
		t.Fatalf("default watchdog touched simulators: listed=%d stopped=%d", listed, stopped)
	}

	opts, err = parseWatchdogOptions([]string{"--once", "--shutdown-simulators"})
	if err != nil || !opts.ShutdownSimulators {
		t.Fatalf("--shutdown-simulators not accepted: opts=%+v err=%v", opts, err)
	}
	runWatchdogTick(context.Background(), opts, deps)
	if stopped != 1 {
		t.Fatalf("opted-in watchdog did not shut down simulators: stopped=%d", stopped)
	}
}

func TestWatchdogPlistCarriesSimulatorChoice(t *testing.T) {
	opts, err := parseWatchdogOptions(nil)
	if err != nil {
		t.Fatal(err)
	}
	const flag = "<string>--shutdown-simulators</string>"
	if xml := buildWatchdogLaunchAgentPlist("/tmp/home", "/tmp/agy-swap", opts); strings.Contains(xml, flag) {
		t.Fatalf("default plist shuts down simulators:\n%s", xml)
	}
	opts.ShutdownSimulators = true
	if xml := buildWatchdogLaunchAgentPlist("/tmp/home", "/tmp/agy-swap", opts); !strings.Contains(xml, flag) {
		t.Fatalf("plist lost --shutdown-simulators:\n%s", xml)
	}
}
