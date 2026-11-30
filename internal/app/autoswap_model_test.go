package app

import (
	"context"
	"testing"
	"time"
)

func withModelCatalog(acc Account, available, disabled []any) Account {
	snap := getMap(acc["quota_snapshot"])
	snap["models"] = map[string]any{
		"observed_at": isoTime(time.Now().UTC()),
		"available":   available,
		"disabled":    disabled,
	}
	return acc
}

// The session names its model by label; the catalog lists model ids. A label
// matches the ids that carry its model name.
func TestAccountModelSupport(t *testing.T) {
	now := time.Now().UTC()
	base := func() Account {
		return seedFamilyQuotaAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 80, 80, now)
	}
	neonOff := withModelCatalog(base(), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"})
	neonOn := withModelCatalog(base(), []any{"gemini-4-neon", "claude-sonnet-4-6"}, nil)
	noNeon := withModelCatalog(base(), []any{"gemini-4-hydrogen-high"}, nil)
	cases := []struct {
		name             string
		acc              Account
		label            string
		supported, known bool
	}{
		{"orchestrator label, model disabled", neonOff, "Orchestrator (Neon)", false, true},
		{"versioned label, model disabled", neonOff, "Gemini 4 Neon (XHigh)", false, true},
		{"model available", neonOn, "Orchestrator (Neon)", true, true},
		{"catalog lacks the model", noNeon, "Gemini 4 Neon (XHigh)", false, true},
		{"other model available", neonOff, "Gemini 4 Hydrogen (High)", true, true},
		{"third-party model available", neonOn, "Claude Sonnet 4.6 (Thinking)", true, true},
		{"no catalog", base(), "Orchestrator (Neon)", false, false},
		{"no label", neonOff, "", false, false},
		{"label without a model name", neonOff, "Gemini (High)", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			supported, known := accountModelSupport(tc.acc, tc.label)
			if supported != tc.supported || known != tc.known {
				t.Fatalf("accountModelSupport(%q) = (%v, %v), want (%v, %v)", tc.label, supported, known, tc.supported, tc.known)
			}
		})
	}
}

func seedModelSwapApp(t *testing.T, accounts map[string]Account) *Application {
	t.Helper()
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	t.Cleanup(func() { autoSwapPaceSleep = origSleep })
	a, _, _ := newPhaseTestApp(t)
	accs := NewAccounts()
	for _, email := range []string{"active@example.invalid", "tasky@example.invalid", "restricted@example.invalid", "capable@example.invalid", "unknown@example.invalid"} {
		if acc, ok := accounts[email]; ok {
			accs.Set(email, acc)
		}
	}
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	return a
}

// A Neon session must not land on an account that cannot run Neon: one that
// lists it as disabled (labelled Ultra but Free-shaped) or one whose catalog
// lacks it. An account whose catalog is not known yet stays a candidate.
func TestAutoSwapSkipsAccountsWithoutTheRequiredModel(t *testing.T) {
	now := time.Now().UTC()
	neon := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}
	seed := func(email, tier, name string, pct float64) Account {
		return seedFamilyQuotaAccount(email, tier, name, pct, pct, now)
	}
	accounts := map[string]Account{
		"active@example.invalid":     withModelCatalog(seed("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90), nil, []any{"gemini-4-neon"}),
		"tasky@example.invalid":      withModelCatalog(seed("tasky@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"}),
		"restricted@example.invalid": withModelCatalog(seed("restricted@example.invalid", "g1-pro-tier", "Google AI Pro", 90), []any{"gemini-4-hydrogen-high"}, nil),
		"unknown@example.invalid":    seed("unknown@example.invalid", "g1-pro-tier", "Google AI Pro", 50),
	}
	a := seedModelSwapApp(t, accounts)
	res := a.attemptGuardrailedAutoSwapFor(context.Background(), "active@example.invalid", "", neon, now)
	if !res.Swapped || res.TargetEmail != "unknown@example.invalid" {
		t.Fatalf("want swap to the account with an unknown catalog, got %+v", res)
	}

	// With a known Neon-capable account at the same tier, it wins over the
	// unknown catalog even with less quota left.
	accounts["capable@example.invalid"] = withModelCatalog(seed("capable@example.invalid", "g1-pro-tier", "Google AI Pro", 40), []any{"gemini-4-neon"}, nil)
	a = seedModelSwapApp(t, accounts)
	res = a.attemptGuardrailedAutoSwapFor(context.Background(), "active@example.invalid", "", neon, now)
	if !res.Swapped || res.TargetEmail != "capable@example.invalid" {
		t.Fatalf("want swap to the Neon-capable account, got %+v", res)
	}

	// Without a model the filter is off: the Ultra label still ranks first.
	a = seedModelSwapApp(t, accounts)
	res = a.attemptGuardrailedAutoSwap(context.Background(), "active@example.invalid", "", "gemini", now)
	if !res.Swapped || res.TargetEmail != "tasky@example.invalid" {
		t.Fatalf("want the model-blind swap unchanged, got %+v", res)
	}
}

// When no account can run the model, the outcome says so instead of the
// generic switch_in_pct reason.
func TestAutoSwapReportsNoModelCapableCandidate(t *testing.T) {
	now := time.Now().UTC()
	accounts := map[string]Account{
		"active@example.invalid": withModelCatalog(seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now), nil, []any{"gemini-4-neon"}),
		"tasky@example.invalid":  withModelCatalog(seedFamilyQuotaAccount("tasky@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now), nil, []any{"gemini-4-neon"}),
	}
	a := seedModelSwapApp(t, accounts)
	res := a.attemptGuardrailedAutoSwapFor(context.Background(), "active@example.invalid", "", autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}, now)
	if res.Swapped || res.Status != "no_candidate" {
		t.Fatalf("want no_candidate, got %+v", res)
	}
	if want := "no backup account can run Orchestrator (Neon)"; res.Reason != want {
		t.Fatalf("reason = %q, want %q", res.Reason, want)
	}
}

// Another window already moved the active account; adopting it is only right
// when that account can run the session's model.
func TestAutoSwapDoesNotAdoptAnAccountWithoutTheModel(t *testing.T) {
	now := time.Now().UTC()
	accounts := map[string]Account{
		"active@example.invalid":  withModelCatalog(seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now), []any{"gemini-4-neon"}, nil),
		"tasky@example.invalid":   withModelCatalog(seedFamilyQuotaAccount("tasky@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now), nil, []any{"gemini-4-neon"}),
		"capable@example.invalid": withModelCatalog(seedFamilyQuotaAccount("capable@example.invalid", "g1-pro-tier", "Google AI Pro", 60, 60, now), []any{"gemini-4-neon"}, nil),
	}
	a := seedModelSwapApp(t, accounts)
	if !a.credentials.ApplyWithoutReload(context.Background(), getString(accounts["tasky@example.invalid"], "token_data"), "tasky@example.invalid") {
		t.Fatal("failed to activate tasky")
	}
	res := a.resolveOrAttemptAutoSwapFor(context.Background(), "active@example.invalid", "", autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}, now)
	if res.Adopted || !res.Swapped || res.TargetEmail != "capable@example.invalid" {
		t.Fatalf("want a fresh swap to the Neon-capable account, got %+v", res)
	}
}
