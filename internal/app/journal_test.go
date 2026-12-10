package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestJournalPathRedactionAndRotation(t *testing.T) {
	paths := testPaths(t)
	if got := paths.JournalDirPath(); got == "" {
		t.Fatal("JournalDirPath() returned empty")
	}

	ev := journalEvent{
		Schema:     journalSchema,
		At:         isoTime(time.Now().UTC()),
		PID:        4242,
		Attempt:    1,
		Stage:      "trigger",
		Event:      "fired",
		Account:    "alpha@example.invalid",
		Target:     "beta@example.invalid",
		Outcome:    "Bearer ya29.secret_access_token_value failed",
		DurationMs: 12,
		Data: map[string]any{
			"source":        "log_line",
			"access_token":  "ya29.must_not_appear",
			"refresh_token": "1//must_not_appear",
			"prompt":        "secret user prompt text",
			"user_input":    "should be dropped",
			"detail":        "token=1//abc1234567890 sk-ant-secret-key-9999 AIzaSySecretKey123456",
		},
	}
	if err := AppendSupervisorJournal(paths, ev); err != nil {
		t.Fatalf("AppendSupervisorJournal failed: %v", err)
	}

	activePath := filepath.Join(paths.JournalDirPath(), defaultJournalFileName)
	rawBytes, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatalf("read journal: %v", err)
	}
	raw := string(rawBytes)
	for _, leaked := range []string{"ya29.", "1//", "must_not_appear", "secret user prompt", "should be dropped", "sk-ant-", "AIzaSy"} {
		if strings.Contains(raw, leaked) {
			t.Fatalf("journal leaked sensitive substring %q in %s", leaked, raw)
		}
	}
	if !strings.Contains(raw, "[redacted]") {
		t.Fatalf("expected scrubbed values to contain [redacted], got %s", raw)
	}
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(activePath)
		if statErr != nil {
			t.Fatalf("stat journal: %v", statErr)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("journal mode = %o, want 0600", perm)
		}
	}

	// Verify bounded size rotation keeps active + <= maxJournalBackups files.
	for i := 0; i < 60; i++ {
		err := appendSupervisorJournalWithLimit(paths, journalEvent{
			Schema:  journalSchema,
			At:      isoTime(time.Now().UTC()),
			PID:     1000 + i,
			Stage:   "resolve",
			Event:   "candidate_summary",
			Outcome: strings.Repeat("x", 180),
		}, 1024)
		if err != nil {
			t.Fatalf("rotate write %d failed: %v", i, err)
		}
	}
	entries, readDirErr := os.ReadDir(paths.JournalDirPath())
	if readDirErr != nil {
		t.Fatalf("readdir journal: %v", readDirErr)
	}
	jsonlCount := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), defaultJournalFileName) {
			jsonlCount++
		}
	}
	if jsonlCount > maxJournalBackups+1 {
		t.Fatalf("rotated journal file count = %d, want <= %d", jsonlCount, maxJournalBackups+1)
	}
}

func TestJournalConcurrentWritesAndLogsCommandFilter(t *testing.T) {
	f := newCLIFixture(t, "alpha@example.invalid", "beta@example.invalid")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			f.a.traceJournal("boot_gate", "acquired", "alpha@example.invalid", "", "ok", idx, int64(10+idx), map[string]any{
				"wait_reason": "launch_gap",
				"pid_tag":     100 + idx,
			})
		}(i)
	}
	wg.Wait()
	f.a.traceJournal("trigger", "fired", "beta@example.invalid", "", "quota", 0, 0, map[string]any{
		"source": "pty_banner",
		"family": "gemini",
	})

	events, err := readSupervisorJournal(f.paths, journalFilter{Stage: "boot_gate", Limit: 50})
	if err != nil {
		t.Fatalf("readSupervisorJournal failed: %v", err)
	}
	if len(events) != 8 {
		t.Fatalf("expected 8 boot_gate events, got %d", len(events))
	}

	f.out.Reset()
	f.errOut.Reset()
	code := f.a.Run(context.Background(), []string{"logs", "--stage", "trigger", "--limit", "5", "--json"})
	if code != 0 {
		t.Fatalf("agy-swap logs failed (%d): %s", code, f.errOut.String())
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Count  int            `json:"count"`
			Events []journalEvent `json:"events"`
		} `json:"data"`
	}
	if err := json.Unmarshal(f.out.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal logs json: %v (%s)", err, f.out.String())
	}
	if !env.OK || env.Data.Count != 1 || env.Data.Events[0].Data["source"] != "pty_banner" {
		t.Fatalf("unexpected logs json payload: %+v", env)
	}
}

