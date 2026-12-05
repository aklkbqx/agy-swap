package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// sameAccountRecoveryFixture seeds account a (Gemini 0%, Claude/GPT 95%) and an
// optional healthy backup b, and returns a TTY-interactive session for a.
func sameAccountRecoveryFixture(t *testing.T, policy string, includeBackup bool) (*Application, *runNowSession, time.Time) {
	t.Helper()
	origPace, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	t.Cleanup(func() {
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origPace, origWait, origNow
	})
	baseNow := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return baseNow }
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	autoSwapWaitSleep = func(context.Context, time.Duration) {}

	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	accs := NewAccounts()
	accA := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 95, baseNow)
	seedModelCatalog(accA, []string{"gemini-4-neon-xhigh", "claude-sonnet-4-6", "gpt-5-2"}, nil, baseNow)
	accs.Set("a@example.invalid", accA)
	if includeBackup {
		accB := seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, baseNow)
		seedModelCatalog(accB, []string{"gemini-4-neon-xhigh", "claude-sonnet-4-6"}, nil, baseNow)
		accs.Set("b@example.invalid", accB)
	}
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "a@example.invalid")

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.MinDwellSeconds = 0
	settings.AutoSwap.SameAccountModelPolicy = policy
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	settings, _ = a.loadSettings()
	s := &runNowSession{
		settings:       settings,
		handoffMode:    "clean-summary",
		cwd:            t.TempDir(),
		autoSwapActive: true,
		isAgyTarget:    true,
		interactiveTTY: true,
		ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	return a, s, baseNow
}

func geminiQuotaChild() runChildOutcome {
	return runChildOutcome{
		Trigger:           string(agyErrClassQuota),
		Class:             agyErrClassQuota,
		Family:            "gemini",
		ActiveModelFamily: "gemini",
		Label:             "Gemini 4 Neon (XHigh)",
		ResetIn:           2 * time.Hour,
		WaitErr:           errors.New("exit status 1"),
	}
}

