package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestQuotaGroupsFromSummaryPreservesUnusedFullBucketWithoutResetTime(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	t.Run("unused 100% 3p bucket without resetTime is preserved when group has no dated buckets", func(t *testing.T) {
		summary := summaryGroups(
			map[string]any{"displayName": "Gemini Models", "buckets": []any{
				map[string]any{"bucketId": "gemini-weekly", "displayName": "Weekly", "window": "weekly", "remainingFraction": 1.0, "resetTime": "2026-12-10T12:00:00Z"},
			}},
			map[string]any{"displayName": "Claude and GPT models", "buckets": []any{
				map[string]any{"bucketId": "3p-weekly", "displayName": "Weekly", "window": "weekly", "remainingFraction": 1.0},
			}},
		)
		groups, _ := quotaGroupsFromSummaryAt(summary, now)
		if len(groups) != 2 {
			t.Fatalf("groups = %#v, want 2 groups (gemini + third_party)", groups)
		}
		if !hasQuotaGroup(groups, poolThirdParty) {
			t.Fatalf("expected third_party group to be preserved: %#v", groups)
		}
		snap, err := normalizeQuotaSnapshot(map[string]any{
			"observed_at": isoTime(now),
			"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra"},
			"groups":      groups,
		}, "new@example.invalid")
		if err != nil {
			t.Fatalf("normalizeQuotaSnapshot rejected synthesized unused 3p bucket: %v", err)
		}
		pct, ok := accountFamilyRemainingPctAt(Account{"quota_snapshot": snap}, "claude", now)
		if !ok || pct != 100 {
			t.Fatalf("claude pct = (%v, %v), want (100, true)", pct, ok)
		}
	})

	t.Run("partial or disabled bucket without resetTime is still skipped", func(t *testing.T) {
		summary := summaryGroups(
			map[string]any{"displayName": "Claude and GPT models", "buckets": []any{
				map[string]any{"bucketId": "3p-weekly", "displayName": "Weekly", "window": "weekly", "remainingFraction": 0.5},
				map[string]any{"bucketId": "3p-5h", "displayName": "5h", "window": "5h", "remainingFraction": 1.0, "disabled": true},
			}},
		)
		groups, _ := quotaGroupsFromSummaryAt(summary, now)
		if len(groups) != 0 {
			t.Fatalf("partial/disabled undated buckets must stay skipped, got %#v", groups)
		}
	})
}

