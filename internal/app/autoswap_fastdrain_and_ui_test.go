package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAutoSwapHelperProcess(t *testing.T) {
	mode := os.Getenv("AGY_SWAP_TEST_HELPER")
	if mode == "" {
		return
	}
	logPath, _ := hasLogFileFlag(os.Args[1:])
	appendLog := func(line string) {
		if logPath == "" {
			return
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, os.Interrupt)

	appendLog("E1128 19:57:05.000000 1 errorreport.go:282] agent executor error: transport error (ResourceExhausted, HTTP 429): Individual quota reached.: RESOURCE_EXHAUSTED")

	go func() {
		handled := false
		for range sigCh {
			if handled {
				continue
			}
			handled = true
			switch mode {
			case "flush-hang":
				appendLog("I1128 19:57:05.100000 1 manager.go:1008] CLI store manager shutting down")
				appendLog("I1128 19:57:05.101000 1 conversation_manager.go:1219] Stopping conversation stream")
			case "store-then-stream":
				appendLog("I1128 19:57:05.100000 1 manager.go:1008] CLI store manager shutting down")
				time.Sleep(160 * time.Millisecond)
				appendLog("I1128 19:57:05.260000 1 conversation_manager.go:1219] Stopping conversation stream")
			}
			// Intentionally keep sleeping/hanging until SIGKILL arrives.
		}
	}()

	time.Sleep(10 * time.Second)
	os.Exit(0)
}

func TestAutoSwapFastDrainEscalatesAfterFlushMarker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGTERM escalation test")
	}
	origPoll := autoSwapPollInterval
	origSettle := autoSwapSettleDelay
	origGrace := autoSwapFlushGrace
	origCap := autoSwapDrainHardCap
	defer func() {
		autoSwapPollInterval = origPoll
		autoSwapSettleDelay = origSettle
		autoSwapFlushGrace = origGrace
		autoSwapDrainHardCap = origCap
	}()
	autoSwapPollInterval = 20 * time.Millisecond
	autoSwapSettleDelay = 20 * time.Millisecond
	autoSwapFlushGrace = 50 * time.Millisecond
	autoSwapDrainHardCap = 2 * time.Second

	t.Setenv("AGY_SWAP_TEST_HELPER", "flush-hang")
	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY = true
	a.stdoutTTY = true
	logPath := filepath.Join(t.TempDir(), "cli-swap-test-flush.log")

	start := time.Now()
	outcome := a.runManagedChild(
		context.Background(),
		os.Args[0],
		[]string{"-test.run=^TestAutoSwapHelperProcess$", "--", "--log-file", logPath},
		true,
		start,
		"user@example.invalid",
		logPath,
	)
	elapsed := time.Since(start)
	if outcome.Trigger != "quota" {
		t.Fatalf("expected Trigger=quota, got %+v", outcome)
	}
	if elapsed >= 1200*time.Millisecond {
		t.Fatalf("expected fast-drain after flush marker (<1.2s, before 2s hard cap), took %v", elapsed)
	}
}

func TestHasChildFlushMarkerRequiresStreamStop(t *testing.T) {
	if hasChildFlushMarker("I1128 19:57:05.100000 1 manager.go:1008] CLI store manager shutting down") {
		t.Fatal("store manager shutdown alone must not trigger SIGKILL grace before conversation stream stops")
	}
	if !hasChildFlushMarker("I1128 19:57:05.260000 1 conversation_manager.go:1219] Stopping conversation stream") {
		t.Fatal("Stopping conversation stream must be recognized as child flush marker")
	}
}

