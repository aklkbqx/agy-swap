package app

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestScreenTrackerStripsANSIAcrossWrites(t *testing.T) {
	s := &screenTracker{}
	mark := s.mark()
	_, _ = s.Write([]byte("\x1b[38;5;"))
	_, _ = s.Write([]byte("12m/com\x1b]0;title\x07pa"))
	_, _ = s.Write([]byte("\x1b[0mct"))
	if got := s.since(mark); got != "/compact" {
		t.Fatalf("since = %q, want /compact", got)
	}
}

func TestScreenTrackerPromptReady(t *testing.T) {
	s := &screenTracker{}
	if s.promptReady() {
		t.Fatal("ready before any output")
	}
	_, _ = s.Write([]byte("\x1b[2K⬢ WORKING esc to cancel"))
	if s.promptReady() {
		t.Fatal("ready while the agent is working")
	}
	_, _ = s.Write([]byte("\x1b[1;1H\x1b[2K⬢ gemini-3-pro \x1b[7m \x1b[0m"))
	if !s.promptReady() {
		t.Fatal("not ready after the status bar went idle")
	}
	_, _ = s.Write([]byte("thinking... (esc to cancel)"))
	if s.promptReady() {
		t.Fatal("ready after a new turn started")
	}
}

func TestScreenTrackerTailStaysBounded(t *testing.T) {
	s := &screenTracker{}
	chunk := bytes.Repeat([]byte("x"), 4096)
	for range 64 {
		_, _ = s.Write(chunk)
	}
	if len(s.tail) > screenTailMax {
		t.Fatalf("tail = %d bytes, want <= %d", len(s.tail), screenTailMax)
	}
	mark := s.mark()
	_, _ = s.Write([]byte("echo"))
	if got := s.since(mark); got != "echo" {
		t.Fatalf("since after trim = %q", got)
	}
}

func TestPTYInputDraftTracking(t *testing.T) {
	cases := []struct {
		name  string
		input []string
		draft bool
	}{
		{"typed text", []string{"hello"}, true},
		{"submitted", []string{"hello\r"}, false},
		{"cleared with ctrl-u", []string{"hello", "\x15"}, false},
		{"interrupted with ctrl-c", []string{"hello\x03"}, false},
		{"backspaced to empty", []string{"ab", "\x7f\x7f"}, false},
		{"backspace leaves text", []string{"abc\x7f"}, true},
		{"horizontal arrow keys only", []string{"\x1b[C\x1b[D\x1bOC\x1bOD"}, false},
		{"up arrow recalls history draft", []string{"\x1b[A"}, true},
		{"down arrow recalls history draft", []string{"\x1b[B"}, true},
		{"ss3 up arrow recalls history draft", []string{"\x1bOA"}, true},
		{"ss3 down arrow recalls history draft", []string{"\x1bOB"}, true},
		{"up arrow then single backspace still has draft", []string{"\x1b[A\x7f"}, true},
		{"up arrow then enter clears draft", []string{"\x1b[A\r"}, false},
		{"up arrow then ctrl-u clears draft", []string{"\x1b[A\x15"}, false},
		{"ctrl-w deletes single word to empty", []string{"hello\x17"}, false},
		{"ctrl-w deletes one of two words leaves draft", []string{"hello world\x17"}, true},
		{"ctrl-w twice deletes two words to empty", []string{"hello world\x17\x17"}, false},
		{"ctrl-w with trailing spaces deletes word", []string{"hello   \x17"}, false},
		{"kitty ctrl-w deletes single word", []string{"hello\x1b[119;5u"}, false},
		{"ctrl-k at end of line leaves draft", []string{"hello\x0b"}, true},
		{"ctrl-a then ctrl-k kills entire line to empty", []string{"hello\x01\x0b"}, false},
		{"home then ctrl-k kills entire line to empty", []string{"hello\x1b[H\x0b"}, false},
		{"left arrows then ctrl-k leaves prefix draft", []string{"hello\x1b[D\x1b[D\x0b"}, true},
		{"kitty ctrl-a then ctrl-k clears draft", []string{"hello\x1b[97;5u\x1b[107;5u"}, false},
		{"bracketed paste split", []string{"\x1b[20", "0~some ", "text\x1b[2", "01~"}, true},
		{"paste then submit", []string{"\x1b[200~x\x1b[201~\r"}, false},
		{"kitty enter", []string{"abc\x1b[13u"}, false},
		{"kitty shift-enter adds a line", []string{"\x1b[13;2u"}, true},
		{"kitty ctrl-u", []string{"abc\x1b[117;5u"}, false},
		{"kitty printable", []string{"\x1b[97u"}, true},
		{"utf8 rune then backspace", []string{"ก", "\x7f"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dst bytes.Buffer
			in := newPTYInput(&dst)
			for _, chunk := range tc.input {
				_ = in.forwardUser([]byte(chunk))
			}
			if got := in.hasDraft(); got != tc.draft {
				t.Fatalf("hasDraft = %v, want %v", got, tc.draft)
			}
			if dst.String() != strings.Join(tc.input, "") {
				t.Fatalf("forwarded %q, want the user's bytes unchanged", dst.String())
			}
		})
	}
}

