//go:build !windows

package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const liveSysHoldPane = "abcd1234abcd1234abcd1234abcd1234"

// A test run started inside a SysHold pane inherits that pane's id. It must
// never report its fake conversations to the pane the developer is using.
func TestSuiteNeverReachesInheritedSysHoldPane(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	binDir := filepath.Join(dir, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(binDir, "syshold")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho \"$@\" >> '"+calls+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, extra := range map[string][]string{
		"named binary":   {"SYSHOLD_BIN=" + fake, "AGY_SWAP_SYSHOLD_BIN=" + fake},
		"binary on PATH": {"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH")},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestInheritedSysHoldPaneHelperProcess$")
			cmd.Env = append(os.Environ(), "AGY_SWAP_PANE_ENV_HELPER=1", "SYSHOLD_TERM_ID="+liveSysHoldPane)
			cmd.Env = append(cmd.Env, extra...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("helper: %v\n%s", err, out)
			}
			if got, err := os.ReadFile(calls); err == nil {
				t.Fatalf("the suite drove the live pane:\n%s", got)
			}
		})
	}
}

func TestInheritedSysHoldPaneHelperProcess(t *testing.T) {
	if os.Getenv("AGY_SWAP_PANE_ENV_HELPER") != "1" {
		t.Skip("runs only as a child of TestSuiteNeverReachesInheritedSysHoldPane")
	}
	a := &Application{paths: testPaths(t)}
	tracker := a.newPaneCheckpointTracker(t.TempDir(), false)
	tracker.RecordLaunch("owner@example.invalid", "", "conv-owned-by-a", "", true)
	tracker.MarkCleanExit()
	tracker.Close()

	// Even a test that names a pane itself must not find the real CLI.
	t.Setenv("SYSHOLD_TERM_ID", liveSysHoldPane)
	tracker = a.newPaneCheckpointTracker(t.TempDir(), false)
	tracker.RecordLaunch("owner@example.invalid", "", "conv-owned-by-a", "", true)
	tracker.Close()
}
