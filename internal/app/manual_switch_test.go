package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

func buildMockManualAgyBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	code := `package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	dir := os.Getenv("MOCK_AGY_DIR")
	supPID := os.Getenv("AGY_SWAP_SUPERVISOR_PID")
	accRaw, _ := os.ReadFile(os.Getenv("MOCK_AGY_GOOGLE_ACCTS"))
	var n int
	for i := 0; ; i++ {
		p := filepath.Join(dir, fmt.Sprintf("launch-%d.txt", i))
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "pid=%s\nargs=%s\nacct=%s\n", supPID, strings.Join(os.Args[1:], " "), strings.TrimSpace(string(accRaw)))
			_ = f.Close()
			n = i
			break
		}
	}
	stopEmails := strings.TrimSpace(os.Getenv("MOCK_AGY_EXIT_ON_EMAIL"))
	if stopEmails != "" && strings.Contains(string(accRaw), stopEmails) {
		fmt.Println("RESUMED_ON_TARGET")
		return
	}
	waitCountStr := strings.TrimSpace(os.Getenv("MOCK_AGY_WAIT_BEFORE_EXIT_ATTEMPTS"))
	if waitCountStr != "" {
		if targetN, err := strconv.Atoi(waitCountStr); err == nil && n >= targetN {
			fmt.Println("COMPLETED_AFTER_SWITCHES")
			return
		}
	}
	select {
	case <-sigCh:
		fmt.Println("DRAINED_GRACEFULLY")
		return
	case <-time.After(20 * time.Second):
		return
	}
}
`
	if err := os.WriteFile(src, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	binName := "agy"
	if runtime.GOOS == "windows" {
		binName = "agy.exe"
	}
	binPath := filepath.Join(dir, binName)
	goBin, lookErr := exec.LookPath("go")
	if lookErr != nil {
		t.Fatalf("locate go toolchain: %v", lookErr)
	}
	cmd := exec.Command(goBin, "build", "-o", binPath, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build mock agy binary failed: %v\n%s", err, out)
	}
	return binPath
}

func waitUntilCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if cond() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out after %s waiting for %s", timeout, desc)
		case <-tick.C:
		}
	}
}

func setupManualSwitchTestApp(t *testing.T) (*Application, time.Time) {
	t.Helper()
	baseNow := time.Now().UTC().Truncate(time.Second)
	a, _, _ := newPhaseTestApp(t)
	a.quota = nil

	accs := NewAccounts()
	accA := seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, 90, baseNow)
	accA["name"] = "Alpha"
	accB := seedFamilyQuotaAccount("b@example.invalid", "g1-ultra-tier", "Google AI Ultra", 95, 95, baseNow)
	accB["name"] = "Beta"
	accC := seedFamilyQuotaAccount("c@example.invalid", "g1-pro-tier", "Google AI Pro", 90, 90, baseNow)
	accC["name"] = "Gamma"
	accs.Set("a@example.invalid", accA)
	accs.Set("b@example.invalid", accB)
	accs.Set("c@example.invalid", accC)
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}
	if !a.credentials.ApplyWithoutReload(context.Background(), getString(accA, "token_data"), "a@example.invalid") {
		t.Fatal("failed to apply initial account")
	}
	settings, err := a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.Aliases = map[string]string{
		"Alpha": "a@example.invalid",
		"Beta":  "b@example.invalid",
		"Gamma": "c@example.invalid",
	}
	if saveErr := a.store.SaveSettings(settings); saveErr != nil {
		t.Fatal(saveErr)
	}
	return a, baseNow
}

