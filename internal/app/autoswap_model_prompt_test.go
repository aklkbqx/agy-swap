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

func seedModelCatalog(acc Account, available, disabled []string, observed time.Time) {
	snap := getMap(acc["quota_snapshot"])
	if snap == nil {
		snap = map[string]any{"observed_at": isoTime(observed)}
		acc["quota_snapshot"] = snap
	}
	availAny := make([]any, len(available))
	for i, id := range available {
		availAny[i] = id
	}
	disAny := make([]any, len(disabled))
	for i, id := range disabled {
		disAny[i] = id
	}
	snap["models"] = map[string]any{
		"observed_at": isoTime(observed),
		"available":   availAny,
		"disabled":    disAny,
	}
}

func TestAutoSwapModelPolicySettingsValidation(t *testing.T) {
	defaults := defaultSettings()
	if defaults.AutoSwap.ModelPolicy != "ask" {
		t.Fatalf("default ModelPolicy = %q, want %q", defaults.AutoSwap.ModelPolicy, "ask")
	}
	if defaults.AutoSwap.ModelPromptTimeoutSeconds != 60 {
		t.Fatalf("default ModelPromptTimeoutSeconds = %d, want 60", defaults.AutoSwap.ModelPromptTimeoutSeconds)
	}

	for _, policy := range []string{"ask", "same-model-only", "allow-fallback"} {
		s := defaultSettings()
		s.AutoSwap.ModelPolicy = policy
		norm, err := normalizeSettings(s)
		if err != nil {
			t.Fatalf("policy %q rejected: %v", policy, err)
		}
		if norm.AutoSwap.ModelPolicy != policy {
			t.Fatalf("policy = %q, want %q", norm.AutoSwap.ModelPolicy, policy)
		}
	}

	bad := defaultSettings()
	bad.AutoSwap.ModelPolicy = "silent-downgrade"
	if _, err := normalizeSettings(bad); err == nil {
		t.Fatal("expected invalid model_policy to fail normalization")
	}

	clampedLow := defaultSettings()
	clampedLow.AutoSwap.ModelPromptTimeoutSeconds = 3
	normLow, err := normalizeSettings(clampedLow)
	if err != nil {
		t.Fatal(err)
	}
	if normLow.AutoSwap.ModelPromptTimeoutSeconds != 10 {
		t.Fatalf("low timeout clamped to %d, want 10", normLow.AutoSwap.ModelPromptTimeoutSeconds)
	}

	clampedHigh := defaultSettings()
	clampedHigh.AutoSwap.ModelPromptTimeoutSeconds = 9999
	normHigh, err := normalizeSettings(clampedHigh)
	if err != nil {
		t.Fatal(err)
	}
	if normHigh.AutoSwap.ModelPromptTimeoutSeconds != 600 {
		t.Fatalf("high timeout clamped to %d, want 600", normHigh.AutoSwap.ModelPromptTimeoutSeconds)
	}

	cfg := defaultSettings()
	if err := setConfigValue(&cfg, "auto_swap.model_policy", "same-model-only"); err != nil || cfg.AutoSwap.ModelPolicy != "same-model-only" {
		t.Fatalf("setConfigValue model_policy failed: err=%v val=%q", err, cfg.AutoSwap.ModelPolicy)
	}
	if err := setConfigValue(&cfg, "auto_swap.model_policy", "bad"); err == nil {
		t.Fatal("expected setConfigValue to reject invalid model_policy")
	}
	if err := setConfigValue(&cfg, "auto_swap.model_prompt_timeout_seconds", "90"); err != nil || cfg.AutoSwap.ModelPromptTimeoutSeconds != 90 {
		t.Fatalf("setConfigValue timeout failed: err=%v val=%d", err, cfg.AutoSwap.ModelPromptTimeoutSeconds)
	}
	if err := setConfigValue(&cfg, "auto_swap.model_prompt_timeout_seconds", "5"); err == nil {
		t.Fatal("expected setConfigValue to reject timeout < 10")
	}
}

