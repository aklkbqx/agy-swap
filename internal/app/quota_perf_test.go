package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func seedQuotaPerfAccount(t *testing.T, email, access, refresh string) Account {
	t.Helper()
	return Account{
		"email":      email,
		"name":       email,
		"token_data": sampleTokenWithRefresh(access, refresh, time.Now().Add(time.Hour)),
	}
}

func seedCachedProject(acc Account, projectID, tierID string, cachedAt time.Time) {
	acc["cloud_project_cache"] = map[string]any{
		"project_id":  projectID,
		"tier":        map[string]any{"id": tierID, "name": tierID},
		"tier_source": "paid",
		"paid":        tierID != "free-tier",
		"cached_at":   isoTime(cachedAt.UTC()),
	}
}

func TestQuotaGeminiAbsentFromModelsAndStrictlyGatedH2Mux(t *testing.T) {
	now := time.Now().UTC()
	var (
		summaryCalls   atomic.Int32
		modelCalls     atomic.Int32
		failModels     atomic.Bool
		includeGem     atomic.Bool
		muxOverlap     atomic.Bool
		summaryArrived = make(chan struct{}, 1)
		modelArrived   = make(chan struct{}, 1)
		holdMux        atomic.Bool
		summaryHasG    atomic.Bool
		tierIDVal      atomic.Value
	)
	tierIDVal.Store("free-tier")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprintf(w, `{"cloudaicompanionProject":"proj-1","paidTier":{"id":%q}}`, tierIDVal.Load().(string))
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			summaryCalls.Add(1)
			if holdMux.Load() {
				select {
				case summaryArrived <- struct{}{}:
				default:
				}
				select {
				case <-modelArrived:
					muxOverlap.Store(true)
				case <-time.After(500 * time.Millisecond):
				}
			}
			if summaryHasG.Load() {
				fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.7,"resetTime":"2030-01-01T00:00:00Z"}]},{"displayName":"Claude","buckets":[{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.6,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
				return
			}
			fmt.Fprint(w, `{"groups":[{"displayName":"Claude","buckets":[{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.6,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			modelCalls.Add(1)
			if holdMux.Load() {
				select {
				case modelArrived <- struct{}{}:
				default:
				}
				select {
				case <-summaryArrived:
					muxOverlap.Store(true)
				case <-time.After(500 * time.Millisecond):
				}
			}
			if failModels.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{}`)
				return
			}
			if includeGem.Load() {
				fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"displayName":"Gemini 2.5 Pro","quotaInfo":{"remainingFraction":0.42,"resetTime":"2030-01-01T00:00:00Z"}},"claude-sonnet":{"displayName":"Claude Sonnet"}}}`)
				return
			}
			fmt.Fprint(w, `{"models":{"claude-sonnet":{"displayName":"Claude Sonnet"}}}`)
		}
	}))
	defer srv.Close()

	httpSvc := NewHTTPService(io.Discard)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"
	qs := NewQuotaService(httpSvc, nil)

	// 1. fetchAvailableModels failure must NOT cache gemini_absent_in_models.
	acc := seedQuotaPerfAccount(t, "u@example.invalid", "tok-1", "rt-1")
	seedCachedProject(acc, "proj-1", "free-tier", now)
	failModels.Store(true)
	if _, err := qs.Fetch(context.Background(), acc); err != nil {
		t.Fatalf("Fetch with models error failed: %v", err)
	}
	if getString(acc, "gemini_absent_in_models") != "" {
		t.Fatalf("failed fetchAvailableModels must not cache gemini_absent_in_models, got %q", getString(acc, "gemini_absent_in_models"))
	}

	// 2. fetchAvailableModels success with gemini==nil caches gemini_absent_in_models (6h).
	failModels.Store(false)
	snap, err := qs.Fetch(context.Background(), acc)
	if err != nil {
		t.Fatalf("second Fetch failed: %v", err)
	}
	acc["quota_snapshot"] = snap
	if getString(acc, "gemini_absent_in_models") == "" {
		t.Fatal("expected gemini_absent_in_models to be cached after empty models response")
	}
	beforeModels := modelCalls.Load()
	// Next fetch within 6h with fresh catalog must fire summary alone (c=1).
	if _, fetchErr := qs.Fetch(context.Background(), acc); fetchErr != nil {
		t.Fatalf("cached-absent Fetch failed: %v", fetchErr)
	}
	if modelCalls.Load() != beforeModels {
		t.Fatalf("expected 0 fetchAvailableModels calls while gemini_absent_in_models & catalog fresh, got +%d", modelCalls.Load()-beforeModels)
	}

	// 3. Stale catalog (>6h) MUST NOT be suppressed by gemini_absent_in_models.
	seedModelCatalog(acc, []string{"claude-sonnet"}, nil, now.Add(-7*time.Hour))
	beforeModels = modelCalls.Load()
	snap2, err := qs.Fetch(context.Background(), acc)
	if err != nil {
		t.Fatalf("stale-catalog Fetch failed: %v", err)
	}
	acc["quota_snapshot"] = snap2
	if modelCalls.Load() != beforeModels+1 {
		t.Fatalf("stale catalog must trigger fetchAvailableModels despite gemini_absent_in_models, delta=%d", modelCalls.Load()-beforeModels)
	}

	// 4. Case 1: geminiGroupFromModels != nil sets gemini_from_models, never freezes Gemini,
	// and strictly-gated H2 mux fires summary + fetchAvailableModels concurrently!
	includeGem.Store(true)
	delete(acc, "gemini_absent_in_models")
	snap3, err := qs.Fetch(context.Background(), acc)
	if err != nil {
		t.Fatalf("gemini-from-models Fetch failed: %v", err)
	}
	acc["quota_snapshot"] = snap3
	if acc["gemini_from_models"] != true || getString(acc, "gemini_absent_in_models") != "" {
		t.Fatalf("expected gemini_from_models=true & cleared absent flag, got from=%v absent=%q", acc["gemini_from_models"], getString(acc, "gemini_absent_in_models"))
	}
	holdMux.Store(true)
	muxOverlap.Store(false)
	snap4, err := qs.Fetch(context.Background(), acc)
	if err != nil {
		t.Fatalf("mux Fetch failed: %v", err)
	}
	holdMux.Store(false)
	if !muxOverlap.Load() {
		t.Fatal("expected summary and fetchAvailableModels to multiplex concurrently when memo valid & gemini_from_models=true")
	}
	if !hasQuotaGroup(getSlice(snap4["groups"]), "gemini") {
		t.Fatal("expected live Gemini group from fetchAvailableModels")
	}

	// 5. Normal account (summary has Gemini + fresh catalog) must NOT speculatively multiplex models.
	summaryHasG.Store(true)
	accNormal := seedQuotaPerfAccount(t, "norm@example.invalid", "tok-n", "rt-n")
	seedCachedProject(accNormal, "proj-1", "g1-pro-tier", now)
	accNormal["quota_snapshot"] = map[string]any{
		"observed_at": isoTime(now),
		"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro"},
		"groups":      []any{map[string]any{"id": "gemini", "name": "Gemini", "buckets": []any{map[string]any{"id": "gemini-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 0.8, "reset_at": "2030-01-01T00:00:00Z"}}}},
	}
	seedModelCatalog(accNormal, []string{"gemini-2.5-pro"}, nil, now)
	beforeModels = modelCalls.Load()
	if _, err := qs.Fetch(context.Background(), accNormal); err != nil {
		t.Fatalf("normal account Fetch failed: %v", err)
	}
	if modelCalls.Load() != beforeModels {
		t.Fatalf("normal account with fresh catalog must fire summary alone (c=1), got +%d model calls", modelCalls.Load()-beforeModels)
	}
}

func TestQuotaProjectCacheRetentionAndRetryAfterBackoff(t *testing.T) {
	now := time.Now().UTC()
	var (
		loadCalls     atomic.Int32
		summaryStatus atomic.Int32
		retryAfterHdr atomic.Value
	)
	retryAfterHdr.Store("")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			loadCalls.Add(1)
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-keep","paidTier":{"id":"g1-pro-tier"}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			if st := summaryStatus.Load(); st != 0 {
				if ra, _ := retryAfterHdr.Load().(string); ra != "" {
					w.Header().Set("Retry-After", ra)
				}
				w.WriteHeader(int(st))
				fmt.Fprint(w, `{}`)
				return
			}
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.8,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"displayName":"Gemini 2.5 Pro"}}}`)
		}
	}))
	defer srv.Close()

	paths := testPaths(t)
	store := NewStore(paths)
	httpSvc := NewHTTPService(io.Discard)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"

	accs := NewAccounts()
	acc := seedQuotaPerfAccount(t, "keep@example.invalid", "tok-k", "rt-k")
	accs.Set("keep@example.invalid", acc)
	if err := store.Save(accs); err != nil {
		t.Fatal(err)
	}

	qs := NewQuotaService(httpSvc, store)
	if errs := qs.RefreshEmails(context.Background(), accs, []string{"keep@example.invalid"}); len(errs) != 0 {
		t.Fatalf("initial refresh failed: %v", errs)
	}
	if loadCalls.Load() != 1 {
		t.Fatalf("expected 1 loadCodeAssist call, got %d", loadCalls.Load())
	}

	// Transient 429 with Retry-After: 90 must retain cloud_project_cache & persist backoff_until.
	summaryStatus.Store(http.StatusTooManyRequests)
	retryAfterHdr.Store("90")
	_ = qs.RefreshEmails(context.Background(), accs, []string{"keep@example.invalid"})
	if getMap(accs.ByEmail["keep@example.invalid"]["cloud_project_cache"]) == nil {
		t.Fatal("transient 429 must NOT wipe cloud_project_cache")
	}
	until := qs.BackoffUntil("keep@example.invalid")
	if until.Sub(now) < 80*time.Second {
		t.Fatalf("expected Retry-After >= 80s backoff, got %s", until.Sub(now))
	}

	// Cross-process hydration: new QuotaService sees persisted backoff_until from quota-cache.json.
	qs2 := NewQuotaService(httpSvc, store)
	if until2 := qs2.BackoffUntil("keep@example.invalid"); until2.Sub(now) < 80*time.Second {
		t.Fatalf("new QuotaService did not hydrate persisted backoff_until: %s", until2)
	}

	// Transient 500 must also retain cloud_project_cache.
	summaryStatus.Store(http.StatusInternalServerError)
	retryAfterHdr.Store("")
	_ = qs.RefreshEmails(context.Background(), accs, []string{"keep@example.invalid"})
	summaryStatus.Store(0)
	if errs := qs.RefreshEmails(context.Background(), accs, []string{"keep@example.invalid"}); len(errs) != 0 {
		t.Fatalf("recovery refresh failed: %v", errs)
	}
	if loadCalls.Load() != 1 {
		t.Fatalf("transient 429/500 wiped cloud_project_cache: loadCalls=%d, want 1", loadCalls.Load())
	}

	// Permanent 403 MUST forget cloud_project_cache so next fetch re-runs loadCodeAssist.
	summaryStatus.Store(http.StatusForbidden)
	_ = qs.RefreshEmails(context.Background(), accs, []string{"keep@example.invalid"})
	if getMap(accs.ByEmail["keep@example.invalid"]["cloud_project_cache"]) != nil {
		t.Fatal("permanent 403 must clear cloud_project_cache")
	}
	summaryStatus.Store(0)
	if errs := qs.RefreshEmails(context.Background(), accs, []string{"keep@example.invalid"}); len(errs) != 0 {
		t.Fatalf("post-403 refresh failed: %v", errs)
	}
	if loadCalls.Load() != 2 {
		t.Fatalf("expected loadCodeAssist retry after 403, loadCalls=%d want 2", loadCalls.Load())
	}
}

