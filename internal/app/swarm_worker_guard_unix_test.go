//go:build !windows

package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSwarmWorkerGuardHelperProcess(t *testing.T) {
	mode := os.Getenv("AGY_SWAP_SWARM_GUARD_HELPER")
	if mode == "" {
		return
	}
	logPath, _ := hasLogFileFlag(os.Args[1:])
	appendLines := func(lines ...string) {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		_, _ = f.WriteString(strings.Join(lines, "\n") + "\n")
		_ = f.Close()
	}

	switch mode {
	case "swarm-worker-pause":
		appendLines(
			"I1202 00:00:40.133082   98321 quota_pause.go:49] native swarm: monitor ran out of quota; it sits out until the swarm moves past #22",
			"E1202 00:00:40.137929   98321 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Third-party quota reached. Resets in 90h57m30s.: RESOURCE_EXHAUSTED (code 429)",
		)
		time.Sleep(250 * time.Millisecond)
		os.Exit(0)
	case "infeasible-then-feasible":
		appendLines(
			"E1202 00:00:40.137929   98321 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Third-party quota reached. Resets in 90h57m30s.: RESOURCE_EXHAUSTED (code 429)",
		)
		time.Sleep(250 * time.Millisecond)
		appendLines(
			"E1202 00:00:40.537929   98321 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 2h.: RESOURCE_EXHAUSTED (code 429)",
		)
		time.Sleep(5 * time.Second)
		os.Exit(0)
	}
}

func TestWatchChildLogFileIgnoresSwarmWorkerQuotaPause(t *testing.T) {
	origPoll, origSettle, origGrace, origCap := autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap
	t.Cleanup(func() {
		autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origSettle, origGrace, origCap
	})
	autoSwapPollInterval = 20 * time.Millisecond
	autoSwapSettleDelay = 20 * time.Millisecond
	autoSwapFlushGrace = 40 * time.Millisecond
	autoSwapDrainHardCap = 2 * time.Second

	t.Setenv("AGY_SWAP_SWARM_GUARD_HELPER", "swarm-worker-pause")
	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = true, true
	logPath := filepath.Join(t.TempDir(), "cli-swap-swarm-pause.log")
	outcome := a.runManagedChildWith(context.Background(), managedLaunch{
		ExecPath:       os.Args[0],
		Args:           []string{"-test.run=^TestSwarmWorkerGuardHelperProcess$", "--", "--log-file", logPath},
		WatchQuota:     true,
		LaunchTime:     time.Now(),
		SessionEmail:   "user@example.invalid",
		SessionLogPath: logPath,
	})
	if outcome.Trigger != "" {
		t.Fatalf("expected paused swarm worker error not to trigger drain, got %+v", outcome)
	}
	if outcome.WaitErr != nil {
		t.Fatalf("expected child to exit cleanly after swarm worker pause, got waitErr=%v", outcome.WaitErr)
	}
}

func TestWatchChildLogFileKeepsChildAliveWhenRecoveryNotFeasibleThenSwapsWhenFeasible(t *testing.T) {
	origPoll, origSettle, origGrace, origCap := autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap
	t.Cleanup(func() {
		autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origSettle, origGrace, origCap
	})
	autoSwapPollInterval = 20 * time.Millisecond
	autoSwapSettleDelay = 20 * time.Millisecond
	autoSwapFlushGrace = 40 * time.Millisecond
	autoSwapDrainHardCap = 2 * time.Second

	t.Setenv("AGY_SWAP_SWARM_GUARD_HELPER", "infeasible-then-feasible")
	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = true, true
	logPath := filepath.Join(t.TempDir(), "cli-swap-feasible.log")

	var sawClaude atomic.Bool
	outcome := a.runManagedChildWith(context.Background(), managedLaunch{
		ExecPath:       os.Args[0],
		Args:           []string{"-test.run=^TestSwarmWorkerGuardHelperProcess$", "--", "--log-file", logPath},
		WatchQuota:     true,
		LaunchTime:     time.Now(),
		SessionEmail:   "user@example.invalid",
		SessionLogPath: logPath,
		CanRecover: func(_ context.Context, info agyErrorInfo, _, family string) bool {
			if family == "claude" {
				sawClaude.Store(true)
				return false
			}
			return family == "gemini" && info.Class == agyErrClassQuota
		},
	})
	if !sawClaude.Load() {
		t.Fatal("expected CanRecover to be consulted for infeasible claude quota error")
	}
	if outcome.Class != agyErrClassQuota || outcome.Family != "gemini" {
		t.Fatalf("expected child to survive infeasible claude error and drain on gemini error, got %+v", outcome)
	}
}