func TestCollectAutoSwapCandidatesIgnoresMismatchedCooldownAndRanksConfirmedFirst(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()

	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	seedModelCatalog(active, []string{"gemini-4-neon", "gemini-4-hydrogen-high"}, nil, now)
	accs.Set("active@example.invalid", active)

	// Lacks Neon and has a 5-minute cooldown: must NOT populate shortestCooldown for Neon!
	lacksCool := seedFamilyQuotaAccount("lacks-cool@example.invalid", "g1-pro-tier", "Google AI Pro", 0, 80, now)
	seedModelCatalog(lacksCool, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)
	lacksCool["limits"] = []any{map[string]any{
		"model":    "gemini",
		"family":   "gemini",
		"reset_at": isoTime(now.Add(5 * time.Minute)),
	}}
	accs.Set("lacks-cool@example.invalid", lacksCool)

	// Same-tier Ultra but UNKNOWN catalog.
	unknownUltra := seedFamilyQuotaAccount("unknown-ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	accs.Set("unknown-ultra@example.invalid", unknownUltra)

	// Lower-tier Pro but CONFIRMED to support Neon.
	confirmedPro := seedFamilyQuotaAccount("confirmed-pro@example.invalid", "g1-pro-tier", "Google AI Pro", 75, 75, now)
	seedModelCatalog(confirmedPro, []string{"gemini-4-neon", "gemini-4-hydrogen-high"}, nil, now)
	accs.Set("confirmed-pro@example.invalid", confirmedPro)

	// Ready account lacking Neon: must be tracked as fallback candidate, not regular candidate.
	readyFallback := seedFamilyQuotaAccount("fallback@example.invalid", "g1-pro-tier", "Google AI Pro", 85, 85, now)
	seedModelCatalog(readyFallback, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)
	accs.Set("fallback@example.invalid", readyFallback)

	settings := defaultSettings()
	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}
	pool := a.collectAutoSwapCandidates(settings.AutoSwap, accs, settings, "active@example.invalid", "", "", need, now)

	if pool.shortestCooldown != 0 {
		t.Fatalf("shortestCooldown = %v, want 0 (mismatched account cooldown must be ignored)", pool.shortestCooldown)
	}
	if len(pool.candidates) != 2 {
		t.Fatalf("candidates len = %d, want 2: %+v", len(pool.candidates), pool.candidates)
	}
	if pool.candidates[0].email != "confirmed-pro@example.invalid" {
		t.Fatalf("candidates[0] = %q, want confirmed-pro@example.invalid ahead of unknown-ultra", pool.candidates[0].email)
	}
	if len(pool.fallbacks) != 1 || pool.fallbacks[0].Email != "fallback@example.invalid" {
		t.Fatalf("fallbacks = %+v, want [fallback@example.invalid]", pool.fallbacks)
	}
}

func TestAutoSwapRefreshesMissingCatalogAndReturnsModelMismatchUnderAskPolicy(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	var modelCalls atomic.Int32
	summary := `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.8,"resetTime":"2030-01-01T00:00:00Z"}]}]}`
	models := `{"models":{"gemini-4-hydrogen-high":{},"gemini-4-neon-disabled":{}}}`
	server := geminiQuotaServer(t, summary, models, &modelCalls)

	a, _, _ := newPhaseTestApp(t)
	a.http.cloudAPI = server.URL + "/"
	a.http.oauthURL = server.URL + "/oauth"

	now := time.Now().UTC()
	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
	accs.Set("active@example.invalid", active)

	// Fresh quota snapshot (age=0 <= staleWindow) but NO model catalog stored yet.
	backup := seedFamilyQuotaAccount("backup@example.invalid", "g1-pro-tier", "Google AI Pro", 80, 80, now)
	backup["token_data"] = tokenBlob(t, "backup@example.invalid", true, "r-tok", now.Add(time.Hour))
	accs.Set("backup@example.invalid", backup)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	settings, _ := a.loadSettings()
	settings.AutoSwap.ModelPolicy = "ask"
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}
	out := a.attemptGuardrailedAutoSwapFor(context.Background(), "active@example.invalid", "", need, now)
	if modelCalls.Load() < 1 {
		t.Fatalf("expected live fetchAvailableModels refresh for missing catalog, calls=%d", modelCalls.Load())
	}
	if out.Swapped {
		t.Fatalf("must not silently swap when refreshed catalog lacks Neon: %+v", out)
	}
	if out.Status != "model_mismatch" || out.Mismatch == nil {
		t.Fatalf("status=%q mismatch=%+v, want model_mismatch with summary", out.Status, out.Mismatch)
	}
	if len(out.Mismatch.Fallbacks) != 1 || out.Mismatch.Fallbacks[0].Email != "backup@example.invalid" {
		t.Fatalf("fallbacks = %+v, want backup@example.invalid", out.Mismatch.Fallbacks)
	}
}

