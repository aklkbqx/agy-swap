//go:build !windows

package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCmdRunNowWarnsNonBlockingOnLocalBudget(t *testing.T) {
	origProbe := probeLocalSessionBudgetFunc
	t.Cleanup(func() { probeLocalSessionBudgetFunc = origProbe })
	probeLocalSessionBudgetFunc = func(maxSessions int, maxCompMB int64) LocalSessionBudget {
		return evaluateLocalSessionBudget(5, 3, 3500, 900, maxSessions, maxCompMB)
	}

	a, out, errOut := newPhaseTestApp(t)
	mockBin := filepath.Join(t.TempDir(), "mock-agy")
	if err := os.WriteFile(mockBin, []byte("#!/bin/sh\necho MOCK_AGY_RAN\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	settings, err := a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if settings.Targets == nil {
		settings.Targets = map[string]TargetConfig{}
	}
	settings.Targets["agy"] = TargetConfig{Enabled: true, Command: mockBin}
	if saveErr := a.store.SaveSettings(settings); saveErr != nil {
		t.Fatal(saveErr)
	}

	t.Setenv("AGY_SWAP_SESSION_GUARD", "")
	t.Setenv("AGY_SWAP_OVERFLOW_HINT", "")
	t.Setenv("AGY_SWAP_MAX_LOCAL_SESSIONS", "6")
	code := a.Run(context.Background(), []string{"run", "--", "--version"})
	if code != 0 {
		t.Fatalf("expected non-blocking exit 0, got %d (err=%q)", code, errOut.String())
	}
	if !strings.Contains(out.String(), "MOCK_AGY_RAN") {
		t.Fatalf("expected child command to run, stdout=%q", out.String())
	}
	if !strings.Contains(errOut.String(), "8 local AI sessions") || !strings.Contains(errOut.String(), "remote machine") {
		t.Fatalf("expected local budget warning on stderr, got %q", errOut.String())
	}

	// Verify AGY_SWAP_SESSION_GUARD=0 suppresses warning cleanly.
	out.Reset()
	errOut.Reset()
	t.Setenv("AGY_SWAP_SESSION_GUARD", "0")
	code = a.Run(context.Background(), []string{"run", "--", "--version"})
	if code != 0 {
		t.Fatalf("expected exit 0 with guard disabled, got %d", code)
	}
	if strings.Contains(errOut.String(), "local-budget") {
		t.Fatalf("expected no warning when AGY_SWAP_SESSION_GUARD=0, got %q", errOut.String())
	}
}
