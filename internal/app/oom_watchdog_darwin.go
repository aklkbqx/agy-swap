//go:build darwin

package app

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func probeProcessFootprintMB(pid int) (int64, string) {
	if pid <= 0 {
		return 0, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "top", "-l", "1", "-stats", "pid,mem", "-pid", strconv.Itoa(pid)).Output(); err == nil {
		if mb, ok := parseTopMemMB(string(out), pid); ok {
			return mb, "phys_footprint"
		}
	}
	if out, err := exec.CommandContext(ctx, "ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output(); err == nil {
		if kb, convErr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); convErr == nil && kb > 0 {
			return kb / 1024, "rss_fallback"
		}
	}
	return 0, ""
}

func listBootedSimulators(ctx context.Context) ([]bootedSimulatorDevice, error) {
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(runCtx, "xcrun", "simctl", "list", "devices", "booted", "-j").Output()
	if err != nil {
		return nil, err
	}
	return parseSimctlBootedJSON(out)
}

func shutdownBootedSimulators(ctx context.Context) error {
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := exec.CommandContext(runCtx, "xcrun", "simctl", "shutdown", "all").Run()
	if exec.CommandContext(runCtx, "pgrep", "-x", "Simulator").Run() == nil {
		_ = exec.CommandContext(runCtx, "pkill", "-x", "Simulator").Run()
	}
	return err
}