func TestAutoSwapFastDrainWaitsForStreamStopNotStoreShutdownOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGTERM escalation test")
	}
	origPoll := autoSwapPollInterval
	origSettle := autoSwapSettleDelay
	origGrace := autoSwapFlushGrace
	origCap := autoSwapDrainHardCap
	defer func() {
		autoSwapPollInterval = origPoll
		autoSwapSettleDelay = origSettle
		autoSwapFlushGrace = origGrace
		autoSwapDrainHardCap = origCap
	}()
	autoSwapPollInterval = 15 * time.Millisecond
	autoSwapSettleDelay = 15 * time.Millisecond
	autoSwapFlushGrace = 40 * time.Millisecond
	autoSwapDrainHardCap = 2 * time.Second

	t.Setenv("AGY_SWAP_TEST_HELPER", "store-then-stream")
	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY = true
	a.stdoutTTY = true
	logPath := filepath.Join(t.TempDir(), "cli-swap-test-store-then-stream.log")

	start := time.Now()
	outcome := a.runManagedChild(
		context.Background(),
		os.Args[0],
		[]string{"-test.run=^TestAutoSwapHelperProcess$", "--", "--log-file", logPath},
		true,
		start,
		"user@example.invalid",
		logPath,
	)
	elapsed := time.Since(start)
	if outcome.Trigger != "quota" {
		t.Fatalf("expected Trigger=quota, got %+v", outcome)
	}
	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read helper log %q: %v", logPath, err)
	}
	if !strings.Contains(string(rawLog), "Stopping conversation stream") {
		t.Fatalf("expected child to finish Stopping conversation stream before SIGKILL (elapsed=%v):\n%s", elapsed, string(rawLog))
	}
	if elapsed < 150*time.Millisecond || elapsed >= 1200*time.Millisecond {
		t.Fatalf("expected drain to wait for stream stop (>=150ms) and escalate before 2s cap (<1.2s), took %v", elapsed)
	}
}

func TestAutoSwapFastDrainHardCapWhenChildIgnoresTerm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGTERM hard-cap test")
	}
	origPoll := autoSwapPollInterval
	origSettle := autoSwapSettleDelay
	origGrace := autoSwapFlushGrace
	origCap := autoSwapDrainHardCap
	defer func() {
		autoSwapPollInterval = origPoll
		autoSwapSettleDelay = origSettle
		autoSwapFlushGrace = origGrace
		autoSwapDrainHardCap = origCap
	}()
	autoSwapPollInterval = 20 * time.Millisecond
	autoSwapSettleDelay = 20 * time.Millisecond
	autoSwapFlushGrace = 50 * time.Millisecond
	autoSwapDrainHardCap = 300 * time.Millisecond

	t.Setenv("AGY_SWAP_TEST_HELPER", "ignore-term")
	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY = true
	a.stdoutTTY = true
	logPath := filepath.Join(t.TempDir(), "cli-swap-test-hang.log")

	start := time.Now()
	outcome := a.runManagedChild(
		context.Background(),
		os.Args[0],
		[]string{"-test.run=^TestAutoSwapHelperProcess$", "--", "--log-file", logPath},
		true,
		start,
		"user@example.invalid",
		logPath,
	)
	elapsed := time.Since(start)
	if outcome.Trigger != "quota" {
		t.Fatalf("expected Trigger=quota, got %+v", outcome)
	}
	if elapsed >= 1500*time.Millisecond {
		t.Fatalf("expected hard-cap SIGKILL termination (<1.5s), took %v", elapsed)
	}
}

