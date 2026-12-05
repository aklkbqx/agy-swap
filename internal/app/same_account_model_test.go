package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSameAccountModelPolicySettingsValidation(t *testing.T) {
	defaults := defaultSettings()
	if defaults.AutoSwap.SameAccountModelPolicy != "ask" {
		t.Fatalf("default SameAccountModelPolicy = %q, want %q", defaults.AutoSwap.SameAccountModelPolicy, "ask")
	}

	for _, policy := range []string{"ask", "auto", "off"} {
		s := defaultSettings()
		s.AutoSwap.SameAccountModelPolicy = policy
		norm, err := normalizeSettings(s)
		if err != nil {
			t.Fatalf("policy %q rejected: %v", policy, err)
		}
		if norm.AutoSwap.SameAccountModelPolicy != policy {
			t.Fatalf("policy = %q, want %q", norm.AutoSwap.SameAccountModelPolicy, policy)
		}
	}

	bad := defaultSettings()
	bad.AutoSwap.SameAccountModelPolicy = "silent"
	if _, err := normalizeSettings(bad); err == nil {
		t.Fatal("expected invalid same_account_model_policy to fail normalization")
	}

	cfg := defaultSettings()
	if err := setConfigValue(&cfg, "auto_swap.same_account_model_policy", "auto"); err != nil || cfg.AutoSwap.SameAccountModelPolicy != "auto" {
		t.Fatalf("setConfigValue same_account_model_policy failed: err=%v val=%q", err, cfg.AutoSwap.SameAccountModelPolicy)
	}
	if err := setConfigValue(&cfg, "auto_swap.same_account_model_policy", "bad"); err == nil {
		t.Fatal("expected setConfigValue to reject invalid same_account_model_policy")
	}
}

func TestCollectSameAccountModelOptionsSymmetric(t *testing.T) {
	now := time.Now().UTC()
	cfg := defaultSettings().AutoSwap
	cfg.SwitchOutPct = 5

	t.Run("gemini exhausted returns claude and gpt from third_party", func(t *testing.T) {
		acc := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 92, now)
		seedModelCatalog(acc, []string{
			"gemini-4-neon-xhigh",
			"gemini-4-hydrogen-high",
			"claude-sonnet-4-6",
			"claude-opus-4-6-thinking",
			"gpt-5-2",
		}, nil, now)

		opts, hasPool := collectSameAccountModelOptions(acc, cfg, "gemini", now)
		if !hasPool {
			t.Fatal("expected hasPool=true when third_party has 92% quota")
		}
		if len(opts) < 2 {
			t.Fatalf("expected claude and gpt options, got %+v", opts)
		}
		seenFamily := map[string]bool{}
		for _, opt := range opts {
			if opt.Family == "gemini" || opt.PoolID == poolGemini {
				t.Fatalf("must not suggest exhausted gemini pool model: %+v", opt)
			}
			if opt.PoolID != poolThirdParty || opt.RemainingPct != 92 {
				t.Fatalf("unexpected option pool/pct: %+v", opt)
			}
			seenFamily[opt.Family] = true
		}
		if !seenFamily["claude"] || !seenFamily["gpt"] {
			t.Fatalf("expected both claude and gpt families in options, got %+v", opts)
		}
	})

	t.Run("third_party exhausted returns gemini models", func(t *testing.T) {
		acc := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 84, 0, now)
		seedModelCatalog(acc, []string{
			"gemini-4-neon-xhigh",
			"gemini-4-hydrogen-high",
			"claude-sonnet-4-6",
			"gpt-5-2",
		}, nil, now)

		opts, hasPool := collectSameAccountModelOptions(acc, cfg, "claude", now)
		if !hasPool {
			t.Fatal("expected hasPool=true when gemini has 84% quota")
		}
		if len(opts) == 0 {
			t.Fatal("expected gemini options when third_party is exhausted")
		}
		for _, opt := range opts {
			if opt.Family != "gemini" || opt.PoolID != poolGemini || opt.RemainingPct != 84 {
				t.Fatalf("unexpected option when switching out of claude: %+v", opt)
			}
		}
	})

	t.Run("cooled alternative pool is excluded", func(t *testing.T) {
		acc := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 92, now)
		seedModelCatalog(acc, []string{"gemini-4-neon-xhigh", "claude-sonnet-4-6"}, nil, now)
		apply429Cooldown(acc, "claude", "claude-sonnet-4-6", 15*time.Minute, now)

		opts, hasPool := collectSameAccountModelOptions(acc, cfg, "gemini", now)
		if hasPool || len(opts) != 0 {
			t.Fatalf("expected cooled third_party excluded, got hasPool=%v opts=%+v", hasPool, opts)
		}
	})

	t.Run("other pool at or below switch_out_pct is excluded", func(t *testing.T) {
		acc := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 5, now)
		seedModelCatalog(acc, []string{"gemini-4-neon-xhigh", "claude-sonnet-4-6"}, nil, now)

		opts, hasPool := collectSameAccountModelOptions(acc, cfg, "gemini", now)
		if hasPool || len(opts) != 0 {
			t.Fatalf("expected <= switch_out_pct third_party excluded, got hasPool=%v opts=%+v", hasPool, opts)
		}
	})
}

