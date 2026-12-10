package app

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func tase05TrialFixture(now time.Time) Account {
	acc := Account{
		"email":      "tase05@example.invalid",
		"name":       "Tase 05",
		"token_data": sampleTokenWithRefresh("tok-tase05", "rt-tase05", now.Add(time.Hour)),
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now),
			"tier": map[string]any{
				"id":     "g1-pro-tier",
				"name":   "Google AI Pro · Trial",
				"source": "paid",
				"paid":   false,
				"trial":  true,
			},
			"groups": []any{
				poolGroup("gemini", "Gemini",
					poolBucket("5h", 1.0, 4*time.Hour+59*time.Minute),
					poolBucket("weekly", 1.0, 6*24*time.Hour)),
			},
		},
	}
	seedModelCatalog(acc,
		[]string{
			"gemini-2.5-flash",
			"gemini-2.5-flash-lite",
			"gemini-3-flash",
			"gemini-4-hydrogen-high",
			"gemini-4-hydrogen-low",
			"gemini-4-hydrogen-medium",
		},
		[]string{
			"claude-opus-5-5",
			"claude-sonnet-5-5",
			"gemini-4-carbon",
			"gemini-4-neon",
		},
		now)
	return acc
}

func TestPhase2ModelCatalogDisabledFlagsAndAgentModels(t *testing.T) {
	now := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	list := map[string]any{
		"models": map[string]any{
			"gemini-4-hydrogen-high": map[string]any{"displayName": "Gemini 4 Hydrogen"},
			"gemini-4-neon-high":     map[string]any{"disabled": true},
			"claude-opus-5-5":        map[string]any{"isDisabled": true},
		},
		"groupedModels": []any{
			map[string]any{"modelId": "gemini-4-hydrogen-high"},
		},
		"agentModelSorts": []any{
			map[string]any{"groups": []any{map[string]any{"modelIds": []any{"gemini-4-hydrogen-high", "gemini-3-flash"}}}},
		},
	}
	catalog := modelCatalogFromModels(list, now)
	if catalog == nil {
		t.Fatal("modelCatalogFromModels returned nil")
	}
	if got := getSlice(catalog["disabled"]); !slices.Contains(got, any("claude-opus-5-5")) || !slices.Contains(got, any("gemini-4-neon")) {
		t.Fatalf("disabled flags not captured cleanly: %#v", got)
	}
	agentModels := getSlice(catalog["agent_models"])
	if len(agentModels) == 0 || !slices.Contains(agentModels, any("gemini-4-hydrogen-high")) {
		t.Fatalf("agent_models missing groupedModels/agentModelSorts ids: %#v", catalog)
	}
	raw, _ := json.Marshal(catalog)
	if strings.Contains(string(raw), "displayName") {
		t.Fatalf("catalog leaked displayName metadata: %s", raw)
	}
}

