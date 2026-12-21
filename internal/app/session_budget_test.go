package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestEvaluateLocalSessionBudgetThresholds(t *testing.T) {
	ok := evaluateLocalSessionBudget(3, 2, 2048, 512, 6, 3072)
	if ok.OverBudget || len(ok.Reasons) != 0 || ok.TotalSessions != 5 {
		t.Fatalf("expected healthy budget, got %+v", ok)
	}

	overSess := evaluateLocalSessionBudget(4, 2, 1024, 256, 6, 3072)
	if !overSess.OverBudget || len(overSess.Reasons) != 1 || !strings.Contains(overSess.Reasons[0], "sessions=6>=6") {
		t.Fatalf("expected session threshold breach, got %+v", overSess)
	}

	overComp := evaluateLocalSessionBudget(1, 0, 3072, 128, 6, 3072)
	if !overComp.OverBudget || len(overComp.Reasons) != 1 || !strings.Contains(overComp.Reasons[0], "compressor=3072MB>=3072MB") {
		t.Fatalf("expected compressor threshold breach, got %+v", overComp)
	}

	disabledSess := evaluateLocalSessionBudget(10, 5, 1024, 128, 0, 3072)
	if disabledSess.OverBudget {
		t.Fatalf("expected maxSessions=0 to disable session threshold, got %+v", disabledSess)
	}
}

func TestParseMaxLocalSessionsEnv(t *testing.T) {
	t.Setenv("AGY_SWAP_MAX_LOCAL_SESSIONS", "")
	if got := parseMaxLocalSessionsEnv(); got != defaultMaxLocalSessions {
		t.Fatalf("default max = %d, want %d", got, defaultMaxLocalSessions)
	}
	t.Setenv("AGY_SWAP_MAX_LOCAL_SESSIONS", "4")
	if got := parseMaxLocalSessionsEnv(); got != 4 {
		t.Fatalf("env max = %d, want 4", got)
	}
	t.Setenv("AGY_SWAP_MAX_LOCAL_SESSIONS", "0")
	if got := parseMaxLocalSessionsEnv(); got != 0 {
		t.Fatalf("env max 0 = %d, want 0", got)
	}
	t.Setenv("AGY_SWAP_MAX_LOCAL_SESSIONS", "invalid")
	if got := parseMaxLocalSessionsEnv(); got != defaultMaxLocalSessions {
		t.Fatalf("invalid env max = %d, want %d", got, defaultMaxLocalSessions)
	}
}

func TestFormatLocalSessionBudgetWarning(t *testing.T) {
	t.Setenv("AGY_SWAP_OVERFLOW_HINT", "")
	if got := formatLocalSessionBudgetWarning(LocalSessionBudget{Supported: false, OverBudget: true}, false); got != "" {
		t.Fatalf("unsupported budget must not warn, got %q", got)
	}
	if got := formatLocalSessionBudgetWarning(evaluateLocalSessionBudget(2, 1, 1024, 0, 6, 3072), false); got != "" {
		t.Fatalf("healthy budget must not warn, got %q", got)
	}
	b := evaluateLocalSessionBudget(12, 4, 3900, 1210, 6, 3072)
	msg := formatLocalSessionBudgetWarning(b, false)
	for _, want := range []string{"16 local AI sessions", "12 agy + 4 claude", "compressor 3900 MB", "swap 1210 MB", "close idle sessions", "remote machine"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("warning missing %q:\n%s", want, msg)
		}
	}

	t.Setenv("AGY_SWAP_OVERFLOW_HINT", "offload to your remote workstation")
	customMsg := formatLocalSessionBudgetWarning(b, false)
	if !strings.Contains(customMsg, "offload to your remote workstation") {
		t.Fatalf("expected custom overflow hint in warning:\n%s", customMsg)
	}
}

