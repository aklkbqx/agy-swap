package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatuslineDecodesAgyStatusLineDataAndPersistsToQuotaCache(t *testing.T) {
	dir := t.TempDir()
	paths := Paths{
		ConfigDir:      dir,
		Accounts:       filepath.Join(dir, "accounts.json"),
		AccountsLock:   filepath.Join(dir, ".accounts.lock"),
		QuotaCache:     filepath.Join(dir, "quota-cache.json"),
		QuotaCacheLock: filepath.Join(dir, ".quota-cache.lock"),
	}
	store := NewStore(paths)
	oldNow := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	accounts := NewAccounts()
	acc := scheduledAccount(oldNow, 0.90, 0.90, oldNow.Add(48*time.Hour))
	acc["email"] = "pro@example.com"
	acc["quota_snapshot"].(map[string]any)["models"] = map[string]any{
		"observed_at": isoTime(oldNow),
		"available":   []any{"claude-sonnet-4-6", "gemini-2.5-pro"},
		"disabled":    []any{},
	}
	accounts.Set("pro@example.com", acc)
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	accountsBefore, err := os.ReadFile(paths.Accounts)
	if err != nil {
		t.Fatal(err)
	}

	resetGem := time.Now().UTC().Add(4 * time.Hour).Truncate(time.Second)
	reset3p := time.Now().UTC().Add(36 * time.Hour).Truncate(time.Second)
	payload := map[string]any{
		"email":     "pro@example.com",
		"plan_tier": "Google AI Pro",
		"model": map[string]any{
			"id":           "claude-sonnet-4-6",
			"display_name": "Claude Sonnet 4.6",
			"effort":       "high",
		},
		"quota": map[string]any{
			"gemini-weekly": map[string]any{
				"remaining_fraction": 0.75,
				"reset_time":         isoTime(reset3p),
				"disabled":           false,
			},
			"gemini-5h": map[string]any{
				"remaining_fraction": 0.34,
				"reset_time":         isoTime(resetGem),
				"disabled":           false,
			},
			"3p-weekly": map[string]any{
				"remaining_fraction": 0.62,
				"reset_time":         isoTime(reset3p),
				"disabled":           false,
			},
			"3p-5h": map[string]any{
				"remaining_fraction": 0.0,
				"reset_time":         isoTime(resetGem),
				"disabled":           true, // disabled bucket must be skipped!
			},
		},
	}

	a := &Application{store: store}
	line := a.statuslineFromInput(payload)
	for _, want := range []string{"pro@example.com", "Google AI Pro", "quota 34%"} {
		if !strings.Contains(line, want) {
			t.Fatalf("statusline = %q, missing %q", line, want)
		}
	}
	if strings.Contains(line, "quota 0%") {
		t.Fatalf("disabled 3p-5h bucket polluted statusline: %q", line)
	}

	// Verify accounts.json was NOT rewritten (hot cache only!).
	accountsAfter, err := os.ReadFile(paths.Accounts)
	if err != nil {
		t.Fatal(err)
	}
	if string(accountsAfter) != string(accountsBefore) {
		t.Fatal("statusline ingestion must not rewrite cold accounts.json")
	}

	// Verify Store.Load hydrates the live quota AND preserves existing models catalog.
	loaded, err := store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	hydrated := loaded.ByEmail["pro@example.com"]
	pct, ok := accountFamilyRemainingPct(hydrated, "gemini")
	if !ok || int(pct+0.5) != 34 {
		t.Fatalf("hydrated gemini pct = (%.2f, %v), want (34, true)", pct, ok)
	}
	pct3p, ok3p := accountFamilyRemainingPct(hydrated, "claude")
	if !ok3p || int(pct3p+0.5) != 62 {
		t.Fatalf("hydrated claude pct = (%.2f, %v), want (62, true)", pct3p, ok3p)
	}
	models := getMap(getMap(hydrated["quota_snapshot"])["models"])
	if len(getSlice(models["available"])) != 2 {
		t.Fatalf("monotonic merge dropped existing models catalog: %#v", hydrated["quota_snapshot"])
	}
}

