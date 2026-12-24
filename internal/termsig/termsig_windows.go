// Package termsig lists the signals that ask agy-swap to shut down cleanly.
package termsig

import (
	"os"
	"syscall"
)

// Terminate returns SIGTERM, which Go also delivers when the console closes.
// Extra signals are appended.
func Terminate(extra ...os.Signal) []os.Signal {
	return append([]os.Signal{syscall.SIGTERM}, extra...)
}
