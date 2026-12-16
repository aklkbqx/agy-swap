//go:build !windows

package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var verifySupervisorProcessFunc = isSupervisorProcess

func isSupervisorProcess(pid int) bool {
	if pid <= 0 {
		return false
	}
	if pid == os.Getpid() {
		return true
	}
	if runtime.GOOS == "linux" {
		if raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil && len(raw) > 0 {
			cmd := strings.ToLower(strings.ReplaceAll(string(raw), "\x00", " "))
			return strings.Contains(cmd, "agy-swap") || strings.Contains(cmd, "agy-statusline")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return false
	}
	cmd := strings.ToLower(string(out))
	return strings.Contains(cmd, "agy-swap") || strings.Contains(cmd, "agy-statusline")
}

func newManualSwitchSignalChannel() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGUSR1)
	return ch, func() {
		signal.Stop(ch)
	}
}

func signalSupervisorManualSwitch(pid int) error {
	if pid <= 0 {
		return nil
	}
	if !verifySupervisorProcessFunc(pid) {
		return errors.New("refusing SIGUSR1: target PID does not match agy-swap supervisor")
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Signal(syscall.SIGUSR1) // best-effort wakeup; 250ms poll catches disk request otherwise
}