func TestParseLocalSessionInfosActiveIdleHub(t *testing.T) {
	psOut := strings.Join([]string{
		"100 1 ttys001 S+   0.0 Tue Dec 01 10:00:00 2026 /usr/local/bin/agy-swap run --auto-swap",
		"101 100 ttys001 R+  18.4 Tue Dec 01 10:00:01 2026 /usr/local/libexec/agy --log-file /tmp/cli-swap-100-2-1.log",
		"102 1 ttys002 S+   0.1 Tue Dec 01 10:05:00 2026 /usr/local/libexec/agy",
		"103 1 ??      Ss   0.3 Tue Dec 01 09:00:00 2026 /usr/local/libexec/agy --hub",
		"104 1 ttys003 S+   0.0 Tue Dec 01 10:10:00 2026 /bin/zsh",
	}, "\n")
	cwds := map[int]string{
		101: "/work/alpha",
		102: "/work/beta",
	}
	sessions := parseLocalSessionInfos(psOut, cwds)
	if len(sessions) != 3 {
		t.Fatalf("expected 3 agy sessions, got %d: %+v", len(sessions), sessions)
	}

	byPID := map[int]LocalSessionInfo{}
	for _, s := range sessions {
		byPID[s.PID] = s
	}
	if byPID[101].State != "active" || !byPID[101].AutoSwap || byPID[101].Project != "alpha" || byPID[101].SwapCount != 2 {
		t.Fatalf("unexpected active session 101: %+v", byPID[101])
	}
	if byPID[102].State != "idle" || byPID[102].AutoSwap || byPID[102].Project != "beta" {
		t.Fatalf("unexpected idle session 102: %+v", byPID[102])
	}
	if byPID[103].State != "hub" || !byPID[103].IsHub {
		t.Fatalf("unexpected hub session 103: %+v", byPID[103])
	}
}