func TestProactiveSwapRequiresConfirmedModelUnderAskPolicy(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()

	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 10, 10, now)
	seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
	accs.Set("active@example.invalid", active)

	// Backup with fresh catalog lacking Neon -> proactiveSwapPossible must be false.
	freshMissing := seedFamilyQuotaAccount("missing@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	seedModelCatalog(freshMissing, []string{"gemini-4-hydrogen-high"}, nil, now)
	accs.Set("missing@example.invalid", freshMissing)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	settings, _ := a.loadSettings()
	settings.AutoSwap.ModelPolicy = "ask"
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}
	if a.proactiveSwapPossible("active@example.invalid", "", need, now) {
		t.Fatal("proactiveSwapPossible must be false when only backup has fresh catalog lacking session model")
	}

	// Unhydrated (missing catalog) Tier-3 backup passes proactiveSwapPossible dry-run
	// gate so verify-on-edge (ensureProactiveSwapReadyFor) can live-verify it before /compact,
	// while ensureProactiveSwapReadyFor itself stays fail-closed when offline/unverified.
	unknown := seedFamilyQuotaAccount("unknown@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	accs.Set("unknown@example.invalid", unknown)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if !a.proactiveSwapPossible("active@example.invalid", "", need, now) {
		t.Fatal("proactiveSwapPossible must allow unhydrated modelMatchUnknown Tier-3 backup to reach verify-on-edge")
	}
	origQuota := a.quota
	a.quota = nil
	if a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "active@example.invalid", "", need, now) {
		t.Fatal("ensureProactiveSwapReadyFor must remain false when unknown backup cannot be live-verified")
	}
	a.quota = origQuota

	// Once confirmed, both proactiveSwapPossible and ensureProactiveSwapReadyFor allow compact.
	seedModelCatalog(unknown, []string{"gemini-4-neon"}, nil, now)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if !a.proactiveSwapPossible("active@example.invalid", "", need, now) {
		t.Fatal("proactiveSwapPossible must be true when a confirmed same-model candidate is ready")
	}
	if !a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "active@example.invalid", "", need, now) {
		t.Fatal("ensureProactiveSwapReadyFor must be true when a confirmed same-model candidate is ready")
	}
}

