package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSmartPollModeStartupSelectsActivePostResetAndStaleOnly(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	accs := NewAccounts()

	activeFresh := scheduledAccount(now.Add(-20*time.Second), 0.8, 0.8, now.Add(4*time.Hour))
	activeFresh["token_data"] = "t-active"
	accs.Set("active@example.com", activeFresh)

	freshHealthy := scheduledAccount(now.Add(-3*time.Minute), 0.7, 0.7, now.Add(4*time.Hour))
	freshHealthy["token_data"] = "t-fresh"
	accs.Set("fresh@example.com", freshHealthy)

	passedReset := scheduledAccount(now.Add(-4*time.Minute), 0.0, 0.0, now.Add(-1*time.Minute))
	passedReset["token_data"] = "t-reset"
	accs.Set("reset@example.com", passedReset)

	staleBackup := scheduledAccount(now.Add(-15*time.Minute), 0.6, 0.6, now.Add(4*time.Hour))
	staleBackup["token_data"] = "t-stale"
	accs.Set("stale@example.com", staleBackup)

	accs.Set("nosnap@example.com", Account{"email": "nosnap@example.com", "token_data": "t-nosnap"})

	backoffAcc := scheduledAccount(now.Add(-20*time.Minute), 0.5, 0.5, now.Add(4*time.Hour))
	backoffAcc["token_data"] = "t-backoff"
	backoffAcc["backoff_until"] = isoTime(now.Add(5 * time.Minute))
	accs.Set("backoff@example.com", backoffAcc)

	state := newTUIState(accs, "")
	state.active = "active@example.com"
	state.settings = defaultSettings()

	got := state.startupRefreshEmails(now, "smart")
	want := []string{"reset@example.com", "stale@example.com", "nosnap@example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("startupRefreshEmails(smart) = %#v, want %#v", got, want)
	}

	// Safe mode must still preserve strict zero-polling for backups on cold start.
	safeGot := state.startupRefreshEmails(now, "safe")
	if len(safeGot) != 0 {
		t.Fatalf("startupRefreshEmails(safe) with fresh active = %#v, want empty", safeGot)
	}
}

func TestSmartPollModeBackgroundPostResetOneShotAndStaleCeiling(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	accs := NewAccounts()

	active := scheduledAccount(now.Add(-30*time.Second), 0.8, 0.8, now.Add(4*time.Hour))
	active["token_data"] = "t-active"
	accs.Set("active@example.com", active)

	// Reset passed 1 minute ago (beyond 45s jitter), observed 10m before reset -> due once.
	resetDue := scheduledAccount(now.Add(-9*time.Minute), 0.0, 0.0, now.Add(-1*time.Minute))
	resetDue["token_data"] = "t-reset"
	accs.Set("reset@example.com", resetDue)

	// Fresh backup (< 10m stale ceiling, future reset) -> NOT due.
	fresh := scheduledAccount(now.Add(-5*time.Minute), 0.9, 0.9, now.Add(4*time.Hour))
	fresh["token_data"] = "t-fresh"
	accs.Set("fresh@example.com", fresh)

	// Stale backup (>= 10m) -> due.
	stale := scheduledAccount(now.Add(-11*time.Minute), 0.9, 0.9, now.Add(4*time.Hour))
	stale["token_data"] = "t-stale"
	accs.Set("stale@example.com", stale)

	state := newTUIState(accs, "")
	state.active = "active@example.com"
	state.settings = defaultSettings()
	noBackoff := func(string) time.Time { return time.Time{} }

	got := state.dueEmailsForMode(now, map[string]time.Time{}, noBackoff, false, "smart")
	want := []string{"reset@example.com", "stale@example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dueEmailsForMode(smart) = %#v, want %#v", got, want)
	}

	// After reset account is refreshed with observed_at > reset, it must no longer be due.
	accs.Set("reset@example.com", scheduledAccount(now, 1.0, 1.0, now.Add(5*time.Hour)))
	accs.ByEmail["reset@example.com"]["token_data"] = "t-reset"
	gotAfter := state.dueEmailsForMode(now, map[string]time.Time{}, noBackoff, false, "smart")
	if !reflect.DeepEqual(gotAfter, []string{"stale@example.com"}) {
		t.Fatalf("after post-reset verify due = %#v, want only stale@example.com", gotAfter)
	}
}