func TestAutoSwapOperatorStripRespectsNoColorAndReducedMotion(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	colored := formatAutoSwapBanner("quota", "gemini", true)
	if !strings.Contains(colored, "┃") || !strings.Contains(colored, "\x1b[") {
		t.Fatalf("expected Antigravity operator bar ┃ and ANSI colors, got %q", colored)
	}

	t.Setenv("NO_COLOR", "1")
	plain := formatAutoSwapBanner("quota", "gemini", false)
	if !strings.Contains(plain, "|") || strings.Contains(plain, "\x1b[") {
		t.Fatalf("expected ASCII | and zero ANSI escapes under NO_COLOR, got %q", plain)
	}

	t.Setenv("AGY_SWAP_REDUCED_MOTION", "1")
	var buf bytes.Buffer
	ui := newAutoSwapTransitionUI(&buf, false)
	ui.Start("quota", "gemini")
	ui.UpdateWait(2*time.Minute, "dwell_wait")
	ui.UpdateWait(90*time.Second, "dwell_wait")
	out := buf.String()
	if strings.Contains(out, "\r") {
		t.Fatalf("reduced-motion mode must not emit \\r overwrite sequences: %q", out)
	}
	if !strings.Contains(out, "waiting") {
		t.Fatalf("wait output must contain waiting text: %q", out)
	}

	if got := autoSwapReasonLabel(string(agyErrClassTOS)); !strings.Contains(strings.ToLower(got), "terms of service") {
		t.Fatalf("TOS reason label = %q", got)
	}
	if got := autoSwapReasonLabel(string(agyErrClassVerify)); !strings.Contains(strings.ToLower(got), "verification") {
		t.Fatalf("Verify reason label = %q", got)
	}
	fb := renderResumeFallbackNotice("b@example.invalid", "HTTP 400 INVALID_ARGUMENT", handoffBriefResult{Markdown: "brief"}, false)
	if !strings.Contains(fb, "clean fallback") || !strings.Contains(fb, "b@example.invalid") || !strings.Contains(fb, "HTTP 400 INVALID_ARGUMENT") {
		t.Fatalf("unexpected resume fallback UI notice: %q", fb)
	}
}

func TestPruneOldCLISwapLogsKeepsActiveAndRecent(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	oldTime := now.Add(-48 * time.Hour)

	activeLog := filepath.Join(dir, fmt.Sprintf("cli-swap-%d-0-1.log", os.Getpid()))
	if err := os.WriteFile(activeLog, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(activeLog, oldTime, oldTime)

	recentDead := filepath.Join(dir, "cli-swap-999999-0-100.log")
	if err := os.WriteFile(recentDead, []byte("recent"), 0o600); err != nil {
		t.Fatal(err)
	}

	var oldDead []string
	for i := 0; i < 6; i++ {
		p := filepath.Join(dir, fmt.Sprintf("cli-swap-999998-%d-%d.log", i, 100+i))
		if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, oldTime, oldTime)
		oldDead = append(oldDead, p)
	}

	pruneOldCLISwapLogs(dir, 3, 24*time.Hour)

	if _, err := os.Stat(activeLog); err != nil {
		t.Fatalf("active PID log must never be pruned: %v", err)
	}
	if _, err := os.Stat(recentDead); err != nil {
		t.Fatalf("recent dead log within keep budget must be preserved: %v", err)
	}
	for _, p := range oldDead {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expired dead log %q should have been pruned", p)
		}
	}
}

