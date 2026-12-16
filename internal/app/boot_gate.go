package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/store"
)

const (
	defaultBootGateSameMinGapMs   = 1000
	defaultBootGateSameMaxGapMs   = 2000
	defaultBootGatePeerMinGapMs   = 1000
	defaultBootGatePeerMaxGapMs   = 2000
	defaultBootGateWarnMinDwellMs = 250
	defaultBootGateWarnMaxDwellMs = 750

	defaultBootGateCriticalTick   = 250 * time.Millisecond
	defaultBootGateCriticalCap    = time.Second
	defaultBootGateLeaderSettle   = 2000 * time.Millisecond
	defaultBootGateFollowerSettle = 1200 * time.Millisecond
	defaultBootGateQuiesceWindow  = 600 * time.Millisecond
	defaultBootGatePollFloor      = 75 * time.Millisecond
	defaultBootGatePollMax        = 150 * time.Millisecond
	defaultBootGateQuiescePoll    = 100 * time.Millisecond
	bootGateBurstWindow           = 30 * time.Second
	maxBootGateStateBytes         = 16 * 1024
)

// BootGateOptions configures adaptive cross-terminal launch pacing and
// readiness-driven lease hold behind ~/.gemini/agy-swap/.boot-gate.lock.
type BootGateOptions struct {
	Enabled                bool
	MinGapMs               int
	HoldCapMs              int
	CrossAccountPeer       bool
	SwapEpoch              int64
	AllowMissingMCPRestore bool
	OnWait                 func(elapsed time.Duration)
}

// BootGateState is the non-secret lease ledger persisted at paths.BootGateState.
type BootGateState struct {
	LastLaunchAt  string `json:"last_launch_at,omitempty"`
	LastReadyAt   string `json:"last_ready_at,omitempty"`
	LastPID       int    `json:"last_pid,omitempty"`
	LastSwapEpoch int64  `json:"last_swap_epoch,omitempty"`
	BootSeq       int    `json:"boot_seq,omitempty"`
}

// BootGateWaitStats captures phase timings and host metrics observed while
// waiting inside AcquireBootGate for cross-terminal diagnostics.
type BootGateWaitStats struct {
	CritMs     int64  `json:"crit_ms,omitempty"`
	LockMs     int64  `json:"lock_ms,omitempty"`
	GapMs      int64  `json:"gap_ms,omitempty"`
	LastPID    int    `json:"last_pid,omitempty"`
	SwapMB     int64  `json:"swap_mb,omitempty"`
	VMPressure int    `json:"vm_pressure,omitempty"`
	WaitReason string `json:"wait_reason,omitempty"`
}

// BootGateLease owns the active kernel advisory lock on .boot-gate.lock until
// auth readiness + MCP mtime quiescence completes, HoldCapMs expires, ctx is
// cancelled, or Release is called on early child exit.
type BootGateLease struct {
	noop      bool
	paths     Paths
	lock      *fileLock
	state     BootGateState
	bootSeq   int
	waited    time.Duration
	waitStats BootGateWaitStats

	authReadyOnce sync.Once
	authReadyCh   chan struct{}
	releaseOnce   sync.Once
	releaseCh     chan struct{}
	doneCh        chan struct{}
}

var (
	acquireBootGateFunc = AcquireBootGate

	bootGateNowFunc             = time.Now
	bootGateRandInt63nFunc      = bootGateCryptoRandInt63n
	bootGatePeerMinGapMs        = defaultBootGatePeerMinGapMs
	bootGatePeerMaxGapMs        = defaultBootGatePeerMaxGapMs
	bootGateWarnMinDwellMs      = defaultBootGateWarnMinDwellMs
	bootGateWarnMaxDwellMs      = defaultBootGateWarnMaxDwellMs
	bootGatePollFloor           = defaultBootGatePollFloor
	bootGatePollMax             = defaultBootGatePollMax
	bootGateQuiescePollInterval = defaultBootGateQuiescePoll
	bootGateQuiesceWindow       = defaultBootGateQuiesceWindow
	bootGateLeaderSettleFloor   = defaultBootGateLeaderSettle
	bootGateFollowerSettleFloor = defaultBootGateFollowerSettle
	bootGateCriticalTick        = defaultBootGateCriticalTick
	bootGateCriticalCap         = defaultBootGateCriticalCap
)

