package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestMCPDrainWriteInProgressChecks(t *testing.T) {
	paths := testPaths(t)
	now := time.Now()

	// Unconfigured path -> false.
	if mcpOAuthTokenWriteInProgress(Paths{}, now) {
		t.Fatalf("expected unconfigured path to return false")
	}

	// Missing file -> false.
	tokPath := paths.MCPOAuthTokensPath()
	if mcpOAuthTokenWriteInProgress(paths, now) {
		t.Fatalf("expected missing file to return false")
	}

	if err := os.MkdirAll(filepath.Dir(tokPath), 0o700); err != nil {
		t.Fatal(err)
	}

	// 0-byte file -> true (even if mtime is old).
	if err := os.WriteFile(tokPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-10 * time.Second)
	if err := os.Chtimes(tokPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if !mcpOAuthTokenWriteInProgress(paths, now) {
		t.Fatalf("expected 0-byte token file to be treated as write-in-progress")
	}

	// Non-empty file touched recently (<500ms) -> true.
	if err := os.WriteFile(tokPath, []byte(`{"srv":{"access_token":"v1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	freshTime := now.Add(-150 * time.Millisecond)
	if err := os.Chtimes(tokPath, freshTime, freshTime); err != nil {
		t.Fatal(err)
	}
	if !mcpOAuthTokenWriteInProgress(paths, now) {
		t.Fatalf("expected fresh non-empty token file to be treated as write-in-progress")
	}

	// Non-empty file older than 500ms -> false.
	staleTime := now.Add(-2 * time.Second)
	if err := os.Chtimes(tokPath, staleTime, staleTime); err != nil {
		t.Fatal(err)
	}
	if mcpOAuthTokenWriteInProgress(paths, now) {
		t.Fatalf("expected settled non-empty token file to return false")
	}

	// Symlink -> false.
	if runtime.GOOS != "windows" {
		target := filepath.Join(t.TempDir(), "real.json")
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(tokPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, tokPath); err != nil {
			t.Fatal(err)
		}
		if mcpOAuthTokenWriteInProgress(paths, now) {
			t.Fatalf("expected symlinked token file to return false")
		}
	}
}

func TestMCPDrainGraceDefersForceKillWhileWritingAndRespectsHardCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX sleep child test")
	}
	origPoll := autoSwapPollInterval
	origGrace := autoSwapFlushGrace
	origHook := mcpDrainDeferHook
	t.Cleanup(func() {
		autoSwapPollInterval = origPoll
		autoSwapFlushGrace = origGrace
		mcpDrainDeferHook = origHook
	})
	autoSwapPollInterval = 15 * time.Millisecond
	autoSwapFlushGrace = 40 * time.Millisecond

	a, _, _ := newPhaseTestApp(t)
	tokPath := a.paths.MCPOAuthTokensPath()
	if err := os.MkdirAll(filepath.Dir(tokPath), 0o700); err != nil {
		t.Fatal(err)
	}

	// Case 1: 0-byte token file defers forceKill cleanly until write finishes and settles.
	if err := os.WriteFile(tokPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deferredCh := make(chan struct{})
	var deferCount int
	mcpDrainDeferHook = func() {
		deferCount++
		if deferCount == 1 {
			close(deferredCh)
			_ = os.WriteFile(tokPath, []byte(`{"srv":{"access_token":"ok"}}`), 0o600)
			old := time.Now().Add(-time.Second)
			_ = os.Chtimes(tokPath, old, old)
		}
	}
	logFile := filepath.Join(t.TempDir(), "child.log")
	if err := os.WriteFile(logFile, []byte("Stopping conversation stream\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sleep", "5")
	handle := configureManagedChild(cmd, false)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopCh := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(stopCh)
	}()

	start := time.Now()
	a.escalateChildDrainWithCap(context.Background(), stopCh, cmd, handle, logFile, 0, 1500*time.Millisecond)
	elapsed := time.Since(start)
	<-stopCh
	select {
	case <-deferredCh:
	default:
		t.Fatalf("expected escalateChildDrainWithCap to defer at least once during 0-byte write")
	}
	if deferCount != 1 {
		t.Fatalf("deferCount = %d, want 1 after write settled", deferCount)
	}
	if elapsed >= 1200*time.Millisecond {
		t.Fatalf("escalateChildDrainWithCap waited unexpectedly long (%v) after token write settled", elapsed)
	}

	// Case 2: Stuck 0-byte token file must still be bounded by hardCap.
	mcpDrainDeferHook = nil
	if err := os.WriteFile(tokPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd2 := exec.Command("sleep", "5")
	handle2 := configureManagedChild(cmd2, false)
	if err := cmd2.Start(); err != nil {
		t.Fatal(err)
	}
	stopCh2 := make(chan struct{})
	go func() {
		_ = cmd2.Wait()
		close(stopCh2)
	}()

	start2 := time.Now()
	a.escalateChildDrainWithCap(context.Background(), stopCh2, cmd2, handle2, logFile, 0, 220*time.Millisecond)
	elapsed2 := time.Since(start2)
	<-stopCh2
	if elapsed2 < 180*time.Millisecond || elapsed2 > time.Second {
		t.Fatalf("stuck write hardCap elapsed = %v, want ~220ms", elapsed2)
	}
}
