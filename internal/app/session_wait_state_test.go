package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHealthyTurnClearsPublishedWaitStatus(t *testing.T) {
	var published []string
	notifier := newLiveBlockedNotifier(func(status, _ string) { published = append(published, status) })
	trig := &childTrigger{}
	trig.setOnBlockedCleared(notifier.clear)
	blocked := func(context.Context, agyErrorInfo, string, string) reactiveSwapDecision {
		return reactiveSwapDecision{Status: "no_candidate", Reason: "none"}
	}
	admitReactiveRecoveryWithNotifier(context.Background(), newReactiveGuardCache(), notifier, blocked, trig, agyErrorInfo{Class: agyErrClassQuota}, "", "gemini", time.Now())
	if len(published) != 1 || published[0] != "no_candidate" {
		t.Fatalf("published = %q, want the wait status first", published)
	}

	st := childLogWatchState{turnActive: true, sawStreamGen: true}
	st.recordHealthyTurn(trig)
	if len(published) != 2 || published[1] != "" {
		t.Fatalf("published = %q, want a cleared status after a completed turn", published)
	}
}

func TestWaitStatusNotLeftBehindWhenClearedDuringNotify(t *testing.T) {
	trig := &childTrigger{}
	var last string
	notifier := newLiveBlockedNotifier(func(status, _ string) {
		last = status
		if status != "" {
			// A turn finishes between recording the block and publishing it.
			trig.clearBlocked()
		}
	})
	blocked := func(context.Context, agyErrorInfo, string, string) reactiveSwapDecision {
		return reactiveSwapDecision{Status: "no_candidate"}
	}
	admitReactiveRecoveryWithNotifier(context.Background(), newReactiveGuardCache(), notifier, blocked, trig, agyErrorInfo{Class: agyErrClassQuota}, "", "gemini", time.Now())
	if last != "" {
		t.Fatalf("last published status = %q, want cleared", last)
	}
}

func TestClassifySessionStatesIgnoresOutdatedBlock(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	origNow := autoSwapNow
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() { autoSwapNow = origNow })
	rec := SessionStateRecord{State: "blocked", WaitReason: "dwell_wait", TurnState: "idle"}

	rec.UpdatedAt = isoTime(now.Add(-blockedStateFreshness - time.Second))
	if _, state, reason := classifySessionStates(rec); state != "ok" || reason != "" {
		t.Fatalf("outdated block = (%q, %q), want (ok, \"\")", state, reason)
	}
	for _, updated := range []string{isoTime(now.Add(-time.Minute)), "", "not-a-time"} {
		rec.UpdatedAt = updated
		if _, state, reason := classifySessionStates(rec); state != "blocked" || reason != "dwell_wait" {
			t.Fatalf("UpdatedAt %q = (%q, %q), want (blocked, dwell_wait)", updated, state, reason)
		}
	}
}

func TestRepeatedBlockedAssessmentsAreJournaledOnce(t *testing.T) {
	t.Setenv("AGY_SWAP_TRACE", "")
	a, _, _ := newPhaseTestApp(t)
	s := &runNowSession{settings: defaultSettings(), blockedJournal: &blockedJournalGate{}}
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	assess := func(at time.Time, family string) {
		t.Helper()
		dec := a.assessDrainForRecovery(context.Background(), s, recoveryHistory{}, "a@example.invalid", agyErrorInfo{Class: agyErrClassQuota}, "", family, at)
		if dec.Feasible {
			t.Fatal("expected no feasible backup account")
		}
	}
	count := func() int {
		t.Helper()
		events, err := readSupervisorJournal(a.paths, journalFilter{Stage: "guard", Limit: 200})
		if err != nil {
			t.Fatalf("read journal: %v", err)
		}
		n := 0
		for _, ev := range events {
			if ev.Event == "blocked" {
				n++
			}
		}
		return n
	}
	for i := range 20 {
		assess(base.Add(time.Duration(i)*14*time.Second), "gemini")
	}
	if got := count(); got != 1 {
		t.Fatalf("20 identical results wrote %d events, want 1", got)
	}
	assess(base.Add(4*time.Minute+50*time.Second), "claude")
	if got := count(); got != 2 {
		t.Fatalf("a different family wrote %d events in total, want 2", got)
	}
	assess(base.Add(5*time.Minute), "gemini")
	if got := count(); got != 3 {
		t.Fatalf("result repeated after five minutes: %d events in total, want 3", got)
	}
}