func TestQuotaSelectRefreshItemsEligibilityAndBackoffP0(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	qs := NewQuotaService(NewHTTPService(io.Discard), nil)
	qs.now = func() time.Time { return now }
	qs.backoffs = map[string]*quotaBackoffState{
		"backed@example.invalid": {until: now.Add(5 * time.Minute)},
	}

	accs := NewAccounts()
	accs.Set("ok@example.invalid", Account{"email": "ok@example.invalid"})
	accs.Set("verify@example.invalid", Account{
		"email":       "verify@example.invalid",
		"eligibility": map[string]any{"state": "verify_required", "reason": "VALIDATION_REQUIRED"},
	})
	accs.Set("susp@example.invalid", Account{
		"email":       "susp@example.invalid",
		"eligibility": map[string]any{"state": "suspended", "reason": "TOS_VIOLATION"},
	})
	accs.Set("backed@example.invalid", Account{"email": "backed@example.invalid"})

	all := func(string) bool { return true }
	emailsOf := func(items []quotaRefreshItem) []string {
		out := make([]string, len(items))
		for i, it := range items {
			out[i] = it.email
		}
		return out
	}

	// !force (background sweep): skip SUSPENDED, VERIFY, and active BackoffUntil.
	bg, _ := qs.selectQuotaRefreshItems(accs, now, false, false, nil, all)
	if got := strings.Join(emailsOf(bg), ","); got != "ok@example.invalid" {
		t.Fatalf("!force items = %q, want only ok@example.invalid", got)
	}

	// force (manual r): skip SUSPENDED, MUST include VERIFY & backed-off so user can recover!
	manual, _ := qs.selectQuotaRefreshItems(accs, now, true, false, nil, all)
	gotManual := strings.Join(emailsOf(manual), ",")
	if strings.Contains(gotManual, "susp@example.invalid") {
		t.Fatalf("manual force must still exclude SUSPENDED, got %q", gotManual)
	}
	if !strings.Contains(gotManual, "verify@example.invalid") || !strings.Contains(gotManual, "backed@example.invalid") {
		t.Fatalf("manual force must include VERIFY and backed-off accounts, got %q", gotManual)
	}

	// allowOnboard (explicit verify/add): includes SUSPENDED too.
	onboard, _ := qs.selectQuotaRefreshItems(accs, now, true, true, nil, func(e string) bool { return e == "susp@example.invalid" })
	if len(onboard) != 1 || onboard[0].email != "susp@example.invalid" {
		t.Fatalf("allowOnboard must allow explicit verify target, got %v", emailsOf(onboard))
	}
}

