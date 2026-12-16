//go:build !windows

package app

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const childTerminalResetSeq = "\x1b[?1006l\x1b[?1003l\x1b[?1002l\x1b[?1000l\x1b[?2004l\x1b[?1049l\x1b[?7h\x1b[?25h"

type terminalSnapshot struct {
	inFD   int
	hasIn  bool
	state  *term.State
	out    io.Writer
	hasOut bool
}

func captureTerminalState(in io.Reader, out io.Writer) *terminalSnapshot {
	snap := &terminalSnapshot{out: out}
	if inFile, ok := in.(*os.File); ok {
		fd := int(inFile.Fd())
		if term.IsTerminal(fd) {
			if st, err := term.GetState(fd); err == nil {
				snap.inFD = fd
				snap.hasIn = true
				snap.state = st
			}
		}
	}
	if outFile, ok := out.(*os.File); ok && term.IsTerminal(int(outFile.Fd())) {
		snap.hasOut = true
	}
	return snap
}

func (s *terminalSnapshot) Restore(resetChildModes bool) {
	if s == nil {
		return
	}
	if s.hasIn && s.state != nil {
		_ = term.Restore(s.inFD, s.state)
	}
	if resetChildModes && s.hasOut && s.out != nil {
		_, _ = fmt.Fprint(s.out, childTerminalResetSeq)
	}
}

func enableTUIRawOutput(io.Writer) {}

func sanitizeUnixCookedTermios(t unix.Termios) unix.Termios {
	t.Oflag |= unix.OPOST | unix.ONLCR
	t.Iflag |= unix.ICRNL
	t.Lflag |= unix.ICANON | unix.ECHO | unix.ISIG
	return t
}

func ensureUnixFDNeedsCooked(fd int) {
	if !term.IsTerminal(fd) {
		return
	}
	cur, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil || cur == nil {
		return
	}
	want := sanitizeUnixCookedTermios(*cur)
	if want.Oflag != cur.Oflag || want.Iflag != cur.Iflag || want.Lflag != cur.Lflag {
		_ = unix.IoctlSetTermios(fd, ioctlSetTermios, &want)
	}
}

func ensureCookedTerminal(in io.Reader, out io.Writer) {
	doneFD := -1
	if inFile, ok := in.(*os.File); ok {
		fd := int(inFile.Fd())
		ensureUnixFDNeedsCooked(fd)
		doneFD = fd
	}
	if outFile, ok := out.(*os.File); ok {
		fd := int(outFile.Fd())
		if fd != doneFD {
			ensureUnixFDNeedsCooked(fd)
		}
	}
}

func resetChildTerminalModes(out io.Writer) {
	if outFile, ok := out.(*os.File); ok && term.IsTerminal(int(outFile.Fd())) {
		_, _ = fmt.Fprint(out, childTerminalResetSeq)
	}
}

func resetPlatformInputState() {}