// echoTerm is a fake agy input box: it echoes what it receives to the screen
// unless mute is set, and records every byte written to it.
type echoTerm struct {
	mu     sync.Mutex
	got    bytes.Buffer
	screen *screenTracker
	mute   bool
}

func (e *echoTerm) Write(p []byte) (int, error) {
	e.mu.Lock()
	e.got.Write(p)
	mute := e.mute
	e.mu.Unlock()
	if !mute {
		_, _ = e.screen.Write(bytes.ReplaceAll(p, []byte("\x15"), nil))
	}
	return len(p), nil
}

func (e *echoTerm) written() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.got.String()
}

func newTestBridge(mute bool) (*ptyBridge, *echoTerm) {
	screen := &screenTracker{}
	term := &echoTerm{screen: screen, mute: mute}
	b := &ptyBridge{screen: screen, input: newPTYInput(term)}
	_, _ = screen.Write([]byte("⬢ ready"))
	return b, term
}

var fastInject = injectTiming{Idle: 30 * time.Millisecond, Deadline: 400 * time.Millisecond, Echo: 150 * time.Millisecond, Poll: 5 * time.Millisecond}

func TestPTYBridgeInjectTypesVerifiesAndSubmits(t *testing.T) {
	b, term := newTestBridge(false)
	if err := b.inject(context.Background(), "/compact", fastInject); err != nil {
		t.Fatalf("inject: %v", err)
	}
	if got := term.written(); got != "\x15/compact\r" {
		t.Fatalf("written = %q, want clear, text, enter", got)
	}
}

func TestPTYBridgeInjectWaitsOutUserDraft(t *testing.T) {
	b, term := newTestBridge(false)
	_ = b.input.forwardUser([]byte("half a thought"))
	err := b.inject(context.Background(), "/compact", fastInject)
	if !errors.Is(err, errInjectNotReady) {
		t.Fatalf("err = %v, want errInjectNotReady", err)
	}
	if got := term.written(); got != "half a thought" {
		t.Fatalf("written = %q, want only the user's draft", got)
	}
}

func TestPTYBridgeInjectWaitsForWorkingAgent(t *testing.T) {
	b, term := newTestBridge(false)
	_, _ = b.screen.Write([]byte("WORKING"))
	if err := b.inject(context.Background(), "/compact", fastInject); !errors.Is(err, errInjectNotReady) {
		t.Fatalf("err = %v, want errInjectNotReady", err)
	}
	if term.written() != "" {
		t.Fatalf("typed into a busy agent: %q", term.written())
	}
}

func TestPTYBridgeInjectWithoutEchoClearsAndFails(t *testing.T) {
	b, term := newTestBridge(true)
	if err := b.inject(context.Background(), "/compact", fastInject); !errors.Is(err, errInjectNoEcho) {
		t.Fatalf("err = %v, want errInjectNoEcho", err)
	}
	if got := term.written(); got != "\x15/compact\x15" {
		t.Fatalf("written = %q, want typed then cleared without enter", got)
	}
}