func TestParseAutoSwapSessionsFromProcessSnapshot(t *testing.T) {
	psLines := strings.Join([]string{
		"  100     1 ttys010  Sat Nov 28 20:00:00 2026     /Users/demo/.local/bin/agy-swap run --auto-swap -- --dangerously-skip-permissions -c",
		"  101   100 ttys010  Sat Nov 28 20:10:00 2026     /Users/demo/.local/libexec/agy --log-file /tmp/cli-swap-100-2-1795870000.log --dangerously-skip-permissions -i Read brief",
		"  200     1 ttys020  Sat Nov 28 20:15:00 2026     /Users/demo/.local/libexec/agy -c",
		"  300     1 ttys030  Sat Nov 28 20:20:00 2026     /Users/demo/.local/libexec/agy --hub",
	}, "\n")
	sessions := parseSupervisedSessions(psLines, map[int]string{
		101: "/work/projects/agy-swap",
		200: "/work/projects/design",
		300: "/work/projects/ide",
	})
	if len(sessions) != 3 {
		t.Fatalf("expected 3 sessions (supervised, unsupervised, hub), got %d: %+v", len(sessions), sessions)
	}
	byPID := map[int]SupervisedSession{}
	for _, s := range sessions {
		byPID[s.PID] = s
	}
	s101 := byPID[101]
	if !s101.AutoSwap || s101.SupervisorPID != 100 || s101.SwapCount != 2 || s101.Project != "agy-swap" || s101.TTY != "ttys010" || !strings.HasSuffix(s101.SupervisorBin, "/agy-swap") {
		t.Fatalf("unexpected supervised session parse: %+v", s101)
	}
	s200 := byPID[200]
	if s200.AutoSwap || s200.Project != "design" {
		t.Fatalf("expected unsupervised session 200, got %+v", s200)
	}
	s300 := byPID[300]
	if !s300.IsHub || s300.AutoSwap {
		t.Fatalf("expected hub session 300, got %+v", s300)
	}

	table := renderAutoSwapSessionsTable(sessions, false)
	if !strings.Contains(table, "agy-swap") || !strings.Contains(table, "AUTO") || !strings.Contains(table, "MANUAL") {
		t.Fatalf("unexpected rendered sessions table:\n%s", table)
	}

	a, out, errOut := newPhaseTestApp(t)
	if code := a.cmdAutoSwapSessions(extendedOptions{JSON: true}); code != 0 {
		t.Fatalf("cmdAutoSwapSessions --json failed: code=%d err=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"sessions"`) || !strings.Contains(out.String(), `"auto_count"`) {
		t.Fatalf("unexpected cmdAutoSwapSessions JSON output: %s", out.String())
	}
}

func TestSettingsAutoSwapV2Bounds(t *testing.T) {
	def := defaultSettings()
	if def.AutoSwap.HandoffMaxBytes != 49152 {
		t.Fatalf("default HandoffMaxBytes = %d, want 49152", def.AutoSwap.HandoffMaxBytes)
	}
	if def.AutoSwap.MaxWaitSeconds != 21600 {
		t.Fatalf("default MaxWaitSeconds = %d, want 21600", def.AutoSwap.MaxWaitSeconds)
	}

	s := def
	s.AutoSwap.HandoffMaxBytes = 500
	s.AutoSwap.MaxWaitSeconds = 10
	norm, err := normalizeSettings(s)
	if err != nil {
		t.Fatalf("normalizeSettings low clamp failed: %v", err)
	}
	if norm.AutoSwap.HandoffMaxBytes != 4096 || norm.AutoSwap.MaxWaitSeconds != 300 {
		t.Fatalf("expected low clamps (4096, 300), got (%d, %d)", norm.AutoSwap.HandoffMaxBytes, norm.AutoSwap.MaxWaitSeconds)
	}

	s.AutoSwap.HandoffMaxBytes = 200000
	s.AutoSwap.MaxWaitSeconds = 99999
	normHigh, err := normalizeSettings(s)
	if err != nil {
		t.Fatalf("normalizeSettings high clamp failed: %v", err)
	}
	if normHigh.AutoSwap.HandoffMaxBytes != 65536 || normHigh.AutoSwap.MaxWaitSeconds != 28800 {
		t.Fatalf("expected high clamps (65536, 28800), got (%d, %d)", normHigh.AutoSwap.HandoffMaxBytes, normHigh.AutoSwap.MaxWaitSeconds)
	}

	if err := setConfigValue(&s, "auto_swap.handoff_max_bytes", "24576"); err != nil || s.AutoSwap.HandoffMaxBytes != 24576 {
		t.Fatalf("setConfigValue auto_swap.handoff_max_bytes failed: err=%v val=%d", err, s.AutoSwap.HandoffMaxBytes)
	}
	if err := setConfigValue(&s, "auto_swap.max_wait_seconds", "3600"); err != nil || s.AutoSwap.MaxWaitSeconds != 3600 {
		t.Fatalf("setConfigValue auto_swap.max_wait_seconds failed: err=%v val=%d", err, s.AutoSwap.MaxWaitSeconds)
	}
	if err := setConfigValue(&s, "auto_swap.handoff_max_bytes", "1024"); err == nil {
		t.Fatal("expected error for handoff_max_bytes < 4096")
	}
	if err := setConfigValue(&s, "auto_swap.max_wait_seconds", "99999"); err == nil {
		t.Fatal("expected error for max_wait_seconds > 28800")
	}
}
