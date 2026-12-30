package providers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	bins  map[string]string
	runFn func(name string, args ...string) ([]byte, []byte, int, error)
	calls [][]string
}

func (f *fakeRunner) LookPath(file string) (string, error) {
	if p, ok := f.bins[file]; ok {
		return p, nil
	}
	return "", errors.New("not found: " + file)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, []byte, int, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.runFn != nil {
		return f.runFn(name, args...)
	}
	return nil, nil, 0, nil
}

func TestPolarityNormalizationAndStickyFillFirst(t *testing.T) {
	rem, used := RemainingFromFraction(0.72)
	if rem != 72 || used != 28 {
		t.Fatalf("RemainingFromFraction(0.72) = (%v, %v), want (72, 28)", rem, used)
	}
	rem2, used2 := RemainingFromUsedPct(83.5)
	if rem2 != 16.5 || used2 != 83.5 {
		t.Fatalf("RemainingFromUsedPct(83.5) = (%v, %v), want (16.5, 83.5)", rem2, used2)
	}

	// Sticky affinity: keep active account while >= 10% even if another has more quota.
	accounts := []AccountSnapshot{
		{ID: "a@example.test", Active: true, Eligible: true, RemainingPct: FloatPtr(22)},
		{ID: "b@example.test", Active: false, Eligible: true, RemainingPct: FloatPtr(95)},
		{ID: "c@example.test", Active: false, Eligible: true, Protected: true, RemainingPct: FloatPtr(100)},
	}
	if got := RecommendStickyFillFirst(accounts, 10); got != "a@example.test" {
		t.Fatalf("sticky choice = %q, want a@example.test", got)
	}

	// Below sticky floor: fill-first picks highest non-protected eligible account.
	accounts[0].RemainingPct = FloatPtr(4)
	if got := RecommendStickyFillFirst(accounts, 10); got != "b@example.test" {
		t.Fatalf("fill-first choice = %q, want b@example.test (must skip protected c@example.test)", got)
	}
}

func TestAgyAdapterFileMergeAndIsolation(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "agy-swap")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Write ONLY non-secret fixtures (and verify vault.json is never needed or read).
	_ = os.WriteFile(filepath.Join(cfgDir, "accounts.json"), []byte(`{
		"alpha@example.test": {"email":"alpha@example.test","name":"Alpha","protected":true},
		"beta@example.test": {"email":"beta@example.test","name":"Beta"}
	}`), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "quota-cache.json"), []byte(`{
		"schema": 1,
		"accounts": {
			"alpha@example.test": {
				"quota_snapshot": {
					"observed_at": "2026-12-03T10:00:00Z",
					"tier": {"id":"g1-pro-tier","name":"Google AI Pro"},
					"groups": [{"id":"gemini","name":"Gemini","buckets":[{"id":"g-5h","name":"5h","window":"5h","remaining_fraction":0.8,"reset_at":"2026-12-03T15:00:00Z"}]}]
				}
			},
			"beta@example.test": {
				"quota_snapshot": {
					"observed_at": "2026-12-03T10:00:00Z",
					"tier": {"id":"g1-ultra-tier","name":"Google AI Ultra"},
					"groups": [{"id":"third_party","name":"Claude/GPT","buckets":[{"id":"3p-5h","name":"5h","window":"5h","remaining_fraction":0.4,"reset_at":"2026-12-03T14:00:00Z"}]}]
				}
			}
		}
	}`), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(`{"aliases":{"work":"alpha@example.test"},"auto_swap":{"enabled":true}}`), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "runtime-state.json"), []byte(`{"auto_swap":{"circuit_open":false}}`), 0o600)
	_ = os.WriteFile(filepath.Join(home, ".gemini", "google_accounts.json"), []byte(`{"active":"alpha@example.test","old":[]}`), 0o600)

	adapter := NewAgyAdapter(nil, home, cfgDir, &fakeRunner{bins: map[string]string{"agy-swap": "/usr/local/bin/agy-swap"}})
	snap, err := adapter.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot failed: %v", err)
	}
	if !snap.Available || snap.ActiveAccount != "alpha@example.test" || snap.ActiveLabel != "work" {
		t.Fatalf("unexpected active snapshot: %+v", snap)
	}
	if snap.RemainingPct == nil || *snap.RemainingPct != 80 {
		t.Fatalf("expected active remaining_pct=80 from quota-cache.json, got %v", snap.RemainingPct)
	}
	argv, env, err := adapter.BuildIsolatedLaunch("alpha@example.test", []string{"-i", "hello"})
	if err != nil {
		t.Fatalf("BuildIsolatedLaunch: %v", err)
	}
	if env["AGY_SWAP_NO_AUTO"] != "1" || strings.Join(argv[:3], " ") != "env AGY_SWAP_NO_AUTO=1 agy" {
		t.Fatalf("expected AGY_SWAP_NO_AUTO=1 double-PTY guard, got argv=%v env=%v", argv, env)
	}
}

