//go:build darwin

package app

import (
	"context"
	"os/exec"
	"strconv"
	"time"
)

func probeProcessFootprintMB(pid int) (int64, string) {
	return probeProcessFootprintWithRunners(
		context.Background(),
		pid,
		func(ctx context.Context, p int) ([]byte, error) {
			return exec.CommandContext(ctx, "top", "-l", "1", "-stats", "pid,mem", "-pid", strconv.Itoa(p)).Output()
		},
		func(ctx context.Context, p int) ([]byte, error) {
			return exec.CommandContext(ctx, "ps", "-o", "rss=", "-p", strconv.Itoa(p)).Output()
		},
	)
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
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := exec.CommandContext(runCtx, "xcrun", "simctl", "shutdown", "all").Run()
	cancel()
	if ctx.Err() != nil {
		return err
	}
	cleanupCtx, cleanupCancel := context.WithTimeout(ctx, 2*time.Second)
	defer cleanupCancel()
	if exec.CommandContext(cleanupCtx, "pgrep", "-x", "Simulator").Run() == nil {
		_ = exec.CommandContext(cleanupCtx, "pkill", "-x", "Simulator").Run()
	}
	return err
}
