//go:build !windows

package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func ptyLaunch(t *testing.T, logPath string, monitor func(ctx context.Context, stop <-chan struct{}, sess *monitorSession)) managedLaunch {
	t.Helper()
	t.Setenv("AGY_SWAP_TEST_HELPER", "pty-echo")
	return managedLaunch{
		ExecPath:       os.Args[0],
		Args:           []string{"-test.run=^TestPTYBridgeHelperProcess$"},
		WatchQuota:     true,
		LaunchTime:     time.Now(),
		SessionEmail:   "user@example.invalid",
		SessionLogPath: logPath,
		PTY:            true,
		Monitor:        monitor,
	}
}

func TestRunManagedChildPTYMonitorInjectsAndRequestsSwap(t *testing.T) {
	origPoll, origGrace, origCap := autoSwapPollInterval, autoSwapFlushGrace, autoSwapDrainHardCap
	t.Cleanup(func() { autoSwapPollInterval, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origGrace, origCap })
	autoSwapPollInterval = 20 * time.Millisecond
	autoSwapFlushGrace = 50 * time.Millisecond
	autoSwapDrainHardCap = 2 * time.Second

	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = true, true
	master, slave := openPTY(t)
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	out := &ptyTestOut{}
	a.In, a.Out = slave, out
	logPath := filepath.Join(t.TempDir(), "session.log")
	if err := os.WriteFile(logPath, []byte(realLabelLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var swapped, again atomic.Bool
	var seenLabel atomic.Value
	monitor := func(ctx context.Context, stop <-chan struct{}, sess *monitorSession) {
		if sess.bridge == nil {
			t.Error("monitor started without a pty bridge")
			return
		}
		waitFor(t, "child prompt", 5*time.Second, func() bool { return strings.Contains(out.String(), "⬢ ready") })
		waitFor(t, "session model from the log", 5*time.Second, func() bool {
			label, _ := sess.model.get()
			return label != ""
		})
		label, family := sess.model.get()
		seenLabel.Store(label)
		timing := injectTiming{Idle: 50 * time.Millisecond, Deadline: 5 * time.Second, Echo: 2 * time.Second, Poll: 10 * time.Millisecond}
		if err := sess.bridge.inject(ctx, "/compact", timing); err != nil {
			t.Errorf("inject: %v", err)
			return
		}
		waitFor(t, "child to receive the command", 5*time.Second, func() bool { return strings.Contains(out.String(), "GOT:/compact") })
		info := agyErrorInfo{Class: agyErrClassProactive, Action: agyErrorActions[agyErrClassProactive]}
		swapped.Store(sess.requestSwap(info, label, family))
		again.Store(sess.requestSwap(info, label, family))
		<-stop
	}

	start := time.Now()
	outcome := a.runManagedChildWith(context.Background(), ptyLaunch(t, logPath, monitor))
	if !swapped.Load() || again.Load() {
		t.Fatalf("requestSwap first=%v second=%v, want true then false", swapped.Load(), again.Load())
	}
	if outcome.Class != agyErrClassProactive || outcome.Trigger != "proactive" {
		t.Fatalf("outcome = %+v, want proactive trigger", outcome)
	}
	if outcome.Label != "Orchestrator (Neon)" || seenLabel.Load() != "Orchestrator (Neon)" {
		t.Fatalf("outcome label %q, monitor label %v", outcome.Label, seenLabel.Load())
	}
	if time.Since(start) > 8*time.Second {
		t.Fatalf("proactive drain took %v", time.Since(start))
	}
}

func TestRunManagedChildPTYStopsMonitorWhenChildExits(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = true, true
	master, slave := openPTY(t)
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	out := &ptyTestOut{}
	a.In, a.Out = slave, out
	logPath := filepath.Join(t.TempDir(), "session.log")

	var stopped atomic.Bool
	monitor := func(_ context.Context, stop <-chan struct{}, _ *monitorSession) {
		<-stop
		stopped.Store(true)
	}
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(out.String(), "⬢ ready") && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		_, _ = master.Write([]byte("bye\r"))
	}()
	done := make(chan runChildOutcome, 1)
	go func() { done <- a.runManagedChildWith(context.Background(), ptyLaunch(t, logPath, monitor)) }()
	select {
	case outcome := <-done:
		if outcome.Class != agyErrClassNone || outcome.WaitErr != nil {
			t.Fatalf("outcome = %+v, want a clean exit", outcome)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("supervisor did not return after the child exited; output %q", out.String())
	}
	if !stopped.Load() {
		t.Fatal("monitor was not stopped before returning")
	}
}

func TestRunManagedChildPTYFallsBackWithoutTerminalStdin(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = true, true
	a.In = strings.NewReader("bye\n")
	out := &ptyTestOut{}
	a.Out = out
	logPath := filepath.Join(t.TempDir(), "session.log")

	var called atomic.Bool
	monitor := func(context.Context, <-chan struct{}, *monitorSession) { called.Store(true) }
	outcome := a.runManagedChildWith(context.Background(), ptyLaunch(t, logPath, monitor))
	if outcome.WaitErr != nil || outcome.Class != agyErrClassNone {
		t.Fatalf("outcome = %+v, want a clean exit on the shared terminal", outcome)
	}
	if called.Load() {
		t.Fatal("monitor ran without a pty bridge")
	}
	if !strings.Contains(out.String(), "⬢ ready") {
		t.Fatalf("child output not relayed: %q", out.String())
	}
}

func TestSessionModelIsNilSafe(t *testing.T) {
	var m *sessionModel
	m.set("x", "y")
	if label, family := m.get(); label != "" || family != "" {
		t.Fatalf("nil model returned %q %q", label, family)
	}
	m = &sessionModel{}
	m.set("Orchestrator (Neon)", "gemini")
	m.set("", "")
	if label, family := m.get(); label != "Orchestrator (Neon)" || family != "gemini" {
		t.Fatalf("empty set cleared the model: %q %q", label, family)
	}
}

func TestRunManagedChildPTYReusesSingleRelayAcrossRelaunches(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = true, true
	master, slave := openPTY(t)
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	out := &ptyTestOut{}
	a.In, a.Out = slave, out

	relay := newSessionStdinRelay(slave)
	if relay == nil {
		t.Fatal("expected non-nil stdinRelay for real PTY slave")
	}
	defer relay.close()

	before := runtime.NumGoroutine()
	for i := range 6 {
		prevLen := len(out.String())
		launch := ptyLaunch(t, filepath.Join(t.TempDir(), "session.log"), nil)
		launch.Relay = relay

		done := make(chan runChildOutcome, 1)
		go func() { done <- a.runManagedChildWith(context.Background(), launch) }()

		waitFor(t, "relaunch child prompt", 5*time.Second, func() bool {
			return strings.Contains(out.String()[prevLen:], "⬢ ready")
		})
		if _, err := master.Write([]byte("bye\r")); err != nil {
			t.Fatalf("launch %d write bye: %v", i, err)
		}
		select {
		case outcome := <-done:
			if outcome.WaitErr != nil {
				t.Fatalf("launch %d wait err: %v", i, outcome.WaitErr)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("launch %d timed out", i)
		}
	}

	time.Sleep(50 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines %d -> %d across 6 PTY relaunches with shared relay", before, after)
	}
}

func TestShouldUseAgyPTYFallsBackOnVersionMismatch(t *testing.T) {
	dir := t.TempDir()
	fakeAgy := filepath.Join(dir, "agy")
	probeMarker := filepath.Join(dir, "probed")
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then touch " + shellQuoteDouble(probeMarker) + "; echo \"1.4.9\"; exit 0; fi\nexit 0\n"
	if err := os.WriteFile(fakeAgy, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = true, true
	settings := defaultSettings()
	s := &runNowSession{
		execPath:       fakeAgy,
		settings:       settings,
		autoSwapActive: true,
		interactiveTTY: true,
		isAgyTarget:    true,
	}
	if a.shouldEnableSessionPTY(context.Background(), s) {
		t.Fatal("stdin that is not a terminal must not enable the PTY bridge")
	}
	if _, err := os.Stat(probeMarker); err == nil {
		t.Fatal("version probe ran before the terminal check")
	}
	master, slave := openPTY(t)
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()
	a.In = slave

	// reactive-only mode must skip PTY pre-compact completely without probing binary.
	reactiveSession := *s
	reactiveSession.settings.AutoSwap.Mode = "reactive-only"
	if a.shouldEnableSessionPTY(context.Background(), &reactiveSession) {
		t.Fatal("reactive-only mode must not enable PTY pre-compact bridge")
	}
	if _, err := os.Stat(probeMarker); err == nil {
		t.Fatal("version probe ran in reactive-only mode")
	}

	if a.shouldEnableSessionPTY(context.Background(), s) {
		t.Fatal("expected agy 1.4.9 to fail compatibility check and fall back to clean-summary")
	}

	goodScript := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"1.5.20\"; exit 0; fi\nexit 0\n"
	if err := os.WriteFile(fakeAgy, []byte(goodScript), 0o700); err != nil {
		t.Fatal(err)
	}
	if !a.shouldEnableSessionPTY(context.Background(), s) {
		t.Fatal("expected agy 1.5.20 to enable PTY bridge")
	}
}