func TestClaudeAdapterPolarityAndStaleFallback(t *testing.T) {
	cswapJSON := `{
		"schemaVersion": 1,
		"activeAccountNumber": 1,
		"accounts": [
			{
				"number": 1,
				"email": "one@example.test",
				"alias": "max1",
				"organizationName": "Team",
				"organizationUuid": "org-1",
				"isOrganization": true,
				"active": true,
				"usageStatus": "ok",
				"usage": {
					"fiveHour": {"pct": 92.0, "resetsAt": "2026-12-03T16:00:00Z"},
					"sevenDay": {"pct": 40.0, "resetsAt": "2026-12-07T00:00:00Z"}
				}
			},
			{
				"number": 2,
				"email": "two@example.test",
				"alias": "max2",
				"active": false,
				"usageStatus": "ok",
				"usage": {
					"fiveHour": {"pct": 15.0, "resetsAt": "2026-12-03T17:00:00Z"}
				}
			}
		]
	}`
	failNext := false
	runner := &fakeRunner{
		bins: map[string]string{"cswap": "/usr/local/bin/cswap"},
		runFn: func(_ string, args ...string) ([]byte, []byte, int, error) {
			if failNext {
				return nil, []byte("http 429"), 1, errors.New("exit 1")
			}
			if len(args) > 0 && args[0] == "list" {
				return []byte(cswapJSON), nil, 0, nil
			}
			return []byte(`{"schemaVersion":1,"switched":true,"from":{"number":1,"email":"one@example.test"},"to":{"number":2,"email":"two@example.test"},"reason":"best"}`), nil, 0, nil
		},
	}

	adapter := NewClaudeAdapter(runner)
	snap, err := adapter.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.RemainingPct == nil || *snap.RemainingPct != 8 {
		t.Fatalf("expected inverted 100-92=8 remainingPct, got %v", snap.RemainingPct)
	}
	if snap.RecommendedID != "two@example.test" {
		t.Fatalf("expected fill-first recommendation two@example.test (85%% rem), got %q", snap.RecommendedID)
	}
	// Stale-on-error preservation.
	failNext = true
	staleSnap, err := adapter.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("stale Snapshot: %v", err)
	}
	if !staleSnap.Stale || len(staleSnap.Accounts) != 2 {
		t.Fatalf("expected stale-on-error preservation of 2 accounts, got stale=%v count=%d", staleSnap.Stale, len(staleSnap.Accounts))
	}
	// Isolated launch argv.
	argv, _, err := adapter.BuildIsolatedLaunch("max2", []string{"-c"})
	if err != nil || strings.Join(argv, " ") != "cswap run max2 -- -c" {
		t.Fatalf("unexpected isolated argv: %v err=%v", argv, err)
	}
}

func TestCodexAdapterPolarityAndIsolatedLaunch(t *testing.T) {
	home := t.TempDir()
	accDir := filepath.Join(home, ".codex", "accounts")
	if err := os.MkdirAll(accDir, 0o700); err != nil {
		t.Fatal(err)
	}
	regJSON := `{
		"schema_version": 1,
		"active_account_key": "acct-1",
		"auto_switch": {"enabled": true, "threshold_5h_percent": 90, "threshold_weekly_percent": 95},
		"accounts": [
			{
				"account_key": "acct-1",
				"email": "codex1@example.test",
				"alias": "cx1",
				"plan": "pro",
				"last_usage": {
					"primary": {"used_percent": 75, "window_minutes": 300, "resets_at": 1796300000},
					"secondary": {"used_percent": 20, "window_minutes": 10080, "resets_at": 1796800000}
				},
				"last_usage_at": 1796280000
			}
		]
	}`
	_ = os.WriteFile(filepath.Join(accDir, "registry.json"), []byte(regJSON), 0o600)

	adapter := NewCodexAdapter(home, &fakeRunner{bins: map[string]string{"codex": "/usr/local/bin/codex"}})
	snap, err := adapter.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.RemainingPct == nil || *snap.RemainingPct != 25 {
		t.Fatalf("expected inverted 100-75=25 remainingPct, got %v", snap.RemainingPct)
	}
	argv, env, err := adapter.BuildIsolatedLaunch("codex1@example.test", []string{"hi"})
	if err != nil {
		t.Fatalf("BuildIsolatedLaunch: %v", err)
	}
	if !strings.Contains(env["CODEX_HOME"], ".codex-homes") || argv[0] != "env" {
		t.Fatalf("expected CODEX_HOME isolated launch, got argv=%v env=%v", argv, env)
	}
	// Verify ~/.codex/config.toml was never touched/created.
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Fatalf("codex adapter must never create or mutate ~/.codex/config.toml")
	}
}

