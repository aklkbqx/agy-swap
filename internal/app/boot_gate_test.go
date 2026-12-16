package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func overrideBootGateTimingsForTest(t *testing.T) {
	t.Helper()
	origPollMin := bootGatePollFloor
	origPollMax := bootGatePollMax
	origQuiescePoll := bootGateQuiescePollInterval
	origQuiesceWin := bootGateQuiesceWindow
	origLeaderFloor := bootGateLeaderSettleFloor
	origFollowerFloor := bootGateFollowerSettleFloor
	origCritTick := bootGateCriticalTick
	origCritCap := bootGateCriticalCap
	origProbeMem := probeHostMemoryFunc
	t.Cleanup(func() {
		bootGatePollFloor = origPollMin
		bootGatePollMax = origPollMax
		bootGateQuiescePollInterval = origQuiescePoll
		bootGateQuiesceWindow = origQuiesceWin
		bootGateLeaderSettleFloor = origLeaderFloor
		bootGateFollowerSettleFloor = origFollowerFloor
		bootGateCriticalTick = origCritTick
		bootGateCriticalCap = origCritCap
		probeHostMemoryFunc = origProbeMem
	})
	bootGatePollFloor = 10 * time.Millisecond
	bootGatePollMax = 20 * time.Millisecond
	bootGateQuiescePollInterval = 15 * time.Millisecond
	bootGateQuiesceWindow = 60 * time.Millisecond
	bootGateLeaderSettleFloor = 100 * time.Millisecond
	bootGateFollowerSettleFloor = 50 * time.Millisecond
	bootGateCriticalTick = 25 * time.Millisecond
	bootGateCriticalCap = 120 * time.Millisecond
	probeHostMemoryFunc = func() HostMemorySnapshot {
		return HostMemorySnapshot{Supported: false}
	}
}

func TestBootGateUncontendedZeroWaitAndDisableEscape(t *testing.T) {
	overrideBootGateTimingsForTest(t)
	t.Setenv("AGY_SWAP_DISABLE_BOOT_GATE", "")
	paths := testPaths(t)

	lease, err := AcquireBootGate(context.Background(), paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  1500,
		HoldCapMs: 500,
		SwapEpoch: 7,
	})
	if err != nil {
		t.Fatalf("AcquireBootGate failed: %v", err)
	}
	if lease.Waited() != 0 {
		t.Fatalf("expected 0ms wait for N=1 uncontended, got %s", lease.Waited())
	}
	if lease.BootSeq() != 1 {
		t.Fatalf("expected Leader boot_seq=1, got %d", lease.BootSeq())
	}

	raw, readErr := os.ReadFile(paths.BootGateStatePath())
	if readErr != nil {
		t.Fatalf("expected boot-gate.json to be written: %v", readErr)
	}
	var st BootGateState
	if unmarshalErr := json.Unmarshal(raw, &st); unmarshalErr != nil {
		t.Fatalf("invalid boot-gate.json: %v", unmarshalErr)
	}
	if st.LastLaunchAt == "" || st.LastPID != os.Getpid() || st.LastSwapEpoch != 7 || st.BootSeq != 1 {
		t.Fatalf("unexpected boot-gate.json state: %+v", st)
	}

	// While lock is held, env escape AGY_SWAP_DISABLE_BOOT_GATE=1 bypasses immediately.
	t.Setenv("AGY_SWAP_DISABLE_BOOT_GATE", "1")
	bypassLease, bypassErr := AcquireBootGate(context.Background(), paths, BootGateOptions{Enabled: true})
	if bypassErr != nil {
		t.Fatalf("expected env escape to succeed, got %v", bypassErr)
	}
	bypassLease.Release()

	// Enabled=false also returns a no-op lease without blocking.
	t.Setenv("AGY_SWAP_DISABLE_BOOT_GATE", "")
	disabledLease, disabledErr := AcquireBootGate(context.Background(), paths, BootGateOptions{Enabled: false})
	if disabledErr != nil {
		t.Fatalf("expected Enabled=false to succeed, got %v", disabledErr)
	}
	disabledLease.Release()

	lease.Release()

	// When last_launch_at is older than effectiveGap, next N=1 acquire also waits 0ms.
	oldState := BootGateState{
		LastLaunchAt: isoTime(time.Now().UTC().Add(-2 * time.Minute)),
		LastPID:      1234,
		BootSeq:      3,
	}
	if writeErr := atomicWriteJSON(paths.BootGateStatePath(), oldState); writeErr != nil {
		t.Fatal(writeErr)
	}
	lease2, err2 := AcquireBootGate(context.Background(), paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  1500,
		HoldCapMs: 500,
	})
	if err2 != nil {
		t.Fatalf("second AcquireBootGate failed: %v", err2)
	}
	defer lease2.Release()
	if lease2.Waited() != 0 {
		t.Fatalf("expected 0ms wait after old last_launch_at, got %s", lease2.Waited())
	}
	if lease2.BootSeq() != 1 {
		t.Fatalf("expected boot_seq reset to 1 after burst window, got %d", lease2.BootSeq())
	}
}

