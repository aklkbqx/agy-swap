package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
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

func TestCircuitBreakerFailClosedToSVerifyAndSuspendedPreserved(t *testing.T) {
	t.Run("shouldClearEligibility never clears suspended on auth invalidation", func(t *testing.T) {
		now := time.Now().UTC()
		suspAcc := Account{
			"email":       "banned@example.invalid",
			"eligibility": (&eligibilityError{Reason: "TOS_VIOLATION", Message: "Account suspended", URL: "https://support.google.com/appeal", Suspended: true}).record(now),
		}
		verifyAcc := Account{
			"email":       "verify@example.invalid",
			"eligibility": (&eligibilityError{Reason: "VALIDATION_REQUIRED", Message: "Verify", URL: "https://accounts.google.com/v", Suspended: false}).record(now),
		}

		authErrs := []error{
			errors.New("OAuth refresh failed (HTTP 400): invalid_grant"),
			errors.New("OAuth refresh failed (HTTP 401): unauthorized"),
			&cloudError{Status: http.StatusUnauthorized, Body: []byte("unauthorized")},
			errVaultEntryUnavailable,
		}
		for _, authErr := range authErrs {
			if shouldClearEligibility(suspAcc, authErr) {
				t.Fatalf("shouldClearEligibility(suspended, %v) = true, want false", authErr)
			}
			if !shouldClearEligibility(verifyAcc, authErr) {
				t.Fatalf("shouldClearEligibility(verify_required, %v) = false, want true", authErr)
			}
		}

		if !shouldClearEligibility(suspAcc, nil) {
			t.Fatal("shouldClearEligibility(suspended, nil) = false, want true")
		}
		if !shouldClearEligibility(suspAcc, markEligibilityPassed(errors.New("HTTP 503"))) {
			t.Fatal("shouldClearEligibility(suspended, eligibilityPassedError) = false, want true")
		}
	})

	t.Run("Refresh preserves suspended record on HTTP 400 invalid_grant and marks reauth_required", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
		}))
		defer server.Close()

		paths := testPaths(t)
		store := NewStore(paths)
		httpSvc := NewHTTPService(io.Discard)
		httpSvc.oauthURL = server.URL + "/oauth"
		httpSvc.cloudAPI = server.URL + "/"
		service := NewQuotaService(httpSvc, store)

		email := "banned@example.invalid"
		accounts := NewAccounts()
		accounts.Set(email, Account{
			"email":      email,
			"token_data": tokenBlob(t, email, true, "r-banned", time.Now().Add(-time.Hour)),
			"eligibility": (&eligibilityError{
				Reason:    "TOS_VIOLATION",
				Message:   "Suspended for Terms of Service violation",
				URL:       "https://support.google.com/appeal",
				Suspended: true,
			}).record(time.Now().UTC()),
		})
		if err := store.Save(accounts); err != nil {
			t.Fatal(err)
		}

		failures := service.refreshSingleForVerify(context.Background(), accounts, email)
		if !strings.Contains(failures[email], "OAuth") {
			t.Fatalf("expected OAuth refresh error, got %v", failures)
		}
		if !accountIsSuspended(accounts.ByEmail[email]) {
			t.Fatalf("in-memory suspended state was cleared on invalid_grant: %#v", accounts.ByEmail[email]["eligibility"])
		}
		if !isAccountReauthRequired(accounts.ByEmail[email]) {
			t.Fatalf("expected token_status=reauth_required after invalid_grant, got %#v", accounts.ByEmail[email]["token_status"])
		}

		reloaded, err := store.Load(false)
		if err != nil {
			t.Fatal(err)
		}
		if !accountIsSuspended(reloaded.ByEmail[email]) {
			t.Fatalf("persisted suspended state was cleared on invalid_grant: %#v", reloaded.ByEmail[email]["eligibility"])
		}
		if !isAccountReauthRequired(reloaded.ByEmail[email]) {
			t.Fatalf("expected persisted token_status=reauth_required, got %#v", reloaded.ByEmail[email]["token_status"])
		}
	})

	t.Run("supervisorFatalHaltForLine scans core backend sources and ignores external sources", func(t *testing.T) {
		fatalCases := []struct {
			line  string
			class agyErrorClass
		}{
			{`E1202 12:00:00.000000 1 client.go:40] TOS_VIOLATION: account suspended`, agyErrClassTOS},
			{`E1202 12:00:00.000000 1 provider.go:72] VALIDATION_REQUIRED: verify your account`, agyErrClassVerify},
			{`E1202 12:00:00.000000 1 server.go:120] account_disabled`, agyErrClassTOS},
			{`F1202 12:00:00.000000 1 server_oauth.go:50] account disabled`, agyErrClassTOS},
			{`E1202 12:00:00.000000 1 store_client.go:84] policy violation`, agyErrClassTOS},
			{`E1202 12:00:00.000000 1 cascade_manager.go:95] appeal_url=https://appeals.google.com/case`, agyErrClassTOS},
			{`E1202 12:00:00.000000 1 error_parsing.go:18] https://appeals.google.com/review`, agyErrClassTOS},
		}
		for _, tc := range fatalCases {
			info, fatal := supervisorFatalHaltForLine(tc.line)
			if !fatal || info.Class != tc.class || info.Action != agyErrActionHalt {
				t.Fatalf("supervisorFatalHaltForLine(%q) = (%+v, %v), want (%q, true)", tc.line, info, fatal, tc.class)
			}
		}

		ignoredLines := []string{
			`I1202 12:00:00.000000 1 server.go:10] TOS_VIOLATION in docs`,
			`E1202 12:00:00.000000 1 connector.go:77] VALIDATION_REQUIRED: external connector`,
			`E1202 12:00:00.000000 1 llm_monitor.go:10] TOS_VIOLATION`,
			`E1202 12:00:00.000000 1 mcp_oauth.go:88] TOS_VIOLATION`,
			`E1202 12:00:00.000000 1 mcp_manager.go:99] VALIDATION_REQUIRED`,
			`E1202 12:00:00.000000 1 mcp_client.go:44] account_disabled`,
			`E1202 12:00:00.000000 1 rpcs_plugin_auth.go:110] account disabled`,
		}
		for _, line := range ignoredLines {
			if info, fatal := supervisorFatalHaltForLine(line); fatal {
				t.Fatalf("supervisorFatalHaltForLine(%q) = (%+v, true), want false", line, info)
			}
		}
	})

	t.Run("verifyProactiveCandidatesOnEdge persists CircuitOpen on suspended discovery", func(t *testing.T) {
		now := time.Now().UTC()
		stale := now.Add(-2 * time.Hour)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":403,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TOS_VIOLATION","metadata":{"appeal_url":"https://support.google.com/appeal","uiMessage":"Account suspended"}}]}}`)
		}))
		defer srv.Close()

		a, _, _ := newPhaseTestApp(t)
		a.http.cloudAPI = srv.URL + "/"
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.MinDwellSeconds = 0
			s.AutoSwap.HaltOnTosViolation = true
		})

		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 5, true, 5, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 80, true, 80, stale))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}

		settings, _ := a.loadSettings()
		if a.ensureProactiveSwapReadyFor(context.Background(), accs, settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now) {
			t.Fatal("expected suspended backup probe to return false")
		}
		st := a.loadAutoSwapState()
		if !st.CircuitOpen || !strings.Contains(st.CircuitReason, "b@example.invalid") {
			t.Fatalf("expected CircuitOpen=true persisted on suspended discovery, got %+v", st)
		}
	})

	t.Run("verifyReactivePrimaryCandidates persists CircuitOpen on suspended discovery", func(t *testing.T) {
		t.Setenv("AGY_SWAP_SESSION_STORE", "file")
		now := time.Now().UTC()
		stale := now.Add(-2 * time.Hour)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error":{"code":403,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TOS_VIOLATION","metadata":{"appeal_url":"https://support.google.com/appeal","uiMessage":"Account suspended"}}]}}`)
		}))
		defer srv.Close()

		a, _, _ := newPhaseTestApp(t)
		a.http.cloudAPI = srv.URL + "/"
		saveReactiveTestSettings(t, a, func(s *AppSettings) {
			s.AutoSwap.MinDwellSeconds = 0
			s.AutoSwap.HaltOnTosViolation = true
		})

		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 2, true, 0, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 80, true, 80, stale))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")

		settings, _ := a.loadSettings()
		dec := a.evaluateReactiveSwapFeasibility(context.Background(), settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
		if dec.Feasible || dec.Status != "circuit_open" {
			t.Fatalf("expected circuit_open decision, got %+v", dec)
		}
		st := a.loadAutoSwapState()
		if !st.CircuitOpen || !strings.Contains(st.CircuitReason, "b@example.invalid") {
			t.Fatalf("expected CircuitOpen=true persisted on reactive probe suspended discovery, got %+v", st)
		}
	})

	t.Run("verifyProactiveCandidatesOnEdge serializes concurrent terminals under reactive guard lock", func(t *testing.T) {
		now := time.Now().UTC()
		stale := now.Add(-2 * time.Hour)
		reset := now.Add(4 * time.Hour).Format(time.RFC3339)

		const workers = 6
		allStarted := make(chan struct{})
		var startedCount atomic.Int32
		var loadCodeAssistHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/loadCodeAssist":
				loadCodeAssistHits.Add(1)
				<-allStarted
				fmt.Fprint(w, `{"cloudaicompanionProject":"p","paidTier":{"id":"g1-pro-tier"}}`)
			case "/retrieveUserQuotaSummary":
				fmt.Fprintf(w, `{"groups":[{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9,"resetTime":%q}]}]}`, reset)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		a, _, _ := newPhaseTestApp(t)
		a.http.cloudAPI = srv.URL + "/"
		saveReactiveTestSettings(t, a, func(s *AppSettings) { s.AutoSwap.MinDwellSeconds = 0 })

		accs := NewAccounts()
		accs.Set("a@example.invalid", seedDualFamilyAccount("a@example.invalid", "g1-pro-tier", "Google AI Pro", 5, true, 5, now))
		accs.Set("b@example.invalid", seedDualFamilyAccount("b@example.invalid", "g1-pro-tier", "Google AI Pro", 80, true, 80, stale))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}
		settings, _ := a.loadSettings()

		apps := make([]*Application, workers)
		for i := 0; i < workers; i++ {
			var outBuf, errBuf bytes.Buffer
			st := NewStore(a.paths)
			httpSvc := NewHTTPService(&errBuf)
			httpSvc.cloudAPI = srv.URL + "/"
			v := NewAccountVault(a.paths)
			qs := NewQuotaService(httpSvc, st)
			qs.SetVault(v)
			apps[i] = &Application{
				Version:     a.Version,
				In:          strings.NewReader(""),
				Out:         &outBuf,
				Err:         &errBuf,
				paths:       a.paths,
				store:       st,
				credentials: NewCredentials(a.paths),
				vault:       v,
				http:        httpSvc,
				quota:       qs,
			}
		}

		var wg sync.WaitGroup
		wg.Add(workers)
		results := make([]bool, workers)
		for i := 0; i < workers; i++ {
			idx := i
			go func() {
				defer wg.Done()
				if startedCount.Add(1) == workers {
					close(allStarted)
				}
				results[idx] = apps[idx].ensureProactiveSwapReadyFor(context.Background(), nil, settings, "a@example.invalid", "", autoSwapNeed{Family: "gemini"}, now)
			}()
		}
		wg.Wait()

		for i, ok := range results {
			if !ok {
				t.Fatalf("worker %d got ready=false, want true", i)
			}
		}
		if got := loadCodeAssistHits.Load(); got != 1 {
			t.Fatalf("expected concurrent proactive probes to coalesce to 1 loadCodeAssist call, got %d", got)
		}
	})
}

