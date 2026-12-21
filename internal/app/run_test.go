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

func TestRunWatchHelperProcess(t *testing.T) {
	mode := os.Getenv("AGY_SWAP_RUN_WATCH_HELPER")
	if mode == "" {
		return
	}
	logPath, _ := hasLogFileFlag(os.Args[1:])
	if logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			_, _ = f.WriteString(
				"E1203 13:10:58.023334 19016 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 4h44m15s.: RESOURCE_EXHAUSTED (code 429)\n",
			)
			_ = f.Close()
		}
	}
	// Stay open simulating an interactive agy session waiting at the prompt.
	time.Sleep(8 * time.Second)
	os.Exit(0)
}

func TestReadLogChunkFromHandlesTruncation(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "session.log")
	initial := "line-1-initial-content\nline-2-more-content\n"
	if err := os.WriteFile(logPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	chunk, off := readLogChunkFrom(logPath, 0, 1024)
	if string(chunk) != initial || off != int64(len(initial)) {
		t.Fatalf("initial read = (%q, %d), want (%q, %d)", string(chunk), off, initial, len(initial))
	}

	// Truncate to empty file: offset must reset to 0.
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	chunk, off = readLogChunkFrom(logPath, off, 1024)
	if len(chunk) != 0 || off != 0 {
		t.Fatalf("after empty truncation = (%q, %d), want (\"\", 0)", string(chunk), off)
	}

	// Truncate from large offset to smaller new content: must read from 0.
	restarted := "fresh-line\n"
	if err := os.WriteFile(logPath, []byte(restarted), 0o600); err != nil {
		t.Fatal(err)
	}
	chunk, off = readLogChunkFrom(logPath, 9999, 1024)
	if string(chunk) != restarted || off != int64(len(restarted)) {
		t.Fatalf("after smaller truncation = (%q, %d), want (%q, %d)", string(chunk), off, restarted, len(restarted))
	}
}

func TestWatchChildLogFileReevaluatesBlockedTriggerPeriodicallyAndOnDiskChange(t *testing.T) {
	origPoll, origSettle, origGrace, origCap := autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap
	origReeval := reactiveGuardReevalInterval
	t.Cleanup(func() {
		autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origSettle, origGrace, origCap
		reactiveGuardReevalInterval = origReeval
	})
	autoSwapPollInterval = 20 * time.Millisecond
	autoSwapSettleDelay = 20 * time.Millisecond
	autoSwapFlushGrace = 40 * time.Millisecond
	autoSwapDrainHardCap = 2 * time.Second

	t.Run("periodic re-evaluation drains without a second 429 line", func(t *testing.T) {
		reactiveGuardReevalInterval = 60 * time.Millisecond
		t.Setenv("AGY_SWAP_RUN_WATCH_HELPER", "single-429-stay-open")

		a, _, errBuf := newPhaseTestApp(t)
		a.stdinTTY, a.stdoutTTY = true, true
		logPath := filepath.Join(t.TempDir(), "cli-swap-reeval-periodic.log")

		var calls atomic.Int32
		outcome := a.runManagedChildWith(context.Background(), managedLaunch{
			ExecPath:       os.Args[0],
			Args:           []string{"-test.run=^TestRunWatchHelperProcess$", "--", "--log-file", logPath},
			WatchQuota:     true,
			LaunchTime:     time.Now(),
			SessionEmail:   "user@example.invalid",
			SessionLogPath: logPath,
			AssessRecover: func(_ context.Context, _ agyErrorInfo, _, _ string) reactiveSwapDecision {
				if calls.Add(1) == 1 {
					return reactiveSwapDecision{
						Feasible: false,
						Status:   "no_candidate",
						Reason:   "no eligible backup account available",
					}
				}
				return reactiveSwapDecision{Feasible: true}
			},
		})
		if calls.Load() < 2 {
			t.Fatalf("expected periodic re-evaluation to invoke AssessRecover >= 2 times, got %d", calls.Load())
		}
		if outcome.Class != agyErrClassQuota || outcome.Family != "gemini" {
			t.Fatalf("expected child drained with quota/gemini after periodic re-eval, got %+v", outcome)
		}
		if outcome.ResetIn != 4*time.Hour+44*time.Minute+15*time.Second {
			t.Fatalf("expected preserved ResetIn=4h44m15s, got %v", outcome.ResetIn)
		}
		if strings.Contains(errBuf.String(), "auto-swap paused") {
			t.Fatalf("blocked notice must not be written into the live child terminal, got %q", errBuf.String())
		}
	})

	t.Run("disk change on accounts.json triggers immediate re-evaluation", func(t *testing.T) {
		reactiveGuardReevalInterval = 10 * time.Minute
		t.Setenv("AGY_SWAP_RUN_WATCH_HELPER", "single-429-stay-open")

		a, _, errBuf := newPhaseTestApp(t)
		a.stdinTTY, a.stdoutTTY = true, true
		if err := os.MkdirAll(filepath.Dir(a.paths.Accounts), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.paths.Accounts, []byte(`{"version":1}`), 0o600); err != nil {
			t.Fatal(err)
		}

		logPath := filepath.Join(t.TempDir(), "cli-swap-reeval-disk.log")
		var calls atomic.Int32
		var feasible atomic.Bool
		blockedCh := make(chan struct{}, 1)

		go func() {
			<-blockedCh
			feasible.Store(true)
			_ = os.WriteFile(a.paths.Accounts, []byte(`{"version":1,"updated":true}`), 0o600)
			future := time.Now().Add(2 * time.Second)
			_ = os.Chtimes(a.paths.Accounts, future, future)
		}()

		start := time.Now()
		outcome := a.runManagedChildWith(context.Background(), managedLaunch{
			ExecPath:       os.Args[0],
			Args:           []string{"-test.run=^TestRunWatchHelperProcess$", "--", "--log-file", logPath},
			WatchQuota:     true,
			LaunchTime:     time.Now(),
			SessionEmail:   "user@example.invalid",
			SessionLogPath: logPath,
			AssessRecover: func(_ context.Context, _ agyErrorInfo, _, _ string) reactiveSwapDecision {
				calls.Add(1)
				if !feasible.Load() {
					select {
					case blockedCh <- struct{}{}:
					default:
					}
					return reactiveSwapDecision{
						Feasible: false,
						Status:   "model_mismatch",
						Reason:   "no backup account can run Gemini 4 Neon (XHigh)",
					}
				}
				return reactiveSwapDecision{Feasible: true}
			},
		})
		if time.Since(start) >= 5*time.Second {
			t.Fatalf("disk-triggered re-evaluation took %v; expected immediate drain", time.Since(start))
		}
		if calls.Load() < 2 {
			t.Fatalf("expected disk-change re-evaluation to invoke AssessRecover >= 2 times, got %d", calls.Load())
		}
		if outcome.Class != agyErrClassQuota || outcome.Family != "gemini" {
			t.Fatalf("expected child drained with quota/gemini after disk change, got %+v", outcome)
		}
		if strings.Contains(errBuf.String(), "auto-swap paused") {
			t.Fatalf("blocked notice must not be written into the live child terminal, got %q", errBuf.String())
		}
	})
}

