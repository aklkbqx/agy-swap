package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSwarmWorkerQuotaTrackerPausedWorkersAndConcurrency(t *testing.T) {
	var nilTracker *swarmWorkerQuotaTracker
	if got := nilTracker.PausedWorkers(); got != 0 {
		t.Fatalf("nil tracker PausedWorkers() = %d, want 0", got)
	}
	nilTracker.Clear()

	base := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	tracker := newSwarmWorkerQuotaTracker()

	tracker.observe("I1202 12:00:01.000000 11111 quota_pause.go:49] native swarm: coordinator ran out of quota; it sits out", base)
	if got := tracker.PausedWorkers(); got != 0 {
		t.Fatalf("coordinator pause should not be counted, got %d", got)
	}

	tracker.observe("I1202 12:00:02.000000 22222 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out", base.Add(time.Second))
	tracker.observe("I1202 12:00:03.000000 33333 quota_pause.go:49] native swarm: worker-a ran out of quota; it sits out", base.Add(2*time.Second))
	tracker.observe("I1202 12:00:04.000000 44444 quota_pause.go:49] native swarm: worker-b ran out of quota; it sits out", base.Add(3*time.Second))
	if got := tracker.PausedWorkers(); got != 2 {
		t.Fatalf("PausedWorkers() = %d, want 2 distinct workers", got)
	}

	tracker.Clear()
	if got := tracker.PausedWorkers(); got != 0 {
		t.Fatalf("PausedWorkers() after Clear() = %d, want 0", got)
	}
	errLine := "E1202 12:00:04.010000 44444 errorreport.go:282] transport error (ResourceExhausted, HTTP 429): Third-party quota reached."
	if tracker.suppresses(errLine, agyErrClassQuota, base.Add(4*time.Second)) {
		t.Fatal("expected suppresses() to return false after Clear()")
	}

	// Concurrent race check across observe, suppresses, PausedWorkers, and Clear.
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 50 {
				line := fmt.Sprintf("I1202 12:00:05.000000 %d quota_pause.go:49] native swarm: worker-%d ran out of quota", 1000+id*100+i, id)
				tracker.observe(line, base.Add(time.Duration(i)*time.Millisecond))
				_ = tracker.suppresses(errLine, agyErrClassQuota, base.Add(time.Duration(i)*time.Millisecond))
				_ = tracker.PausedWorkers()
				if i%17 == 0 {
					tracker.Clear()
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestSwarmActivityProbeMtimeGatedAndDeduped(t *testing.T) {
	home := t.TempDir()
	convID := "11111111-2222-3333-4444-555555555555"
	worker1ID := "aaaaaaaa-1111-2222-3333-444444444444"
	worker2ID := "bbbbbbbb-1111-2222-3333-444444444444"
	standaloneAliveID := "cccccccc-1111-2222-3333-444444444444"
	standaloneDoneID := "dddddddd-1111-2222-3333-444444444444"

	sysDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated")
	swarmDir := filepath.Join(sysDir, "swarm")
	subDir := filepath.Join(sysDir, "subagents")
	if err := os.MkdirAll(swarmDir, 0o700); err != nil {
		t.Fatalf("mkdir swarm: %v", err)
	}
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatalf("mkdir subagents: %v", err)
	}

	tracker := newSwarmWorkerQuotaTracker()
	probe := newSwarmActivityProbe(home, tracker)

	// Before any swarm files exist, snapshot is empty.
	if got := probe.Snapshot(convID); got != (SwarmActivitySnapshot{}) {
		t.Fatalf("initial Snapshot = %+v, want zero", got)
	}

	writeFileTest(t, filepath.Join(swarmDir, "swarm.json"), `{"swarm_id":"99999999-1111-2222-3333-444444444444","title":"Test Swarm"}`)
	membersPath := filepath.Join(swarmDir, "members.json")
	writeFileTest(t, membersPath, fmt.Sprintf(`[
		{"name":"coordinator","role":"coordinator","status":"working","wake_mode":"working","conversation_id":%q},
		{"name":"monitor","role":"monitor","status":"working","wake_mode":"working","conversation_id":"eeeeeeee-1111-2222-3333-444444444444"},
		{"name":"narrator","role":"narrator","status":"working","wake_mode":"working","conversation_id":"ffffffff-1111-2222-3333-444444444444"},
		{"name":"worker-a","role":"worker","status":"working","wake_mode":"working","conversation_id":%q},
		{"name":"worker-b","role":"worker","status":"waiting","wake_mode":"working","conversation_id":%q},
		{"name":"worker-idle","role":"worker","status":"waiting","wake_mode":"waiting","conversation_id":"12121212-1111-2222-3333-444444444444"},
		{"name":"worker-dead","role":"worker","status":"killed","wake_mode":"working","killed":true,"conversation_id":"34343434-1111-2222-3333-444444444444"}
	]`, convID, worker1ID, worker2ID))

	// Duplicate subagent entry sharing worker-a's conversationId must NOT double-count.
	writeFileTest(t, filepath.Join(subDir, "dup-worker.json"), fmt.Sprintf(`{"conversationId":%q,"state":"SUBAGENT_STATE_ALIVE","subagentDescriptor":{"typeName":"worker","role":"worker-a"}}`, worker1ID))
	subAlivePath := filepath.Join(subDir, "standalone-alive.json")
	writeFileTest(t, subAlivePath, fmt.Sprintf(`{"conversationId":%q,"state":"SUBAGENT_STATE_ALIVE","subagentDescriptor":{"typeName":"investigator","role":"investigator"}}`, standaloneAliveID))
	writeFileTest(t, filepath.Join(subDir, "standalone-done.json"), fmt.Sprintf(`{"conversationId":%q,"state":"SUBAGENT_STATE_COMPLETED","subagentDescriptor":{"typeName":"helper","role":"helper"}}`, standaloneDoneID))

	tracker.observe("I1202 12:00:02.000000 55555 quota_pause.go:49] native swarm: worker-b ran out of quota", time.Now())

	snap := probe.Snapshot(convID)
	want := SwarmActivitySnapshot{
		ActiveWorkers:   2,
		ActiveSubagents: 1,
		PausedWorkers:   1,
		HasSwarm:        true,
	}
	if snap != want {
		t.Fatalf("Snapshot() = %+v, want %+v", snap, want)
	}
	reloadsAfterFirst := probe.diskReloadCount

	// Repeated call with unchanged files MUST hit the mtime gate (zero disk reloads).
	snap2 := probe.Snapshot(convID)
	if snap2 != want {
		t.Fatalf("cached Snapshot() = %+v, want %+v", snap2, want)
	}
	if probe.diskReloadCount != reloadsAfterFirst {
		t.Fatalf("expected mtime gate to skip disk reload, reloads went %d -> %d", reloadsAfterFirst, probe.diskReloadCount)
	}

	// Updating tracker updates PausedWorkers immediately without disk reload.
	tracker.observe("I1202 12:00:03.000000 66666 quota_pause.go:49] native swarm: worker-a ran out of quota", time.Now())
	snapPaused := probe.Snapshot(convID)
	if snapPaused.PausedWorkers != 2 {
		t.Fatalf("PausedWorkers = %d, want 2", snapPaused.PausedWorkers)
	}
	if probe.diskReloadCount != reloadsAfterFirst {
		t.Fatalf("tracker update should not force disk reload, got %d vs %d", probe.diskReloadCount, reloadsAfterFirst)
	}

	// Updating members.json with newer mtime & changed worker count triggers reload.
	future := time.Now().Add(2 * time.Second)
	writeFileTest(t, membersPath, fmt.Sprintf(`[
		{"name":"coordinator","role":"coordinator","status":"working","wake_mode":"working","conversation_id":%q},
		{"name":"worker-a","role":"worker","status":"waiting","wake_mode":"waiting","conversation_id":%q}
	]`, convID, worker1ID))
	if err := os.Chtimes(membersPath, future, future); err != nil {
		t.Fatalf("chtimes members: %v", err)
	}
	snap3 := probe.Snapshot(convID)
	if snap3.ActiveWorkers != 0 || snap3.ActiveSubagents != 1 {
		t.Fatalf("after members update Snapshot() = %+v, want ActiveWorkers=0 ActiveSubagents=1", snap3)
	}
	if probe.diskReloadCount != reloadsAfterFirst+1 {
		t.Fatalf("expected exactly one reload after members edit, got %d", probe.diskReloadCount)
	}

	// In-place edit to subagent JSON (same dir entry, updated file mtime) also triggers reload.
	writeFileTest(t, subAlivePath, fmt.Sprintf(`{"conversationId":%q,"state":"SUBAGENT_STATE_COMPLETED"}`, standaloneAliveID))
	future2 := future.Add(2 * time.Second)
	if err := os.Chtimes(subAlivePath, future2, future2); err != nil {
		t.Fatalf("chtimes subagent: %v", err)
	}
	snap4 := probe.Snapshot(convID)
	if snap4.ActiveSubagents != 0 {
		t.Fatalf("after subagent completion ActiveSubagents = %d, want 0", snap4.ActiveSubagents)
	}
	if probe.diskReloadCount != reloadsAfterFirst+2 {
		t.Fatalf("expected reload after subagent file edit, got %d", probe.diskReloadCount)
	}
}

func TestComputeSwarmDrainThresholdPct(t *testing.T) {
	cases := []struct {
		name string
		base int
		snap SwarmActivitySnapshot
		want int
	}{
		{
			name: "no active workers returns base unchanged",
			base: 12,
			snap: SwarmActivitySnapshot{HasSwarm: true, PausedWorkers: 2},
			want: 12,
		},
		{
			name: "single worker applies +8 floor",
			base: 12,
			snap: SwarmActivitySnapshot{ActiveWorkers: 1, HasSwarm: true},
			want: 20,
		},
		{
			name: "3 active workers+subagents uses +3*N",
			base: 12,
			snap: SwarmActivitySnapshot{ActiveWorkers: 2, ActiveSubagents: 1, HasSwarm: true},
			want: 21,
		},
		{
			name: "6 active workers+subagents scales linearly",
			base: 12,
			snap: SwarmActivitySnapshot{ActiveWorkers: 4, ActiveSubagents: 2, HasSwarm: true},
			want: 30,
		},
		{
			name: "large swarm caps at 35 pct",
			base: 12,
			snap: SwarmActivitySnapshot{ActiveWorkers: 8, ActiveSubagents: 2, HasSwarm: true},
			want: 35,
		},
		{
			name: "negative counts clamped safely to zero",
			base: 15,
			snap: SwarmActivitySnapshot{ActiveWorkers: -1, ActiveSubagents: 0},
			want: 15,
		},
		{
			name: "user base threshold above 35 pct is never lowered when workers become active",
			base: 40,
			snap: SwarmActivitySnapshot{ActiveWorkers: 2, ActiveSubagents: 1, HasSwarm: true},
			want: 40,
		},
		{
			name: "user base threshold equal to 35 pct stays 35 pct",
			base: 35,
			snap: SwarmActivitySnapshot{ActiveWorkers: 3, HasSwarm: true},
			want: 35,
		},
		{
			name: "standalone subagents without swarm do not inflate threshold",
			base: 12,
			snap: SwarmActivitySnapshot{ActiveWorkers: 0, ActiveSubagents: 5, HasSwarm: false},
			want: 12,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := computeSwarmDrainThresholdPct(tc.base, tc.snap); got != tc.want {
				t.Fatalf("computeSwarmDrainThresholdPct(%d, %+v) = %d, want %d", tc.base, tc.snap, got, tc.want)
			}
		})
	}
}

func TestSwarmActivityProbeParsesWrappedMembersMapAndDeduplicatesWorkers(t *testing.T) {
	home := t.TempDir()
	convID := "c34656c4-4750-44d9-9aa7-a9183c1560be"
	swarmDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "swarm")
	subDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "subagents")

	workerWorking := "ee7ee90e-2ed1-4ca6-9384-d06bd825c215"
	workerSleeping := "d3be1f42-3ad7-4821-b980-6a72d8b3587d"
	monitorID := "c5401c97-6fa5-44a1-89b8-dfe7f7a4b61f"
	killedID := "ccc14bc3-f105-4e5e-a7ff-3f802e558ae0"

	writeFileTest(t, filepath.Join(swarmDir, "swarm.json"), `{"swarm_id":"99999999-1111-2222-3333-444444444444","title":"Map Schema Swarm"}`)
	writeFileTest(t, filepath.Join(swarmDir, "members.json"), fmt.Sprintf(`{
		"members": {
			"coordinator": {"conversation_id": %q, "role": "coordinator", "phase": "RUNNING", "wake_mode": "mentions", "killed": false},
			"monitor": {"conversation_id": %q, "role": "worker", "phase": "RUNNING", "wake_mode": "mentions", "killed": false},
			"security-infra": {"conversation_id": %q, "role": "worker", "phase": "RUNNING", "wake_mode": "mentions", "killed": false},
			"backend-engine": {"conversation_id": %q, "role": "worker", "phase": "RUNNING", "wake_mode": "working", "killed": false},
			"frontend-ux": {"conversation_id": %q, "role": "worker", "phase": "KILLED", "wake_mode": "working", "killed": true}
		}
	}`, convID, monitorID, workerSleeping, workerWorking, killedID))

	for _, id := range []string{workerWorking, workerSleeping, monitorID} {
		writeFileTest(t, filepath.Join(subDir, id+".json"), fmt.Sprintf(`{"conversationId":%q,"state":"SUBAGENT_STATE_ALIVE"}`, id))
	}
	writeFileTest(t, filepath.Join(subDir, killedID+".json"), fmt.Sprintf(`{"conversationId":%q,"state":"SUBAGENT_STATE_KILLED"}`, killedID))

	probe := newSwarmActivityProbe(home, newSwarmWorkerQuotaTracker())
	got := probe.Snapshot(convID)
	want := SwarmActivitySnapshot{
		ActiveWorkers:   1,
		ActiveSubagents: 0,
		PausedWorkers:   0,
		HasSwarm:        true,
	}
	if got != want {
		t.Fatalf("Snapshot() = %+v, want %+v", got, want)
	}
	if empty := parseSwarmMembersJSON([]byte(`{"members":{}}`), nil); len(empty) != 0 {
		t.Fatalf("empty wrapped members map parsed %d bogus entries: %+v", len(empty), empty)
	}
}

func writeFileTest(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