func TestGeminiAndGenericAdapters(t *testing.T) {
	home := t.TempDir()
	_ = os.MkdirAll(filepath.Join(home, ".gemini"), 0o700)
	_ = os.WriteFile(filepath.Join(home, ".gemini", "oauth_creds.json"), []byte(`{}`), 0o600)
	_ = os.WriteFile(filepath.Join(home, ".gemini", "google_accounts.json"), []byte(`{"active":"shared@example.test"}`), 0o600)

	runner := &fakeRunner{bins: map[string]string{"gemini": "/usr/local/bin/gemini", "kimi": "/usr/local/bin/kimi"}}
	gem := NewGeminiAdapter(home, nil, runner)
	gem.getenv = func(k string) string {
		if k == "GEMINI_API_KEY" {
			return "dummy-synthetic-key-must-never-appear-in-snapshot"
		}
		return ""
	}
	snap, err := gem.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("gemini Snapshot: %v", err)
	}
	if len(snap.Warnings) == 0 || !strings.Contains(snap.Warnings[0], "shares ~/.gemini/oauth_creds.json with agy") {
		t.Fatalf("expected shared OAuth warning, got %v", snap.Warnings)
	}
	if snap.ActiveAccount != "env:GEMINI_API_KEY" {
		t.Fatalf("expected env:GEMINI_API_KEY active label, got %q", snap.ActiveAccount)
	}
	for _, acc := range snap.Accounts {
		if strings.Contains(acc.ID+acc.Label, "dummy-synthetic-key") {
			t.Fatalf("gemini adapter leaked literal API key!")
		}
	}

	// Generic provider specs.
	cfgDir := filepath.Join(home, ".gemini", "agy-swap")
	_ = os.MkdirAll(cfgDir, 0o700)
	_ = os.WriteFile(filepath.Join(cfgDir, "providers.json"), []byte(`[{"id":"custom-cli","name":"Custom","binary":"kimi","profiles":["fast","deep"]}]`), 0o600)
	specs := LoadGenericSpecs(home, cfgDir)
	foundCustom := false
	for _, s := range specs {
		if s.ID == "custom-cli" {
			foundCustom = true
			ga := NewGenericAdapter(s, runner)
			gs, err := ga.Snapshot(context.Background())
			if err != nil || !gs.Available || len(gs.Accounts) != 2 {
				t.Fatalf("unexpected generic snapshot: %+v err=%v", gs, err)
			}
		}
	}
	if !foundCustom {
		t.Fatalf("expected custom-cli loaded from providers.json")
	}
	_ = time.Now()
}