func makeSafetyPaidAccount(email, tierID, tierName string, paid bool, now time.Time) Account {
	acc := seedFamilyQuotaAccount(email, tierID, tierName, 90, 90, now)
	snap := getMap(acc["quota_snapshot"])
	tier := getMap(snap["tier"])
	if paid {
		tier["source"] = "paid"
		tier["paid"] = true
	} else {
		tier["source"] = "current"
		tier["paid"] = false
	}
	return acc
}

func TestRelaunchHandoffModeFailClosedPaidAndNoSwarm(t *testing.T) {
	now := time.Now().UTC()
	paidPro := makeSafetyPaidAccount("paid-pro@example.invalid", "g1-pro-tier", "Google AI Pro", true, now)
	paidUltra := makeSafetyPaidAccount("paid-ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", true, now)
	unpaidPro := makeSafetyPaidAccount("unpaid-pro@example.invalid", "g1-pro-tier", "Google AI Pro", false, now)
	unpaidUltra := makeSafetyPaidAccount("unpaid-ultra@example.invalid", "g1-ultra-tier", "Google AI Ultra", false, now)
	freeAcc := seedFamilyQuotaAccount("free@example.invalid", "free-tier", "Free", 90, 90, now)
	unknownAcc := Account{"email": "unknown@example.invalid"}

	t.Run("isConfirmedPaidAccount fails closed on unknown free and unpaid", func(t *testing.T) {
		if isConfirmedPaidAccount(nil) {
			t.Fatal("nil account must not be confirmed paid")
		}
		if isConfirmedPaidAccount(unknownAcc) {
			t.Fatal("tierClassUnknown must not be confirmed paid")
		}
		if isConfirmedPaidAccount(freeAcc) {
			t.Fatal("free account must not be confirmed paid")
		}
		if isConfirmedPaidAccount(unpaidPro) {
			t.Fatal("unpaid Pro must not be confirmed paid")
		}
		if isConfirmedPaidAccount(unpaidUltra) {
			t.Fatal("unpaid Ultra must not be confirmed paid")
		}
		if !isConfirmedPaidAccount(paidPro) {
			t.Fatal("paid Pro must be confirmed paid")
		}
		if !isConfirmedPaidAccount(paidUltra) {
			t.Fatal("paid Ultra must be confirmed paid")
		}
	})

	t.Run("hasSwarmOrSubagents detects swarm dir and subagent json files", func(t *testing.T) {
		home := t.TempDir()
		if hasSwarmOrSubagents(home, "conv-empty") {
			t.Fatal("missing brain dir must return false")
		}
		if hasSwarmOrSubagents(home, "../escape") {
			t.Fatal("traversal convID must return false")
		}

		// Empty swarm dir returns false.
		emptySwarm := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-empty-swarm", ".system_generated", "swarm")
		if err := os.MkdirAll(emptySwarm, 0o700); err != nil {
			t.Fatal(err)
		}
		if hasSwarmOrSubagents(home, "conv-empty-swarm") {
			t.Fatal("empty swarm directory must return false")
		}

		// Non-empty swarm dir returns true.
		if err := os.WriteFile(filepath.Join(emptySwarm, "swarm.json"), []byte(`{"id":"s1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if !hasSwarmOrSubagents(home, "conv-empty-swarm") {
			t.Fatal("non-empty swarm directory must return true")
		}

		// Subagents dir with non-json file returns false; with *.json returns true.
		subDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-sub", ".system_generated", "subagents")
		if err := os.MkdirAll(subDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "README.txt"), []byte("ignore"), 0o600); err != nil {
			t.Fatal(err)
		}
		if hasSwarmOrSubagents(home, "conv-sub") {
			t.Fatal("subagents dir without *.json must return false")
		}
		if err := os.WriteFile(filepath.Join(subDir, "worker-1.json"), []byte(`{"conversationId":"w1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if !hasSwarmOrSubagents(home, "conv-sub") {
			t.Fatal("subagents dir with *.json must return true")
		}
	})

	t.Run("resolveRelaunchHandoffModeForSession blocks cross-account unpaid or swarm sessions", func(t *testing.T) {
		home := t.TempDir()
		swarmDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-swarm", ".system_generated", "swarm")
		if err := os.MkdirAll(swarmDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(swarmDir, "swarm.json"), []byte(`{"id":"s1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		subDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-subagent", ".system_generated", "subagents")
		if err := os.MkdirAll(subDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, "w1.json"), []byte(`{"conversationId":"w1"}`), 0o600); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name string
			pol  relaunchHandoffPolicy
			want string
		}{
			{
				name: "paid-to-paid opt-in without swarm resumes",
				pol: relaunchHandoffPolicy{
					Mode: "resume", OwnerEmail: "a@x", TargetEmail: "b@x",
					AllowCrossAccount: true, SourceAccount: paidPro, TargetAccount: paidUltra,
					Home: home, ConvID: "conv-plain",
				},
				want: "resume",
			},
			{
				name: "paid-to-paid opt-in WITH swarm forces clean-summary",
				pol: relaunchHandoffPolicy{
					Mode: "resume", OwnerEmail: "a@x", TargetEmail: "b@x",
					AllowCrossAccount: true, SourceAccount: paidPro, TargetAccount: paidUltra,
					Home: home, ConvID: "conv-swarm",
				},
				want: "clean-summary",
			},
			{
				name: "paid-to-paid opt-in WITH subagents forces clean-summary",
				pol: relaunchHandoffPolicy{
					Mode: "resume", OwnerEmail: "a@x", TargetEmail: "b@x",
					AllowCrossAccount: true, SourceAccount: paidPro, TargetAccount: paidUltra,
					Home: home, ConvID: "conv-subagent",
				},
				want: "clean-summary",
			},
			{
				name: "unknown source fails closed to clean-summary",
				pol: relaunchHandoffPolicy{
					Mode: "resume", OwnerEmail: "a@x", TargetEmail: "b@x",
					AllowCrossAccount: true, SourceAccount: unknownAcc, TargetAccount: paidUltra,
					Home: home, ConvID: "conv-plain",
				},
				want: "clean-summary",
			},
			{
				name: "free source fails closed to clean-summary",
				pol: relaunchHandoffPolicy{
					Mode: "resume", OwnerEmail: "a@x", TargetEmail: "b@x",
					AllowCrossAccount: true, SourceAccount: freeAcc, TargetAccount: paidUltra,
					Home: home, ConvID: "conv-plain",
				},
				want: "clean-summary",
			},
			{
				name: "unpaid Pro source fails closed to clean-summary",
				pol: relaunchHandoffPolicy{
					Mode: "resume", OwnerEmail: "a@x", TargetEmail: "b@x",
					AllowCrossAccount: true, SourceAccount: unpaidPro, TargetAccount: paidUltra,
					Home: home, ConvID: "conv-plain",
				},
				want: "clean-summary",
			},
			{
				name: "unpaid Ultra target fails closed to clean-summary",
				pol: relaunchHandoffPolicy{
					Mode: "resume", OwnerEmail: "a@x", TargetEmail: "b@x",
					AllowCrossAccount: true, SourceAccount: paidPro, TargetAccount: unpaidUltra,
					Home: home, ConvID: "conv-plain",
				},
				want: "clean-summary",
			},
			{
				name: "same-account free with swarm STILL resumes",
				pol: relaunchHandoffPolicy{
					Mode: "clean-summary", OwnerEmail: "a@x", TargetEmail: "a@x",
					AllowCrossAccount: false, SourceAccount: freeAcc, TargetAccount: freeAcc,
					Home: home, ConvID: "conv-swarm",
				},
				want: "resume",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got := resolveRelaunchHandoffModeForSession(tc.pol); got != tc.want {
					t.Fatalf("resolveRelaunchHandoffModeForSession() = %q, want %q", got, tc.want)
				}
			})
		}

		// Verify store-backed Application helpers enforce the same fail-closed policy.
		appStore, _, _ := newPhaseTestApp(t)
		storedAccs := NewAccounts()
		storedAccs.Set("paid-pro@example.invalid", paidPro)
		storedAccs.Set("paid-ultra@example.invalid", paidUltra)
		storedAccs.Set("unpaid-pro@example.invalid", unpaidPro)
		if err := appStore.store.Save(storedAccs); err != nil {
			t.Fatal(err)
		}
		if !appStore.isAccountConfirmedPaid("paid-pro@example.invalid") {
			t.Fatal("isAccountConfirmedPaid(paid-pro) = false, want true")
		}
		if appStore.isAccountConfirmedPaid("unpaid-pro@example.invalid") {
			t.Fatal("isAccountConfirmedPaid(unpaid-pro) = true, want false")
		}
		if appStore.isAccountConfirmedPaid("missing@example.invalid") {
			t.Fatal("isAccountConfirmedPaid(missing) = true, want false")
		}
		if got := appStore.resolveSessionRelaunchHandoffMode(nil, "resume", "paid-pro@example.invalid", "paid-ultra@example.invalid", "conv-plain", true); got != "resume" {
			t.Fatalf("resolveSessionRelaunchHandoffMode(paid->paid) = %q, want resume", got)
		}
		if got := appStore.resolveSessionRelaunchHandoffMode(nil, "resume", "unpaid-pro@example.invalid", "paid-ultra@example.invalid", "conv-plain", true); got != "clean-summary" {
			t.Fatalf("resolveSessionRelaunchHandoffMode(unpaid->paid) = %q, want clean-summary", got)
		}
		appSwarmDir := filepath.Join(appStore.paths.Home, ".gemini", "antigravity-cli", "brain", "conv-app-swarm", ".system_generated", "swarm")
		if err := os.MkdirAll(appSwarmDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(appSwarmDir, "swarm.json"), []byte(`{"id":"s2"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := appStore.resolveSessionRelaunchHandoffMode(nil, "resume", "paid-pro@example.invalid", "paid-ultra@example.invalid", "conv-app-swarm", true); got != "clean-summary" {
			t.Fatalf("resolveSessionRelaunchHandoffMode(paid->paid+swarm) = %q, want clean-summary", got)
		}
	})

	t.Run("subagent convIDs never evict coordinator ownership", func(t *testing.T) {
		a, _, _ := newPhaseTestApp(t)
		base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

		// Record 5 coordinator conversations at T0..T4.
		for i := 0; i < 5; i++ {
			coordID := fmt.Sprintf("coord-%02d", i)
			if got := a.recordConversationOwner(coordID, "coord@example.invalid", base.Add(time.Duration(i)*time.Minute)); got != "coord@example.invalid" {
				t.Fatalf("recordConversationOwner(%s) = %q", coordID, got)
			}
		}

		// Register one auto-detected subagent under coord-00/.system_generated/subagents/.
		autoSubID := "auto-subagent-uuid-01"
		subDir := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "brain", "coord-00", ".system_generated", "subagents")
		if err := os.MkdirAll(subDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subDir, autoSubID+".json"), []byte(`{"conversationId":"`+autoSubID+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		a.recordConversationOwner(autoSubID, "coord@example.invalid", base.Add(10*time.Minute))

		// Flood more than maxConversationOwners subagent conversations.
		for i := 0; i < maxConversationOwners+25; i++ {
			subID := fmt.Sprintf("subagent-%04d", i)
			a.recordConversationOwnerWithRole(subID, "worker@example.invalid", true, base.Add(time.Hour+time.Duration(i)*time.Second))
		}

		// Every coordinator ownership entry MUST survive untouched.
		for i := 0; i < 5; i++ {
			coordID := fmt.Sprintf("coord-%02d", i)
			if got := a.conversationOwner(coordID); got != "coord@example.invalid" {
				t.Fatalf("coordinator %s evicted by subagent churn! got %q", coordID, got)
			}
		}

		// Direct pruneConversationOwners must evict subagents before coordinators.
		mixed := map[string]conversationOwnerRecord{
			"coord-old": {Email: "a@x", FirstSeen: base, Subagent: false},
			"sub-new-1": {Email: "a@x", FirstSeen: base.Add(time.Hour), Subagent: true},
			"sub-new-2": {Email: "a@x", FirstSeen: base.Add(2 * time.Hour), Subagent: true},
		}
		pruneConversationOwners(mixed, 2)
		if _, ok := mixed["coord-old"]; !ok {
			t.Fatal("pruneConversationOwners must evict subagent entries before older coordinator entries")
		}
		if _, ok := mixed["sub-new-1"]; ok {
			t.Fatal("oldest subagent should be evicted first")
		}
	})
}

func TestSyncIdentityAtomicUnderSessionLockNoSplitBrain(t *testing.T) {
	t.Run("newRandomUUID and ensureAccountIdentity fail closed on RNG error", func(t *testing.T) {
		origRand := randReadFunc
		t.Cleanup(func() { randReadFunc = origRand })
		randReadFunc = func(b []byte) (int, error) {
			return 0, errors.New("entropy unavailable")
		}

		id, err := newRandomUUID()
		if err == nil || id != "" {
			t.Fatalf("newRandomUUID() = (%q, %v), want empty string and error", id, err)
		}
		acc := Account{"email": "rngfail@example.invalid"}
		gotID, gotUUID := ensureAccountIdentity(acc)
		if gotID != "" || gotUUID != "" {
			t.Fatalf("ensureAccountIdentity() = (%q, %q), want empty on RNG failure", gotID, gotUUID)
		}
		if getString(acc, "installation_id") != "" || getString(acc, "installation_uuid") != "" {
			t.Fatalf("ensureAccountIdentity must never persist zero UUID fallback: %#v", acc)
		}
	})

	t.Run("syncAccountIdentityFiles skips rewriting unchanged installation_id", func(t *testing.T) {
		home := t.TempDir()
		cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
		if err := os.MkdirAll(cliDir, 0o700); err != nil {
			t.Fatal(err)
		}
		const targetID = "11111111-2222-4333-8444-555555555555"
		idPath := filepath.Join(cliDir, "installation_id")
		if err := os.WriteFile(idPath, []byte(targetID+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		oldTime := time.Now().Add(-time.Hour).Truncate(time.Second)
		if err := os.Chtimes(idPath, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}

		syncAccountIdentityFiles(home, targetID, "")
		info, err := os.Stat(idPath)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(oldTime) {
			t.Fatalf("unchanged installation_id was rewritten: mtime %v != %v", info.ModTime(), oldTime)
		}

		const nextID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
		syncAccountIdentityFiles(home, nextID, "")
		got, err := os.ReadFile(idPath)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(got)) != nextID {
			t.Fatalf("installation_id = %q, want %q", strings.TrimSpace(string(got)), nextID)
		}
	})

	t.Run("concurrent applyAccountCore and reconcileActiveSessionLoaded never split-brain identity and token", func(t *testing.T) {
		t.Setenv("AGY_SWAP_SESSION_STORE", "file")
		t.Setenv("AGY_SWAP_SKIP_HUB_RELOAD", "1")
		a, _, _ := newPhaseTestApp(t)
		ctx := context.Background()

		for _, sub := range []string{"antigravity", "antigravity-cli"} {
			if err := os.MkdirAll(filepath.Join(a.paths.Home, ".gemini", sub), 0o700); err != nil {
				t.Fatal(err)
			}
		}

		tokA := sampleTokenWithRefresh("at-a-1", "rt-a", time.Now().Add(2*time.Hour))
		tokB := sampleTokenWithRefresh("at-b-1", "rt-b", time.Now().Add(2*time.Hour))
		const (
			emailA = "acct-a@example.invalid"
			emailB = "acct-b@example.invalid"
			idA    = "11111111-1111-4111-8111-111111111111"
			uuidA  = "22222222-2222-4222-8222-222222222222"
			idB    = "33333333-3333-4333-8333-333333333333"
			uuidB  = "44444444-4444-4444-8444-444444444444"
		)

		accs := NewAccounts()
		accs.Set(emailA, Account{"email": emailA, "token_data": tokA, "installation_id": idA, "installation_uuid": uuidA})
		accs.Set(emailB, Account{"email": emailB, "token_data": tokB, "installation_id": idB, "installation_uuid": uuidB})
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}

		if ok, _ := a.applyAccountCore(ctx, tokA, emailA, ""); !ok {
			t.Fatal("initial applyAccountCore(A) failed")
		}

		checkConsistent := func() error {
			lock, err := acquireFileLock(a.paths.SessionLock)
			if err != nil {
				return err
			}
			defer func() { _ = lock.Close() }()

			active := a.credentials.StoredActiveEmail()
			refresh := tokenRefreshToken(a.credentials.readOAuthToken())
			cliIDRaw, _ := os.ReadFile(filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "installation_id"))
			ideIDRaw, _ := os.ReadFile(filepath.Join(a.paths.Home, ".gemini", "antigravity", "installation_id"))
			jetskiPb, _ := os.ReadFile(filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "jetski_state.pbtxt"))
			idePb, _ := os.ReadFile(filepath.Join(a.paths.Home, ".gemini", "antigravity", "antigravity_state.pbtxt"))

			cliID := strings.TrimSpace(string(cliIDRaw))
			ideID := strings.TrimSpace(string(ideIDRaw))
			switch active {
			case emailA:
				if refresh != "rt-a" || cliID != idA || ideID != idA ||
					!strings.Contains(string(jetskiPb), uuidA) || !strings.Contains(string(idePb), uuidA) {
					return fmt.Errorf("split-brain for A: active=%q refresh=%q cliID=%q ideID=%q jetski=%q ide=%q",
						active, refresh, cliID, ideID, string(jetskiPb), string(idePb))
				}
			case emailB:
				if refresh != "rt-b" || cliID != idB || ideID != idB ||
					!strings.Contains(string(jetskiPb), uuidB) || !strings.Contains(string(idePb), uuidB) {
					return fmt.Errorf("split-brain for B: active=%q refresh=%q cliID=%q ideID=%q jetski=%q ide=%q",
						active, refresh, cliID, ideID, string(jetskiPb), string(idePb))
				}
			default:
				return fmt.Errorf("unexpected active email %q", active)
			}
			return nil
		}

		newPeerApp := func() *Application {
			var outBuf, errBuf bytes.Buffer
			st := NewStore(a.paths)
			httpSvc := NewHTTPService(&errBuf)
			httpSvc.cloudAPI = "http://127.0.0.1:1/v1internal:"
			v := NewAccountVault(a.paths)
			qs := NewQuotaService(httpSvc, st)
			qs.SetVault(v)
			return &Application{
				Version:     a.Version,
				In:          strings.NewReader(""),
				Out:         &outBuf,
				Err:         &errBuf,
				paths:       a.paths,
				store:       st,
				credentials: NewCredentials(a.paths),
				vault:       v,
				http:        httpSvc,
				quota:       qs,
			}
		}

		var wg sync.WaitGroup
		errCh := make(chan error, 64)
		stopCheck := make(chan struct{})

		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopCheck:
					return
				default:
					if err := checkConsistent(); err != nil {
						errCh <- err
						return
					}
					time.Sleep(time.Millisecond)
				}
			}
		}()

		var writers sync.WaitGroup
		for i := 0; i < 12; i++ {
			peerA := newPeerApp()
			peerB := newPeerApp()
			peerSync := newPeerApp()
			writers.Add(3)
			go func() {
				defer writers.Done()
				_, _ = peerA.applyAccountCore(ctx, tokA, emailA, "")
			}()
			go func() {
				defer writers.Done()
				_, _ = peerB.applyAccountCore(ctx, tokB, emailB, "")
			}()
			go func() {
				defer writers.Done()
				_ = peerSync.reconcileActiveSessionLoaded(ctx)
			}()
		}
		writers.Wait()
		close(stopCheck)
		wg.Wait()
		close(errCh)

		for err := range errCh {
			t.Fatal(err)
		}
		if err := checkConsistent(); err != nil {
			t.Fatal(err)
		}

		// Failed apply with bad token must not overwrite existing identity files.
		if ok, _ := a.applyAccountCore(ctx, tokA, emailA, ""); !ok {
			t.Fatal("applyAccountCore(A) failed")
		}
		if a.credentials.ApplyWithoutReloadWithIdentity(ctx, "not-a-valid-token", emailB, idB, uuidB) {
			t.Fatal("invalid token apply must fail")
		}
		if err := checkConsistent(); err != nil {
			t.Fatalf("failed apply corrupted identity consistency: %v", err)
		}
	})
}

