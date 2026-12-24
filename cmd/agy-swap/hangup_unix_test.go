//go:build !windows

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestHangupHelperProcess runs the real entry point in a child process.
func TestHangupHelperProcess(t *testing.T) {
	if os.Getenv("AGY_SWAP_HANGUP_HELPER") != "1" {
		return
	}
	_ = os.Unsetenv("AGY_SWAP_HANGUP_HELPER")
	os.Args = []string{"agy-swap", "run", "now"}
	main()
}

// lockedBuffer collects child output that a failing test may read early.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func waitUntil(t *testing.T, limit time.Duration, what string, detail func() string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s\n%s", what, detail())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func startHangupSession(t *testing.T) (cmd *exec.Cmd, childPID int, stateFile string, exited <-chan error, output *lockedBuffer) {
	t.Helper()
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(home, "agy.pid")
	script := "#!/bin/sh\necho $$ > \"$HANGUP_PID_FILE.tmp\"\nmv \"$HANGUP_PID_FILE.tmp\" \"$HANGUP_PID_FILE\"\nexec sleep 60\n"
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	output = &lockedBuffer{}
	cmd = exec.Command(os.Args[0], "-test.run=^TestHangupHelperProcess$")
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home,
		"PATH=" + bin + ":/usr/bin:/bin",
		"HANGUP_PID_FILE=" + pidFile,
		"AGY_SWAP_HANGUP_HELPER=1",
		"AGY_SWAP_SESSION_GUARD=0",
		"AGY_SWAP_NO_UPDATE_CHECK=1",
		// Keep credentials inside the temporary home.
		"AGY_SWAP_VAULT=file",
		"AGY_SWAP_SESSION_STORE=file",
		"AGY_SWAP_MIRROR_OS_KEYRING=0",
		"AGY_SWAP_SKIP_SYNC=1",
		"AGY_SWAP_SKIP_HUB_RELOAD=1",
	}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		if childPID > 0 {
			_ = syscall.Kill(childPID, syscall.SIGKILL)
		}
	})
	waitUntil(t, 20*time.Second, "agy to start", output.String, func() bool {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		childPID, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil && childPID > 0
	})
	name := strconv.Itoa(cmd.Process.Pid) + ".json"
	waitUntil(t, 10*time.Second, "the session file", output.String, func() bool {
		_ = filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
			if err == nil && d.Name() == name && filepath.Base(filepath.Dir(path)) == "sessions" {
				stateFile = path
			}
			return nil
		})
		return stateFile != ""
	})
	return cmd, childPID, stateFile, done, output
}

func processGone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func TestTerminalHangupEndsSessionAndCleansUp(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("SIGHUP is ignored in this environment")
	}
	cmd, childPID, stateFile, exited, output := startHangupSession(t)
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		t.Logf("agy-swap exited: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("agy-swap still running after the terminal closed")
	}
	waitUntil(t, 5*time.Second, "agy to end", output.String, func() bool { return processGone(childPID) })
	if _, err := os.Stat(stateFile); !os.IsNotExist(err) {
		t.Fatalf("session file left behind (stat err %v)\n%s", err, output.String())
	}
}

func TestIgnoredHangupKeepsSessionRunning(t *testing.T) {
	// A child started while SIGHUP is ignored inherits that, as under nohup.
	signal.Ignore(syscall.SIGHUP)
	defer signal.Reset(syscall.SIGHUP)
	cmd, childPID, stateFile, exited, _ := startHangupSession(t)
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		t.Fatalf("agy-swap ended on an ignored hangup: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	if processGone(childPID) {
		t.Fatal("agy ended on an ignored hangup")
	}
	if _, err := os.Stat(stateFile); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		t.Logf("agy-swap exited: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("agy-swap still running after SIGTERM")
	}
}