func TestIsAdoptableAccountRejectsUnknownCatalogUnderAskPolicy(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil // avoid network refresh in unit test
	now := time.Now().UTC()
	accs := NewAccounts()

	a1 := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	seedModelCatalog(a1, []string{"gemini-4-neon"}, nil, now)
	accs.Set("a@example.invalid", a1)

	unknown := seedFamilyQuotaAccount("u@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	accs.Set("u@example.invalid", unknown)

	confirmed := seedFamilyQuotaAccount("c@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	seedModelCatalog(confirmed, []string{"gemini-4-neon"}, nil, now)
	accs.Set("c@example.invalid", confirmed)

	settings := defaultSettings()
	settings.AutoSwap.ModelPolicy = "ask"
	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}

	if a.isAdoptableAccount(context.Background(), settings, accs, "u@example.invalid", need, now) {
		t.Fatal("must not adopt account with unknown model catalog under ask policy")
	}
	if !a.isAdoptableAccount(context.Background(), settings, accs, "c@example.invalid", need, now) {
		t.Fatal("should adopt confirmed same-model account")
	}
}

func TestReactiveSwapFeasibilityAllowsDrainForAskPromptOnTTY(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()

	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
	accs.Set("active@example.invalid", active)

	fallback := seedFamilyQuotaAccount("fallback@example.invalid", "g1-pro-tier", "Google AI Pro", 80, 80, now)
	seedModelCatalog(fallback, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)
	accs.Set("fallback@example.invalid", fallback)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings := defaultSettings()
	settings.AutoSwap.ModelPolicy = "ask"
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	info := agyErrorInfo{Class: agyErrClassQuota, Family: "gemini", Model: "Orchestrator (Neon)"}
	ttySession := &runNowSession{settings: settings, interactiveTTY: true}
	decTTY := a.assessDrainForRecovery(context.Background(), ttySession, recoveryHistory{}, "active@example.invalid", info, "Orchestrator (Neon)", "gemini", now)
	if !decTTY.Feasible {
		t.Fatalf("interactive TTY under ask policy must drain so user can choose fallback/wait: %+v", decTTY)
	}

	nonTTYSession := &runNowSession{settings: settings, interactiveTTY: false}
	decNonTTY := a.assessDrainForRecovery(context.Background(), nonTTYSession, recoveryHistory{}, "active@example.invalid", info, "Orchestrator (Neon)", "gemini", now)
	if decNonTTY.Feasible || decNonTTY.Status != "model_mismatch" {
		t.Fatalf("non-TTY without same-model cooldown must stay fail-closed model_mismatch, got %+v", decNonTTY)
	}
}

func TestAwaitAutoSwapTargetModelMismatchPromptFallbackAndStop(t *testing.T) {
	origPace, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	defer func() {
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origPace, origWait, origNow
	}()
	baseNow := time.Now().UTC().Truncate(time.Second)
	autoSwapNow = func() time.Time { return baseNow }
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	autoSwapWaitSleep = func(context.Context, time.Duration) {}

	a, _, errOut := newPhaseTestApp(t)
	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, baseNow)
	seedModelCatalog(active, []string{"gemini-4-neon"}, nil, baseNow)
	accs.Set("active@example.invalid", active)

	fallback := seedFamilyQuotaAccount("fallback@example.invalid", "g1-pro-tier", "Google AI Pro", 85, 85, baseNow)
	seedModelCatalog(fallback, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, baseNow)
	accs.Set("fallback@example.invalid", fallback)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.ModelPolicy = "ask"
	settings.AutoSwap.MinDwellSeconds = 0
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	s := &runNowSession{
		settings:       settings,
		interactiveTTY: true,
		ui:             newAutoSwapTransitionUI(errOut, false),
	}
	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}

	// Case 1: user picks [q] Stop -> no swap, status model_mismatch.
	a.modelMismatchPrompter = func(_ context.Context, _ modelMismatchSummary, _ time.Duration) (modelMismatchChoice, error) {
		return modelMismatchChoice{Action: "stop"}, nil
	}
	outStop, cancelled := a.awaitAutoSwapTarget(context.Background(), s, "active@example.invalid", need)
	if cancelled || outStop.Swapped || outStop.Status != "model_mismatch" {
		t.Fatalf("stop choice: out=%+v cancelled=%v", outStop, cancelled)
	}

	// Case 2: user picks [f] Fallback -> swaps to fallback@example.invalid with Fallback=true.
	a.modelMismatchPrompter = func(_ context.Context, sum modelMismatchSummary, _ time.Duration) (modelMismatchChoice, error) {
		if len(sum.Fallbacks) != 1 || sum.Fallbacks[0].Email != "fallback@example.invalid" {
			t.Fatalf("unexpected fallback list in prompt: %+v", sum.Fallbacks)
		}
		return modelMismatchChoice{Action: "fallback", FallbackEmail: sum.Fallbacks[0].Email}, nil
	}
	outFB, cancelled := a.awaitAutoSwapTarget(context.Background(), s, "active@example.invalid", need)
	if cancelled || !outFB.Swapped || !outFB.Fallback || outFB.TargetEmail != "fallback@example.invalid" {
		t.Fatalf("fallback choice: out=%+v cancelled=%v", outFB, cancelled)
	}
}