func TestBootGateLeaseCapturesWaitPhaseBreakdown(t *testing.T) {
	overrideBootGateTimingsForTest(t)
	t.Setenv("AGY_SWAP_DISABLE_BOOT_GATE", "")
	paths := testPaths(t)

	var probes int
	probeHostMemoryFunc = func() HostMemorySnapshot {
		probes++
		if probes == 1 {
			return HostMemorySnapshot{Supported: true, TotalMemMB: 16384, SwapUsedMB: 7500, VMPressureLevel: vmPressureCritical}
		}
		return HostMemorySnapshot{Supported: true, TotalMemMB: 16384, SwapUsedMB: 1024, VMPressureLevel: vmPressureNormal}
	}

	// First boot writes boot-gate.json so the second boot experiences both
	// critical VM backoff and launch_gap.
	lease1, err := AcquireBootGate(context.Background(), paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  2500,
		HoldCapMs: 3000,
	})
	if err != nil {
		t.Fatalf("first AcquireBootGate failed: %v", err)
	}
	stats1 := lease1.WaitStats()
	if stats1.CritMs <= 0 {
		t.Fatalf("expected CritMs > 0 when first probe hit critical pressure, got %+v", stats1)
	}
	lease1.Release()

	lease2, err := AcquireBootGate(context.Background(), paths, BootGateOptions{
		Enabled:   true,
		MinGapMs:  2500,
		HoldCapMs: 3000,
	})
	if err != nil {
		t.Fatalf("second AcquireBootGate failed: %v", err)
	}
	stats2 := lease2.WaitStats()
	lease2.Release()
	if stats2.GapMs <= 0 || stats2.WaitReason != "launch_gap" {
		t.Fatalf("expected launch_gap WaitStats with GapMs > 0, got %+v", stats2)
	}
}

func TestResolveLogsCandidateRejectionsAndCircuitTrip(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	now := time.Now().UTC()
	accs := NewAccounts()
	accs.Set("alpha@example.invalid", seedFamilyQuotaAccount("alpha@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now))
	accs.Set("beta@example.invalid", seedFamilyQuotaAccount("beta@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, 0, now))
	if err := a.store.Save(accs); err != nil {
		t.Fatal(err)
	}

	res := a.resolveOrAttemptAutoSwapFor(context.Background(), "alpha@example.invalid", "", autoSwapNeed{Family: "gemini", Class: "quota"}, now)
	if res.Status != "no_candidate" {
		t.Fatalf("status = %q, want no_candidate", res.Status)
	}
	st := a.loadAutoSwapState()
	a.tripAutoSwapCircuit(&st, now, "test breaker")

	events, err := readSupervisorJournal(a.paths, journalFilter{Limit: 20})
	if err != nil {
		t.Fatalf("readSupervisorJournal failed: %v", err)
	}
	sawResolve, sawCircuit := false, false
	for _, ev := range events {
		if ev.Stage == "resolve" && ev.Outcome == "no_candidate" && ev.Data["rejected"] != nil {
			sawResolve = true
		}
		if ev.Stage == "circuit" && ev.Event == "tripped" && ev.Outcome == "test breaker" {
			sawCircuit = true
		}
	}
	if !sawResolve || !sawCircuit {
		t.Fatalf("expected resolve (no_candidate) and circuit (tripped) journal events, got %+v", events)
	}
}