func TestPhase2ModelFamilyMapping(t *testing.T) {
	cases := map[string]string{
		"gemini-4-carbon-high":   "gemini",
		"gemini-4-hydrogen-high": "gemini",
		"gemini-4-neon-high":     "gemini",
		"gemini-3-flash":         "gemini",
		"claude-opus-5-5-high":   "claude",
		"sonnet-5-5":             "claude",
		"claude-3-5-haiku":       "claude",
	}
	for id, want := range cases {
		if got := modelFamily(id); got != want {
			t.Fatalf("modelFamily(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestPhase2UnifiedModelMatchAndTargetResolution(t *testing.T) {
	now := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	tase05 := tase05TrialFixture(now)

	if got := accountModelMatch(tase05, "Orchestrator"); got != modelMatchAbsent {
		t.Fatalf("accountModelMatch(tase05, Orchestrator) = %v, want modelMatchAbsent", got)
	}
	if got := accountModelMatch(tase05, "Orchestrator (Neon)"); got == modelMatchAvailable {
		t.Fatalf("accountModelMatch(tase05, Orchestrator (Neon)) = %v, must not be available", got)
	}
	if got := accountModelMatch(tase05, "Gemini 4 Carbon (High)"); got != modelMatchDisabled {
		t.Fatalf("accountModelMatch(tase05, Gemini 4 Carbon (High)) = %v, want modelMatchDisabled", got)
	}
	if got := accountModelMatch(tase05, "Gemini 4 Hydrogen (High)"); got != modelMatchAvailable {
		t.Fatalf("accountModelMatch(tase05, Gemini 4 Hydrogen (High)) = %v, want modelMatchAvailable", got)
	}

	// Even if gemini-4-neon-high is available, "Orchestrator (Neon)" requires an orchestrator slug.
	noOrch := Account{"email": "noorch@example.invalid"}
	seedModelCatalog(noOrch, []string{"gemini-4-neon-high", "gemini-4-hydrogen-high"}, nil, now)
	if got := accountModelMatch(noOrch, "Orchestrator (Neon)"); got == modelMatchAvailable {
		t.Fatalf("accountModelMatch(noOrch, Orchestrator (Neon)) = %v, must not be available without orchestrator slug", got)
	}

	// When an explicit orchestrator entry is disabled, legacy effortless base gemini-4-neon must not mask it.
	disOrch := Account{"email": "disorch@example.invalid"}
	seedModelCatalog(disOrch, []string{"gemini-4-neon"}, []string{"gemini-pro-orchestrator-neon"}, now)
	if got := accountModelMatch(disOrch, "Orchestrator (Neon)"); got != modelMatchDisabled {
		t.Fatalf("accountModelMatch(disOrch, Orchestrator (Neon)) = %v, want modelMatchDisabled", got)
	}
	if got := resolveCatalogModelID(disOrch, "Orchestrator (Neon)"); got != "" {
		t.Fatalf("resolveCatalogModelID(disOrch, Orchestrator (Neon)) = %q, want empty string", got)
	}

	if got := resolveTargetModelArg("Orchestrator (Neon)", "gemini-pro-orchestrator-neon", false, tase05); got != "" {
		t.Fatalf("resolveTargetModelArg(Orchestrator (Neon), tase05) = %q, want empty string", got)
	}
	if got := resolveTargetModelArg("Gemini 4 Hydrogen (High)", "gemini-4-hydrogen-high", false, tase05); got != "gemini-4-hydrogen-high" {
		t.Fatalf("resolveTargetModelArg(Gemini 4 Hydrogen (High), tase05) = %q, want gemini-4-hydrogen-high", got)
	}
}

func TestPhase2PickerRankingAndDeduplication(t *testing.T) {
	now := time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)
	ids := []string{
		"gemini-2.5-flash",
		"gemini-2.5-flash-lite",
		"gemini-3-flash",
		"gemini-4-hydrogen-low",
		"gemini-4-hydrogen-high",
		"gemini-4-carbon-high",
		"gemini-4-neon-xhigh",
	}
	rankSameAccountModelIDs(ids)
	if !strings.HasPrefix(ids[0], "gemini-4-") {
		t.Fatalf("rankSameAccountModelIDs placed legacy model first: %v", ids)
	}

	tase05 := tase05TrialFixture(now)
	if best := resolveCatalogModelForFamily(tase05, "gemini"); !strings.HasPrefix(best, "gemini-4-hydrogen") {
		t.Fatalf("resolveCatalogModelForFamily(tase05, gemini) = %q, want gemini-4-hydrogen*", best)
	}
	avail := accountAvailableModels(tase05, 4)
	if len(avail) == 0 || !strings.HasPrefix(avail[0], "gemini-4-hydrogen") {
		t.Fatalf("accountAvailableModels(tase05) = %v, want gemini-4-hydrogen first", avail)
	}
	// Effort variants of gemini-4-hydrogen should be deduplicated before showing legacy models.
	hydrogenCount := 0
	for _, id := range avail {
		if strings.HasPrefix(id, "gemini-4-hydrogen") {
			hydrogenCount++
		}
	}
	if hydrogenCount > 1 {
		t.Fatalf("accountAvailableModels repeated gemini-4-hydrogen efforts instead of deduplicating: %v", avail)
	}
	if isSecondaryModelVariant("gemini-4-hydrogen-high") || isSecondaryModelVariant("gemini-3-flash") {
		t.Fatalf("primary gemini models misclassified as secondary variant due to 'mini' substring")
	}
	if !isSecondaryModelVariant("gemini-2.5-flash-lite") || !isSecondaryModelVariant("gpt-5-mini") {
		t.Fatalf("lite/mini secondary variants should still be classified as secondary")
	}
}

func TestPhase2RankAccountsAndJSONParity(t *testing.T) {
	now := time.Now().UTC()
	trial := tase05TrialFixture(now)

	paidPro := tierSnapshotAccount("paidpro@example.invalid", "Paid Pro", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.70, 3*time.Hour), poolBucket("weekly", 0.80, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 0.50, 3*time.Hour)))
	seedModelCatalog(paidPro, []string{"gemini-4-neon-high", "gemini-4-carbon-high", "claude-sonnet-5-5-high"}, nil, now)

	paidUltra := tierSnapshotAccount("ultra@example.invalid", "Paid Ultra", "g1-ultra-tier", "Google AI Ultra", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("5h", 0.60, 3*time.Hour), poolBucket("weekly", 0.60, 24*time.Hour)),
		poolGroup("third_party", "Claude/GPT", poolBucket("5h", 0.80, 3*time.Hour)))
	seedModelCatalog(paidUltra, []string{"gemini-4-neon-high", "gemini-pro-orchestrator-neon", "claude-opus-5-5-high"}, nil, now)

	accounts := NewAccounts()
	accounts.Set("tase05@example.invalid", trial)
	accounts.Set("paidpro@example.invalid", paidPro)
	accounts.Set("ultra@example.invalid", paidUltra)

	settings := defaultSettings()
	settings.Policy.MinRemainingPct = 10
	settings.AutoSwap.ExcludeFreeTier = false

	ranked := rankAccounts(accounts, settings, "", "", "", "")
	if len(ranked) != 3 {
		t.Fatalf("ranked count = %d, want 3", len(ranked))
	}
	if ranked[0].Email == "tase05@example.invalid" || ranked[2].Email != "tase05@example.invalid" {
		t.Fatalf("100%% Pro Trial restricted account outranked Paid Ultra/Pro: %+v", ranked)
	}

	// ExcludeFreeTier=true removes Pro Trial from rankAccounts.
	settings.AutoSwap.ExcludeFreeTier = true
	filtered := rankAccounts(accounts, settings, "", "", "", "")
	for _, rec := range filtered {
		if rec.Email == "tase05@example.invalid" {
			t.Fatalf("ExcludeFreeTier=true did not exclude Pro Trial: %+v", filtered)
		}
	}

	// Asking for family="claude" explains when 3P is not included in plan.
	settings.AutoSwap.ExcludeFreeTier = false
	claudeRanked := rankAccounts(accounts, settings, "", "", "claude", "")
	foundPlanMsg := false
	for _, rec := range claudeRanked {
		if rec.Email == "tase05@example.invalid" && strings.Contains(strings.Join(rec.Reasons, " | "), "Claude/GPT not included in plan") {
			foundPlanMsg = true
		}
	}
	if !foundPlanMsg {
		t.Fatalf("claude ranking missing 'Claude/GPT not included in plan' reason for Tase 05: %+v", claudeRanked)
	}

	// JSON parity checks (using JSON round-trip so assertions compile before struct fields are added).
	a := &Application{p: palette{}}
	coreRaw, err := json.Marshal(a.buildCoreAccountJSON(trial, 1, "tase05@example.invalid", "", "Tase 05", now))
	if err != nil {
		t.Fatal(err)
	}
	var coreMap map[string]any
	if err := json.Unmarshal(coreRaw, &coreMap); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"trial", "usable_remaining_pct", "model_summary", "usable_models", "disabled_models"} {
		if _, ok := coreMap[key]; !ok {
			t.Fatalf("coreAccountJSON missing %q: %s", key, string(coreRaw))
		}
	}
	if coreMap["paid"] != false || coreMap["trial"] != true {
		t.Fatalf("coreAccountJSON paid/trial = (%v, %v), want (false, true)", coreMap["paid"], coreMap["trial"])
	}

	summary := accountSummary(trial, false)
	for _, key := range []string{"trial", "usable_remaining_pct", "model_summary", "usable_models", "disabled_models"} {
		if _, ok := summary[key]; !ok {
			t.Fatalf("accountSummary missing %q: %#v", key, summary)
		}
	}
	if summary["trial"] != true || summary["paid"] != false {
		t.Fatalf("accountSummary paid/trial = (%v, %v), want (false, true)", summary["paid"], summary["trial"])
	}
}