func TestBlockedTriggerExpiry(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		wait  time.Duration
		after time.Duration
		want  bool
	}{
		{"no known end, recent", 0, blockedTriggerTTL - time.Second, false},
		{"no known end, old", 0, blockedTriggerTTL, true},
		{"waiting past the usual limit", 15 * time.Minute, 14 * time.Minute, false},
		{"just after the wait", 15 * time.Minute, 15*time.Minute + 20*time.Second, false},
		{"well after the wait", 15 * time.Minute, 16 * time.Minute, true},
		{"wait longer than the maximum", 5 * time.Hour, blockedWaitMaxAge, true},
	}
	for _, tc := range cases {
		b := blockedTrigger{firstAt: t0, at: t0}
		if tc.wait > 0 {
			b.waitUntil = t0.Add(tc.wait)
		}
		if got := b.expired(t0.Add(tc.after)); got != tc.want {
			t.Errorf("%s: expired = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestDwellWaitIsRecordedUntilReplaced(t *testing.T) {
	trig := &childTrigger{}
	now := time.Now()
	dec := reactiveSwapDecision{Status: "dwell_wait", Reason: "minimum dwell time active", WaitSeconds: 600}
	assess := func(context.Context, agyErrorInfo, string, string) reactiveSwapDecision { return dec }
	admit := func(at time.Time) {
		admitReactiveRecoveryWithNotifier(context.Background(), newReactiveGuardCache(), newLiveBlockedNotifier(nil), assess, trig, agyErrorInfo{Class: agyErrClassQuota}, "", "gemini", at)
	}
	admit(now)
	if b, _ := trig.blockedSnapshot(); !b.waitUntil.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("waitUntil = %v, want %v", b.waitUntil, now.Add(10*time.Minute))
	}
	// Once the wait is over and nothing can take over, the block ages out.
	dec = reactiveSwapDecision{Status: "no_candidate", WaitSeconds: 600}
	admit(now.Add(10 * time.Minute))
	b, ok := trig.blockedSnapshot()
	if !ok || !b.waitUntil.IsZero() || !b.expired(now.Add(10*time.Minute)) {
		t.Fatalf("block after the wait = %+v (ok %v), want an expired block without an end time", b, ok)
	}
}

func TestDwellGateReportsWaitSeconds(t *testing.T) {
	cfg := defaultSettings().AutoSwap
	cfg.MinDwellSeconds = 900
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	state := AutoSwapState{LastSwapAt: isoTime(now.Add(-5 * time.Minute))}
	out, stopped, _ := autoSwapGateCheckWithOptions(cfg, NewAccounts(), state, "a@example.invalid", "gemini", true, false, now)
	if !stopped || out.Status != "dwell_wait" || out.WaitSeconds != 600 {
		t.Fatalf("gate = %+v (stopped %v), want dwell_wait for 600 seconds", out, stopped)
	}
}

func TestDelayedSwitchHappensWhenWaitEnds(t *testing.T) {
	origPoll, origSettle, origGrace, origCap := autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap
	origReeval, origTTL := reactiveGuardReevalInterval, blockedTriggerTTL
	t.Cleanup(func() {
		autoSwapPollInterval, autoSwapSettleDelay, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origSettle, origGrace, origCap
		reactiveGuardReevalInterval, blockedTriggerTTL = origReeval, origTTL
	})
	autoSwapPollInterval = 20 * time.Millisecond
	autoSwapSettleDelay = 20 * time.Millisecond
	autoSwapFlushGrace = 40 * time.Millisecond
	autoSwapDrainHardCap = 2 * time.Second
	reactiveGuardReevalInterval = 50 * time.Millisecond
	blockedTriggerTTL = 200 * time.Millisecond

	const wait = 1200 * time.Millisecond
	run := func(t *testing.T, newTurn string) (runChildOutcome, time.Duration) {
		t.Helper()
		t.Setenv("AGY_SWAP_RUN_WATCH_HELPER", "single-429-stay-open")
		a, _, _ := newPhaseTestApp(t)
		a.stdinTTY, a.stdoutTTY = true, true
		logPath := filepath.Join(t.TempDir(), "cli-swap-dwell.log")
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		var blockedAt, admittedAt time.Time
		outcome := a.runManagedChildWith(ctx, managedLaunch{
			ExecPath:       os.Args[0],
			Args:           []string{"-test.run=^TestRunWatchHelperProcess$", "--", "--log-file", logPath},
			WatchQuota:     true,
			LaunchTime:     time.Now(),
			SessionEmail:   "user@example.invalid",
			SessionLogPath: logPath,
			AssessRecover: func(context.Context, agyErrorInfo, string, string) reactiveSwapDecision {
				now := time.Now()
				if blockedAt.IsZero() {
					blockedAt = now
					if newTurn != "" {
						time.AfterFunc(300*time.Millisecond, func() {
							f, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o600)
							if err != nil {
								return
							}
							defer func() { _ = f.Close() }()
							_, _ = f.WriteString(newTurn)
						})
					}
				}
				if now.Sub(blockedAt) < wait {
					return reactiveSwapDecision{Status: "dwell_wait", Reason: "minimum dwell time active", WaitSeconds: 1}
				}
				admittedAt = now
				return reactiveSwapDecision{Feasible: true}
			},
		})
		if admittedAt.IsZero() {
			return outcome, 0
		}
		return outcome, admittedAt.Sub(blockedAt)
	}

	t.Run("switches after the wait", func(t *testing.T) {
		outcome, after := run(t, "")
		if outcome.Class != agyErrClassQuota || after < wait {
			t.Fatalf("outcome class = %q, switched after %v; want a quota switch after %v", outcome.Class, after, wait)
		}
	})
	t.Run("keeps the account while a new turn runs", func(t *testing.T) {
		outcome, _ := run(t, "I1203 13:10:59.000000 19016 conversation.go:10] Sending user message to conversation 11111111-2222-3333-4444-555555555555\n")
		if outcome.Class != agyErrClassNone {
			t.Fatalf("outcome = %+v, want the new turn left alone", outcome)
		}
	})
}
