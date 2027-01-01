package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

const agyRule = "────────────────────────────────────────────────────────────────"

// agyScreen builds the bottom of an agy screen as captured from a live pane:
// output, a rule, the prompt box, a rule that carries the context gauge, and the footer.
func agyScreen(output string, box ...string) string {
	return output + "\n" + agyRule + "\n" + strings.Join(box, "\n") + "\n" +
		agyRule[:len(agyRule)-12] + " ctx 98% ──\n? for shortcuts      auto · Orchestrator\n ⬢ project · ⌂ repo · ⎇ main\n"
}

var (
	emptyPromptScreen = agyScreen("Done. Anything else?", ">")
	draftPromptScreen = agyScreen("Done. Anything else?", "> refactor the parser and then ru")
)

func TestScreenPromptIsEmpty(t *testing.T) {
	oldScrollback := agyScreen("old turn", "> a previous empty box") + strings.Repeat("output line\n", 5)
	for _, tc := range []struct {
		name, screen string
		want         bool
	}{
		{"empty prompt box", emptyPromptScreen, true},
		{"empty box with trailing spaces", agyScreen("out", ">   "), true},
		{"empty box wrapped in color codes", agyScreen("out", "\x1b[2m>\x1b[0m"), true},
		{"typed text", draftPromptScreen, false},
		{"multi-line draft", agyScreen("out", "> first line", "second line"), false},
		{"draft after an older empty box in scrollback", oldScrollback + agyScreen("new", "> half written"), false},
		{"selection menu instead of a prompt", agyScreen("pick one", "> 1. (Recommended) option", "  2. other"), false},
		{"rules without the context gauge", "out\n" + agyRule + "\n>\n" + agyRule + "\nmore", false},
		{"empty box with an OSC title before it", agyScreen("\x1b]0;agy title\x07out", ">"), true},
		{"no rules at all", "Antigravity CLI\n> Ask anything...\n", false},
		{"plain shell", "user@host ~ % ls\nfile.txt\n", false},
		{"blank screen", "", false},
	} {
		if got := screenPromptIsEmpty(tc.screen); got != tc.want {
			t.Errorf("%s: screenPromptIsEmpty = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// parkFixture returns deps whose pane drops back to a shell once /exit is typed.
func parkFixture(t *testing.T, paneID, screen string) (recoverDeps, *fakeRecoverDriver, PaneCheckpoint) {
	t.Helper()
	paths := testPaths(t)
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	if err := WritePaneCheckpoint(paths, PaneCheckpoint{
		PaneID: paneID, InSysHold: true, TurnState: "idle", PID: 66601, ChildPID: 66602,
		ConversationID: "11111111-1111-1111-1111-111111111111",
	}); err != nil {
		t.Fatal(err)
	}
	drv := &fakeRecoverDriver{
		panes:    []sysHoldPaneInfo{{PaneID: paneID, FgName: "agy"}},
		captures: map[string]string{paneID: screen},
	}
	var exited bool
	drv.onSend = func(call sentPaneText) {
		if call.Text == "/exit" {
			drv.mu.Lock()
			exited = true
			drv.panes[0].FgName = "zsh"
			drv.mu.Unlock()
		}
	}
	var mu sync.Mutex
	deps := recoverDeps{
		paths:  paths,
		driver: drv,
		now:    func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		sleep: func(_ context.Context, d time.Duration) error {
			mu.Lock()
			now = now.Add(d)
			mu.Unlock()
			return nil
		},
		isProcessAlive: func(int) bool {
			drv.mu.Lock()
			defer drv.mu.Unlock()
			return !exited
		},
		exitWaitTimeout:  2 * time.Second,
		exitPollInterval: 50 * time.Millisecond,
	}
	cp, _ := ReadPaneCheckpoint(paths, paneID)
	return deps, drv, cp
}

func TestParkRecoveredSlotKeepsUnsentDraft(t *testing.T) {
	deps, drv, cp := parkFixture(t, "p-draft", draftPromptScreen)
	slot := &activeRecoveredSlot{Candidate: recoveryCandidate{PaneID: "p-draft", Project: "p-draft"}}
	sum := &RecoveryRunSummary{}
	if parkRecoveredSlot(context.Background(), deps, slot, cp, sum) {
		t.Fatal("parked a pane that holds an unsent draft")
	}
	if len(drv.sent) != 0 || sum.Parked != 0 || len(drv.statuses) != 0 {
		t.Fatalf("must not type /exit or record a park: sent=%+v sum=%+v statuses=%+v", drv.sent, sum, drv.statuses)
	}
	after, _ := ReadPaneCheckpoint(deps.paths, "p-draft")
	if after.CleanExit || after.ParkedByRecover {
		t.Fatalf("checkpoint was marked parked: %+v", after)
	}
}

func TestParkRecoveredSlotParksIdleEmptyPrompt(t *testing.T) {
	deps, drv, cp := parkFixture(t, "p-empty", emptyPromptScreen)
	slot := &activeRecoveredSlot{Candidate: recoveryCandidate{PaneID: "p-empty", Project: "p-empty"}}
	sum := &RecoveryRunSummary{}
	if !parkRecoveredSlot(context.Background(), deps, slot, cp, sum) {
		t.Fatal("an idle session with an empty prompt must still park")
	}
	if len(drv.sent) != 1 || drv.sent[0].Text != "/exit" || sum.Parked != 1 {
		t.Fatalf("want one /exit and one park, got sent=%+v sum=%+v", drv.sent, sum)
	}
}

func TestWatchdogKeepsUnsentDraftAndParksEmptyPrompt(t *testing.T) {
	t.Run("draft is left alone", func(t *testing.T) {
		deps, drv, cp := parkFixture(t, "w-draft", draftPromptScreen)
		wd := watchdogDeps{paths: deps.paths, driver: drv, now: deps.now, sleep: deps.sleep, isProcessAlive: deps.isProcessAlive}
		if parkWatchdogVictim(context.Background(), wd, cp) {
			t.Fatal("watchdog parked a pane that holds an unsent draft")
		}
		if len(drv.sent) != 0 {
			t.Fatalf("watchdog typed into a pane with a draft: %+v", drv.sent)
		}
	})
	t.Run("empty prompt parks", func(t *testing.T) {
		deps, drv, cp := parkFixture(t, "w-empty", emptyPromptScreen)
		wd := watchdogDeps{paths: deps.paths, driver: drv, now: deps.now, sleep: deps.sleep, isProcessAlive: deps.isProcessAlive}
		if !parkWatchdogVictim(context.Background(), wd, cp) {
			t.Fatal("watchdog must still park an idle empty-prompt pane")
		}
		if len(drv.sent) != 1 || drv.sent[0].Text != "/exit" {
			t.Fatalf("want one /exit, got %+v", drv.sent)
		}
	})
}

func TestParkKeepsPaneWhenScreenCannotBeRead(t *testing.T) {
	deps, drv, cp := parkFixture(t, "p-blind", emptyPromptScreen)
	drv.captureErr = errors.New("capture failed")
	slot := &activeRecoveredSlot{Candidate: recoveryCandidate{PaneID: "p-blind", Project: "p-blind"}}
	if parkRecoveredSlot(context.Background(), deps, slot, cp, &RecoveryRunSummary{}) {
		t.Fatal("parked a pane whose screen could not be read")
	}
	wd := watchdogDeps{paths: deps.paths, driver: drv, now: deps.now, sleep: deps.sleep, isProcessAlive: deps.isProcessAlive}
	if parkWatchdogVictim(context.Background(), wd, cp) {
		t.Fatal("watchdog parked a pane whose screen could not be read")
	}
	if len(drv.sent) != 0 {
		t.Fatalf("typed into a pane that could not be read: %+v", drv.sent)
	}
}

func TestWatchdogNeverTypesIntoABareShell(t *testing.T) {
	deps, drv, cp := parkFixture(t, "w-shell", emptyPromptScreen)
	drv.panes[0].FgName = "zsh" // the checkpoint is stale: agy already exited
	wd := watchdogDeps{paths: deps.paths, driver: drv, now: deps.now, sleep: deps.sleep, isProcessAlive: deps.isProcessAlive}
	if parkWatchdogVictim(context.Background(), wd, cp) {
		t.Fatal("watchdog parked a pane that is already a shell")
	}
	if len(drv.sent) != 0 {
		t.Fatalf("typed /exit into a shell: %+v", drv.sent)
	}
}

func TestParkRefusesWhenPaneStateIsUnknown(t *testing.T) {
	t.Run("pane missing from the list", func(t *testing.T) {
		deps, drv, cp := parkFixture(t, "p-gone", emptyPromptScreen)
		drv.panes = nil
		wd := watchdogDeps{paths: deps.paths, driver: drv, now: deps.now, sleep: deps.sleep, isProcessAlive: deps.isProcessAlive}
		if parkWatchdogVictim(context.Background(), wd, cp) || len(drv.sent) != 0 {
			t.Fatalf("typed into a pane that is not listed: %+v", drv.sent)
		}
	})
	t.Run("pane list fails", func(t *testing.T) {
		deps, drv, cp := parkFixture(t, "p-listerr", emptyPromptScreen)
		drv.listErr = errors.New("list failed")
		slot := &activeRecoveredSlot{Candidate: recoveryCandidate{PaneID: "p-listerr", Project: "p-listerr"}}
		if parkRecoveredSlot(context.Background(), deps, slot, cp, &RecoveryRunSummary{}) || len(drv.sent) != 0 {
			t.Fatalf("typed into a pane whose state is unknown: %+v", drv.sent)
		}
	})
	t.Run("shell still shows the old empty box", func(t *testing.T) {
		deps, drv, cp := parkFixture(t, "p-shell", emptyPromptScreen)
		drv.panes[0].FgName = "zsh"
		slot := &activeRecoveredSlot{Candidate: recoveryCandidate{PaneID: "p-shell", Project: "p-shell"}}
		if parkRecoveredSlot(context.Background(), deps, slot, cp, &RecoveryRunSummary{}) || len(drv.sent) != 0 {
			t.Fatalf("typed /exit into a shell: %+v", drv.sent)
		}
	})
}

func TestParkRefusesUnscriptedEmptyCapture(t *testing.T) {
	deps, drv, cp := parkFixture(t, "p-unscripted", emptyPromptScreen)
	delete(drv.captures, "p-unscripted")
	slot := &activeRecoveredSlot{Candidate: recoveryCandidate{PaneID: "p-unscripted", Project: "p-unscripted"}}
	if parkRecoveredSlot(context.Background(), deps, slot, cp, &RecoveryRunSummary{}) || len(drv.sent) != 0 {
		t.Fatalf("parkRecoveredSlot typed /exit on empty unscripted capture: %+v", drv.sent)
	}
	wd := watchdogDeps{paths: deps.paths, driver: drv, now: deps.now, sleep: deps.sleep, isProcessAlive: deps.isProcessAlive}
	if parkWatchdogVictim(context.Background(), wd, cp) || len(drv.sent) != 0 {
		t.Fatalf("parkWatchdogVictim typed /exit on empty unscripted capture: %+v", drv.sent)
	}
}
