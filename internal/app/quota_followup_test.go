package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestQuotaFollowupMemo(t *testing.T) {
	for _, delta := range []time.Duration{time.Minute, 0, -time.Minute} {
		t.Run(delta.String(), func(t *testing.T) {
			now := poolNow
			const email = "review@example.invalid"
			store := NewStore(testPaths(t))
			first, other := NewQuotaService(NewHTTPService(nil), store), NewQuotaService(NewHTTPService(nil), store)
			first.now = func() time.Time { return now }
			other.now = first.now
			write := func(svc *QuotaService, id string) map[string]any {
				acc := Account{"email": email}
				svc.rememberProject(acc, email, quotaProject{unified: true, aicode: true, tierSource: "paid", tierPaid: true, tier: map[string]any{"id": id, "name": id}})
				return getMap(acc["cloud_project_cache"])
			}
			starter := write(first, "g1-plus-tier")
			now = poolNow.Add(delta)
			pro := write(other, "g1-pro-tier")
			now = poolNow.Add(time.Minute)
			save := func(pc map[string]any) {
				if err := store.SaveQuotaCache(map[string]QuotaCacheUpdate{email: {HasProjectCache: true, CloudProjectCache: pc}}); err != nil {
					t.Fatal(err)
				}
			}
			save(pro)
			cache, err := store.LoadQuotaCache()
			if err != nil {
				t.Fatal(err)
			}
			m, ok := first.rememberedProject(Account{"cloud_project_cache": cache.Accounts[email].CloudProjectCache}, email)
			want := "g1-pro-tier"
			if delta < 0 {
				want = "g1-plus-tier"
			}
			if !ok || getString(m.tier, "id") != want {
				t.Errorf("remembered tier = %v, want %s", m.tier, want)
			}
			if delta > 0 {
				save(starter)
				cache, err = store.LoadQuotaCache()
				if err != nil || getString(getMap(cache.Accounts[email].CloudProjectCache["tier"]), "id") != want {
					t.Errorf("late Starter write replaced Pro: %v", err)
				}
			}
		})
	}
}

func TestQuotaFollowupPaidWindow(t *testing.T) {
	now := poolNow
	resp := map[string]any{"buckets": []any{map[string]any{"model": map[string]any{"modelId": "gemini-4-carbon"}}}, "quotaSummary": map[string]any{"groups": []any{map[string]any{"displayName": "Gemini Models", "buckets": []any{
		map[string]any{"bucketId": "gemini-weekly", "remainingFraction": 0.6, "resetTime": isoTime(now.Add(2 * 24 * time.Hour))},
		map[string]any{"bucketId": "gemini-5h", "remainingFraction": 1.0},
	}}}}}
	svc := NewQuotaService(NewHTTPService(nil), nil)
	tier, source, paid, trial := aicodeTierFromLicenses(map[string]any{"licenses": []any{map[string]any{"userTier": "g1-pro-tier", "tierDisplayName": "Google AI Pro", "paid": true}}})
	memo := quotaProject{unified: true, aicode: true, tierSource: source, tierPaid: paid, tierTrial: trial, tier: tier}
	snap, err := svc.buildCloudQuotaSnapshot(Account{}, "review@example.invalid", memo, aicodeQuotaSummary(resp), "g1-pro-tier", now, true, false, false, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	acc := Account{"quota_snapshot": snap}
	if !resolveAccountTier(acc).Paid || !quotaHasWindow(quotaGroups(acc), "5h") {
		t.Errorf("license paid=%t, 5h sent=100%%, 5h kept=%t, paid shown=%t", paid, quotaHasWindow(quotaGroups(acc), "5h"), resolveAccountTier(acc).Paid)
	}

	hub := getMap(poolAccount(poolGroup(poolGemini, "Gemini", poolBucket("weekly", .6, 24*time.Hour)))["quota_snapshot"])
	hub["tier"] = map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "hub": true, "source": "current"}
	hub["observed_at"] = isoTime(now.Add(time.Minute))
	acc["quota_snapshot"] = mergeQuotaSnapshot(snap, hub, "review@example.invalid")
	if !resolveAccountTier(acc).Paid {
		t.Error("usage-only Hub refresh revoked paid license")
	}
	acc["paid_override"] = "unpaid"
	if resolveAccountTier(acc).Paid {
		t.Error("manual unpaid override ignored")
	}
}