func TestAppendEnduranceEventBoundedAndPreservesHistoryFormat(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	a.recordSwitch("alpha@example.invalid")

	kinds := []string{
		EnduranceEventProactiveCompact,
		EnduranceEventSwarmDrain,
		EnduranceEventWaitForReset,
		EnduranceEventHandoffChainStep,
		EnduranceEventMemPressurePace,
	}
	for _, kind := range kinds {
		err := a.AppendEnduranceEvent(kind, "alpha@example.invalid", map[string]any{
			"reason":        strings.Repeat("x", 400),
			"access_token":  "ya29.must-never-persist",
			"refresh_token": "1//must-never-persist",
			"step":          3,
		})
		if err != nil {
			t.Fatalf("AppendEnduranceEvent(%q) error = %v", kind, err)
		}
	}

	if err := a.AppendEnduranceEvent("invalid_kind", "alpha@example.invalid", nil); err == nil {
		t.Fatal("unsupported endurance event kind must return an error")
	}

	events, err := a.readHistory(20)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != len(kinds)+1 {
		t.Fatalf("got %d history events, want %d", len(events), len(kinds)+1)
	}

	seenKinds := map[string]bool{}
	for _, ev := range events {
		if ev.Schema != historySchema {
			t.Fatalf("event %q schema = %d, want %d", ev.Kind, ev.Schema, historySchema)
		}
		seenKinds[ev.Kind] = true
		if ev.Kind != "switch" {
			if _, leaked := ev.Data["access_token"]; leaked {
				t.Fatalf("event %q leaked access_token in history data", ev.Kind)
			}
			if _, leaked := ev.Data["refresh_token"]; leaked {
				t.Fatalf("event %q leaked refresh_token in history data", ev.Kind)
			}
			if reason, _ := ev.Data["reason"].(string); len(reason) > maxEnduranceDataValueLen {
				t.Fatalf("event %q reason len = %d, exceeds bound %d", ev.Kind, len(reason), maxEnduranceDataValueLen)
			}
		}
	}
	if !seenKinds["switch"] {
		t.Fatal("existing switch event must be preserved")
	}
	for _, kind := range kinds {
		if !seenKinds[kind] {
			t.Fatalf("missing endurance event kind %q", kind)
		}
	}
}

