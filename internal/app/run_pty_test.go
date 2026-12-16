package app

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLogTurnTrackerMultiStream429NoiseFilteringAndTruncation(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "cli-swap-turns.log")
	appendLog := func(lines string) {
		t.Helper()
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(lines); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		_ = f.Close()
	}

	tracker := newLogTurnTracker(logPath, 0)

	// Two active streams (e.g. coordinator + parallel turn).
	appendLog("I1203 13:10:00.000000 100 server.go:10] Sending user message to conversation conv-1\n")
	appendLog("I1203 13:10:01.000000 101 server.go:10] Sending user message to conversation conv-2\n")
	if got := tracker.state(); got != ptyTurnActive {
		t.Fatalf("state with two open streams = %v, want ptyTurnActive", got)
	}

	// Background runner.go monitor 429 noise must NOT clear active streams.
	appendLog("I1203 13:10:02.000000 102 runner.go:961] Monitor sir_flash_lite FINISHED: reason=\"transport error (ResourceExhausted, HTTP 429): RESOURCE_EXHAUSTED\"\n")
	if got := tracker.state(); got != ptyTurnActive {
		t.Fatalf("runner.go noise should not mark active turn idle, got %v", got)
	}

	// Single non-coordinator worker pause pops only one stream, keeping conv-1 active.
	appendLog("I1203 13:10:03.000000 201 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out until the swarm moves past #4\n")
	appendLog("E1203 13:10:03.002000 201 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 4h44m15s.: RESOURCE_EXHAUSTED\n")
	if got := tracker.state(); got != ptyTurnActive {
		t.Fatalf("single paused worker should leave remaining stream active, got %v", got)
	}

	// Re-add second stream, then emit session-wide 429 (or second paused worker deadlock):
	// ALL open streams must clear so ptyTurnActive does not stay stuck.
	appendLog("I1203 13:10:04.000000 103 server.go:10] Sending user message to conversation conv-3\n")
	if got := tracker.state(); got != ptyTurnActive {
		t.Fatalf("expected ptyTurnActive after conv-3, got %v", got)
	}
	appendLog("E1203 13:10:05.000000 301 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 4h44m10s.: RESOURCE_EXHAUSTED\n")
	if got := tracker.state(); got != ptyTurnIdle {
		t.Fatalf("session-wide 429 across multi-stream session must clear all streams to ptyTurnIdle, got %v", got)
	}

	// Truncating the log file resets offset cleanly and tracks subsequent turns.
	if err := os.WriteFile(logPath, []byte("I1203 13:11:00.000000 400 server.go:10] Sending user message to conversation conv-after-trunc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := tracker.state(); got != ptyTurnActive {
		t.Fatalf("state after log truncation + new send = %v, want ptyTurnActive", got)
	}
}

