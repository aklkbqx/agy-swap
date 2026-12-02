//go:build windows

package app

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"time"
)

var errPTYUnsupported = errors.New("pty bridge is not supported on this platform")

type stdinRelay struct{}

func newSessionStdinRelay(_ io.Reader) *stdinRelay { return nil }

func (r *stdinRelay) close() {}

func (r *stdinRelay) waitParked(time.Duration) {}

// startPTYChild is not available on Windows; supervised runs keep the shared
// console and reactive clean-summary recovery only.
func startPTYChild(cmd *exec.Cmd, stdin *os.File, out io.Writer) (*ptyBridge, *managedChildHandle, error) {
	return startPTYChildWithRelay(cmd, stdin, out, nil)
}

func startPTYChildWithRelay(_ *exec.Cmd, _ *os.File, _ io.Writer, _ *stdinRelay) (*ptyBridge, *managedChildHandle, error) {
	return nil, nil, errPTYUnsupported
}