func TestQuotaFollowupPartialHub(t *testing.T) {
	email := "review@example.invalid"
	verified := poolAccount(poolGroup(poolGemini, "Gemini", poolBucket("weekly", .8, 24*time.Hour), poolBucket("5h", .04, time.Hour)))
	getMap(verified["quota_snapshot"])["tier"] = map[string]any{"aicode": true, "id": "g1-pro-tier", "name": "Google AI Pro", "paid": true}
	hub := getMap(poolAccount(poolGroup(poolGemini, "Gemini", poolBucket("weekly", .8, 24*time.Hour)))["quota_snapshot"])
	hub["tier"] = map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "source": "paid", "hub": true, "paid": true}
	hub["observed_at"] = isoTime(poolNow.Add(time.Minute))
	if _, err := normalizeQuotaSnapshot(verified["quota_snapshot"], email); err != nil {
		t.Fatal(err)
	}
	if _, err := normalizeQuotaSnapshot(hub, email); err != nil {
		t.Fatal(err)
	}

	p := newProactiveQuotaPoller("fake", time.Minute, func(context.Context, string, string) (map[string]any, bool) { return hub, true }, func(string, string) (float64, bool) { return 4, true })
	p.now = func() time.Time { return poolNow.Add(time.Minute) }
	p.storeAccount = func(string) (Account, bool) { return verified, true }
	if pct, ok := p.remainingPct(context.Background(), email, "gemini"); !ok || pct != 4 {
		t.Errorf("partial Hub = %.1f%%, want 4%%", pct)
	}
	if snap, ok := p.snapshot(context.Background(), email); ok && !quotaHasWindow(getSlice(snap["groups"]), "5h") {
		t.Error("same-account selection lost 5h")
	}
	previous := getMap(verified["quota_snapshot"])
	merged := mergeQuotaSnapshot(previous, hub, email)
	if !quotaHasWindow(getSlice(merged["groups"]), "5h") {
		t.Error("cache lost 5h")
	}
	other := deepCopyMap(hub)
	other["groups"] = append(getSlice(other["groups"]), poolGroup("3p", "Claude", poolBucket("5h", .6, time.Hour)))
	if got := mergeQuotaSnapshot(previous, other, email); getString(got, "observed_at") != getString(previous, "observed_at") {
		t.Error("3p window substituted for Gemini")
	}
	complete := deepCopyMap(hub)
	g := getMap(getSlice(complete["groups"])[0])
	g["buckets"] = append(getSlice(g["buckets"]), poolBucket("5h", .63, time.Hour))
	expired := deepCopyMap(hub)
	expired["observed_at"] = isoTime(poolNow.Add(2 * time.Hour))
	changed := deepCopyMap(hub)
	changed["tier"] = map[string]any{"id": "g1-plus-tier", "name": "Starter", "aicode": true}
	for label, snap := range map[string]map[string]any{"complete": complete, "expired": expired, "new license": changed} {
		if got := mergeQuotaSnapshot(previous, snap, email); getString(got, "observed_at") != getString(snap, "observed_at") {
			t.Errorf("%s was rejected", label)
		}
	}
}

