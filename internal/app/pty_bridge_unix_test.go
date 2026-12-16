//go:build !windows

package app

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type ptyTestOut struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *ptyTestOut) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *ptyTestOut) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestPTYBridgeHelperProcess is a fake agy: it draws an idle status glyph,
// reads lines from its terminal, and reports each one.
func TestPTYBridgeHelperProcess(t *testing.T) {
	mode := os.Getenv("AGY_SWAP_TEST_HELPER")
	if mode == "pty-pgid" {
		sub := exec.Command("sleep", "30")
		if err := sub.Start(); err != nil {
			os.Exit(2)
		}
		fmt.Printf("PGID:%d:%d\n", os.Getpid(), sub.Process.Pid)
		_ = sub.Wait()
		os.Exit(0)
	}
	if mode != "pty-echo" {
		return
	}
	fmt.Print("⬢ ready\n")
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := sc.Text()
		if line == "bye" {
			os.Exit(0)
		}
		fmt.Printf("GOT:%s\n⬢ ready\n", line)
	}
	os.Exit(0)
}

func TestPTYBridgeEndToEndInjectsIntoChild(t *testing.T) {
	master, slave := openPTY(t)
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()

	cmd := exec.Command(os.Args[0], "-test.run=^TestPTYBridgeHelperProcess$")
	cmd.Env = append(os.Environ(), "AGY_SWAP_TEST_HELPER=pty-echo")
	out := &ptyTestOut{}
	bridge, handle, err := startPTYChild(cmd, slave, out)
	if err != nil {
		t.Fatalf("startPTYChild: %v", err)
	}
	if !handle.pgidMode {
		t.Fatal("pty child handle must signal the child's session")
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	defer func() {
		handle.forceKill(cmd)
		bridge.close()
	}()

	waitFor(t, "child prompt", 5*time.Second, func() bool { return strings.Contains(out.String(), "⬢ ready") })
	timing := injectTiming{Idle: 50 * time.Millisecond, Deadline: 5 * time.Second, Echo: 2 * time.Second, Poll: 10 * time.Millisecond}
	if err := bridge.inject(context.Background(), "/compact", timing); err != nil {
		t.Fatalf("inject: %v\noutput: %q", err, out.String())
	}
	waitFor(t, "child to receive the command", 5*time.Second, func() bool { return strings.Contains(out.String(), "GOT:/compact") })

	// The user's own keys still reach the child through the relay.
	if _, err := master.Write([]byte("bye\r")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waitCh:
		if err != nil {
			t.Fatalf("child exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("child did not exit on user input; output %q", out.String())
	}
}

func TestStdinRelayStopsWithoutLeaking(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()
	var dst bytes.Buffer
	input := newPTYInput(&dst)

	before := runtime.NumGoroutine()
	for range 50 {
		relay := startStdinRelay(int(r.Fd()), input)
		relay.close()
		relay.close()
	}
	time.Sleep(50 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines %d -> %d after 50 relays", before, after)
	}

	relay := startStdinRelay(int(r.Fd()), input)
	defer relay.close()
	if _, err := w.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "relayed bytes", 2*time.Second, func() bool {
		input.mu.Lock()
		defer input.mu.Unlock()
		return dst.String() == "hi"
	})
	if !input.hasDraft() {
		t.Fatal("relayed text should count as a draft")
	}
}

func TestStdinRelayAtomicTargetSwapAcrossNRelauches(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()

	before := runtime.NumGoroutine()
	relay := startStdinRelay(int(r.Fd()), nil)
	defer relay.close()

	var firstDst ptyTestOut
	firstInput := newPTYInput(&firstDst)
	relay.setTarget(firstInput)

	for i := range 12 {
		var dst ptyTestOut
		input := newPTYInput(&dst)
		relay.setTarget(input)
		want := fmt.Sprintf("k%d", i)
		if _, err := w.Write([]byte(want)); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "swapped relay target output", 2*time.Second, func() bool {
			return dst.String() == want
		})
		relay.clearTarget(input)
	}

	if firstDst.String() != "" {
		t.Fatalf("stale target received bytes after swap: %q", firstDst.String())
	}
	time.Sleep(30 * time.Millisecond)
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Fatalf("goroutines %d -> %d across 12 atomic swaps on single relay", before, after)
	}
}

func TestPTYBridgePreservesPgidProcessGroupDrain(t *testing.T) {
	master, slave := openPTY(t)
	defer func() { _ = master.Close() }()
	defer func() { _ = slave.Close() }()

	cmd := exec.Command(os.Args[0], "-test.run=^TestPTYBridgeHelperProcess$")
	cmd.Env = append(os.Environ(), "AGY_SWAP_TEST_HELPER=pty-pgid")
	out := &ptyTestOut{}
	bridge, handle, err := startPTYChild(cmd, slave, out)
	if err != nil {
		t.Fatalf("startPTYChild: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	defer func() {
		handle.forceKill(cmd)
		bridge.close()
	}()

	var childPID, grandchildPID int
	waitFor(t, "pgid grandchild pid", 5*time.Second, func() bool {
		for _, line := range strings.Split(out.String(), "\n") {
			if strings.HasPrefix(line, "PGID:") {
				parts := strings.Split(strings.TrimSpace(line), ":")
				if len(parts) == 3 {
					childPID, _ = strconv.Atoi(parts[1])
					grandchildPID, _ = strconv.Atoi(parts[2])
					return childPID > 0 && grandchildPID > 0
				}
			}
		}
		return false
	})

	_ = drainManagedChild(cmd, handle, waitCh, 500*time.Millisecond)
	bridge.close()

	waitFor(t, "grandchild exit via pgid drain", 2*time.Second, func() bool {
		err := syscall.Kill(grandchildPID, 0)
		return err != nil
	})
}

type blockingPTYWriter struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingPTYWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

func TestStdinRelayClearTargetDoesNotDeadlockOnBlockedTarget(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()

	bw := &blockingPTYWriter{entered: make(chan struct{}), release: make(chan struct{})}
	input := newPTYInput(bw)
	relay := startStdinRelay(int(r.Fd()), input)
	defer func() {
		select {
		case <-bw.release:
		default:
			close(bw.release)
		}
		relay.close()
	}()

	if _, err := w.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-bw.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwardUser to block in dst.Write")
	}

	cleared := make(chan struct{})
	go func() {
		relay.clearTarget(input)
		close(cleared)
	}()

	select {
	case <-cleared:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("relay.clearTarget deadlocked while forwardUser blocked in dst.Write")
	}
}