func TestRecoverySameAccountInteractiveChoices(t *testing.T) {
	t.Run("[1] switches model on the same account without spending swap budget", func(t *testing.T) {
		a, s, now := sameAccountRecoveryFixture(t, "ask", true)
		convID := "11111111-2222-3333-4444-555555555555"
		a.recordConversationOwner(convID, "a@example.invalid", now)
		var prompted atomic.Int32
		a.sameAccountModelPrompter = func(_ context.Context, sum sameAccountModelSummary, _ time.Duration) (sameAccountModelChoice, error) {
			prompted.Add(1)
			if sum.AccountEmail != "a@example.invalid" || !sum.BackupReady || len(sum.Options) < 2 {
				t.Fatalf("unexpected summary: %+v", sum)
			}
			return sameAccountModelChoice{Action: "switch_model", ModelID: "claude-sonnet-4-6", Family: "claude"}, nil
		}
		next, code, relaunch := a.recoverRunNowWithContext(context.Background(), s, geminiQuotaChild(), recoveryHistory{}, 0, "a@example.invalid", "", []string{"--conversation", convID}, 0, now.Add(-2*time.Minute), false)
		if !relaunch || code != 0 || prompted.Load() != 1 {
			t.Fatalf("relaunch=%v code=%d prompted=%d", relaunch, code, prompted.Load())
		}
		joined := strings.Join(next.Args, " ")
		if !strings.Contains(joined, "--model claude-sonnet-4-6") || !strings.Contains(joined, "--resume "+convID) {
			t.Fatalf("expected --model claude-sonnet-4-6 and --resume %s, got %q", convID, joined)
		}
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "a@example.invalid") {
			t.Fatalf("active account changed to %q", got)
		}
		st := a.loadAutoSwapState()
		if len(st.SwapTimestamps) != 0 || st.LastSwapEmail != "" {
			t.Fatalf("same-account model switch must not spend swap budget: %+v", st)
		}
		if s.activeModelOverride != "claude-sonnet-4-6" {
			t.Fatalf("activeModelOverride = %q", s.activeModelOverride)
		}
	})

	t.Run("clean-summary relaunch prompt says the model changed on the same account", func(t *testing.T) {
		s := &runNowSession{}
		brief := filepath.Join(t.TempDir(), "brief.md")
		args, _ := buildRelaunchArgsAndFallbackWithHints(s, recoveryRelaunchSpec{
			class: agyErrClassProactive, step: recoverySwitch, sameAccountModel: "claude-sonnet-4-6",
		}, "clean-summary", brief, handoffBriefResult{}, handoffModeState{}, "", sessionResumeReviveHints{})
		joined := strings.Join(args, " ")
		if !strings.Contains(joined, sameAccountModelPromptLead) || !strings.Contains(joined, "--model claude-sonnet-4-6") {
			t.Fatalf("expected same-account lead and --model, got %q", joined)
		}
	})

	t.Run("[1] without a conversation id relaunches with --model only", func(t *testing.T) {
		a, s, now := sameAccountRecoveryFixture(t, "ask", false)
		a.sameAccountModelPrompter = func(_ context.Context, _ sameAccountModelSummary, _ time.Duration) (sameAccountModelChoice, error) {
			return sameAccountModelChoice{Action: "switch_model", ModelID: "gpt-5-2", Family: "gpt"}, nil
		}
		next, code, relaunch := a.recoverRunNowWithContext(context.Background(), s, geminiQuotaChild(), recoveryHistory{}, 0, "a@example.invalid", "", nil, 0, now.Add(-time.Minute), false)
		if !relaunch || code != 0 {
			t.Fatalf("relaunch=%v code=%d", relaunch, code)
		}
		if joined := strings.Join(next.Args, " "); !strings.Contains(joined, "--model gpt-5-2") {
			t.Fatalf("expected --model gpt-5-2, got %q", joined)
		}
	})

	t.Run("[s] swaps to the backup account", func(t *testing.T) {
		a, s, now := sameAccountRecoveryFixture(t, "ask", true)
		a.sameAccountModelPrompter = func(_ context.Context, _ sameAccountModelSummary, _ time.Duration) (sameAccountModelChoice, error) {
			return sameAccountModelChoice{Action: "swap_account"}, nil
		}
		_, code, relaunch := a.recoverRunNowWithContext(context.Background(), s, geminiQuotaChild(), recoveryHistory{}, 0, "a@example.invalid", "", []string{"-p", "continue"}, 0, now.Add(-time.Minute), false)
		if !relaunch || code != 0 {
			t.Fatalf("relaunch=%v code=%d", relaunch, code)
		}
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "b@example.invalid") {
			t.Fatalf("expected swap to b, active=%q", got)
		}
	})

	t.Run("[q] stops without relaunch and exits non-zero", func(t *testing.T) {
		a, s, now := sameAccountRecoveryFixture(t, "ask", true)
		a.sameAccountModelPrompter = func(_ context.Context, _ sameAccountModelSummary, _ time.Duration) (sameAccountModelChoice, error) {
			return sameAccountModelChoice{Action: "stop"}, nil
		}
		_, code, relaunch := a.recoverRunNowWithContext(context.Background(), s, geminiQuotaChild(), recoveryHistory{}, 0, "a@example.invalid", "", []string{"-p", "continue"}, 0, now.Add(-time.Minute), false)
		if relaunch || code == 0 {
			t.Fatalf("stop must not relaunch and must exit non-zero: relaunch=%v code=%d", relaunch, code)
		}
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "a@example.invalid") {
			t.Fatalf("stop must keep account a, active=%q", got)
		}
	})

	t.Run("off policy never prompts and swaps to the backup account", func(t *testing.T) {
		a, s, now := sameAccountRecoveryFixture(t, "off", true)
		a.sameAccountModelPrompter = func(_ context.Context, _ sameAccountModelSummary, _ time.Duration) (sameAccountModelChoice, error) {
			t.Fatal("prompter must not run when same_account_model_policy=off")
			return sameAccountModelChoice{}, nil
		}
		_, code, relaunch := a.recoverRunNowWithContext(context.Background(), s, geminiQuotaChild(), recoveryHistory{}, 0, "a@example.invalid", "", []string{"-p", "continue"}, 0, now.Add(-time.Minute), false)
		if !relaunch || code != 0 {
			t.Fatalf("relaunch=%v code=%d", relaunch, code)
		}
		if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "b@example.invalid") {
			t.Fatalf("expected swap to b, active=%q", got)
		}
	})
}

