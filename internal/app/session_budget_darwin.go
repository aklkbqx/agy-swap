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

func readDarwinCompressorAndSwapMB() (compMB, swapMB int64) {
	if compBytes, err := unix.SysctlUint64("vm.compressor_bytes_used"); err == nil {
		compMB = int64(compBytes / (1024 * 1024))
	}
	if raw, err := unix.SysctlRaw("vm.swapusage"); err == nil && len(raw) >= 24 {
		// struct xsw_usage: xsu_total[0:8], xsu_avail[8:16], xsu_used[16:24]
		usedBytes := binary.LittleEndian.Uint64(raw[16:24])
		swapMB = int64(usedBytes / (1024 * 1024))
	}
	return compMB, swapMB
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
	compMB, swapMB := readDarwinCompressorAndSwapMB()
	wg.Wait()
	return evaluateLocalSessionBudget(agyCount, claudeCount, compMB, swapMB, maxSessions, maxCompMB)
}
