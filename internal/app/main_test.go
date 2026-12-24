package app

import (
	"os"
	"testing"
)

// TestMain runs the package with reduced motion, so a frame rendered right
// after a change shows its end state. Motion tests turn motion on for their
// own state.
//
// It also cuts the suite off from a SysHold pane it was started in: the pane
// id is dropped, and the syshold CLI resolves to a file that cannot run, so
// no test reports a fake conversation to a real pane. The owner's session limit
// is dropped too, so budget tests see the default, and the machine's own
// sessions and memory are not counted, so a busy host never blocks a launch.
func TestMain(m *testing.M) {
	for _, name := range []string{"SYSHOLD_TERM_ID", "SYSHOLD_BIN", "AGY_SWAP_SYSHOLD_BIN", "AGY_SWAP_MAX_LOCAL_SESSIONS"} {
		if err := os.Unsetenv(name); err != nil {
			panic(err)
		}
	}
	for name, value := range map[string]string{
		"AGY_SWAP_REDUCED_MOTION": "1",
		"AGY_SWAP_SYSHOLD_BIN":    os.DevNull,
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	probeLocalSessionBudgetFunc = func(maxSessions int, maxCompMB int64) LocalSessionBudget {
		return evaluateLocalSessionBudget(0, 0, 0, 0, maxSessions, maxCompMB)
	}
	os.Exit(m.Run())
}
