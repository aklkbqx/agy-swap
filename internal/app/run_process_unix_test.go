//go:build !windows

package app

import (
	"bufio"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCollectDescendantPIDsFromPS(t *testing.T) {
	psOut := strings.Join([]string{
		"   1    0",
		" 100    1",
		" 200  100",
		" 201  100",
		" 300  200",
		" 301  201",
		" 400  300",
		" 999    1",
		" 200  200", // self-loop guard
	}, "\n")

	got := collectDescendantPIDsFromPS(psOut, 100)
	// Deepest-first deterministic order (reversed BFS with sorted levels).
	want := []int{400, 301, 300, 201, 200}
	if len(got) != len(want) {
		t.Fatalf("descendants = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("descendants[%d] = %d (full=%v), want %v", i, got[i], got, want)
		}
	}

	if empty := collectDescendantPIDsFromPS(psOut, 999); len(empty) != 0 {
		t.Fatalf("expected no descendants for leaf 999, got %v", empty)
	}
	if invalid := collectDescendantPIDsFromPS(psOut, 0); len(invalid) != 0 {
		t.Fatalf("expected no descendants for root 0, got %v", invalid)
	}
}

func TestSweepDescendantPIDsIgnoresSelfAndEmpty(t *testing.T) {
	SweepDescendantPIDs(nil, 50*time.Millisecond)
	SweepDescendantPIDs([]int{-1, 0, 1, os.Getpid(), os.Getppid()}, 50*time.Millisecond)
}

func TestPreDrainDescendantReapingAndSweep(t *testing.T) {
	// Simulate an interactive child (pgidMode=false) that spawns grandchildren,
	// one ignoring SIGTERM, so drainManagedChild must snapshot descendants
	// pre-drain and escalate SIGTERM -> SIGKILL via SweepDescendantPIDs.
	script := `
(trap '' TERM; exec sleep 60) >/dev/null 2>&1 &
stubborn=$!
sleep 60 >/dev/null 2>&1 &
polite=$!
echo "PIDS:${stubborn}:${polite}"
wait
`
	pr, pw, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("os.Pipe failed: %v", pipeErr)
	}

	cmd := exec.Command("sh", "-c", script)
	cmd.Stdout = pw

	// interactiveTTY=true disables Setpgid so parent drain alone would orphan grandchildren.
	handle := configureManagedChild(cmd, true)
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		t.Fatalf("start child failed: %v", err)
	}
	_ = pw.Close()
	handle.attachStarted(cmd)
	defer handle.close()

	pidsCh := make(chan [2]int, 1)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer func() { _ = pr.Close() }()
		sent := false
		scanner := bufio.NewScanner(pr)
		for scanner.Scan() {
			if sent {
				continue
			}
			line := strings.TrimSpace(scanner.Text())
			if !strings.HasPrefix(line, "PIDS:") {
				continue
			}
			parts := strings.Split(line, ":")
			if len(parts) == 3 {
				p1, _ := strconv.Atoi(parts[1])
				p2, _ := strconv.Atoi(parts[2])
				if p1 > 0 && p2 > 0 {
					pidsCh <- [2]int{p1, p2}
					sent = true
				}
			}
		}
	}()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	var stubbornPID, politePID int
	select {
	case pair := <-pidsCh:
		stubbornPID, politePID = pair[0], pair[1]
	case <-time.After(3 * time.Second):
		_ = drainManagedChild(cmd, handle, waitCh, 200*time.Millisecond)
		<-readerDone
		t.Fatal("timed out waiting for grandchild PIDs")
	}
	t.Cleanup(func() {
		SweepDescendantPIDs([]int{stubbornPID, politePID}, 50*time.Millisecond)
	})

	snap := SnapshotDescendantPIDs(cmd.Process.Pid)
	foundStubborn, foundPolite := false, false
	for _, pid := range snap {
		if pid == stubbornPID {
			foundStubborn = true
		}
		if pid == politePID {
			foundPolite = true
		}
	}
	if !foundStubborn || !foundPolite {
		_ = drainManagedChild(cmd, handle, waitCh, 200*time.Millisecond)
		<-readerDone
		t.Fatalf("SnapshotDescendantPIDs(%d) = %v, missing stubborn=%d or polite=%d", cmd.Process.Pid, snap, stubbornPID, politePID)
	}

	_ = drainManagedChild(cmd, handle, waitCh, 300*time.Millisecond)
	<-readerDone

	reapDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(reapDeadline) {
		if !isProcessAlive(stubbornPID) && !isProcessAlive(politePID) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("surviving descendants after drain: stubborn(%d) alive=%v, polite(%d) alive=%v",
		stubbornPID, isProcessAlive(stubbornPID), politePID, isProcessAlive(politePID))
}