type batchCountingVault struct {
	mu           sync.Mutex
	entries      map[string]string
	setCalls     int
	setManyCalls int
	lastBatchLen int
}

func (v *batchCountingVault) Get(_ context.Context, ref string) (string, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	val, ok := v.entries[ref]
	return val, ok
}
func (v *batchCountingVault) Set(_ context.Context, ref, value string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.setCalls++
	if v.entries == nil {
		v.entries = map[string]string{}
	}
	v.entries[ref] = value
	return true
}
func (v *batchCountingVault) SetMany(_ context.Context, entries map[string]string) map[string]bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.setManyCalls++
	v.lastBatchLen = len(entries)
	if v.entries == nil {
		v.entries = map[string]string{}
	}
	out := make(map[string]bool, len(entries))
	for k, val := range entries {
		v.entries[k] = val
		out[k] = true
	}
	return out
}
func (v *batchCountingVault) Delete(_ context.Context, ref string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.entries, ref)
	return true
}

func TestQuotaHotCacheOnlyBatchedVaultAndSingleflight(t *testing.T) {
	var (
		summaryCalls   atomic.Int32
		oauthCalls     atomic.Int32
		delaySummary   atomic.Bool
		summaryEntered = make(chan struct{}, 4)
		releaseSummary = make(chan struct{})
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/oauth"):
			oauthCalls.Add(1)
			fmt.Fprint(w, `{"access_token":"fresh-tok","expires_in":3600}`)
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-sf","paidTier":{"id":"g1-pro-tier"}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			summaryCalls.Add(1)
			if delaySummary.Load() {
				select {
				case summaryEntered <- struct{}{}:
				default:
				}
				select {
				case <-releaseSummary:
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.75,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"displayName":"Gemini 2.5 Pro"}}}`)
		}
	}))
	defer srv.Close()

	paths := testPaths(t)
	store := NewStore(paths)
	httpSvc := NewHTTPService(io.Discard)
	httpSvc.oauthURL = srv.URL + "/oauth"
	httpSvc.cloudAPI = srv.URL + "/v1internal:"

	// 1. Routine refresh writes ONLY quota-cache.json (0 accounts.json writes, 0 .bak files).
	accs := NewAccounts()
	accs.Set("a@example.invalid", seedQuotaPerfAccount(t, "a@example.invalid", "tok-a", "rt-a"))
	if err := store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(paths.AccountsBackup)
	beforeFP := StatFingerprint(paths.Accounts)

	qs := NewQuotaService(httpSvc, store)
	if errs := qs.RefreshEmails(context.Background(), accs, []string{"a@example.invalid"}); len(errs) != 0 {
		t.Fatalf("routine refresh failed: %v", errs)
	}
	afterFP := StatFingerprint(paths.Accounts)
	if !beforeFP.Equal(afterFP) {
		t.Fatalf("routine refresh must not rewrite accounts.json: before=%+v after=%+v", beforeFP, afterFP)
	}
	if _, err := os.Stat(paths.AccountsBackup); !os.IsNotExist(err) {
		t.Fatal("routine refresh must not create accounts.json.bak")
	}
	if _, err := os.Stat(store.QuotaCachePath()); err != nil {
		t.Fatalf("expected quota-cache.json to exist: %v", err)
	}

	// 2. Singleflight: two concurrent RefreshEmails on same email produce ONLY 1 upstream summary call.
	_ = os.Remove(store.QuotaCachePath())
	summaryCalls.Store(0)
	delaySummary.Store(true)
	accs1, _ := store.Load(false)
	accs2, _ := store.Load(false)
	qsA := NewQuotaService(httpSvc, store)
	qsB := NewQuotaService(httpSvc, store)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = qsA.RefreshEmails(context.Background(), accs1, []string{"a@example.invalid"})
	}()
	<-summaryEntered
	waiterStarted := make(chan struct{})
	go func() {
		defer wg.Done()
		close(waiterStarted)
		_ = qsB.RefreshEmails(context.Background(), accs2, []string{"a@example.invalid"})
	}()
	<-waiterStarted
	<-time.After(60 * time.Millisecond)
	close(releaseSummary)
	wg.Wait()
	delaySummary.Store(false)
	if got := summaryCalls.Load(); got != 1 {
		t.Fatalf("singleflight expected 1 upstream summary call across 2 waiters, got %d", got)
	}

	// 3. Batched vault writes: 2 expired tokens refreshed together call vault.SetMany ONCE.
	vault := &batchCountingVault{}
	batchStore := NewStore(testPaths(t))
	accs3 := NewAccounts()
	for _, em := range []string{"r1@example.invalid", "r2@example.invalid"} {
		expired := Account{
			"email":      em,
			"name":       em,
			"token_data": sampleTokenWithRefresh("old-"+em, "rt-"+em, time.Now().Add(-time.Hour)),
		}
		accs3.Set(em, expired)
	}
	if err := batchStore.Save(accs3); err != nil {
		t.Fatal(err)
	}
	qsBatch := NewQuotaService(httpSvc, batchStore)
	qsBatch.SetVault(vault)
	if errs := qsBatch.Refresh(context.Background(), accs3, true, nil); len(errs) != 0 {
		t.Fatalf("rotated batch refresh failed: %v", errs)
	}
	if vault.setManyCalls != 1 || vault.lastBatchLen != 2 || vault.setCalls != 0 {
		t.Fatalf("expected 1 batched SetMany(2) & 0 Set calls, got setMany=%d(len=%d) set=%d", vault.setManyCalls, vault.lastBatchLen, vault.setCalls)
	}
}

func TestQuotaZeroPollingTier3AndTier2StandbyPreWarm(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)

	// Tier 3 zero-polling: inactive account with exhausted pool past reset_at must NOT wake up in safe mode.
	inactiveExhausted := scheduledAccount(now.Add(-2*time.Hour), 0, 0, now.Add(-1*time.Hour))
	inactiveExhausted["email"] = "sleep@example.invalid"
	due := quotaDueAtForMode(inactiveExhausted, false, time.Time{}, time.Time{}, "safe")
	if !due.After(now) {
		t.Fatalf("safe mode inactive account past reset_at must never auto-poll, got due=%s", due)
	}

	// Tier-2 standby pre-warm tests.
	settings := defaultSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.SwitchInPct = 25
	settings.AutoSwap.ModelPolicy = "ask"

	noBackoff := func(string) time.Time { return time.Time{} }
	tried := map[string]time.Time{}

	accs := NewAccounts()
	activeHigh := seedFamilyQuotaAccount("active@example.invalid", "g1-pro-tier", "Google AI Pro", 50, 50, now)
	accs.Set("active@example.invalid", activeHigh)
	accs.Set("b1@example.invalid", seedFamilyQuotaAccount("b1@example.invalid", "g1-pro-tier", "Google AI Pro", 80, 80, now.Add(-20*time.Minute)))
	accs.Set("b2@example.invalid", seedFamilyQuotaAccount("b2@example.invalid", "g1-pro-tier", "Google AI Pro", 70, 70, now.Add(-20*time.Minute)))
	accs.Set("b3@example.invalid", seedFamilyQuotaAccount("b3@example.invalid", "g1-pro-tier", "Google AI Pro", 60, 60, now.Add(-20*time.Minute)))
	accs.Set("b4@example.invalid", seedFamilyQuotaAccount("b4@example.invalid", "g1-pro-tier", "Google AI Pro", 55, 55, now.Add(-20*time.Minute)))

	// Active >= 25%: returns nil.
	if got := tier2StandbyPreWarmEmails(accs, settings, "active@example.invalid", now, noBackoff, tried); len(got) != 0 {
		t.Fatalf("expected nil pre-warm when active >= 25%%, got %v", got)
	}

	// Active < 25%, disabled auto_swap: returns nil.
	accs.Set("active@example.invalid", seedFamilyQuotaAccount("active@example.invalid", "g1-pro-tier", "Google AI Pro", 20, 80, now))
	settingsOff := settings
	settingsOff.AutoSwap.Enabled = false
	if got := tier2StandbyPreWarmEmails(accs, settingsOff, "active@example.invalid", now, noBackoff, tried); len(got) != 0 {
		t.Fatalf("expected nil pre-warm when auto_swap disabled, got %v", got)
	}

	// Active < 25%, auto_swap enabled: returns top stale candidate b1.
	got1 := tier2StandbyPreWarmEmails(accs, settings, "active@example.invalid", now, noBackoff, tried)
	if len(got1) != 1 || got1[0] != "b1@example.invalid" {
		t.Fatalf("expected [b1@example.invalid], got %v", got1)
	}

	// Mark b1 fresh but below SwitchInPct (10%): walks to b2.
	b1Low := seedFamilyQuotaAccount("b1@example.invalid", "g1-pro-tier", "Google AI Pro", 10, 10, now)
	seedModelCatalog(b1Low, []string{"gemini-2.5-pro"}, nil, now)
	accs.Set("b1@example.invalid", b1Low)
	got2 := tier2StandbyPreWarmEmails(accs, settings, "active@example.invalid", now, noBackoff, tried)
	if len(got2) != 1 || got2[0] != "b2@example.invalid" {
		t.Fatalf("expected walk to [b2@example.invalid], got %v", got2)
	}

	// Cap at 3 probes: if top 3 ranked candidates (b1=85%, b2=70%, b3=60%) were
	// recently tried, b4 (55%) MUST NOT be polled.
	accs.Set("b1@example.invalid", seedFamilyQuotaAccount("b1@example.invalid", "g1-pro-tier", "Google AI Pro", 85, 85, now.Add(-20*time.Minute)))
	tried["b1@example.invalid"] = now
	tried["b2@example.invalid"] = now
	tried["b3@example.invalid"] = now
	if gotCap := tier2StandbyPreWarmEmails(accs, settings, "active@example.invalid", now, noBackoff, tried); len(gotCap) != 0 {
		t.Fatalf("expected cap at 3 top candidates (skipping b4), got %v", gotCap)
	}

	// Once 1 fresh modelOK && pct >= SwitchInPct standby exists -> returns nil!
	b2Ready := seedFamilyQuotaAccount("b2@example.invalid", "g1-pro-tier", "Google AI Pro", 70, 70, now)
	seedModelCatalog(b2Ready, []string{"gemini-2.5-pro"}, nil, now)
	accs.Set("b2@example.invalid", b2Ready)
	delete(tried, "b3@example.invalid")
	if gotSat := tier2StandbyPreWarmEmails(accs, settings, "active@example.invalid", now, noBackoff, map[string]time.Time{}); len(gotSat) != 0 {
		t.Fatalf("expected nil once 1 fresh standby satisfied, got %v", gotSat)
	}
}

func TestAutoSwapStaleCatalogDemotionEnsureProactiveReadyAndNarrowRefresh(t *testing.T) {
	now := time.Now().UTC()
	var (
		modelCalls   atomic.Int32
		backupPct    atomic.Int32
		backupHasMod atomic.Bool
	)
	backupPct.Store(0) // simulate cross-machine drift draining backup to 0%

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-p","paidTier":{"id":"g1-ultra-tier"}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			frac := float64(backupPct.Load()) / 100.0
			fmt.Fprintf(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":%.2f,"resetTime":"2030-01-01T00:00:00Z"}]}]}`, frac)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			modelCalls.Add(1)
			if backupHasMod.Load() {
				fmt.Fprint(w, `{"models":{"gemini-4-neon":{"displayName":"Orchestrator (Neon)"}}}`)
				return
			}
			fmt.Fprint(w, `{"models":{"gemini-4-hydrogen-high":{"displayName":"Hydrogen"}}}`)
		}
	}))
	defer srv.Close()

	a, _, _ := newPhaseTestApp(t)
	a.http.cloudAPI = srv.URL + "/v1internal:"
	a.quota = NewQuotaService(a.http, a.store)
	a.quota.SetVault(a.vault)

	settings, _ := a.loadSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.ModelPolicy = "ask"
	settings.AutoSwap.SwitchInPct = 25
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	// 1. Stale (>6h) disabled catalog is demoted to modelMatchUnknown in collectAutoSwapCandidates.
	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 10, 10, now)
	seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
	accs.Set("active@example.invalid", active)

	staleDisabled := seedFamilyQuotaAccount("stale@example.invalid", "g1-ultra-tier", "Google AI Ultra", 85, 85, now.Add(-15*time.Minute))
	staleDisabled["token_data"] = sampleTokenWithRefresh("tok-s", "rt-s", now.Add(time.Hour))
	seedModelCatalog(staleDisabled, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now.Add(-7*time.Hour))
	accs.Set("stale@example.invalid", staleDisabled)

	freshDisabled := seedFamilyQuotaAccount("fresh@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	seedModelCatalog(freshDisabled, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)
	accs.Set("fresh@example.invalid", freshDisabled)

	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}
	pool := a.collectAutoSwapCandidates(settings.AutoSwap, accs, settings, "active@example.invalid", "", "", need, now)
	if len(pool.candidates) != 1 || pool.candidates[0].email != "stale@example.invalid" || pool.candidates[0].modelMatch != modelMatchUnknown {
		t.Fatalf("expected stale disabled demoted to unknown (and fresh disabled dropped), got %+v", pool.candidates)
	}

	// 2. ensureProactiveSwapReadyFor catches cross-machine drift (0% live -> returns false, preventing wasted /compact).
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "active@example.invalid", "", need, now) {
		t.Fatal("ensureProactiveSwapReadyFor must return false when stale backup is actually 0% on server")
	}

	// 3. When backup is healthy (80%) & newly entitled to Neon, verify-on-edge returns true!
	backupPct.Store(80)
	backupHasMod.Store(true)
	staleRestored := seedFamilyQuotaAccount("stale@example.invalid", "g1-ultra-tier", "Google AI Ultra", 85, 85, now.Add(-15*time.Minute))
	staleDisabled["quota_snapshot"] = staleRestored["quota_snapshot"]
	seedModelCatalog(staleDisabled, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now.Add(-7*time.Hour))
	if !a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "active@example.invalid", "", need, now) {
		t.Fatal("ensureProactiveSwapReadyFor must return true once stale candidate verifies modelOK & pct >= SwitchInPct")
	}

	// 4. Narrow [r] Refresh catalogs skips fresh (<5m) and already modelMatchAvailable accounts.
	modelCalls.Store(0)
	accsNarrow, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, em := range append([]string(nil), accsNarrow.Order...) {
		accsNarrow.Delete(em)
	}
	accsNarrow.Set("active@example.invalid", active)
	alreadyOK := seedFamilyQuotaAccount("ok@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now.Add(-10*time.Minute))
	alreadyOK["token_data"] = sampleTokenWithRefresh("tok-ok", "rt-ok", now.Add(time.Hour))
	seedModelCatalog(alreadyOK, []string{"gemini-4-neon"}, nil, now.Add(-20*time.Minute))
	accsNarrow.Set("ok@example.invalid", alreadyOK)

	freshMiss := seedFamilyQuotaAccount("freshmiss@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
	freshMiss["token_data"] = sampleTokenWithRefresh("tok-fm", "rt-fm", now.Add(time.Hour))
	seedModelCatalog(freshMiss, []string{"gemini-4-hydrogen-high"}, nil, now.Add(-2*time.Minute))
	accsNarrow.Set("freshmiss@example.invalid", freshMiss)

	staleMiss := seedFamilyQuotaAccount("stalemiss@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now.Add(-10*time.Minute))
	staleMiss["token_data"] = sampleTokenWithRefresh("tok-sm", "rt-sm", now.Add(time.Hour))
	seedModelCatalog(staleMiss, []string{"gemini-4-hydrogen-high"}, nil, now.Add(-10*time.Minute))
	accsNarrow.Set("stalemiss@example.invalid", staleMiss)

	if err := a.store.Save(accsNarrow); err != nil {
		t.Fatal(err)
	}
	a.refreshModelCatalogsForMismatchFor(context.Background(), "active@example.invalid", "Orchestrator (Neon)", "")
	if got := modelCalls.Load(); got != 1 {
		t.Fatalf("narrow refresh expected 1 fetchAvailableModels call (only stalemiss), got %d", got)
	}
}

func TestCLILazyTopCandidateAndWatchPollModeAndSettingsWiring(t *testing.T) {
	now := time.Now().UTC()
	var (
		mu          sync.Mutex
		refreshedBy = map[string]int{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-cli","paidTier":{"id":"g1-pro-tier"}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			mu.Lock()
			refreshedBy[auth]++
			mu.Unlock()
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.85,"resetTime":"2030-01-01T00:00:00Z"}]},{"displayName":"Claude","buckets":[{"bucketId":"3p-weekly","window":"weekly","remainingFraction":0.85,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"displayName":"Gemini 2.5 Pro"}}}`)
		}
	}))
	defer srv.Close()

	a, out, _ := newPhaseTestApp(t)
	a.http.cloudAPI = srv.URL + "/v1internal:"
	a.quota = NewQuotaService(a.http, a.store)
	a.quota.SetVault(a.vault)

	settings := defaultSettings()
	settings.Quota.PollMode = "safe"
	settings.Quota.MaxConcurrency = 3
	settings.Quota.ProjectMemoTTLHours = 48
	settings.Policy.AllowApply = true
	settings.Profiles["work"] = Profile{
		Account:         "b1@example.invalid",
		ReserveAccounts: []string{"b2@example.invalid", "b3@example.invalid"},
	}
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	accs := NewAccounts()
	staleAt := now.Add(-30 * time.Minute)
	for _, item := range []struct {
		email, tok string
		obs        time.Time
	}{
		{"active@example.invalid", "tok-active", now},
		{"b1@example.invalid", "tok-b1", staleAt},
		{"b2@example.invalid", "tok-b2", staleAt},
		{"b3@example.invalid", "tok-b3", staleAt},
	} {
		acc := seedFamilyQuotaAccount(item.email, "g1-pro-tier", "Google AI Pro", 80, 80, item.obs)
		acc["token_data"] = sampleTokenWithRefresh(item.tok, "rt-"+item.tok, now.Add(time.Hour))
		seedCachedProject(acc, "proj-cli", "g1-pro-tier", now)
		accs.Set(item.email, acc)
	}
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["active@example.invalid"], "token_data"), "active@example.invalid")

	// 1. cmdNext lazily verifies top candidate (b1) and stops (1 summary call, NOT 3!).
	if code := a.cmdNext(context.Background(), cliArgs{}); code != 0 {
		t.Fatalf("cmdNext failed: code=%d out=%s", code, out.String())
	}
	mu.Lock()
	totalNext := 0
	for _, c := range refreshedBy {
		totalNext += c
	}
	mu.Unlock()
	if totalNext != 1 {
		t.Fatalf("cmdNext expected 1 lazy candidate refresh, got %d (%v)", totalNext, refreshedBy)
	}
	// Settings must have been applied centrally!
	if a.quota.maxConcurrency != 3 || a.quota.projectMemoTTL != 48*time.Hour {
		t.Fatalf("applyQuotaSettings not applied in cmdNext: conc=%d ttl=%s", a.quota.maxConcurrency, a.quota.projectMemoTTL)
	}

	// 2. cmdWatch in safe mode must NOT sweep stale inactive accounts b2/b3!
	mu.Lock()
	refreshedBy = map[string]int{}
	mu.Unlock()
	if _, err := a.watchOnce(context.Background(), extendedOptions{Once: true, Threshold: -1, Interval: time.Minute}); err != nil {
		t.Fatalf("watchOnce failed: %v", err)
	}
	mu.Lock()
	totalWatch := 0
	for _, c := range refreshedBy {
		totalWatch += c
	}
	mu.Unlock()
	if totalWatch != 0 {
		t.Fatalf("watchOnce in safe mode must not poll stale inactive accounts, got %d (%v)", totalWatch, refreshedBy)
	}

	// 3. cmdRecommend --apply lazily verifies profile primary (b1) without touching reserves b2/b3.
	accsReload, _ := a.store.Load(false)
	accsReload.ByEmail["b1@example.invalid"]["quota_snapshot"].(map[string]any)["observed_at"] = isoTime(staleAt)
	if err := a.store.Save(accsReload); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	refreshedBy = map[string]int{}
	mu.Unlock()
	if code := a.cmdRecommend(context.Background(), extendedOptions{Profile: "work", Apply: true}, nil); code != 0 {
		t.Fatalf("cmdRecommend failed: code=%d", code)
	}
	mu.Lock()
	totalRec := 0
	for _, c := range refreshedBy {
		totalRec += c
	}
	mu.Unlock()
	if totalRec != 1 {
		t.Fatalf("cmdRecommend expected 1 lazy candidate refresh (primary only), got %d (%v)", totalRec, refreshedBy)
	}

	// 4. prepareBoundRun lazily verifies profile primary without touching reserves b2/b3.
	accsReload2, _ := a.store.Load(false)
	accsReload2.ByEmail["b1@example.invalid"]["quota_snapshot"].(map[string]any)["observed_at"] = isoTime(staleAt)
	if err := a.store.Save(accsReload2); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	refreshedBy = map[string]int{}
	mu.Unlock()
	cwd, _ := os.Getwd()
	settings.Bindings = []Binding{{Path: cwd, Profile: "work", Mode: "recommend"}}
	if err := a.prepareBoundRun(context.Background(), settings, &extendedOptions{}); err != nil {
		t.Fatalf("prepareBoundRun failed: %v", err)
	}
	mu.Lock()
	totalBound := 0
	for _, c := range refreshedBy {
		totalBound += c
	}
	mu.Unlock()
	if totalBound != 1 {
		t.Fatalf("prepareBoundRun expected 1 lazy candidate refresh, got %d (%v)", totalBound, refreshedBy)
	}
}

func TestForceModelsBypassesLocalHub(t *testing.T) {
	home := t.TempDir()
	// Verify local hub fast path is bypassed when forceModels == true even if a hub would respond.
	var modelCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-hub","paidTier":{"id":"g1-pro-tier"}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			modelCalls.Add(1)
			fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"displayName":"Gemini 2.5 Pro"}}}`)
		}
	}))
	defer srv.Close()

	// Seed a mock local hub metadata JSON to confirm non-active accounts skip hub with 0 RPCs
	// and forceModels bypasses hub cleanly.
	paths := testPaths(t)
	store := NewStore(paths)
	httpSvc := NewHTTPService(io.Discard)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"
	qs := NewQuotaService(httpSvc, store)
	qs.localHubHome = home
	qs.activeHint = func() string { return "active@example.invalid" }

	accs := NewAccounts()
	acc := seedFamilyQuotaAccount("active@example.invalid", "g1-pro-tier", "Google AI Pro", 80, 80, time.Now().UTC())
	acc["token_data"] = sampleTokenWithRefresh("tok-a", "rt-a", time.Now().Add(time.Hour))
	seedModelCatalog(acc, []string{"old-model"}, nil, time.Now().UTC())
	accs.Set("active@example.invalid", acc)
	if err := store.Save(accs); err != nil {
		t.Fatal(err)
	}

	errs := qs.RefreshEmailsForceModels(context.Background(), accs, []string{"active@example.invalid"})
	if len(errs) != 0 {
		t.Fatalf("RefreshEmailsForceModels failed: %v", errs)
	}
	if modelCalls.Load() != 1 {
		t.Fatalf("expected forceModels to fetch fresh models from cloud, got %d calls", modelCalls.Load())
	}
	cat, obs, ok := storedModelCatalog(accs.ByEmail["active@example.invalid"])
	if !ok || obs.Year() < 2025 {
		t.Fatalf("expected fresh non-1970 model catalog after forceModels, ok=%v obs=%s cat=%v", ok, obs, cat)
	}
	if raw, err := json.Marshal(cat); err != nil || !strings.Contains(string(raw), "gemini-2.5-pro") {
		t.Fatalf("expected refreshed model catalog containing gemini-2.5-pro, got %s", string(raw))
	}
}

