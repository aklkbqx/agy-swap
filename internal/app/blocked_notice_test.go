package app

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLiveBlockedNotifierNeverWritesTerminalAndPublishesOnce(t *testing.T) {
	base := time.Date(2026, 12, 5, 11, 40, 0, 0, time.UTC)
	var mu sync.Mutex
	var published []string
	n := newLiveBlockedNotifier(func(status, reason string) {
		mu.Lock()
		defer mu.Unlock()
		published = append(published, status+"|"+reason)
	})

	// Two watchers (log watcher + PTY banner watcher) share one notifier and see
	// the same 429 at nearly the same time.
	if !n.notify("no_candidate", "no candidate meets switch_in_pct (>= 25%)", base) {
		t.Fatal("first blocked notice must publish")
	}
	if n.notify("no_candidate", "no candidate meets switch_in_pct (>= 25%)", base.Add(200*time.Millisecond)) {
		t.Fatal("duplicate notice from second watcher must be suppressed")
	}
	if !n.notify("model_mismatch", "no backup account can run Gemini 4 Neon", base.Add(time.Second)) {
		t.Fatal("changed status must publish immediately")
	}
	n.clear()
	n.clear() // idempotent

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"no_candidate|no candidate meets switch_in_pct (>= 25%)",
		"model_mismatch|no backup account can run Gemini 4 Neon",
		"|",
	}
	if strings.Join(published, ";") != strings.Join(want, ";") {
		t.Fatalf("published = %q, want %q", published, want)
	}
}

func TestLiveBlockedNotifierConcurrentSafe(t *testing.T) {
	var count sync.Map
	n := newLiveBlockedNotifier(func(status, _ string) {
		v, _ := count.LoadOrStore(status, new(int64))
		_ = v
	})
	now := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n.notify("no_candidate", "r", now.Add(time.Duration(i)*time.Millisecond))
			if i%4 == 0 {
				n.clear()
			}
		}(i)
	}
	wg.Wait()
}

func TestPublishSessionBlockedStateWritesAndClearsRecord(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	s := &runNowSession{cwd: "/tmp/work", sessionStateOwned: true, sessionStartedAt: isoTime(time.Now().UTC())}
	pid := 4242

	a.publishSessionBlockedState(s, pid, "a@example.invalid", 1, "no_candidate", "no candidate meets switch_in_pct (>= 25%)")
	rec, ok := readSessionStateRecordForPID(a.paths, pid)
	if !ok {
		t.Fatal("expected session state record after publish")
	}
	if rec.State != "blocked" || rec.WaitReason != "no_candidate" || !strings.Contains(rec.BlockedReason, "switch_in_pct") || rec.Account != "a@example.invalid" || rec.SwapCount != 1 {
		t.Fatalf("unexpected blocked record: %+v", rec)
	}

	a.publishSessionBlockedState(s, pid, "a@example.invalid", 1, "", "")
	rec, ok = readSessionStateRecordForPID(a.paths, pid)
	if !ok || rec.State != "active" || rec.WaitReason != "" || rec.BlockedReason != "" {
		t.Fatalf("expected cleared active record, got %+v ok=%v", rec, ok)
	}

	// Sessions that do not own a state file must never write one.
	notOwned := &runNowSession{}
	a.publishSessionBlockedState(notOwned, 5151, "a@example.invalid", 0, "no_candidate", "x")
	if _, ok := readSessionStateRecordForPID(a.paths, 5151); ok {
		t.Fatal("non-owned session must not write a state file")
	}
}

