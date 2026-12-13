//go:build !windows

package app

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

func TestEnsureCookedTerminalRestoresOPOSTAndONLCR(t *testing.T) {
	ptmx, slave, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close() }()
	defer func() { _ = slave.Close() }()

	fd := int(slave.Fd())
	orig, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		t.Fatalf("IoctlGetTermios: %v", err)
	}

	raw := *orig
	raw.Oflag &^= unix.OPOST | unix.ONLCR
	raw.Iflag &^= unix.ICRNL
	raw.Lflag &^= unix.ICANON | unix.ECHO | unix.ISIG
	if setErr := unix.IoctlSetTermios(fd, ioctlSetTermios, &raw); setErr != nil {
		t.Fatalf("IoctlSetTermios raw: %v", setErr)
	}

	ensureCookedTerminal(slave, nil)
	restoredIn, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		t.Fatalf("IoctlGetTermios after in restore: %v", err)
	}
	if restoredIn.Oflag&(unix.OPOST|unix.ONLCR) != (unix.OPOST | unix.ONLCR) {
		t.Fatalf("expected OPOST|ONLCR restored via in, got oflag=%#x", restoredIn.Oflag)
	}
	if restoredIn.Iflag&unix.ICRNL == 0 || restoredIn.Lflag&(unix.ICANON|unix.ECHO|unix.ISIG) != (unix.ICANON|unix.ECHO|unix.ISIG) {
		t.Fatalf("expected ICRNL|ICANON|ECHO|ISIG restored via in, got iflag=%#x lflag=%#x", restoredIn.Iflag, restoredIn.Lflag)
	}

	// Also verify out-only path when in == nil.
	if setErr := unix.IoctlSetTermios(fd, ioctlSetTermios, &raw); setErr != nil {
		t.Fatalf("IoctlSetTermios raw 2: %v", setErr)
	}
	ensureCookedTerminal(nil, slave)
	restoredOut, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		t.Fatalf("IoctlGetTermios after out restore: %v", err)
	}
	if restoredOut.Oflag&(unix.OPOST|unix.ONLCR) != (unix.OPOST | unix.ONLCR) {
		t.Fatalf("expected OPOST|ONLCR restored via out, got oflag=%#x", restoredOut.Oflag)
	}
}

func TestAutoSwapUIOnRawPTYNeverEmitsBareLF(t *testing.T) {
	for _, reduced := range []bool{false, true} {
		name := "live"
		if reduced {
			name = "reduced_motion"
		}
		t.Run(name, func(t *testing.T) {
			if reduced {
				t.Setenv("AGY_SWAP_REDUCED_MOTION", "1")
			} else {
				t.Setenv("AGY_SWAP_REDUCED_MOTION", "")
			}
			t.Setenv("NO_COLOR", "")
			t.Setenv("TERM", "xterm-256color")

			ptmx, slave, err := pty.Open()
			if err != nil {
				t.Fatalf("pty.Open: %v", err)
			}

			fd := int(slave.Fd())
			orig, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
			if err != nil {
				_ = ptmx.Close()
				_ = slave.Close()
				t.Fatalf("IoctlGetTermios: %v", err)
			}
			raw := *orig
			raw.Oflag &^= unix.OPOST | unix.ONLCR
			raw.Lflag &^= unix.ECHO
			if setErr := unix.IoctlSetTermios(fd, ioctlSetTermios, &raw); setErr != nil {
				_ = ptmx.Close()
				_ = slave.Close()
				t.Fatalf("IoctlSetTermios: %v", setErr)
			}

			var captured bytes.Buffer
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = io.Copy(&captured, ptmx)
			}()

			ui := newAutoSwapTransitionUIWithLang(slave, true, "en")
			ui.Start("quota", "gemini")
			ui.UpdateWaitDetail(5*time.Minute, 10*time.Minute, "all_exhausted_wait", waitCardMeta{
				AccountEmail: "next@example.invalid",
				AccountTier:  "PRO",
				ResumeAt:     time.Now().Add(5 * time.Minute),
			})
			ui.Switched("switched", "next@example.invalid", "PRO", 88, true, 1200*time.Millisecond, handoffBriefResult{
				Markdown:        "## Summary",
				ActiveWork:      true,
				StepCount:       3,
				ActiveStepCount: 1,
				EditedFileCount: 2,
			}, "clean+checkpoint")
			ui.Skipped("circuit_open", "rapid zero-progress swaps")
			ui.Notice(runToneInfo, "Handoff preserved", "/tmp/handoff.md")

			_ = slave.Close()
			// Close ptmx after brief drain if Linux/Darwin keeps reader blocked, or rely on slave close EOF.
			select {
			case <-done:
			case <-time.After(300 * time.Millisecond):
				_ = ptmx.Close()
				<-done
			}
			_ = ptmx.Close()

			rawOut := captured.String()
			if rawOut == "" {
				t.Fatalf("expected non-empty PTY output")
			}
			if !strings.Contains(rawOut, "\r\n") {
				t.Fatalf("expected CRLF output on raw PTY, got %q", rawOut)
			}
			stripped := strings.ReplaceAll(rawOut, "\r\n", "")
			if strings.Contains(stripped, "\n") {
				t.Fatalf("PTY output contained bare LF (staircase bug): %q", rawOut)
			}
		})
	}
}