func TestBootGateAdaptiveGapRangesAndVMPressure(t *testing.T) {
	normalMem := HostMemorySnapshot{Supported: true, TotalMemMB: 16384, SwapUsedMB: 512, VMPressureLevel: vmPressureNormal}
	warnMem := HostMemorySnapshot{Supported: true, TotalMemMB: 16384, SwapUsedMB: 1024, VMPressureLevel: vmPressureWarn}
	critLevelMem := HostMemorySnapshot{Supported: true, TotalMemMB: 16384, SwapUsedMB: 512, VMPressureLevel: vmPressureCritical}
	critSwap16G := HostMemorySnapshot{Supported: true, TotalMemMB: 16384, SwapUsedMB: 6500, VMPressureLevel: vmPressureNormal}
	nonCritSwap32G := HostMemorySnapshot{Supported: true, TotalMemMB: 32768, SwapUsedMB: 6500, VMPressureLevel: vmPressureNormal}

	if tier := hostMemoryPressureTier(normalMem); tier != vmPressureNormal {
		t.Fatalf("normal tier = %d, want %d", tier, vmPressureNormal)
	}
	if tier := hostMemoryPressureTier(warnMem); tier != vmPressureWarn {
		t.Fatalf("warn tier = %d, want %d", tier, vmPressureWarn)
	}
	if tier := hostMemoryPressureTier(critLevelMem); tier != vmPressureCritical {
		t.Fatalf("critical level tier = %d, want %d", tier, vmPressureCritical)
	}
	if tier := hostMemoryPressureTier(critSwap16G); tier != vmPressureCritical {
		t.Fatalf("critical 16GB swap>6GB tier = %d, want %d", tier, vmPressureCritical)
	}
	if tier := hostMemoryPressureTier(nonCritSwap32G); tier != vmPressureNormal {
		t.Fatalf("32GB swap=6500MB tier = %d, want %d", tier, vmPressureNormal)
	}

	for i := 0; i < 40; i++ {
		sameGap := computeEffectiveBootGap(BootGateOptions{Enabled: true}, normalMem)
		if sameGap < 1000*time.Millisecond || sameGap > 2000*time.Millisecond {
			t.Fatalf("same-account gap = %s, want [1s, 2s]", sameGap)
		}
		peerGap := computeEffectiveBootGap(BootGateOptions{Enabled: true, MinGapMs: 1500, CrossAccountPeer: true}, normalMem)
		if peerGap < 1500*time.Millisecond || peerGap > 2000*time.Millisecond {
			t.Fatalf("cross-account peer gap = %s, want [1.5s, 2s]", peerGap)
		}
		warnGap := computeEffectiveBootGap(BootGateOptions{Enabled: true, MinGapMs: 1500}, warnMem)
		if warnGap < 1500*time.Millisecond || warnGap > 2000*time.Millisecond {
			t.Fatalf("warn pressure gap = %s, want [1.5s, 2s]", warnGap)
		}
	}
}