func TestQuotaFollowupReset(t *testing.T) {
	group, synth := thirdPartyGroupFromModels(map[string]any{"models": map[string]any{"claude-opus-5-5": map[string]any{}}}, poolNow, poolNow)
	if !synth {
		t.Fatal("not synthesized")
	}
	b := getMap(getSlice(group["buckets"])[0])
	if !strings.Contains(formatQuotaBar(b, palette{}, poolNow, 8), "est.") {
		t.Errorf("unmarked synthetic reset: %s", formatQuotaBar(b, palette{}, poolNow, 8))
	}
	app, _, _ := newTestCoreJSONApp(t)
	item := app.buildCoreAccountJSON(poolAccount(group), 1, "review@example.invalid", "", "", poolNow)
	if len(item.Pools) != 1 || item.Pools[0]["reset_estimated"] != true || item.EarliestResetAt != "" {
		t.Errorf("ambiguous reset in JSON: %v %s", item.Pools, item.EarliestResetAt)
	}
	if compact := formatQuotaBarResponsive(b, palette{}, poolNow, 8, 26); strings.Contains(compact, " · ") && !strings.Contains(compact, "~") {
		t.Errorf("narrow estimate: %s", compact)
	}
	if !strings.Contains(formatQuotaBarResponsive(b, palette{}, poolNow, 8, 90), "est.") {
		t.Errorf("compact loses estimate: %s", formatQuotaBarResponsive(b, palette{}, poolNow, 8, 90))
	}
}

func TestQuotaFollowupUnifiedAuth(t *testing.T) {
	for _, method := range []string{"unified", "unknown", "gcp", "wif"} {
		d := map[string]any{"auth_method": method}
		if canUseAICode(oauthAuthMethod(d), oauthClientKind(oauthClientID(d))) {
			t.Errorf("unexpected AICode access for %s", method)
		}
	}
}