func TestQuotaFetchSynthesizesUnusedThirdPartyFromAvailableModels(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 9, 34, 0, time.UTC)
	tokenExp := time.Now().UTC().Add(time.Hour)
	geminiReset := now.Add(7 * 24 * time.Hour).Format(time.RFC3339)
	geminiOnlySummary := fmt.Sprintf(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":1.0,"resetTime":%q}]}]}`, geminiReset)

	t.Run("brand-new Ultra account with available Claude models gets 100% third_party group", func(t *testing.T) {
		var modelCalls atomic.Int32
		models := `{"models":{"gemini-4-neon-xhigh":{},"claude-opus-5-5-high":{},"claude-sonnet-5-5-high":{}}}`
		server := geminiQuotaServer(t, geminiOnlySummary, models, &modelCalls)
		httpService := NewHTTPService(io.Discard)
		httpService.cloudAPI = server.URL + "/"
		q := NewQuotaService(httpService, nil)
		q.now = func() time.Time { return now }

		acc := Account{"email": "new@example.invalid", "token_data": tokenBlob(t, "new@example.invalid", true, "r", tokenExp)}
		snap, err := q.Fetch(context.Background(), acc)
		if err != nil {
			t.Fatal(err)
		}
		if !hasQuotaGroup(getSlice(snap["groups"]), poolThirdParty) {
			t.Fatalf("expected synthesized third_party group, got groups=%#v", snap["groups"])
		}
		pct, ok := accountFamilyRemainingPctAt(Account{"quota_snapshot": snap}, "claude", now)
		if !ok || pct != 100 {
			t.Fatalf("claude remaining = (%v, %v), want (100, true)", pct, ok)
		}
	})

	t.Run("Pro Trial account with Claude only in disabled list must NOT synthesize third_party", func(t *testing.T) {
		var modelCalls atomic.Int32
		models := `{"models":{"gemini-3-flash":{},"claude-opus-5-5-disabled":{},"claude-sonnet-5-5-disabled":{}}}`
		server := geminiQuotaServer(t, geminiOnlySummary, models, &modelCalls)
		httpService := NewHTTPService(io.Discard)
		httpService.cloudAPI = server.URL + "/"
		q := NewQuotaService(httpService, nil)
		q.now = func() time.Time { return now }

		acc := Account{"email": "trial@example.invalid", "token_data": tokenBlob(t, "trial@example.invalid", true, "r", tokenExp)}
		snap, err := q.Fetch(context.Background(), acc)
		if err != nil {
			t.Fatal(err)
		}
		if hasQuotaGroup(getSlice(snap["groups"]), poolThirdParty) {
			t.Fatalf("account with only disabled Claude models must not get third_party group: %#v", snap["groups"])
		}
	})

	t.Run("Claude model carrying real quotaInfo uses real fraction instead of synthesizing 100%", func(t *testing.T) {
		var modelCalls atomic.Int32
		reset3p := now.Add(48 * time.Hour).Format(time.RFC3339)
		models := fmt.Sprintf(`{"models":{"gemini-4-neon":{},"claude-opus-5-5":{"quotaInfo":{"remainingFraction":0.35,"resetTime":%q}}}}`, reset3p)
		server := geminiQuotaServer(t, geminiOnlySummary, models, &modelCalls)
		httpService := NewHTTPService(io.Discard)
		httpService.cloudAPI = server.URL + "/"
		q := NewQuotaService(httpService, nil)
		q.now = func() time.Time { return now }

		acc := Account{"email": "used@example.invalid", "token_data": tokenBlob(t, "used@example.invalid", true, "r", tokenExp)}
		snap, err := q.Fetch(context.Background(), acc)
		if err != nil {
			t.Fatal(err)
		}
		pct, ok := accountFamilyRemainingPctAt(Account{"quota_snapshot": snap}, "claude", now)
		if !ok || pct != 35 {
			t.Fatalf("claude remaining = (%v, %v), want (35, true)", pct, ok)
		}
	})

	t.Run("Claude model with partial quotaInfo and no resetTime must NOT synthesize 100%", func(t *testing.T) {
		var modelCalls atomic.Int32
		models := `{"models":{"gemini-4-neon":{},"claude-opus-5-5":{"quotaInfo":{"remainingFraction":0.4}}}}`
		server := geminiQuotaServer(t, geminiOnlySummary, models, &modelCalls)
		httpService := NewHTTPService(io.Discard)
		httpService.cloudAPI = server.URL + "/"
		q := NewQuotaService(httpService, nil)
		q.now = func() time.Time { return now }

		acc := Account{"email": "partial@example.invalid", "token_data": tokenBlob(t, "partial@example.invalid", true, "r", tokenExp)}
		snap, err := q.Fetch(context.Background(), acc)
		if err != nil {
			t.Fatal(err)
		}
		if hasQuotaGroup(getSlice(snap["groups"]), poolThirdParty) {
			t.Fatalf("partial undated Claude quotaInfo must not synthesize 100%% third_party: %#v", snap["groups"])
		}
	})
}