func TestManualSwitchWatcherIdleActiveTurnCancelAndForce(t *testing.T) {
	binPath := buildMockManualAgyBinary(t)
	a, _ := setupManualSwitchTestApp(t)
	pid := os.Getpid()

	t.Run("idle SIGUSR1 + SwitchRequest drains immediately", func(t *testing.T) {
		mockDir := t.TempDir()
		t.Setenv("MOCK_AGY_DIR", mockDir)
		t.Setenv("MOCK_AGY_GOOGLE_ACCTS", a.paths.GoogleAccounts)
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()

		doneCh := make(chan runChildOutcome, 1)
		go func() {
			doneCh <- a.runManagedChildSession(ctx, managedLaunch{
				ExecPath:     binPath,
				Args:         []string{"--interactive"},
				LaunchTime:   time.Now().UTC(),
				SessionEmail: "a@example.invalid",
			}, managedRunOpts{
				WatchManualSwitch:        true,
				ManualSwitchPollInterval: 20 * time.Millisecond,
				IsBusyForManualSwitch:    func() bool { return false },
			})
		}()

		launchFile := filepath.Join(mockDir, "launch-0.txt")
		waitUntilCondition(t, 4*time.Second, "launch-0 marker", func() bool {
			_, err := os.Stat(launchFile)
			return err == nil
		})
		launchBody, _ := os.ReadFile(launchFile)
		if !strings.Contains(string(launchBody), "pid="+strconv.Itoa(pid)) {
			t.Fatalf("expected %s in child env, got %q", supervisorPIDEnv, string(launchBody))
		}

		req := hudipc.SwitchRequest{
			RequestID:   "req-idle-1",
			Action:      "switch",
			AccountKey:  hudipc.AccountKey("b@example.invalid"),
			Source:      "osc8",
			RequestedAt: isoTime(time.Now().UTC()),
		}
		if err := hudipc.WriteSwitchRequest(a.paths.ConfigDir, pid, req); err != nil {
			t.Fatal(err)
		}
		_ = signalSupervisorManualSwitch(pid)

		outcome := <-doneCh
		if outcome.Class != agyErrClassManualSwitch || outcome.ManualTargetEmail != "b@example.invalid" {
			t.Fatalf("unexpected outcome: %+v", outcome)
		}
		if _, exists := hudipc.ReadSwitchRequest(a.paths.ConfigDir, pid); exists {
			t.Fatalf("expected SwitchRequest to be consumed after switch")
		}
	})

	t.Run("active turn queues PendingSwitch and flushes on turn completion", func(t *testing.T) {
		mockDir := t.TempDir()
		t.Setenv("MOCK_AGY_DIR", mockDir)
		t.Setenv("MOCK_AGY_GOOGLE_ACCTS", a.paths.GoogleAccounts)
		if err := WriteSessionStateFile(a.paths, SessionStateRecord{
			PID:     pid,
			Account: "a@example.invalid",
			State:   "active",
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = RemoveSessionStateFile(a.paths, pid) })

		var busy atomic.Bool
		busy.Store(true)
		clickCh := make(chan hudipc.SwitchRequest, 4)

		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		doneCh := make(chan runChildOutcome, 1)
		go func() {
			doneCh <- a.runManagedChildSession(ctx, managedLaunch{
				ExecPath:     binPath,
				Args:         []string{"--interactive"},
				LaunchTime:   time.Now().UTC(),
				SessionEmail: "a@example.invalid",
			}, managedRunOpts{
				WatchManualSwitch:        true,
				ManualClickCh:            clickCh,
				ManualSwitchPollInterval: 15 * time.Millisecond,
				IsBusyForManualSwitch:    busy.Load,
			})
		}()

		waitUntilCondition(t, 4*time.Second, "launch-0 marker", func() bool {
			_, err := os.Stat(filepath.Join(mockDir, "launch-0.txt"))
			return err == nil
		})

		clickCh <- hudipc.SwitchRequest{
			RequestID:  "req-busy-1",
			Action:     "switch",
			AccountKey: hudipc.AccountKey("b@example.invalid"),
			Source:     "pty",
		}

		waitUntilCondition(t, 3*time.Second, "PendingSwitchEmail persisted", func() bool {
			st, ok := hudipc.ReadSessionHUDState(a.paths.ConfigDir, pid)
			return hudipc.ReadSwitchAck(a.paths.ConfigDir, pid, "req-busy-1") == "queued" && ok && st.PendingSwitchEmail == "b@example.invalid" && st.PendingSwitchAlias == "Beta"
		})

		select {
		case early := <-doneCh:
			t.Fatalf("child exited prematurely while turn was active: %+v", early)
		default:
		}

		// Finish turn: watcher flushes queued switch immediately.
		busy.Store(false)
		outcome := <-doneCh
		if outcome.Class != agyErrClassManualSwitch || outcome.ManualTargetEmail != "b@example.invalid" {
			t.Fatalf("expected queued manual switch outcome, got %+v", outcome)
		}
		if st, ok := hudipc.ReadSessionHUDState(a.paths.ConfigDir, pid); ok && st.PendingSwitchEmail != "" {
			t.Fatalf("expected PendingSwitchEmail cleared after flush, got %+v", st)
		}
	})

	t.Run("repeat click keeps pending queued and Force bypasses busy guard", func(t *testing.T) {
		mockDir := t.TempDir()
		t.Setenv("MOCK_AGY_DIR", mockDir)
		t.Setenv("MOCK_AGY_GOOGLE_ACCTS", a.paths.GoogleAccounts)
		if err := WriteSessionStateFile(a.paths, SessionStateRecord{
			PID:     pid,
			Account: "a@example.invalid",
			State:   "active",
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = RemoveSessionStateFile(a.paths, pid) })

		var busy atomic.Bool
		busy.Store(true)
		clickCh := make(chan hudipc.SwitchRequest, 8)
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		doneCh := make(chan runChildOutcome, 1)
		go func() {
			doneCh <- a.runManagedChildSession(ctx, managedLaunch{
				ExecPath:     binPath,
				Args:         []string{"--interactive"},
				LaunchTime:   time.Now().UTC(),
				SessionEmail: "a@example.invalid",
			}, managedRunOpts{
				WatchManualSwitch:        true,
				ManualClickCh:            clickCh,
				ManualSwitchPollInterval: 15 * time.Millisecond,
				IsBusyForManualSwitch:    busy.Load,
			})
		}()

		waitUntilCondition(t, 4*time.Second, "launch-0 marker", func() bool {
			_, err := os.Stat(filepath.Join(mockDir, "launch-0.txt"))
			return err == nil
		})

		// Queue -> re-click same target must keep pending queued (explicit cancel action removes it).
		keyB := hudipc.AccountKey("b@example.invalid")
		clickCh <- hudipc.SwitchRequest{RequestID: "r1", Action: "switch", AccountKey: keyB}
		waitUntilCondition(t, 2*time.Second, "pending B set", func() bool {
			st, ok := hudipc.ReadSessionHUDState(a.paths.ConfigDir, pid)
			return ok && st.PendingSwitchEmail == "b@example.invalid"
		})
		clickCh <- hudipc.SwitchRequest{RequestID: "r2", Action: "switch", AccountKey: keyB}
		waitUntilCondition(t, 2*time.Second, "pending remains queued after repeat switch click", func() bool {
			st, ok := hudipc.ReadSessionHUDState(a.paths.ConfigDir, pid)
			return ok && st.PendingSwitchEmail == "b@example.invalid"
		})
		clickCh <- hudipc.SwitchRequest{RequestID: "r4", Action: "cancel", AccountKey: keyB}
		waitUntilCondition(t, 2*time.Second, "pending cleared by explicit cancel", func() bool {
			st, ok := hudipc.ReadSessionHUDState(a.paths.ConfigDir, pid)
			return ok && st.PendingSwitchEmail == ""
		})

		// Force switches immediately even while busy == true.
		clickCh <- hudipc.SwitchRequest{
			RequestID:  "r5",
			Action:     "switch",
			AccountKey: hudipc.AccountKey("c@example.invalid"),
			Force:      true,
		}
		outcome := <-doneCh
		if outcome.Class != agyErrClassManualSwitch || outcome.ManualTargetEmail != "c@example.invalid" {
			t.Fatalf("Force switch should immediately target c@example.invalid, got %+v", outcome)
		}
	})
}