func TestLogTurnTrackerUnblocksOnScreenIdleAndTranscriptWithoutStreamCompleted(t *testing.T) {
	t.Run("screen transition to new idle glyph clears open stream without Stream completed", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "cli-swap-real.log")
		now := time.Date(2026, 12, 3, 19, 0, 0, 0, time.UTC)
		curNow := func() time.Time { return now }

		screen := &screenTracker{now: curNow}
		_, _ = screen.Write([]byte("⬢ Gemini 4 Neon\n"))

		if err := os.WriteFile(logPath, []byte(
			"I1203 19:00:01.000000 100 server.go:1887] Sending user message to conversation conv-main (items=1, media=0)\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}

		now = now.Add(time.Second)
		tracker := newLogTurnTrackerWithSignals(logPath, 0, screen, "")
		tracker.now = curNow
		if got := tracker.state(); got != ptyTurnActive {
			t.Fatalf("immediately after Sending user message = %v, want ptyTurnActive", got)
		}

		// Agent draws WORKING during generation -> still active.
		now = now.Add(500 * time.Millisecond)
		_, _ = screen.Write([]byte("⬢ WORKING esc to cancel\n"))
		if got := tracker.state(); got != ptyTurnActive {
			t.Fatalf("while screen shows WORKING = %v, want ptyTurnActive", got)
		}

		// Agent finishes turn and redraws idle status bar (NO Stream completed line in log!).
		now = now.Add(2 * time.Second)
		_, _ = screen.Write([]byte("All done!\n⬢ Gemini 4 Neon\n"))
		if got := tracker.state(); got != ptyTurnIdle {
			t.Fatalf("after fresh idle status bar draw = %v, want ptyTurnIdle", got)
		}
	})

	t.Run("DONE checkpoint in transcript clears open stream without Stream completed", func(t *testing.T) {
		home := t.TempDir()
		convID := "conv-cp-turn"
		logPath := filepath.Join(t.TempDir(), "cli-swap-cp.log")
		now := time.Date(2026, 12, 3, 19, 6, 16, 0, time.UTC)
		curNow := func() time.Time { return now }

		if err := os.WriteFile(logPath, []byte(
			"I1203 19:06:16.155607 100 server.go:1887] Sending user message to conversation "+convID+" (items=2, media=0)\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		tracker := newLogTurnTrackerWithSignals(logPath, 0, nil, home)
		tracker.now = curNow
		if got := tracker.state(); got != ptyTurnActive {
			t.Fatalf("before checkpoint = %v, want ptyTurnActive", got)
		}

		now = now.Add(45 * time.Second)
		writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{
			`{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":20,"created_at":"2026-12-03T19:07:01Z","content":"# Compacted"}`,
		})
		if got := tracker.state(); got != ptyTurnIdle {
			t.Fatalf("after DONE checkpoint = %v, want ptyTurnIdle", got)
		}
	})

	t.Run("subagent turn send does not wipe coordinator swarm deadlock tracker", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "cli-swap-swarm-turn.log")
		if err := os.WriteFile(logPath, []byte(
			"I1203 19:00:00.000000 100 server.go:1887] Sending user message to conversation coord-conv\n"+
				"I1203 19:00:01.000000 201 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out until the swarm moves past #4\n"+
				"I1203 19:00:02.000000 202 server.go:1887] Sending user message to conversation worker-conv-1\n"+
				"I1203 19:00:03.000000 203 quota_pause.go:49] native swarm: worker-b ran out of quota; it sits out until the swarm moves past #4\n"+
				"E1203 19:00:03.005000 203 errorreport.go:282] agent executor error: generating and executing: transport error (ResourceExhausted, HTTP 429): Individual quota reached. Resets in 1h30m.\n",
		), 0o600); err != nil {
			t.Fatal(err)
		}
		tracker := newLogTurnTracker(logPath, 0)
		// worker-conv-1 send must NOT have reset worker-a's pause; worker-b's pause deadlocks and clears streams.
		if got := tracker.state(); got != ptyTurnIdle {
			t.Fatalf("deadlocked multi-worker 429 should clear streams to ptyTurnIdle despite worker send, got %v", got)
		}
	})
}