func TestSameAccountPromptTimesOutOnPipeStdin(t *testing.T) {
	a, s, now := sameAccountRecoveryFixture(t, "ask", true)
	pr, pw := io.Pipe()
	defer func() { _ = pr.Close() }()
	defer func() { _ = pw.Close() }()
	a.In = pr

	summary, ok := a.prepareSameAccountCrossPoolSummary(context.Background(), nil, s.settings, "a@example.invalid", autoSwapNeed{
		Family: "gemini", ActiveModelFamily: "gemini", Model: "Gemini 4 Neon (XHigh)",
	}, nil, now)
	if !ok {
		t.Fatal("expected summary ok")
	}
	done := make(chan sameAccountModelChoice, 1)
	go func() {
		ch, _ := a.promptSameAccountModelWithTimeout(context.Background(), s, summary, 50*time.Millisecond)
		done <- ch
	}()
	select {
	case ch := <-done:
		if ch.Action != "swap_account" {
			t.Fatalf("timeout default = %+v, want swap_account", ch)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("prompt must honor timeout on non-terminal stdin")
	}
}

// A same-account model switch relaunches agy with the credentials already on
// disk, so it must only be offered while the session account owns the disk
// token. Otherwise the drain would be admitted for a switch that recovery then
// refuses, stopping agy with nothing to relaunch.
func TestSameAccountSwitchRequiresSessionAccountOnDisk(t *testing.T) {
	ctx := context.Background()
	need := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini", Model: "Gemini 4 Neon (XHigh)", Class: string(agyErrClassQuota)}

	t.Run("session account on disk is allowed", func(t *testing.T) {
		a, s, now := sameAccountRecoveryFixture(t, "ask", true)
		if !a.shouldCheckSameAccountSwitchBeforeSwap(ctx, s, "a@example.invalid", need) {
			t.Fatal("expected same-account check when a owns the disk token")
		}
		if !a.sameAccountDryRunPossible(ctx, s.settings, "a@example.invalid", need, true, nil, now) {
			t.Fatal("expected proactive dry-run to admit same-account switch")
		}
	})

	t.Run("another saved account on disk", func(t *testing.T) {
		a, s, now := sameAccountRecoveryFixture(t, "ask", true)
		accs, err := a.store.Load(false)
		if err != nil {
			t.Fatal(err)
		}
		accB, _ := accs.Get("b@example.invalid")
		_ = a.credentials.ApplyWithoutReload(ctx, getString(accB, "token_data"), "b@example.invalid")
		if a.shouldCheckSameAccountSwitchBeforeSwap(ctx, s, "a@example.invalid", need) {
			t.Fatal("must not offer same-account switch while b owns the disk token")
		}
		if a.sameAccountDryRunPossible(ctx, s.settings, "a@example.invalid", need, true, nil, now) {
			t.Fatal("proactive dry-run must not admit same-account switch while b owns the disk token")
		}
	})

	t.Run("unsaved token on disk", func(t *testing.T) {
		a, s, now := sameAccountRecoveryFixture(t, "ask", true)
		stranger := sampleTokenWithRefresh("tok-stranger", "rt-stranger", time.Now().Add(time.Hour))
		_ = a.credentials.ApplyWithoutReload(ctx, stranger, "stranger@example.invalid")
		if a.shouldCheckSameAccountSwitchBeforeSwap(ctx, s, "a@example.invalid", need) {
			t.Fatal("must not offer same-account switch while an unsaved token is on disk")
		}
		if a.sameAccountDryRunPossible(ctx, s.settings, "a@example.invalid", need, true, nil, now) {
			t.Fatal("proactive dry-run must not admit same-account switch while an unsaved token is on disk")
		}
	})
}

func TestReactiveGuardSkipsSameAccountAdmitWhenDiskMovedOff(t *testing.T) {
	a, s, now := sameAccountRecoveryFixture(t, "ask", false)
	accs, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	accC := seedFamilyQuotaAccount("c@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	accs.Set("c@example.invalid", accC)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accC, "token_data"), "c@example.invalid")
	s.settings.AutoSwap.MaxWaitSeconds = 60
	if err := a.store.SaveSettings(s.settings); err != nil {
		t.Fatal(err)
	}

	info := agyErrorInfo{Class: agyErrClassQuota, Action: agyErrActionSwitch, Family: "gemini"}
	dec := a.assessDrainForRecovery(context.Background(), s, recoveryHistory{}, "a@example.invalid", info, "Gemini 4 Neon (XHigh)", "gemini", now)
	if dec.Feasible {
		t.Fatalf("disk moved to exhausted c and no backup exists; draining for a same-account switch recovery would refuse must be blocked, got %+v", dec)
	}
}

// With no backup ready, the agreed default (swap to a backup) cannot happen
// after agy was drained. Timeout/Enter must then keep the session alive on the
// top same-account model instead of stopping agy.
func TestSameAccountDefaultWithoutBackupKeepsSessionAlive(t *testing.T) {
	t.Run("default choice follows backup readiness", func(t *testing.T) {
		opts := []sameAccountModelOption{{ModelID: "claude-sonnet-4-6", Family: "claude"}}
		if ch := defaultSameAccountModelChoice(sameAccountModelSummary{Options: opts, BackupReady: true}); ch.Action != "swap_account" || !ch.Defaulted {
			t.Fatalf("backup ready default = %+v, want defaulted swap_account", ch)
		}
		ch := defaultSameAccountModelChoice(sameAccountModelSummary{Options: opts})
		if ch.Action != "switch_model" || ch.ModelID != "claude-sonnet-4-6" || !ch.Defaulted {
			t.Fatalf("no-backup default = %+v, want defaulted switch to claude-sonnet-4-6", ch)
		}
		if ch, ok := parseSameAccountModelInput("", sameAccountModelSummary{Options: opts}); !ok || ch.Action != "switch_model" {
			t.Fatalf("Enter with no backup = %+v ok=%v, want switch_model", ch, ok)
		}
		if ch, ok := parseSameAccountModelInput("s", sameAccountModelSummary{Options: opts}); !ok || ch.Action != "swap_account" || ch.Defaulted {
			t.Fatalf("explicit s = %+v ok=%v, want non-defaulted swap_account", ch, ok)
		}
	})

	t.Run("defaulted swap that finds no backup falls back to the top model", func(t *testing.T) {
		a, s, now := sameAccountRecoveryFixture(t, "ask", false)
		a.sameAccountModelPrompter = func(_ context.Context, _ sameAccountModelSummary, _ time.Duration) (sameAccountModelChoice, error) {
			return sameAccountModelChoice{Action: "swap_account", Defaulted: true}, nil
		}
		next, code, relaunch := a.recoverRunNowWithContext(context.Background(), s, geminiQuotaChild(), recoveryHistory{}, 0, "a@example.invalid", "", nil, 0, now.Add(-time.Minute), false)
		if !relaunch || code != 0 {
			t.Fatalf("defaulted swap with no backup must relaunch on a's other pool: relaunch=%v code=%d", relaunch, code)
		}
		if joined := strings.Join(next.Args, " "); !strings.Contains(joined, "--model claude-sonnet-4-6") {
			t.Fatalf("expected fallback --model claude-sonnet-4-6, got %q", joined)
		}
	})

	t.Run("explicit swap that finds no backup stops", func(t *testing.T) {
		a, s, now := sameAccountRecoveryFixture(t, "ask", false)
		a.sameAccountModelPrompter = func(_ context.Context, _ sameAccountModelSummary, _ time.Duration) (sameAccountModelChoice, error) {
			return sameAccountModelChoice{Action: "swap_account"}, nil
		}
		_, _, relaunch := a.recoverRunNowWithContext(context.Background(), s, geminiQuotaChild(), recoveryHistory{}, 0, "a@example.invalid", "", nil, 0, now.Add(-time.Minute), false)
		if relaunch {
			t.Fatal("explicit [s] with no backup must not silently switch model")
		}
	})
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("input/output error") }

func TestSameAccountPromptReadErrorUsesDefault(t *testing.T) {
	a, s, now := sameAccountRecoveryFixture(t, "ask", true)
	a.In = errReader{}
	summary, ok := a.prepareSameAccountCrossPoolSummary(context.Background(), nil, s.settings, "a@example.invalid", autoSwapNeed{
		Family: "gemini", ActiveModelFamily: "gemini", Model: "Gemini 4 Neon (XHigh)",
	}, nil, now)
	if !ok {
		t.Fatal("expected summary ok")
	}
	ch, err := a.promptSameAccountModelWithTimeout(context.Background(), s, summary, time.Second)
	if err != nil || ch.Action != "swap_account" || !ch.Defaulted {
		t.Fatalf("read error must map to the default choice, got %+v err=%v", ch, err)
	}
}

// When neither Family nor ActiveModelFamily is reported, the 429 cooldown and
// the same-account offer must use the --model family, not lock every pool.
func TestRecovery429WithoutFamilyUsesModelFlag(t *testing.T) {
	a, s, now := sameAccountRecoveryFixture(t, "ask", false)
	s.opts.RunArgs = []string{"--model", "gemini-4-neon-xhigh"}
	prompted := false
	a.sameAccountModelPrompter = func(_ context.Context, sum sameAccountModelSummary, _ time.Duration) (sameAccountModelChoice, error) {
		prompted = true
		return sameAccountModelChoice{Action: "switch_model", ModelID: sum.Options[0].ModelID, Family: sum.Options[0].Family}, nil
	}
	child := geminiQuotaChild()
	child.Family, child.ActiveModelFamily = "", ""
	_, _, relaunch := a.recoverRunNowWithContext(context.Background(), s, child, recoveryHistory{}, 0, "a@example.invalid", "", nil, 0, now.Add(-time.Minute), false)
	if !prompted || !relaunch {
		t.Fatalf("expected same-account offer for an unlabelled 429 on a Gemini --model run: prompted=%v relaunch=%v", prompted, relaunch)
	}
}

func TestResumeRelaunchKeepsSwitchedModel(t *testing.T) {
	s := &runNowSession{activeModelOverride: "claude-sonnet-4-6"}
	s.opts.RunArgs = []string{"--model", "gemini-4-neon-xhigh"}
	convID := "11111111-2222-3333-4444-555555555555"
	args, _ := buildRelaunchArgsAndFallbackWithHints(s, recoveryRelaunchSpec{
		class: agyErrClassUnknown, step: recoveryRetry, convID: convID,
		sessionEmail: "a@example.invalid", targetEmail: "a@example.invalid",
	}, "resume", "", handoffBriefResult{}, handoffModeState{}, "", sessionResumeReviveHints{})
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--model claude-sonnet-4-6") || strings.Contains(joined, "gemini-4-neon-xhigh") {
		t.Fatalf("resume relaunch after a same-account switch must keep the switched model, got %q", joined)
	}
}

func TestChildEnvStripsInheritedSupervisorPID(t *testing.T) {
	env := childEnvForLaunch(false, []string{"PATH=/bin", supervisorPIDEnv + "=4242"}, "linux", 99)
	for _, kv := range env {
		if strings.HasPrefix(kv, supervisorPIDEnv+"=") {
			t.Fatalf("unsupervised child must not inherit %s: %q", supervisorPIDEnv, env)
		}
	}
	if got := childEnvForLaunch(false, []string{"PATH=/bin"}, "linux", 99); got != nil {
		t.Fatalf("no inherited supervisor PID: keep default env (nil), got %q", got)
	}
	env = childEnvForLaunch(true, []string{"PATH=/bin", supervisorPIDEnv + "=4242"}, "linux", 99)
	if !strings.Contains(strings.Join(env, " "), supervisorPIDEnv+"=99") || strings.Contains(strings.Join(env, " "), "=4242") {
		t.Fatalf("supervised child must carry only this supervisor PID, got %q", env)
	}
}
