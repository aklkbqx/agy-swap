//go:build !darwin

package app

import (
	"context"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func probeProcessFootprintMB(pid int) (int64, string) {
	if pid <= 0 || runtime.GOOS == "windows" {
		return 0, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output(); err == nil {
		if kb, convErr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); convErr == nil && kb > 0 {
			return kb / 1024, "rss_fallback"
		}
	}
	return 0, ""
}

func listBootedSimulators(_ context.Context) ([]bootedSimulatorDevice, error) {
	return nil, nil
}

func shutdownBootedSimulators(_ context.Context) error {
	return nil
}