func TestPrepareSameAccountSummaryRefreshesMissingCatalog(t *testing.T) {
	now := time.Now().UTC()
	var modelCalls atomic.Int32
	summary := `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.0,"resetTime":"2030-01-01T00:00:00Z"}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.95,"resetTime":"2030-01-01T00:00:00Z"}]}]}`
	models := `{"models":{"gemini-4-neon-xhigh":{},"claude-sonnet-4-6":{},"gpt-5-2":{}}}`
	server := geminiQuotaServer(t, summary, models, &modelCalls)

	a, _, _ := newPhaseTestApp(t)
	a.http.cloudAPI = server.URL + "/"
	a.http.oauthURL = server.URL + "/oauth"

	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 95, now)
	active["token_data"] = tokenBlob(t, "active@example.invalid", true, "r-tok", now.Add(time.Hour))
	accs.Set("active@example.invalid", active)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.SameAccountModelPolicy = "ask"
	settings.Quota.CandidateStaleSeconds = 3600
	_ = a.store.SaveSettings(settings)

	sum, ok := a.prepareSameAccountCrossPoolSummary(context.Background(), accs, settings, "active@example.invalid", autoSwapNeed{
		Family:            "gemini",
		ActiveModelFamily: "gemini",
		Model:             "Gemini 4 Neon (XHigh)",
	}, nil, now)
	if !ok {
		t.Fatal("expected prepareSameAccountCrossPoolSummary to succeed after refreshing missing catalog")
	}
	if modelCalls.Load() < 1 {
		t.Fatalf("expected live catalog refresh when catalog missing, calls=%d", modelCalls.Load())
	}
	if len(sum.Options) < 2 {
		t.Fatalf("expected refreshed claude/gpt options, got %+v", sum.Options)
	}
}

