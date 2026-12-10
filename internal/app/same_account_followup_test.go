package app

import (
	"bytes"
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A proactive trigger asks before /compact. When the answer is to swap
// accounts, the session must compact on its own account first so the backup
// account still receives a checkpoint, and must not ask a second time.
func TestProactiveSwapChoiceCompactsOnSessionAccountBeforeSwapping(t *testing.T) {
	origPace, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	t.Cleanup(func() {
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origPace, origWait, origNow
	})
	now := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return now }
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	autoSwapWaitSleep = func(context.Context, time.Duration) {}

	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	accs := NewAccounts()
	active := seedFamilyQuotaAccount(compactTestEmail, "g1-ultra-tier", "Google AI Ultra", 8, 95, now)
	seedModelCatalog(active, []string{"gemini-4-neon-xhigh", "claude-sonnet-4-6", "gpt-5-2"}, nil, now)
	accs.Set(compactTestEmail, active)
	backup := seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	seedModelCatalog(backup, []string{"gemini-4-neon-xhigh", "claude-sonnet-4-6"}, nil, now)
	accs.Set("b@example.invalid", backup)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(active, "token_data"), compactTestEmail)

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.Mode = "turn-boundary"
	settings.AutoSwap.MinDwellSeconds = 0
	settings.AutoSwap.PreCompactPct = 12
	settings.AutoSwap.PreCompactMinContextTokens = 50000
	settings.AutoSwap.SwitchOutPct = 5
	settings.AutoSwap.SameAccountModelPolicy = "ask"
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	settings, _ = a.loadSettings()

	home, convID := a.paths.Home, "22222222-3333-4444-5555-666666666666"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})
	a.recordConversationOwner(convID, compactTestEmail, now)

	s := &runNowSession{
		settings:       settings,
		handoffMode:    "clean-summary",
		cwd:            t.TempDir(),
		autoSwapActive: true,
		interactiveTTY: true,
		isAgyTarget:    true,
		ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	p := a.newProactiveCompactor(s)
	p.poll = 20 * time.Millisecond
	p.timing = injectTiming{Idle: 20 * time.Millisecond, Deadline: time.Second, Echo: time.Second, Poll: 5 * time.Millisecond}
	p.paceSleep = func(context.Context, time.Duration) {}
	p.quotaPoller = newProactiveQuotaPoller(home, time.Minute, func(context.Context, string, string) (map[string]any, bool) {
		return getMap(active["quota_snapshot"]), true
	}, p.quotaPoller.fallbackPct)
	p.convID = func(*monitorSession) string { return convID }
	s.compactor = p

	b, _ := newTestBridge(false)
	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)

	time.Sleep(2 * p.timing.Idle)
	plan, ok := p.eligibleWithContext(context.Background(), sess)
	if !ok || !plan.skipCompact || !plan.sameAccountPrompt {
		t.Fatalf("expected prompt-first plan, ok=%v plan=%+v", ok, plan)
	}
	if outcome := p.attemptOutcome(context.Background(), make(chan struct{}), sess, plan); outcome != compactOutcomeSubmitted {
		t.Fatalf("outcome=%v", outcome)
	}

	child := runChildOutcome{
		Trigger:           string(agyErrClassProactive),
		Class:             agyErrClassProactive,
		Family:            "gemini",
		ActiveModelFamily: "gemini",
		Label:             "Gemini 4 Neon (XHigh)",
	}
	var prompted atomic.Int32
	a.sameAccountModelPrompter = func(context.Context, sameAccountModelSummary, time.Duration) (sameAccountModelChoice, error) {
		prompted.Add(1)
		return sameAccountModelChoice{Action: "swap_account"}, nil
	}
	next, code, relaunch := a.recoverRunNowWithContext(context.Background(), s, child, recoveryHistory{}, 0, compactTestEmail, "", []string{"--conversation", convID}, 0, now.Add(-2*time.Minute), false)
	if !relaunch || code != 0 || prompted.Load() != 1 {
		t.Fatalf("relaunch=%v code=%d prompted=%d", relaunch, code, prompted.Load())
	}
	if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, compactTestEmail) {
		t.Fatalf("swap choice must first compact on the session account, active=%q", got)
	}
	if joined := strings.Join(next.Args, " "); !strings.Contains(joined, "--resume "+convID) {
		t.Fatalf("expected resume on the session account, got %q", joined)
	}
	if st := a.loadAutoSwapState(); len(st.SwapTimestamps) != 0 {
		t.Fatalf("compact-before-swap relaunch must not spend swap budget: %+v", st)
	}

	time.Sleep(2 * p.timing.Idle)
	plan, ok = p.eligibleWithContext(context.Background(), sess)
	if !ok {
		t.Fatal("expected the resumed session to be eligible for the deferred /compact")
	}
	if plan.skipCompact || plan.sameAccountPrompt {
		t.Fatalf("deferred attempt must send /compact without asking again, plan=%+v", plan)
	}

	a.sameAccountModelPrompter = func(context.Context, sameAccountModelSummary, time.Duration) (sameAccountModelChoice, error) {
		t.Fatal("must not ask again after the user already chose to swap")
		return sameAccountModelChoice{}, nil
	}
	_, code, relaunch = a.recoverRunNowWithContext(context.Background(), s, child, recoveryHistory{}, 0, compactTestEmail, "", []string{"--conversation", convID}, 0, now.Add(-time.Minute), false)
	if !relaunch || code != 0 {
		t.Fatalf("post-compact swap relaunch=%v code=%d", relaunch, code)
	}
	if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "b@example.invalid") {
		t.Fatalf("expected swap to backup after compact, active=%q", got)
	}
}

