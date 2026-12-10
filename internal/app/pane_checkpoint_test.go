package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPaneCheckpointAtomicWriteReadListAndTraversalGuard(t *testing.T) {
	paths := testPaths(t)

	for _, bad := range []string{"", ".", "..", "../evil", "a/b", `a\b`, "pane id", strings.Repeat("a", 129)} {
		if _, ok := safePaneCheckpointFilename(bad); ok {
			t.Fatalf("expected %q to be rejected by safePaneCheckpointFilename", bad)
		}
		err := WritePaneCheckpoint(paths, PaneCheckpoint{PaneID: bad, TurnState: "working"})
		if err == nil {
			t.Fatalf("expected WritePaneCheckpoint(%q) to fail", bad)
		}
	}

	cwd := filepath.Join(t.TempDir(), "alpha-repo")
	if err := os.MkdirAll(filepath.Join(cwd, ".task-brain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".task-brain", "feature-list.json"), []byte(`{"features":[{"id":"F-1","bead":"bead-99","status":"in_progress","updated_at":"2026-12-09T10:00:00Z"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := detectActiveTBTaskID(cwd); got != "bead-99" {
		t.Fatalf("detectActiveTBTaskID = %q, want bead-99", got)
	}

	older := PaneCheckpoint{
		PaneID:         "pane_01",
		InSysHold:      true,
		ConversationID: "11111111-1111-1111-1111-111111111111",
		CWD:            cwd,
		TurnState:      "working",
		PID:            42001,
		UpdatedAt:      "2026-12-09T10:00:00Z",
	}
	newer := PaneCheckpoint{
		PaneID:         "pane_02",
		InSysHold:      true,
		ConversationID: "22222222-2222-2222-2222-222222222222",
		CWD:            cwd,
		TurnState:      "waiting",
		WaitDetail:     "ask_question",
		PID:            42002,
		UpdatedAt:      "2026-12-09T11:00:00Z",
	}
	if err := WritePaneCheckpoint(paths, older); err != nil {
		t.Fatalf("WritePaneCheckpoint older: %v", err)
	}
	if err := WritePaneCheckpoint(paths, newer); err != nil {
		t.Fatalf("WritePaneCheckpoint newer: %v", err)
	}

	got, ok := ReadPaneCheckpoint(paths, "pane_02")
	if !ok {
		t.Fatal("ReadPaneCheckpoint(pane_02) returned false")
	}
	if got.TurnState != "waiting_user" || got.Project != "alpha-repo" || got.WaitDetail != "ask_question" {
		t.Fatalf("unexpected ReadPaneCheckpoint result: %+v", got)
	}

	listed, err := ListPaneCheckpoints(paths)
	if err != nil {
		t.Fatalf("ListPaneCheckpoints: %v", err)
	}
	if len(listed) != 2 || listed[0].PaneID != "pane_02" || listed[1].PaneID != "pane_01" {
		t.Fatalf("unexpected ListPaneCheckpoints order/count: %+v", listed)
	}

	// PruneDeadSessionStateFiles must NEVER delete pane checkpoints.
	if pruned, err := PruneDeadSessionStateFiles(paths); err != nil || pruned != 0 {
		t.Fatalf("PruneDeadSessionStateFiles = (%d, %v), want (0, nil)", pruned, err)
	}
	if _, ok := ReadPaneCheckpoint(paths, "pane_01"); !ok {
		t.Fatal("pane_01 checkpoint disappeared after PruneDeadSessionStateFiles")
	}
}

func TestPaneCheckpointTurnLifecycleAndWaitingUserPreservation(t *testing.T) {
	paths := testPaths(t)
	a := &Application{paths: paths}

	var mu sync.Mutex
	var synced []sysHoldPaneSyncPayload
	syncDone := make(chan struct{}, 8)

	tracker := newPaneCheckpointTrackerWithDeps(
		paths,
		paths.Home,
		os.Getpid(),
		"abcd1234abcd1234abcd1234abcd1234",
		true,
		"/tmp/project-x",
		false,
		func(_ context.Context, p sysHoldPaneSyncPayload) error {
			mu.Lock()
			synced = append(synced, p)
			mu.Unlock()
			select {
			case syncDone <- struct{}{}:
			default:
			}
			return nil
		},
		time.Now,
	)
	defer tracker.Close()

	convID := "12345678-1234-1234-1234-1234567890ab"
	tracker.RecordLaunch("owner@example.invalid", "/tmp/project-x", "", "", false)

	st := &childLogWatchState{
		onTurnStateChange: tracker.RecordTurnState,
	}
	trig := &childTrigger{}
	model := &sessionModel{}
	retried := newRetriedErrorGate()
	swarm := newSwarmWorkerQuotaTracker()
	guard := newReactiveGuardCache()

	feed := func(line string) {
		a.handleChildLogLine(context.Background(), st, line, time.Now(), "owner@example.invalid", model, trig, retried, swarm, guard, nil)
	}

	feed("I1210 02:48:18.343238 2942 server.go:1368] Created conversation " + convID + " (backend=BACKEND_TYPE_UNSPECIFIED)")
	feed("I1210 02:48:18.344970 2942 server.go:2011] Sending user message to conversation " + convID + " (items=1, media=0)")
	feed("I1210 02:48:19.313922 3088 http_helpers.go:818] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse")

	cp, ok := ReadPaneCheckpoint(paths, "abcd1234abcd1234abcd1234abcd1234")
	if !ok || cp.TurnState != "working" || cp.ConversationID != convID {
		t.Fatalf("expected working checkpoint with convID, got ok=%v cp=%+v", ok, cp)
	}

	// Surfacing ask_question followed by Stream completed MUST keep turn_state=waiting_user!
	feed("I1210 02:50:02.418711 3086 conversation_manager.go:2071] Surfacing ask_question at step 35")
	feed("I1210 02:50:02.500000 3086 server.go:2100] Stream completed for " + convID)

	cp, ok = ReadPaneCheckpoint(paths, "abcd1234abcd1234abcd1234abcd1234")
	if !ok || cp.TurnState != "waiting_user" || cp.WaitDetail != "ask_question" {
		t.Fatalf("expected waiting_user preserved across Stream completed, got ok=%v cp=%+v", ok, cp)
	}

	// Next user message clears waiting_user -> working -> Stream completed transitions to idle.
	feed("I1210 02:51:00.000000 2942 server.go:2011] Sending user message to conversation " + convID + " (items=1, media=0)")
	feed("I1210 02:51:01.000000 3088 http_helpers.go:818] URL: https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse")
	feed("I1210 02:51:05.000000 3086 server.go:2100] Stream completed for " + convID)

	cp, ok = ReadPaneCheckpoint(paths, "abcd1234abcd1234abcd1234abcd1234")
	if !ok || cp.TurnState != "idle" || cp.WaitDetail != "" || cp.CleanExit {
		t.Fatalf("expected idle non-clean checkpoint after normal turn, got ok=%v cp=%+v", ok, cp)
	}

	tracker.MarkCleanExit()
	cp, ok = ReadPaneCheckpoint(paths, "abcd1234abcd1234abcd1234abcd1234")
	if !ok || !cp.CleanExit || cp.TurnState != "idle" {
		t.Fatalf("expected CleanExit=true after MarkCleanExit, got ok=%v cp=%+v", ok, cp)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(synced) == 0 {
		t.Fatal("expected SysHold pane sync calls")
	}
	var sawWaiting, sawWorking, sawIdle bool
	for _, s := range synced {
		switch mapTurnStateToSysHoldStatus(s.TurnState, s.CleanExit) {
		case "waiting":
			if s.WaitDetail == "ask_question" && s.ConvID == convID {
				sawWaiting = true
			}
		case "working":
			if s.ConvID == convID {
				sawWorking = true
			}
		case "idle":
			if s.CleanExit {
				sawIdle = true
			}
		}
	}
	if !sawWorking || !sawWaiting || !sawIdle {
		t.Fatalf("expected working, waiting(ask_question), and clean idle syncs; got %+v", synced)
	}
}

func TestPaneCheckpointRejectsUnsafeTBTaskIDAndSerializesSessionUpdates(t *testing.T) {
	paths := testPaths(t)
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cwd, ".task-brain"), 0o755); err != nil {
		t.Fatal(err)
	}
	malicious := `{"features":[{"id":"evil\nid;rm -rf /","status":"in_progress","updated_at":"2026-12-09T10:00:00Z"}]}`
	if err := os.WriteFile(filepath.Join(cwd, ".task-brain", "feature-list.json"), []byte(malicious), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := detectActiveTBTaskID(cwd); got != "" {
		t.Fatalf("expected unsafe TBTaskID rejected, got %q", got)
	}

	// Concurrent UpdateSessionStateFields + tracker RecordTurnState + RecordChildPID must never lose fields.
	pid := 77111
	if err := WriteSessionStateFile(paths, SessionStateRecord{
		PID:                  pid,
		Account:              "owner@example.invalid",
		State:                "active",
		SupportsManualSwitch: true,
	}); err != nil {
		t.Fatal(err)
	}
	tracker := newPaneCheckpointTrackerWithDeps(paths, paths.Home, pid, "pane_race", false, cwd, true, nil, time.Now)
	defer tracker.Close()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				tracker.RecordChildPID(88000 + idx)
				tracker.RecordTurnState("11111111-1111-1111-1111-111111111111", "working", "", "")
			} else {
				_ = UpdateSessionStateFields(paths, pid, func(sr *SessionStateRecord) {
					sr.PendingSwitchEmail = "next@example.invalid"
				})
			}
		}(i)
	}
	wg.Wait()

	rec, ok := readSessionStateRecordForPID(paths, pid)
	if !ok {
		t.Fatal("expected session state record")
	}
	if rec.Account != "owner@example.invalid" || rec.PaneID != "pane_race" || rec.ChildPID == 0 || rec.PendingSwitchEmail != "next@example.invalid" {
		t.Fatalf("lost concurrent update fields in session state: %+v", rec)
	}
}