func TestBuildHandoffRelaunchArgsStripsModelFlagOnFallback(t *testing.T) {
	orig := []string{"--model", "gemini-4-neon", "-m", "neon", "--model=gemini-4-neon", "-m=neon", "--yolo"}
	kept := buildHandoffRelaunchArgsForRecovery(orig, "clean-summary", "/tmp/h.md", "", true, "", false)
	joinedKept := strings.Join(kept, " ")
	if !strings.Contains(joinedKept, "--model gemini-4-neon") {
		t.Fatalf("normal relaunch must preserve --model: %q", joinedKept)
	}

	stripped := buildHandoffRelaunchArgsForRecovery(orig, "clean-summary", "/tmp/h.md", "", true, "", true)
	joinedStripped := strings.Join(stripped, " ")
	if strings.Contains(joinedStripped, "neon") || strings.Contains(joinedStripped, "--model") || strings.Contains(joinedStripped, "-m ") {
		t.Fatalf("fallback relaunch must strip model flags: %q", joinedStripped)
	}
	if !strings.Contains(joinedStripped, "--yolo") {
		t.Fatalf("fallback relaunch must preserve non-model flags: %q", joinedStripped)
	}
}

func TestModelMismatchPromptWaitAndRefreshFlows(t *testing.T) {
	origPace, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	defer func() {
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origPace, origWait, origNow
	}()
	var fakeNow atomic.Int64
	baseNow := time.Now().UTC().Truncate(time.Second)
	fakeNow.Store(baseNow.UnixNano())
	autoSwapNow = func() time.Time { return time.Unix(0, fakeNow.Load()).UTC() }
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	autoSwapWaitSleep = func(ctx context.Context, d time.Duration) {
		if ctx.Err() == nil {
			fakeNow.Add(int64(d))
		}
	}

	a, _, errOut := newPhaseTestApp(t)
	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, baseNow)
	seedModelCatalog(active, []string{"gemini-4-neon"}, nil, baseNow)
	accs.Set("active@example.invalid", active)

	// Same-model account cooling down for 10 seconds.
	sameCool := seedFamilyQuotaAccount("same-cool@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, baseNow)
	seedModelCatalog(sameCool, []string{"gemini-4-neon"}, nil, baseNow)
	sameCool["limits"] = []any{map[string]any{
		"model":    "gemini",
		"family":   "gemini",
		"reset_at": isoTime(baseNow.Add(10 * time.Second)),
	}}
	accs.Set("same-cool@example.invalid", sameCool)

	// Fallback ready account lacking Neon.
	fb := seedFamilyQuotaAccount("fb@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, baseNow)
	seedModelCatalog(fb, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, baseNow)
	accs.Set("fb@example.invalid", fb)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.ModelPolicy = "ask"
	settings.AutoSwap.MinDwellSeconds = 0
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	s := &runNowSession{
		settings:       settings,
		interactiveTTY: true,
		ui:             newAutoSwapTransitionUI(errOut, false),
	}
	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}

	// User picks [w] Wait -> waits out cooldown and swaps to same-cool@example.invalid (NOT fallback).
	a.modelMismatchPrompter = func(_ context.Context, sum modelMismatchSummary, _ time.Duration) (modelMismatchChoice, error) {
		if len(sum.CooldownSame) != 1 || sum.CooldownSame[0].Email != "same-cool@example.invalid" {
			t.Fatalf("expected same-cool in CooldownSame, got %+v", sum.CooldownSame)
		}
		rendered := renderModelMismatchPrompt(sum, 60*time.Second, true, false)
		for _, want := range []string{"Orchestrator (Neon)", "same-cool@example.invalid", "fb@example.invalid", "[w] Wait"} {
			if !strings.Contains(rendered, want) {
				t.Fatalf("prompt missing %q:\n%s", want, rendered)
			}
		}
		return modelMismatchChoice{Action: "wait"}, nil
	}
	outWait, cancelled := a.awaitAutoSwapTarget(context.Background(), s, "active@example.invalid", need)
	if cancelled || !outWait.Swapped || outWait.Fallback || outWait.TargetEmail != "same-cool@example.invalid" {
		t.Fatalf("wait flow: out=%+v cancelled=%v", outWait, cancelled)
	}

	// Parse & default checks.
	if ch := defaultModelMismatchChoice(true); ch.Action != "wait" {
		t.Fatalf("default with wait = %+v", ch)
	}
	if ch := defaultModelMismatchChoice(false); ch.Action != "stop" {
		t.Fatalf("default without wait = %+v", ch)
	}
	sum := modelMismatchSummary{
		RequiredModel: "Orchestrator (Neon)",
		Fallbacks: []modelMismatchCandidate{
			{Email: "fb1@example.invalid"},
			{Email: "fb2@example.invalid"},
		},
	}
	if ch, ok := parseModelMismatchInput("2", sum, false); !ok || ch.Action != "fallback" || ch.FallbackEmail != "fb2@example.invalid" {
		t.Fatalf("parse '2' = (%+v, %v)", ch, ok)
	}
	if ch, ok := parseModelMismatchInput("r", sum, false); !ok || ch.Action != "refresh" {
		t.Fatalf("parse 'r' = (%+v, %v)", ch, ok)
	}
}