func TestBootGateCriticalPressureEventuallyAllowsLaunch(t *testing.T) {
	t.Setenv("AGY_SWAP_DISABLE_BOOT_GATE", "")
	paths := testPaths(t)

	origProbe := probeHostMemoryFunc
	t.Cleanup(func() { probeHostMemoryFunc = origProbe })
	probeHostMemoryFunc = func() HostMemorySnapshot {
		return HostMemorySnapshot{Supported: true, TotalMemMB: 16384, SwapUsedMB: 8000, VMPressureLevel: vmPressureCritical}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := time.Now()
	lease, err := AcquireBootGate(ctx, paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  1,
		HoldCapMs: 100,
	})
	if err != nil {
		t.Fatalf("expected launch to proceed under sustained pressure, got %v", err)
	}
	defer lease.Release()
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("critical pressure blocked launch for %s", elapsed)
	}
}

func TestMultiTerminalAdoptionStaggeredRelaunchGate(t *testing.T) {
	overrideBootGateTimingsForTest(t)
	origPeerMin := bootGatePeerMinGapMs
	origPeerMax := bootGatePeerMaxGapMs
	t.Cleanup(func() {
		bootGatePeerMinGapMs = origPeerMin
		bootGatePeerMaxGapMs = origPeerMax
	})
	bootGatePeerMinGapMs = 100
	bootGatePeerMaxGapMs = 140
	t.Setenv("AGY_SWAP_DISABLE_BOOT_GATE", "")

	paths := testPaths(t)
	const workers = 3
	var activeHolders int32
	var maxConcurrent int32
	var waitCallbacks int32

	var mu sync.Mutex
	var launchTimes []time.Time
	var seqs []int

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			lease, err := AcquireBootGate(context.Background(), paths, BootGateOptions{
				Enabled:          true,
				MinGapMs:         40,
				HoldCapMs:        400,
				CrossAccountPeer: true,
				SwapEpoch:        42,
				OnWait: func(_ time.Duration) {
					atomic.AddInt32(&waitCallbacks, 1)
				},
			})
			if err != nil {
				t.Errorf("AcquireBootGate failed: %v", err)
				return
			}
			cur := atomic.AddInt32(&activeHolders, 1)
			for {
				prev := atomic.LoadInt32(&maxConcurrent)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxConcurrent, prev, cur) {
					break
				}
			}
			mu.Lock()
			launchTimes = append(launchTimes, time.Now())
			seqs = append(seqs, lease.BootSeq())
			mu.Unlock()
			time.Sleep(25 * time.Millisecond)
			atomic.AddInt32(&activeHolders, -1)
			lease.Release()
		}()
	}
	wg.Wait()

	if got := atomic.LoadInt32(&maxConcurrent); got != 1 {
		t.Fatalf("expected strictly serialized boot gate (maxConcurrent=1), got %d", got)
	}
	if len(launchTimes) != workers {
		t.Fatalf("expected %d launches, got %d", workers, len(launchTimes))
	}
	for i := 1; i < len(launchTimes); i++ {
		gap := launchTimes[i].Sub(launchTimes[i-1])
		if gap < 75*time.Millisecond {
			t.Fatalf("peer launch %d gap too short: %s (want >=75ms stagger)", i, gap)
		}
	}
	if seqs[0] != 1 || seqs[1] != 2 || seqs[2] != 3 {
		t.Fatalf("expected monotonic boot_seq [1 2 3], got %v", seqs)
	}
	if atomic.LoadInt32(&waitCallbacks) == 0 {
		t.Fatalf("expected OnWait callback to fire for staggered peers")
	}
}