func noopBootGateLease() *BootGateLease {
	done := make(chan struct{})
	close(done)
	return &BootGateLease{
		noop:   true,
		doneCh: done,
	}
}

// AcquireBootGate acquires the adaptive cross-terminal boot gate for this Application.
func (a *Application) AcquireBootGate(ctx context.Context, opts BootGateOptions) (*BootGateLease, error) {
	if a == nil {
		return noopBootGateLease(), nil
	}
	return acquireBootGateFunc(ctx, a.paths, opts)
}

func bootGateDisabledByEnv() bool {
	return strings.TrimSpace(os.Getenv("AGY_SWAP_DISABLE_BOOT_GATE")) == "1"
}

func bootGateCryptoRandInt63n(n int64) int64 {
	if n <= 1 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(n))
	if err != nil {
		return n / 2
	}
	return v.Int64()
}

func jitterDurationMs(minMs, maxMs int) time.Duration {
	if minMs < 0 {
		minMs = 0
	}
	if maxMs <= minMs {
		return time.Duration(minMs) * time.Millisecond
	}
	span := int64(maxMs - minMs + 1)
	return time.Duration(int64(minMs)+bootGateRandInt63nFunc(span)) * time.Millisecond
}

func jitterDuration(minD, maxD time.Duration) time.Duration {
	if minD < 0 {
		minD = 0
	}
	if maxD <= minD {
		return minD
	}
	span := int64(maxD - minD + 1)
	return minD + time.Duration(bootGateRandInt63nFunc(span))
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func hostMemoryPressureTier(mem HostMemorySnapshot) int {
	if !mem.Supported {
		return 0
	}
	if mem.VMPressureLevel >= vmPressureCritical || (mem.TotalMemMB > 0 && mem.TotalMemMB <= 16384 && mem.SwapUsedMB > 6144) {
		return vmPressureCritical
	}
	if mem.VMPressureLevel >= vmPressureWarn {
		return vmPressureWarn
	}
	return vmPressureNormal
}

func computeEffectiveBootGap(opts BootGateOptions, mem HostMemorySnapshot) time.Duration {
	var baseGap time.Duration
	if opts.CrossAccountPeer {
		minMs := bootGatePeerMinGapMs
		if opts.MinGapMs > minMs {
			minMs = opts.MinGapMs
		}
		maxMs := bootGatePeerMaxGapMs
		if maxMs < minMs {
			maxMs = minMs
		}
		baseGap = jitterDurationMs(minMs, maxMs)
	} else {
		minMs := opts.MinGapMs
		maxMs := defaultBootGateSameMaxGapMs
		switch {
		case minMs <= 0:
			minMs = defaultBootGateSameMinGapMs
			maxMs = defaultBootGateSameMaxGapMs
		case minMs < defaultBootGateSameMinGapMs:
			maxMs = minMs * 2
		case minMs > defaultBootGateSameMaxGapMs:
			maxMs = minMs + minMs/2
		}
		baseGap = jitterDurationMs(minMs, maxMs)
	}

	var pressureDwell time.Duration
	if hostMemoryPressureTier(mem) >= vmPressureWarn {
		pressureDwell = jitterDurationMs(bootGateWarnMinDwellMs, bootGateWarnMaxDwellMs)
	}
	if pressureDwell > baseGap {
		return pressureDwell
	}
	return baseGap
}

func bootGateSettleFloor(bootSeq int) time.Duration {
	if bootSeq <= 1 {
		return bootGateLeaderSettleFloor
	}
	return bootGateFollowerSettleFloor
}

func readBootGateState(paths Paths) BootGateState {
	statePath := paths.BootGateStatePath()
	if statePath == "" {
		return BootGateState{}
	}
	raw, err := readLimited(statePath, maxBootGateStateBytes)
	if err != nil || len(raw) == 0 {
		return BootGateState{}
	}
	var st BootGateState
	if unmarshalErr := json.Unmarshal(raw, &st); unmarshalErr != nil {
		return BootGateState{}
	}
	return st
}

func writeBootGateState(paths Paths, st BootGateState) {
	statePath := paths.BootGateStatePath()
	if statePath == "" {
		return
	}
	_ = atomicWriteFileSyncOnly(statePath, mustMarshalBootGateState(st), 0o600)
}

func mustMarshalBootGateState(st BootGateState) []byte {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return []byte("{}\n")
	}
	return append(data, '\n')
}

func parseBootGateTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return ts
	}
	if ts, err := time.Parse(time.RFC3339, s); err == nil {
		return ts
	}
	return time.Time{}
}

type mcpStatFingerprint struct {
	maxMtimeNano int64
	totalSize    int64
	entryCount   int
}

// statMCPActivityFingerprint performs a strictly stat-only walk across
// MCPOAuthTokens and ~/.gemini/antigravity-cli/mcp/* (zero file reads).
func statMCPActivityFingerprint(paths Paths) mcpStatFingerprint {
	var fp mcpStatFingerprint
	record := func(info os.FileInfo) {
		if info == nil {
			return
		}
		fp.entryCount++
		fp.totalSize += info.Size()
		if mt := info.ModTime().UnixNano(); mt > fp.maxMtimeNano {
			fp.maxMtimeNano = mt
		}
	}

	tokensPath := paths.MCPOAuthTokensPath()
	if tokensPath != "" {
		if info, err := os.Lstat(tokensPath); err == nil {
			record(info)
		}
	}

	mcpDir := ""
	if tokensPath != "" {
		mcpDir = filepath.Join(filepath.Dir(tokensPath), "mcp")
	} else if home := strings.TrimSpace(paths.Home); home != "" {
		mcpDir = filepath.Join(home, ".gemini", "antigravity-cli", "mcp")
	}
	if mcpDir == "" {
		return fp
	}
	dirInfo, dirErr := os.Lstat(mcpDir)
	if dirErr != nil || !dirInfo.IsDir() {
		return fp
	}
	record(dirInfo)
	entries, err := os.ReadDir(mcpDir)
	if err != nil {
		return fp
	}
	for _, entry := range entries {
		if info, infoErr := entry.Info(); infoErr == nil {
			record(info)
		}
		if !entry.IsDir() {
			continue
		}
		subEntries, subErr := os.ReadDir(filepath.Join(mcpDir, entry.Name()))
		if subErr != nil {
			continue
		}
		for _, sub := range subEntries {
			if subInfo, infoErr := sub.Info(); infoErr == nil {
				record(subInfo)
			}
		}
	}
	return fp
}