func TestTryRestoreLastSwapRespectsManualSwitchAndPersistsUnsavedRestore(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	ctx := context.Background()

	t.Run("does not yank manual switch back to older LastSwapEmail", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		now := time.Now().UTC().Truncate(time.Second)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		older := seedFamilyQuotaAccount("older@example.invalid", "g1-ultra-tier", "Google AI Ultra", 60, 60, now)
		seedModelCatalog(older, []string{"gemini-4-neon"}, nil, now)
		accs.Set("older@example.invalid", older)

		better := seedFamilyQuotaAccount("better@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now)
		seedModelCatalog(better, []string{"gemini-4-neon"}, nil, now)
		accs.Set("better@example.invalid", better)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.MinDwellSeconds = 60
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		// User manually switched to tase10 after an older auto-swap to older@.
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:    isoTime(now.Add(-20 * time.Minute)),
			LastSwapEmail: "older@example.invalid",
		})
		_ = a.credentials.ApplyWithoutReload(ctx, getString(tase10, "token_data"), "tase10@example.invalid")

		out := a.resolveOrAttemptAutoSwapFor(ctx, "tase10@example.invalid", "", autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}, now)
		if !out.Swapped || out.Adopted || out.TargetEmail != "better@example.invalid" {
			t.Fatalf("expected normal ranked swap to better@ (not restore to older@), got %+v", out)
		}
		if st := a.loadAutoSwapState(); st.LastSwapEmail != "better@example.invalid" {
			t.Fatalf("runtime-state LastSwapEmail = %q, want better@example.invalid", st.LastSwapEmail)
		}
	})

	t.Run("unsaved-disk restore preserves LastSwapAt without burning SwapTimestamps", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		now := time.Now().UTC().Truncate(time.Second)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		restored := seedFamilyQuotaAccount("restored@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
		seedModelCatalog(restored, []string{"gemini-4-neon"}, nil, now)
		accs.Set("restored@example.invalid", restored)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		oldStamp := isoTime(now.Add(-30 * time.Minute))
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:     oldStamp,
			LastSwapEmail:  "restored@example.invalid",
			SwapTimestamps: []string{oldStamp},
		})
		unsavedRaw := sampleRawDiskTokenWithRefresh("at-unsaved", "rt-unsaved", now.Add(time.Hour))
		if err := os.MkdirAll(filepath.Dir(a.paths.OAuthToken), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.paths.OAuthToken, unsavedRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = atomicWriteJSON(a.paths.GoogleAccounts, map[string]any{"active": "unsaved@example.invalid", "old": []any{}})

		out := a.resolveOrAttemptAutoSwapFor(ctx, "tase10@example.invalid", "", autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}, now)
		if !out.Swapped || !out.Adopted || out.TargetEmail != "restored@example.invalid" {
			t.Fatalf("expected restore to restored@, got %+v", out)
		}
		st := a.loadAutoSwapState()
		if st.LastSwapAt != oldStamp || st.LastSwapEmail != "restored@example.invalid" || st.LastSwapFamily != "gemini" {
			t.Fatalf("restore must preserve existing LastSwapAt (%s) while updating email/family, got %+v", oldStamp, st)
		}
		if len(st.SwapTimestamps) != 1 {
			t.Fatalf("restore must not append SwapTimestamps: %+v", st.SwapTimestamps)
		}
	})
}

