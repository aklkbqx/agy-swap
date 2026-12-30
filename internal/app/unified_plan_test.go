package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestUnifiedQuotaGroupsFromSummaryFoldsPools(t *testing.T) {
	summary := map[string]any{
		"groups": []any{
			map[string]any{
				"displayName": "All Models",
				"buckets": []any{
					map[string]any{"bucketId": "gemini-4-carbon-high", "displayName": "Gemini 4 Carbon (High)", "remainingFraction": 0.8},
					map[string]any{"bucketId": "gemini-4-neon-low", "displayName": "Gemini 4 Neon (Low)", "remainingFraction": 0.4},
					map[string]any{"bucketId": "claude-opus-5-5-high", "displayName": "Claude Opus 5.5 (High)"},
					map[string]any{"bucketId": "claude-sonnet-5-5-low", "displayName": "Claude Sonnet 5.5 (Low)", "remainingFraction": 0.5},
					map[string]any{"bucketId": "gemini-4-argon-high", "displayName": "Gemini 4 Argon (High)", "remainingFraction": 1},
				},
			},
		},
	}
	groups, _ := unifiedQuotaGroupsFromSummary(summary)
	if len(groups) != 3 {
		t.Fatalf("want 3 pool groups, got %d: %#v", len(groups), groups)
	}
	now := time.Now().UTC()
	snap, err := normalizeQuotaSnapshot(map[string]any{
		"observed_at": isoTime(now),
		"tier":        map[string]any{"id": "standard-tier", "name": "Antigravity"},
		"groups":      groups,
	}, "user@example.com")
	if err != nil {
		t.Fatalf("normalizeQuotaSnapshot: %v", err)
	}
	acc := Account{"email": "user@example.com", "quota_snapshot": snap}
	views := poolViews(acc, now)
	if len(views) != 3 {
		t.Fatalf("want 3 pool views, got %d", len(views))
	}
	byID := map[string]poolView{}
	for _, v := range views {
		byID[v.id] = v
	}
	if g := byID[poolGemini]; g.limiting.fraction != 0.4 || !g.other.present || g.weekly.present {
		t.Fatalf("gemini view = %#v", g)
	}
	if g := byID[poolThirdParty]; g.limiting.fraction != 0 {
		t.Fatalf("third_party should take missing remainingFraction as exhausted: %#v", g)
	}
	if g := byID[poolArgon]; g.limiting.fraction != 1 {
		t.Fatalf("argon view = %#v", g)
	}
	// Renderers must not panic and should name the plan window.
	now2 := now
	p := palette{}
	for _, v := range views {
		out := strings.Join(tuiPoolPanelLines(p, v, now2, 60, digitsThree), "\n")
		if v.id == poolGemini && !strings.Contains(out, "Plan") {
			t.Fatalf("panel missing Plan row:\n%s", out)
		}
		_ = strings.Join(tuiPoolInlineLines(p, v, now2, 60), "\n")
		_ = strings.Join(tuiPoolCompactLines(p, v, now2, 60), "\n")
		_ = renderHorizonBayColumn(p, "en", v, 44, false, "", "", "", now2)
	}
	rows := renderCompactBayPoolRows(p, "en", views, 40, 8, now2)
	if len(rows) == 0 {
		t.Fatalf("compact rows empty")
	}
}

func TestUnifiedFallbackTierDisplayAndOverride(t *testing.T) {
	now := time.Now().UTC()
	// 1. unifiedQuotaProject without paidTier/currentTier marks source="fallback" and unified=true.
	memo := unifiedQuotaProject(map[string]any{
		"allowedTiers": []any{map[string]any{"id": "standard-tier", "name": "Antigravity"}},
	}, now)
	if !memo.unified || memo.tierSource != "fallback" || memo.tierPaid {
		t.Fatalf("unifiedQuotaProject fallback = %+v, want unified=true tierSource=fallback tierPaid=false", memo)
	}
	// When loadCodeAssist DOES supply paidTier, keep its real source and paid bit.
	memoPaid := unifiedQuotaProject(map[string]any{
		"paidTier": map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro"},
	}, now)
	if !memoPaid.unified || memoPaid.tierSource != "paid" || !memoPaid.tierPaid {
		t.Fatalf("unifiedQuotaProject paid = %+v, want unified=true tierSource=paid tierPaid=true", memoPaid)
	}

	// 2. normalizeSnapshotTier preserves source="fallback" and unified=true.
	snap, err := normalizeQuotaSnapshot(map[string]any{
		"observed_at": isoTime(now),
		"tier":        map[string]any{"id": "standard-tier", "name": "Antigravity", "paid": false, "source": "fallback", "unified": true},
		"groups":      []any{poolGroup("gemini", "Gemini models", poolBucket("plan", 1, 0))},
	}, "u@example.invalid")
	if err != nil {
		t.Fatalf("normalizeQuotaSnapshot: %v", err)
	}
	tierMap := getMap(snap["tier"])
	if getString(tierMap, "source") != "fallback" || tierMap["unified"] != true {
		t.Fatalf("normalized tier = %#v, want source=fallback unified=true", tierMap)
	}

	// 3. New fallback snapshot and legacy cached unified fallback both display as unified (not non-paid).
	newAcc := Account{"email": "u@example.invalid", "name": "Unified User", "quota_snapshot": snap}
	legacyCachedAcc := Account{
		"email": "u2@example.invalid",
		"name":  "Legacy Cached Unified",
		"cloud_project_cache": map[string]any{
			"project_id":  "",
			"unified":     true,
			"tier":        map[string]any{"id": "standard-tier", "name": "Antigravity"},
			"tier_source": "current",
			"paid":        false,
			"cached_at":   isoTime(now),
		},
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now),
			"tier":        map[string]any{"id": "standard-tier", "name": "Antigravity", "paid": false, "source": "current"},
			"groups":      []any{poolGroup("gemini", "Gemini models", poolBucket("plan", 1, 0))},
		},
	}
	for _, tc := range []struct {
		name string
		acc  Account
	}{
		{"new fallback", newAcc},
		{"legacy cached", legacyCachedAcc},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := resolveAccountTier(tc.acc)
			if !info.Unified || !info.UnifiedFallback || info.Paid {
				t.Fatalf("resolveAccountTier = %+v, want Unified=true UnifiedFallback=true Paid=false", info)
			}
			badge := tierBadge(tc.acc, palette{})
			if !strings.Contains(badge, "unified") || strings.Contains(badge, "non-paid") {
				t.Fatalf("tierBadge = %q, want unified without non-paid", badge)
			}
			full := accountTierFullLabel(tc.acc)
			if !strings.Contains(full, "unified") || strings.Contains(full, "non-paid") {
				t.Fatalf("accountTierFullLabel = %q, want unified without non-paid", full)
			}
			grp := accountTierGroupFor(tc.acc)
			if grp.Key != "other-unified" || grp.TUILabel != "UNIFIED" || grp.CLILabel != "Unified (tier unverified)" {
				t.Fatalf("accountTierGroupFor = %+v, want other-unified / UNIFIED / Unified (tier unverified)", grp)
			}
		})
	}

	// 4. Legacy non-unified currentTier stays non-paid / Other (non-paid).
	nonUnified := tierSnapshotAccount("n@example.invalid", "NonUnified", "standard-tier", "Standard", "current", false, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 1, 24*time.Hour)))
	if info := resolveAccountTier(nonUnified); info.UnifiedFallback {
		t.Fatalf("legacy non-unified should not set UnifiedFallback: %+v", info)
	}
	if grp := accountTierGroupFor(nonUnified); grp.Key != "other-unpaid" {
		t.Fatalf("legacy non-unified group = %+v, want other-unpaid", grp)
	}

	// 5. Explicit paid_override="paid" promotes unified fallback out of unverified display.
	overridden := copyAccount(newAcc)
	overridden["paid_override"] = "paid"
	if info := resolveAccountTier(overridden); !info.Paid || info.UnifiedFallback {
		t.Fatalf("paid_override unified = %+v, want Paid=true UnifiedFallback=false", info)
	}
}

