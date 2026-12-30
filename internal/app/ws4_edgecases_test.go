package app

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newWS4TestApp(t *testing.T) (*Application, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	a, out, errOut := newPhaseTestApp(t)
	a.credentials.backend = &fakeCredentialBackend{}
	a.vault = fakeAccountVault{}
	if a.quota != nil {
		a.quota.SetVault(a.vault)
	}
	return a, out, errOut
}

func TestProactiveSwapsNeverTripFailureCascadeBreaker(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	a, _, _ := newWS4TestApp(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	accs := NewAccounts()
	for _, em := range []string{"a@example.invalid", "b@example.invalid", "c@example.invalid", "d@example.invalid"} {
		acc := seedFamilyQuotaAccount(em, "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
		seedModelCatalog(acc, []string{"gemini-4-neon"}, nil, now)
		accs.Set(em, acc)
	}
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.MinDwellSeconds = 300
	settings.AutoSwap.MaxSwapsPerHour = 4
	settings.AutoSwap.MaxSwapsPerDay = 12
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	// Simulate 3 proactive swaps across 3 distinct accounts within 10 minutes
	// (calling commitAutoSwapTarget directly so min_dwell does not interfere).
	ctx := context.Background()
	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)", Class: string(agyErrClassProactive)}
	pairs := [][2]string{
		{"a@example.invalid", "b@example.invalid"},
		{"b@example.invalid", "c@example.invalid"},
		{"c@example.invalid", "d@example.invalid"},
	}
	for i, pair := range pairs {
		ts := now.Add(time.Duration(i*3) * time.Minute)
		state := a.loadAutoSwapState()
		out := a.commitAutoSwapTarget(ctx, settings.AutoSwap, "", accs, state, pair[0], pair[1], need, ts, time.Now(), false)
		if !out.Swapped || out.Status != "swapped" {
			t.Fatalf("proactive swap %d (%s -> %s) failed: %+v", i+1, pair[0], pair[1], out)
		}
	}
	st := a.loadAutoSwapState()
	if st.CircuitOpen {
		t.Fatalf("3 proactive swaps must NOT trip cascade failure breaker: %+v", st)
	}
	if len(st.RecentTransitions) != 3 || st.RecentTransitions[2].Class != "proactive" {
		t.Fatalf("expected RecentTransitions class=proactive, got %+v", st.RecentTransitions)
	}
}

func TestZeroProgressBreakerUsesOrConditionAndDedupesSameAccount(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	var st AutoSwapState
	// Completed 1 turn in 45s (<90s) IS progress -> must NOT increment.
	if tripped := st.recordZeroProgressSwap(1, 45*time.Second, false); tripped || st.ConsecutiveZeroProgress != 0 {
		t.Fatalf("1 turn in 45s must count as progress, got tripped=%v count=%d", tripped, st.ConsecutiveZeroProgress)
	}
	// Survived 120s (>=90s) with 0 completed turns IS NOT a crash loop -> must NOT increment.
	if tripped := st.recordZeroProgressSwap(0, 120*time.Second, false); tripped || st.ConsecutiveZeroProgress != 0 {
		t.Fatalf("0 turns in 120s must not count as crash loop, got tripped=%v count=%d", tripped, st.ConsecutiveZeroProgress)
	}
	// 0 turns in 30s on acct-a -> per-account count=1.
	if tripped := st.recordZeroProgressSwapForAccount("acct-a@example.invalid", 0, 30*time.Second, false, now); tripped || st.AccountZeroProgress["acct-a@example.invalid"] != 1 || st.CircuitOpen {
		t.Fatalf("1st zero-progress on acct-a got tripped=%v count=%d circuitOpen=%v", tripped, st.AccountZeroProgress["acct-a@example.invalid"], st.CircuitOpen)
	}
	// Sibling terminal failing on the SAME acct-a 5s later -> deduped, must NOT increment!
	if tripped := st.recordZeroProgressSwapForAccount("acct-a@example.invalid", 0, 25*time.Second, false, now.Add(5*time.Second)); tripped || st.AccountZeroProgress["acct-a@example.invalid"] != 1 || st.CircuitOpen {
		t.Fatalf("sibling terminal failure on same acct-a must be deduped, got tripped=%v state=%+v", tripped, st)
	}
	// Failure on DIFFERENT acct-b 20s later -> per-account count=1 for acct-b, no global CircuitOpen!
	if tripped := st.recordZeroProgressSwapForAccount("acct-b@example.invalid", 0, 20*time.Second, false, now.Add(20*time.Second)); tripped || st.CircuitOpen || st.AccountZeroProgress["acct-b@example.invalid"] != 1 {
		t.Fatalf("zero-progress on acct-b must scope per-account without tripping global circuit, got tripped=%v state=%+v", tripped, st)
	}
}

func TestCmdAutoSwapResetClearsLastSwapFields(t *testing.T) {
	a, _, _ := newWS4TestApp(t)
	now := time.Now().UTC()
	a.saveAutoSwapState(AutoSwapState{
		CircuitOpen:             true,
		CircuitReason:           "rapid exhaustion",
		CircuitTrippedAt:        isoTime(now),
		LastSwapAt:              isoTime(now),
		LastSwapEmail:           "active@example.invalid",
		LastSwapFamily:          "gemini",
		SwapTimestamps:          []string{isoTime(now.Add(-10 * time.Minute))},
		ConsecutiveFailures:     2,
		ConsecutiveZeroProgress: 2,
	})
	if code := a.Run(context.Background(), []string{"auto-swap", "reset"}); code != 0 {
		t.Fatalf("auto-swap reset failed with code %d", code)
	}
	st := a.loadAutoSwapState()
	if st.CircuitOpen || st.LastSwapAt != "" || st.LastSwapEmail != "" || st.LastSwapFamily != "" {
		t.Fatalf("auto-swap reset must clear CircuitOpen and LastSwap* fields, got %+v", st)
	}
	if len(st.SwapTimestamps) != 1 {
		t.Fatalf("auto-swap reset must preserve SwapTimestamps, got %+v", st.SwapTimestamps)
	}
}

func TestIsAdoptableAccountEnforcesProtectedSameTierProfileAndKnownQuota(t *testing.T) {
	a, _, _ := newWS4TestApp(t)
	a.quota = nil
	now := time.Now().UTC()
	accs := NewAccounts()

	sessUltra := seedFamilyQuotaAccount("sess@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	accs.Set("sess@example.invalid", sessUltra)

	protUltra := seedFamilyQuotaAccount("prot@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	protUltra["protected"] = true
	accs.Set("prot@example.invalid", protUltra)

	proAcct := seedFamilyQuotaAccount("pro@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, now)
	accs.Set("pro@example.invalid", proAcct)

	no3P := seedFamilyQuotaAccount("no3p@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now)
	snap := getMap(no3P["quota_snapshot"])
	snap["groups"] = []any{getSlice(snap["groups"])[0]} // keep only gemini, drop third_party
	accs.Set("no3p@example.invalid", no3P)

	goodUltra := seedFamilyQuotaAccount("good@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
	accs.Set("good@example.invalid", goodUltra)

	settings := defaultSettings()
	settings.AutoSwap.TierPolicy = "same-tier-only"
	settings.Profiles = map[string]Profile{
		"work": {Account: "sess@example.invalid", ReserveAccounts: []string{"good@example.invalid"}},
	}

	ctx := context.Background()
	if a.isAdoptableAccount(ctx, settings, accs, "prot@example.invalid", autoSwapNeed{Family: "gemini"}, now) {
		t.Fatal("must reject protected account for adoption")
	}
	if a.isAdoptableAccountForSession(ctx, settings, accs, "pro@example.invalid", "sess@example.invalid", "", autoSwapNeed{Family: "gemini"}, false, now) {
		t.Fatal("must reject lower-tier account under same-tier-only")
	}
	if a.isAdoptableAccountForSession(ctx, settings, accs, "no3p@example.invalid", "sess@example.invalid", "", autoSwapNeed{Family: "claude"}, false, now) {
		t.Fatal("must fail-closed when target family quota is unknown")
	}
	if a.isAdoptableAccountForSession(ctx, settings, accs, "no3p@example.invalid", "sess@example.invalid", "work", autoSwapNeed{Family: "gemini"}, false, now) {
		t.Fatal("must reject out-of-profile account")
	}
	if !a.isAdoptableAccountForSession(ctx, settings, accs, "good@example.invalid", "sess@example.invalid", "work", autoSwapNeed{Family: "gemini"}, false, now) {
		t.Fatal("should adopt healthy in-profile same-tier account")
	}
}

func TestSameTierOnlyCollectsUnprobedUnknownAccountForLiveVerification(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	now := time.Now().UTC()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			_, _ = w.Write([]byte(`{"cloudaicompanionProject":"proj-1","paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra"}}`))
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9,"resetTime":"2030-01-01T00:00:00Z"}]}]}`))
		case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
			_, _ = w.Write([]byte(`{"models":{"gemini-4-neon":{}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a, _, _ := newWS4TestApp(t)
	a.http.cloudAPI = srv.URL + "/"
	a.http.oauthURL = srv.URL + "/oauth"

	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	accs.Set("active@example.invalid", active)

	// Brand new unprobed account: no snapshot, no tier yet.
	unprobed := Account{
		"email":      "new@example.invalid",
		"name":       "New",
		"token_data": tokenBlob(t, "new@example.invalid", true, "rt-new", now.Add(time.Hour)),
	}
	accs.Set("new@example.invalid", unprobed)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	settings, _ := a.loadSettings()
	settings.AutoSwap.TierPolicy = "same-tier-only"
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	out := a.attemptGuardrailedAutoSwap(context.Background(), "active@example.invalid", "", "gemini", now)
	if !out.Swapped || out.TargetEmail != "new@example.invalid" {
		t.Fatalf("expected same-tier-only to probe unprobed new@ and swap on Ultra match, got %+v (calls=%d)", out, calls.Load())
	}
}

func TestCollectAutoSwapCandidatesUsesTriggerEmailForActiveTierRankOnDiskDrift(t *testing.T) {
	a, _, _ := newWS4TestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()

	sessionUltra := seedFamilyQuotaAccount("sess-ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	diskPro := seedFamilyQuotaAccount("disk-pro@example.invalid", "g1-pro-tier", "Google AI Pro", 5, 5, now)
	backupUltra := seedFamilyQuotaAccount("backup-ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
	backupPro := seedFamilyQuotaAccount("backup-pro@example.invalid", "g1-pro-tier", "Google AI Pro", 95, 95, now)
	accs.Set("sess-ultra@example.invalid", sessionUltra)
	accs.Set("disk-pro@example.invalid", diskPro)
	accs.Set("backup-ultra@example.invalid", backupUltra)
	accs.Set("backup-pro@example.invalid", backupPro)

	settings := defaultSettings()
	settings.AutoSwap.TierPolicy = "same-tier-only"

	// activeEmail=disk-pro (drifted), excludeEmail=sess-ultra (triggerEmail).
	pool := a.collectAutoSwapCandidates(settings.AutoSwap, accs, settings, "disk-pro@example.invalid", "sess-ultra@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
	if len(pool.candidates) != 1 || pool.candidates[0].email != "backup-ultra@example.invalid" {
		t.Fatalf("expected activeTierRank from triggerEmail (Ultra) to select only backup-ultra@, got %+v", pool.candidates)
	}
}

func TestExplicitFallbackSwapEnforcesReauthCooldownPctAndExcludeFree(t *testing.T) {
	origSleep := autoSwapPaceSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	defer func() { autoSwapPaceSleep = origSleep }()

	a, _, _ := newWS4TestApp(t)
	a.quota = nil
	now := time.Now().UTC()

	accs := NewAccounts()
	accs.Set("active@example.invalid", seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now))

	reauth := seedFamilyQuotaAccount("reauth@example.invalid", "g1-pro-tier", "Google AI Pro", 80, 80, now)
	reauth["token_status"] = tokenStatusReauthRequired
	accs.Set("reauth@example.invalid", reauth)

	cooled := seedFamilyQuotaAccount("cooled@example.invalid", "g1-pro-tier", "Google AI Pro", 80, 80, now)
	apply429Cooldown(cooled, "gemini", "gemini", 10*time.Minute, now)
	accs.Set("cooled@example.invalid", cooled)

	lowPct := seedFamilyQuotaAccount("low@example.invalid", "g1-pro-tier", "Google AI Pro", 10, 10, now)
	accs.Set("low@example.invalid", lowPct)

	freeAcc := seedFamilyQuotaAccount("free@example.invalid", "free-tier", "Free", 90, 90, now)
	accs.Set("free@example.invalid", freeAcc)

	good := seedFamilyQuotaAccount("good@example.invalid", "g1-pro-tier", "Google AI Pro", 60, 60, now)
	accs.Set("good@example.invalid", good)

	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.ExcludeFreeTier = true
	settings.AutoSwap.SwitchInPct = 25
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}
	for _, bad := range []string{"reauth@example.invalid", "cooled@example.invalid", "low@example.invalid", "free@example.invalid"} {
		out := a.attemptExplicitFallbackSwap(ctx, "active@example.invalid", bad, "", need, now)
		if out.Swapped {
			t.Fatalf("explicit fallback to %s must be rejected, got %+v", bad, out)
		}
	}
	okOut := a.attemptExplicitFallbackSwap(ctx, "active@example.invalid", "good@example.invalid", "", need, now)
	if !okOut.Swapped || okOut.TargetEmail != "good@example.invalid" {
		t.Fatalf("explicit fallback to healthy good@ must succeed, got %+v", okOut)
	}

	// Refresh revealing SUSPENDED must trip circuit breaker (even before checking failure != "").
	t.Run("suspended refresh trips circuit breaker via HaltOnTosViolation", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "loadCodeAssist") {
				_, _ = w.Write([]byte(`{"ineligibleTiers":[{"reasonCode":"ACCOUNT_SUSPENDED","reasonMessage":"suspended"}]}`))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		a2, _, _ := newWS4TestApp(t)
		a2.http.cloudAPI = srv.URL + "/"
		a2.http.oauthURL = srv.URL + "/oauth"

		accs2 := NewAccounts()
		accs2.Set("active@example.invalid", seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now))
		stale := seedFamilyQuotaAccount("susp@example.invalid", "g1-pro-tier", "Google AI Pro", 80, 80, now.Add(-2*time.Hour))
		stale["token_data"] = tokenBlob(t, "susp@example.invalid", true, "rt-susp", now.Add(time.Hour))
		accs2.Set("susp@example.invalid", stale)
		if err := a2.store.Save(accs2); err != nil {
			t.Fatal(err)
		}
		st2, _ := a2.loadSettings()
		st2.Quota.CandidateStaleSeconds = 60
		if err := a2.store.SaveSettings(st2); err != nil {
			t.Fatal(err)
		}

		resHalt := a2.attemptExplicitFallbackSwap(ctx, "active@example.invalid", "susp@example.invalid", "", need, now)
		if resHalt.Swapped || resHalt.Status != "circuit_open" {
			t.Fatalf("expected circuit_open on suspended fallback refresh, got %+v", resHalt)
		}
		if !a2.loadAutoSwapState().CircuitOpen {
			t.Fatal("circuit breaker must open when fallback refresh discovers SUSPENDED account")
		}
	})
}

func TestModelMismatchPromptInterruptsOnCompatibleAccountAdd(t *testing.T) {
	origSleep, origPoll := autoSwapPaceSleep, promptWakePollInterval
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	promptWakePollInterval = 25 * time.Millisecond
	defer func() {
		autoSwapPaceSleep = origSleep
		promptWakePollInterval = origPoll
	}()

	a, _, errOut := newWS4TestApp(t)
	a.quota = nil
	now := time.Now().UTC()
	accs := NewAccounts()

	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
	accs.Set("active@example.invalid", active)

	fallback := seedFamilyQuotaAccount("fallback@example.invalid", "g1-pro-tier", "Google AI Pro", 80, 80, now)
	seedModelCatalog(fallback, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, now)
	accs.Set("fallback@example.invalid", fallback)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.ModelPolicy = "ask"
	settings.AutoSwap.ModelPromptTimeoutSeconds = 30
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	defer func() { _ = pr.Close() }()
	a.In = pr

	need := autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}
	s := &runNowSession{
		settings:       settings,
		interactiveTTY: true,
		ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	initial := a.resolveOrAttemptAutoSwapFor(context.Background(), "active@example.invalid", "", need, now)
	if initial.Status != "model_mismatch" || initial.Mismatch == nil {
		t.Fatalf("expected initial model_mismatch, got %+v", initial)
	}

	// Verify pure prompt wake interrupts immediately (<2s) without waiting for 30s timeout.
	var fired atomic.Bool
	go func() {
		time.Sleep(50 * time.Millisecond)
		fired.Store(true)
	}()
	promptStart := time.Now()
	wokeChoice, wakeErr := a.promptModelMismatchWithWake(context.Background(), s, *initial.Mismatch, false, fired.Load)
	if wakeErr != nil || wokeChoice.Action != "wake" {
		t.Fatalf("expected promptModelMismatchWithWake action=wake, got (%+v, err=%v)", wokeChoice, wakeErr)
	}
	if time.Since(promptStart) > 2*time.Second {
		t.Fatalf("expected prompt wake <2s, took %v", time.Since(promptStart))
	}

	// Add a compatible Ultra account while resolveModelMismatchInteractive is waiting on stdin.
	errOut.Reset()
	go func() {
		time.Sleep(60 * time.Millisecond)
		loaded, err := a.store.Load(false)
		if err != nil {
			return
		}
		added := seedFamilyQuotaAccount("fresh-ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", 100, 100, time.Now().UTC())
		seedModelCatalog(added, []string{"gemini-4-neon"}, nil, time.Now().UTC())
		loaded.Set("fresh-ultra@example.invalid", added)
		_ = a.store.Save(loaded)
		touchPoolWake(a.paths, "account_added")
	}()

	start := time.Now()
	res, _, cancelled := a.resolveModelMismatchInteractive(context.Background(), s, "active@example.invalid", need, initial, settings.AutoSwap.MaxWaitSeconds)
	if cancelled || !res.Swapped || res.TargetEmail != "fresh-ultra@example.invalid" {
		t.Fatalf("expected prompt wake & swap to fresh-ultra@, got res=%+v cancelled=%v", res, cancelled)
	}
	if !strings.Contains(errOut.String(), "compatible account detected") {
		t.Fatalf("expected prompt wake notice on stderr, got: %q", errOut.String())
	}
	if time.Since(start) >= 20*time.Second {
		t.Fatalf("expected prompt wake well before 30s timeout, took %v", time.Since(start))
	}
}

func TestModelMismatchRefreshReturnsEnterWaitOnWaitableNextStatus(t *testing.T) {
	a, _, _ := newWS4TestApp(t)
	a.quota = nil
	now := time.Now().UTC()
	accs := NewAccounts()

	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now)
	seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
	accs.Set("active@example.invalid", active)

	backup := seedFamilyQuotaAccount("backup@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
	seedModelCatalog(backup, []string{"gemini-4-neon"}, nil, now)
	accs.Set("backup@example.invalid", backup)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.ModelPolicy = "ask"
	settings.AutoSwap.MinDwellSeconds = 300
	settings.AutoSwap.MaxWaitSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	// Put supervisor in dwell_wait (100s remaining) so refresh resolves to dwell_wait.
	a.saveAutoSwapState(AutoSwapState{
		LastSwapAt:    isoTime(now.Add(-200 * time.Second)),
		LastSwapEmail: "other@example.invalid",
	})

	a.modelMismatchPrompter = func(context.Context, modelMismatchSummary, time.Duration) (modelMismatchChoice, error) {
		return modelMismatchChoice{Action: "refresh"}, nil
	}
	s := &runNowSession{
		settings:       settings,
		interactiveTTY: true,
		ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	initial := autoSwapOutcome{
		Status:   "model_mismatch",
		Mismatch: &modelMismatchSummary{RequiredModel: "Orchestrator (Neon)"},
	}
	res, enterWait, cancelled := a.resolveModelMismatchInteractive(context.Background(), s, "active@example.invalid", autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"}, initial, settings.AutoSwap.MaxWaitSeconds)
	if cancelled || res.Status != "dwell_wait" || !enterWait {
		t.Fatalf("expected [r] transitioning to dwell_wait to return enterWait=true, got res=%+v enterWait=%v cancelled=%v", res, enterWait, cancelled)
	}
}

func TestRecoverProactiveFailedSwitchResumesSameAccount(t *testing.T) {
	origSleep, origWait := autoSwapPaceSleep, autoSwapWaitSleep
	autoSwapPaceSleep = func(context.Context, time.Duration) {}
	autoSwapWaitSleep = func(context.Context, time.Duration) {}
	defer func() {
		autoSwapPaceSleep = origSleep
		autoSwapWaitSleep = origWait
	}()

	a, _, _ := newWS4TestApp(t)
	a.quota = nil
	now := time.Now().UTC()
	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 8, 8, now)
	seedModelCatalog(active, []string{"gemini-4-neon"}, nil, now)
	accs.Set("active@example.invalid", active)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.Mode = "turn-boundary"
	settings.AutoSwap.ModelPolicy = "same-model-only"
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	convID := "11111111-2222-3333-4444-555555555555"
	a.recordConversationOwner(convID, "active@example.invalid", now)

	s := &runNowSession{
		settings:       settings,
		handoffMode:    "clean-summary",
		autoSwapActive: true,
		isAgyTarget:    true,
		ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	child := runChildOutcome{
		Trigger: string(agyErrClassProactive),
		Class:   agyErrClassProactive,
		Family:  "gemini",
		Label:   "Orchestrator (Neon)",
	}
	next, code, relaunch := a.recoverRunNowWithContext(context.Background(), s, child, recoveryHistory{}, 0, "active@example.invalid", "", []string{"--conversation", convID}, 0, now.Add(-2*time.Minute), false)
	if !relaunch || code != 0 {
		t.Fatalf("proactive failed switch on still-viable account must resume same account, got relaunch=%v code=%d next=%+v", relaunch, code, next)
	}
	joined := strings.Join(next.Args, " ")
	if !strings.Contains(joined, "--resume "+convID) {
		t.Fatalf("expected --resume %s, got args=%v", convID, next.Args)
	}
}

func TestAwaitAutoSwapTargetUserChoseModelWaitDoesNotRepromptOnIneligibleTouch(t *testing.T) {
	origSleep, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	defer func() {
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origSleep, origWait, origNow
	}()
	autoSwapPaceSleep = func(context.Context, time.Duration) {}

	a, _, _ := newWS4TestApp(t)
	a.quota = nil
	baseNow := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	curNow := baseNow
	autoSwapNow = func() time.Time { return curNow }

	accs := NewAccounts()
	// Active Ultra hits 5h limit resetting in 20s (weekly 80% healthy).
	active := seedDualWindowPoolAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, baseNow.Add(20*time.Second), 80, baseNow.Add(48*time.Hour), baseNow)
	seedModelCatalog(active, []string{"gemini-4-neon"}, nil, baseNow)
	accs.Set("active@example.invalid", active)

	// Restricted Pro with 73% Gemini but gemini-4-neon DISABLED.
	pro73 := seedFamilyQuotaAccount("pro73@example.invalid", "g1-pro-tier", "Google AI Pro", 73, 0, baseNow)
	seedModelCatalog(pro73, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, baseNow)
	accs.Set("pro73@example.invalid", pro73)

	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	settings, _ := a.loadSettings()
	settings.AutoSwap.ModelPolicy = "ask"
	settings.AutoSwap.MaxWaitSeconds = 3600
	settings.Quota.CandidateStaleSeconds = 3600
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	var promptCount atomic.Int32
	a.modelMismatchPrompter = func(context.Context, modelMismatchSummary, time.Duration) (modelMismatchChoice, error) {
		promptCount.Add(1)
		return modelMismatchChoice{Action: "wait"}, nil
	}

	touchedOnce := false
	autoSwapWaitSleep = func(_ context.Context, d time.Duration) {
		curNow = curNow.Add(d)
		if !touchedOnce {
			touchedOnce = true
			// Touch quota-cache/accounts while waiting (simulating statusline/peer poll).
			touchPoolWake(a.paths, "poll")
		}
	}

	s := &runNowSession{
		settings:       settings,
		interactiveTTY: true,
		ui:             newAutoSwapTransitionUI(&bytes.Buffer{}, false),
	}
	out, cancelled := a.awaitAutoSwapTarget(context.Background(), s, "active@example.invalid", autoSwapNeed{Family: "gemini", Model: "Orchestrator (Neon)"})
	if cancelled || !out.Swapped || !out.SameAccountResume {
		t.Fatalf("expected same-account post-reset resume, got out=%+v cancelled=%v", out, cancelled)
	}
	if promptCount.Load() != 1 {
		t.Fatalf("expected model mismatch prompt ONCE (no re-prompt thrash on restricted 73%% Pro file touch), got %d prompts", promptCount.Load())
	}
}

func TestProbePostResetWakeResumesSameAccountAboveSwitchOutAndWakesOnNewAdd(t *testing.T) {
	origSleep, origWait, origNow := autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow
	defer func() {
		autoSwapPaceSleep, autoSwapWaitSleep, autoSwapNow = origSleep, origWait, origNow
	}()
	autoSwapPaceSleep = func(context.Context, time.Duration) {}

	t.Run("same-account resume accepts pct > SwitchOutPct even when below SwitchInPct", func(t *testing.T) {
		a, _, _ := newWS4TestApp(t)
		a.quota = nil
		now := time.Now().UTC()
		autoSwapNow = func() time.Time { return now }
		autoSwapWaitSleep = func(context.Context, time.Duration) {}

		accs := NewAccounts()
		// Recovered to 15% (> SwitchOutPct=5%, < SwitchInPct=25%).
		accs.Set("active@example.invalid", seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 15, 0, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.AutoSwap.SwitchOutPct = 5
		settings.AutoSwap.SwitchInPct = 25
		s := &runNowSession{settings: settings, ui: newAutoSwapTransitionUI(&bytes.Buffer{}, false)}

		probed, handled, aborted := a.probePostResetWake(context.Background(), s, "active@example.invalid", autoSwapNeed{Family: "gemini"}, autoSwapOutcome{
			SameAccountResume: true,
			RecoveryEmail:     "active@example.invalid",
		}, false)
		if aborted || !handled || !probed.Swapped || !probed.SameAccountResume {
			t.Fatalf("expected SameAccountResume at 15%% (> SwitchOutPct=5%%), got probed=%+v handled=%v aborted=%v", probed, handled, aborted)
		}
	})

	t.Run("breaks out of clock-skew retry backoff immediately on newly added eligible account", func(t *testing.T) {
		a, _, _ := newWS4TestApp(t)
		a.quota = nil
		baseNow := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		curNow := baseNow
		autoSwapNow = func() time.Time { return curNow }

		accs := NewAccounts()
		accs.Set("active@example.invalid", seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, baseNow))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()
		settings.Quota.CandidateStaleSeconds = 3600
		if err := a.store.SaveSettings(settings); err != nil {
			t.Fatal(err)
		}

		var totalSlept time.Duration
		added := false
		autoSwapWaitSleep = func(_ context.Context, d time.Duration) {
			totalSlept += d
			curNow = curNow.Add(d)
			if !added {
				added = true
				loaded, _ := a.store.Load(false)
				loaded.Set("new@example.invalid", seedFamilyQuotaAccount("new@example.invalid", "g1-ultra-tier", "Google AI Ultra", 100, 100, curNow))
				_ = a.store.Save(loaded)
				touchPoolWake(a.paths, "account_added")
			}
		}

		s := &runNowSession{settings: settings, ui: newAutoSwapTransitionUI(&bytes.Buffer{}, false)}
		probed, handled, aborted := a.probePostResetWake(context.Background(), s, "active@example.invalid", autoSwapNeed{Family: "gemini"}, autoSwapOutcome{
			SameAccountResume: true,
			RecoveryEmail:     "active@example.invalid",
		}, true)
		if aborted || !handled || !probed.Swapped || probed.TargetEmail != "new@example.invalid" {
			t.Fatalf("expected immediate swap to new@ during clock-skew backoff, got probed=%+v handled=%v aborted=%v", probed, handled, aborted)
		}
		if totalSlept >= 10*time.Second {
			t.Fatalf("expected early wake before full 30s retry backoff, slept %v", totalSlept)
		}
	})
}

func TestRepairRunSessionTokenRespectsLoginInProgress(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_STORE", "file")
	a, _, _ := newWS4TestApp(t)
	now := time.Now().UTC()

	accs := NewAccounts()
	acc := seedFamilyQuotaAccount("saved@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
	acc["token_data"] = tokenBlob(t, "saved@example.invalid", true, "rt-saved", now.Add(time.Hour))
	accs.Set("saved@example.invalid", acc)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Dir(a.paths.OAuthToken), 0o700)
	_ = atomicWriteJSON(a.paths.GoogleAccounts, map[string]any{"active": "saved@example.invalid", "old": []any{}})
	// Simulate addLoginFlow clearing OAuthToken while .login-in-progress is live.
	_ = os.Remove(a.paths.OAuthToken)
	cleanup := writeLoginInProgress(a.paths)
	defer cleanup()

	a.repairRunSessionToken(context.Background())
	if _, err := os.Stat(a.paths.OAuthToken); err == nil {
		t.Fatal("repairRunSessionToken must NOT write token while .login-in-progress is active")
	}
}

func TestResolveTierPaidDemotesRestrictedProCatalog(t *testing.T) {
	now := time.Now().UTC()
	restrictedPro := tierSnapshotAccount("trial-pro@example.invalid", "Pro Trial", "g1-pro-tier", "Google AI Pro · Trial", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.73, 72*time.Hour), poolBucket("5h", 1.0, 5*time.Hour)))
	seedModelCatalog(restrictedPro, []string{"gemini-4-hydrogen-high"}, []string{"claude-opus-5-5", "gemini-4-neon"}, now)

	fullPro := tierSnapshotAccount("full-pro@example.invalid", "Full Pro", "g1-pro-tier", "Google AI Pro", "paid", true, true,
		poolGroup("gemini", "Gemini", poolBucket("weekly", 0.50, 72*time.Hour), poolBucket("5h", 0.80, 5*time.Hour)))
	seedModelCatalog(fullPro, []string{"claude-opus-5-5", "gemini-4-neon", "gemini-4-hydrogen-high"}, nil, now)

	if info := resolveAccountTier(restrictedPro); info.Paid {
		t.Fatalf("restricted Pro catalog (gemini-4-neon disabled) must resolve Paid=false, got %+v", info)
	}
	if info := resolveAccountTier(fullPro); !info.Paid {
		t.Fatalf("unrestricted Pro catalog must resolve Paid=true, got %+v", info)
	}
	if accountAutoSwapTierRank(fullPro) <= accountAutoSwapTierRank(restrictedPro) {
		t.Fatalf("fullPro rank (%d) must beat restrictedPro rank (%d)", accountAutoSwapTierRank(fullPro), accountAutoSwapTierRank(restrictedPro))
	}
}

func TestTUIHorizonRelayStripReflectsEligibilityAndCircuitBreaker(t *testing.T) {
	a, _, _ := newWS4TestApp(t)
	a.p = makePalette(false)
	a.color = false
	now := time.Now().UTC()

	accs := NewAccounts()
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 10, 10, now)
	active["name"] = "Active Ultra"
	seedModelCatalog(active, []string{"gemini-4-neon", "claude-opus-5-5"}, nil, now)
	accs.Set("active@example.invalid", active)

	prot := seedFamilyQuotaAccount("prot@example.invalid", "g1-ultra-tier", "Google AI Ultra", 99, 99, now)
	prot["name"] = "Protected Ultra"
	prot["protected"] = true
	seedModelCatalog(prot, []string{"gemini-4-neon"}, nil, now)
	accs.Set("prot@example.invalid", prot)

	restricted := seedFamilyQuotaAccount("pro73@example.invalid", "g1-pro-tier", "Google AI Pro", 73, 73, now)
	restricted["name"] = "Pro Restricted"
	seedModelCatalog(restricted, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon", "claude-opus-5-5"}, now)
	accs.Set("pro73@example.invalid", restricted)

	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	state := newTUIState(accs, "active@example.invalid")
	state.active = "active@example.invalid"
	state.selectedEmail = state.active
	state.settings = defaultSettings()
	state.settings.AutoSwap.Enabled = true

	// Protected Ultra must be ignored; restricted Pro must be clearly marked limited models (not a clean ready target).
	rows := a.tuiHorizonRelayStrip(state, 110)
	joined := stripEscapes(strings.Join(rows, "\n"))
	if strings.Contains(joined, "Protected Ultra") {
		t.Fatalf("relay strip must not advertise protected account:\n%s", joined)
	}
	if !strings.Contains(joined, "limited") {
		t.Fatalf("relay strip must tag restricted-catalog standby clearly instead of green ready:\n%s", joined)
	}

	// Open circuit breaker must surface directly on relay strip.
	a.saveAutoSwapState(AutoSwapState{CircuitOpen: true, CircuitReason: "safety halt"})
	rowsOpen := a.tuiHorizonRelayStrip(state, 110)
	joinedOpen := stripEscapes(strings.Join(rowsOpen, "\n"))
	if !strings.Contains(strings.ToLower(joinedOpen), "breaker open") {
		t.Fatalf("relay strip must show breaker open when CircuitOpen=true:\n%s", joinedOpen)
	}

	// Reset breaker and verify a standby with 43% Gemini + 0% 3P (in 3P cooldown)
	// still appears on the relay strip at 43% rather than being hidden by 0% 3P.
	a.saveAutoSwapState(AutoSwapState{})
	gem43 := seedFamilyQuotaAccount("gem43@example.invalid", "g1-ultra-tier", "Google AI Ultra", 43, 0, now)
	gem43["name"] = "Beta Gemini"
	seedModelCatalog(gem43, []string{"gemini-4-neon", "claude-opus-5-5"}, nil, now)
	accs.Set("gem43@example.invalid", gem43)
	// Account-wide cooldown (family="") must still exclude a candidate even with high quota.
	cooled := seedFamilyQuotaAccount("cooled@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now)
	cooled["name"] = "Cooled Ultra"
	apply429Cooldown(cooled, "", "", 10*time.Minute, now)
	seedModelCatalog(cooled, []string{"gemini-4-neon", "claude-opus-5-5"}, nil, now)
	accs.Set("cooled@example.invalid", cooled)

	state2 := newTUIState(accs, "active@example.invalid")
	state2.active = "active@example.invalid"
	state2.selectedEmail = state2.active
	state2.settings = defaultSettings()
	state2.settings.AutoSwap.Enabled = true
	rowsMixed := a.tuiHorizonRelayStrip(state2, 110)
	joinedMixed := stripEscapes(strings.Join(rowsMixed, "\n"))
	if strings.Contains(joinedMixed, "Cooled Ultra") {
		t.Fatalf("relay strip must exclude account with account-wide cooldown:\n%s", joinedMixed)
	}
	if !strings.Contains(joinedMixed, "Beta Gemini (43%)") {
		t.Fatalf("relay strip must surface 43%% Gemini standby even when 3P is 0%%:\n%s", joinedMixed)
	}
}

func TestTier2StandbyPreWarmChecksModelCapabilityAndActiveDrainingFamily(t *testing.T) {
	now := time.Now().UTC()
	settings := defaultSettings()
	settings.AutoSwap.Enabled = true
	settings.AutoSwap.SwitchInPct = 25
	settings.AutoSwap.ModelPolicy = "ask"

	accs := NewAccounts()
	// Active Ultra: Gemini=15% (draining!), 3P=0% (already dead).
	active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 15, 0, now)
	seedModelCatalog(active, []string{"gemini-4-neon", "claude-opus-5-5"}, nil, now)
	accs.Set("active@example.invalid", active)

	// Fresh restricted Pro with 73% Gemini (neon disabled) — must NOT satisfy pre-warm!
	pro73 := seedFamilyQuotaAccount("pro73@example.invalid", "g1-pro-tier", "Google AI Pro", 73, 0, now)
	seedModelCatalog(pro73, []string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon", "claude-opus-5-5"}, now)
	accs.Set("pro73@example.invalid", pro73)

	// Stale Ultra backup with Gemini=80%, 3P=0% — MUST be selected for pre-warm (because active draining pool is Gemini, not dead 3P!).
	staleUltra := seedFamilyQuotaAccount("stale-ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 0, now.Add(-20*time.Minute))
	accs.Set("stale-ultra@example.invalid", staleUltra)

	got := tier2StandbyPreWarmEmails(accs, settings, "active@example.invalid", now, nil, map[string]time.Time{})
	if len(got) != 1 || got[0] != "stale-ultra@example.invalid" {
		t.Fatalf("expected pre-warm to pick stale-ultra@ for active draining Gemini pool (ignoring restricted pro73@), got %v", got)
	}
}

func TestWS4Step2EdgeCases(t *testing.T) {
	t.Run("blockedTriggerTTL expires from firstAt despite repeated refreshes", func(t *testing.T) {
		trig := &childTrigger{}
		t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		trig.setBlockedTrigger(agyErrorInfo{Class: agyErrClassQuota}, "Gemini 4 Neon", "gemini", "no_candidate", "none", t0)
		refreshAt := t0.Add(blockedTriggerTTL - 10*time.Second)
		trig.setBlockedTrigger(agyErrorInfo{Class: agyErrClassQuota}, "Gemini 4 Neon", "gemini", "no_candidate", "none", refreshAt)
		blk, ok := trig.blockedSnapshot()
		if !ok {
			t.Fatal("expected blocked trigger snapshot")
		}
		if !blk.firstAt.Equal(t0) {
			t.Fatalf("firstAt = %v, want preserved initial %v", blk.firstAt, t0)
		}
		if !blk.at.Equal(refreshAt) {
			t.Fatalf("at = %v, want latest refresh %v", blk.at, refreshAt)
		}
		if refreshAt.Add(15*time.Second).Sub(blk.firstAt) < blockedTriggerTTL {
			t.Fatal("expected TTL measured from firstAt to have expired")
		}
	})

	t.Run("zeroProgressCrossTermDedupe vs second rapid failure cooling account", func(t *testing.T) {
		st := AutoSwapState{}
		t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		if cooled := st.recordZeroProgressSwapForAccount("a@example.invalid", 0, 30*time.Second, false, t0); cooled {
			t.Fatal("first zero-progress swap should not hit consecutive limit")
		}
		if cooled := st.recordZeroProgressSwapForAccount("a@example.invalid", 0, 30*time.Second, false, t0.Add(3*time.Second)); cooled {
			t.Fatal("within 5s cross-term dedupe must not cool")
		}
		if st.AccountZeroProgress["a@example.invalid"] != 1 {
			t.Fatalf("count = %d, want 1 after dedupe", st.AccountZeroProgress["a@example.invalid"])
		}
		if cooled := st.recordZeroProgressSwapForAccount("a@example.invalid", 0, 30*time.Second, false, t0.Add(10*time.Second)); cooled {
			t.Fatal("per-account zero-progress cooldown must not trip global CircuitOpen")
		}
		if st.CircuitOpen {
			t.Fatal("global CircuitOpen must remain false")
		}
		if st.AccountZeroProgress["a@example.invalid"] != 2 {
			t.Fatalf("count = %d, want 2", st.AccountZeroProgress["a@example.invalid"])
		}
		if rem := st.accountCooldownRemaining("a@example.invalid", t0.Add(11*time.Second)); rem <= 0 {
			t.Fatal("expected AccountCooldowns entry on second rapid zero-progress failure")
		}
	})

	t.Run("accountHadPoolResetSince detects rolled-forward future reset_at", func(t *testing.T) {
		since := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
		now := since.Add(2 * time.Hour)
		obs := since.Add(time.Hour)
		acc5h := Account{
			"quota_snapshot": map[string]any{
				"observed_at": isoTime(obs),
				"groups": []any{
					map[string]any{
						"id": "gemini",
						"buckets": []any{
							map[string]any{
								"window":             "5h",
								"remaining_fraction": 0.9,
								"reset_at":           isoTime(since.Add(6 * time.Hour)),
							},
						},
					},
				},
			},
		}
		if !accountHadPoolResetSince(acc5h, "gemini", since, now) {
			t.Fatal("expected rolled-forward 5h reset_at to be detected as pool reset since")
		}
		accWeekly := Account{
			"quota_snapshot": map[string]any{
				"observed_at": isoTime(obs),
				"groups": []any{
					map[string]any{
						"id": "third_party",
						"buckets": []any{
							map[string]any{
								"window":             "weekly",
								"remaining_fraction": 1.0,
								"reset_at":           isoTime(since.Add(7*24*time.Hour + 30*time.Minute)),
							},
						},
					},
				},
			},
		}
		if !accountHadPoolResetSince(accWeekly, "claude", since, now) {
			t.Fatal("expected rolled-forward weekly reset_at to be detected as pool reset since")
		}
	})

	t.Run("verifyCandidateAccount respects HaltOnTosViolation=false", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "loadCodeAssist") {
				_, _ = w.Write([]byte(`{"ineligibleTiers":[{"reasonCode":"ACCOUNT_SUSPENDED","reasonMessage":"suspended"}]}`))
				return
			}
			http.NotFound(w, r)
		}))
		defer srv.Close()

		a, _, _ := newWS4TestApp(t)
		a.http.cloudAPI = srv.URL + "/"
		a.http.oauthURL = srv.URL + "/oauth"
		now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
		accs := NewAccounts()
		susp := seedFamilyQuotaAccount("susp@example.invalid", "g1-pro-tier", "Google AI Pro", 80, 80, now.Add(-2*time.Hour))
		susp["token_data"] = tokenBlob(t, "susp@example.invalid", true, "rt-susp", now.Add(time.Hour))
		accs.Set("susp@example.invalid", susp)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		cfg := defaultSettings().AutoSwap
		cfg.HaltOnTosViolation = false
		st := AutoSwapState{}
		failures := 0
		cand, ok, out := a.verifyCandidateAccount(context.Background(), cfg, accs, nil, &st, 0, "susp@example.invalid", true, false, &failures, now)
		if ok || cand != nil || out != nil {
			t.Fatalf("expected (nil, false, nil) when HaltOnTosViolation=false, got ok=%v out=%+v", ok, out)
		}
		if st.CircuitOpen || a.loadAutoSwapState().CircuitOpen {
			t.Fatal("HaltOnTosViolation=false must not trip circuit breaker")
		}
	})

	t.Run("prepareSameAccountCrossPoolSummaryWithProfile scopes backup peek to profile", func(t *testing.T) {
		a, _, _ := newWS4TestApp(t)
		a.quota = nil
		now := time.Now().UTC()
		accs := NewAccounts()
		active := seedFamilyQuotaAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 90, now)
		seedModelCatalog(active, []string{"gemini-4-neon", "claude-opus-5-5"}, nil, now)
		inProf := seedFamilyQuotaAccount("inprof@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 80, now)
		seedModelCatalog(inProf, []string{"gemini-4-neon", "claude-opus-5-5"}, nil, now)
		outProf := seedFamilyQuotaAccount("outprof@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, now)
		seedModelCatalog(outProf, []string{"gemini-4-neon", "claude-opus-5-5"}, nil, now)
		accs.Set("active@example.invalid", active)
		accs.Set("inprof@example.invalid", inProf)
		accs.Set("outprof@example.invalid", outProf)
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings := defaultSettings()
		settings.Quota.CandidateStaleSeconds = 3600
		settings.Profiles = map[string]Profile{
			"work": {Account: "active@example.invalid", ReserveAccounts: []string{"inprof@example.invalid"}},
			"solo": {Account: "active@example.invalid"},
		}
		need := autoSwapNeed{Family: "gemini", ActiveModelFamily: "gemini", Model: "Gemini 4 Neon"}
		sum, ok := a.prepareSameAccountCrossPoolSummaryWithProfile(context.Background(), accs, settings, "active@example.invalid", "work", need, nil, now)
		if !ok || !sum.BackupReady || !strings.Contains(sum.BackupHint, "inprof@example.invalid") {
			t.Fatalf("expected backup scoped to work profile (inprof@), got ok=%v ready=%v hint=%q", ok, sum.BackupReady, sum.BackupHint)
		}
		sumSolo, okSolo := a.prepareSameAccountCrossPoolSummaryWithProfile(context.Background(), accs, settings, "active@example.invalid", "solo", need, nil, now)
		if !okSolo || sumSolo.BackupReady {
			t.Fatalf("expected BackupReady=false for solo profile, got ok=%v ready=%v hint=%q", okSolo, sumSolo.BackupReady, sumSolo.BackupHint)
		}
		_ = slices.Contains([]string{sum.BackupHint}, "")
	})
}