func TestBootGateCriticalVMPressureBackoffAndCancel(t *testing.T) {
	overrideBootGateTimingsForTest(t)
	t.Setenv("AGY_SWAP_DISABLE_BOOT_GATE", "")
	paths := testPaths(t)

	// 1. Critical pressure backs off in ticks until pressure clears.
	var probes int32
	probeHostMemoryFunc = func() HostMemorySnapshot {
		if atomic.AddInt32(&probes, 1) <= 2 {
			return HostMemorySnapshot{Supported: true, TotalMemMB: 16384, SwapUsedMB: 7000, VMPressureLevel: vmPressureCritical}
		}
		return HostMemorySnapshot{Supported: true, TotalMemMB: 16384, SwapUsedMB: 1024, VMPressureLevel: vmPressureNormal}
	}
	var waits int32
	lease, err := AcquireBootGate(context.Background(), paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  20,
		HoldCapMs: 500,
		OnWait: func(_ time.Duration) {
			atomic.AddInt32(&waits, 1)
		},
	})
	if err != nil {
		t.Fatalf("expected recovery from critical backoff, got %v", err)
	}
	lease.Release()
	if gotProbes, gotWaits := atomic.LoadInt32(&probes), atomic.LoadInt32(&waits); gotProbes < 3 || gotWaits < 2 {
		t.Fatalf("expected >=3 probes and >=2 wait callbacks, got probes=%d waits=%d", gotProbes, gotWaits)
	}

	// 2. Context cancellation during critical backoff aborts promptly and releases lock.
	probeHostMemoryFunc = func() HostMemorySnapshot {
		return HostMemorySnapshot{Supported: true, TotalMemMB: 16384, SwapUsedMB: 7200, VMPressureLevel: vmPressureCritical}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, cancelErr := AcquireBootGate(ctx, paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  20,
		HoldCapMs: 500,
	})
	if !errors.Is(cancelErr, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded during critical backoff, got %v", cancelErr)
	}
	// Lock must have been released on cancel.
	if idleErr := WaitBootGateIdle(context.Background(), paths, 200*time.Millisecond); idleErr != nil {
		t.Fatalf("expected lock released after ctx cancel, WaitBootGateIdle err=%v", idleErr)
	}
}