func TestLimitsRefreshForceClearsProjectCacheAndPrintsUnifiedNote(t *testing.T) {
	var loadCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			loadCalls.Add(1)
			fmt.Fprint(w, `{"allowedTiers":[{"id":"standard-tier","name":"Antigravity"}]}`)
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			fmt.Fprint(w, `{"groups":[{"displayName":"All","buckets":[{"bucketId":"gemini-4-carbon-medium","displayName":"Gemini 4 Carbon (Medium)","remainingFraction":1}]}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
			fmt.Fprint(w, `{"models":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := newCLIFixture(t)
	f.a.http.oauthURL = srv.URL + "/oauth"
	f.a.http.cloudAPI = srv.URL + "/v1internal:"
	f.a.quota = NewQuotaService(f.a.http, f.a.store)
	f.a.quota.vault = f.a.vault
	var outBuf, errBuf bytes.Buffer
	f.a.Out = &outBuf
	f.a.Err = &errBuf

	now := time.Now().UTC()
	rawToken := `{"unified":true,"id_token_email":"uni@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`
	acc := Account{
		"email":      "uni@example.invalid",
		"name":       "Unified",
		"token_data": rawToken,
		"cloud_project_cache": map[string]any{
			"project_id":  "",
			"unified":     true,
			"tier":        map[string]any{"id": "standard-tier", "name": "Antigravity"},
			"tier_source": "current",
			"paid":        false,
			"cached_at":   isoTime(now),
		},
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now),
			"tier":        map[string]any{"id": "standard-tier", "name": "Antigravity", "paid": false, "source": "current"},
			"groups":      []any{poolGroup("gemini", "Gemini models", poolBucket("plan", 1, 0))},
		},
	}
	accs, err := f.a.store.Load(true)
	if err != nil {
		t.Fatal(err)
	}
	accs.Set("uni@example.invalid", acc)
	if err := f.a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(f.a.paths.OAuthToken, []byte(rawToken), 0600); err != nil {
		t.Fatal(err)
	}

	// Regular `limits --refresh` reuses the fresh cloud_project_cache.
	outBuf.Reset()
	errBuf.Reset()
	if code := f.a.Run(context.Background(), []string{"limits", "--refresh"}); code != 0 {
		t.Fatalf("limits --refresh failed: %d err=%s", code, errBuf.String())
	}
	if got := loadCalls.Load(); got != 0 {
		t.Fatalf("limits --refresh should reuse cloud_project_cache, loadCodeAssist calls = %d, want 0", got)
	}

	// `limits --refresh --force` clears cloud_project_cache and re-calls loadCodeAssist.
	outBuf.Reset()
	errBuf.Reset()
	if code := f.a.Run(context.Background(), []string{"limits", "--refresh", "--force"}); code != 0 {
		t.Fatalf("limits --refresh --force failed: %d err=%s", code, errBuf.String())
	}
	if got := loadCalls.Load(); got != 1 {
		t.Fatalf("limits --refresh --force should re-call loadCodeAssist once, got %d", got)
	}
	out := outBuf.String()
	for _, want := range []string{"Unified (tier unverified)", "Antigravity · unified", "one.google.com"} {
		if !strings.Contains(out, want) {
			t.Fatalf("limits --refresh --force output missing %q:\n%s", want, out)
		}
	}

	// JSON output exposes additive unified + tier_unverified fields.
	outBuf.Reset()
	errBuf.Reset()
	if code := f.a.Run(context.Background(), []string{"status", "--json"}); code != 0 {
		t.Fatalf("status --json failed: %d err=%s", code, errBuf.String())
	}
	jsonOut := outBuf.String()
	for _, want := range []string{`"unified":true`, `"tier_unverified":true`} {
		if !strings.Contains(jsonOut, want) {
			t.Fatalf("status --json missing %s:\n%s", want, jsonOut)
		}
	}

	// Human status output shows unified note.
	outBuf.Reset()
	errBuf.Reset()
	if code := f.a.Run(context.Background(), []string{"status"}); code != 0 {
		t.Fatalf("status failed: %d err=%s", code, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "one.google.com") {
		t.Fatalf("status output missing unified plan note:\n%s", outBuf.String())
	}
}

func TestUnifiedAICodeProAndPlusQuotaParsing(t *testing.T) {
	now := time.Now().UTC()
	var mode atomic.Value
	mode.Store("pro")
	var ccpaModelsCalls atomic.Int32
	var aicodeLicensesCalls atomic.Int32
	var aicodeQuotaCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			fmt.Fprint(w, `{"allowedTiers":[{"id":"standard-tier","name":"Antigravity","isDefault":true}],"ineligibleTiers":[{"tierId":"free-tier","reasonCode":"GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
			ccpaModelsCalls.Add(1)
			fmt.Fprint(w, `{"models":{"claude-opus-5-5-max":{},"gemini-4-argon-high":{}}}`)
		case strings.HasSuffix(r.URL.Path, "fetchLicenses"):
			aicodeLicensesCalls.Add(1)
			if r.Method != http.MethodGet {
				t.Errorf("fetchLicenses method = %s, want GET", r.Method)
			}
			if mode.Load() == "pro" {
				fmt.Fprint(w, `{"licenses":[{"userTier":"g1-pro-tier","tierDisplayName":"Google AI Pro","upgradeSubscription":{"buttonText":"Upgrade","text":"Upgrade to Ultra","url":"https://antigravity.google/g1-upgrade"}}]}`)
				return
			}
			fmt.Fprint(w, `{"licenses":[{"userTier":"g1-plus-tier","tierDisplayName":"Antigravity Starter Quota","upgradeSubscription":{"text":"Minimum base limits","url":"https://antigravity.google/g1-upgrade"}}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchQuotaStatus"):
			aicodeQuotaCalls.Add(1)
			if r.Method != http.MethodGet {
				t.Errorf("fetchQuotaStatus method = %s, want GET", r.Method)
			}
			if mode.Load() == "pro" {
				fmt.Fprintf(w, `{"buckets":[{"model":{"modelId":"claude-opus-5-5","displayName":"Claude Opus 5.5"},"remainingFraction":1,"resetTime":%q},{"model":{"modelId":"gemini-3.8-flash","displayName":"Gemini 3.8 Flash"},"remainingFraction":1,"resetTime":%q}],"quotaSummary":{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly Limit Remaining","refreshWindowLabel":"Weekly","remainingFraction":1,"resetTime":%q},{"bucketId":"gemini-5h","displayName":"Five Hour Limit Remaining","refreshWindowLabel":"5-hour","remainingFraction":0.4,"resetTime":%q}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-weekly","displayName":"Weekly Limit Remaining","refreshWindowLabel":"Weekly","remainingFraction":0.5,"resetTime":%q},{"bucketId":"3p-5h","displayName":"Five Hour Limit Remaining","refreshWindowLabel":"5-hour","resetTime":%q}]}]}}`,
					isoTime(now.Add(4*time.Hour)), isoTime(now.Add(4*time.Hour)),
					isoTime(now.Add(6*24*time.Hour)), isoTime(now.Add(4*time.Hour)),
					isoTime(now.Add(6*24*time.Hour)), isoTime(now.Add(3*time.Hour)))
				return
			}
			fmt.Fprintf(w, `{"buckets":[{"model":{"modelId":"gemini-3.8-flash","displayName":"Gemini 3.8 Flash"},"remainingFraction":1,"resetTime":%q}],"quotaSummary":{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly Limit Remaining","refreshWindowLabel":"Weekly","remainingFraction":0.75,"resetTime":%q}]},{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-weekly","displayName":"Weekly Limit Remaining","refreshWindowLabel":"Weekly","remainingFraction":1},{"bucketId":"3p-5h","displayName":"Five Hour Limit Remaining","refreshWindowLabel":"5-hour","remainingFraction":1}]}]}}`,
				isoTime(now.Add(6*24*time.Hour)), isoTime(now.Add(6*24*time.Hour)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	httpSvc := NewHTTPService(nil)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"
	httpSvc.aicodeAPI = srv.URL + "/v1alpha:"
	qs := NewQuotaService(httpSvc, nil)

	// 1. Unified Google AI Pro account uses AICode licenses + quotaSummary (with 5h/weekly + omitted zero 3p-5h = 0%).
	proAcc := Account{
		"email":      "pro-uni@example.invalid",
		"token_data": `{"unified":true,"id_token_email":"pro-uni@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`,
	}
	snap, err := qs.Fetch(context.Background(), proAcc)
	if err != nil {
		t.Fatalf("Fetch(pro unified): %v", err)
	}
	proAcc["quota_snapshot"] = snap
	info := resolveAccountTier(proAcc)
	if info.Class != tierClassPro || !info.Paid || !info.Unified || info.UnifiedFallback {
		t.Fatalf("pro unified tier = %+v, want Pro Paid Unified (not fallback)", info)
	}
	if _, hasModels := snap["models"]; hasModels {
		t.Fatalf("AICode snapshot must not carry bogus CCPA model catalog: %#v", snap["models"])
	}
	if ccpaModelsCalls.Load() != 0 {
		t.Fatalf("AICode fetch must not call CCPA fetchAvailableModels, got %d", ccpaModelsCalls.Load())
	}
	views := poolViews(proAcc, now)
	if len(views) != 2 {
		t.Fatalf("pro unified pools = %d, want 2 (gemini + third_party): %#v", len(views), views)
	}
	byID := map[string]poolView{}
	for _, v := range views {
		byID[v.id] = v
	}
	if byID[poolGemini].fiveHour.fraction != 0.4 || byID[poolGemini].weekly.fraction != 1 {
		t.Fatalf("pro gemini view = %+v, want 5h=0.4 weekly=1", byID[poolGemini])
	}
	if byID[poolThirdParty].fiveHour.fraction != 0 || byID[poolThirdParty].weekly.fraction != 0.5 {
		t.Fatalf("pro third_party view = %+v, want 5h=0 (omitted zero) weekly=0.5", byID[poolThirdParty])
	}

	// Second fetch reuses cached AICode memo without re-calling fetchLicenses.
	beforeLic := aicodeLicensesCalls.Load()
	if _, err = qs.Fetch(context.Background(), proAcc); err != nil {
		t.Fatalf("second Fetch(pro unified): %v", err)
	}
	if aicodeLicensesCalls.Load() != beforeLic || aicodeQuotaCalls.Load() != 2 {
		t.Fatalf("expected cached AICode memo to skip fetchLicenses (before=%d after=%d) and call fetchQuotaStatus twice (got %d)", beforeLic, aicodeLicensesCalls.Load(), aicodeQuotaCalls.Load())
	}

	// 2. Unified Google AI Plus account classifies as Free/Starter with weekly Gemini only (no fake 3p 100%).
	mode.Store("plus")
	plusAcc := Account{
		"email":      "plus-uni@example.invalid",
		"token_data": `{"unified":true,"id_token_email":"plus-uni@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`,
	}
	plusSnap, err := qs.Fetch(context.Background(), plusAcc)
	if err != nil {
		t.Fatalf("Fetch(plus unified): %v", err)
	}
	plusAcc["quota_snapshot"] = plusSnap
	plusInfo := resolveAccountTier(plusAcc)
	if plusInfo.Class != tierClassFree || plusInfo.Paid || !plusInfo.Unified || plusInfo.UnifiedFallback {
		t.Fatalf("plus unified tier = %+v, want Free non-paid Unified (not fallback)", plusInfo)
	}
	plusViews := poolViews(plusAcc, now)
	if len(plusViews) != 1 || plusViews[0].id != poolGemini || plusViews[0].weekly.fraction != 0.75 {
		t.Fatalf("plus unified pools = %+v, want single gemini weekly=0.75 (no fake 3p 100%%)", plusViews)
	}

	// 3. mergeQuotaSnapshot drops stale CCPA fallback model catalogs when upgrading
	// to AICode g1-plus-tier or g1-pro-tier (and when re-refreshing unified paid snapshots without models).
	staleEx := map[string]any{
		"observed_at": isoTime(now.Add(-time.Minute)),
		"tier":        map[string]any{"id": "standard-tier", "name": "Antigravity", "paid": false, "source": "fallback", "unified": true},
		"groups":      []any{poolGroup("gemini", "Gemini models", poolBucket("plan", 1, 0))},
		"models":      map[string]any{"observed_at": isoTime(now.Add(-time.Minute)), "available": []any{"claude-opus-5-5-max", "gemini-4-argon-high"}},
	}
	mergedTierChange := mergeQuotaSnapshot(staleEx, plusSnap, "plus-uni@example.invalid")
	if _, leaked := mergedTierChange["models"]; leaked {
		t.Fatalf("mergeQuotaSnapshot leaked stale models across tier change: %#v", mergedTierChange["models"])
	}
	staleSameTier := deepCopyMap(plusSnap)
	staleSameTier["observed_at"] = isoTime(now.Add(-time.Minute))
	staleSameTier["models"] = staleEx["models"]
	mergedSameTier := mergeQuotaSnapshot(staleSameTier, plusSnap, "plus-uni@example.invalid")
	if _, leaked := mergedSameTier["models"]; leaked {
		t.Fatalf("mergeQuotaSnapshot leaked stale models onto unified AICode snapshot: %#v", mergedSameTier["models"])
	}
}

func TestUnifiedAICodeErrorDoesNotPoisonFallbackCache(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		status     int
		retryAfter string
	}{
		{"401 unauthorized", http.StatusUnauthorized, ""},
		{"403 forbidden", http.StatusForbidden, ""},
		{"429 rate limited", http.StatusTooManyRequests, "90"},
		{"500 server error", http.StatusInternalServerError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var failLic atomic.Bool
			failLic.Store(true)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
					fmt.Fprint(w, `{"allowedTiers":[{"id":"standard-tier","name":"Antigravity"}]}`)
				case strings.HasSuffix(r.URL.Path, "fetchLicenses"):
					if failLic.Load() {
						if tc.retryAfter != "" {
							w.Header().Set("Retry-After", tc.retryAfter)
						}
						w.WriteHeader(tc.status)
						fmt.Fprintf(w, `{"error":{"message":"simulated %d"}}`, tc.status)
						return
					}
					fmt.Fprint(w, `{"licenses":[{"userTier":"g1-pro-tier","tierDisplayName":"Google AI Pro"}]}`)
				case strings.HasSuffix(r.URL.Path, "fetchQuotaStatus"):
					fmt.Fprintf(w, `{"quotaSummary":{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","refreshWindowLabel":"Weekly","remainingFraction":0.8,"resetTime":%q},{"bucketId":"gemini-5h","displayName":"5-Hour","refreshWindowLabel":"5-hour","remainingFraction":0.9,"resetTime":%q}]}]}}`,
						isoTime(now.Add(6*24*time.Hour)), isoTime(now.Add(4*time.Hour)))
				case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
					fmt.Fprint(w, `{"groups":[{"displayName":"All","buckets":[{"bucketId":"gemini-4-carbon-medium","displayName":"Gemini","remainingFraction":1}]}]}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			httpSvc := NewHTTPService(nil)
			httpSvc.cloudAPI = srv.URL + "/v1internal:"
			httpSvc.aicodeAPI = srv.URL + "/v1alpha:"
			qs := NewQuotaService(httpSvc, nil)
			qs.now = func() time.Time { return now }

			acc := Account{
				"email":      "pro@example.invalid",
				"token_data": `{"unified":true,"id_token_email":"pro@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`,
			}
			snap, err := qs.Fetch(context.Background(), acc)
			if err == nil {
				t.Fatalf("expected fetchLicenses HTTP %d to return error, got fallback snapshot: %#v", tc.status, snap)
			}
			if pc := getMap(acc["cloud_project_cache"]); pc != nil {
				t.Fatalf("fetchLicenses HTTP %d poisoned cloud_project_cache: %#v", tc.status, pc)
			}
			var ce *cloudError
			if !errors.As(err, &ce) || ce.Status != tc.status {
				t.Fatalf("expected cloudError status %d, got err=%v", tc.status, err)
			}
			if tc.status == http.StatusTooManyRequests {
				ra, ok := retryAfterDuration(err)
				if !ok || ra != 90*time.Second {
					t.Fatalf("expected Retry-After=90s on 429, got (%v, %v) err=%v", ra, ok, err)
				}
			}
		})
	}
}

func TestUnifiedAICodeAuthMethodBoundary(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	var aicodeCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			fmt.Fprint(w, `{"allowedTiers":[{"id":"standard-tier","name":"Antigravity"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchLicenses"):
			aicodeCalls.Add(1)
			fmt.Fprint(w, `{"licenses":[{"userTier":"g1-pro-tier","tierDisplayName":"Google AI Pro"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchQuotaStatus"):
			aicodeCalls.Add(1)
			fmt.Fprintf(w, `{"quotaSummary":{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","refreshWindowLabel":"Weekly","remainingFraction":0.8,"resetTime":%q}]}]}}`,
				isoTime(now.Add(6*24*time.Hour)))
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			fmt.Fprint(w, `{"groups":[{"displayName":"All","buckets":[{"bucketId":"gemini-4-carbon-medium","displayName":"Gemini","remainingFraction":1}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	httpSvc := NewHTTPService(nil)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"
	httpSvc.aicodeAPI = srv.URL + "/v1alpha:"
	qs := NewQuotaService(httpSvc, nil)
	qs.now = func() time.Time { return now }

	for _, tc := range []struct {
		name      string
		tokenData string
		wantAIC   bool
	}{
		{"wif blocked", `{"unified":true,"wif_provider":"projects/1/locations/global/workloadIdentityPools/p/providers/pr","id_token_email":"w@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`, false},
		{"gcp auth_method blocked", `{"unified":true,"auth_method":"gcp","id_token_email":"g@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`, false},
		{"consumer allowed", `{"unified":true,"id_token_email":"c@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := aicodeCalls.Load()
			email := "c@example.invalid"
			switch tc.name {
			case "wif blocked":
				email = "w@example.invalid"
			case "gcp auth_method blocked":
				email = "g@example.invalid"
			}
			acc := Account{"email": email, "token_data": tc.tokenData}
			if _, err := qs.Fetch(context.Background(), acc); err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			called := aicodeCalls.Load() > before
			if called != tc.wantAIC {
				t.Fatalf("aicode called=%v, want %v", called, tc.wantAIC)
			}
		})
	}
}

func TestUnifiedLoadCodeAssistTierWithoutProjectStillProbesAICode(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			// Returns currentTier/paidTier but NO cloudaicompanionProject.
			fmt.Fprint(w, `{"currentTier":{"id":"standard-tier","name":"Antigravity"},"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"}}`)
		case strings.HasSuffix(r.URL.Path, "fetchLicenses"):
			fmt.Fprint(w, `{"licenses":[{"userTier":"g1-ultra-tier","tierDisplayName":"Google AI Ultra"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchQuotaStatus"):
			fmt.Fprintf(w, `{"quotaSummary":{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly Limit Remaining","refreshWindowLabel":"Weekly","remainingFraction":0.3641,"resetTime":%q},{"bucketId":"gemini-5h","displayName":"Five Hour Limit Remaining","refreshWindowLabel":"5-hour","remainingFraction":0.823,"resetTime":%q}]}]}}`,
				isoTime(now.Add(6*24*time.Hour)), isoTime(now.Add(3*time.Hour)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	httpSvc := NewHTTPService(nil)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"
	httpSvc.aicodeAPI = srv.URL + "/v1alpha:"
	qs := NewQuotaService(httpSvc, nil)
	qs.now = func() time.Time { return now }

	acc := Account{
		"email":      "ultra@example.invalid",
		"token_data": `{"unified":true,"id_token_email":"ultra@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`,
	}
	snap, err := qs.Fetch(context.Background(), acc)
	if err != nil {
		t.Fatalf("Fetch(ultra unified): %v", err)
	}
	acc["quota_snapshot"] = snap
	views := poolViews(acc, now)
	if len(views) != 1 || views[0].id != poolGemini {
		t.Fatalf("want single gemini pool from AICode, got %#v", views)
	}
	if !views[0].weekly.present || views[0].weekly.fraction != 0.3641 || !views[0].fiveHour.present || views[0].fiveHour.fraction != 0.823 {
		t.Fatalf("ultra Issue #125 windows mismatch: %+v", views[0])
	}
	if tierMap := getMap(snap["tier"]); tierMap["aicode"] != true {
		t.Fatalf("expected tier snapshot to record aicode=true, got %#v", tierMap)
	}
}

func TestUnifiedAICodeEmptyGroupsDoesNotPersistMemoAnd404ForgetsMemo(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	var statusMode atomic.Value
	statusMode.Store("empty")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			fmt.Fprint(w, `{"allowedTiers":[{"id":"standard-tier","name":"Antigravity"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchLicenses"):
			fmt.Fprint(w, `{"licenses":[{"userTier":"g1-pro-tier","tierDisplayName":"Google AI Pro"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchQuotaStatus"):
			if statusMode.Load() == "empty" {
				fmt.Fprint(w, `{"quotaSummary":{"groups":[]}}`)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"message":"not found"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	httpSvc := NewHTTPService(nil)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"
	httpSvc.aicodeAPI = srv.URL + "/v1alpha:"
	qs := NewQuotaService(httpSvc, nil)
	qs.now = func() time.Time { return now }

	acc := Account{
		"email":      "empty@example.invalid",
		"token_data": `{"unified":true,"id_token_email":"empty@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`,
	}
	if _, err := qs.Fetch(context.Background(), acc); err == nil {
		t.Fatal("expected error for empty AICode quotaSummary")
	}
	if pc := getMap(acc["cloud_project_cache"]); pc != nil {
		t.Fatalf("empty fetchQuotaStatus must not persist cloud_project_cache: %#v", pc)
	}

	// Seed a cached aicode=true memo and verify HTTP 404 forgets it.
	acc["cloud_project_cache"] = map[string]any{
		"project_id":  "",
		"unified":     true,
		"aicode":      true,
		"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro"},
		"tier_source": "paid",
		"paid":        true,
		"cached_at":   isoTime(now),
	}
	statusMode.Store("404")
	if _, err := qs.Fetch(context.Background(), acc); err == nil {
		t.Fatal("expected error for 404 fetchQuotaStatus")
	}
	if pc := getMap(acc["cloud_project_cache"]); pc != nil {
		t.Fatalf("AICode 404 must forget cloud_project_cache, still got %#v", pc)
	}
}

func TestUnifiedLegacyV321CacheAutoHealsWithoutForce(t *testing.T) {
	now := time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)
	var licCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			fmt.Fprint(w, `{"allowedTiers":[{"id":"standard-tier","name":"Antigravity"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchLicenses"):
			licCalls.Add(1)
			fmt.Fprint(w, `{"licenses":[{"userTier":"g1-pro-tier","tierDisplayName":"Google AI Pro"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchQuotaStatus"):
			fmt.Fprintf(w, `{"quotaSummary":{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","refreshWindowLabel":"Weekly","remainingFraction":0.9,"resetTime":%q},{"bucketId":"gemini-5h","displayName":"5-Hour","refreshWindowLabel":"5-hour","remainingFraction":0.95,"resetTime":%q}]}]}}`,
				isoTime(now.Add(6*24*time.Hour)), isoTime(now.Add(4*time.Hour)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	httpSvc := NewHTTPService(nil)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"
	httpSvc.aicodeAPI = srv.URL + "/v1alpha:"
	qs := NewQuotaService(httpSvc, nil)
	qs.now = func() time.Time { return now }

	acc := Account{
		"email":      "legacy-uni@example.invalid",
		"token_data": `{"unified":true,"id_token_email":"legacy-uni@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`,
		"cloud_project_cache": map[string]any{
			"project_id":  "",
			"unified":     true,
			"tier":        map[string]any{"id": "standard-tier", "name": "Antigravity"},
			"tier_source": "current",
			"paid":        false,
			"cached_at":   isoTime(now.Add(-30 * time.Minute)),
		},
	}
	snap, err := qs.Fetch(context.Background(), acc)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if licCalls.Load() != 1 {
		t.Fatalf("expected legacy v3.2.1 unified cache to auto-reprobe AICode, licCalls=%d", licCalls.Load())
	}
	acc["quota_snapshot"] = snap
	if info := resolveAccountTier(acc); info.Class != tierClassPro || !info.Paid {
		t.Fatalf("expected healed Pro Paid tier, got %+v", info)
	}

	// mergeCloudProjectCache must not let a newer fallback overwrite a verified aicode=true memo.
	verified := map[string]any{"project_id": "", "unified": true, "aicode": true, "tier_source": "paid", "paid": true, "cached_at": isoTime(now)}
	fallback := map[string]any{"project_id": "", "unified": true, "aicode": false, "tier_source": "fallback", "paid": false, "cached_at": isoTime(now.Add(5 * time.Minute))}
	merged := mergeCloudProjectCache(verified, fallback)
	if merged["aicode"] != true || getString(merged, "tier_source") != "paid" {
		t.Fatalf("fallback cache overwrote verified aicode memo: %#v", merged)
	}
}

func TestUnifiedRefreshForceProjectTransientFailureKeepsDiskCacheAligned(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			fmt.Fprint(w, `{"allowedTiers":[{"id":"standard-tier","name":"Antigravity"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchLicenses"):
			fmt.Fprint(w, `{"licenses":[{"userTier":"g1-pro-tier","tierDisplayName":"Google AI Pro"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchQuotaStatus"):
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":{"message":"boom"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := newCLIFixture(t)
	f.a.http.cloudAPI = srv.URL + "/v1internal:"
	f.a.http.aicodeAPI = srv.URL + "/v1alpha:"
	f.a.quota = NewQuotaService(f.a.http, f.a.store)
	f.a.quota.vault = f.a.vault
	f.a.quota.now = func() time.Time { return now }

	rawToken := `{"unified":true,"id_token_email":"force@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`
	accs, _ := f.a.store.Load(true)
	accs.Set("force@example.invalid", Account{
		"email":      "force@example.invalid",
		"token_data": rawToken,
		"cloud_project_cache": map[string]any{
			"project_id":  "",
			"unified":     true,
			"aicode":      true,
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro"},
			"tier_source": "paid",
			"paid":        true,
			"cached_at":   isoTime(now),
		},
	})
	if err := f.a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	// Seed in-memory memo via rememberedProject so the test verifies a
	// transient 500 keeps BOTH memory and disk cache intact.
	if accLoaded, ok := accs.Get("force@example.invalid"); !ok {
		t.Fatal("missing seeded account")
	} else if _, memoOK := f.a.quota.rememberedProject(accLoaded, "force@example.invalid"); !memoOK {
		t.Fatal("expected rememberedProject to hydrate in-memory memo")
	}
	errs := f.a.quota.RefreshForceProject(context.Background(), accs, nil)
	if len(errs) == 0 {
		t.Fatal("expected error from 500 fetchQuotaStatus")
	}
	// On transient 500, both memory memo and disk cache must stay intact (not half-cleared).
	f.a.quota.mu.Lock()
	_, inMem := f.a.quota.projects["force@example.invalid"]
	f.a.quota.mu.Unlock()
	cache, _ := f.a.store.LoadQuotaCache()
	onDisk := cache.Accounts["force@example.invalid"].CloudProjectCache
	if !inMem && onDisk != nil {
		t.Fatalf("RefreshForceProject left memory cleared while disk cache retained: onDisk=%#v", onDisk)
	}
	if onDisk == nil || onDisk["aicode"] != true {
		t.Fatalf("transient 500 lost verified disk cache: %#v", onDisk)
	}
}

func TestUnifiedAICodeLicenseTrialUpsellAndMultiLicenseSelection(t *testing.T) {
	// Upsell banner mentioning "trial" must NOT flip a paid Pro license to trial.
	tier, source, paid, trial := aicodeTierFromLicenses(map[string]any{
		"licenses": []any{
			map[string]any{
				"userTier":        "g1-pro-tier",
				"tierDisplayName": "Google AI Pro",
				"upgradeSubscription": map[string]any{
					"text":       "Start a free trial of Google AI Ultra",
					"buttonText": "Upgrade",
					"url":        "https://antigravity.google/g1-upgrade",
				},
			},
		},
	})
	if tier == nil || source != "paid" || !paid || trial {
		t.Fatalf("paid Pro with trial upsell = (tier=%#v source=%q paid=%v trial=%v), want paid=true trial=false", tier, source, paid, trial)
	}

	// Multiple licenses: pick paid Pro over earlier free/starter license.
	tierMulti, _, paidMulti, trialMulti := aicodeTierFromLicenses(map[string]any{
		"licenses": []any{
			map[string]any{"userTier": "g1-plus-tier", "tierDisplayName": "Antigravity Starter Quota"},
			map[string]any{"userTier": "g1-pro-tier", "tierDisplayName": "Google AI Pro"},
		},
	})
	if getString(tierMulti, "id") != "g1-pro-tier" || !paidMulti || trialMulti {
		t.Fatalf("multi-license = (%#v paid=%v trial=%v), want g1-pro-tier paid=true", tierMulti, paidMulti, trialMulti)
	}

	// Description promo text mentioning "trial" must NOT flip paid license to trial,
	// explicit isFree=true and name-based Starter Quota must stay non-paid.
	tierDesc, _, paidDesc, trialDesc := aicodeTierFromLicenses(map[string]any{
		"licenses": []any{
			map[string]any{"userTier": "g1-pro-tier", "tierDisplayName": "Google AI Pro", "description": "Includes trial invite for friends"},
		},
	})
	if tierDesc == nil || !paidDesc || trialDesc {
		t.Fatalf("description trial text flipped paid Pro: %#v paid=%v trial=%v", tierDesc, paidDesc, trialDesc)
	}
	tierFreeBool, _, paidFreeBool, _ := aicodeTierFromLicenses(map[string]any{
		"licenses": []any{
			map[string]any{"userTier": "custom-tier", "tierDisplayName": "Custom Tier", "isFree": true},
		},
	})
	if tierFreeBool == nil || paidFreeBool {
		t.Fatalf("isFree=true must not classify as paid: %#v paid=%v", tierFreeBool, paidFreeBool)
	}
	tierStarterName, _, paidStarterName, _ := aicodeTierFromLicenses(map[string]any{
		"licenses": []any{
			map[string]any{"userTier": "unknown-starter-id", "tierDisplayName": "Antigravity Starter Quota"},
		},
	})
	if tierStarterName == nil || paidStarterName {
		t.Fatalf("name-based Starter Quota must not classify as paid: %#v paid=%v", tierStarterName, paidStarterName)
	}
}

func TestUnifiedAICodeSecurityGuardsAnd404Downgrade(t *testing.T) {
	// 1. WIF audience overrides spoofed auth_method="consumer".
	payloadJSON, _ := json.Marshal(map[string]any{"aud": wifOAuthClientID, "email": "wif@example.invalid"})
	wifJWT := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON) + ".sig"
	decodedWIF := map[string]any{"auth_method": "consumer", "id_token": wifJWT}
	if got := oauthAuthMethod(decodedWIF); got != "wif" {
		t.Fatalf("oauthAuthMethod(wif aud with consumer auth_method) = %q, want wif", got)
	}
	if canUseAICode("consumer", "wif") || canUseAICode("gcp", "gcp") || !canUseAICode("consumer", "gcp") || !canUseAICode("consumer", "default") {
		t.Fatal("canUseAICode failed authMethod/clientKind boundary check")
	}

	// 2. safeTransportError strips URLs from *url.Error.
	redacted := safeTransportError("fetchLicenses", &url.Error{Op: "Get", URL: "https://secret.example.invalid/v1alpha:fetchLicenses?key=secret", Err: context.DeadlineExceeded})
	if strings.Contains(redacted.Error(), "secret.example.invalid") || strings.Contains(redacted.Error(), "key=secret") {
		t.Fatalf("safeTransportError leaked URL: %v", redacted)
	}

	// 3. Cached aicode=true memo must NOT send a GCP token to AICode, and 404 on
	// fetchLicenses must downgrade a cached aicode=true account cleanly.
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	var aicodeCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			fmt.Fprint(w, `{"allowedTiers":[{"id":"standard-tier","name":"Antigravity"}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchLicenses"):
			aicodeCalls.Add(1)
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"message":"not found"}}`)
		case strings.HasSuffix(r.URL.Path, "fetchQuotaStatus"):
			aicodeCalls.Add(1)
			fmt.Fprint(w, `{"error":{"message":"must not be called"}}`)
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			fmt.Fprint(w, `{"groups":[{"displayName":"All","buckets":[{"bucketId":"gemini-4-carbon-medium","displayName":"Gemini","remainingFraction":0.8}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := newCLIFixture(t)
	f.a.http.cloudAPI = srv.URL + "/v1internal:"
	f.a.http.aicodeAPI = srv.URL + "/v1alpha:"
	f.a.quota = NewQuotaService(f.a.http, f.a.store)
	f.a.quota.now = func() time.Time { return now }

	accs, _ := f.a.store.Load(true)
	accs.Set("gcp-cached@example.invalid", Account{
		"email":      "gcp-cached@example.invalid",
		"token_data": `{"unified":true,"auth_method":"gcp","id_token_email":"gcp-cached@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`,
		"cloud_project_cache": map[string]any{
			"project_id": "", "unified": true, "aicode": true,
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro"},
			"tier_source": "paid", "paid": true, "cached_at": isoTime(now),
		},
	})
	accs.Set("down@example.invalid", Account{
		"email":      "down@example.invalid",
		"token_data": `{"unified":true,"id_token_email":"down@example.invalid","token":{"access_token":"tok","refresh_token":"ref","expiry":"2099-01-01T00:00:00Z"}}`,
		"cloud_project_cache": map[string]any{
			"project_id": "", "unified": true, "aicode": true,
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro"},
			"tier_source": "paid", "paid": true, "cached_at": isoTime(now.Add(-time.Hour)),
		},
	})
	if err := f.a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.quota.Fetch(context.Background(), accs.ByEmail["gcp-cached@example.invalid"]); err != nil {
		t.Fatalf("gcp cached Fetch: %v", err)
	}
	if aicodeCalls.Load() != 0 {
		t.Fatalf("cached aicode memo sent GCP token to AICode (%d calls)", aicodeCalls.Load())
	}
	errs := f.a.quota.RefreshForceProject(context.Background(), accs, nil)
	if msg := errs["down@example.invalid"]; msg != "" {
		t.Fatalf("expected 404 downgrade to succeed with fallback, got err=%s", msg)
	}
	cache, _ := f.a.store.LoadQuotaCache()
	if pc := cache.Accounts["down@example.invalid"].CloudProjectCache; pc == nil || pc["aicode"] == true {
		t.Fatalf("expected 404 downgrade to clear stale aicode=true memo on disk, got %#v", pc)
	}
}

func TestUnifiedArgonSuffixlessEstimatedResetAndCatalogDrop(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	if got := unifiedPoolForBucket("gemini-4-argon"); got != poolArgon {
		t.Fatalf("unifiedPoolForBucket(gemini-4-argon) = %q, want %q", got, poolArgon)
	}
	if got := quotaPoolForBucket("gemini-4-argon-weekly", "weekly"); got != poolArgon {
		t.Fatalf("quotaPoolForBucket(gemini-4-argon-weekly) = %q, want %q", got, poolArgon)
	}
	if got := quotaPoolForBucket("gemini-4-argon", "weekly"); got != poolArgon {
		t.Fatalf("quotaPoolForBucket(gemini-4-argon) = %q, want %q", got, poolArgon)
	}
	pools := aicodeActivePools(map[string]any{
		"buckets": []any{
			map[string]any{"model": map[string]any{"modelId": "gemini-4-argon"}},
		},
	})
	if !pools[poolArgon] {
		t.Fatalf("aicodeActivePools missed suffixless gemini-4-argon: %#v", pools)
	}

	// Resetless unused 100% bucket must carry reset_estimated=true through normalizeQuotaSnapshot.
	groups, _ := quotaGroupsFromSummaryAt(map[string]any{
		"groups": []any{
			map[string]any{
				"displayName": "Claude and GPT models",
				"buckets": []any{
					map[string]any{"bucketId": "3p-weekly", "displayName": "Weekly", "window": "weekly", "remainingFraction": 1.0},
				},
			},
		},
	}, now)
	snap, err := normalizeQuotaSnapshot(map[string]any{
		"observed_at": isoTime(now),
		"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true, "source": "paid", "unified": true, "aicode": true},
		"groups":      groups,
	}, "u@example.invalid")
	if err != nil {
		t.Fatalf("normalizeQuotaSnapshot: %v", err)
	}
	b := getMap(getSlice(getMap(getSlice(snap["groups"])[0])["buckets"])[0])
	if b["reset_estimated"] != true {
		t.Fatalf("expected reset_estimated=true on synthetic unused bucket, got %#v", b)
	}
	if bar := formatQuotaBar(b, palette{}, now, 12); !strings.Contains(bar, "est.") {
		t.Fatalf("expected formatQuotaBar to mark estimated reset, got %q", bar)
	}

	// shouldPreserveModelCatalog must drop stale CCPA catalog on unified fallback even when tier.id is unchanged.
	oldTier := map[string]any{"id": "standard-tier", "name": "Antigravity", "source": "current", "unified": true}
	newFallback := map[string]any{"id": "standard-tier", "name": "Antigravity", "source": "fallback", "unified": true}
	if shouldPreserveModelCatalog(oldTier, newFallback, nil) {
		t.Fatal("shouldPreserveModelCatalog kept stale CCPA catalog on unified fallback")
	}
	newAICode := map[string]any{"id": "standard-tier", "name": "Antigravity", "source": "paid", "unified": true, "aicode": true}
	if shouldPreserveModelCatalog(oldTier, newAICode, nil) {
		t.Fatal("shouldPreserveModelCatalog kept stale CCPA catalog on unified aicode snapshot")
	}
}