func TestSuperviseRunNowManualSwitchWithoutAutoSwapAndRoundTrip(t *testing.T) {
	binPath := buildMockManualAgyBinary(t)
	a, _ := setupManualSwitchTestApp(t)
	pid := os.Getpid()
	mockDir := t.TempDir()
	t.Setenv("MOCK_AGY_DIR", mockDir)
	t.Setenv("MOCK_AGY_GOOGLE_ACCTS", a.paths.GoogleAccounts)
	// Allow 2 manual switches (attempt 0: a->b, attempt 1: b->a), then attempt 2 exits 0 cleanly.
	t.Setenv("MOCK_AGY_WAIT_BEFORE_EXIT_ATTEMPTS", "2")

	settings, err := a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.AutoSwap.Enabled = false
	settings.AutoSwap.BootGateEnabled = boolPtr(false)
	settings.Targets["agy"] = TargetConfig{Command: binPath, Enabled: true}
	if saveErr := a.store.SaveSettings(settings); saveErr != nil {
		t.Fatal(saveErr)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	exitCh := make(chan int, 1)
	go func() {
		exitCh <- a.Run(ctx, []string{"run", "now", "--", "-p", "continue session"})
	}()

	// Attempt 0 runs on a@example.invalid -> switch to b@example.invalid even with AutoSwap.Enabled=false.
	waitUntilCondition(t, 15*time.Second, "attempt 0 ready", func() bool {
		_, statErr := os.Stat(filepath.Join(mockDir, "launch-0.txt"))
		return statErr == nil
	})
	if writeErr := hudipc.WriteSwitchRequest(a.paths.ConfigDir, pid, hudipc.SwitchRequest{
		RequestID:  "sup-1",
		Action:     "switch",
		AccountKey: hudipc.AccountKey("b@example.invalid"),
		Source:     "osc8",
	}); writeErr != nil {
		t.Fatal(writeErr)
	}
	_ = signalSupervisorManualSwitch(pid)

	// Attempt 1 launches on b@example.invalid -> verify LastSwitchedEmail pulse and switch back a->b->a round-trip.
	waitUntilCondition(t, 20*time.Second, "attempt 1 on b@example.invalid", func() bool {
		raw, readErr := os.ReadFile(filepath.Join(mockDir, "launch-1.txt"))
		return readErr == nil && strings.Contains(string(raw), "b@example.invalid")
	})
	st, ok := hudipc.ReadSessionHUDState(a.paths.ConfigDir, pid)
	if hudipc.ReadSwitchAck(a.paths.ConfigDir, pid, "sup-1") != "applied" || !ok || st.LastSwitchedEmail != "b@example.invalid" || st.PendingSwitchEmail != "" {
		t.Fatalf("expected LastSwitchedEmail=b@example.invalid on attempt 1 session state, got %+v ok=%v", st, ok)
	}

	if writeErr := hudipc.WriteSwitchRequest(a.paths.ConfigDir, pid, hudipc.SwitchRequest{
		RequestID:  "sup-2",
		Action:     "switch",
		AccountKey: hudipc.AccountKey("a@example.invalid"),
		Source:     "pty",
	}); writeErr != nil {
		t.Fatal(writeErr)
	}
	_ = signalSupervisorManualSwitch(pid)

	code := <-exitCh
	if code != 0 {
		t.Fatalf("superviseRunNow manual switch exited %d, want 0", code)
	}
	launch2Raw, err := os.ReadFile(filepath.Join(mockDir, "launch-2.txt"))
	if err != nil {
		t.Fatalf("expected attempt 2 round-trip back to a@example.invalid: %v", err)
	}
	if !strings.Contains(string(launch2Raw), "a@example.invalid") {
		t.Fatalf("expected attempt 2 signed into a@example.invalid, got %q", string(launch2Raw))
	}

	rt := a.loadAutoSwapState()
	if rt.LastManualSwitchEmail != "a@example.invalid" {
		t.Fatalf("expected LastManualSwitchEmail=a@example.invalid, got %q", rt.LastManualSwitchEmail)
	}
	if len(rt.SwapTimestamps) != 0 || len(rt.RecentTransitions) != 0 || rt.LastSwapAt != "" {
		t.Fatalf("manual switches must never burn auto-swap budget, got timestamps=%v transitions=%v lastSwapAt=%q", rt.SwapTimestamps, rt.RecentTransitions, rt.LastSwapAt)
	}
}

func TestExecuteManualRecoverySwitchMissingTargetFailsSafeAndBlockedPreservesPending(t *testing.T) {
	a, _ := setupManualSwitchTestApp(t)
	s := &runNowSession{
		cwd:               "/tmp/demo",
		sessionStateOwned: true,
		sessionStartedAt:  isoTime(time.Now().UTC()),
		ui:                newAutoSwapTransitionUI(a.Err, false),
	}

	accs, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	outcome, ok := a.executeManualRecoverySwitch(
		context.Background(),
		s,
		accs,
		runChildOutcome{Class: agyErrClassManualSwitch, ManualRequestID: "missing", ManualTargetEmail: "nonexistent@example.invalid"},
		"a@example.invalid",
	)
	if hudipc.ReadSwitchAck(a.paths.ConfigDir, os.Getpid(), "missing") != "failed" || ok || outcome.Status != "manual_switch_failed" {
		t.Fatalf("expected safe failure for nonexistent target, got ok=%v outcome=%+v", ok, outcome)
	}
	if got := a.credentials.StoredActiveEmail(); got != "a@example.invalid" {
		t.Fatalf("active credentials must remain untouched on failed manual switch, got %q", got)
	}

	// publishSessionBlockedState must preserve PendingSwitch* and LastSwitched*.
	pid := 42999
	a.persistPendingManualSwitch(pid, "b@example.invalid", "Beta", time.Now().UTC())
	a.publishSessionBlockedState(s, pid, "a@example.invalid", 1, "no_candidate", "waiting on reserves")
	rec, found := readSessionStateRecordForPID(a.paths, pid)
	if !found {
		t.Fatal("expected session state record")
	}
	if rec.State != "blocked" || rec.PendingSwitchEmail != "b@example.invalid" || rec.PendingSwitchAlias != "Beta" {
		t.Fatalf("publishSessionBlockedState clobbered pending switch: %+v", rec)
	}
	var parsed map[string]any
	raw, _ := json.Marshal(rec)
	_ = json.Unmarshal(raw, &parsed)
	if parsed["pending_switch_email"] != "b@example.invalid" {
		t.Fatalf("expected pending_switch_email JSON field, got %v", parsed)
	}
}

func TestManualSwitchHasSwarmDoesNotDeadlockWhenWorkersIdle(t *testing.T) {
	binPath := buildMockManualAgyBinary(t)
	a, _ := setupManualSwitchTestApp(t)
	pid := os.Getpid()

	// 1. HasSwarm=true with 0 live active/paused workers must drain switch immediately instead of deadlocking at pending.
	mockDir := t.TempDir()
	t.Setenv("MOCK_AGY_DIR", mockDir)
	t.Setenv("MOCK_AGY_GOOGLE_ACCTS", a.paths.GoogleAccounts)

	tracker := newSwarmWorkerQuotaTracker()
	var liveWorkers atomic.Bool
	liveWorkers.Store(false)
	clickCh := make(chan hudipc.SwitchRequest, 2)

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	doneCh := make(chan runChildOutcome, 1)
	go func() {
		doneCh <- a.runManagedChildSession(ctx, managedLaunch{
			ExecPath:     binPath,
			Args:         []string{"--interactive"},
			LaunchTime:   time.Now().UTC(),
			SessionEmail: "a@example.invalid",
		}, managedRunOpts{
			HasSwarm:                 true,
			SwarmTracker:             tracker,
			WatchManualSwitch:        true,
			ManualClickCh:            clickCh,
			ManualSwitchPollInterval: 15 * time.Millisecond,
			IsBusyForManualSwitch:    liveWorkers.Load,
		})
	}()

	waitUntilCondition(t, 4*time.Second, "launch-0 marker", func() bool {
		_, err := os.Stat(filepath.Join(mockDir, "launch-0.txt"))
		return err == nil
	})
	clickCh <- hudipc.SwitchRequest{
		RequestID:  "req-swarm-idle",
		Action:     "switch",
		AccountKey: hudipc.AccountKey("b@example.invalid"),
		Source:     "pty",
	}
	outcome := <-doneCh
	if outcome.Class != agyErrClassManualSwitch || outcome.ManualTargetEmail != "b@example.invalid" {
		t.Fatalf("expected immediate manual switch with HasSwarm=true when live workers=0, got %+v", outcome)
	}

	// 2. When live workers are active, switch queues PendingSwitch until workers finish.
	mockDir2 := t.TempDir()
	t.Setenv("MOCK_AGY_DIR", mockDir2)
	if err := WriteSessionStateFile(a.paths, SessionStateRecord{
		PID:     pid,
		Account: "a@example.invalid",
		State:   "active",
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = RemoveSessionStateFile(a.paths, pid) })

	liveWorkers.Store(true)
	clickCh2 := make(chan hudipc.SwitchRequest, 2)
	doneCh2 := make(chan runChildOutcome, 1)
	go func() {
		doneCh2 <- a.runManagedChildSession(ctx, managedLaunch{
			ExecPath:     binPath,
			Args:         []string{"--interactive"},
			LaunchTime:   time.Now().UTC(),
			SessionEmail: "a@example.invalid",
		}, managedRunOpts{
			HasSwarm:                 true,
			SwarmTracker:             tracker,
			WatchManualSwitch:        true,
			ManualClickCh:            clickCh2,
			ManualSwitchPollInterval: 15 * time.Millisecond,
			IsBusyForManualSwitch:    liveWorkers.Load,
		})
	}()
	waitUntilCondition(t, 4*time.Second, "launch-0 marker busy", func() bool {
		_, err := os.Stat(filepath.Join(mockDir2, "launch-0.txt"))
		return err == nil
	})
	clickCh2 <- hudipc.SwitchRequest{
		RequestID:  "req-swarm-busy",
		Action:     "switch",
		AccountKey: hudipc.AccountKey("b@example.invalid"),
		Source:     "pty",
	}
	waitUntilCondition(t, 2*time.Second, "pending while worker active", func() bool {
		st, ok := hudipc.ReadSessionHUDState(a.paths.ConfigDir, pid)
		return ok && st.PendingSwitchEmail == "b@example.invalid"
	})
	liveWorkers.Store(false)
	outcome2 := <-doneCh2
	if outcome2.Class != agyErrClassManualSwitch || outcome2.ManualTargetEmail != "b@example.invalid" {
		t.Fatalf("expected queued switch to flush once live swarm worker became idle, got %+v", outcome2)
	}
}

func TestManualSwitchEmptySessionDoesNotHijackUnrelatedCwdConversation(t *testing.T) {
	t.Setenv("AGY_SWAP_CLICK_DEBUG", "1")
	binPath := buildMockManualAgyBinary(t)
	a, _ := setupManualSwitchTestApp(t)
	pid := os.Getpid()
	mockDir := t.TempDir()
	t.Setenv("MOCK_AGY_DIR", mockDir)
	t.Setenv("MOCK_AGY_GOOGLE_ACCTS", a.paths.GoogleAccounts)
	t.Setenv("MOCK_AGY_WAIT_BEFORE_EXIT_ATTEMPTS", "1")

	cwd, cwdErr := os.Getwd()
	if cwdErr != nil {
		t.Fatal(cwdErr)
	}
	cacheDir := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "cache")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelatedID := "deadbeef-1111-2222-3333-444455556666"
	rawCache, _ := json.Marshal(map[string]string{cwd: unrelatedID})
	if err := os.WriteFile(filepath.Join(cacheDir, "last_conversations.json"), rawCache, 0o600); err != nil {
		t.Fatal(err)
	}

	settings, err := a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.AutoSwap.BootGateEnabled = boolPtr(false)
	settings.Targets["agy"] = TargetConfig{Command: binPath, Enabled: true}
	if saveErr := a.store.SaveSettings(settings); saveErr != nil {
		t.Fatal(saveErr)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	exitCh := make(chan int, 1)
	go func() {
		exitCh <- a.Run(ctx, []string{"run", "now", "--", "--dangerously-skip-permissions"})
	}()

	waitUntilCondition(t, 6*time.Second, "attempt 0 ready", func() bool {
		_, statErr := os.Stat(filepath.Join(mockDir, "launch-0.txt"))
		return statErr == nil
	})
	if writeErr := hudipc.WriteSwitchRequest(a.paths.ConfigDir, pid, hudipc.SwitchRequest{
		RequestID:  "sup-empty-1",
		Action:     "switch",
		AccountKey: hudipc.AccountKey("b@example.invalid"),
		Source:     "pty",
	}); writeErr != nil {
		t.Fatal(writeErr)
	}
	_ = signalSupervisorManualSwitch(pid)

	if code := <-exitCh; code != 0 {
		t.Fatalf("empty session manual switch exited %d, want 0", code)
	}
	launch1Raw, readErr := os.ReadFile(filepath.Join(mockDir, "launch-1.txt"))
	if readErr != nil {
		t.Fatalf("missing launch-1.txt: %v", readErr)
	}
	text := string(launch1Raw)
	if !strings.Contains(text, "b@example.invalid") {
		t.Fatalf("expected launch 1 switched to b@example.invalid, got:\n%s", text)
	}
	if strings.Contains(text, "/boost") || strings.Contains(text, "handoff-") || strings.Contains(text, unrelatedID) || strings.Contains(text, " -i ") {
		t.Fatalf("empty session manual switch must NOT hijack unrelated cwd conversation or inject prompt, got:\n%s", text)
	}

	supEvents, readErr := hudipc.ReadClickDebugEvents(a.paths.ConfigDir, hudipc.ClickDebugFilter{Component: "supervisor", Limit: 40})
	if readErr != nil {
		t.Fatalf("ReadClickDebugEvents: %v", readErr)
	}
	seenSup := make(map[string]bool)
	for _, ev := range supEvents {
		seenSup[ev.Event] = true
	}
	for _, want := range []string{
		"pty_decision",
		"watcher_started",
		"request_received",
		"request_decision",
		"manual_relaunch",
		"manual_exec",
	} {
		if !seenSup[want] {
			t.Fatalf("missing expected supervisor click-debug event %q in %+v", want, supEvents)
		}
	}
}