func TestNewReactiveStateWatchIncludesSettingsAndPoolWake(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	if err := os.MkdirAll(filepath.Dir(a.paths.Settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.paths.Settings, []byte(`{"schema":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	watch := a.newReactiveStateWatch()
	if watch == nil {
		t.Fatal("expected non-nil reactive state watch")
	}
	if watch.Changed() {
		t.Fatal("expected no change right after baseline prime")
	}

	// Mutating config.json must trigger watch.Changed().
	if err := os.WriteFile(a.paths.Settings, []byte(`{"schema":1,"updated":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !watch.Changed() {
		t.Fatal("expected config.json change to trigger newReactiveStateWatch")
	}

	// Emitting .pool-wake must trigger watch.Changed().
	touchPoolWake(a.paths, "account_added")
	if !watch.Changed() {
		t.Fatal("expected .pool-wake touch to trigger newReactiveStateWatch")
	}
}

func TestResumeCompletionBeforeFirstLogPoll(t *testing.T) {
	original := autoSwapPollInterval
	autoSwapPollInterval = time.Hour
	t.Cleanup(func() { autoSwapPollInterval = original })
	a, _, errOut := newPhaseTestApp(t)
	path := filepath.Join(t.TempDir(), "child.log")
	line := "I1202 10:00:01.000000 1 server.go:1351] Stream completed for 66666666-6666-6666-6666-666666666666\n"
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	close(stop)
	for _, tc := range []struct {
		offset int64
		want   bool
	}{{0, true}, {int64(len(line)), false}} {
		trig := &childTrigger{resumeFallbackActive: true}
		a.watchChildLogFileWithOpts(context.Background(), stop, nil, nil, path, tc.offset, time.Now(), "", &sessionModel{}, trig, errOut, nil, managedRunOpts{})
		if got := trig.snapshot().FirstTurnCompleted; got != tc.want {
			t.Errorf("offset %d: completed = %v, want %v", tc.offset, got, tc.want)
		}
	}
}