func TestAgyEligibilityStateDeterministicSlotsAndGeminiHealthPreservation(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "agy-swap")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(home, ".gemini", "oauth_creds.json"), []byte(`{}`), 0o600)
	_ = os.WriteFile(filepath.Join(home, ".gemini", "google_accounts.json"), []byte(`{"active":"alpha@example.test"}`), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "accounts.json"), []byte(`{
		"zeta@example.test": {"email":"zeta@example.test","token_status":"reauth_required"},
		"gamma@example.test": {"email":"gamma@example.test","eligibility":{"status":"suspended"}},
		"alpha@example.test": {"email":"alpha@example.test","eligibility":{"state":"suspended"}},
		"beta@example.test": {"email":"beta@example.test","eligibility":{"state":"verify_required"}}
	}`), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "quota-cache.json"), []byte(`{
		"schema": 1,
		"accounts": {
			"alpha@example.test": {"quota_snapshot": {"groups":[{"id":"gemini","name":"Gemini","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.95}]}]}},
			"beta@example.test":  {"quota_snapshot": {"groups":[{"id":"gemini","name":"Gemini","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.90}]}]}},
			"gamma@example.test": {"quota_snapshot": {"groups":[{"id":"gemini","name":"Gemini","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.85}]}]}},
			"zeta@example.test":  {"quota_snapshot": {"groups":[{"id":"gemini","name":"Gemini","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.80}]}]}}
		}
	}`), 0o600)

	runner := &fakeRunner{
		bins: map[string]string{"agy-swap": "/usr/local/bin/agy-swap", "gemini": "/usr/local/bin/gemini"},
		runFn: func(_ string, args ...string) ([]byte, []byte, int, error) {
			if len(args) > 0 && args[0] == "limits" {
				return nil, []byte("quota backend unreachable"), 1, errors.New("exit 1")
			}
			return nil, nil, 0, nil
		},
	}
	agy := NewAgyAdapter(nil, home, cfgDir, runner)

	wantOrder := []struct {
		id     string
		slot   int
		health AccountHealth
	}{
		{"alpha@example.test", 1, HealthSuspended},
		{"beta@example.test", 2, HealthVerify},
		{"gamma@example.test", 3, HealthSuspended},
		{"zeta@example.test", 4, HealthReauth},
	}

	// Deterministic slot & ordering across repeated Snapshot calls despite Go map randomization.
	for attempt := 0; attempt < 20; attempt++ {
		snap, err := agy.Snapshot(context.Background())
		if err != nil {
			t.Fatalf("agy Snapshot attempt %d: %v", attempt, err)
		}
		if len(snap.Accounts) != len(wantOrder) {
			t.Fatalf("got %d accounts, want %d", len(snap.Accounts), len(wantOrder))
		}
		if snap.Health != HealthSuspended {
			t.Fatalf("active suspended account snap.Health = %q, want %q", snap.Health, HealthSuspended)
		}
		for i, want := range wantOrder {
			got := snap.Accounts[i]
			if got.ID != want.id || got.Slot != want.slot {
				t.Fatalf("attempt %d idx %d: got (id=%q, slot=%d), want (id=%q, slot=%d)", attempt, i, got.ID, got.Slot, want.id, want.slot)
			}
			if got.Health != want.health || got.Eligible {
				t.Fatalf("attempt %d %s: got (health=%q, eligible=%v), want (health=%q, eligible=false)", attempt, got.ID, got.Health, got.Eligible, want.health)
			}
		}
	}

	// Refresh surfaces runner failure as Stale + warning rather than silently ignoring error.
	refSnap, err := agy.Refresh(context.Background())
	if err != nil {
		t.Fatalf("agy Refresh: %v", err)
	}
	if !refSnap.Stale {
		t.Fatalf("expected Stale=true when limits --refresh fails")
	}
	foundRefreshWarn := false
	for _, w := range refSnap.Warnings {
		if strings.Contains(w, "quota backend unreachable") {
			foundRefreshWarn = true
			break
		}
	}
	if !foundRefreshWarn {
		t.Fatalf("expected refresh failure warning, got %v", refSnap.Warnings)
	}

	// Gemini adapter filterGeminiPools must preserve Suspended/Verify/Reauth even with 80-95% Gemini quota.
	gem := NewGeminiAdapter(home, agy, runner)
	gem.getenv = func(string) string { return "" }
	gemSnap, err := gem.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("gemini Snapshot: %v", err)
	}
	if gemSnap.Health != HealthSuspended {
		t.Fatalf("gemini snap.Health = %q, want %q (must not mask active suspended account)", gemSnap.Health, HealthSuspended)
	}
	if len(gemSnap.Accounts) != len(wantOrder) {
		t.Fatalf("gemini accounts count = %d, want %d", len(gemSnap.Accounts), len(wantOrder))
	}
	for i, want := range wantOrder {
		got := gemSnap.Accounts[i]
		if got.ID != want.id || got.Health != want.health || got.Eligible {
			t.Fatalf("gemini idx %d (%s): got (health=%q, eligible=%v), want (health=%q, eligible=false)", i, got.ID, got.Health, got.Eligible, want.health)
		}
		if got.RemainingPct == nil || *got.RemainingPct < 80 {
			t.Fatalf("gemini idx %d (%s): expected filtered Gemini RemainingPct >= 80, got %v", i, got.ID, got.RemainingPct)
		}
	}
}

