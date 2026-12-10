package app

import (
	"testing"
	"time"
)

func TestResolveCatalogModelIDPreservesRoleAndEffort(t *testing.T) {
	now := time.Now().UTC()
	fullCatalog := []string{
		"claude-opus-5-5-high",
		"claude-opus-5-5-low",
		"claude-opus-5-5-medium",
		"claude-sonnet-5-5-high",
		"claude-sonnet-5-5-low",
		"claude-sonnet-5-5-medium",
		"gemini-2.5-flash",
		"gemini-2.5-flash-thinking",
		"gemini-3-flash",
		"gemini-4-carbon-high",
		"gemini-4-carbon-low",
		"gemini-4-carbon-medium",
		"gemini-4-hydrogen-high",
		"gemini-4-hydrogen-low",
		"gemini-4-hydrogen-medium",
		"gemini-4-hydrogen-tiered-high",
		"gemini-4-hydrogen-xhigh",
		"gemini-4-neon-high",
		"gemini-4-neon-low",
		"gemini-4-neon-medium",
		"gemini-4-neon-xhigh",
		"gemini-pro-orchestrator",
		"gemini-pro-orchestrator-argon",
		"gemini-pro-orchestrator-neon",
	}
	acc := Account{"email": "ultra@example.invalid"}
	seedModelCatalog(acc, fullCatalog, nil, now)

	cases := []struct {
		label string
		want  string
	}{
		{"Orchestrator (Neon)", "gemini-pro-orchestrator-neon"},
		{"Orchestrator (Carbon)", "gemini-pro-orchestrator"},
		{"Orchestrator (Argon)", "gemini-pro-orchestrator-argon"},
		{"Gemini 4 Neon (High)", "gemini-4-neon-high"},
		{"Gemini 4 Neon (XHigh)", "gemini-4-neon-xhigh"},
		{"Gemini 4 Neon (Medium)", "gemini-4-neon-medium"},
		{"Gemini 4 Neon (Low)", "gemini-4-neon-low"},
		{"Gemini 4 Carbon (High)", "gemini-4-carbon-high"},
		{"Gemini 4 Carbon (Medium)", "gemini-4-carbon-medium"},
		{"Gemini 4 Carbon (Low)", "gemini-4-carbon-low"},
		{"Gemini 4 Hydrogen (High)", "gemini-4-hydrogen-high"},
		{"Gemini 4 Hydrogen (XHigh)", "gemini-4-hydrogen-xhigh"},
		{"Gemini 4 Hydrogen (Medium)", "gemini-4-hydrogen-medium"},
		{"Gemini 4 Hydrogen (Low)", "gemini-4-hydrogen-low"},
		{"Claude Opus 5.5 (Low)", "claude-opus-5-5-low"},
		{"Claude Opus 5.5 (Medium)", "claude-opus-5-5-medium"},
		{"Claude Opus 5.5 (High)", "claude-opus-5-5-high"},
		{"Claude Sonnet 5.5 (Low)", "claude-sonnet-5-5-low"},
		{"Claude Sonnet 5.5 (Medium)", "claude-sonnet-5-5-medium"},
		{"Claude Sonnet 5.5 (High)", "claude-sonnet-5-5-high"},
		{"Gemini 2.5 Flash Thinking", "gemini-2.5-flash-thinking"},
		{"gemini-pro-orchestrator-neon", "gemini-pro-orchestrator-neon"},
	}
	for _, tc := range cases {
		if got := resolveCatalogModelID(acc, tc.label); got != tc.want {
			t.Fatalf("resolveCatalogModelID(%q) = %q, want %q", tc.label, got, tc.want)
		}
	}

	// Negative guards: missing orchestrator role or conflicting explicit effort must return "" rather than picking a wrong model.
	noOrchAcc := Account{"email": "noorch@example.invalid"}
	seedModelCatalog(noOrchAcc, []string{"gemini-4-neon-high", "claude-opus-5-5-high"}, nil, now)
	if got := resolveCatalogModelID(noOrchAcc, "Orchestrator (Neon)"); got != "" {
		t.Fatalf("Orchestrator (Neon) without orchestrator slug resolved to %q, want empty", got)
	}
	if got := resolveCatalogModelID(noOrchAcc, "Claude Opus 5.5 (Low)"); got != "" {
		t.Fatalf("Claude Opus 5.5 (Low) without low variant resolved to %q, want empty", got)
	}
	if got := resolveCatalogModelID(noOrchAcc, "Gemini 4 Neon (XHigh)"); got != "" {
		t.Fatalf("Gemini 4 Neon (XHigh) with only conflicting high slug resolved to %q, want empty", got)
	}

	// Effortless base slug is allowed ONLY when exact effort is missing and no conflicting explicit effort exists.
	effortlessAcc := Account{"email": "effortless@example.invalid"}
	seedModelCatalog(effortlessAcc, []string{"claude-opus-4-6-thinking", "gemini-4-neon"}, nil, now)
	if got := resolveCatalogModelID(effortlessAcc, "Gemini 4 Neon (XHigh)"); got != "gemini-4-neon" {
		t.Fatalf("Gemini 4 Neon (XHigh) against effortless base catalog = %q, want gemini-4-neon", got)
	}

	// When both effortless base and exact effort exist, exact effort must win.
	bothAcc := Account{"email": "both@example.invalid"}
	seedModelCatalog(bothAcc, []string{"gemini-4-neon", "gemini-4-neon-xhigh"}, nil, now)
	if got := resolveCatalogModelID(bothAcc, "Gemini 4 Neon (XHigh)"); got != "gemini-4-neon-xhigh" {
		t.Fatalf("Gemini 4 Neon (XHigh) with both base and xhigh = %q, want gemini-4-neon-xhigh", got)
	}
}

