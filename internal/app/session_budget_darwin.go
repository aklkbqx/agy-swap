//go:build darwin

package app

import (
	"context"
	"encoding/binary"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

func countExactProcessesFast(name string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "pgrep", "-ax", name).Output()
	if err != nil && len(out) == 0 {
		return 0
	}
	count := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

func probeHostMemory() HostMemorySnapshot {
	snap := HostMemorySnapshot{Supported: true}
	if memBytes, err := unix.SysctlUint64("hw.memsize"); err == nil {
		snap.TotalMemMB = int64(memBytes / (1024 * 1024))
	}
	if compBytes, err := unix.SysctlUint64("vm.compressor_bytes_used"); err == nil {
		snap.CompressorBytes = int64(compBytes)
		snap.CompressorMB = int64(compBytes / (1024 * 1024))
	}
	if raw, err := unix.SysctlRaw("vm.swapusage"); err == nil && len(raw) >= 24 {
		// struct xsw_usage: xsu_total[0:8], xsu_avail[8:16], xsu_used[16:24]
		usedBytes := binary.LittleEndian.Uint64(raw[16:24])
		snap.SwapUsedBytes = int64(usedBytes)
		snap.SwapUsedMB = int64(usedBytes / (1024 * 1024))
	}
	if level, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level"); err == nil {
		snap.VMPressureLevel = int(level)
	}
	return snap
}

func probeLocalSessionBudget(maxSessions int, maxCompMB int64) LocalSessionBudget {
	var agyCount, claudeCount int
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		agyCount = countExactProcessesFast("agy")
	}()
	go func() {
		defer wg.Done()
		claudeCount = countExactProcessesFast("claude")
	}()
	mem := probeHostMemory()
	wg.Wait()
	return evaluateLocalSessionBudgetWithMemory(agyCount, claudeCount, mem, maxSessions, maxCompMB)
}