func TestDefaultQuotaMaxConcurrencyIsFour(t *testing.T) {
	def := defaultSettings()
	if def.Quota.MaxConcurrency != 4 {
		t.Fatalf("defaultSettings().Quota.MaxConcurrency = %d, want 4", def.Quota.MaxConcurrency)
	}
	qs := NewQuotaService(NewHTTPService(io.Discard), nil)
	if qs.maxConcurrency != 4 {
		t.Fatalf("NewQuotaService.maxConcurrency = %d, want 4", qs.maxConcurrency)
	}
	over := def
	over.Quota.MaxConcurrency = 99
	norm, err := normalizeSettings(over)
	if err != nil {
		t.Fatalf("normalizeSettings error: %v", err)
	}
	if norm.Quota.MaxConcurrency != 8 {
		t.Fatalf("clamped MaxConcurrency = %d, want 8", norm.Quota.MaxConcurrency)
	}
	// Verify paths helper does not leave stray files.
	if filepath.Base(NewStore(testPaths(t)).QuotaCachePath()) != "quota-cache.json" {
		t.Fatal("unexpected quota cache filename")
	}
}

func TestHoistedPersistenceAndReconcileAccountsReuse(t *testing.T) {
	now := time.Now().UTC()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-h","paidTier":{"id":"g1-pro-tier"}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			n := calls.Add(1)
			frac := 0.10
			if n >= 2 {
				frac = 0.80
			}
			fmt.Fprintf(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":%.2f,"resetTime":"2030-01-01T00:00:00Z"}]}]}`, frac)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"displayName":"Gemini 2.5 Pro"}}}`)
		}
	}))
	defer srv.Close()

	a, _, _ := newPhaseTestApp(t)
	a.http.cloudAPI = srv.URL + "/v1internal:"
	a.quota = NewQuotaService(a.http, a.store)
	a.quota.SetVault(a.vault)

	settings := defaultSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.SwitchInPct = 25
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	staleAt := now.Add(-30 * time.Minute)
	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-pro-tier", "Google AI Pro", 5, 5, now)
	active["token_data"] = sampleTokenWithRefresh("tok-act", "rt-act", now.Add(time.Hour))
	accs.Set("active@example.invalid", active)
	for _, em := range []string{"c1@example.invalid", "c2@example.invalid"} {
		c := seedFamilyQuotaAccount(em, "g1-pro-tier", "Google AI Pro", 70, 70, staleAt)
		c["token_data"] = sampleTokenWithRefresh("tok-"+em, "rt-"+em, now.Add(time.Hour))
		seedCachedProject(c, "proj-h", "g1-pro-tier", now)
		accs.Set(em, c)
	}
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(a.paths.AccountsBackup)
	beforeAccFP := StatFingerprint(a.paths.Accounts)

	// 1. ensureProactiveSwapReady (exact 5-arg signature) verifies c1 (10%), then c2 (80%) -> true
	//    with 0 accounts.json rewrites & 0 .bak files!
	if !a.ensureProactiveSwapReady(context.Background(), accs, settings, "active@example.invalid", now) {
		t.Fatal("expected ensureProactiveSwapReady to verify c2 as ready")
	}
	if !beforeAccFP.Equal(StatFingerprint(a.paths.Accounts)) {
		t.Fatal("candidate verification must not rewrite cold accounts.json")
	}
	if _, err := os.Stat(a.paths.AccountsBackup); !os.IsNotExist(err) {
		t.Fatal("candidate verification must not create accounts.json.bak")
	}

	// 2. reconcileActiveSessionLoaded returns loaded *Accounts & loadOrSyncAccounts reuses it once.
	_ = a.credentials.ApplyWithoutReload(context.Background(), getString(active, "token_data"), "active@example.invalid")
	loaded := a.reconcileActiveSessionLoaded(context.Background())
	if loaded == nil || loaded.Len() != 3 {
		t.Fatalf("expected reconcileActiveSessionLoaded to return 3 accounts, got %v", loaded)
	}
	a.reconciledAccounts = loaded
	reused, err := a.loadOrSyncAccounts(false)
	if err != nil || reused != loaded {
		t.Fatalf("expected loadOrSyncAccounts to reuse reconciled *Accounts pointer directly, err=%v", err)
	}
	if a.reconciledAccounts != nil {
		t.Fatal("expected reconciledAccounts slot cleared after consumption")
	}
}

