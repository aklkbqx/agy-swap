//go:build !windows

package app

import (
	"os"
	"os/signal"
	"syscall"
)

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
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Signal(syscall.SIGUSR1) // best-effort wakeup; 250ms poll catches disk request otherwise
}