func TestCmdSessionsJSONAndText(t *testing.T) {
	t.Setenv("AGY_SWAP_OVERFLOW_HINT", "")
	origProbe := probeLocalSessionBudgetFunc
	origDisc := discoverLocalSessionsFunc
	t.Cleanup(func() {
		probeLocalSessionBudgetFunc = origProbe
		discoverLocalSessionsFunc = origDisc
	})

	probeLocalSessionBudgetFunc = func(maxSessions int, maxCompMB int64) LocalSessionBudget {
		return evaluateLocalSessionBudget(4, 3, 3200, 1100, maxSessions, maxCompMB)
	}
	discoverLocalSessionsFunc = func(_ string) ([]LocalSessionInfo, error) {
		return []LocalSessionInfo{
			{SupervisedSession: SupervisedSession{PID: 201, TTY: "ttys001", Project: "fleet", AutoSwap: true}, State: "active", CPUPct: 14.2},
			{SupervisedSession: SupervisedSession{PID: 202, TTY: "ttys002", Project: "agy-swap"}, State: "idle", CPUPct: 0.0},
			{SupervisedSession: SupervisedSession{PID: 203, TTY: "??", IsHub: true}, State: "hub", CPUPct: 0.2},
		}, nil
	}

	a, out, errOut := newPhaseTestApp(t)
	if code := a.Run(context.Background(), []string{"sessions", "--json"}); code != 0 {
		t.Fatalf("sessions --json failed: code=%d err=%s", code, errOut.String())
	}
	var env struct {
		OK   bool           `json:"ok"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal sessions JSON failed: %v\nraw=%s", err, out.String())
	}
	if !env.OK {
		t.Fatalf("expected ok=true, raw=%s", out.String())
	}
	for _, key := range []string{"sessions", "count", "active_count", "idle_count", "hub_count", "auto_count", "local_budget"} {
		if _, exists := env.Data[key]; !exists {
			t.Fatalf("sessions JSON missing %q: %+v", key, env.Data)
		}
	}
	if env.Data["active_count"].(float64) != 1 || env.Data["idle_count"].(float64) != 1 || env.Data["hub_count"].(float64) != 1 {
		t.Fatalf("unexpected counts: %+v", env.Data)
	}

	out.Reset()
	errOut.Reset()
	if code := a.Run(context.Background(), []string{"sessions"}); code != 0 {
		t.Fatalf("sessions text failed: code=%d err=%s", code, errOut.String())
	}
	txt := out.String()
	for _, want := range []string{"Local agy sessions", "ACTIVE", "IDLE", "HUB", "Local AI budget: 7/6", "close idle sessions"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("sessions text missing %q:\n%s", want, txt)
		}
	}
}

func TestDynamicCompressorCeilingAndVMPressureEvaluation(t *testing.T) {
	if got := dynamicCompressorCeilingMB(8192); got != 1802 {
		t.Fatalf("8GB ceiling = %d, want 1802", got)
	}
	if got := dynamicCompressorCeilingMB(16384); got != 3072 {
		t.Fatalf("16GB ceiling = %d, want 3072", got)
	}
	if got := dynamicCompressorCeilingMB(32768); got != 3072 {
		t.Fatalf("32GB ceiling = %d, want 3072", got)
	}
	if got := dynamicCompressorCeilingMB(0); got != defaultMaxCompressorMB {
		t.Fatalf("unknown mem ceiling = %d, want %d", got, defaultMaxCompressorMB)
	}

	// 8 GB host with 2000 MB compressor exceeds dynamic ceiling 1802 MB even though default is 3072.
	mem8G := HostMemorySnapshot{
		Supported:       true,
		TotalMemMB:      8192,
		CompressorBytes: 2000 * 1024 * 1024,
		CompressorMB:    2000,
		SwapUsedBytes:   512 * 1024 * 1024,
		SwapUsedMB:      512,
		VMPressureLevel: vmPressureNormal,
	}
	b8 := evaluateLocalSessionBudgetWithMemory(1, 0, mem8G, 6, defaultMaxCompressorMB)
	if !b8.OverBudget || b8.MaxCompressorMB != 1802 || b8.TotalMemMB != 8192 {
		t.Fatalf("expected 8GB dynamic compressor breach, got %+v", b8)
	}

	// Warn VM pressure marks budget over_budget even when sessions and compressor are low.
	memWarn := HostMemorySnapshot{
		Supported:       true,
		TotalMemMB:      16384,
		CompressorBytes: 1024 * 1024 * 1024,
		CompressorMB:    1024,
		SwapUsedBytes:   256 * 1024 * 1024,
		SwapUsedMB:      256,
		VMPressureLevel: vmPressureWarn,
	}
	bw := evaluateLocalSessionBudgetWithMemory(1, 0, memWarn, 6, defaultMaxCompressorMB)
	if !bw.OverBudget || bw.VMPressureLevel != vmPressureWarn {
		t.Fatalf("expected VM pressure warn to mark over_budget, got %+v", bw)
	}
}

func TestParseLocalSessionInfosCapturesRSSMB(t *testing.T) {
	psOut := strings.Join([]string{
		"100 1 ttys001 S+   0.0 32768 Tue Dec 01 10:00:00 2026 /usr/local/bin/agy-swap run --auto-swap",
		"101 100 ttys001 R+  18.4 262144 Tue Dec 01 10:00:01 2026 /usr/local/libexec/agy --log-file /tmp/cli-swap-100-2-1.log",
		"102 1 ttys002 S+   0.1 131072 Tue Dec 01 10:05:00 2026 /usr/local/libexec/agy",
	}, "\n")
	sessions := parseLocalSessionInfos(psOut, map[int]string{101: "/work/alpha", 102: "/work/beta"})
	if len(sessions) != 2 {
		t.Fatalf("expected 2 agy sessions, got %d: %+v", len(sessions), sessions)
	}
	byPID := map[int]LocalSessionInfo{}
	for _, s := range sessions {
		byPID[s.PID] = s
	}
	if byPID[101].RSSMB != 256 || byPID[101].State != "active" || byPID[101].SwapCount != 2 {
		t.Fatalf("unexpected RSS session 101: %+v", byPID[101])
	}
	if byPID[102].RSSMB != 128 || byPID[102].State != "idle" {
		t.Fatalf("unexpected RSS session 102: %+v", byPID[102])
	}
}

func TestSessionStateFilesWriteReadAndPrune(t *testing.T) {
	origAlive := sessionProcessAliveFunc
	t.Cleanup(func() { sessionProcessAliveFunc = origAlive })
	alivePIDs := map[int]bool{4101: true, 4102: true, 4999: false}
	sessionProcessAliveFunc = func(pid int) bool { return alivePIDs[pid] }

	paths := testPaths(t)
	if err := WriteSessionStateFile(paths, SessionStateRecord{
		PID:     4101,
		Account: "alpha@example.com",
		State:   "waiting_reset",
		Project: "agy-swap",
		RSSMB:   210,
	}); err != nil {
		t.Fatalf("WriteSessionStateFile(4101) failed: %v", err)
	}
	if err := WriteSessionStateFile(paths, SessionStateRecord{
		PID:     4102,
		Account: "beta@example.com",
		State:   "active",
		Project: "fleet",
	}); err != nil {
		t.Fatalf("WriteSessionStateFile(4102) failed: %v", err)
	}
	if err := WriteSessionStateFile(paths, SessionStateRecord{
		PID:     4999,
		Account: "dead@example.com",
		State:   "waiting_reset",
	}); err != nil {
		t.Fatalf("WriteSessionStateFile(4999) failed: %v", err)
	}

	live, err := ReadLiveSessionStates(paths)
	if err != nil {
		t.Fatalf("ReadLiveSessionStates failed: %v", err)
	}
	if len(live) != 2 || live[0].PID != 4101 || live[1].PID != 4102 {
		t.Fatalf("expected 2 live sessions [4101, 4102], got %+v", live)
	}
	if live[0].State != "waiting_reset" || live[0].RSSMB != 210 || live[0].UpdatedAt == "" {
		t.Fatalf("unexpected live[0]: %+v", live[0])
	}

	pruned, err := PruneDeadSessionStateFiles(paths)
	if err != nil {
		t.Fatalf("PruneDeadSessionStateFiles failed: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("pruned = %d, want 1", pruned)
	}
	prunedAgain, err := PruneDeadSessionStateFiles(paths)
	if err != nil || prunedAgain != 0 {
		t.Fatalf("second prune = (%d, %v), want (0, nil)", prunedAgain, err)
	}

	if rmErr := RemoveSessionStateFile(paths, 4101); rmErr != nil {
		t.Fatalf("RemoveSessionStateFile failed: %v", rmErr)
	}
	liveAfter, err := ReadLiveSessionStates(paths)
	if err != nil || len(liveAfter) != 1 || liveAfter[0].PID != 4102 {
		t.Fatalf("after remove live = (%+v, %v), want [4102]", liveAfter, err)
	}
}

func TestSuperviseRunNowPrunesDeadSessionStateFilesOnStart(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.invalid", "beta@example.invalid")
	origAlive := sessionProcessAliveFunc
	t.Cleanup(func() { sessionProcessAliveFunc = origAlive })
	sessionProcessAliveFunc = func(pid int) bool { return pid == os.Getpid() }

	if err := WriteSessionStateFile(f.paths, SessionStateRecord{
		PID:     999001,
		Account: "stale@example.invalid",
		State:   "active",
	}); err != nil {
		t.Fatalf("seed dead session state: %v", err)
	}

	shPath, _ := exec.LookPath("sh")
	if shPath == "" {
		t.Skip("sh not found")
	}
	s := &runNowSession{
		opts: extendedOptions{
			AutoSwap: true,
			RunArgs:  []string{"-c", "exit 0"},
		},
		settings:       defaultSettings(),
		command:        "sh",
		execPath:       shPath,
		handoffMode:    "clean-summary",
		cwd:            t.TempDir(),
		autoSwapActive: true,
		ui:             newAutoSwapTransitionUI(f.errOut, false),
	}
	code := f.a.superviseRunNow(context.Background(), s)
	if code != 0 {
		t.Fatalf("superviseRunNow exit = %d, want 0", code)
	}
	deadPath := filepath.Join(f.paths.SessionsDirPath(), "999001.json")
	if _, err := os.Stat(deadPath); !os.IsNotExist(err) {
		t.Fatalf("expected dead session state file %s to be pruned, err=%v", deadPath, err)
	}
}

func TestLocalSessionAdmissionModesAndForceBypass(t *testing.T) {
	t.Setenv("AGY_SWAP_SESSION_GUARD", "")

	softOver := evaluateLocalSessionBudgetWithMemory(4, 2, HostMemorySnapshot{
		Supported:       true,
		TotalMemMB:      16384,
		CompressorMB:    1800,
		SwapUsedMB:      512,
		VMPressureLevel: vmPressureNormal,
	}, 6, 3072)

	// auto mode: soft over-budget warns only.
	dec := evaluateLocalSessionAdmission(softOver, "auto", false, true)
	if !dec.Allowed || dec.HardBlocked {
		t.Fatalf("auto mode must allow soft over-budget, got %+v", dec)
	}

	// hard mode: blocks at sessions>=6 even at pressure=1.
	decHard := evaluateLocalSessionAdmission(softOver, "hard", false, true)
	if decHard.Allowed || !decHard.HardBlocked {
		t.Fatalf("hard mode must block sessions>=6, got %+v", decHard)
	}

	// auto mode: blocks on critical pressure (4), sessions>=6 + pressure>=2, or sessions>=6 + swap>=4096.
	crit := evaluateLocalSessionBudgetWithMemory(1, 0, HostMemorySnapshot{
		Supported:       true,
		TotalMemMB:      16384,
		CompressorMB:    1000,
		SwapUsedMB:      1024,
		VMPressureLevel: vmPressureCritical,
	}, 6, 3072)
	if d := evaluateLocalSessionAdmission(crit, "auto", false, true); d.Allowed || !d.HardBlocked {
		t.Fatalf("auto mode must block critical pressure=4, got %+v", d)
	}

	warnBurst := evaluateLocalSessionBudgetWithMemory(5, 1, HostMemorySnapshot{
		Supported:       true,
		TotalMemMB:      16384,
		CompressorMB:    2000,
		SwapUsedMB:      1500,
		VMPressureLevel: vmPressureWarn,
	}, 6, 3072)
	if d := evaluateLocalSessionAdmission(warnBurst, "auto", false, true); d.Allowed || !d.HardBlocked {
		t.Fatalf("auto mode must block sessions>=6 with vm_pressure=2, got %+v", d)
	}

	swapBurst := evaluateLocalSessionBudgetWithMemory(6, 0, HostMemorySnapshot{
		Supported:       true,
		TotalMemMB:      16384,
		CompressorMB:    2000,
		SwapUsedMB:      4096,
		VMPressureLevel: vmPressureNormal,
	}, 6, 3072)
	if d := evaluateLocalSessionAdmission(swapBurst, "auto", false, true); d.Allowed || !d.HardBlocked {
		t.Fatalf("auto mode must block sessions>=6 with swap>=4096, got %+v", d)
	}

	// Fake non-agy binary in auto mode is not blocked (unit-test safety).
	if d := evaluateLocalSessionAdmission(crit, "auto", false, false); !d.Allowed || d.HardBlocked {
		t.Fatalf("auto mode must not hard-block non-agy test binary, got %+v", d)
	}

	// --force and warn mode bypass hard block.
	if d := evaluateLocalSessionAdmission(crit, "auto", true, true); !d.Allowed || d.HardBlocked {
		t.Fatalf("force=true must bypass hard block, got %+v", d)
	}
	if d := evaluateLocalSessionAdmission(crit, "warn", false, true); !d.Allowed || d.HardBlocked {
		t.Fatalf("warn mode must bypass hard block, got %+v", d)
	}
}

func TestCmdRunNowHardBlocksWithExit75UnlessForced(t *testing.T) {
	origProbe := probeLocalSessionBudgetFunc
	t.Cleanup(func() { probeLocalSessionBudgetFunc = origProbe })
	probeLocalSessionBudgetFunc = func(maxSessions int, maxCompMB int64) LocalSessionBudget {
		return evaluateLocalSessionBudgetWithMemory(6, 0, HostMemorySnapshot{
			Supported:       true,
			TotalMemMB:      16384,
			CompressorMB:    3600,
			SwapUsedMB:      5120,
			VMPressureLevel: vmPressureWarn,
		}, 6, maxCompMB)
	}

	f := newCLIFixture(t, "alpha@example.invalid")
	binDir := t.TempDir()
	fakeAgy := filepath.Join(binDir, "agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AGY_SWAP_BUDGET_ENFORCE", "auto")
	t.Setenv("AGY_SWAP_SESSION_GUARD", "")

	if code := f.a.Run(context.Background(), []string{"run", "--target", "agy", "--", "--version"}); code != budgetAdmissionExitCode {
		t.Fatalf("expected hard block exit %d, got %d (stderr=%q)", budgetAdmissionExitCode, code, f.errOut.String())
	}
	if !strings.Contains(f.errOut.String(), "[local-budget BLOCKED]") || !strings.Contains(f.errOut.String(), "agy-swap watchdog --once") {
		t.Fatalf("expected block message with remediation, got %q", f.errOut.String())
	}

	f.errOut.Reset()
	if code := f.a.Run(context.Background(), []string{"run", "--force", "--target", "agy", "--", "--version"}); code != 0 {
		t.Fatalf("expected --force to bypass hard block (exit 0), got %d (stderr=%q)", code, f.errOut.String())
	}
}

func TestRemoveSessionStateFileSerializesWithUpdateSessionStateFields(t *testing.T) {
	paths := testPaths(t)
	pid := 54321
	if err := WriteSessionStateFile(paths, SessionStateRecord{PID: pid, State: "active"}); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = UpdateSessionStateFields(paths, pid, func(rec *SessionStateRecord) {
			close(entered)
			<-release
			rec.Account = "updated@example.invalid"
		})
	}()
	<-entered
	removed := make(chan error, 1)
	go func() {
		removed <- RemoveSessionStateFile(paths, pid)
	}()
	select {
	case removeErr := <-removed:
		close(release)
		wg.Wait()
		t.Fatalf("RemoveSessionStateFile returned while UpdateSessionStateFields still held lock: %v", removeErr)
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	wg.Wait()
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if _, ok := readSessionStateRecordForPID(paths, pid); ok {
		t.Fatal("session state file was recreated after RemoveSessionStateFile")
	}
}

func TestSessionStateLockMapReclaimsIdleEntries(t *testing.T) {
	paths := testPaths(t)
	for pid := 60000; pid < 60020; pid++ {
		if err := WriteSessionStateFile(paths, SessionStateRecord{PID: pid, State: "active"}); err != nil {
			t.Fatal(err)
		}
		if err := UpdateSessionStateFields(paths, pid, func(rec *SessionStateRecord) { rec.State = "idle" }); err != nil {
			t.Fatal(err)
		}
		if err := RemoveSessionStateFile(paths, pid); err != nil {
			t.Fatal(err)
		}
	}
	sessionStateLocksMu.Lock()
	remaining := len(sessionStateLocks)
	sessionStateLocksMu.Unlock()
	if remaining != 0 {
		t.Fatalf("expected 0 leaked lock entries after idle release, got %d", remaining)
	}
}

func TestEvaluateLocalSessionBudgetWithMemoryHonorsUnsupported(t *testing.T) {
	b := evaluateLocalSessionBudgetWithMemory(10, 5, HostMemorySnapshot{Supported: false, CompressorMB: 9999}, 6, 3072)
	if b.Supported {
		t.Fatalf("expected Supported=false when mem.Supported=false, got %+v", b)
	}
	if b.OverBudget {
		t.Fatalf("expected OverBudget=false when host memory is unsupported, got %+v", b)
	}
}