func TestResolveAutoSwapPreservesUnadoptedDiskFallback(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	ctx := context.Background()
	setup := func(t *testing.T, policy string, lastSwapAge time.Duration) (*Application, time.Time) {
		t.Helper()
		a, _, _ := newPhaseTestApp(t)
		now := time.Now().UTC().Truncate(time.Second)
		accs := NewAccounts()

		tase10 := seedFamilyQuotaAccount("tase10@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
		seedModelCatalog(tase10, []string{"gemini-4-neon"}, nil, now)
		accs.Set("tase10@example.invalid", tase10)

		tase05 := seedFamilyQuotaAccount("tase05@example.invalid", "g1-pro-tier", "Google AI Pro", 73, 0, now)
		seedModelCatalog(tase05, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)
		accs.Set("tase05@example.invalid", tase05)

		prod := seedFamilyQuotaAccount("prod@example.invalid", "g1-pro-tier", "Google AI Pro", 41, 0, now)
		seedModelCatalog(prod, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)
		accs.Set("prod@example.invalid", prod)

		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.ModelPolicy = policy
		settings.AutoSwap.MinDwellSeconds = 120
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}
		// Peer already switched disk to Pro fallback tase05@.
		_ = a.credentials.ApplyWithoutReload(ctx, getString(tase05, "token_data"), "tase05@example.invalid")
		a.saveAutoSwapState(AutoSwapState{
			LastSwapAt:     isoTime(now.Add(-lastSwapAge)),
			LastSwapEmail:  "tase05@example.invalid",
			SwapTimestamps: []string{isoTime(now.Add(-lastSwapAge))},
		})
		return a, now
	}

	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}

	t.Run("ask policy keeps unadopted diskActive in Mismatch.Fallbacks", func(t *testing.T) {
		a, now := setup(t, "ask", 10*time.Minute)
		out := a.resolveOrAttemptAutoSwapFor(ctx, "tase10@example.invalid", "", need, now)
		if out.Swapped || out.Status != "model_mismatch" || out.Mismatch == nil {
			t.Fatalf("expected model_mismatch with fallback list, got %+v", out)
		}
		if len(out.Mismatch.Fallbacks) != 2 || out.Mismatch.Fallbacks[0].Email != "tase05@example.invalid" || out.Mismatch.Fallbacks[1].Email != "prod@example.invalid" {
			t.Fatalf("fallbacks = %+v, want [tase05@ (73%%), prod@ (41%%)]", out.Mismatch.Fallbacks)
		}
	})

	t.Run("allow-fallback adopts unadopted diskActive without burning budget", func(t *testing.T) {
		a, now := setup(t, "allow-fallback", 10*time.Minute)
		out := a.resolveOrAttemptAutoSwapFor(ctx, "tase10@example.invalid", "", need, now)
		if !out.Swapped || !out.Adopted || !out.Fallback || out.TargetEmail != "tase05@example.invalid" {
			t.Fatalf("expected fallback adoption of tase05@, got %+v", out)
		}
		if st := a.loadAutoSwapState(); len(st.SwapTimestamps) != 1 {
			t.Fatalf("adopting already-active disk fallback must not burn swap budget: %+v", st.SwapTimestamps)
		}
	})

	t.Run("allow-fallback adopts unadopted diskActive even during min_dwell", func(t *testing.T) {
		a, now := setup(t, "allow-fallback", 10*time.Second)
		out := a.resolveOrAttemptAutoSwapFor(ctx, "tase10@example.invalid", "", need, now)
		if !out.Swapped || !out.Adopted || !out.Fallback || out.TargetEmail != "tase05@example.invalid" {
			t.Fatalf("expected fallback adoption during dwell, got %+v", out)
		}
	})
}