func TestResolveCleanSummaryModelOverrideOrchestratorNeon(t *testing.T) {
	now := time.Now().UTC()
	targetAcc := Account{"email": "target@example.invalid"}
	seedModelCatalog(targetAcc, []string{
		"gemini-4-neon-high",
		"gemini-pro-orchestrator",
		"gemini-pro-orchestrator-neon",
	}, nil, now)
	if got := resolveCleanSummaryModelOverride(nil, "", "Orchestrator (Neon)", "", false, targetAcc); got != "gemini-pro-orchestrator-neon" {
		t.Fatalf("resolveCleanSummaryModelOverride(Orchestrator (Neon)) = %q, want gemini-pro-orchestrator-neon", got)
	}
}

func TestBootGateTargetDriftStripsUnsupportedModel(t *testing.T) {
	now := time.Now().UTC()
	a, _, _ := newPhaseTestApp(t)

	ultra := seedFamilyQuotaAccount("ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	seedModelCatalog(ultra, []string{"gemini-pro-orchestrator-neon", "gemini-pro-orchestrator"}, nil, now)

	pro := seedFamilyQuotaAccount("pro@example.invalid", "g1-pro-tier", "Google AI Pro", 95, 95, now)
	seedModelCatalog(pro, []string{"gemini-pro-orchestrator", "gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)

	accs := NewAccounts()
	accs.Set("ultra@example.invalid", ultra)
	accs.Set("pro@example.invalid", pro)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	// 1. Drift onto an account missing Neon strips --model and clears activeModelOverride.
	s := &runNowSession{activeModelOverride: "gemini-pro-orchestrator-neon"}
	args := []string{"--dangerously-skip-permissions", "--model", "gemini-pro-orchestrator-neon", "-i", "continue"}
	gotArgs, driftFrom := a.reconcileBootGateTargetDrift(s, args, "tase222@example.invalid", "pro@example.invalid", now)
	if driftFrom != "tase222@example.invalid" {
		t.Fatalf("expected driftFrom=tase222@example.invalid, got %q", driftFrom)
	}
	if extractModelFlagValue(gotArgs) != "" || s.activeModelOverride != "" {
		t.Fatalf("expected unsupported --model stripped and override cleared, got args=%v override=%q", gotArgs, s.activeModelOverride)
	}

	// 2. Drift onto an Ultra account that supports Neon keeps --model untouched while recording drift.
	s2 := &runNowSession{activeModelOverride: "gemini-pro-orchestrator-neon"}
	gotUltraArgs, driftFromUltra := a.reconcileBootGateTargetDrift(s2, args, "tase222@example.invalid", "ultra@example.invalid", now)
	if driftFromUltra != "tase222@example.invalid" {
		t.Fatalf("expected driftFrom=tase222@example.invalid, got %q", driftFromUltra)
	}
	if got := extractModelFlagValue(gotUltraArgs); got != "gemini-pro-orchestrator-neon" || s2.activeModelOverride == "" {
		t.Fatalf("expected supported --model preserved, got args=%v model=%q", gotUltraArgs, got)
	}

	// 3. No drift when bootHintEmail matches sessionEmail.
	noDriftArgs, noDrift := a.reconcileBootGateTargetDrift(s2, args, "ultra@example.invalid", "ultra@example.invalid", now)
	if noDrift != "" || extractModelFlagValue(noDriftArgs) != "gemini-pro-orchestrator-neon" {
		t.Fatalf("expected no drift when emails match, got drift=%q args=%v", noDrift, noDriftArgs)
	}
}
