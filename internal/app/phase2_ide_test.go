package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPhase2DiscoverHubAndLocalQuotaFastPathAndRPCFast(t *testing.T) {
	var authCalls, quotaCalls atomic.Int32
	var gotCSRF string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCSRF = r.Header.Get("x-codeium-csrf-token")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/exa.language_server_pb.LanguageServerService/GetAuthStatus":
			authCalls.Add(1)
			fmt.Fprint(w, `{"email":"active@example.invalid","tier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`)
		case "/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary":
			quotaCalls.Add(1)
			fmt.Fprint(w, `{"groups":[{"buckets":[{"bucketId":"gemini-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.64,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())

	home := t.TempDir()
	daemonDir := filepath.Join(home, ".gemini", "antigravity", "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Write a live hub discovery file using current test PID so liveness check passes,
	// plus a dead PID entry that must be skipped.
	stubSelfIDEHubProcess(t)
	liveDesc := map[string]any{
		"pid":       os.Getpid(),
		"httpPort":  port,
		"csrfToken": "csrf-secret-123",
	}
	liveRaw, _ := json.Marshal(liveDesc)
	if err := os.WriteFile(filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", os.Getpid())), liveRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	deadRaw, _ := json.Marshal(map[string]any{"pid": 999999, "httpPort": 1, "csrfToken": "dead"})
	if err := os.WriteFile(filepath.Join(daemonDir, "hub_999999.json"), deadRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	hubs := discoverRunningIDEHubs(home)
	if len(hubs) != 1 || hubs[0].PID != os.Getpid() || hubs[0].Port != port {
		t.Fatalf("expected 1 live hub on port %d, got %+v", port, hubs)
	}

	// 1. Local hub quota fast path returns normalized snapshot with zero Google calls.
	snap, ok := fetchLocalHubQuota(context.Background(), home, "active@example.invalid")
	if !ok || snap == nil {
		t.Fatal("expected local hub quota fast path to succeed")
	}
	if gotCSRF != "csrf-secret-123" {
		t.Fatalf("expected x-codeium-csrf-token header, got %q", gotCSRF)
	}
	if quotaCalls.Load() != 1 {
		t.Fatalf("expected 1 local RetrieveUserQuotaSummary call, got %d", quotaCalls.Load())
	}

	// Mismatched email must NOT reuse the active hub's quota!
	if snapOther, okOther := fetchLocalHubQuota(context.Background(), home, "other@example.invalid"); okOther || snapOther != nil {
		t.Fatalf("expected mismatched email to skip local hub quota fast path, got %v", snapOther)
	}

	// 2. rpc-fast calls GetAuthStatus on discovered hub.
	before := authCalls.Load()
	if n := triggerHubAuthStatusRPC(context.Background(), home); n != 1 || authCalls.Load() != before+1 {
		t.Fatalf("expected rpc-fast to trigger 1 hub, got n=%d calls=%d", n, authCalls.Load()-before)
	}
}

func TestPhase2InFlightTurnGateDetectsActiveStreamAndWaits(t *testing.T) {
	home := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ts := now.Format("0102 15:04:05.000000")
	logFile := filepath.Join(logDir, "cli-test.log")

	// Unpaired Sending user message -> in-flight!
	inFlight := fmt.Sprintf("I%s 1 conv.go:1] Sending user message to conversation conv-abc-123\n", ts)
	if err := os.WriteFile(logFile, []byte(inFlight), 0o600); err != nil {
		t.Fatal(err)
	}
	if !hasInFlightIDETurn(home, now) {
		t.Fatal("expected unpaired Sending user message to be detected as in-flight")
	}

	// Completing the stream clears the in-flight gate.
	done := inFlight + fmt.Sprintf("I%s 1 conv.go:2] Stream completed for conv-abc-123\n", ts)
	if err := os.WriteFile(logFile, []byte(done), 0o600); err != nil {
		t.Fatal(err)
	}
	if hasInFlightIDETurn(home, now) {
		t.Fatal("expected completed stream not to block in-flight turn gate")
	}
}

func TestPhase2StateVSCDBNeverMutatedWhileIDERunningAndSyncsBothFieldsOffline(t *testing.T) {
	sqliteBin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("sqlite3 not installed")
	}
	home := t.TempDir()
	dbDir := filepath.Join(home, "Library", "Application Support", "Antigravity IDE", "User", "globalStorage")
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Also create Linux path so test passes on both darwin and linux.
	linuxDir := filepath.Join(home, ".config", "Antigravity IDE", "User", "globalStorage")
	if err := os.MkdirAll(linuxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	initDB := func(dir string) string {
		db := filepath.Join(dir, "state.vscdb")
		sql := `CREATE TABLE ItemTable (key TEXT PRIMARY KEY, value TEXT); INSERT INTO ItemTable VALUES ('google.google-antigravity', '{"antigravity-storage":{"agy.onboarding.lastLoginUsername":"old@example.invalid","agy.onboarding.lastLoginIsGcpTos":false}}');`
		if out, runErr := exec.Command(sqliteBin, db, sql).CombinedOutput(); runErr != nil {
			t.Fatalf("sqlite3 init failed: %v %s", runErr, out)
		}
		return db
	}
	darwinDB := initDB(dbDir)
	linuxDB := initDB(linuxDir)

	origCheck := ideRunningCheck
	defer func() { ideRunningCheck = origCheck }()

	// 1. When IDE is running, syncIDEOnboardingStateOffline MUST NOT touch state.vscdb!
	ideRunningCheck = func() bool { return true }
	syncIDEOnboardingStateOffline(home, "new@example.invalid", true)
	for _, db := range []string{darwinDB, linuxDB} {
		out, _ := exec.Command(sqliteBin, db, "SELECT value FROM ItemTable WHERE key='google.google-antigravity';").Output()
		if !strings.Contains(string(out), `"old@example.invalid"`) {
			t.Fatalf("state.vscdb was mutated while IDE was running: %s", out)
		}
	}

	// 2. When IDE is closed, syncIDEOnboardingStateOffline updates BOTH lastLoginUsername AND lastLoginIsGcpTos!
	ideRunningCheck = func() bool { return false }
	syncIDEOnboardingStateOffline(home, "gcp-user@example.invalid", true)
	activeDB := darwinDB
	if _, statErr := os.Stat(ideStateDBPaths(home)[0]); statErr == nil {
		activeDB = ideStateDBPaths(home)[0]
	}
	out, _ := exec.Command(sqliteBin, activeDB, "SELECT value FROM ItemTable WHERE key='google.google-antigravity';").Output()
	if !strings.Contains(string(out), `"gcp-user@example.invalid"`) || !strings.Contains(string(out), `"agy.onboarding.lastLoginIsGcpTos":true`) {
		t.Fatalf("expected offline sync to update both username and isGcpTos, got: %s", out)
	}
}

func TestPhase2AppRestartGracefulSequenceAbortsIfIDEDoesNotExit(t *testing.T) {
	home := t.TempDir()
	var quitCalled, launchCalled, syncedOffline bool

	// Case 1: IDE refuses to exit (e.g., dirty Save dialog) -> must NOT relaunch or write state.vscdb!
	err := runGracefulIDERestart(context.Background(), ideRestartHooks{
		isRunning:    func() bool { return true },
		gracefulQuit: func(context.Context) error { quitCalled = true; return nil },
		syncOffline:  func() { syncedOffline = true },
		relaunch:     func(context.Context) error { launchCalled = true; return nil },
		waitTimeout:  60 * time.Millisecond,
		pollEvery:    10 * time.Millisecond,
	})
	if err == nil {
		t.Fatal("expected error when IDE does not exit cleanly")
	}
	if !quitCalled || syncedOffline || launchCalled {
		t.Fatalf("expected abort without sync/relaunch when IDE stays open: quit=%v sync=%v launch=%v", quitCalled, syncedOffline, launchCalled)
	}

	// Case 2: IDE exits cleanly after quit -> writes offline state.vscdb -> relaunches!
	_ = home
	var steps []string
	var running atomic.Bool
	running.Store(true)
	err = runGracefulIDERestart(context.Background(), ideRestartHooks{
		isRunning: running.Load,
		gracefulQuit: func(context.Context) error {
			steps = append(steps, "quit")
			running.Store(false)
			return nil
		},
		syncOffline: func() { steps = append(steps, "sync") },
		relaunch:    func(context.Context) error { steps = append(steps, "relaunch"); return nil },
		waitTimeout: time.Second,
		pollEvery:   10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("expected graceful restart success, got %v", err)
	}
	if strings.Join(steps, "->") != "quit->sync->relaunch" {
		t.Fatalf("unexpected restart sequence: %v", steps)
	}

	// Case 3: IDE is NOT running -> never cold-launches IDE, only syncs offline state!
	steps = nil
	err = runGracefulIDERestart(context.Background(), ideRestartHooks{
		isRunning:    func() bool { return false },
		gracefulQuit: func(context.Context) error { steps = append(steps, "quit"); return nil },
		syncOffline:  func() { steps = append(steps, "sync") },
		relaunch:     func(context.Context) error { steps = append(steps, "relaunch"); return nil },
		waitTimeout:  time.Second,
		pollEvery:    10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("unexpected error when IDE closed: %v", err)
	}
	if strings.Join(steps, "->") != "sync" {
		t.Fatalf("closed IDE must never cold-launch, got steps: %v", steps)
	}
	_ = io.Discard
}

func TestPhase2QuotaServiceUsesLocalHubFastPathWithZeroGoogleCalls(t *testing.T) {
	var remoteHits atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remoteHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer remote.Close()

	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/exa.language_server_pb.LanguageServerService/GetAuthStatus":
			fmt.Fprint(w, `{"email":"active@example.invalid","tier":{"id":"g1-ultra-tier","name":"Google AI Ultra"}}`)
		case "/exa.language_server_pb.LanguageServerService/RetrieveUserQuotaSummary":
			fmt.Fprint(w, `{"groups":[{"buckets":[{"bucketId":"claude-weekly","displayName":"Weekly","window":"weekly","remainingFraction":0.82,"resetTime":"2030-01-01T00:00:00Z"}]}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hub.Close()

	u, _ := url.Parse(hub.URL)
	port, _ := strconv.Atoi(u.Port())
	home := t.TempDir()
	daemonDir := filepath.Join(home, ".gemini", "antigravity", "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stubSelfIDEHubProcess(t)
	raw, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "httpPort": port, "csrfToken": "tok"})
	if err := os.WriteFile(filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", os.Getpid())), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	httpSvc := NewHTTPService(io.Discard)
	httpSvc.cloudAPI = remote.URL + "/"
	q := NewQuotaService(httpSvc, nil)
	q.localHubHome = home
	q.activeHint = func() string { return "active@example.invalid" }

	acc := Account{"email": "active@example.invalid", "token_data": sampleTokenWithRefresh("acc-tok", "ref-tok", time.Now().Add(time.Hour))}
	snap, err := q.Fetch(context.Background(), acc)
	if err != nil || snap == nil {
		t.Fatalf("expected QuotaService.Fetch to use local hub fast path, err=%v", err)
	}
	if remoteHits.Load() != 0 {
		t.Fatalf("expected 0 remote Google HTTP calls when local hub matches active email, got %d", remoteHits.Load())
	}

	// Non-active email and empty activeHint must skip the local hub fast path and hit remote.
	other := Account{"email": "other@example.invalid", "token_data": sampleTokenWithRefresh("acc-tok", "ref-tok", time.Now().Add(time.Hour))}
	if _, otherErr := q.Fetch(context.Background(), other); otherErr == nil {
		t.Fatal("expected non-active email to bypass local hub and hit stubbed remote 500")
	}
	if remoteHits.Load() == 0 {
		t.Fatal("expected non-active email to bypass local hub")
	}
	q.activeHint = nil
	beforeEmpty := remoteHits.Load()
	if _, emptyErr := q.Fetch(context.Background(), acc); emptyErr == nil {
		t.Fatal("expected empty activeHint to bypass local hub and hit stubbed remote 500")
	}
	if remoteHits.Load() <= beforeEmpty {
		t.Fatal("expected empty activeHint to bypass local hub")
	}

	// Verify CLI flags --restart-ide and --no-restart-ide parse cleanly.
	parsedRestart, err := parseCLI([]string{"switch", "active@example.invalid", "--restart-ide"})
	if err != nil || !parsedRestart.restartIDE || reloadOverrideFromArgs(parsedRestart) != "app-restart" {
		t.Fatalf("expected --restart-ide override, got %+v err=%v", parsedRestart, err)
	}
	parsedManual, err := parseCLI([]string{"next", "--no-restart-ide"})
	if err != nil || !parsedManual.noRestartIDE || reloadOverrideFromArgs(parsedManual) != "manual" {
		t.Fatalf("expected --no-restart-ide override, got %+v err=%v", parsedManual, err)
	}
}

func TestPhase2InFlightTurnGateExcludesCLISwapLogs(t *testing.T) {
	home := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ts := now.Format("0102 15:04:05.000000")
	inFlight := fmt.Sprintf("I%s 1 conv.go:1] Sending user message to conversation conv-cli-1\n", ts)

	// 1. Multiple active CLI per-process swap logs (cli-swap-*.log) MUST NEVER
	// trigger hasInFlightIDETurn or stall waitForIDEIdle.
	for i := range 6 {
		p := filepath.Join(logDir, fmt.Sprintf("cli-swap-1234-%d-%d.log", i, now.UnixNano()+int64(i)))
		if err := os.WriteFile(p, []byte(inFlight), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if hasInFlightIDETurn(home, now) {
		t.Fatal("cli-swap-*.log files must be excluded from hasInFlightIDETurn")
	}

	// 2. Even when >5 cli-swap-*.log files are newer, a real IDE log with an
	// unpaired turn must still be discovered and detected (filter before cap).
	ideLog := filepath.Join(logDir, "ide-session.log")
	ideInFlight := fmt.Sprintf("I%s 1 conv.go:1] Sending user message to conversation conv-ide-9\n", ts)
	if err := os.WriteFile(ideLog, []byte(ideInFlight), 0o600); err != nil {
		t.Fatal(err)
	}
	older := now.Add(-2 * time.Second)
	if err := os.Chtimes(ideLog, older, older); err != nil {
		t.Fatal(err)
	}
	if !hasInFlightIDETurn(home, now) {
		t.Fatal("real IDE log behind >5 newer cli-swap-*.log files must still be detected as in-flight")
	}
}

func TestPhase2ApplyAccountWithAsyncIDEDoesNotBlockOnIdleWaitAndCompletesDetached(t *testing.T) {
	var rpcHits atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/exa.language_server_pb.LanguageServerService/GetAuthStatus" {
			rpcHits.Add(1)
			fmt.Fprint(w, `{"email":"b@example.invalid"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer hub.Close()

	u, parseErr := url.Parse(hub.URL)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	port, _ := strconv.Atoi(u.Port())

	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()
	accA := Account{"email": "a@example.invalid", "token_data": sampleTokenWithRefresh("at-a", "rt-a", now.Add(time.Hour))}
	accB := Account{"email": "b@example.invalid", "token_data": sampleTokenWithRefresh("at-b", "rt-b", now.Add(time.Hour))}
	accs.Set("a@example.invalid", accA)
	accs.Set("b@example.invalid", accB)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if !a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "a@example.invalid") {
		t.Fatal("failed to seed initial active account")
	}

	// Register a live local hub for our temp home.
	stubSelfIDEHubProcess(t)
	daemonDir := filepath.Join(a.paths.Home, ".gemini", "antigravity", "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hubRaw, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "httpPort": port, "csrfToken": "tok"})
	if err := os.WriteFile(filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", os.Getpid())), hubRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	// Seed an active non-CLI IDE turn so hub-restart waitForIDEIdle would block for 30s if synchronous.
	logDir := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().Format("0102 15:04:05.000000")
	ideLog := filepath.Join(logDir, "ide-active.log")
	if err := os.WriteFile(ideLog, []byte(fmt.Sprintf("I%s 1 conv.go:1] Sending user message to conversation ide-turn-1\n", ts)), 0o600); err != nil {
		t.Fatal(err)
	}

	settings, _ := a.loadSettings()
	settings.IDE.ReloadMode = "hub-restart"
	settings.IDE.WaitForIdleTimeoutMs = 30000
	if err := a.store.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}

	origCheck := ideRunningCheck
	ideRunningCheck = func() bool { return true }
	defer func() { ideRunningCheck = origCheck }()

	origAllow := allowIDEHubReloadInTests
	allowIDEHubReloadInTests = true
	defer func() { allowIDEHubReloadInTests = origAllow }()

	doneCh := make(chan struct{}, 2)
	origDone := asyncIDEReloadDoneHook
	asyncIDEReloadDoneHook = func() { doneCh <- struct{}{} }
	defer func() { asyncIDEReloadDoneHook = origDone }()

	completed := fmt.Sprintf("I%s 1 conv.go:1] Sending user message to conversation ide-turn-1\nI%s 1 conv.go:2] Stream completed for ide-turn-1\n", ts, ts)
	pendingAsync := 0
	// Registered AFTER global-hook restores so LIFO teardown unblocks ideLog and
	// drains every detached reload goroutine BEFORE restoring package globals.
	defer func() {
		if pendingAsync <= 0 {
			return
		}
		if cleanupErr := os.WriteFile(ideLog, []byte(completed), 0o600); cleanupErr != nil {
			_ = os.Remove(ideLog)
		}
		timer := time.NewTimer(6 * time.Second)
		defer timer.Stop()
		for pendingAsync > 0 {
			select {
			case <-doneCh:
				pendingAsync--
			case <-timer.C:
				return
			}
		}
	}()

	// 1. hub-restart with an active IDE turn must apply credentials + history
	// synchronously and return before the detached waitForIDEIdle finishes.
	reqCtx, cancelReq := context.WithCancel(context.Background())
	start := time.Now()
	ok := a.applyAccountWithAsyncIDE(reqCtx, getString(accB, "token_data"), "b@example.invalid", "hub-restart")
	elapsed := time.Since(start)
	cancelReq() // Caller cancels immediately; detached background reload must still finish cleanly.
	if !ok {
		t.Fatal("applyAccountWithAsyncIDE returned false")
	}
	pendingAsync++
	select {
	case <-doneCh:
		pendingAsync--
		t.Fatal("detached IDE reload already finished before applyAccountWithAsyncIDE returned while ideLog was still active")
	default:
	}
	if elapsed >= 25*time.Second {
		t.Fatalf("applyAccountWithAsyncIDE blocked for %v on 30s IDE idle wait; want < 25s", elapsed)
	}
	if got := a.credentials.StoredActiveEmail(); !strings.EqualFold(got, "b@example.invalid") {
		t.Fatalf("StoredActiveEmail after sync apply = %q, want b@example.invalid", got)
	}
	events, err := a.readHistory(5)
	if err != nil || len(events) == 0 || events[0].Kind != "switch" || !strings.EqualFold(events[0].Email, "b@example.invalid") {
		t.Fatalf("expected switch history recorded synchronously, got events=%+v err=%v", events, err)
	}

	// Unblock IDE log so background goroutine exits cleanly before test ends.
	if writeErr := os.WriteFile(ideLog, []byte(completed), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	select {
	case <-doneCh:
		pendingAsync--
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for async hub-restart reload goroutine to finish")
	}

	// 2. rpc-fast runs asynchronously on a detached context and reaches the hub even after caller ctx cancels.
	rpcCtx, cancelRPC := context.WithCancel(context.Background())
	if !a.applyAccountWithAsyncIDE(rpcCtx, getString(accA, "token_data"), "a@example.invalid", "rpc-fast") {
		t.Fatal("applyAccountWithAsyncIDE rpc-fast returned false")
	}
	pendingAsync++
	cancelRPC()
	select {
	case <-doneCh:
		pendingAsync--
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for async rpc-fast reload goroutine to finish")
	}
	if rpcHits.Load() < 1 {
		t.Fatalf("expected async rpc-fast to invoke hub GetAuthStatus on detached context, got %d hits", rpcHits.Load())
	}

	// 3. When allowIDEHubReloadInTests is false (normal unit test on temp home),
	// applyAccountWithAsyncIDE must apply credentials synchronously without spawning an IDE reload goroutine.
	allowIDEHubReloadInTests = false
	if !a.applyAccountWithAsyncIDE(context.Background(), getString(accB, "token_data"), "b@example.invalid", "rpc-fast") {
		t.Fatal("applyAccountWithAsyncIDE with reloads disabled returned false")
	}
	select {
	case <-doneCh:
		t.Fatal("async IDE reload goroutine should not spawn when reloads are disabled for temp home")
	case <-time.After(100 * time.Millisecond):
	}
}