func TestBootGateReadinessQuiescenceSettleFloorAndHoldCap(t *testing.T) {
	overrideBootGateTimingsForTest(t)
	t.Setenv("AGY_SWAP_DISABLE_BOOT_GATE", "")
	paths := testPaths(t)

	mcpSubdir := filepath.Join(paths.Home, ".gemini", "antigravity-cli", "mcp", "srv-alpha")
	if err := os.MkdirAll(mcpSubdir, 0o700); err != nil {
		t.Fatal(err)
	}
	mcpFile := filepath.Join(mcpSubdir, "state.json")
	if err := os.WriteFile(mcpFile, []byte(`{"ok":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if defaultBootGateLeaderSettle != 2000*time.Millisecond || defaultBootGateFollowerSettle != 1200*time.Millisecond {
		t.Fatalf("unexpected default settle floors: leader=%s follower=%s", defaultBootGateLeaderSettle, defaultBootGateFollowerSettle)
	}
	if bootGateSettleFloor(1) != bootGateLeaderSettleFloor || bootGateSettleFloor(2) != bootGateFollowerSettleFloor {
		t.Fatalf("bootGateSettleFloor mismatch: seq1=%s seq2=%s", bootGateSettleFloor(1), bootGateSettleFloor(2))
	}

	bootGateLeaderSettleFloor = 160 * time.Millisecond
	bootGateQuiesceWindow = 100 * time.Millisecond

	// 1. Leader waits settle floor + stat-only quiescence after NotifyAuthReady, then records last_ready_at.
	lease, err := AcquireBootGate(context.Background(), paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  20,
		HoldCapMs: 2000,
	})
	if err != nil {
		t.Fatalf("AcquireBootGate failed: %v", err)
	}
	readyAt := time.Now()
	lease.NotifyAuthReady()

	// Touch MCP subdir file well before the 160ms leader floor so the 100ms quiescence
	// window extends release cleanly past the floor (~200ms).
	time.Sleep(100 * time.Millisecond)
	if writeErr := os.WriteFile(mcpFile, []byte(`{"ok":true,"step":2}`), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	select {
	case <-lease.Done():
	case <-time.After(1500 * time.Millisecond):
		lease.Release()
		t.Fatal("lease did not release after MCP quiescence")
	}
	held := time.Since(readyAt)
	if held < 180*time.Millisecond {
		t.Fatalf("expected quiescence extension past settle floor (>=180ms), released in %s", held)
	}
	lease.Release()

	raw, readErr := os.ReadFile(paths.BootGateStatePath())
	if readErr != nil {
		t.Fatal(readErr)
	}
	var st BootGateState
	if unmarshalErr := json.Unmarshal(raw, &st); unmarshalErr != nil {
		t.Fatal(unmarshalErr)
	}
	if st.LastReadyAt == "" {
		t.Fatalf("expected last_ready_at to be persisted after readiness release, got %+v", st)
	}

	// 2. HoldCapMs hard-caps hold when NotifyAuthReady is never called.
	capStart := time.Now()
	capLease, capErr := AcquireBootGate(context.Background(), paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  10,
		HoldCapMs: 90,
	})
	if capErr != nil {
		t.Fatalf("AcquireBootGate(cap) failed: %v", capErr)
	}
	select {
	case <-capLease.Done():
	case <-time.After(600 * time.Millisecond):
		capLease.Release()
		t.Fatal("hold cap did not release lease")
	}
	if elapsed := time.Since(capStart); elapsed < 70*time.Millisecond {
		t.Fatalf("hold cap released too early: %s", elapsed)
	}
	capLease.Release()

	// 3. Early Release() releases immediately without waiting for hold cap.
	earlyLease, earlyErr := AcquireBootGate(context.Background(), paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  10,
		HoldCapMs: 5000,
	})
	if earlyErr != nil {
		t.Fatalf("AcquireBootGate(early) failed: %v", earlyErr)
	}
	relStart := time.Now()
	earlyLease.Release()
	if elapsed := time.Since(relStart); elapsed > 250*time.Millisecond {
		t.Fatalf("early Release() took too long: %s", elapsed)
	}
}

func TestBootGateWaitBootGateIdle(t *testing.T) {
	overrideBootGateTimingsForTest(t)
	t.Setenv("AGY_SWAP_DISABLE_BOOT_GATE", "")
	paths := testPaths(t)

	// Idle gate returns immediately.
	if err := WaitBootGateIdle(context.Background(), paths, 200*time.Millisecond); err != nil {
		t.Fatalf("expected idle gate to return nil, got %v", err)
	}

	// Held gate blocks WaitBootGateIdle until released.
	lease, err := AcquireBootGate(context.Background(), paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  10,
		HoldCapMs: 2000,
	})
	if err != nil {
		t.Fatalf("AcquireBootGate failed: %v", err)
	}

	// Timeout if held past capDuration.
	if waitErr := WaitBootGateIdle(context.Background(), paths, 40*time.Millisecond); !errors.Is(waitErr, context.DeadlineExceeded) {
		lease.Release()
		t.Fatalf("expected DeadlineExceeded while gate held, got %v", waitErr)
	}

	go func() {
		time.Sleep(45 * time.Millisecond)
		lease.Release()
	}()
	start := time.Now()
	if waitErr := WaitBootGateIdle(context.Background(), paths, 500*time.Millisecond); waitErr != nil {
		t.Fatalf("expected WaitBootGateIdle to succeed after release, got %v", waitErr)
	}
	if time.Since(start) < 35*time.Millisecond {
		t.Fatalf("WaitBootGateIdle returned before lease released")
	}
}

func TestResolveSharedSwapEpochAndCrossPeerBootSeq(t *testing.T) {
	overrideBootGateTimingsForTest(t)
	t.Setenv("AGY_SWAP_DISABLE_BOOT_GATE", "")

	app, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	recentSwap := now.Add(-2 * time.Second)
	app.saveAutoSwapState(AutoSwapState{
		LastSwapAt:    isoTime(recentSwap),
		LastSwapEmail: "target@example.invalid",
	})

	epochA := app.resolveSharedSwapEpoch(now)
	epochB := app.resolveSharedSwapEpoch(now.Add(500 * time.Millisecond))
	if epochA != recentSwap.UnixNano() || epochA != epochB {
		t.Fatalf("expected concurrent peers to share LastSwapAt epoch %d, got A=%d B=%d", recentSwap.UnixNano(), epochA, epochB)
	}

	// Passing the shared epoch from two concurrent peers yields Leader=1, Follower=2.
	lease1, err := AcquireBootGate(context.Background(), app.paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  10,
		HoldCapMs: 500,
		SwapEpoch: epochA,
	})
	if err != nil {
		t.Fatalf("leader AcquireBootGate failed: %v", err)
	}
	if lease1.BootSeq() != 1 {
		lease1.Release()
		t.Fatalf("leader BootSeq = %d, want 1", lease1.BootSeq())
	}
	lease1.Release()

	lease2, err := AcquireBootGate(context.Background(), app.paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  10,
		HoldCapMs: 500,
		SwapEpoch: epochB,
	})
	if err != nil {
		t.Fatalf("follower AcquireBootGate failed: %v", err)
	}
	defer lease2.Release()
	if lease2.BootSeq() != 2 {
		t.Fatalf("follower BootSeq = %d, want 2 with shared SwapEpoch", lease2.BootSeq())
	}

	// Stale LastSwapAt older than bootGateBurstWindow falls back to now.
	stale := now.Add(-(bootGateBurstWindow + 10*time.Second))
	app.saveAutoSwapState(AutoSwapState{LastSwapAt: isoTime(stale)})
	if got := app.resolveSharedSwapEpoch(now); got != now.UnixNano() {
		t.Fatalf("stale LastSwapAt epoch = %d, want now %d", got, now.UnixNano())
	}
}

func TestBootGateFutureLastLaunchAtClockSkewDoesNotStall(t *testing.T) {
	overrideBootGateTimingsForTest(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	bootGateNowFunc = func() time.Time { return now }
	t.Cleanup(func() { bootGateNowFunc = time.Now })

	paths := testPaths(t)
	writeBootGateState(paths, BootGateState{
		LastLaunchAt: isoTime(now.Add(10 * time.Minute)),
		BootSeq:      4,
	})
	start := time.Now()
	lease, err := AcquireBootGate(context.Background(), paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  150,
		HoldCapMs: 200,
	})
	if err != nil {
		t.Fatalf("AcquireBootGate under future clock skew failed: %v", err)
	}
	defer lease.Release()
	if time.Since(start) > time.Second {
		t.Fatalf("AcquireBootGate stalled for %v under future LastLaunchAt", time.Since(start))
	}
	if lease.BootSeq() != 1 {
		t.Fatalf("BootSeq under future skew = %d, want reset to 1", lease.BootSeq())
	}
}

func TestWaitBootGateIdleReChecksAtDeadline(t *testing.T) {
	overrideBootGateTimingsForTest(t)
	bootGatePollFloor = 200 * time.Millisecond
	bootGatePollMax = 200 * time.Millisecond

	paths := testPaths(t)
	if err := ensurePrivateDir(filepath.Dir(paths.BootGateLockPath())); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireFileLock(paths.BootGateLockPath())
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(15 * time.Millisecond)
		_ = lock.Close()
	}()
	if err := WaitBootGateIdle(context.Background(), paths, 60*time.Millisecond); err != nil {
		t.Fatalf("WaitBootGateIdle should re-check at deadline and succeed, got %v", err)
	}
}