// A reactive error that lands before the deferred /compact must clear the
// compact-before-swap marks, so later proactive attempts ask again.
func TestReactiveSwitchClearsCompactBeforeSwapMarks(t *testing.T) {
	origPace, origWait := autoSwapPaceSleep, autoSwapWaitSleep
	t.Cleanup(func() { autoSwapPaceSleep, autoSwapWaitSleep = origPace, origWait })
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	autoSwapWaitSleep = func(context.Context, time.Duration) {}

	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	settings, _ := a.loadSettings()
	s := &runNowSession{settings: settings, cwd: t.TempDir(), ui: newAutoSwapTransitionUI(&bytes.Buffer{}, false)}
	s.compactor = a.newProactiveCompactor(s)
	s.compactor.armCompactBeforeSwap(compactTestEmail)
	s.compactor.setCompactDeferred(compactTestEmail, true)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	child := runChildOutcome{Class: agyErrClassQuota, Family: "gemini", ActiveModelFamily: "gemini"}
	_, _ = a.executeRecoverySwitch(ctx, s, child, compactTestEmail, "gemini", "")

	if s.compactor.compactBeforeSwapArmed(compactTestEmail) {
		t.Fatal("reactive switch must clear the compact-before-swap mark")
	}
	if s.compactor.takeCompactDeferred(compactTestEmail) {
		t.Fatal("reactive switch must clear the deferred-compact mark")
	}
}

// A quota error for a family the session is not using (Claude while the
// session runs Gemini) must not offer a same-account "switch" to the model
// already in use.
func TestSameAccountSwitchSkippedWhenActiveModelUnaffected(t *testing.T) {
	now := time.Now().UTC()
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	accs := NewAccounts()
	acc := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 0, now)
	seedModelCatalog(acc, []string{"gemini-4-neon-xhigh", "claude-sonnet-4-6"}, nil, now)
	accs.Set("a@example.invalid", acc)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(acc, "token_data"), "a@example.invalid")
	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.SameAccountModelPolicy = "ask"
	settings.Quota.CandidateStaleSeconds = 3600
	_ = a.store.SaveSettings(settings)
	settings, _ = a.loadSettings()

	unaffected := autoSwapNeed{Family: "claude", ActiveModelFamily: "gemini", Model: "Gemini 4 Neon (XHigh)", Class: string(agyErrClassQuota)}
	if _, ok := a.prepareSameAccountCrossPoolSummary(context.Background(), accs, settings, "a@example.invalid", unaffected, nil, now); ok {
		t.Fatal("active Gemini model is unaffected by a Claude limit; no same-account switch should be offered")
	}
	if a.sameAccountDryRunPossible(context.Background(), settings, "a@example.invalid", unaffected, true, nil, now) {
		t.Fatal("dry run must agree that no same-account switch applies")
	}

	affected := autoSwapNeed{Family: "claude", ActiveModelFamily: "claude", Model: "Claude Sonnet 4.6", Class: string(agyErrClassQuota)}
	sum, ok := a.prepareSameAccountCrossPoolSummary(context.Background(), accs, settings, "a@example.invalid", affected, nil, now)
	if !ok || len(sum.Options) == 0 || sum.Options[0].Family != "gemini" {
		t.Fatalf("Claude session on a Claude limit should be offered Gemini, ok=%v sum=%+v", ok, sum)
	}
}
