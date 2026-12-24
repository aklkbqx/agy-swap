//go:build darwin || linux

package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	leaveAltScreenSeq = "\x1b[?1049l"
	resumeHintText    = "agy --conversation=11111111-2222-3333-4444-555555555555"
)

// attachTestTerminal points the application at a pseudo-terminal, as in a real
// terminal window, and returns everything written to it.
func attachTestTerminal(t *testing.T, a *Application) *ptyTestOut {
	t.Helper()
	master, slave := openPTY(t)
	screen := &ptyTestOut{}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			_, _ = screen.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = slave.Close()
		_ = master.Close()
		select {
		case <-drained:
		case <-time.After(time.Second):
		}
	})
	a.In, a.Out, a.Err = slave, slave, slave
	return screen
}

// settledOutput waits for a marker written after the run, so every byte the
// run produced has been read back.
func settledOutput(t *testing.T, a *Application, screen *ptyTestOut) string {
	t.Helper()
	const marker = "<<run-finished>>"
	if _, err := a.Out.Write([]byte(marker)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "terminal output", 5*time.Second, func() bool { return strings.Contains(screen.String(), marker) })
	return strings.TrimSuffix(screen.String(), marker)
}

// agy enters and leaves the alternate screen while starting, then runs on the
// normal screen and prints how to resume when it exits. Leaving the alternate
// screen again after that moves the cursor above the hint, and the next shell
// prompt erases it.
func TestRunLeavesAltScreenOnlyWhenNeeded(t *testing.T) {
	const startup = `printf '\033[?1049h\033[?1049l'; `
	const hint = `printf 'Resume with -c (or command below):\r\n` + resumeHintText + `\r\n'; `
	const stuck = `printf '\033[?1049h` + resumeHintText + `'; `
	for _, tc := range []struct {
		name     string
		body     string
		autoSwap bool // supervised agy runs on the bridge, so its screen state is known
		wantCode int
		want     int
	}{
		{"known on the normal screen", startup + hint + "exit 0", true, 0, 0},
		{"known on the normal screen after a crash", startup + hint + "exit 3", true, 3, 0},
		{"known stuck in the alternate screen", stuck + "exit 0", true, 0, 1},
		{"unknown after a clean exit", startup + hint + "exit 0", false, 0, 0},
		{"unknown after a crash", stuck + "exit 3", false, 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AGY_SWAP_SESSION_GUARD", "0")
			a, _, _ := newPhaseTestApp(t)
			a.stdinTTY, a.stdoutTTY = true, true
			now := time.Now().UTC()
			accs := NewAccounts()
			accs.Set("a@example.invalid", seedFamilyQuotaAccount("a@example.invalid", "g1-ultra-tier", "Google AI Ultra", 90, 90, now))
			if err := a.store.Save(accs); err != nil {
				t.Fatal(err)
			}
			_ = a.credentials.ApplyWithoutReload(context.Background(), getString(accs.ByEmail["a@example.invalid"], "token_data"), "a@example.invalid")
			fakeAgy := filepath.Join(t.TempDir(), "agy")
			script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 1.6.4; exit 0; fi\n" + tc.body + "\n"
			if err := os.WriteFile(fakeAgy, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			settings, _ := a.loadSettings()
			settings.AutoSwap.Enabled = tc.autoSwap
			settings.AutoSwap.Mode = "turn-boundary"
			settings.Targets["agy"] = TargetConfig{Command: fakeAgy, Enabled: true}
			if err := a.store.SaveSettings(settings); err != nil {
				t.Fatal(err)
			}
			screen := attachTestTerminal(t, a)

			code := a.Run(context.Background(), []string{"run", "now"})
			got := settledOutput(t, a, screen)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d; output %q", code, tc.wantCode, got)
			}
			_, after, found := strings.Cut(got, resumeHintText)
			if !found {
				t.Fatalf("agy output missing: %q", got)
			}
			if n := strings.Count(after, leaveAltScreenSeq); n != tc.want {
				t.Fatalf("left the alternate screen %d times after agy exited, want %d; output %q", n, tc.want, after)
			}
			for _, mode := range []string{"\x1b[?1006l", "\x1b[?1003l", "\x1b[?1002l", "\x1b[?1000l", "\x1b[?2004l", "\x1b[?7h", "\x1b[?25h"} {
				if !strings.Contains(after, mode) {
					t.Errorf("missing terminal reset %q after agy exited: %q", mode, after)
				}
			}
		})
	}
}

func TestRunRelaunchLeavesAltScreenOnceForTheStoppedSession(t *testing.T) {
	line := `E1130 13:13:33.581824 1 errorreport.go:282] failed to construct executor: unknown model key MODEL_PLACEHOLDER_M535: model not found`
	t.Setenv("AGY_SWAP_SESSION_GUARD", "0")
	var app *Application
	var screen *ptyTestOut
	code, launches, _ := recoveryRunHarnessSeeded(t, line, "a", func(a *Application) {
		app, screen = a, attachTestTerminal(t, a)
	}, nil, "-p", "continue work")
	got := settledOutput(t, app, screen)
	if code != 0 || len(launches) != 2 {
		t.Fatalf("code = %d, launches = %q, want a clean second launch; output %q", code, launches, got)
	}
	before, after, found := strings.Cut(got, "CONTINUED")
	if !found {
		t.Fatalf("second launch output missing: %q", got)
	}
	if n := strings.Count(before, leaveAltScreenSeq); n != 1 {
		t.Fatalf("left the alternate screen %d times before the relaunch, want 1; output %q", n, before)
	}
	if n := strings.Count(after, leaveAltScreenSeq); n != 0 {
		t.Fatalf("left the alternate screen %d times after the clean relaunch, want 0; output %q", n, after)
	}
}