func TestAccountFamilyRemainingPctReboundsExpiredFiveHourOnFreshSnapshot(t *testing.T) {
	origSleep, origNow := autoSwapPaceSleep, autoSwapNow
	defer func() {
		autoSwapPaceSleep, autoSwapNow = origSleep, origNow
	}()
	autoSwapPaceSleep = func(context.Context, time.Duration) {}

	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	autoSwapNow = func() time.Time { return now }

	acc := Account{
		"email":      "rebound@example.invalid",
		"token_data": tokenBlob(t, "rebound@example.invalid", true, "r-tok", now.Add(time.Hour)),
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now.Add(-3 * time.Minute)), // fresh (< 10m stale window)
			"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra", "paid": true, "source": "paid"},
			"groups": []any{
				map[string]any{
					"id":   "gemini",
					"name": "Gemini models",
					"buckets": []any{
						map[string]any{"id": "gemini-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 0.60, "reset_at": isoTime(now.Add(100 * time.Hour))},
						map[string]any{"id": "gemini-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 0.0, "reset_at": isoTime(now.Add(-2 * time.Minute))},
					},
				},
			},
		},
	}

	if pct, ok := accountFamilyRemainingPctAt(acc, "gemini", now); !ok || pct != 60 {
		t.Fatalf("accountFamilyRemainingPctAt = (%v, %v), want (60, true) after expired 5h rebound", pct, ok)
	}
	if pct, ok := accountFamilyRemainingPct(acc, "gemini"); !ok || pct != 60 {
		t.Fatalf("accountFamilyRemainingPct = (%v, %v), want (60, true)", pct, ok)
	}
	if rawPct, ok := rawAccountFamilyRemainingPct(acc, "gemini"); !ok || rawPct != 0 {
		t.Fatalf("rawAccountFamilyRemainingPct = (%v, %v), want (0, true)", rawPct, ok)
	}

	// End-to-end auto-swap picks the rebounded candidate without requiring an upstream refresh.
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	accs.Set("active@example.invalid", active)
	accs.Set("rebound@example.invalid", acc)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.Quota.CandidateStaleSeconds = 600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	out := a.attemptGuardrailedAutoSwapFor(context.Background(), "active@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
	if !out.Swapped || out.TargetEmail != "rebound@example.invalid" {
		t.Fatalf("expected auto-swap to pick rebounded candidate on fresh snapshot, got %+v", out)
	}
}

func TestCollectAutoSwapCandidatesProfileScopeFailClosed(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC().Truncate(time.Second)
	accs := NewAccounts()

	scoped := seedFamilyQuotaAccount("scoped@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
	scoped["eligibility"] = (&eligibilityError{Reason: "VALIDATION_REQUIRED", Message: "Verify"}).record(now)
	accs.Set("scoped@example.invalid", scoped)

	outsider := seedFamilyQuotaAccount("outsider@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now)
	accs.Set("outsider@example.invalid", outsider)

	settings := defaultSettings()
	settings.Profiles = map[string]Profile{
		"work": {Account: "scoped@example.invalid"},
	}

	pool := a.collectAutoSwapCandidates(settings.AutoSwap, accs, settings, "", "", "work", autoSwapNeed{Family: "gemini"}, now)
	if len(pool.candidates) != 0 || len(pool.fallbacks) != 0 {
		t.Fatalf("empty eligible profile must fail closed without leaking outsider accounts: %+v", pool)
	}

	unscoped := a.collectAutoSwapCandidates(settings.AutoSwap, accs, settings, "", "", "", autoSwapNeed{Family: "gemini"}, now)
	if len(unscoped.candidates) != 1 || unscoped.candidates[0].email != "outsider@example.invalid" {
		t.Fatalf("unscoped control = %+v, want [outsider@example.invalid]", unscoped.candidates)
	}
}