func TestClaudeSwapSwitchedFalseAndIsolatedDryRun(t *testing.T) {
	home := t.TempDir()
	runner := &fakeRunner{
		bins: map[string]string{"cswap": "/usr/local/bin/cswap", "codex": "/usr/local/bin/codex"},
		runFn: func(name string, args ...string) ([]byte, []byte, int, error) {
			if strings.HasSuffix(name, "cswap") && len(args) > 0 && args[0] == "switch" {
				return []byte(`{"switched":false,"reason":"cooldown"}`), nil, 0, nil
			}
			return nil, nil, 0, nil
		},
	}
	claude := NewClaudeAdapter(runner)
	if _, err := claude.Swap(context.Background(), SwapRequest{Provider: "claude", Account: "work"}); err == nil {
		t.Fatalf("expected error when cswap switch exits 0 with switched:false")
	}

	// DryRun on isolated swaps must return Switched:false, Reason:"dry_run".
	dryClaude, err := claude.Swap(context.Background(), SwapRequest{Provider: "claude", Account: "work", Mode: "isolated", DryRun: true})
	if err != nil || dryClaude.Switched || dryClaude.Reason != "dry_run" {
		t.Fatalf("claude isolated dry-run = %+v (err=%v), want Switched=false Reason=dry_run", dryClaude, err)
	}

	codex := NewCodexAdapter(home, runner)
	_ = os.MkdirAll(filepath.Join(home, ".codex"), 0o700)
	_ = os.WriteFile(filepath.Join(home, ".codex", "registry.json"), []byte(`{"accounts":[{"id":"work","active":true}]}`), 0o600)
	dryCodex, err := codex.Swap(context.Background(), SwapRequest{Provider: "codex", Account: "work", Mode: "isolated", DryRun: true})
	if err != nil || dryCodex.Switched || dryCodex.Reason != "dry_run" {
		t.Fatalf("codex isolated dry-run = %+v (err=%v), want Switched=false Reason=dry_run", dryCodex, err)
	}

	gem := NewGeminiAdapter(home, nil, runner)
	dryGem, err := gem.Swap(context.Background(), SwapRequest{Provider: "gemini", Account: "env:GEMINI_API_KEY", Mode: "isolated", DryRun: true})
	if err != nil || dryGem.Switched || dryGem.Reason != "dry_run" {
		t.Fatalf("gemini isolated dry-run = %+v (err=%v), want Switched=false Reason=dry_run", dryGem, err)
	}

	gen := NewGenericAdapter(GenericProviderSpec{ID: "kimi", Binary: "kimi"}, runner)
	dryGen, err := gen.Swap(context.Background(), SwapRequest{Provider: "kimi", Account: "work", Mode: "isolated", DryRun: true})
	if err != nil || dryGen.Switched || dryGen.Reason != "dry_run" {
		t.Fatalf("generic isolated dry-run = %+v (err=%v), want Switched=false Reason=dry_run", dryGen, err)
	}
}

func TestGeminiAPIKeyClearsOAuthActiveFlag(t *testing.T) {
	home := t.TempDir()
	cfgDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(home, ".gemini"), 0o700)
	_ = os.WriteFile(filepath.Join(home, ".gemini", "oauth_creds.json"), []byte(`{"access_token":"tok"}`), 0o600)
	_ = os.WriteFile(filepath.Join(home, ".gemini", "google_accounts.json"), []byte(`{"active":"oauth@example.com"}`), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "accounts.json"), []byte(`{"active":"oauth@example.com","accounts":{"oauth@example.com":{"email":"oauth@example.com"}}}`), 0o600)
	t.Setenv("GEMINI_API_KEY", "test-key")

	agy := NewAgyAdapter(nil, home, cfgDir, nil)
	gem := NewGeminiAdapter(home, agy, nil)
	snap, err := gem.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("gemini Snapshot: %v", err)
	}
	activeCount := 0
	for _, acc := range snap.Accounts {
		if acc.Active {
			activeCount++
			if acc.ID != "env:GEMINI_API_KEY" {
				t.Fatalf("expected only env:GEMINI_API_KEY active, got %q", acc.ID)
			}
		}
	}
	if activeCount != 1 {
		t.Fatalf("expected exactly 1 active account, got %d (%+v)", activeCount, snap.Accounts)
	}
}