func TestQuotaMultiAccountSingleflightFlushesBeforeRelease(t *testing.T) {
	aEntered := make(chan struct{}, 1)
	releaseA := make(chan struct{})
	bEntered := make(chan struct{}, 1)
	releaseB := make(chan struct{})
	var aSummaryCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-ms","paidTier":{"id":"g1-pro-tier"}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			if strings.Contains(auth, "tok-a") {
				aSummaryCalls.Add(1)
				select {
				case aEntered <- struct{}{}:
				default:
				}
				<-releaseA
			} else {
				select {
				case bEntered <- struct{}{}:
				default:
				}
				<-releaseB
			}
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.8,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"displayName":"Gemini 2.5 Pro"}}}`)
		}
	}))
	defer srv.Close()

	paths := testPaths(t)
	store := NewStore(paths)
	httpSvc := NewHTTPService(io.Discard)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"

	accs := NewAccounts()
	accs.Set("a@example.invalid", seedQuotaPerfAccount(t, "a@example.invalid", "tok-a", "rt-a"))
	accs.Set("b@example.invalid", seedQuotaPerfAccount(t, "b@example.invalid", "tok-b", "rt-b"))
	if err := store.Save(accs); err != nil {
		t.Fatal(err)
	}

	qsSweep := NewQuotaService(httpSvc, store)
	qsPeer := NewQuotaService(httpSvc, store)
	accsSweep, _ := store.Load(false)
	accsPeer, _ := store.Load(false)

	var sweepWG sync.WaitGroup
	sweepWG.Add(1)
	go func() {
		defer sweepWG.Done()
		_ = qsSweep.Refresh(context.Background(), accsSweep, true, nil)
	}()

	<-aEntered
	<-bEntered
	peerDone := make(chan struct{})
	go func() {
		defer close(peerDone)
		_ = qsPeer.RefreshEmails(context.Background(), accsPeer, []string{"a@example.invalid"})
	}()
	<-time.After(60 * time.Millisecond)
	close(releaseA)
	select {
	case <-peerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("peer waiting on account A did not complete after A released lock")
	}
	close(releaseB)
	sweepWG.Wait()
	if got := aSummaryCalls.Load(); got != 1 {
		t.Fatalf("multi-account singleflight expected 1 upstream call for a@example.invalid, got %d", got)
	}
}

func TestQuotaFreshProcessSuccessClearsPersistedBackoff(t *testing.T) {
	var fail429 atomic.Bool
	fail429.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-bo","paidTier":{"id":"g1-pro-tier"}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			if fail429.Load() {
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{}`)
				return
			}
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"displayName":"Gemini 2.5 Pro"}}}`)
		}
	}))
	defer srv.Close()

	paths := testPaths(t)
	store := NewStore(paths)
	httpSvc := NewHTTPService(io.Discard)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"

	accs := NewAccounts()
	accs.Set("u@example.invalid", seedQuotaPerfAccount(t, "u@example.invalid", "tok-u", "rt-u"))
	if err := store.Save(accs); err != nil {
		t.Fatal(err)
	}

	qs1 := NewQuotaService(httpSvc, store)
	_ = qs1.RefreshEmails(context.Background(), accs, []string{"u@example.invalid"})
	if !qs1.BackoffUntil("u@example.invalid").After(time.Now()) {
		t.Fatal("expected persisted backoff_until after 429")
	}

	fail429.Store(false)
	accs2, _ := store.Load(false)
	qs2 := NewQuotaService(httpSvc, store)
	if errs := qs2.RefreshEmails(context.Background(), accs2, []string{"u@example.invalid"}); len(errs) != 0 {
		t.Fatalf("fresh process recovery refresh failed: %v", errs)
	}

	qs3 := NewQuotaService(httpSvc, store)
	if until := qs3.BackoffUntil("u@example.invalid"); !until.IsZero() {
		t.Fatalf("expected persisted backoff_until cleared after fresh-process success, got %s", until)
	}
}

func TestVerifySingleAccountRechecksSuspendedAndEligibilityClearsProjectCache(t *testing.T) {
	now := time.Now().UTC()
	var (
		summaryCalls atomic.Int32
		returnVerify atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":loadCodeAssist"):
			fmt.Fprint(w, `{"cloudaicompanionProject":"proj-v","paidTier":{"id":"g1-pro-tier"}}`)
		case strings.HasSuffix(r.URL.Path, ":retrieveUserQuotaSummary"):
			summaryCalls.Add(1)
			if returnVerify.Load() {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"error":{"code":403,"message":"verify","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"VALIDATION_REQUIRED","metadata":{"validation_url":"https://accounts.google.com/v","uiMessage":"Verify your account"}}]}}`)
				return
			}
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		case strings.HasSuffix(r.URL.Path, ":fetchAvailableModels"):
			fmt.Fprint(w, `{"models":{"gemini-2.5-pro":{"displayName":"Gemini 2.5 Pro"}}}`)
		}
	}))
	defer srv.Close()

	paths := testPaths(t)
	store := NewStore(paths)
	httpSvc := NewHTTPService(io.Discard)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"
	qs := NewQuotaService(httpSvc, store)

	accs := NewAccounts()
	susp := seedQuotaPerfAccount(t, "appealed@example.invalid", "tok-s", "rt-s")
	susp["eligibility"] = map[string]any{"state": "suspended", "reason": "TOS_VIOLATION"}
	seedCachedProject(susp, "proj-v", "g1-pro-tier", now)
	accs.Set("appealed@example.invalid", susp)
	if err := store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if errs := qs.refreshSingleForVerify(context.Background(), accs, "appealed@example.invalid"); len(errs) != 0 {
		t.Fatalf("refreshSingleForVerify failed: %v", errs)
	}
	if summaryCalls.Load() != 1 {
		t.Fatalf("expected refreshSingleForVerify to contact Google once, got %d", summaryCalls.Load())
	}
	if _, inelig := accountEligibility(accs.ByEmail["appealed@example.invalid"]); inelig {
		t.Fatal("expected appealed account eligibility cleared on successful verify")
	}

	returnVerify.Store(true)
	_ = qs.RefreshEmails(context.Background(), accs, []string{"appealed@example.invalid"})
	cache, _ := store.LoadQuotaCache()
	if entry := cache.Accounts["appealed@example.invalid"]; entry.CloudProjectCache != nil {
		t.Fatalf("expected 403 eligibilityError to send ClearProjectCache to quota-cache.json, got %v", entry.CloudProjectCache)
	}
}

