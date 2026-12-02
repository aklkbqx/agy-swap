//go:build !windows

package app

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestProactiveCompactHelperProcess is a fake agy that logs every submitted
// line like agy's input loop and, when asked, writes a CHECKPOINT after
// /compact.
func TestProactiveCompactHelperProcess(t *testing.T) {
	if os.Getenv("AGY_SWAP_TEST_HELPER") != "pty-compact" {
		return
	}
	logPath := os.Getenv("AGY_SWAP_TEST_SESSION_LOG")
	transcript := os.Getenv("AGY_SWAP_TEST_TRANSCRIPT")
	writeCheckpoint := os.Getenv("AGY_SWAP_TEST_WRITE_CHECKPOINT") == "1"
	fmt.Print("⬢ ready\n")
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := sc.Text()
		if line == "bye" {
			os.Exit(0)
		}
		appendHelperLine(logPath, fmt.Sprintf(`I1201 10:00:00.000000 1 input_loop.go:104] HandleUserInput called with text: "%s"`, line))
		fmt.Printf("GOT:%s\n", line)
		if line == "/compact" && writeCheckpoint {
			appendHelperLine(transcript, fmt.Sprintf(`{"type":"CHECKPOINT","source":"SYSTEM","status":"DONE","step_index":9,"created_at":%q,"content":"# Resuming from a compaction"}`, time.Now().UTC().Format(time.RFC3339)))
		}
		fmt.Print("⬢ ready\n")
	}
	os.Exit(0)
}

func appendHelperLine(path, line string) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		os.Exit(3)
	}
	defer func() { _ = f.Close() }()
	_, _ = f.WriteString(line + "\n")
}

type compactRun struct {
	app      *Application
	master   *os.File
	out      *ptyTestOut
	launch   managedLaunch
	compactr *proactiveCompactor
}

func setupCompactRun(t *testing.T, writeCheckpoint bool) compactRun {
	t.Helper()
	origPoll, origGrace, origCap := autoSwapPollInterval, autoSwapFlushGrace, autoSwapDrainHardCap
	t.Cleanup(func() { autoSwapPollInterval, autoSwapFlushGrace, autoSwapDrainHardCap = origPoll, origGrace, origCap })
	autoSwapPollInterval, autoSwapFlushGrace, autoSwapDrainHardCap = 20*time.Millisecond, 50*time.Millisecond, 2*time.Second

	a, _, _ := newPhaseTestApp(t)
	a.stdinTTY, a.stdoutTTY = true, true
	master, slave := openPTY(t)
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	out := &ptyTestOut{}
	a.In, a.Out = slave, out

	home, convID := t.TempDir(), "conv-pty-compact"
	writeTranscriptFixture(t, home, convID, "transcript_full.jsonl", []string{bigContextTurn, oldCheckpoint})
	logPath := filepath.Join(t.TempDir(), "session.log")
	if err := os.WriteFile(logPath, []byte(realLabelLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_SWAP_TEST_HELPER", "pty-compact")
	t.Setenv("AGY_SWAP_TEST_SESSION_LOG", logPath)
	t.Setenv("AGY_SWAP_TEST_TRANSCRIPT", conversationTranscriptPath(home, convID))
	t.Setenv("AGY_SWAP_TEST_WRITE_CHECKPOINT", map[bool]string{true: "1", false: "0"}[writeCheckpoint])

	p := newTestCompactor(home, convID, 8, true)
	p.timing = injectTiming{Idle: 50 * time.Millisecond, Deadline: 5 * time.Second, Echo: 2 * time.Second, Poll: 10 * time.Millisecond}
	return compactRun{app: a, master: master, out: out, compactr: p, launch: managedLaunch{
		ExecPath:       os.Args[0],
		Args:           []string{"-test.run=^TestProactiveCompactHelperProcess$"},
		WatchQuota:     true,
		LaunchTime:     time.Now(),
		SessionEmail:   compactTestEmail,
		SessionLogPath: logPath,
		PTY:            true,
		Monitor:        p.monitor(),
	}}
}

func TestProactiveCompactOverPTYSwapsAfterFreshCheckpoint(t *testing.T) {
	r := setupCompactRun(t, true)
	outcome := r.app.runManagedChildWith(context.Background(), r.launch)
	if outcome.Class != agyErrClassProactive || outcome.Trigger != "proactive" {
		t.Fatalf("outcome = %+v, want a proactive swap; output %q", outcome, r.out.String())
	}
	if n := strings.Count(r.out.String(), "GOT:/compact"); n != 1 {
		t.Fatalf("child received /compact %d times, want once", n)
	}
	res, ok := r.compactr.takeCheckpoint(compactTestEmail)
	if !ok || res.Checkpoint.StepIndex != 9 || res.Checkpoint.Status != "DONE" {
		t.Fatalf("checkpoint = %+v, %v", res, ok)
	}
}

func TestProactiveCompactOverPTYTimeoutLeavesSessionRunning(t *testing.T) {
	r := setupCompactRun(t, false)
	r.compactr.checkpointDeadline = 300 * time.Millisecond
	go func() {
		deadline := time.Now().Add(8 * time.Second)
		for !strings.Contains(r.out.String(), "GOT:/compact") && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(r.compactr.checkpointDeadline + 20*r.compactr.poll)
		_, _ = r.master.Write([]byte("bye\r"))
	}()
	outcome := r.app.runManagedChildWith(context.Background(), r.launch)
	if outcome.Class != agyErrClassNone || outcome.WaitErr != nil {
		t.Fatalf("outcome = %+v, want the session to keep running and exit cleanly", outcome)
	}
	if n := strings.Count(r.out.String(), "GOT:/compact"); n != 1 {
		t.Fatalf("child received /compact %d times, want exactly once (no retry loop)", n)
	}
	if _, ok := r.compactr.takeCheckpoint(compactTestEmail); ok {
		t.Fatal("timed-out compact recorded a checkpoint")
	}
}