func TestPTYBridgeInjectWaitsForIdleAfterUserInput(t *testing.T) {
	b, term := newTestBridge(false)
	_ = b.input.forwardUser([]byte("x\r"))
	start := time.Now()
	if err := b.inject(context.Background(), "/compact", fastInject); err != nil {
		t.Fatalf("inject: %v", err)
	}
	if time.Since(start) < fastInject.Idle {
		t.Fatalf("injected %v after the user's last key, want >= %v", time.Since(start), fastInject.Idle)
	}
	if !strings.HasSuffix(term.written(), "\x15/compact\r") {
		t.Fatalf("written = %q", term.written())
	}
}

func TestPTYBridgeInjectHonoursContext(t *testing.T) {
	b, _ := newTestBridge(false)
	_, _ = b.screen.Write([]byte("WORKING"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.inject(ctx, "/compact", fastInject); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestPTYBridgeInjectOverallDeadlineBoundsEcho(t *testing.T) {
	b, term := newTestBridge(true)
	timing := injectTiming{
		Idle:     15 * time.Millisecond,
		Deadline: 80 * time.Millisecond,
		Echo:     2 * time.Second,
		Poll:     5 * time.Millisecond,
	}
	start := time.Now()
	err := b.inject(context.Background(), "/compact", timing)
	elapsed := time.Since(start)
	if !errors.Is(err, errInjectNotReady) && !errors.Is(err, errInjectNoEcho) {
		t.Fatalf("err = %v, want readiness/echo timeout error", err)
	}
	if elapsed > 350*time.Millisecond {
		t.Fatalf("inject took %v, exceeded bounded overall deadline %v", elapsed, timing.Deadline)
	}
	if got := term.written(); got != "\x15/compact\x15" {
		t.Fatalf("written = %q, want typed then cleared on overall deadline", got)
	}
}

func TestAgyPTYVersionCompatAndFallback(t *testing.T) {
	cases := []struct {
		name string
		out  string
		ok   bool
	}{
		{"exact minimum", "1.5.20\n", true},
		{"newer minor with prefix", "agy v1.6.2\n", true},
		{"older patch", "1.5.19\n", false},
		{"older minor", "1.4.0\n", false},
		{"garbage", "unknown dev build\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := checkAgyPTYVersionString(tc.out)
			if got != tc.ok {
				t.Fatalf("checkAgyPTYVersionString(%q) = %v, want %v", tc.out, got, tc.ok)
			}
		})
	}
}

func TestConfirmInjectedCommandInLog(t *testing.T) {
	dir := t.TempDir()
	logPath := dir + "/session.log"
	if err := os.WriteFile(logPath, []byte("2026-12-01 input_loop.go:104 'HandleUserInput called with text: \"/compact\"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := confirmInjectedCommandInLog(context.Background(), logPath, 0, "/compact", 200*time.Millisecond); err != nil {
		t.Fatalf("confirm exact command: %v", err)
	}

	mismatchLog := dir + "/mismatch.log"
	if err := os.WriteFile(mismatchLog, []byte("2026-12-01 input_loop.go:104 'HandleUserInput called with text: \"/ompact\"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := confirmInjectedCommandInLog(context.Background(), mismatchLog, 0, "/compact", 200*time.Millisecond); !errors.Is(err, errInjectLogMismatch) {
		t.Fatalf("mismatch err = %v, want errInjectLogMismatch", err)
	}

	missingLog := dir + "/missing.log"
	if err := os.WriteFile(missingLog, []byte("2026-12-01 idle line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := confirmInjectedCommandInLog(context.Background(), missingLog, 0, "/compact", 80*time.Millisecond); !errors.Is(err, errInjectLogMismatch) {
		t.Fatalf("timeout err = %v, want errInjectLogMismatch", err)
	}

	// Unrelated earlier/concurrent HandleUserInput line must not fail early if
	// the target command arrives before deadline.
	delayedLog := dir + "/delayed.log"
	if err := os.WriteFile(delayedLog, []byte("2026-12-01 input_loop.go:104 'HandleUserInput called with text: \"hello\"'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(40 * time.Millisecond)
		f, openErr := os.OpenFile(delayedLog, os.O_APPEND|os.O_WRONLY, 0o600)
		if openErr == nil {
			_, _ = f.WriteString("2026-12-01 input_loop.go:104 'HandleUserInput called with text: \"/compact\"'\n")
			_ = f.Close()
		}
	}()
	if err := confirmInjectedCommandInLog(context.Background(), delayedLog, 0, "/compact", 400*time.Millisecond); err != nil {
		t.Fatalf("unrelated earlier HandleUserInput caused premature failure: %v", err)
	}
}

func TestPTYBridgeInjectInterruptedNeverWipesUserInput(t *testing.T) {
	b, term := newTestBridge(true) // mute echo so inject waits for echo while user types
	timing := injectTiming{
		Idle:     15 * time.Millisecond,
		Deadline: 500 * time.Millisecond,
		Echo:     400 * time.Millisecond,
		Poll:     5 * time.Millisecond,
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- b.inject(context.Background(), "/compact", timing)
	}()
	deadline := time.Now().Add(300 * time.Millisecond)
	for !strings.Contains(term.written(), "/compact") && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if !strings.Contains(term.written(), "/compact") {
		t.Fatalf("expected inject to type /compact before user interruption, got %q", term.written())
	}
	if err := b.input.forwardUser([]byte("my prompt")); err != nil {
		t.Fatal(err)
	}
	err := <-errCh
	if !errors.Is(err, errInjectInterrupted) {
		t.Fatalf("inject err = %v, want errInjectInterrupted", err)
	}
	written := term.written()
	if strings.Count(written, "\x15") != 1 || strings.HasSuffix(written, "\x15") {
		t.Fatalf("must NEVER emit destructive Ctrl+U after user input arrived, got %q", written)
	}
	if !strings.HasSuffix(written, "my prompt") {
		t.Fatalf("user keystrokes missing or altered in %q", written)
	}
	if !b.input.hasDraft() {
		t.Fatal("user draft must remain tracked after interrupted injection")
	}
}

func TestPTYBridgeTypeAndSubmitRechecksPromptReadyUnderLock(t *testing.T) {
	b, term := newTestBridge(false)
	time.Sleep(2 * fastInject.Idle)
	// Prompt becomes busy between outer readyToType and typeAndSubmit acquiring in.mu.
	_, _ = b.screen.Write([]byte("WORKING"))
	err := b.typeAndSubmit(context.Background(), "/compact", fastInject, time.Now().Add(time.Second))
	if !errors.Is(err, errInjectRaced) {
		t.Fatalf("typeAndSubmit err = %v, want errInjectRaced", err)
	}
	if term.written() != "" {
		t.Fatalf("typeAndSubmit wrote %q into a non-ready prompt", term.written())
	}
}

func TestScreenTrackerModalAndLogTurnReadiness(t *testing.T) {
	modalCases := []struct {
		name string
		out  string
	}{
		{"permission allow once", "⬢ gemini-3-pro\nAllow once  Allow always  Deny"},
		{"case-insensitive esc to cancel", "⬢ gemini-3-pro\nConfirm action (Esc to cancel)"},
		{"select prompt", "⬢ gemini-3-pro\nEnter to select an option"},
		{"navigate menu", "⬢ gemini-3-pro\nUse arrows to navigate"},
	}
	for _, tc := range modalCases {
		t.Run(tc.name, func(t *testing.T) {
			s := &screenTracker{}
			_, _ = s.Write([]byte(tc.out))
			if s.promptReady() {
				t.Fatalf("modal output %q must not report promptReady", tc.out)
			}
		})
	}

	// Log-backed turn-idle signal blocks mid-turn modals even without known modal
	// text, and avoids false-busy on code output containing "WORKING" once the
	// log confirms Stream completed.
	dir := t.TempDir()
	logPath := dir + "/cli-swap-1-0-1.log"
	if err := os.WriteFile(logPath, []byte("I1201 10:00:00.000000 1 conv.go:1] Sending user message to conversation conv-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := newTestBridge(false)
	b.setTurnState(newLogTurnTracker(logPath, 0).state)
	time.Sleep(2 * fastInject.Idle)

	if b.readyToType(fastInject.Idle) {
		t.Fatal("readyToType must be false while session log shows an in-flight turn")
	}

	// Complete the turn in the log; code output containing "WORKING" must not
	// false-block readiness once quiet and log-idle.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("I1201 10:00:05.000000 1 conv.go:2] Stream completed for conv-1\n")
	_ = f.Close()

	_, _ = b.screen.Write([]byte("⬢ gemini-3-pro\nconst status = \"WORKING\"\n"))
	time.Sleep(2 * fastInject.Idle)
	if !b.readyToType(fastInject.Idle) {
		t.Fatal("readyToType should be true when log confirms turn idle and screen only showed code text WORKING")
	}

	// Even when log says turn idle, an explicit status-bar busy marker or modal still blocks.
	_, _ = b.screen.Write([]byte("⬢ WORKING"))
	time.Sleep(2 * fastInject.Idle)
	if b.readyToType(fastInject.Idle) {
		t.Fatal("readyToType must be false on explicit status-bar '⬢ WORKING'")
	}
	_, _ = b.screen.Write([]byte("⬢ gemini-3-pro\nAllow once"))
	time.Sleep(2 * fastInject.Idle)
	if b.readyToType(fastInject.Idle) {
		t.Fatal("readyToType must be false when a modal dialog is shown")
	}
}

func TestWindowsCleanSummaryBanner(t *testing.T) {
	var winBuf bytes.Buffer
	maybePrintWindowsCleanSummaryBanner(&winBuf, true, true, true, "windows", false)
	got := winBuf.String()
	if !strings.Contains(got, "Windows") || !strings.Contains(got, "clean-summary") {
		t.Fatalf("windows banner = %q, want clear mention of Windows and clean-summary fallback", got)
	}

	for _, tc := range []struct {
		name string
		tty  bool
		auto bool
		agy  bool
		goos string
	}{
		{"darwin", true, true, true, "darwin"},
		{"linux", true, true, true, "linux"},
		{"non-tty", false, true, true, "windows"},
		{"no-autoswap", true, false, true, "windows"},
		{"non-agy", true, true, false, "windows"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			maybePrintWindowsCleanSummaryBanner(&buf, tc.tty, tc.auto, tc.agy, tc.goos, false)
			if buf.Len() != 0 {
				t.Fatalf("unexpected banner on %s: %q", tc.name, buf.String())
			}
		})
	}
}

func TestPTYInputBoundedEscapeCarryDoesNotFreezeDraftTracking(t *testing.T) {
	t.Run("unterminated OSC/DCS exceeding cap terminates and resumes tracking", func(t *testing.T) {
		var dst bytes.Buffer
		in := newPTYInput(&dst)
		// Send an unterminated OSC sequence with payload exceeding maxEscapeStringLen.
		junk := "\x1b]0;" + strings.Repeat("a", maxEscapeStringLen+32)
		if err := in.forwardUser([]byte(junk)); err != nil {
			t.Fatal(err)
		}
		if len(in.carry) > maxEscapeStringLen {
			t.Fatalf("in.carry len = %d, exceeded maxEscapeStringLen=%d", len(in.carry), maxEscapeStringLen)
		}
		// Subsequent draft text and Enter must track normally without being frozen.
		if err := in.forwardUser([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		if !in.hasDraft() {
			t.Fatal("expected draft tracking to resume after bounded unterminated OSC")
		}
		if err := in.forwardUser([]byte("\r")); err != nil {
			t.Fatal(err)
		}
		if in.hasDraft() {
			t.Fatal("expected Enter to reset draft after bounded unterminated OSC")
		}
	})

	t.Run("short unterminated OSC/DCS before Enter still lets Enter clear draft", func(t *testing.T) {
		var dst bytes.Buffer
		in := newPTYInput(&dst)
		if err := in.forwardUser([]byte("draft")); err != nil {
			t.Fatal(err)
		}
		if !in.hasDraft() {
			t.Fatal("expected draft before unterminated DCS")
		}
		if err := in.forwardUser([]byte("\x1bPpartial")); err != nil {
			t.Fatal(err)
		}
		if err := in.forwardUser([]byte("\r")); err != nil {
			t.Fatal(err)
		}
		if in.hasDraft() {
			t.Fatal("Enter after short unterminated DCS must clear draft instead of staying frozen")
		}
		if len(in.carry) != 0 {
			t.Fatalf("expected carry cleared after Enter recovery, got %d bytes", len(in.carry))
		}
	})
}

func TestPTYInputSlashAutocompleteEnterKeepsDraftUntilSubmitted(t *testing.T) {
	cases := []struct {
		name      string
		chunks    []string
		wantDraft bool
	}{
		{"partial /com + first enter selects from menu without clearing draft", []string{"/com\r"}, true},
		{"partial /com + kitty enter selects from menu without clearing draft", []string{"/com\x1b[13u"}, true},
		{"partial /com + first enter + second enter submits and clears draft", []string{"/com\r", "\r"}, false},
		{"slash + down arrow + first enter selects menu item without clearing draft", []string{"/\x1b[B\r"}, true},
		{"slash + down arrow + first enter + second enter clears draft", []string{"/\x1b[B\r", "\r"}, false},
		{"partial /com + tab + enter keeps draft until second enter", []string{"/com\t\r"}, true},
		{"partial /com + first enter + ctrl-u clears draft", []string{"/com\r", "\x15"}, false},
		{"partial /com + first enter + ctrl-c clears draft", []string{"/com\r", "\x03"}, false},
		{"non-slash text + enter still clears immediately", []string{"hello\r"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dst bytes.Buffer
			in := newPTYInput(&dst)
			for _, chunk := range tc.chunks {
				if err := in.forwardUser([]byte(chunk)); err != nil {
					t.Fatal(err)
				}
			}
			if got := in.hasDraft(); got != tc.wantDraft {
				t.Fatalf("hasDraft() = %v, want %v (chunks=%q)", got, tc.wantDraft, tc.chunks)
			}
		})
	}

	t.Run("submitting /compact records manual compact timestamp", func(t *testing.T) {
		var dst bytes.Buffer
		in := newPTYInput(&dst)
		before := time.Now().UnixNano()
		_ = in.forwardUser([]byte("/compact\r"))
		if !in.manualCompactSince(before - 1) {
			t.Fatal("expected direct /compact + Enter to record manualCompactSince")
		}

		in2 := newPTYInput(&dst)
		before2 := time.Now().UnixNano()
		_ = in2.forwardUser([]byte("/com\r"))
		if in2.manualCompactSince(before2 - 1) {
			t.Fatal("first Enter selecting /compact from autocomplete must not mark submitted yet")
		}
		_ = in2.forwardUser([]byte("\r"))
		if !in2.manualCompactSince(before2 - 1) {
			t.Fatal("second Enter submitting selected /compact must record manualCompactSince")
		}
	})
}

func TestScreenTrackerStructuredQuotaBannerFallback(t *testing.T) {
	t.Run("structured agy quota banner with Resets in and Error ID triggers once", func(t *testing.T) {
		s := &screenTracker{}
		_, _ = s.Write([]byte("⬢ Gemini 4 Neon\n⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 1h33m45s.\nError ID: e23a6c0a-1111-2222-3333-444455556651\n"))
		info, raw, ok := s.scanQuotaBanner()
		if !ok {
			t.Fatal("expected structured quota banner to match")
		}
		if info.Class != agyErrClassQuota || info.Family != "gemini" {
			t.Fatalf("info = %+v, want quota/gemini (raw=%q)", info, raw)
		}
		wantDur := time.Hour + 33*time.Minute + 45*time.Second
		if info.ResetIn != wantDur {
			t.Fatalf("ResetIn = %v, want %v", info.ResetIn, wantDur)
		}
		// Scanning again without new output must NOT re-fire the same banner.
		if _, _, again := s.scanQuotaBanner(); again {
			t.Fatal("same banner must not trigger twice")
		}
	})

	t.Run("short capacity reset banner (<=5m) stays rate_limit and is not misclassified as quota", func(t *testing.T) {
		s := &screenTracker{}
		_, _ = s.Write([]byte("⚠ You have exhausted your capacity on this model. Your quota will reset after 0m42s.\nError ID: abcdef12-3456-7890-abcd-ef1234567890\n"))
		info, _, ok := s.scanQuotaBanner()
		if !ok {
			t.Fatal("expected structured short capacity banner to match scanQuotaBanner")
		}
		if info.Class != agyErrClassRateLimit {
			t.Fatalf("short capacity banner classified as %+v, want rate_limit (non-swappable)", info)
		}
		if info.Class.canSwap() {
			t.Fatalf("short capacity banner must not be swappable: %+v", info)
		}
	})

	t.Run(">7d reset duration banner (7d 1h / 14d) classifies as quota and swappable", func(t *testing.T) {
		for _, tc := range []struct {
			banner string
			want   time.Duration
		}{
			{
				banner: "⚠ RESOURCE_EXHAUSTED. Resets in 7d 1h.\nError ID: abcdef12-3456-7890-abcd-ef1234567891\n",
				want:   (7*24 + 1) * time.Hour,
			},
			{
				banner: "⚠ RESOURCE_EXHAUSTED. Resets in 14d.\nError ID: abcdef12-3456-7890-abcd-ef1234567892\n",
				want:   14 * 24 * time.Hour,
			},
		} {
			s := &screenTracker{}
			_, _ = s.Write([]byte(tc.banner))
			info, _, ok := s.scanQuotaBanner()
			if !ok {
				t.Fatalf("expected >7d banner to match: %q", tc.banner)
			}
			if info.Class != agyErrClassQuota || !info.Class.canSwap() || info.ResetIn != tc.want {
				t.Fatalf("banner %q -> %+v, want quota swappable ResetIn=%v", tc.banner, info, tc.want)
			}
		}
	})

	t.Run("structured third-party quota banner with Error ID only still triggers", func(t *testing.T) {
		s := &screenTracker{}
		_, _ = s.Write([]byte("\x1b[33m⚠ Third-party quota reached. Please switch to Gemini models.\x1b[0m\nError ID: abcdef12-3456-7890-abcd-ef1234567890\n"))
		info, _, ok := s.scanQuotaBanner()
		if !ok {
			t.Fatal("expected third-party quota banner with Error ID to match")
		}
		if info.Class != agyErrClassQuota || info.Family != "claude" {
			t.Fatalf("info = %+v, want quota/claude", info)
		}
	})

	t.Run("model prose quoting quota text never false-triggers", func(t *testing.T) {
		proseCases := []string{
			"The user reported seeing Individual quota reached. Resets in 1h30m.\n",
			"> ⚠ Individual quota reached. Resets in 1h30m.\n> Error ID: e23a6c0a-1111-2222-3333-444455556651\n",
			"- ⚠ Individual quota reached. Resets in 1h30m.\n",
			"`⚠ Individual quota reached. Resets in 1h30m.` Error ID: abcdef123456\n",
			"\"⚠ Individual quota reached. Resets in 1h30m. Error ID: abcdef123456\"\n",
			"⚠ Individual quota reached without any reset duration or error id.\n",
		}
		for _, prose := range proseCases {
			s := &screenTracker{}
			_, _ = s.Write([]byte(prose))
			if info, _, ok := s.scanQuotaBanner(); ok {
				t.Fatalf("prose falsely triggered quota banner: %q -> %+v", prose, info)
			}
		}
	})
}

func TestMaybeTriggerPTYQuotaBannerActiveModelFamilyAndGuards(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	b := &ptyBridge{
		screen: &screenTracker{now: func() time.Time { return now }},
	}
	model := &sessionModel{}
	model.set("Gemini 4 Neon", "gemini")
	guardCache := newReactiveGuardCache()
	stop := make(chan struct{})
	close(stop)

	var assessCalls atomic.Int32
	var gotInfo agyErrorInfo
	assess := func(_ context.Context, info agyErrorInfo, _, _ string) reactiveSwapDecision {
		assessCalls.Add(1)
		gotInfo = info
		return reactiveSwapDecision{Feasible: true}
	}

	// Short 42s capacity banner must NOT call assess or trigger recovery.
	trigShort := &childTrigger{}
	_, _ = b.screen.Write([]byte("⚠ You have exhausted your capacity on this model. Your quota will reset after 0m42s.\nError ID: abc11111-1111-1111-1111-111111111111\n"))
	if a.maybeTriggerPTYQuotaBanner(context.Background(), stop, nil, nil, b, model, trigShort, guardCache, nil, assess, managedLaunch{}, managedRunOpts{}, now) {
		t.Fatal("short 42s capacity banner must not trigger PTY recovery")
	}
	if assessCalls.Load() != 0 || trigShort.snapshot().Class != agyErrClassNone {
		t.Fatalf("short capacity banner triggered assess=%d trig=%+v", assessCalls.Load(), trigShort.snapshot())
	}

	// Cross-family third-party quota banner while Gemini 4 Neon is active must propagate ActiveModelFamily="gemini".
	trigCross := &childTrigger{}
	_, _ = b.screen.Write([]byte("⚠ Third-party quota reached. Please switch to Gemini models.\nError ID: abc22222-2222-2222-2222-222222222222\n"))
	if !a.maybeTriggerPTYQuotaBanner(context.Background(), stop, nil, nil, b, model, trigCross, guardCache, nil, assess, managedLaunch{}, managedRunOpts{}, now.Add(time.Minute)) {
		t.Fatal("expected third-party quota banner to trigger PTY recovery")
	}
	if gotInfo.ActiveModelFamily != "gemini" || gotInfo.Family != "claude" {
		t.Fatalf("assess received info=%+v, want ActiveModelFamily=gemini Family=claude", gotInfo)
	}
	snap := trigCross.snapshot()
	if snap.Class != agyErrClassQuota || snap.Family != "claude" || snap.ActiveModelFamily != "gemini" {
		t.Fatalf("trigger outcome = %+v, want quota/claude ActiveModelFamily=gemini", snap)
	}
}

func TestScreenTrackerANSIStringBoundedAndAborted(t *testing.T) {
	t.Run("unterminated OSC over 4096 bytes exits ansiString", func(t *testing.T) {
		s := &screenTracker{}
		_, _ = s.Write([]byte("\x1b]0;" + strings.Repeat("a", 5000)))
		_, _ = s.Write([]byte("\x1b[1;1H⬢ ready \x1b[7m \x1b[0m"))
		if !s.promptReady() {
			t.Fatal("screenTracker stayed wedged in ansiString after oversized unterminated OSC")
		}
	})

	t.Run("CAN byte aborts ansiString", func(t *testing.T) {
		s := &screenTracker{}
		_, _ = s.Write([]byte("\x1b]0;unterminated\x18⬢ ready \x1b[7m \x1b[0m"))
		if !s.promptReady() {
			t.Fatal("CAN (0x18) did not abort ansiString")
		}
	})
}

func TestPTYInputTrailingEscapeDoesNotSwallowLaterEnter(t *testing.T) {
	var dst bytes.Buffer
	in := newPTYInput(&dst)
	now := time.Unix(1_700_000_000, 0)
	in.nowFn = func() time.Time { return now }

	_ = in.forwardUser([]byte("a\x1b"))
	if !in.hasDraft() {
		t.Fatal("expected draft after typing a")
	}
	now = now.Add(100 * time.Millisecond)
	_ = in.forwardUser([]byte("\r"))
	if in.hasDraft() {
		t.Fatal("stale trailing Escape swallowed later Enter and kept draft active")
	}
}

func TestPTYBridgeTypeAndSubmitDoesNotHoldInputMuAcrossTurnStateIO(t *testing.T) {
	s := &screenTracker{now: func() time.Time { return time.Now() }}
	term := &echoTerm{screen: s}
	_, _ = s.Write([]byte("⬢ ready"))
	in := newPTYInput(term)
	b := &ptyBridge{screen: s, input: in}

	var muLockedDuringTurnState atomic.Bool
	b.setTurnState(func() ptyTurnState {
		if !in.mu.TryLock() {
			muLockedDuringTurnState.Store(true)
		} else {
			in.mu.Unlock()
		}
		return ptyTurnIdle
	})

	timing := injectTiming{Idle: 0, Deadline: time.Second, Echo: time.Second, Poll: 5 * time.Millisecond}
	if err := b.typeAndSubmit(context.Background(), "/compact", timing, time.Now().Add(time.Second)); err != nil {
		t.Fatalf("typeAndSubmit: %v", err)
	}
	if muLockedDuringTurnState.Load() {
		t.Fatal("typeAndSubmit held input.mu across turnState disk I/O callback")
	}
}