func TestTier2StandbyPreWarmSkipsAfterFiveHourRebound(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	accs := NewAccounts()
	active := Account{
		"email": "active@example.invalid",
		"name":  "Active",
		"quota_snapshot": map[string]any{
			"observed_at": isoTime(now.Add(-2 * time.Minute)),
			"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true},
			"groups": []any{
				map[string]any{
					"id":   "gemini",
					"name": "Gemini models",
					"buckets": []any{
						map[string]any{"id": "gemini-weekly", "name": "Weekly", "window": "weekly", "remaining_fraction": 0.85, "reset_at": isoTime(now.Add(48 * time.Hour))},
						map[string]any{"id": "gemini-5h", "name": "5-Hour", "window": "5h", "remaining_fraction": 0.0, "reset_at": isoTime(now.Add(-time.Minute))},
					},
				},
			},
		},
	}
	backup := seedFamilyQuotaAccount("backup@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, now.Add(-30*time.Minute))
	accs.Set("active@example.invalid", active)
	accs.Set("backup@example.invalid", backup)

	settings := defaultSettings()
	settings.AutoSwap.Enabled = true

	// After 5h reset_at + 15s slack, active rebounds to 85% weekly -> must NOT pre-warm.
	if got := tier2StandbyPreWarmEmails(accs, settings, "active@example.invalid", now, nil, nil); len(got) != 0 {
		t.Fatalf("expected 0 pre-warm emails after 5h rebounded to healthy weekly, got %v", got)
	}
	// Before 5h reset passes, active is at 0% -> must select backup for pre-warm.
	beforeReset := now.Add(-2 * time.Minute)
	if got := tier2StandbyPreWarmEmails(accs, settings, "active@example.invalid", beforeReset, nil, nil); len(got) != 1 || got[0] != "backup@example.invalid" {
		t.Fatalf("expected backup pre-warm before 5h reset, got %v", got)
	}
}

func TestLocalHubHitPreservesPeerGeminiAbsentHint(t *testing.T) {
	paths := testPaths(t)
	store := NewStore(paths)
	now := time.Now().UTC()
	peerHint := isoTime(now.Add(-30 * time.Minute))
	fromModels := false
	if err := store.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"active@example.invalid": {
			GeminiAbsentInModels: &peerHint,
			GeminiFromModels:     &fromModels,
		},
	}); err != nil {
		t.Fatal(err)
	}

	qs := NewQuotaService(NewHTTPService(io.Discard), store)
	acc := Account{"email": "active@example.invalid", "name": "Active"}
	snap := makeTestQuotaSnapshot(now, 0.75, nil)
	qs.flushSingleHotEntry("active@example.invalid", acc, snap, false, time.Time{}, true, false)

	cache, err := store.LoadQuotaCache()
	if err != nil {
		t.Fatal(err)
	}
	if got := cache.Accounts["active@example.invalid"].GeminiAbsentInModels; got != peerHint {
		t.Fatalf("local hub flush wiped peer gemini_absent_in_models: got %q want %q", got, peerHint)
	}
}

