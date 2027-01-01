package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/daemon/providers"
)

// blockPath puts a non-empty directory where a file is expected, so opening or
// replacing that file fails for any user, root included.
func blockPath(t *testing.T, path string) (unblock func()) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(path, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
}

func journalHas(t *testing.T, app *Application, stage, event string) bool {
	t.Helper()
	events, err := readSupervisorJournal(app.paths, journalFilter{Stage: stage, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Event == event {
			return true
		}
	}
	return false
}

func TestBreakerStaysOpenWhenStateCannotBeSaved(t *testing.T) {
	app, _, _ := newTestCoreJSONApp(t)
	unblock := blockPath(t, app.paths.RuntimeState+".lock")

	if err := app.persistAutoSwapState(AutoSwapState{}); err == nil {
		t.Fatal("a failed state lock was not reported")
	}
	app.saveAutoSwapState(AutoSwapState{CircuitOpen: true, CircuitReason: "loop", CircuitTrippedAt: isoTime(time.Now().UTC())})
	if st := app.loadAutoSwapState(); !st.CircuitOpen || st.CircuitReason != "loop" {
		t.Fatalf("breaker closed after a failed save: %+v", st)
	}
	if !journalHas(t, app, "state", "save_failed") {
		t.Fatal("failed save is missing from the journal")
	}

	// Once the disk works again the trip reaches it, so other terminals see it.
	unblock()
	app.breakerMu.Lock()
	app.breaker.retryAt = time.Time{}
	app.breakerMu.Unlock()
	app.loadAutoSwapState()
	rt := app.loadNotificationState()
	if rt.AutoSwap == nil || !rt.AutoSwap.CircuitOpen {
		t.Fatalf("held trip was not written after recovery: %+v", rt.AutoSwap)
	}
}

func TestDamagedRuntimeStateIsKeptAside(t *testing.T) {
	app, _, _ := newTestCoreJSONApp(t)
	const damaged = `{"auto_swap":{"circuit_open":tr`
	if err := os.WriteFile(app.paths.RuntimeState, []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := app.persistAutoSwapState(AutoSwapState{CircuitReason: "new"}); err != nil {
		t.Fatal(err)
	}
	kept, err := filepath.Glob(app.paths.RuntimeState + ".corrupt-*")
	if err != nil || len(kept) != 1 {
		t.Fatalf("kept copies = %v, err = %v; want one", kept, err)
	}
	if got, err := os.ReadFile(kept[0]); err != nil || string(got) != damaged {
		t.Fatalf("kept copy = %q, err = %v", got, err)
	}
	if got := app.loadAutoSwapState().CircuitReason; got != "new" {
		t.Fatalf("new state was not saved: reason=%q", got)
	}
}

func TestSwitchAndResetStopWithoutLock(t *testing.T) {
	app, _, errOut := newTestCoreJSONApp(t)
	app.saveAutoSwapState(AutoSwapState{CircuitOpen: true, CircuitReason: "loop"})
	blockPath(t, autoSwapLockPath(app.paths.ConfigDir))
	bridge := &appAgyBridge{app: app}

	if _, err := bridge.Switch(context.Background(), providers.SwapRequest{Provider: "agy", Account: "beta@example.test", NoRestartIDE: true}); err == nil || !strings.Contains(err.Error(), "lock") {
		t.Fatalf("Switch without the lock: err=%v", err)
	}
	if err := bridge.ResetBreaker(context.Background()); err == nil {
		t.Fatal("ResetBreaker without the lock reported success")
	}
	if err := app.recordManualSwitch("beta@example.test"); err == nil {
		t.Fatal("recordManualSwitch without the lock reported success")
	}
	if code := app.Run(context.Background(), []string{"auto-swap", "reset"}); code == 0 {
		t.Fatalf("auto-swap reset without the lock exited 0: %s", errOut.String())
	}
	st := app.loadAutoSwapState()
	if !st.CircuitOpen || st.LastManualSwitchEmail != "" {
		t.Fatalf("state changed without the lock: %+v", st)
	}
}

func TestResetReportsFailedSave(t *testing.T) {
	app, _, _ := newTestCoreJSONApp(t)
	app.saveAutoSwapState(AutoSwapState{CircuitOpen: true, CircuitReason: "loop"})
	blockPath(t, app.paths.RuntimeState+".lock")
	if err := (&appAgyBridge{app: app}).ResetBreaker(context.Background()); err == nil {
		t.Fatal("ResetBreaker reported success although nothing was saved")
	}
}

// A switch requested by the user through the service records itself while the
// service already holds the auto-swap lock.
func TestManualBridgeSwitchDoesNotWaitForItself(t *testing.T) {
	app, _, _ := newTestCoreJSONApp(t)
	bridge := &appAgyBridge{app: app}
	done := make(chan error, 1)
	go func() {
		_, err := bridge.Switch(context.Background(), providers.SwapRequest{Provider: "agy", Account: "beta@example.test", NoRestartIDE: true})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Switch: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("manual switch is waiting for its own lock")
	}
	if got := app.loadAutoSwapState().LastManualSwitchEmail; got != "beta@example.test" {
		t.Fatalf("LastManualSwitchEmail = %q", got)
	}
}