func TestAgyAdapterObservedAtExpiredResetActiveLimitsAndGeminiAutomated(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".gemini", "agy-swap")
	_ = os.MkdirAll(cfgDir, 0o700)
	// accounts.json has NEWER observed_at (11:55Z) and weekly=85% + expired 0% 5h;
	// beta has active quota_limits overriding stale 90% snapshot.
	_ = os.WriteFile(filepath.Join(cfgDir, "accounts.json"), []byte(`{
		"alpha@example.test": {
			"email": "alpha@example.test",
			"quota_snapshot": {
				"observed_at": "2026-12-16T11:55:00Z",
				"groups": [{"id":"gemini","name":"Gemini","buckets":[
					{"id":"g-5h","window":"5h","remaining_fraction":0,"reset_at":"2026-12-16T11:50:00Z"},
					{"id":"g-w","window":"weekly","remaining_fraction":0.85,"reset_at":"2026-12-20T00:00:00Z"}
				]}]
			}
		},
		"beta@example.test": {
			"email": "beta@example.test",
			"quota_snapshot": {
				"observed_at": "2026-12-16T11:00:00Z",
				"groups": [{"id":"gemini","name":"Gemini","buckets":[
					{"id":"g-5h","window":"5h","remaining_fraction":0.9,"reset_at":"2026-12-16T16:00:00Z"}
				]}]
			},
			"quota_limits": {
				"auto_429:gemini": {"family":"gemini","source":"auto_429","observed_at":"2026-12-16T11:50:00Z","reset_at":"2026-12-16T12:20:00Z"}
			}
		}
	}`), 0o600)
	// quota-cache.json is OLDER (10:00Z) for alpha and must NOT overwrite accounts.json!
	_ = os.WriteFile(filepath.Join(cfgDir, "quota-cache.json"), []byte(`{
		"schema": 1,
		"accounts": {
			"alpha@example.test": {
				"quota_snapshot": {
					"observed_at": "2026-12-16T10:00:00Z",
					"groups": [{"id":"gemini","name":"Gemini","buckets":[{"id":"g-5h","window":"5h","remaining_fraction":0.1,"reset_at":"2026-12-16T15:00:00Z"}]}]
				}
			}
		}
	}`), 0o600)

	adapter := NewAgyAdapter(nil, home, cfgDir, nil)
	adapter.now = func() time.Time { return now }
	snap, err := adapter.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	byID := map[string]AccountSnapshot{}
	for _, a := range snap.Accounts {
		byID[a.ID] = a
	}
	if got := byID["alpha@example.test"].RemainingPct; got == nil || *got != 85 {
		t.Fatalf("expected alpha rebounded to weekly 85%% (not stale cache 10%%), got %v", got)
	}
	if got := byID["beta@example.test"]; got.RemainingPct == nil || *got.RemainingPct != 0 || got.Health != HealthLimited {
		t.Fatalf("expected beta active quota_limits -> 0%% limited, got %+v", got)
	}

	// GeminiAdapter.Swap must forward req.Automated.
	var gotAuto bool
	bridge := &fakeBridgeSwitch{fn: func(req SwapRequest) (SwapResult, error) {
		gotAuto = req.Automated
		return SwapResult{Provider: "agy", Switched: true, To: req.Account}, nil
	}}
	gem := NewGeminiAdapter(home, NewAgyAdapter(bridge, home, cfgDir, nil), nil)
	if _, err := gem.Swap(context.Background(), SwapRequest{Provider: "gemini", Account: "alpha@example.test", Automated: true}); err != nil {
		t.Fatalf("GeminiAdapter.Swap: %v", err)
	}
	if !gotAuto {
		t.Fatal("expected GeminiAdapter.Swap to forward Automated=true")
	}
}

type fakeBridgeSwitch struct {
	AgyBridge
	fn func(SwapRequest) (SwapResult, error)
}

func (f *fakeBridgeSwitch) Switch(_ context.Context, req SwapRequest) (SwapResult, error) {
	return f.fn(req)
}

func TestPolicyZeroStickyFloor(t *testing.T) {
	accounts := []AccountSnapshot{
		{ID: "active", Active: true, Eligible: true, RemainingPct: FloatPtr(4)},
		{ID: "other", Eligible: true, RemainingPct: FloatPtr(95)},
	}
	if got := RecommendStickyFillFirst(accounts, 0); got != "active" {
		t.Errorf("zero threshold got %s", got)
	}
	accounts[0].RemainingPct = FloatPtr(0)
	if got := RecommendStickyFillFirst(accounts, 0); got != "other" {
		t.Errorf("exhausted active got %s", got)
	}
}