func TestStatuslineAllDisabledQuotaNeverFallsThrough(t *testing.T) {
	a := &Application{}
	payload := map[string]any{
		"email":     "pro@example.com",
		"plan_tier": "Google AI Pro",
		"quota": map[string]any{
			"3p-5h": map[string]any{
				"remaining_fraction": 0.0,
				"reset_in_seconds":   int64(3600),
				"disabled":           true,
			},
		},
	}
	got := a.statuslineFromInput(payload)
	if !strings.Contains(got, "quota unknown") || strings.Contains(got, "quota 0%") {
		t.Fatalf("all-disabled quota = %q, want 'quota unknown'", got)
	}
}

func TestStatuslinePartialQuotaPreservesPoolsDropsDisabledAndCanonicalTiers(t *testing.T) {
	dir := t.TempDir()
	paths := Paths{
		ConfigDir:      dir,
		Accounts:       filepath.Join(dir, "accounts.json"),
		AccountsLock:   filepath.Join(dir, ".accounts.lock"),
		QuotaCache:     filepath.Join(dir, "quota-cache.json"),
		QuotaCacheLock: filepath.Join(dir, ".quota-cache.lock"),
	}
	store := NewStore(paths)
	now := time.Now().UTC().Truncate(time.Second)
	accounts := NewAccounts()

	// Seed rich multi-pool cloud snapshot (Gemini weekly+5h, Third-Party weekly+5h, Argon weekly).
	richAcc := Account{
		"email": "multi@example.com",
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now.Add(-5 * time.Minute)),
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true},
			"groups": []any{
				map[string]any{
					"id":   "gemini",
					"name": "Gemini models",
					"buckets": []any{
						map[string]any{"id": "gemini-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 0.80, "reset_at": isoTime(now.Add(72 * time.Hour))},
						map[string]any{"id": "gemini-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 0.90, "reset_at": isoTime(now.Add(4 * time.Hour))},
					},
				},
				map[string]any{
					"id":   "third_party",
					"name": "Claude and GPT models",
					"buckets": []any{
						map[string]any{"id": "3p-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 0.70, "reset_at": isoTime(now.Add(72 * time.Hour))},
						map[string]any{"id": "3p-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 0.60, "reset_at": isoTime(now.Add(3 * time.Hour))},
					},
				},
				map[string]any{
					"id":   "argon",
					"name": "Argon models",
					"buckets": []any{
						map[string]any{"id": "gemini-argon-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 0.55, "reset_at": isoTime(now.Add(72 * time.Hour))},
					},
				},
			},
		},
	}
	accounts.Set("multi@example.com", richAcc)
	accounts.Set("fresh@example.com", Account{"email": "fresh@example.com"})
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}

	a := &Application{store: store}
	// Partial statusline push updates only gemini-5h and disables 3p-5h.
	partial := map[string]any{
		"email":     "multi@example.com",
		"plan_tier": "Google AI Pro",
		"quota": map[string]any{
			"gemini-5h": map[string]any{
				"remaining_fraction": 0.35,
				"reset_in_seconds":   int64(7200),
				"disabled":           false,
			},
			"3p-5h": map[string]any{
				"remaining_fraction": 0.0,
				"reset_in_seconds":   int64(7200),
				"disabled":           true,
			},
		},
	}
	_ = a.statuslineFromInput(partial)

	loaded, err := store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	pools := poolViews(loaded.ByEmail["multi@example.com"], now)
	byID := map[string]poolView{}
	for _, pv := range pools {
		byID[pv.id] = pv
	}
	gem, okGem := byID["gemini"]
	if !okGem || !gem.weekly.present || gem.weekly.fraction != 0.80 || !gem.fiveHour.present || gem.fiveHour.fraction != 0.35 {
		t.Fatalf("gemini pool lost weekly or failed 5h update: %+v", gem)
	}
	tp, okTP := byID["third_party"]
	if !okTP || !tp.weekly.present || tp.weekly.fraction != 0.70 || tp.fiveHour.present {
		t.Fatalf("third_party must preserve weekly 0.70 and drop disabled 3p-5h: %+v", tp)
	}
	arg, okArg := byID["argon"]
	if !okArg || !arg.weekly.present || arg.weekly.fraction != 0.55 {
		t.Fatalf("argon pool was wiped by partial statusline push: %+v", arg)
	}

	// Canonical tier mapping on account with no prior snapshot.
	tierCases := []struct {
		planTier string
		wantID   string
		wantPaid bool
	}{
		{"Google AI Pro", "g1-pro-tier", true},
		{"Google AI Ultra", "g1-ultra-tier", true},
		{"Google AI Ultra Lite", "g1-ultra-lite-tier", true},
		{"Free", "free-tier", false},
	}
	for _, tc := range tierCases {
		tier := statuslineSnapshotTier(nil, tc.planTier)
		if tier["id"] != tc.wantID || tier["paid"] != tc.wantPaid {
			t.Fatalf("statuslineSnapshotTier(%q) = %#v, want id=%q paid=%v", tc.planTier, tier, tc.wantID, tc.wantPaid)
		}
	}

	// Empty quota map falls back cleanly to flat fields; underscore custom keys strip _5h.
	if got := a.statuslineFromInput(map[string]any{"email": "fresh@example.com", "remaining_percent": 67, "quota": map[string]any{}}); !strings.Contains(got, "quota 67%") {
		t.Fatalf("empty quota map fallback = %q, want quota 67%%", got)
	}
	gid, _, _, _, win, ok := parseStatuslineQuotaBucketKey("veo_preview_5h", now.Add(time.Hour), now)
	if !ok || gid != "veo_preview" || win != "5h" {
		t.Fatalf("parseStatuslineQuotaBucketKey(veo_preview_5h) = (%q, %q, %v), want (veo_preview, 5h, true)", gid, win, ok)
	}
}

func TestStatuslineResetInSecondsAndUnknownEmailGuard(t *testing.T) {
	dir := t.TempDir()
	paths := Paths{
		ConfigDir:      dir,
		Accounts:       filepath.Join(dir, "accounts.json"),
		AccountsLock:   filepath.Join(dir, ".accounts.lock"),
		QuotaCache:     filepath.Join(dir, "quota-cache.json"),
		QuotaCacheLock: filepath.Join(dir, ".quota-cache.lock"),
	}
	store := NewStore(paths)
	accounts := NewAccounts()
	accounts.Set("saved@example.com", Account{"email": "saved@example.com"})
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}

	a := &Application{store: store}
	// Unknown email must render cleanly without polluting quota-cache.json.
	unknownPayload := map[string]any{
		"email":     "stranger@example.com",
		"plan_tier": "Free",
		"quota": map[string]any{
			"gemini-5h": map[string]any{
				"remaining_fraction": 0.50,
				"reset_in_seconds":   int64(3600),
				"disabled":           false,
			},
		},
	}
	if got := a.statuslineFromInput(unknownPayload); !strings.Contains(got, "quota 50%") {
		t.Fatalf("unknown email render = %q, want quota 50%%", got)
	}
	cache, _ := store.LoadQuotaCache()
	if _, exists := cache.Accounts["stranger@example.com"]; exists {
		t.Fatal("unknown email must not be written into quota-cache.json")
	}

	// Saved email with reset_in_seconds only (no reset_time) persists validly.
	rawJSON := `{"email":"saved@example.com","model":{"id":"gemini-2.5-pro","display_name":"Gemini 2.5 Pro"},"quota":{"gemini-5h":{"remaining_fraction":0.42,"reset_in_seconds":7200,"disabled":false}}}`
	var decoded any
	if err := json.Unmarshal([]byte(rawJSON), &decoded); err != nil {
		t.Fatal(err)
	}
	if got := a.statuslineFromInput(decoded); !strings.Contains(got, "Gemini 2.5 Pro") || !strings.Contains(got, "quota 42%") {
		t.Fatalf("saved email render = %q, want Gemini 2.5 Pro + quota 42%%", got)
	}
	loaded, err := store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	pct, ok := accountFamilyRemainingPct(loaded.ByEmail["saved@example.com"], "gemini")
	if !ok || int(pct+0.5) != 42 {
		t.Fatalf("hydrated saved@example.com pct = (%.2f, %v), want (42, true)", pct, ok)
	}
}