func TestSmartManualRefreshUsesFreshCacheAndForceBypasses(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var summaryCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			summaryCalls.Add(1)
			fmt.Fprintf(w, `{"groups":[{"id":"gemini","displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.85,"resetTime":"%s"}]}]}`,
				isoTime(now.Add(24*time.Hour)))
		case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
			fmt.Fprintf(w, `{"models":{"gemini-4-neon":{"quotaInfo":{"remainingFraction":0.85,"resetTime":"%s"}}}}`,
				isoTime(now.Add(24*time.Hour)))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	httpSvc := NewHTTPService(io.Discard)
	httpSvc.cloudAPI = srv.URL + "/v1internal:"
	store := NewStore(testPaths(t))
	qs := NewQuotaService(httpSvc, store)
	qs.now = func() time.Time { return now }

	accs := NewAccounts()
	freshAcc := scheduledAccount(now.Add(-5*time.Second), 0.9, 0.9, now.Add(4*time.Hour))
	freshAcc["email"] = "fresh@example.com"
	freshAcc["token_data"] = sampleTokenWithRefresh("tok-1", "rt-1", now.Add(time.Hour))
	freshAcc["cloud_project_cache"] = map[string]any{"project_id": "proj-1", "tier": map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro"}, "tier_source": "cloud", "paid": true, "cached_at": isoTime(now)}
	accs.Set("fresh@example.com", freshAcc)

	staleAcc := scheduledAccount(now.Add(-30*time.Second), 0.5, 0.5, now.Add(4*time.Hour))
	staleAcc["email"] = "stale@example.com"
	staleAcc["token_data"] = sampleTokenWithRefresh("tok-2", "rt-2", now.Add(time.Hour))
	staleAcc["cloud_project_cache"] = map[string]any{"project_id": "proj-2", "tier": map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro"}, "tier_source": "cloud", "paid": true, "cached_at": isoTime(now)}
	accs.Set("stale@example.com", staleAcc)

	errs := qs.RefreshSmart(context.Background(), accs, tuiSmartManualFreshWindow, nil)
	if len(errs) != 0 {
		t.Fatalf("RefreshSmart errs = %v", errs)
	}
	if summaryCalls.Load() != 1 {
		t.Fatalf("RefreshSmart summaryCalls = %d, want 1 (skipping <15s fresh account)", summaryCalls.Load())
	}

	// Force refresh bypasses the 15s freshness window and fetches both.
	errs = qs.Refresh(context.Background(), accs, true, nil)
	if len(errs) != 0 {
		t.Fatalf("Refresh(force) errs = %v", errs)
	}
	if summaryCalls.Load() != 3 {
		t.Fatalf("after force Refresh summaryCalls = %d, want 3", summaryCalls.Load())
	}
}

func TestLocalHubZeroCostRefreshSkipsCloudAPI(t *testing.T) {
	var cloudCalls atomic.Int32
	cloudSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cloudCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer cloudSrv.Close()

	var hubCalls atomic.Int32
	home, _ := setupFakeLocalHub(t, func(w http.ResponseWriter, r *http.Request) {
		hubCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/exa.language_server_pb.LanguageServerService/GetAuthStatus":
			fmt.Fprint(w, `{"email":"active@example.invalid","tier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`)
		case "/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary":
			fmt.Fprint(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.64,"resetTime":"2030-01-03T00:00:00Z"}]}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	httpSvc := NewHTTPService(io.Discard)
	httpSvc.cloudAPI = cloudSrv.URL + "/v1internal:"
	paths := testPaths(t)
	paths.Home = home
	store := NewStore(paths)
	qs := NewQuotaService(httpSvc, store)
	qs.localHubHome = home

	accs := NewAccounts()
	accs.Set("active@example.invalid", scheduledAccount(time.Now().UTC().Add(-2*time.Minute), 0.9, 0.9, time.Now().UTC().Add(4*time.Hour)))

	updated, ok := qs.RefreshActiveFromLocalHub(context.Background(), accs, "active@example.invalid")
	if !ok || updated == nil {
		t.Fatal("expected RefreshActiveFromLocalHub to succeed")
	}
	if cloudCalls.Load() != 0 {
		t.Fatalf("cloudCalls = %d, want 0", cloudCalls.Load())
	}
	if hubCalls.Load() != 2 {
		t.Fatalf("hubCalls = %d, want 2", hubCalls.Load())
	}
	pct, known := snapshotFamilyRemainingPctAt(updated, "gemini", time.Now().UTC())
	if !known || int(pct+0.5) != 64 {
		t.Fatalf("updated gemini pct = %.2f (known=%v), want 64", pct, known)
	}
}

func TestHandleKeyEventDistinguishesSmartSyncAndForceRefresh(t *testing.T) {
	f := newCLIFixture(t, "work@example.com")
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	state := newTUIState(accounts, "")
	var smartCalls, forceCalls, quietForceCalls, jobCalls int
	ctrl := &tuiController{
		app:               f.a,
		state:             state,
		invalidateRefresh: func() {},
		finish:            func() {},
		confirmSwitch:     func() {},
		startJob: func(string, string, func(context.Context) tuiJobResult) {
			jobCalls++
		},
		startSmartRefresh: func() {
			smartCalls++
		},
		startRefresh: func(force, quiet bool) {
			if force {
				forceCalls++
			}
			if quiet {
				quietForceCalls++
			}
		},
	}
	noopArm := func() {}

	// Lowercase 'r' on Dashboard runs Smart Sync.
	ctrl.handleKeyEvent("r", "r", noopArm)
	if smartCalls != 1 || forceCalls != 0 {
		t.Fatalf("after 'r': smart=%d force=%d, want smart=1 force=0", smartCalls, forceCalls)
	}

	// Uppercase 'R' on Dashboard runs Force Refresh without falling into 'r'.
	ctrl.handleKeyEvent("R", "r", noopArm)
	if smartCalls != 1 || forceCalls != 1 || quietForceCalls != 0 {
		t.Fatalf("after 'R': smart=%d force=%d quiet=%d, want smart=1 force=1 quiet=0", smartCalls, forceCalls, quietForceCalls)
	}
	if state.keyFlash != "R" {
		t.Fatalf("keyFlash after 'R' = %q, want %q", state.keyFlash, "R")
	}

	// Uppercase 'R' on non-dashboard views must not fall through to lowercase 'r'.
	state.view = tuiViewDoctor
	ctrl.handleKeyEvent("R", "r", noopArm)
	if smartCalls != 1 || forceCalls != 1 || jobCalls != 0 {
		t.Fatalf("after 'R' on Doctor: smart=%d force=%d job=%d, want smart=1 force=1 job=0", smartCalls, forceCalls, jobCalls)
	}
}

func TestApplyLocalHubEventPreservesLiveMetadataAndRejectsDeletedOrStale(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	accs := NewAccounts()

	live := scheduledAccount(now.Add(-2*time.Minute), 0.9, 0.9, now.Add(4*time.Hour))
	live["email"] = "active@example.com"
	live["tags"] = []any{"work", "primary"}
	live["paid_override"] = "pro"
	live["backoff_until"] = isoTime(now.Add(5 * time.Minute))
	live["eligibility"] = map[string]any{"status": "verify_required"}
	live["token_status"] = tokenStatusReauthRequired
	accs.Set("active@example.com", live)

	// Deleted or absent account must never be resurrected.
	absentIncoming := scheduledAccount(now, 0.5, 0.5, now.Add(4*time.Hour))
	if applyLocalHubEvent(accs, "deleted@example.com", absentIncoming) {
		t.Fatal("applyLocalHubEvent resurrected absent account")
	}
	if _, exists := accs.Get("deleted@example.com"); exists || accs.Len() != 1 {
		t.Fatalf("unexpected account added: len=%d order=%#v", accs.Len(), accs.Order)
	}

	// Case-insensitive match updates snapshot & clears transient blocks while preserving live metadata.
	freshIncoming := scheduledAccount(now, 0.64, 0.64, now.Add(4*time.Hour))
	if !applyLocalHubEvent(accs, "ACTIVE@EXAMPLE.COM", freshIncoming) {
		t.Fatal("expected case-insensitive applyLocalHubEvent to succeed")
	}
	if accs.Len() != 1 || !reflect.DeepEqual(accs.Order, []string{"active@example.com"}) {
		t.Fatalf("order after case-insensitive merge = %#v, want [active@example.com]", accs.Order)
	}
	merged, ok := accs.Get("active@example.com")
	if !ok {
		t.Fatal("missing canonical account after merge")
	}
	if !reflect.DeepEqual(merged["tags"], []any{"work", "primary"}) || getString(merged, "paid_override") != "pro" {
		t.Fatalf("live metadata lost: tags=%#v paid_override=%q", merged["tags"], getString(merged, "paid_override"))
	}
	if _, hasBO := merged["backoff_until"]; hasBO {
		t.Fatal("expected backoff_until to be cleared on successful hub snapshot")
	}
	if _, hasElig := merged["eligibility"]; hasElig {
		t.Fatal("expected verify_required eligibility to clear on successful hub snapshot")
	}
	if _, hasTokenStatus := merged["token_status"]; hasTokenStatus {
		t.Fatal("expected token_status to clear on successful hub snapshot")
	}
	pct, known := snapshotFamilyRemainingPctAt(merged, "gemini", now)
	if !known || int(pct+0.5) != 64 {
		t.Fatalf("merged gemini pct = %.2f (known=%v), want 64", pct, known)
	}

	// Older observed_at hub snapshot must not overwrite newer snapshot.
	staleIncoming := scheduledAccount(now.Add(-1*time.Minute), 0.12, 0.12, now.Add(4*time.Hour))
	if applyLocalHubEvent(accs, "active@example.com", staleIncoming) {
		t.Fatal("expected stale hub snapshot to be rejected")
	}
	afterStale, _ := accs.Get("active@example.com")
	pctAfter, knownAfter := snapshotFamilyRemainingPctAt(afterStale, "gemini", now)
	if !knownAfter || int(pctAfter+0.5) != 64 {
		t.Fatalf("stale snapshot overwrote newer quota: pct=%.2f", pctAfter)
	}
}

func TestDueEmailsForModeRespectsAccountBackoffOnActivity(t *testing.T) {
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	accs := NewAccounts()

	active := scheduledAccount(now.Add(-30*time.Second), 0.8, 0.8, now.Add(4*time.Hour))
	active["token_data"] = "t-active"
	active["backoff_until"] = isoTime(now.Add(3 * time.Minute))
	accs.Set("active@example.com", active)

	state := newTUIState(accs, "")
	state.active = "active@example.com"
	state.settings = defaultSettings()
	noMemBackoff := func(string) time.Time { return time.Time{} }

	for _, mode := range []string{"smart", "live"} {
		due := state.dueEmailsForMode(now, map[string]time.Time{}, noMemBackoff, true, mode)
		if containsEmailFold(due, "active@example.com") {
			t.Fatalf("mode %q scheduled active account despite persisted backoff_until: %#v", mode, due)
		}
	}
}

func TestRefreshCoordinatorForcePreemptsSmartAndPreservesMessage(t *testing.T) {
	f := newCLIFixture(t)
	smartEntered := make(chan struct{})
	smartCancelled := make(chan struct{})
	forceEntered := make(chan struct{})
	releaseForce := make(chan struct{})
	var callNum atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/loadCodeAssist":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"p","paidTier":{"id":"g1-pro-tier"}}`))
		case "/retrieveUserQuotaSummary":
			_, _ = io.Copy(io.Discard, r.Body)
			n := callNum.Add(1)
			if n == 1 {
				close(smartEntered)
				<-r.Context().Done()
				close(smartCancelled)
				return
			}
			select {
			case <-forceEntered:
			default:
				close(forceEntered)
			}
			select {
			case <-releaseForce:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.75,"resetTime":"2030-01-01T00:00:00Z"}]}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	f.a.http.oauthURL = srv.URL + "/oauth"
	f.a.http.cloudAPI = srv.URL + "/"
	f.a.quota = NewQuotaService(f.a.http, f.a.store)
	f.a.quota.vault = f.a.vault

	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	email := "preempt@example.com"
	tok := tokenBlob(t, email, true, "ref-preempt", time.Now().Add(time.Hour))
	ref := accountSecretRef(email)
	if !f.a.vault.Set(context.Background(), ref, tok) {
		t.Fatal("failed to seed test token in vault")
	}
	accounts.Set(email, Account{
		"email":      email,
		"name":       "Preempt User",
		"secret_ref": ref,
		"token_hash": hashToken(tok),
	})
	if saveErr := f.a.store.Save(accounts); saveErr != nil {
		t.Fatal(saveErr)
	}

	state := newTUIState(accounts, tok)
	state.vault = f.a.vault
	events := make(chan tuiEvent, 32)
	workerCtx, cancel := context.WithCancel(context.Background())
	coord := newTUIRefreshCoordinator(workerCtx, f.a, state, events, func() {}, func() {})
	defer func() {
		select {
		case <-releaseForce:
		default:
			close(releaseForce)
		}
		cancel()
		coord.wait()
	}()

	// 1. Start manual Smart Sync (r).
	if !coord.startWithOptions(nil, false, true, false, false) {
		t.Fatal("expected initial smart sync to start")
	}
	if state.message != "Syncing quota…" || coord.refreshForced {
		t.Fatalf("after smart start: message=%q refreshForced=%v, want \"Syncing quota…\" false", state.message, coord.refreshForced)
	}
	rev1 := coord.revision
	select {
	case <-smartEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("smart sync did not reach HTTP request")
	}

	// 2. Duplicate 'r' while smart sync is active is a no-op.
	if coord.startWithOptions(nil, false, true, false, false) {
		t.Fatal("duplicate smart sync should be ignored while smart sync is active")
	}
	if coord.revision != rev1 || state.message != "Syncing quota…" {
		t.Fatalf("duplicate smart sync mutated coordinator: rev=%d message=%q", coord.revision, state.message)
	}

	// 3. Force Refresh (R) preempts active Smart Sync.
	if !coord.startWithOptions(nil, true, false, false, false) {
		t.Fatal("expected force refresh to preempt in-flight smart sync")
	}
	if !coord.refreshForced || coord.revision != rev1+1 || state.message != "Refreshing quota…" {
		t.Fatalf("after force preempt: forced=%v rev=%d want %d message=%q", coord.refreshForced, coord.revision, rev1+1, state.message)
	}
	select {
	case <-smartCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight smart sync was not cancelled on force refresh")
	}
	select {
	case <-forceEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("force refresh did not reach HTTP request")
	}

	// 4. Smart Sync (r) during active Force Refresh is ignored and preserves "Refreshing quota…".
	if coord.startWithOptions(nil, false, true, false, false) {
		t.Fatal("smart sync should not preempt active force refresh")
	}
	if !coord.refreshForced || state.message != "Refreshing quota…" || coord.revision != rev1+1 {
		t.Fatalf("smart during force mutated state: forced=%v rev=%d message=%q", coord.refreshForced, coord.revision, state.message)
	}

	// Complete force refresh cleanly.
	close(releaseForce)
	deadline := time.After(3 * time.Second)
	for coord.busy() {
		select {
		case ev := <-events:
			switch v := ev.(type) {
			case tuiAccountProgressEvent:
				coord.applyProgress(v)
			case tuiAccountsEvent:
				coord.applyDone(v)
			}
		case <-deadline:
			t.Fatal("force refresh did not finish")
		}
	}
	if state.refreshing || coord.refreshForced {
		t.Fatalf("flags stayed dirty after done: state.refreshing=%v coord.refreshForced=%v", state.refreshing, coord.refreshForced)
	}
	if state.message != "Usage refreshed" || state.messageType != "success" {
		t.Fatalf("final status message = %q (%s), want \"Usage refreshed\" (success)", state.message, state.messageType)
	}
}