// AcquireBootGate serializes cold-boot launches behind paths.BootGateLock with
// adaptive pacing, Darwin VM pressure backoff, pre/post-boot blind MCP token
// guarding, and a readiness-driven hold lease.
func AcquireBootGate(ctx context.Context, paths Paths, opts BootGateOptions) (*BootGateLease, error) {
	if !opts.Enabled || bootGateDisabledByEnv() {
		return noopBootGateLease(), nil
	}
	lockPath := paths.BootGateLockPath()
	if lockPath == "" {
		return noopBootGateLease(), nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(filepath.Dir(lockPath)); err != nil {
		return nil, err
	}

	waitStart := bootGateNowFunc()
	waitedAny := false

	var lock *fileLock
	var mem HostMemorySnapshot
	var prevState BootGateState
	var now time.Time
	var lastLaunchAt time.Time
	var critDur, lockDur, gapDur time.Duration
	critStart := time.Time{}

	for {
		// Check critical Darwin VM pressure before acquiring .boot-gate.lock so
		// concurrent sessions do not block behind a sleeping lock holder.
		mem = probeHostMemoryFunc()
		if hostMemoryPressureTier(mem) >= vmPressureCritical {
			if critStart.IsZero() {
				critStart = bootGateNowFunc()
			}
			elapsedCrit := bootGateNowFunc().Sub(critStart)
			if elapsedCrit < bootGateCriticalCap {
				waitedAny = true
				if opts.OnWait != nil {
					opts.OnWait(bootGateNowFunc().Sub(waitStart))
				}
				tick := bootGateCriticalTick
				if rem := bootGateCriticalCap - elapsedCrit; rem < tick {
					tick = rem
				}
				sleepStart := bootGateNowFunc()
				if sleepErr := sleepWithContext(ctx, tick); sleepErr != nil {
					return nil, sleepErr
				}
				critDur += bootGateNowFunc().Sub(sleepStart)
				continue
			}
		}

		for {
			acquired, lockErr := tryAcquireFileLock(lockPath)
			if lockErr == nil {
				lock = acquired
				break
			}
			if !errors.Is(lockErr, store.ErrLockBusy) {
				return nil, lockErr
			}
			waitedAny = true
			if opts.OnWait != nil {
				opts.OnWait(bootGateNowFunc().Sub(waitStart))
			}
			sleepStart := bootGateNowFunc()
			if sleepErr := sleepWithContext(ctx, jitterDuration(bootGatePollFloor, bootGatePollMax)); sleepErr != nil {
				return nil, sleepErr
			}
			lockDur += bootGateNowFunc().Sub(sleepStart)
		}

		mem = probeHostMemoryFunc()
		if hostMemoryPressureTier(mem) >= vmPressureCritical {
			if critStart.IsZero() {
				critStart = bootGateNowFunc()
			}
			if bootGateNowFunc().Sub(critStart) < bootGateCriticalCap {
				_ = lock.Close()
				lock = nil
				continue
			}
		}

		prevState = readBootGateState(paths)
		now = bootGateNowFunc().UTC()
		lastLaunchAt = parseBootGateTime(prevState.LastLaunchAt)
		effectiveGap := computeEffectiveBootGap(opts, mem)

		if !lastLaunchAt.IsZero() {
			sinceLast := now.Sub(lastLaunchAt)
			if sinceLast >= 0 && sinceLast < effectiveGap {
				_ = lock.Close()
				lock = nil
				waitedAny = true
				if opts.OnWait != nil {
					opts.OnWait(bootGateNowFunc().Sub(waitStart))
				}
				sleepStart := bootGateNowFunc()
				if sleepErr := sleepWithContext(ctx, effectiveGap-sinceLast); sleepErr != nil {
					return nil, sleepErr
				}
				gapDur += bootGateNowFunc().Sub(sleepStart)
				continue
			}
		}
		break
	}

	bootSeq := 1
	if !lastLaunchAt.IsZero() {
		if sinceLast := now.Sub(lastLaunchAt); sinceLast >= 0 && sinceLast < bootGateBurstWindow && (opts.SwapEpoch == 0 || prevState.LastSwapEpoch == 0 || prevState.LastSwapEpoch == opts.SwapEpoch) {
			if prevState.BootSeq >= 1 {
				bootSeq = prevState.BootSeq + 1
			} else {
				bootSeq = 2
			}
		}
	}

	nextState := BootGateState{
		LastLaunchAt:  isoTime(now),
		LastReadyAt:   prevState.LastReadyAt,
		LastPID:       os.Getpid(),
		LastSwapEpoch: opts.SwapEpoch,
		BootSeq:       bootSeq,
	}
	writeBootGateState(paths, nextState)

	// Pre-boot blind MCP OAuth integrity guard under .boot-gate.lock.
	_, _ = SnapshotOrRestoreMCPOAuthTokens(paths, opts.AllowMissingMCPRestore)

	holdCapMs := opts.HoldCapMs
	if holdCapMs <= 0 {
		holdCapMs = defaultBootGateHoldCapMs
	}
	holdCap := time.Duration(holdCapMs) * time.Millisecond

	var waited time.Duration
	if waitedAny {
		waited = bootGateNowFunc().Sub(waitStart)
	}
	waitStats := BootGateWaitStats{
		CritMs:     critDur.Milliseconds(),
		LockMs:     lockDur.Milliseconds(),
		GapMs:      gapDur.Milliseconds(),
		LastPID:    prevState.LastPID,
		SwapMB:     mem.SwapUsedMB,
		VMPressure: mem.VMPressureLevel,
	}
	switch {
	case critDur >= lockDur && critDur >= gapDur && critDur > 0:
		waitStats.WaitReason = "vm_pressure_critical"
	case lockDur >= gapDur && lockDur > 0:
		waitStats.WaitReason = "lock_busy"
	case gapDur > 0:
		waitStats.WaitReason = "launch_gap"
	}

	lease := &BootGateLease{
		paths:       paths,
		lock:        lock,
		state:       nextState,
		bootSeq:     bootSeq,
		waited:      waited,
		waitStats:   waitStats,
		authReadyCh: make(chan struct{}),
		releaseCh:   make(chan struct{}),
		doneCh:      make(chan struct{}),
	}
	go lease.watch(ctx, holdCap, bootGateSettleFloor(bootSeq))
	return lease, nil
}

func (l *BootGateLease) watch(ctx context.Context, holdCap, settleFloor time.Duration) {
	authSettled := false
	defer func() {
		l.finish(authSettled)
	}()

	capTimer := time.NewTimer(holdCap)
	defer capTimer.Stop()

	select {
	case <-l.releaseCh:
		return
	case <-ctx.Done():
		return
	case <-capTimer.C:
		return
	case <-l.authReadyCh:
	}

	readyAt := bootGateNowFunc()
	lastFP := statMCPActivityFingerprint(l.paths)
	lastChangeAt := readyAt

	pollInterval := bootGateQuiescePollInterval
	if pollInterval <= 0 {
		pollInterval = defaultBootGateQuiescePoll
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-l.releaseCh:
			return
		case <-ctx.Done():
			return
		case <-capTimer.C:
			return
		case <-ticker.C:
			curFP := statMCPActivityFingerprint(l.paths)
			now := bootGateNowFunc()
			if curFP != lastFP {
				lastFP = curFP
				lastChangeAt = now
				continue
			}
			if now.Sub(readyAt) >= settleFloor && now.Sub(lastChangeAt) >= bootGateQuiesceWindow {
				authSettled = true
				return
			}
		}
	}
}