func makeRawDiskTokenWithClaims(t *testing.T, accessToken, refreshToken, email string, verified bool, expiry time.Time) ([]byte, string) {
	t.Helper()
	inner := map[string]any{
		"access_token":  accessToken,
		"refresh_token": refreshToken,
		"token_type":    "Bearer",
		"expiry":        expiry.UTC().Format(time.RFC3339),
	}
	if email != "" {
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
		claimBytes, _ := json.Marshal(map[string]any{
			"iss":            "https://accounts.google.com",
			"email":          email,
			"email_verified": verified,
		})
		claim := base64.RawURLEncoding.EncodeToString(claimBytes)
		inner["id_token"] = header + "." + claim + ".sig"
	}
	raw, _ := json.Marshal(map[string]any{"token": inner})
	return raw, "go-keyring-base64:" + base64.StdEncoding.EncodeToString(raw)
}

func TestPoisonedTokenHarvestGuardAndReauthRequired(t *testing.T) {
	t.Run("canSafelyHarvestToken and reconcileActiveSessionLoaded reject poisoned blobs", func(t *testing.T) {
		t.Setenv("AGY_SWAP_SESSION_STORE", "file")
		t.Setenv("AGY_SWAP_SKIP_HUB_RELOAD", "1")
		a, _, _ := newSessionGuardTestApp(t)
		ctx := context.Background()

		alphaOld := sampleTokenWithRefresh("at-alpha-old", "rt-alpha", time.Now().Add(time.Hour))
		betaActive := sampleTokenWithRefresh("at-beta-active", "rt-beta", time.Now().Add(2*time.Hour))

		accounts := NewAccounts()
		alphaAcc := Account{"email": "alpha@example.com", "name": "Alpha"}
		a.saveAccountSecret(ctx, alphaAcc, alphaOld)
		accounts.Set("alpha@example.com", alphaAcc)

		betaAcc := Account{"email": "beta@example.com", "name": "Beta"}
		a.saveAccountSecret(ctx, betaAcc, betaActive)
		accounts.Set("beta@example.com", betaAcc)
		if err := a.store.Save(accounts); err != nil {
			t.Fatal(err)
		}
		if !a.credentials.ApplyWithoutReload(ctx, betaActive, "beta@example.com") {
			t.Fatal("failed to activate beta")
		}

		// 1. Mismatched verified email claim (beta's id_token + alpha's refresh_token) must NOT overwrite alpha's vault entry.
		poisonedEmailRaw, poisonedEmailTok := makeRawDiskTokenWithClaims(t, "at-poison", "rt-alpha", "beta@example.com", true, time.Now().Add(4*time.Hour))
		if canSafelyHarvestToken("alpha@example.com", alphaOld, poisonedEmailTok) {
			t.Fatal("mismatched email claim must be rejected")
		}
		if err := os.WriteFile(a.paths.OAuthToken, poisonedEmailRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = a.reconcileActiveSessionLoaded(ctx)
		if got, ok := a.vault.Get(ctx, accountSecretRef("alpha@example.com")); !ok || got != alphaOld {
			t.Fatalf("poisoned mismatched-email token overwrote alpha vault! got=%q want=%q", got, alphaOld)
		}
		if got, ok := a.vault.Get(ctx, accountSecretRef("beta@example.com")); !ok || got != betaActive {
			t.Fatalf("poisoned mismatched-email token overwrote beta vault! got=%q want=%q", got, betaActive)
		}

		// 2. Empty access_token with matching refresh_token must NOT overwrite alpha's vault entry.
		emptyAccessRaw, emptyAccessTok := makeRawDiskTokenWithClaims(t, "   ", "rt-alpha", "", false, time.Now().Add(5*time.Hour))
		if canSafelyHarvestToken("alpha@example.com", alphaOld, emptyAccessTok) {
			t.Fatal("empty access_token must be rejected")
		}
		if err := os.WriteFile(a.paths.OAuthToken, emptyAccessRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = a.reconcileActiveSessionLoaded(ctx)
		if got, ok := a.vault.Get(ctx, accountSecretRef("alpha@example.com")); !ok || got != alphaOld {
			t.Fatalf("empty access_token overwrote alpha vault! got=%q want=%q", got, alphaOld)
		}

		// 3. Different refresh_token without a verified email claim must be rejected.
		_, unverifiedDiffRefresh := makeRawDiskTokenWithClaims(t, "at-other", "rt-different", "alpha@example.com", false, time.Now().Add(5*time.Hour))
		if canSafelyHarvestToken("alpha@example.com", alphaOld, unverifiedDiffRefresh) {
			t.Fatal("different refresh_token without verified email claim must be rejected")
		}

		// 4. Verified email claim matching ownerEmail allows rotated refresh_token harvest.
		_, verifiedRotated := makeRawDiskTokenWithClaims(t, "at-rotated", "rt-alpha-new", "alpha@example.com", true, time.Now().Add(6*time.Hour))
		if !canSafelyHarvestToken("alpha@example.com", alphaOld, verifiedRotated) {
			t.Fatal("verified email claim with non-empty access_token must be allowed to harvest")
		}
	})

	t.Run("markAccountReauthRequired persists quarantines proactive pool and clears cleanly", func(t *testing.T) {
		now := time.Now().UTC()
		a, _, _ := newPhaseTestApp(t)
		accs := NewAccounts()
		accs.Set("active@example.invalid", seedQuotaAccount("active@example.invalid", "g1-pro-tier", "Google AI Pro", 3, now))
		accs.Set("backup@example.invalid", seedQuotaAccount("backup@example.invalid", "g1-pro-tier", "Google AI Pro", 85, now))
		if err := a.store.Save(accs); err != nil {
			t.Fatal(err)
		}

		if !a.proactiveSwapPossible("active@example.invalid", "", autoSwapNeed{}, now) {
			t.Fatal("expected healthy backup to allow proactive swap before quarantine")
		}
		if !a.markAccountReauthRequired("backup@example.invalid") {
			t.Fatal("markAccountReauthRequired returned false")
		}
		reloaded, err := a.store.Load(false)
		if err != nil {
			t.Fatal(err)
		}
		if !isAccountReauthRequired(reloaded.ByEmail["backup@example.invalid"]) {
			t.Fatalf("expected persisted token_status=reauth_required, got %#v", reloaded.ByEmail["backup@example.invalid"]["token_status"])
		}
		if a.proactiveSwapPossible("active@example.invalid", "", autoSwapNeed{}, now) {
			t.Fatal("reauth_required backup must be excluded from proactive swap pool")
		}

		if !a.clearAccountReauthRequired("backup@example.invalid") {
			t.Fatal("clearAccountReauthRequired returned false")
		}
		reloaded, err = a.store.Load(false)
		if err != nil {
			t.Fatal(err)
		}
		if isAccountReauthRequired(reloaded.ByEmail["backup@example.invalid"]) {
			t.Fatal("expected token_status to be cleared")
		}
		if !a.proactiveSwapPossible("active@example.invalid", "", autoSwapNeed{}, now) {
			t.Fatal("expected proactive swap to resume once reauth_required is cleared")
		}
	})
}