func TestStatuslineShowsSupervisorBlockedState(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	pid := os.Getpid()
	if err := WriteSessionStateFile(a.paths, SessionStateRecord{
		PID:           pid,
		Account:       "a@example.invalid",
		State:         "blocked",
		WaitReason:    "no_candidate",
		BlockedReason: "no candidate meets switch_in_pct (>= 25%)",
		UpdatedAt:     isoTime(time.Now().UTC()),
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(supervisorPIDEnv, strconv.Itoa(pid))
	got := a.statuslineFromInput(map[string]any{"email": "a@example.invalid"})
	if !strings.Contains(got, "auto-swap paused (no_candidate)") {
		t.Fatalf("statusline missing blocked segment: %q", got)
	}

	// Stale record (older than the freshness window) is ignored.
	if err := WriteSessionStateFile(a.paths, SessionStateRecord{
		PID:        pid,
		State:      "blocked",
		WaitReason: "no_candidate",
		UpdatedAt:  isoTime(time.Now().UTC().Add(-time.Hour)),
	}); err != nil {
		t.Fatal(err)
	}
	if got := a.statuslineFromInput(map[string]any{"email": "a@example.invalid"}); strings.Contains(got, "paused") {
		t.Fatalf("stale blocked record must not render: %q", got)
	}

	// No supervisor env -> no blocked segment.
	t.Setenv(supervisorPIDEnv, "")
	if got := a.statuslineFromInput(map[string]any{"email": "a@example.invalid"}); strings.Contains(got, "paused") {
		t.Fatalf("unsupervised statusline must not render blocked segment: %q", got)
	}
}

func TestWithSupervisorPIDEnvReplacesInherited(t *testing.T) {
	env := withSupervisorPIDEnv([]string{"PATH=/usr/bin", supervisorPIDEnv + "=1"}, 99)
	joined := strings.Join(env, "\n")
	if strings.Count(joined, supervisorPIDEnv+"=") != 1 || !strings.Contains(joined, supervisorPIDEnv+"=99") {
		t.Fatalf("env = %q", env)
	}
}

// Guard: the legacy terminal notifier still formats for non-live callers.
func TestTerminalBlockedNotifierStillFormats(t *testing.T) {
	var buf bytes.Buffer
	n := newReactiveBlockedNotifier(&buf, false, false)
	if !n.notify("circuit_open", "safety halt", time.Now()) || !strings.Contains(buf.String(), "auto-swap paused (circuit_open)") {
		t.Fatalf("terminal notifier output = %q", buf.String())
	}
}

// A block that persists keeps the same status and reason. The published
// record must be refreshed each notice interval, or the statusline drops the
// "paused" segment after blockedStateFreshness while agy-swap is still blocked.
func TestLiveBlockedNotifierRefreshesPersistentBlock(t *testing.T) {
	base := time.Date(2026, 12, 5, 11, 40, 0, 0, time.UTC)
	var mu sync.Mutex
	var published []string
	n := newLiveBlockedNotifier(func(status, reason string) {
		mu.Lock()
		defer mu.Unlock()
		published = append(published, status)
	})
	n.notify("no_candidate", "r", base)
	n.notify("no_candidate", "r", base.Add(reactiveBlockedNoticeInterval/2))
	n.notify("no_candidate", "r", base.Add(reactiveBlockedNoticeInterval+time.Second))
	mu.Lock()
	defer mu.Unlock()
	if len(published) != 2 {
		t.Fatalf("persistent block must republish once per interval, published=%q", published)
	}
}

// notify and clear may race from different watchers; the last published
// record must match the notifier's final state.
func TestLiveBlockedNotifierPublishOrderMatchesState(t *testing.T) {
	for i := 0; i < 50; i++ {
		var mu sync.Mutex
		last := "unset"
		n := newLiveBlockedNotifier(func(status, _ string) {
			time.Sleep(time.Millisecond)
			mu.Lock()
			last = status
			mu.Unlock()
		})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); n.notify("no_candidate", "r", time.Now()) }()
		go func() { defer wg.Done(); n.clear() }()
		wg.Wait()
		n.mu.Lock()
		want := n.lastStatus
		n.mu.Unlock()
		mu.Lock()
		got := last
		mu.Unlock()
		if got == "unset" {
			continue // clear ran first with nothing to clear, then notify published
		}
		if got != want {
			t.Fatalf("iteration %d: last published %q, notifier state %q", i, got, want)
		}
	}
}