func (l *BootGateLease) finish(authSettled bool) {
	if authSettled {
		l.state.LastReadyAt = isoTime(bootGateNowFunc().UTC())
		writeBootGateState(l.paths, l.state)
	}
	_, _ = SnapshotOrRestoreMCPOAuthTokens(l.paths, false)
	if l.lock != nil {
		_ = l.lock.Close()
	}
	close(l.doneCh)
}

// NotifyAuthReady signals that child auth initialization (applyAuthResult)
// completed so the lease can finish after the settle floor and stat-only MCP
// mtime quiescence. Safe to call multiple times or on a nil/no-op lease.
func (l *BootGateLease) NotifyAuthReady() {
	if l == nil || l.noop {
		return
	}
	l.authReadyOnce.Do(func() {
		close(l.authReadyCh)
	})
}

// Release immediately releases the boot gate lock (e.g. on early child exit)
// and waits for cleanup to complete. Safe to call multiple times or on nil.
func (l *BootGateLease) Release() {
	if l == nil || l.noop {
		return
	}
	l.releaseOnce.Do(func() {
		close(l.releaseCh)
	})
	<-l.doneCh
}

// Done returns a channel closed once the underlying boot gate lock is released.
func (l *BootGateLease) Done() <-chan struct{} {
	if l == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return l.doneCh
}

// BootSeq returns the burst sequence number (1=Leader, >=2=Follower).
func (l *BootGateLease) BootSeq() int {
	if l == nil {
		return 0
	}
	return l.bootSeq
}

// Waited returns how long AcquireBootGate waited before acquiring and pacing.
func (l *BootGateLease) Waited() time.Duration {
	if l == nil {
		return 0
	}
	return l.waited
}

// WaitStats returns the breakdown of wait durations and host metrics observed
// while acquiring the boot gate.
func (l *BootGateLease) WaitStats() BootGateWaitStats {
	if l == nil {
		return BootGateWaitStats{}
	}
	return l.waitStats
}

// WaitBootGateIdle waits up to capDuration for any active boot-gate holder to
// release paths.BootGateLock so IDE hub reloads do not race cold-booting CLI
// processes. Returns nil when idle, ctx.Err() on cancellation, or
// context.DeadlineExceeded if the gate stayed busy past capDuration.
func WaitBootGateIdle(ctx context.Context, paths Paths, capDuration time.Duration) error {
	if bootGateDisabledByEnv() {
		return nil
	}
	lockPath := paths.BootGateLockPath()
	if lockPath == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if capDuration <= 0 {
		capDuration = time.Duration(defaultBootGateHoldCapMs) * time.Millisecond
	}
	if err := ensurePrivateDir(filepath.Dir(lockPath)); err != nil {
		return err
	}
	waitCtx, cancel := context.WithTimeout(ctx, capDuration)
	defer cancel()

	for {
		lock, err := tryAcquireFileLock(lockPath)
		if err == nil {
			_ = lock.Close()
			return nil
		}
		if !errors.Is(err, store.ErrLockBusy) {
			return err
		}
		if sleepErr := sleepWithContext(waitCtx, jitterDuration(bootGatePollFloor, bootGatePollMax)); sleepErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if lock, err := tryAcquireFileLock(lockPath); err == nil {
				_ = lock.Close()
				return nil
			}
			return sleepErr
		}
	}
}