func TestRequestSwapPreDrainGateBlocksUnfeasibleProactiveDrain(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	trig := &childTrigger{}
	model := &sessionModel{}
	model.set("Gemini 4 Neon (XHigh)", "gemini")

	var assessCalls atomic.Int32
	assess := func(_ context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision {
		assessCalls.Add(1)
		return reactiveSwapDecision{Feasible: false, Status: "model_mismatch", Reason: "no backup can run " + label}
	}

	b, _ := newTestBridge(false)
	reqFn := a.buildProactiveRequestSwap(context.Background(), make(chan struct{}), managedLaunch{}, managedRunOpts{}, nil, nil, trig, assess)
	info := agyErrorInfo{Class: agyErrClassProactive, Action: agyErrorActions[agyErrClassProactive], Family: "gemini"}
	if reqFn(info, "Gemini 4 Neon (XHigh)", "gemini") {
		t.Fatal("requestSwap must return false and refuse drain when AssessRecover reports Feasible=false")
	}
	if assessCalls.Load() != 1 {
		t.Fatalf("assessCalls = %d, want 1", assessCalls.Load())
	}
	if got := trig.snapshot(); got.Class != agyErrClassNone {
		t.Fatalf("unfeasible proactive requestSwap must NOT mutate childTrigger, got %+v", got)
	}
	_ = b
}

func TestMaybeTriggerPTYQuotaBanner(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Date(2026, 12, 3, 19, 10, 0, 0, time.UTC)

	t.Run("blocked assessment keeps child alive and allows subsequent banner after backup arrives", func(t *testing.T) {
		b, _ := newTestBridge(false)
		model := &sessionModel{}
		model.set("Gemini 4 Neon", "gemini")
		trig := &childTrigger{}
		guardCache := newReactiveGuardCache()
		stop := make(chan struct{})
		close(stop)

		var feasible atomic.Bool
		assess := func(_ context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision {
			if !feasible.Load() {
				return reactiveSwapDecision{Feasible: false, Reason: "no backup ready"}
			}
			return reactiveSwapDecision{Feasible: true}
		}

		// Model prose must never trigger.
		_, _ = b.screen.Write([]byte("The user saw `⚠ You have exhausted your capacity on this model. Resets in 2h.`\n"))
		if a.maybeTriggerPTYQuotaBanner(context.Background(), stop, nil, nil, b, model, trig, guardCache, nil, assess, managedLaunch{}, managedRunOpts{}, now) {
			t.Fatal("model prose must not trigger PTY quota banner recovery")
		}

		// Real banner while no backup is ready -> blocked, child stays alive.
		_, _ = b.screen.Write([]byte("⚠ You have exhausted your capacity on this model.\nResets in 2h30m.\nError ID: abc12345\n"))
		if a.maybeTriggerPTYQuotaBanner(context.Background(), stop, nil, nil, b, model, trig, guardCache, nil, assess, managedLaunch{}, managedRunOpts{}, now) {
			t.Fatal("unfeasible PTY quota banner must not drain child")
		}
		if got := trig.snapshot(); got.Class != agyErrClassNone {
			t.Fatalf("blocked banner mutated childTrigger: %+v", got)
		}

		// After a new account becomes available and a fresh banner renders, recovery fires.
		feasible.Store(true)
		_, _ = b.screen.Write([]byte("⚠ You have exhausted your capacity on this model.\nResets in 2h25m.\nError ID: def67890\n"))
		if !a.maybeTriggerPTYQuotaBanner(context.Background(), stop, nil, nil, b, model, trig, guardCache, nil, assess, managedLaunch{}, managedRunOpts{}, now.Add(time.Minute)) {
			t.Fatal("feasible PTY quota banner should trigger reactive drain")
		}
		got := trig.snapshot()
		if got.Class != agyErrClassQuota || got.Family != "gemini" {
			t.Fatalf("trigger outcome = %+v, want quota / gemini", got)
		}
	})
}

func TestLogTurnTrackerGenerationGuardPreventsStaleCheckpointClear(t *testing.T) {
	home := t.TempDir()
	conv1 := "conv-gen-1"
	conv2 := "conv-gen-2"
	logPath := filepath.Join(t.TempDir(), "cli-gen.log")
	t0 := time.Date(2026, 12, 3, 19, 0, 0, 0, time.UTC)

	if err := os.WriteFile(logPath, []byte(
		"I1203 19:00:01.000000 100 server.go:1887] Sending user message to conversation "+conv1+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTranscriptFixture(t, home, conv1, "transcript_full.jsonl", []string{
		`{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":1,"created_at":"2026-12-03T19:00:05Z","content":"done"}`,
	})
	writeTranscriptFixture(t, home, conv2, "transcript_full.jsonl", []string{
		`{"type":"USER_MESSAGE","content":"second turn"}`,
	})

	tracker := newLogTurnTrackerWithSignals(logPath, 0, nil, home)
	tracker.now = func() time.Time { return t0 }
	if got := tracker.state(); got != ptyTurnActive {
		t.Fatalf("initial conv1 state = %v, want ptyTurnActive", got)
	}

	// Simulate newer open turn bumping seq concurrently after checkpoint read starts.
	tracker.mu.Lock()
	tracker.seq++
	tracker.openStreams[conv2] = tracker.seq
	tracker.latestConvID = conv2
	tracker.latestOpenAt = t0.Add(10 * time.Second)
	tracker.mu.Unlock()

	tracker.now = func() time.Time { return t0.Add(12 * time.Second) }
	if got := tracker.state(); got != ptyTurnActive {
		t.Fatalf("state with open newer conv2 = %v, want ptyTurnActive", got)
	}

	// Stress concurrent state() polls while new sends arrive under -race.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_ = tracker.state()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			tracker.mu.Lock()
			tracker.seq++
			tracker.openStreams[conv2] = tracker.seq
			tracker.mu.Unlock()
		}
	}()
	wg.Wait()
}