func TestSameAccountPromptRenderAndParse(t *testing.T) {
	sum := sameAccountModelSummary{
		AccountEmail:  "a@example.invalid",
		FailingFamily: "gemini",
		FailingModel:  "Gemini 4 Neon (XHigh)",
		FailingPct:    0,
		FailingKnown:  true,
		Options: []sameAccountModelOption{
			{ModelID: "claude-sonnet-4-6", Family: "claude", PoolID: poolThirdParty, RemainingPct: 95, Known: true},
			{ModelID: "gpt-5-2", Family: "gpt", PoolID: poolThirdParty, RemainingPct: 95, Known: true},
		},
		BackupReady: true,
		BackupHint:  "b@example.invalid (Google AI Ultra · 85%)",
	}
	rendered := renderSameAccountModelPrompt(sum, 60*time.Second, false)
	for _, want := range []string{"a@example.invalid", "Gemini", "0%", "claude-sonnet-4-6", "gpt-5-2", "95%", "[s] Swap", "b@example.invalid", "[r] Refresh", "[q] Stop"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered prompt missing %q:\n%s", want, rendered)
		}
	}

	if ch, ok := parseSameAccountModelInput("1", sum); !ok || ch.Action != "switch_model" || ch.ModelID != "claude-sonnet-4-6" || ch.Family != "claude" {
		t.Fatalf("parse '1' = (%+v, %v)", ch, ok)
	}
	if ch, ok := parseSameAccountModelInput("2", sum); !ok || ch.Action != "switch_model" || ch.ModelID != "gpt-5-2" || ch.Family != "gpt" {
		t.Fatalf("parse '2' = (%+v, %v)", ch, ok)
	}
	if ch, ok := parseSameAccountModelInput("s", sum); !ok || ch.Action != "swap_account" {
		t.Fatalf("parse 's' = (%+v, %v)", ch, ok)
	}
	if ch, ok := parseSameAccountModelInput("", sum); !ok || ch.Action != "swap_account" {
		t.Fatalf("parse '' = (%+v, %v)", ch, ok)
	}
	if ch, ok := parseSameAccountModelInput("r", sum); !ok || ch.Action != "refresh" {
		t.Fatalf("parse 'r' = (%+v, %v)", ch, ok)
	}
	if ch, ok := parseSameAccountModelInput("q", sum); !ok || ch.Action != "stop" {
		t.Fatalf("parse 'q' = (%+v, %v)", ch, ok)
	}
	if ch := defaultSameAccountModelChoice(sum); ch.Action != "swap_account" {
		t.Fatalf("timeout default = %+v, want swap_account", ch)
	}
}

func TestProactiveSkipsCompactAndPromptsBeforeAccountSwapWhenOtherPoolHealthy(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	now := time.Now().UTC()

	accs := NewAccounts()
	active := seedFamilyQuotaAccount(compactTestEmail, "g1-ultra-tier", "Google AI Ultra", 8, 95, now)
	seedModelCatalog(active, []string{"gemini-4-neon-xhigh", "claude-sonnet-4-6", "gpt-5-2"}, nil, now)
	accs.Set(compactTestEmail, active)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(active, "token_data"), compactTestEmail)

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.Mode = "turn-boundary"
	settings.AutoSwap.PreCompactPct = 12
	settings.AutoSwap.PreCompactMinContextTokens = 50000
	settings.AutoSwap.SwitchOutPct = 5
	settings.AutoSwap.SameAccountModelPolicy = "ask"
	settings.Quota.CandidateStaleSeconds = 3600
	_ = a.store.SaveSettings(settings)

	home, convID := a.paths.Home, "conv-proactive-same-acct"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})

	s := &runNowSession{
		settings:       settings,
		cwd:            t.TempDir(),
		autoSwapActive: true,
		interactiveTTY: true,
		isAgyTarget:    true,
	}
	p := a.newProactiveCompactor(s)
	p.poll = 20 * time.Millisecond
	p.timing = injectTiming{Idle: 20 * time.Millisecond, Deadline: time.Second, Echo: time.Second, Poll: 5 * time.Millisecond}
	p.paceSleep = func(context.Context, time.Duration) {}
	p.quotaPoller = newProactiveQuotaPoller(home, time.Minute, func(context.Context, string, string) (map[string]any, bool) {
		return getMap(active["quota_snapshot"]), true
	}, p.quotaPoller.fallbackPct)
	p.convID = func(*monitorSession) string { return convID }

	b, term := newTestBridge(false)
	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)
	sess.requestSwap = func(info agyErrorInfo, label, family string) bool {
		dec := a.assessDrainForRecovery(context.Background(), s, recoveryHistory{}, compactTestEmail, info, label, family, now)
		if !dec.Feasible {
			return false
		}
		swaps.Add(1)
		return true
	}

	time.Sleep(2 * p.timing.Idle)
	plan, ok := p.eligibleWithContext(context.Background(), sess)
	if !ok {
		t.Fatal("expected single-account session with 8% gemini and 95% third_party to be proactive-eligible")
	}
	if !plan.skipCompact {
		t.Fatal("expected proactive plan to skip /compact so user is asked before compacting")
	}
	outcome := p.attemptOutcome(context.Background(), make(chan struct{}), sess, plan)
	if outcome != compactOutcomeSubmitted || swaps.Load() != 1 {
		t.Fatalf("expected direct drain without /compact, outcome=%v swaps=%d", outcome, swaps.Load())
	}
	if strings.Contains(term.written(), "/compact") {
		t.Fatalf("must NOT inject /compact when prompting before compact, wrote %q", term.written())
	}
}