func TestQuotaFollowupForcedLicenseReload(t *testing.T) {
	const email = "plan@example.invalid"
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			fmt.Fprint(w, `{"allowedTiers":[{"id":"standard-tier"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchLicenses"):
			if calls.Add(1) == 1 {
				fmt.Fprint(w, `{"licenses":[{"userTier":"g1-pro-tier","tierDisplayName":"Google AI Pro","paid":true}]}`)
			} else {
				fmt.Fprint(w, `{"licenses":[{"userTier":"g1-plus-tier","tierDisplayName":"Antigravity Starter Quota","paid":false}]}`)
			}
		case strings.HasSuffix(r.URL.Path, "fetchQuotaStatus"):
			fmt.Fprintf(w, `{"quotaSummary":{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","remainingFraction":0.3641,"resetTime":%q},{"bucketId":"gemini-5h","remainingFraction":0.823,"resetTime":%q}]}]}}`, isoTime(poolNow.Add(6*24*time.Hour)), isoTime(poolNow.Add(time.Hour)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	now := poolNow
	store := NewStore(testPaths(t))
	newService := func() *QuotaService {
		h := NewHTTPService(nil)
		h.cloudAPI = srv.URL + "/v1internal:"
		h.aicodeAPI = srv.URL + "/v1alpha:"
		q := NewQuotaService(h, store)
		q.now = func() time.Time { return now }
		return q
	}
	first, other := newService(), newService()
	accs := NewAccounts()
	acc := Account{"email": email, "token_data": `{"unified":true,"auth_method":"consumer","id_token_email":"plan@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`}
	first.rememberProject(acc, email, quotaProject{unified: true, aicode: true, tierSource: "paid", tier: map[string]any{"id": "g1-plus-tier", "name": "Antigravity Starter Quota"}})
	accs.Set(email, acc)
	if err := store.Save(accs); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"g1-pro-tier", "g1-plus-tier"} {
		now = now.Add(time.Minute)
		if errs := other.RefreshForceProject(context.Background(), accs, nil); len(errs) > 0 {
			t.Fatal(errs)
		}
		loaded, err := store.Load(true)
		if err != nil {
			t.Fatal(err)
		}
		reloaded, _ := loaded.Get(email)
		snap, err := first.Fetch(context.Background(), reloaded)
		if err != nil || getString(getMap(snap["tier"]), "id") != want {
			t.Fatalf("after force refresh: tier %v, want %s, error %v", snap["tier"], want, err)
		}
	}
	if calls.Load() != 2 {
		t.Errorf("expected two forced license checks, got %d", calls.Load())
	}
}

func TestQuotaFollowupLateWrite(t *testing.T) {
	const email = "plan@example.invalid"
	snap := getMap(poolAccount(poolGroup(poolGemini, "Gemini", poolBucket("weekly", .3641, 24*time.Hour), poolBucket("5h", .823, time.Hour)))["quota_snapshot"])
	snap["tier"] = map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra", "aicode": true, "unified": true, "paid": true}
	pc := map[string]any{"tier": snap["tier"], "aicode": true, "unified": true, "tier_source": "paid", "cached_at": isoTime(poolNow)}
	existing := QuotaCacheEntry{QuotaSnapshot: snap, CloudProjectCache: pc}
	for _, tc := range []struct {
		name          string
		legacy, clear bool
	}{{"old license", false, false}, {"old downgrade", false, true}, {"v3.2.1 flat cache", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			incoming, project := deepCopyMap(snap), deepCopyMap(pc)
			incoming["observed_at"] = isoTime(poolNow.Add(time.Minute))
			project["cached_at"] = isoTime(poolNow.Add(-time.Minute))
			incoming["tier"] = map[string]any{"id": "g1-plus-tier", "name": "Starter", "aicode": true, "unified": true}
			if tc.legacy || tc.clear {
				incoming["tier"] = map[string]any{"id": "standard-tier", "name": "Antigravity", "source": "current"}
				incoming["groups"] = []any{poolGroup(poolGemini, "Gemini", map[string]any{"id": "plan", "name": "Plan", "window": "plan", "remaining_fraction": 1.0})}
				delete(project, "aicode")
				project["tier_source"] = "current"
				if tc.legacy {
					project["cached_at"] = incoming["observed_at"]
				}
			}
			project["tier"] = incoming["tier"]
			got := mergeQuotaCacheEntry(existing, email, QuotaCacheUpdate{HasSnapshot: true, Snapshot: incoming, HasProjectCache: true, CloudProjectCache: project, ClearProjectCache: tc.clear}, poolNow.Add(time.Minute))
			if getString(getMap(got.QuotaSnapshot["tier"]), "id") != "g1-ultra-tier" || getString(getMap(got.CloudProjectCache["tier"]), "id") != "g1-ultra-tier" {
				t.Errorf("older client replaced verified license or snapshot: %v / %v", got.QuotaSnapshot["tier"], got.CloudProjectCache["tier"])
			}
		})
	}
}

func TestQuotaFollowupEstimatedResetConsumers(t *testing.T) {
	b := poolBucket("5h", 1, 5*time.Hour)
	b["reset_estimated"] = true
	acc := poolAccount(poolGroup(poolGemini, "Gemini", b))
	merged := mergeStatuslineGroupsWithExisting(acc, nil, nil, poolNow)
	if getMap(getSlice(getMap(merged[0])["buckets"])[0])["reset_estimated"] != true {
		t.Error("statusline lost estimate marker")
	}
	if accountHadPoolResetSince(acc, "gemini", poolNow.Add(-time.Minute), poolNow.Add(time.Minute)) {
		t.Error("estimate bypassed swap guard")
	}
	if _, ok := nextQuotaReset(acc, poolNow); ok {
		t.Error("estimated reset scheduled as verified")
	}
	if pools := buildDaemonPoolsFromGroups(merged); len(pools) != 1 || pools[0].ResetAt != "" {
		t.Error("daemon reports estimated reset as real")
	}
	app, _, _ := newTestCoreJSONApp(t)
	state := app.loadNotificationState()
	const email = "estimate@example.invalid"
	out := app.watchAccountSummary(email, acc, AppSettings{}, extendedOptions{}, "", &state, poolNow)
	if _, ok := out["reset_at"]; ok {
		t.Errorf("watch reset: %v", out["reset_at"])
	}
	acc["email"] = email
	accounts, err := app.store.Load(true)
	if err != nil {
		t.Fatal(err)
	}
	accounts.Set(email, acc)
	if saveErr := app.store.Save(accounts); saveErr != nil {
		t.Fatal(saveErr)
	}
	metrics, err := app.metricsSnapshot(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range metrics["accounts"].([]map[string]any) {
		if got := item["reset_5h"]; item["email"] == email && got != nil {
			t.Errorf("metrics reset: %v", got)
		}
	}
	confirmed := poolAccount(poolGroup(poolGemini, "Gemini", poolBucket("5h", 1, 5*time.Hour)))
	if reset, ok := nextQuotaReset(confirmed, poolNow); !ok || !reset.Equal(poolNow.Add(5*time.Hour)) {
		t.Error("confirmed reset unavailable")
	}
}

func TestQuotaFollowupMixedAudience(t *testing.T) {
	for _, aud := range [][]string{{defaultOAuthClientID, wifOAuthClientID}, {wifOAuthClientID, defaultOAuthClientID}} {
		claims, _ := json.Marshal(map[string]any{"aud": aud})
		data := map[string]any{"auth_method": "consumer", "id_token": "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig"}
		if oauthAuthMethod(data) != "wif" {
			t.Error("WIF audience lost priority")
		}
	}
}

func TestQuotaFollowupLicenseInvalidation(t *testing.T) {
	const email = "license@example.invalid"
	store := NewStore(testPaths(t))
	svc := NewQuotaService(NewHTTPService(nil), store)
	svc.now = func() time.Time { return poolNow }
	acc := poolAccount(poolGroup(poolGemini, "Gemini", poolBucket("5h", .04, time.Hour)))
	acc["email"] = email
	tier := map[string]any{"id": "g1-pro-tier", "name": "Pro", "aicode": true, "paid": true}
	getMap(acc["quota_snapshot"])["tier"] = tier
	svc.rememberProject(acc, email, quotaProject{unified: true, aicode: true, tierSource: "paid", tierPaid: true, tier: tier})
	accounts := NewAccounts()
	accounts.Set(email, acc)
	if err := store.Save(accounts); err != nil {
		t.Fatal(err)
	}
	load := func() *Accounts {
		loaded, err := store.Load(true)
		if err != nil {
			t.Fatal(err)
		}
		return loaded
	}
	if err := store.SaveQuotaCache(map[string]QuotaCacheUpdate{email: {ClearProjectCache: true}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.rememberedProject(load().ByEmail[email], email); ok {
		t.Error("cleared license reused from memory")
	}
	if err := store.SaveQuotaCache(map[string]QuotaCacheUpdate{email: {HasProjectCache: true, CloudProjectCache: getMap(acc["cloud_project_cache"])}}); err != nil {
		t.Fatal(err)
	}
	loaded := load()
	changed := loaded.ByEmail[email]
	later := isoTime(poolNow.Add(time.Minute))
	fallback := map[string]any{"id": "standard-tier", "name": "Antigravity", "source": "fallback", "unified": true}
	changed["cloud_project_cache"] = map[string]any{"tier": fallback, "tier_source": "fallback", "unified": true, "aicode": false, "cached_at": later}
	changed["quota_snapshot"] = map[string]any{"tier": fallback, "observed_at": later, "groups": []any{poolGroup(poolGemini, "Gemini", poolBucket("plan", 1, time.Hour))}}
	if err := store.Save(loaded); err != nil {
		t.Fatal(err)
	}
	if accountHasVerifiedAICode(load().ByEmail[email]) {
		t.Error("re-login downgrade rejected")
	}
}

func TestQuotaFollowupConcurrentHub(t *testing.T) {
	old := getMap(poolAccount(poolGroup(poolGemini, "Gemini", poolBucket("weekly", .9, time.Hour)))["quota_snapshot"])
	old["tier"] = map[string]any{"id": "g1-plus-tier", "name": "Starter", "aicode": true, "hub": true}
	old["observed_at"] = isoTime(poolNow.Add(time.Second))
	next := deepCopyMap(old)
	next["tier"] = map[string]any{"id": "g1-pro-tier", "name": "Pro", "aicode": true}
	next["observed_at"] = isoTime(poolNow)
	entry := QuotaCacheEntry{QuotaSnapshot: old, CloudProjectCache: map[string]any{"tier": old["tier"], "aicode": true, "cached_at": isoTime(poolNow.Add(-time.Minute))}}
	upd := QuotaCacheUpdate{HasSnapshot: true, Snapshot: next, HasProjectCache: true, CloudProjectCache: map[string]any{"tier": next["tier"], "aicode": true, "cached_at": isoTime(poolNow.Add(2 * time.Second))}}
	got := mergeQuotaCacheEntry(entry, "license@example.invalid", upd, poolNow.Add(3*time.Second))
	if getString(getMap(got.QuotaSnapshot["tier"]), "id") != "g1-pro-tier" {
		t.Error("concurrent Hub left old tier under new license")
	}
}

func TestQuotaFollowupSameAccountOptions(t *testing.T) {
	now := poolNow
	response := map[string]any{
		"buckets": []any{
			map[string]any{"model": map[string]any{"modelId": "claude-opus-5-5"}, "remainingFraction": .7},
			map[string]any{"model": map[string]any{"modelId": "gpt-5-disabled"}, "remainingFraction": 1.0},
			map[string]any{"model": map[string]any{"modelId": "gpt-5"}, "disabled": true, "remainingFraction": 1.0},
			map[string]any{"model": map[string]any{"modelId": "claude-haiku-4"}, "remainingFraction": 0.0},
		},
		"quotaSummary": map[string]any{"groups": []any{
			map[string]any{"displayName": "Gemini", "buckets": []any{map[string]any{"bucketId": "gemini-5h", "remainingFraction": .04, "resetTime": isoTime(now.Add(time.Hour))}}},
			map[string]any{"displayName": "Claude and GPT", "buckets": []any{map[string]any{"bucketId": "3p-weekly", "remainingFraction": .7, "resetTime": isoTime(now.Add(24 * time.Hour))}}},
		}},
	}
	svc := NewQuotaService(NewHTTPService(nil), nil)
	memo := quotaProject{unified: true, aicode: true, tierSource: "paid", tierPaid: true, tier: map[string]any{"id": "g1-pro-tier", "name": "Pro"}}
	snap, err := svc.buildCloudQuotaSnapshot(Account{}, "models@example.invalid", memo, aicodeQuotaSummary(response), "g1-pro-tier", now, true, false, false, false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	acc := Account{"quota_snapshot": snap}
	opts, ok := collectSameAccountModelOptions(acc, AutoSwapConfig{SwitchOutPct: 10}, "gemini", now)
	if !ok || len(opts) != 1 || opts[0].ModelID != "claude-opus-5-5" {
		t.Errorf("unexpected model options %v", opts)
	}

	const email = "models@example.invalid"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "fetchQuotaStatus"):
			_ = json.NewEncoder(w).Encode(response)
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "fetchLicenses"):
			fmt.Fprint(w, `{"licenses":[{"userTier":"g1-pro-tier","tierDisplayName":"Google AI Pro","paid":true}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	app, _, _ := newPhaseTestApp(t)
	app.http.cloudAPI = srv.URL + "/v1internal:"
	app.http.aicodeAPI = srv.URL + "/v1alpha:"
	app.quota.now = func() time.Time { return now.Add(time.Second) }
	accounts := NewAccounts()
	prior := poolAccount(poolGroup(poolGemini, "Gemini", poolBucket("weekly", .8, time.Hour)), poolGroup(poolThirdParty, "Claude", poolBucket("weekly", .7, 24*time.Hour)))
	prior["email"] = email
	prior["token_data"] = `{"unified":true,"auth_method":"consumer","id_token_email":"models@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`
	getMap(prior["quota_snapshot"])["tier"] = snap["tier"]
	accounts.Set(email, prior)
	if saveErr := app.store.Save(accounts); saveErr != nil {
		t.Fatal(saveErr)
	}
	hub := deepCopyMap(getMap(prior["quota_snapshot"]))
	getMap(hub["tier"])["hub"] = true
	settings := defaultSettings()
	settings.AutoSwap.SameAccountModelPolicy = "ask"
	summary, ready := app.prepareSameAccountCrossPoolSummary(context.Background(), accounts, settings, email, autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini"}, hub, now)
	if !ready || summary.FailingPct != 4 || len(summary.Options) != 1 || summary.Options[0].ModelID != "claude-opus-5-5" {
		t.Errorf("after cloud refresh ready=%v, failure pct=%v, options=%v", ready, summary.FailingPct, summary.Options)
	}
}