func TestPhase2PositiveFirstDisplayCompactDetailCLIAndLocales(t *testing.T) {
	tase05 := tase05TrialFixture(poolNow)
	accounts := NewAccounts()
	accounts.Set("tase05@example.invalid", tase05)

	a := &Application{
		Version:     "3.1.0",
		p:           makePalette(false),
		renderClock: func() time.Time { return poolNow },
	}
	state := newTUIState(accounts, "")
	state.selectedEmail = "tase05@example.invalid"

	// Desktop 108x34 (rowW=106 >= 88): widens tierW to 9 (Pro·trial), Ledger C/G shows n/a,
	// GEMINI shows positive-first "models: Hydrogen only", and CLAUDE / GPT shows "Not included in plan".
	desktop := strings.Join(a.tuiLines(state, 108, 34), "\n")
	for _, want := range []string{"Pro·trial", " n/a ", "models: Hydrogen only", "Not included in plan", "no opus-5-5, sonnet-5-5", "gem·ltd"} {
		if !strings.Contains(desktop, want) {
			t.Fatalf("desktop 108x34 missing %q:\n%s", want, desktop)
		}
	}
	// Negative 3P models must NOT sit under the GEMINI column when 2-column bay renders.
	if bay := strings.Join(a.tuiHorizonDesktopBay(state, 106, 8), "\n"); strings.Contains(bay, "no opus-5-5, sonnet-5-5, carbon, neon") {
		t.Fatalf("desktop bay combined negative 3P + Gemini models on one line:\n%s", bay)
	}

	// Compact 48x24 and Detail view keep positive-first model summary.
	compact := strings.Join(a.tuiLines(state, 48, 24), "\n")
	if !strings.Contains(compact, "Hydrogen only") {
		t.Fatalf("compact 48x24 missing positive model summary:\n%s", compact)
	}
	detail := strings.Join(a.tuiGaugeDetail(state, 96, 16, tuiLayoutPlanFor(96, 20)), "\n")
	if !strings.Contains(detail, "Google AI Pro · Trial") || !strings.Contains(detail, "Hydrogen only") {
		t.Fatalf("detail view missing Trial tier or positive model summary:\n%s", detail)
	}

	// Limited Tase 05 preserves model summary across Bay, Compact, Detail, and CLI accountStatus.
	limitedTase05 := tase05TrialFixture(poolNow)
	limitedTase05["quota_snapshot"].(map[string]any)["groups"] = []any{
		poolGroup("gemini", "Gemini",
			poolBucket("5h", 0.0, 2*time.Hour),
			poolBucket("weekly", 0.0, 3*24*time.Hour)),
	}
	limAccounts := NewAccounts()
	limAccounts.Set("tase05@example.invalid", limitedTase05)
	limState := newTUIState(limAccounts, "")
	limState.selectedEmail = "tase05@example.invalid"
	if out := strings.Join(a.tuiLines(limState, 108, 34), "\n"); !strings.Contains(out, "Hydrogen only") {
		t.Fatalf("limited desktop bay lost model summary:\n%s", out)
	}
	if out := strings.Join(a.tuiLines(limState, 48, 24), "\n"); !strings.Contains(out, "Hydrogen only") {
		t.Fatalf("limited compact bay lost model summary:\n%s", out)
	}
	if cli := accountStatus(limitedTase05, palette{}, poolNow); !strings.Contains(cli, "models: Hydrogen only") {
		t.Fatalf("limited CLI accountStatus lost positive model summary: %q", cli)
	}

	// All 5 locales define distinct localized status_gemini_limited labels.
	wantLocales := map[string]string{
		"en": "gem·ltd",
		"th": "gem จำกัด",
		"ja": "gem制限",
		"ko": "gem제한",
		"zh": "gem受限",
	}
	for lang, want := range wantLocales {
		if got := tuiT(lang, "status_gemini_limited"); got != want {
			t.Fatalf("tuiT(%q, status_gemini_limited) = %q, want %q", lang, got, want)
		}
	}

	// Silence reflect unused import check if any future edit drops it.
	_ = reflect.TypeOf(tase05)
}
