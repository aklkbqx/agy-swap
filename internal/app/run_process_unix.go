//go:build !windows

package app

import (
	"context"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	descendantSweepPollInterval = 25 * time.Millisecond
)

type managedChildHandle struct {
	pgidMode    bool
	mu          sync.Mutex
	descendants []int
}

func (h *managedChildHandle) snapshotDescendants(cmd *exec.Cmd) {
	if h == nil || cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}
	pids := SnapshotDescendantPIDs(cmd.Process.Pid)
	if len(pids) == 0 {
		return
	}
	h.mu.Lock()
	h.descendants = append(h.descendants, pids...)
	h.mu.Unlock()
}

func (h *managedChildHandle) sweepDescendants(grace time.Duration) {
	if h == nil {
		return
	}
	h.mu.Lock()
	pids := h.descendants
	h.descendants = nil
	h.mu.Unlock()
	if len(pids) > 0 {
		SweepDescendantPIDs(pids, grace)
	}
}

// configureManagedChild prepares a child command for graceful draining. When
// running non-interactively (no foreground TTY), it isolates the child in its
// own process group so drainManagedChild can signal the full tree cleanly
// without risking SIGTTIN on interactive terminal sessions.
func configureManagedChild(cmd *exec.Cmd, interactiveTTY bool) *managedChildHandle {
	h := &managedChildHandle{pgidMode: !interactiveTTY}
	if h.pgidMode {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	return h
}

func (h *managedChildHandle) attachStarted(_ *exec.Cmd) {}

func (h *managedChildHandle) close() {}

func (h *managedChildHandle) signalGraceful(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if h != nil && h.pgidMode {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
}

func (h *managedChildHandle) forceKill(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if h != nil && h.pgidMode {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		return
	}
	_ = cmd.Process.Kill()
}

func collectDescendantPIDsFromPS(psOutput string, rootPID int) []int {
	if rootPID <= 0 {
		return nil
	}
	childrenByPPID := make(map[int][]int)
	for _, raw := range strings.Split(psOutput, "\n") {
		fields := strings.Fields(raw)
		if len(fields) < 2 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil || pid <= 1 || ppid <= 0 || pid == ppid {
			continue
		}
		childrenByPPID[ppid] = append(childrenByPPID[ppid], pid)
	}
	for ppid := range childrenByPPID {
		sort.Ints(childrenByPPID[ppid])
	}

	visited := map[int]bool{rootPID: true}
	queue := []int{rootPID}
	bfsOrder := make([]int, 0)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, child := range childrenByPPID[cur] {
			if visited[child] {
				continue
			}
			visited[child] = true
			bfsOrder = append(bfsOrder, child)
			queue = append(queue, child)
		}
	}
	// Reverse BFS so deepest leaves are signaled before intermediate subshells.
	for i, j := 0, len(bfsOrder)-1; i < j; i, j = i+1, j-1 {
		bfsOrder[i], bfsOrder[j] = bfsOrder[j], bfsOrder[i]
	}
	return bfsOrder
}

// SnapshotDescendantPIDs captures all current descendant PIDs of rootPID before
// draining so grandchildren reparented to PID 1 on parent exit can still be
// swept cleanly after Wait().
func SnapshotDescendantPIDs(rootPID int) []int {
	if rootPID <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=").Output()
	if err != nil && len(out) == 0 {
		return nil
	}
	selfPID := os.Getpid()
	parentPID := os.Getppid()
	all := collectDescendantPIDsFromPS(string(out), rootPID)
	filtered := make([]int, 0, len(all))
	for _, pid := range all {
		if pid <= 1 || pid == selfPID || pid == parentPID {
			continue
		}
		filtered = append(filtered, pid)
	}
	return filtered
}

// SweepDescendantPIDs terminates any surviving descendant PIDs captured before
// drain using SIGTERM, waits up to grace (default 500ms) for clean exit, and
// escalates remaining survivors to SIGKILL.
func SweepDescendantPIDs(pids []int, grace time.Duration) {
	if len(pids) == 0 {
		return
	}
	if grace <= 0 {
		grace = defaultDescendantSweepGrace
	}
	selfPID := os.Getpid()
	parentPID := os.Getppid()
	seen := make(map[int]bool, len(pids))
	survivors := make([]int, 0, len(pids))
	for _, pid := range pids {
		if pid <= 1 || pid == selfPID || pid == parentPID || seen[pid] {
			continue
		}
		seen[pid] = true
		if isProcessAlive(pid) {
			survivors = append(survivors, pid)
		}
	}
	if len(survivors) == 0 {
		return
	}

	for _, pid := range survivors {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}

	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) {
		anyAlive := false
		for _, pid := range survivors {
			if isProcessAlive(pid) {
				anyAlive = true
				break
			}
		}
		if !anyAlive {
			return
		}
		rem := time.Until(deadline)
		sleepDur := descendantSweepPollInterval
		if rem < sleepDur {
			sleepDur = rem
		}
		if sleepDur > 0 {
			time.Sleep(sleepDur)
		}
	}

	for _, pid := range survivors {
		if isProcessAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// drainManagedChild gracefully terminates cmd and waits up to grace before
// escalating to SIGKILL, sweeping any surviving pre-drain descendants after
// Wait() to guarantee zero process overlap before swapping.
func drainManagedChild(cmd *exec.Cmd, handle *managedChildHandle, waitCh <-chan error, grace time.Duration) error {
	if grace <= 0 {
		grace = 5 * time.Second
	}
	var descendants []int
	if cmd != nil && cmd.Process != nil && cmd.Process.Pid > 0 {
		descendants = SnapshotDescendantPIDs(cmd.Process.Pid)
	}
	handle.signalGraceful(cmd)
	timer := time.NewTimer(grace)
	defer timer.Stop()
	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-timer.C:
		handle.forceKill(cmd)
		waitErr = <-waitCh
	}
	if len(descendants) > 0 {
		SweepDescendantPIDs(descendants, defaultDescendantSweepGrace)
	}
	return waitErr
}