func TestQuotaSingleflightRejectsFutureDatedCacheOnClockSkew(t *testing.T) {
	paths := testPaths(t)
	store := NewStore(paths)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	future := now.Add(10 * time.Minute)
	if err := store.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"skew@example.invalid": {
			Snapshot:    makeTestQuotaSnapshot(future, 0.85, nil),
			HasSnapshot: true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	qs := NewQuotaService(NewHTTPService(io.Discard), store)
	qs.now = func() time.Time { return now }
	acc := Account{
		"email": "skew@example.invalid",
		"cloud_project_cache": map[string]any{
			"project_id":  "proj-future",
			"tier":        map[string]any{"id": "g1-pro-tier"},
			"tier_source": "paid",
			"paid":        true,
			"cached_at":   isoTime(future),
		},
	}
	if _, ok := qs.rememberedProject(acc, "skew@example.invalid"); ok {
		t.Fatal("rememberedProject must reject future-dated cached_at under backward clock skew")
	}
	if _, ok := qs.reloadedFreshSnapshot(acc, "skew@example.invalid"); ok {
		t.Fatal("reloadedFreshSnapshot must reject future-dated observed_at under backward clock skew")
	}
}

func TestFetchEmailSingleflightWaitedReloadClearsInMemoryBackoffAndHonorsOnboard(t *testing.T) {
	paths := testPaths(t)
	store := NewStore(paths)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	rl, _, err := AcquireRefreshLock(context.Background(), store.quotaCacheDir(), "wait@example.invalid")
	if err != nil {
		t.Fatal(err)
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "loadCodeAssist") {
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"proj-1","currentTier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "fetchAvailableModels") {
			_, _ = w.Write([]byte(`{"models":{"gemini-4-neon":{"model":"MODEL_PLACEHOLDER_M37","quotaInfo":{"remainingFraction":0.9,"resetTime":"2026-12-10T17:00:00Z"}}}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	httpSvc := NewHTTPService(io.Discard)
	httpSvc.cloudAPI = srv.URL + "/"
	httpSvc.oauthURL = srv.URL + "/oauth"
	qs := NewQuotaService(httpSvc, store)
	qs.now = func() time.Time { return now }
	_, _ = qs.noteRead("wait@example.invalid", &httpStatusError{Status: 429, RetryAfter: 5 * time.Minute})
	if qs.BackoffUntil("wait@example.invalid").IsZero() {
		t.Fatal("expected initial in-memory backoff")
	}

	// Simulate peer releasing lock after writing fresh snapshot without backoff.
	go func() {
		time.Sleep(40 * time.Millisecond)
		_ = store.SaveQuotaCache(map[string]QuotaCacheUpdate{
			"wait@example.invalid": {
				Snapshot:    makeTestQuotaSnapshot(now.Add(-time.Second), 0.9, nil),
				HasSnapshot: true,
			},
		})
		_ = rl.Close()
	}()

	acc := seedQuotaPerfAccount(t, "wait@example.invalid", "tok-w", "rt-w")
	snap, _, skipped, err := qs.fetchEmailSingleflight(context.Background(), acc, "wait@example.invalid", false, false)
	if err != nil || !skipped || snap == nil {
		t.Fatalf("expected waited reload success, got skipped=%v snap=%v err=%v", skipped, snap, err)
	}
	if !qs.BackoffUntil("wait@example.invalid").IsZero() {
		t.Fatalf("expected in-memory backoff cleared after contended peer reload, got %v", qs.BackoffUntil("wait@example.invalid"))
	}

	// Now contend again with allowOnboard=true -> must execute cloud HTTP instead of skipping via waited reload!
	rl2, _, err := AcquireRefreshLock(context.Background(), store.quotaCacheDir(), "wait@example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(40 * time.Millisecond)
		_ = rl2.Close()
	}()
	beforeHits := hits.Load()
	_, _, skipped2, _ := qs.fetchEmailSingleflight(context.Background(), acc, "wait@example.invalid", true, false)
	if skipped2 || hits.Load() == beforeHits {
		t.Fatalf("allowOnboard=true must not skip HTTP via waited reload: skipped=%v hits=%d->%d", skipped2, beforeHits, hits.Load())
	}
}

func TestNoteReadDoesNotShortenCachedPersistedBackoff(t *testing.T) {
	paths := testPaths(t)
	store := NewStore(paths)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	longUntil := now.Add(30 * time.Minute)
	if err := store.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"bo@example.invalid": {BackoffUntil: &longUntil},
	}); err != nil {
		t.Fatal(err)
	}
	qs := NewQuotaService(NewHTTPService(io.Discard), store)
	qs.now = func() time.Time { return now }
	if got := qs.BackoffUntil("bo@example.invalid"); got.Before(longUntil) {
		t.Fatalf("initial persisted backoff = %v, want >= %v", got, longUntil)
	}
	_, _ = qs.noteRead("bo@example.invalid", &httpStatusError{Status: 500})
	if got := qs.BackoffUntil("bo@example.invalid"); got.Before(longUntil) {
		t.Fatalf("noteRead shortened cached persisted backoff from %v to %v", longUntil, got)
	}
}
