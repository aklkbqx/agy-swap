package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
)

func TestPolicySettingsPersist(t *testing.T) {
	app, out, _ := newPhaseTestApp(t)
	if err := ensurePrivateDir(app.paths.ConfigDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app.paths.Settings, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	original, err := app.store.LoadSettings()
	if err != nil || !original.History.Enabled || original.Policy.MinRemainingPct != 10 || original.AutoSwap.SwitchOutPct != 5 {
		t.Fatalf("missing keys should retain defaults: %v", err)
	}
	for _, entry := range [][2]string{{"history.enabled", "false"}, {"policy.min_remaining_pct", "0"}, {"auto_swap.switch_out_pct", "0"}, {"notifications.threshold", "0"}} {
		out.Reset()
		code := app.cmdConfig(extendedOptions{}, []string{"set", entry[0], entry[1]})
		saved, err := app.store.LoadSettings()
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 || saved.History.Enabled {
			t.Errorf("%v config rejected or history re-enabled: %s", entry, out.String())
		}
		if entry[0] == "policy.min_remaining_pct" && saved.Policy.MinRemainingPct != 0 || entry[0] == "auto_swap.switch_out_pct" && saved.AutoSwap.SwitchOutPct != 0 {
			t.Errorf("lost %s", entry[0])
		}
	}
	if err := app.appendHistory("audit-test", "fixture@example.invalid", nil); err != nil {
		t.Fatal(err)
	}
	if historyFirstLineFresh(app.paths.History, 1) {
		t.Error("recorded history while disabled")
	}
}

func policyCloudSnapshot(t *testing.T, app *Application, email string, now time.Time, fiveHour map[string]any) map[string]any {
	t.Helper()
	weekly := map[string]any{"bucketId": "gemini-weekly", "remainingFraction": .8, "resetTime": isoTime(now.Add(24 * time.Hour))}
	group := map[string]any{"displayName": "Gemini", "buckets": []any{weekly, fiveHour}}
	resp := map[string]any{
		"buckets":      []any{map[string]any{"model": map[string]any{"modelId": "gemini-4-carbon"}, "remainingFraction": fiveHour["remainingFraction"]}},
		"quotaSummary": map[string]any{"groups": []any{group}},
	}
	memo := quotaProject{unified: true, aicode: true, tierSource: "paid", tierPaid: true, tier: map[string]any{"id": "g1-pro-tier", "name": "Pro"}}
	snap, err := app.quota.buildCloudQuotaSnapshot(Account{}, email, memo, aicodeQuotaSummary(resp), "g1-pro-tier", now, true, false, false, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestPolicyWindows(t *testing.T) {
	app, _, _ := newPhaseTestApp(t)
	now := poolNow

	for _, frac := range []float64{0, .04, 1} {
		snap := policyCloudSnapshot(t, app, "fixture@example.invalid", now, map[string]any{"bucketId": "gemini-5h", "remainingFraction": frac})
		acc := Account{"quota_snapshot": snap}
		pct, ok := snapshotFamilyRemainingPctAt(acc, "gemini", now)
		if !ok || pct != min(80, frac*100) || !quotaHasWindow(quotaGroups(acc), "5h") {
			t.Errorf("5h %v weekly 80 got %v", frac, pct)
		}
		if _, err := normalizeQuotaSnapshot(snap, "fixture@example.invalid"); err != nil {
			t.Error(err)
		}
	}
	acc := poolAccount(poolGroup("gemini", "Gemini", poolBucket("weekly", .8, 96*time.Hour), poolBucket("daily", 0, 12*time.Hour)))
	pct, ok := snapshotFamilyRemainingPctAt(acc, "gemini", now)
	if !ok || pct != 0 {
		t.Errorf("daily exhausted got %v", pct)
	}
	acc = poolAccount(poolGroup("gemini", "Gemini", poolBucket("weekly", .36, 96*time.Hour), poolBucket("5h", .82, 3*time.Hour)))
	item := app.buildCoreAccountJSON(acc, 1, "fixture@example.invalid", "", "", now)
	if item.EarliestResetAt != isoTime(now.Add(3*time.Hour)) {
		t.Errorf("earliest reset %v", item.EarliestResetAt)
	}
}

func TestPolicyScopeAndReadiness(t *testing.T) {
	app, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	mk := func(email string, f float64) Account {
		acc := poolAccount(poolGroup("gemini", "Gemini", poolBucket("weekly", f, time.Hour)))
		acc["email"] = email
		snap := getMap(acc["quota_snapshot"])
		snap["observed_at"] = isoTime(now)
		getMap(getSlice(getMap(getSlice(snap["groups"])[0])["buckets"])[0])["reset_at"] = isoTime(now.Add(72 * time.Hour))
		return acc
	}
	cfg := defaultSettings()
	const primary = "primary@example.invalid"
	const outside = "outside@example.invalid"
	cfg.Profiles["work"] = Profile{Account: primary}
	for _, scenario := range []string{"normal", "protected", "reauth", "future", "cooldown", "postreset"} {
		accs := NewAccounts()
		accs.Set(primary, mk(primary, 0))
		other := mk(outside, .91)
		snap := getMap(other["quota_snapshot"])
		switch scenario {
		case "protected":
			other["protected"] = true
		case "reauth":
			setAccountReauthRequired(other)
		case "future":
			snap["observed_at"] = isoTime(now.Add(48 * time.Hour))
		case "cooldown":
			other["quota_limits"] = map[string]any{"gemini": map[string]any{"family": "gemini", "model": "Gemini", "source": "manual", "observed_at": isoTime(now), "reset_at": isoTime(now.Add(time.Hour))}}
		case "postreset":
			g := getMap(getSlice(snap["groups"])[0])
			b := poolBucket("5h", 0, time.Hour)
			b["reset_at"] = isoTime(now.Add(-time.Minute))
			g["buckets"] = append(getSlice(g["buckets"]), b)
			snap["observed_at"] = isoTime(now.Add(-2 * time.Minute))
		}
		accs.Set(outside, other)
		ranked := rankAccounts(accs, cfg, primary, "work", "gemini", "")
		scoped := scopedEligibleEmails(accs, cfg, "work", "")
		core := app.buildCoreAccountJSON(other, 2, outside, primary, "", now)
		summary := accountSummary(other, false)

		if len(scoped) != 1 || len(ranked) != 1 || ranked[0].Email != primary {
			t.Errorf("%s outside scope %v", scenario, ranked)
		}
		ranked = rankAccounts(accs, cfg, primary, "", "gemini", "")
		for _, r := range ranked {
			if r.Email == outside && r.Ready != (scenario == "normal" || scenario == "postreset") {
				t.Errorf("%s ready=%v", scenario, r.Ready)
			}
		}
		if scenario == "cooldown" && (summary["usable_remaining_pct"] != float64(0) || core.UsableRemainingPct == nil || *core.UsableRemainingPct != 0) {
			t.Errorf("blocked summary=%v", summary)
		}
		if scenario == "reauth" && strings.Contains(core.Status, "Ready") {
			t.Error(core.Status)
		}
		if scenario == "normal" {
			cfg.Profiles["backup"] = Profile{Account: primary, ReserveAccounts: []string{outside}}
			if got := rankAccounts(accs, cfg, primary, "backup", "gemini", ""); len(got) != 2 || got[0].Email != outside {
				t.Errorf("reserve missing %v", got)
			}
			if got := rankAccounts(accs, cfg, primary, "missing", "gemini", ""); len(got) != 0 {
				t.Errorf("unknown profile %v", got)
			}
		}
	}
}

func TestPolicyFallback(t *testing.T) {
	app, _, _ := newPhaseTestApp(t)
	cfg := defaultSettings()
	cfg.AutoSwap.Enabled = true
	now := time.Now().UTC()
	const email = "fallback@example.invalid"
	need := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini"}
	for _, scenario := range []string{"fallback", "disabled", "future", "48h fallback", "verified plan", "cloud missing reset", "5h expired"} {
		buckets := []any{map[string]any{"bucketId": "gemini-high", "remainingFraction": 1.0}}
		if scenario == "disabled" {
			buckets = append(buckets, map[string]any{"bucketId": "gemini-low", "disabled": true, "remainingFraction": 0.0})
		}
		groups, _ := unifiedQuotaGroupsFromSummary(map[string]any{"groups": []any{map[string]any{"buckets": buckets}}})
		snap := map[string]any{"observed_at": isoTime(now), "tier": map[string]any{"id": "standard-tier", "name": "Antigravity", "paid": false, "source": "fallback", "unified": true}, "groups": groups}
		if scenario == "48h fallback" {
			snap["observed_at"] = isoTime(now.Add(-48 * time.Hour))
		}
		if scenario == "future" {
			snap["observed_at"] = isoTime(now.Add(48 * time.Hour))
		}
		if scenario == "cloud missing reset" || scenario == "5h expired" {
			b := map[string]any{"bucketId": "gemini-5h", "remainingFraction": .04}
			if scenario == "5h expired" {
				b["resetTime"] = isoTime(now.Add(-2 * time.Minute))
				b["remainingFraction"] = 0.0
			}
			snap = policyCloudSnapshot(t, app, email, now, b)
			if scenario == "5h expired" {
				snap["observed_at"] = isoTime(now.Add(-3 * time.Minute))
			}
		}
		acc := Account{"email": email, "quota_snapshot": snap}
		accounts := NewAccounts()
		accounts.Set(email, acc)

		if scenario == "disabled" {
			if pct, ok := snapshotFamilyRemainingPctAt(acc, "gemini", now); !ok || pct != 100 {
				t.Errorf("disabled bucket counted %v", pct)
			}
			continue
		}
		if scenario == "future" || scenario == "48h fallback" || scenario == "verified plan" {
			getMap(snap["tier"])["source"] = "paid"
		}
		pool := app.collectAutoSwapCandidates(cfg.AutoSwap, accounts, cfg, "start@example.invalid", "start@example.invalid", "", need, now)
		picker := &Application{}
		pick, _ := picker.pickVerifiedAutoSwapCandidate(t.Context(), cfg.AutoSwap, cfg, accounts, &AutoSwapState{}, &pool, need, now)

		ready := rankAccounts(accounts, cfg, "", "", "gemini", "")[0].Ready
		want := scenario == "5h expired" || scenario == "verified plan"
		if ready != want || (pick != "") != want {
			t.Errorf("%s ready=%v picked=%q", scenario, ready, pick)
		}
	}
}

func TestPolicyRelay(t *testing.T) {
	a, s := horizonApp()
	s.settings = defaultSettings()
	s.settings.AutoSwap.SwitchOutPct = 2
	s.selectedEmail = "sandbox@studio.dev"
	relay := func() string { return stripEscapes(strings.Join(a.tuiHorizonRelayStrip(s, 112), " | ")) }
	if got := relay(); !strings.Contains(got, "Selected account") || !strings.Contains(got, "OFF") {
		t.Error(got)
	}
	delete(s.accounts.ByEmail[s.selectedEmail], "quota_snapshot")
	if got := relay(); !strings.Contains(got, "Quota unavailable") {
		t.Error(got)
	}
	a, s = horizonApp()
	s.settings = defaultSettings()
	s.settings.AutoSwap.Enabled = true
	s.settings.AutoSwap.SwitchOutPct = 2
	if got := relay(); !strings.Contains(got, "≤ 2% quota left") || !strings.Contains(got, "Build Sandbox") {
		t.Error(got)
	}
	s.settings.AutoSwap.SwitchOutPct = 0
	if got := relay(); !strings.Contains(got, "On error only") || strings.Contains(got, "Build Sandbox") {
		t.Error(got)
	}
	s.settings.AutoSwap.SwitchOutPct = 10
	cand := s.accounts.ByEmail["sandbox@studio.dev"]
	getMap(cand["quota_snapshot"])["observed_at"] = isoTime(poolNow.Add(-48 * time.Hour))
	if got := relay(); strings.Contains(got, "Build Sandbox") {
		t.Error(got)
	}
}

func TestPolicyCompact(t *testing.T) {
	for _, scenario := range []string{"Gemini only", "Claude only", "Argon exhausted", "both limited", "both healthy"} {
		a, s := horizonApp()
		acc := s.accounts.ByEmail[s.active]
		gem, third := .8, .9
		switch scenario {
		case "Gemini only":
			third = 0
		case "Claude only":
			gem = 0
		case "both limited":
			gem, third = 0, 0
		}
		groups := []any{poolGroup("gemini", "Gemini", poolBucket("weekly", gem, 72*time.Hour)), poolGroup("third_party", "Claude", poolBucket("5h", third, time.Hour))}
		if scenario == "Argon exhausted" {
			groups = append(groups, poolGroup("argon", "Argon", poolBucket("weekly", 0, 24*time.Hour)))
		}
		getMap(acc["quota_snapshot"])["groups"] = groups

		for _, lang := range []string{"en", "th", "ja", "ko", "zh"} {
			for _, width := range []int{26, 46, 68} {
				row := stripEscapes(a.tuiHorizonCompactRow(s, s.active, lang, width, poolNow))
				if visibleWidth(row) > width {
					t.Errorf("overflow %d %s", width, row)
				}
				if scenario == "both limited" {
					if !strings.Contains(row, "1h") {
						t.Errorf("wait missing %s %s", lang, row)
					}
					continue
				}
				g, c := "Gem", "C/G"
				if width < 28 {
					g = "G"
				} else if width >= 56 {
					g, c = "Gemini", "Claude/GPT"
				}
				if !strings.Contains(row, g+" "+poolPercent(gem)) || !strings.Contains(row, c+" "+poolPercent(third)) {
					t.Errorf("%s %s %d %s", scenario, lang, width, row)
				}
			}
		}
	}
}

func TestPolicyCommitRechecksTarget(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	const chosen = "reserve@example.invalid"
	cfg := defaultSettings()
	cfg.AutoSwap.Enabled = true
	cfg.Profiles["work"] = Profile{Account: chosen}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Bindings = []Binding{{Path: cwd, Profile: "work", Mode: "recommend"}}
	if err := a.store.SaveSettings(cfg); err != nil {
		t.Fatal(err)
	}
	accs := NewAccounts()
	accs.Set(chosen, seedFamilyQuotaAccount(chosen, "g1-pro-tier", "Google AI Pro", 80, 80, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	opts := extendedOptions{}
	if _, ok := a.prepareRunAccounts(t.Context(), &opts, cfg); !ok || opts.Profile != "work" {
		t.Errorf("run lost directory profile %q", opts.Profile)
	}
	orig := autoSwapPaceSleep
	t.Cleanup(func() { autoSwapPaceSleep = orig })
	autoSwapPaceSleep = func(context.Context, time.Duration) {
		current, err := a.store.Load(true)
		if err != nil {
			t.Fatal(err)
		}
		current.ByEmail[chosen]["protected"] = true
		if err := a.store.Save(current); err != nil {
			t.Fatal(err)
		}
	}
	out := a.commitAutoSwapTarget(t.Context(), cfg.AutoSwap, "work", accs, AutoSwapState{}, "primary@example.invalid", chosen, autoSwapNeed{Family: "gemini"}, now, time.Now(), false)
	if out.Swapped || out.Status != "no_candidate" {
		t.Errorf("protected during pacing: %+v", out)
	}
	bridge := &appAgyBridge{app: a}
	if res, err := bridge.Switch(t.Context(), providers.SwapRequest{Account: chosen, Automated: true, NoRestartIDE: true}); err == nil || res.Switched {
		t.Errorf("protected automated switch %+v", res)
	}
}

func TestPolicyDaemonAndResetBoundaries(t *testing.T) {
	now := poolNow
	expired := poolAccount(poolGroup("gemini", "Gemini", poolBucket("daily", .8, -20*time.Second)))
	if _, pct, _ := buildDaemonPoolsForAccount(expired, now); pct != nil {
		t.Errorf("expired daily resurrected: %v", *pct)
	}
	acc := poolAccount(poolGroup("gemini", "Gemini", poolBucket("weekly", .8, 96*time.Hour), poolBucket("daily", 0, time.Hour), poolBucket("monthly", .4, 200*time.Hour)))
	for _, offset := range []time.Duration{-time.Second, 0, quotaResetReboundSlack, quotaResetReboundSlack + time.Second} {
		at := now.Add(time.Hour + offset)
		want := 0.0
		if offset >= quotaResetReboundSlack {
			want = 40
		}
		_, pct, _ := buildDaemonPoolsForAccount(acc, at)
		if pct == nil || *pct != want {
			t.Errorf("offset %s expected %v, got %v", offset, want, pct)
		}
	}
	getMap(acc["quota_snapshot"])["observed_at"] = isoTime(now)
	acc["quota_limits"] = map[string]any{"gemini": map[string]any{"family": "gemini", "model": "Gemini", "source": "manual", "observed_at": isoTime(now.Add(-time.Minute)), "reset_at": isoTime(now.Add(4 * time.Hour))}}
	if _, pct, _ := buildDaemonPoolsForAccount(acc, now.Add(2*time.Hour)); pct == nil || *pct != 0 {
		t.Error("manual cooldown ignored")
	}
}

func TestPolicyZeroProactive(t *testing.T) {
	home := t.TempDir()
	writeTranscriptFixture(t, home, "big", "transcript_full.jsonl", []string{bigContextTurn})
	p := newTestCompactor(home, "big", 4, true)
	p.cfg.SwitchOutPct = 0
	b, _ := newTestBridge(false)
	var swaps atomic.Int32
	sess := compactTestSession(b, &swaps)
	time.Sleep(2 * p.timing.Idle)
	if _, ok := p.eligible(sess); ok {
		t.Error("zero switch-out triggered proactive compact/swap")
	}
}

func TestPolicyQuotaTrust(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	const email = "clock@example.invalid"
	acc := seedFamilyQuotaAccount(email, "g1-pro-tier", "Google AI Pro", 80, 90, now)
	snap := getMap(acc["quota_snapshot"])
	valid := deepCopyMap(snap)
	for _, offset := range []time.Duration{quotaFutureTolerance, quotaFutureTolerance + time.Second, 48 * time.Hour} {
		snap["observed_at"] = isoTime(now.Add(offset))
		if _, ok := candidateQuotaAge(acc, now); ok != (offset <= quotaFutureTolerance) {
			t.Errorf("clock boundary %s", offset)
		}
	}
	apply429Cooldown(acc, "gemini", "gemini", time.Hour, now)
	if reconcileSnapshotLogLimitsAt(acc, now) {
		t.Error("future observation erased 429")
	}
	if got := mergeQuotaSnapshot(snap, valid, email); getString(got, "observed_at") != isoTime(now) {
		t.Error("valid replacement rejected")
	}
	active := poolBucket("5h", .04, time.Hour)
	delete(active, "reset_at")
	acc = poolAccount(poolGroup("gemini", "Gemini", poolBucket("weekly", .8, 96*time.Hour), poolBucket("5h", 0, -time.Minute), active))
	if pct, ok := snapshotFamilyRemainingPctAt(acc, "gemini", poolNow); !ok || pct != 4 {
		t.Errorf("resetless live 5h hidden by expired duplicate: %v", pct)
	}
	summary := map[string]any{"groups": []any{map[string]any{"disabled": true, "buckets": []any{map[string]any{"bucketId": "gemini-high", "window": "weekly", "remainingFraction": .01, "resetTime": isoTime(now.Add(time.Hour))}}}}}
	if groups, _ := unifiedQuotaGroupsFromSummary(summary); len(groups) > 0 {
		t.Error("disabled plan group included")
	}
	if groups, _ := parseQuotaGroups(summary, now, true); len(groups) > 0 {
		t.Error("disabled cloud group included")
	}
}
func TestPolicyRelayWidths(t *testing.T) {
	for _, lang := range []string{"en", "th", "ja", "ko", "zh"} {
		a, s := horizonApp()
		s.settings = defaultSettings()
		s.lang = lang
		acc := s.accounts.ByEmail[s.active]
		acc["name"] = strings.Repeat("X", 150)
		delete(acc, "quota_snapshot")
		result := stripEscapes(strings.Join(a.tuiHorizonRelayStrip(s, 68), " "))
		if !strings.Contains(result, tuiT(lang, "quota_unknown")) || !strings.Contains(result, tuiT(lang, "swap_off")) {
			t.Errorf("%s %s", lang, result)
		}
		setAccountReauthRequired(acc)
		if needs, _ := s.accountNeedsAttention(s.active); !needs {
			t.Error("reauth missing")
		}
	}
}

func TestPolicyHubRoundTrip(t *testing.T) {
	for _, frac := range []float64{0, .04} {
		a, _, _ := newPhaseTestApp(t)
		const email = "usage@example.invalid"
		acc := seedFamilyQuotaAccount(email, "g1-pro-tier", "Google AI Pro", 80, 80, poolNow)
		acc["quota_snapshot"] = policyCloudSnapshot(t, a, email, poolNow, map[string]any{"bucketId": "gemini-5h", "remainingFraction": frac})
		accs := NewAccounts()
		accs.Set(email, acc)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		hub := getMap(poolAccount(poolGroup("gemini", "Gemini", poolBucket("weekly", .8, 24*time.Hour)))["quota_snapshot"])
		hub["tier"] = map[string]any{"id": "g1-pro-tier", "name": "Pro", "source": "paid", "hub": true, "paid": true}
		hub["observed_at"] = isoTime(poolNow.Add(time.Minute))
		for _, complete := range []bool{false, true} {
			want := frac * 100
			if complete {
				want = 63
				g := getMap(getSlice(hub["groups"])[0])
				g["buckets"] = append(getSlice(g["buckets"]), poolBucket("5h", .63, time.Hour))
			}
			if err := a.store.SaveQuotaCache(map[string]QuotaCacheUpdate{email: {Snapshot: hub, HasSnapshot: true}}); err != nil {
				t.Fatal(err)
			}
			loaded, err := a.store.Load(true)
			if err != nil {
				t.Fatal(err)
			}
			pct, ok := snapshotFamilyRemainingPctAt(loaded.ByEmail[email], "gemini", poolNow.Add(time.Minute))
			if !ok || pct != want {
				t.Errorf("complete=%v expected %.0f got %.0f", complete, want, pct)
			}
		}
	}
}

func TestPolicyScopedRefresh(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail=%v", fail), func(t *testing.T) {
			var requests, outsiders atomic.Int32
			now := time.Now().UTC()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.Header.Get("Authorization"), "outsider") {
					outsiders.Add(1)
				}
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary") {
					requests.Add(1)
					if fail {
						http.Error(w, "fixture failure", http.StatusBadRequest)
						return
					}
					fmt.Fprintf(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.85,"resetTime":%q}]}]}`, isoTime(now.Add(time.Hour)))
					return
				}
				fmt.Fprint(w, `{"cloudaicompanionProject":"proj-cli","paidTier":{"id":"g1-pro-tier"}}`)
			}))
			defer srv.Close()
			a, _, _ := newPhaseTestApp(t)
			a.http.cloudAPI = srv.URL + "/v1internal:"
			a.quota = NewQuotaService(a.http, a.store)
			a.quota.SetVault(a.vault)
			cfg := defaultSettings()
			const primary = "primary@example.invalid"
			cfg.Profiles["work"] = Profile{Account: primary}
			cfg.Tags[primary] = []string{"work"}
			accs := NewAccounts()
			for _, name := range []string{"primary", "outsider"} {
				email := name + "@example.invalid"
				acc := seedFamilyQuotaAccount(email, "g1-pro-tier", "Google AI Pro", 91, 91, now)
				acc["token_data"] = sampleTokenWithRefresh(name, "rt-"+name, now.Add(time.Hour))
				seedCachedProject(acc, "proj-cli", "g1-pro-tier", now)
				getMap(acc["quota_snapshot"])["observed_at"] = isoTime(now.Add(48 * time.Hour))
				accs.Set(email, acc)
			}
			if err := a.store.Save(accs); err != nil {
				t.Fatal(err)
			}
			a.verifyTopCandidatesLazy(t.Context(), accs, cfg, "", "work", "gemini", "other", false, false, true)
			if requests.Load() != 0 {
				t.Fatal("tag mismatch refreshed a candidate")
			}
			failures := a.verifyTopCandidatesLazy(t.Context(), accs, cfg, "", "work", "gemini", "work", false, false, true)
			ranked := rankAccounts(accs, cfg, "", "work", "gemini", "work")
			if outsiders.Load() != 0 || requests.Load() == 0 || len(ranked) != 1 || ranked[0].Ready == fail || (failures[primary] != "") != fail {
				t.Errorf("outsiders=%d requests=%d ranked=%+v failures=%v", outsiders.Load(), requests.Load(), ranked, failures)
			}
		})
	}
}

func TestPolicyRestoreChecksCurrentProfile(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	const email = "restore@example.invalid"
	accs := NewAccounts()
	accs.Set(email, seedFamilyQuotaAccount(email, "g1-pro-tier", "Google AI Pro", 60, 60, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	cfg := defaultSettings()
	cfg.Profiles["work"] = Profile{Account: email}
	current := defaultSettings()
	current.Profiles["work"] = Profile{Account: "other@example.invalid"}
	if err := a.store.SaveSettings(current); err != nil {
		t.Fatal(err)
	}
	state := AutoSwapState{LastSwapEmail: email}
	if _, ok := a.tryRestoreLastSwapEmailForSession(t.Context(), cfg, accs, state, "primary@example.invalid", "", "work", autoSwapNeed{Family: "gemini"}, false, now); ok {
		t.Error("restored removed reserve")
	}
	cfg.AutoSwap.ExcludeFreeTier = true
	free := seedFamilyQuotaAccount("free@example.invalid", "free-tier", "Free", 80, 80, now)
	if candidateAccountReady(free, cfg, "gemini", candidateStaleWindow(cfg), now) {
		t.Error("free account allowed despite opt out")
	}
}

func TestPolicyAskNeedsTrustedFallback(t *testing.T) {
	now := time.Now().UTC()
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil
	saveReactiveTestSettings(t, a, func(s *AppSettings) { s.AutoSwap.MinDwellSeconds = 0; s.AutoSwap.ModelPolicy = "ask" })
	const primary = "a@example.invalid"
	const other = "fb@example.invalid"
	accs := NewAccounts()
	accs.Set(primary, withModelCatalog(seedDualFamilyAccount(primary, "g1-ultra-tier", "Google AI Ultra", 0, true, 0, now), []any{"gemini-4-neon"}, nil))
	fallback := withModelCatalog(seedDualFamilyAccount(other, "g1-pro-tier", "Google AI Pro", 85, true, 85, now), []any{"gemini-4-hydrogen-high"}, []any{"gemini-4-neon"})
	getMap(fallback["quota_snapshot"])["observed_at"] = isoTime(now.Add(-48 * time.Hour))
	accs.Set(other, fallback)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(t.Context(), getString(accs.ByEmail[primary], "token_data"), primary)
	settings, _ := a.loadSettings()
	dec := a.evaluateReactiveSwapFeasibilityWithTTY(t.Context(), settings, primary, "", autoSwapNeed{Family: "gemini", Model: "Gemini 4 Neon (XHigh)"}, true, now)
	if dec.Feasible {
		t.Error("stale fallback triggered recovery")
	}
}