func TestReactiveGuardAdmitsSameAccountCrossPoolEvenUnderDwellOrNoBackup(t *testing.T) {
	now := time.Now().UTC()
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil

	accs := NewAccounts()
	active := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
	seedModelCatalog(active, []string{"gemini-4-neon-xhigh", "claude-sonnet-4-6"}, nil, now)
	accs.Set("a@example.invalid", active)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(active, "token_data"), "a@example.invalid")

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.MinDwellSeconds = 900
	settings.AutoSwap.MaxSwapsPerHour = 1
	settings.AutoSwap.SameAccountModelPolicy = "ask"
	settings.Quota.CandidateStaleSeconds = 3600
	_ = a.store.SaveSettings(settings)

	// Dwell active AND hourly swap budget exhausted, and NO backup accounts exist.
	a.saveAutoSwapState(AutoSwapState{
		LastSwapAt:     isoTime(now.Add(-30 * time.Second)),
		LastSwapEmail:  "a@example.invalid",
		SwapTimestamps: []string{isoTime(now.Add(-30 * time.Second))},
	})

	info := agyErrorInfo{Class: agyErrClassQuota, Action: agyErrActionSwitch, Family: "gemini"}
	sTTY := &runNowSession{settings: settings, interactiveTTY: true}
	dec := a.assessDrainForRecovery(context.Background(), sTTY, recoveryHistory{}, "a@example.invalid", info, "Gemini 4 Neon (XHigh)", "gemini", now)
	if !dec.Feasible {
		t.Fatalf("interactive session with healthy third_party pool on active account must be Feasible even under dwell/budget/no-backup, got %+v", dec)
	}

	// Explicit --family gemini locks family and must NOT admit same-account switch to third_party.
	sLocked := &runNowSession{settings: settings, interactiveTTY: true, opts: extendedOptions{Family: "gemini"}}
	decLocked := a.assessDrainForRecovery(context.Background(), sLocked, recoveryHistory{}, "a@example.invalid", info, "Gemini 4 Neon (XHigh)", "gemini", now)
	if decLocked.Feasible {
		t.Fatalf("explicit --family gemini must not admit cross-pool model switch, got %+v", decLocked)
	}
}

func TestRunRecoveryGeneric429CoolsOnlyActiveModelFamily(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a, _, _ := newPhaseTestApp(t)
	accs := NewAccounts()
	acc := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 95, now)
	accs.Set("a@example.invalid", acc)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	s := &runNowSession{settings: settings}
	child := runChildOutcome{
		Class:             agyErrClassQuota,
		Family:            "", // generic 429 line omitted model family
		ActiveModelFamily: "gemini",
		Label:             "Gemini 4 Neon (XHigh)",
		ResetIn:           time.Hour,
	}
	a.applyRecovery429Cooldown(s, child, "a@example.invalid")

	reloaded, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	updated := reloaded.ByEmail["a@example.invalid"]
	if wait, ok := accountCooldown(updated, now, "gemini"); !ok || wait <= 0 {
		t.Fatalf("expected gemini cooldown recorded, got ok=%v wait=%v", ok, wait)
	}
	if wait, ok := accountCooldown(updated, now, "claude"); ok && wait > 0 {
		t.Fatalf("generic gemini 429 must NOT cool claude/third_party pool, got wait=%v", wait)
	}
}