func TestQuotaServiceProbeForAddPopulatesInMemoryWithoutDiskMutation(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 10, 0, 0, time.UTC)
	tokenExp := time.Now().UTC().Add(time.Hour)
	reset := now.Add(7 * 24 * time.Hour).Format(time.RFC3339)
	var mode atomic.Value
	mode.Store("ok")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case "verify":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":403,"status":"PERMISSION_DENIED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"VALIDATION_REQUIRED","metadata":{"validation_url":"https://accounts.google.com/verify","uiMessage":"Verify your account."}}]}}`)
			return
		case "unauth":
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprint(w, `{"allowedTiers":[{"id":"free-tier","isDefault":true}]}`)
		case strings.HasSuffix(r.URL.Path, ":onboardUser"):
			fmt.Fprint(w, `{"name":"operations/op-1","done":true,"response":{"cloudaicompanionProject":{"id":"proj-new"}}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			fmt.Fprintf(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":1.0,"resetTime":%q}]}]}`, reset)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			fmt.Fprint(w, `{"models":{"gemini-4-neon":{},"claude-opus-5-5":{}}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	a, _, _ := newPhaseTestApp(t)
	a.http.cloudAPI = server.URL + "/v1internal:"
	a.quota.now = func() time.Time { return now }
	a.quota.pollInterval = time.Millisecond

	// Seed existing account on disk and capture raw accounts.json bytes.
	existing := NewAccounts()
	existing.Set("existing@example.invalid", seedDualFamilyAccount("existing@example.invalid", "g1-pro-tier", "Google AI Pro", 80, true, 80, now))
	if err := a.store.Save(existing); err != nil {
		t.Fatal(err)
	}
	beforeBytes, err := os.ReadFile(a.paths.Accounts)
	if err != nil {
		t.Fatal(err)
	}
	beforeQuotaBytes, beforeQuotaErr := os.ReadFile(a.store.QuotaCachePath())

	acc := newAccount("new@example.invalid", "New User", tokenBlob(t, "new@example.invalid", true, "rt-new", tokenExp))
	acc["token_status"] = tokenStatusReauthRequired
	acc["backoff_until"] = isoTime(now.Add(10 * time.Minute))

	if err := a.quota.ProbeForAdd(context.Background(), &acc); err != nil {
		t.Fatalf("ProbeForAdd failed: %v", err)
	}
	if getMap(acc["quota_snapshot"]) == nil {
		t.Fatal("ProbeForAdd must populate quota_snapshot")
	}
	if getMap(acc["cloud_project_cache"]) == nil {
		t.Fatal("ProbeForAdd must populate cloud_project_cache")
	}
	if getString(acc, "token_status") != "" || getString(acc, "backoff_until") != "" {
		t.Fatalf("ProbeForAdd must clear stale token_status/backoff_until, got token_status=%q backoff=%q", getString(acc, "token_status"), getString(acc, "backoff_until"))
	}
	if pct, ok := accountFamilyRemainingPctAt(acc, "claude", now); !ok || pct != 100 {
		t.Fatalf("ProbeForAdd must synthesize 100%% 3P for newly onboarded account with Claude models, got (%v, %v)", pct, ok)
	}
	afterBytes, err := os.ReadFile(a.paths.Accounts)
	if err != nil {
		t.Fatal(err)
	}
	if string(beforeBytes) != string(afterBytes) {
		t.Fatal("ProbeForAdd must NOT mutate accounts.json on disk")
	}
	afterQuotaBytes, afterQuotaErr := os.ReadFile(a.store.QuotaCachePath())
	if (beforeQuotaErr == nil) != (afterQuotaErr == nil) || string(beforeQuotaBytes) != string(afterQuotaBytes) {
		t.Fatal("ProbeForAdd must NOT mutate quota-cache.json on disk")
	}

	// Verify eligibility error populates acc["eligibility"] without writing disk.
	mode.Store("verify")
	accVerify := newAccount("verify@example.invalid", "Verify User", tokenBlob(t, "verify@example.invalid", true, "rt-v", tokenExp))
	err = a.quota.ProbeForAdd(context.Background(), &accVerify)
	var inelig *eligibilityError
	if !errors.As(err, &inelig) {
		t.Fatalf("expected eligibilityError, got %v", err)
	}
	if _, ok := accountEligibility(accVerify); !ok {
		t.Fatal("ProbeForAdd must populate eligibility on VALIDATION_REQUIRED")
	}

	// Auth invalidation sets token_status=reauth_required.
	mode.Store("unauth")
	accUnauth := newAccount("unauth@example.invalid", "Unauth User", tokenBlob(t, "unauth@example.invalid", true, "rt-u", tokenExp))
	if err := a.quota.ProbeForAdd(context.Background(), &accUnauth); err == nil {
		t.Fatal("expected error on 401")
	}
	if !accountTokenReauthRequired(accUnauth) {
		t.Fatalf("expected token_status=reauth_required on 401, got %q", getString(accUnauth, "token_status"))
	}
}
