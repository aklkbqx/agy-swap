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

func suppressStdinEcho(_ io.Reader) func() { return func() {} }

func (r *stdinRelay) close() {}

func (r *stdinRelay) waitParked(time.Duration) {}

// startPTYChildWithRelay is not available on Windows; supervised runs keep the
// shared console and reactive clean-summary recovery only.
func startPTYChildWithRelay(_ *exec.Cmd, _ *os.File, _ io.Writer, _ *stdinRelay) (*ptyBridge, *managedChildHandle, error) {
	return nil, nil, errPTYUnsupported
}