func TestRunRecoverySameAccountPromptChoicesAndPolicies(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake agy harness runs on Unix")
	}
	origPace, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	t.Cleanup(func() {
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origPace, origWait, origNow
	})
	baseNow := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return baseNow }
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	autoSwapWaitSleep = func(context.Context, time.Duration) {}

	geminiLimitLine := `E1205 12:00:00.000000 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): You have exhausted your capacity on Gemini models. Resets in 2h0m0s.`

	setupApp := func(t *testing.T, policy string, tty bool, includeBackup bool) (*Application, *bytes.Buffer, *bytes.Buffer, string, string) {
		t.Helper()
		a, stdout, stderr := newPhaseTestApp(t)
		a.quota = nil
		a.stdinTTY = tty
		a.stdoutTTY = tty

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

		dir := t.TempDir()
		launchLog := filepath.Join(dir, "launches")
		fakeAgy := filepath.Join(dir, "fake-agy")
		script := fmt.Sprintf(`#!/bin/sh
acct="$(cat %s 2>/dev/null || true)"
who=b
if echo "$acct" | grep -q "a@example.invalid"; then who=a; fi
echo "$who $*" >> %s
case "$*" in
  *claude-sonnet-4-6*|*gpt-5-2*)
    echo "CONTINUED_OTHER_MODEL"
    exit 0;;
esac
if [ "$who" = "a" ]; then
  echo '%s' >&2
  exit 1
fi
echo "CONTINUED_BACKUP"
exit 0
`, shellQuoteDouble(a.paths.GoogleAccounts), shellQuoteDouble(launchLog), geminiLimitLine)
		if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		settings, _ := a.loadSettings()
		settings.AutoSwap.Enabled = true
		settings.AutoSwap.MinDwellSeconds = 0
		settings.AutoSwap.SameAccountModelPolicy = policy
		settings.Quota.CandidateStaleSeconds = 3600
		settings.Targets["agy"] = TargetConfig{Command: fakeAgy, Enabled: true}
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		return a, stdout, stderr, launchLog, dir
	}

	t.Run("non-TTY under ask swaps directly to backup account", func(t *testing.T) {
		a, _, stderr, launchLog, _ := setupApp(t, "ask", false, true)
		code := a.Run(context.Background(), []string{"run", "now", "--auto-swap", "--", "-p", "continue"})
		if code != 0 {
			t.Fatalf("non-TTY ask fallback failed code=%d err=%q", code, stderr.String())
		}
		raw, _ := os.ReadFile(launchLog)
		launches := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(launches) != 2 || !strings.HasPrefix(launches[1], "b ") {
			t.Fatalf("non-TTY under ask must swap to backup account b, got %q", launches)
		}
	})

	t.Run("auto policy switches model on active account even in non-TTY", func(t *testing.T) {
		a, _, stderr, launchLog, _ := setupApp(t, "auto", false, true)
		code := a.Run(context.Background(), []string{"run", "now", "--auto-swap", "--", "-p", "continue"})
		if code != 0 {
			t.Fatalf("auto policy failed code=%d err=%q", code, stderr.String())
		}
		raw, _ := os.ReadFile(launchLog)
		launches := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(launches) != 2 || !strings.HasPrefix(launches[1], "a ") || !strings.Contains(launches[1], "--model ") {
			t.Fatalf("auto policy must relaunch on account a with switched model, got %q", launches)
		}
	})

}

func TestAutoSwapStatusIncludesSameAccountModelPolicy(t *testing.T) {
	a, stdout, _ := newPhaseTestApp(t)
	settings, _ := a.loadSettings()
	settings.AutoSwap.SameAccountModelPolicy = "auto"
	_ = a.store.SaveSettings(settings)

	if code := a.Run(context.Background(), []string{"auto-swap", "status", "--json"}); code != 0 {
		t.Fatalf("auto-swap status --json failed: %d", code)
	}
	var payload map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal status json: %v\n%s", err, stdout.String())
	}
	data := getMap(payload["data"])
	if got := getString(data, "same_account_model_policy"); got != "auto" {
		t.Fatalf("same_account_model_policy = %q, want %q", got, "auto")
	}

	stdout.Reset()
	if code := a.Run(context.Background(), []string{"auto-swap", "status"}); code != 0 {
		t.Fatalf("auto-swap status failed: %d", code)
	}
	if !strings.Contains(stdout.String(), "same-account auto") {
		t.Fatalf("text status missing same-account policy:\n%s", stdout.String())
	}
}

// Keep unused imports check clean if httptest/http used only via geminiQuotaServer.
var _ = (*httptest.Server)(nil)
var _ = http.StatusOK
