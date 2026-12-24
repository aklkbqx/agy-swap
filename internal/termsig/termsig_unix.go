//go:build !windows

// Package termsig lists the signals that ask agy-swap to shut down cleanly.
package termsig

import (
	"os"
	"os/signal"
	"syscall"
)

// hangupIgnored is read once at startup, before any signal.Notify call can
// replace the inherited disposition (as set by nohup).
var hangupIgnored = signal.Ignored(syscall.SIGHUP)

// Terminate returns SIGTERM, plus SIGHUP (the terminal closed) unless the
// process was started with SIGHUP ignored. Extra signals are appended.
func Terminate(extra ...os.Signal) []os.Signal {
	sigs := []os.Signal{syscall.SIGTERM}
	if !hangupIgnored {
		sigs = append(sigs, syscall.SIGHUP)
	}
	return append(sigs, extra...)
}
