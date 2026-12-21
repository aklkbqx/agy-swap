package app

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

func TestClassifySessionStatesSeparatesTurnAndAutoSwap(t *testing.T) {
	turn, autoSwap, wait := classifySessionStates(SessionStateRecord{
		State:      "blocked",
		WaitReason: "cooldown",
		TurnState:  "idle",
	})
	if turn != "idle" || autoSwap != "blocked" || wait != "cooldown" {
		t.Fatalf("got (%q, %q, %q), want (idle, blocked, cooldown)", turn, autoSwap, wait)
	}

	turn, autoSwap, wait = classifySessionStates(SessionStateRecord{
		State:     "active",
		TurnState: "working",
	})
	if turn != "working" || autoSwap != "ok" || wait != "" {
		t.Fatalf("got (%q, %q, %q), want (working, ok, '')", turn, autoSwap, wait)
	}

	turn, _, _ = classifySessionStates(SessionStateRecord{State: "active", TurnState: "waiting_user"})
	if turn != "waiting_user" {
		t.Fatalf("got %q, want waiting_user", turn)
	}

	turn, _, _ = classifySessionStates(SessionStateRecord{State: "active"})
	if turn != "unknown" {
		t.Fatalf("got %q, want unknown", turn)
	}
}

func TestSwitchServiceAllIdleDryRunAndAllScopes(t *testing.T) {
	origAlive := sessionProcessAliveFunc
	origNow := autoSwapNow
	now := time.Now().UTC()
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() {
		sessionProcessAliveFunc = origAlive
		autoSwapNow = origNow
	})

	a, _, _ := setupManualSwitchTestAppWithBuffers(t, now)
	const (
		pidIdleBlocked = 81001
		pidWorking     = 81002
		pidWaitingUser = 81003
		pidSubagents   = 81004
		pidLegacy      = 81005
		pidAlreadyB    = 81006
	)
	live := map[int]bool{
		pidIdleBlocked: true,
		pidWorking:     true,
		pidWaitingUser: true,
		pidSubagents:   true,
		pidLegacy:      true,
		pidAlreadyB:    true,
	}
	sessionProcessAliveFunc = func(pid int) bool { return live[pid] }

	records := []SessionStateRecord{
		{PID: pidIdleBlocked, Account: "a@example.invalid", State: "blocked", WaitReason: "policy", TurnState: "idle", SupportsManualSwitch: true, UpdatedAt: isoTime(now)},
		{PID: pidWorking, Account: "a@example.invalid", State: "active", TurnState: "working", SupportsManualSwitch: true, UpdatedAt: isoTime(now)},
		{PID: pidWaitingUser, Account: "a@example.invalid", State: "active", TurnState: "waiting_user", SupportsManualSwitch: true, UpdatedAt: isoTime(now)},
		{PID: pidSubagents, Account: "a@example.invalid", State: "active", TurnState: "idle", HasSubagents: true, SupportsManualSwitch: true, UpdatedAt: isoTime(now)},
		{PID: pidLegacy, Account: "a@example.invalid", State: "active", TurnState: "idle", SupportsManualSwitch: false, UpdatedAt: isoTime(now)},
		{PID: pidAlreadyB, Account: "b@example.invalid", State: "active", TurnState: "idle", SupportsManualSwitch: true, UpdatedAt: isoTime(now)},
	}
	for _, rec := range records {
		if err := WriteSessionStateFile(a.paths, rec); err != nil {
			t.Fatal(err)
		}
	}

	// Dry-run all-idle must not mutate disk credentials or write any IPC SwitchRequest.
	dryRes, err := a.executeSwitch(context.Background(), switchRequest{
		Target:    "Beta",
		Scope:     switchScopeAllIdle,
		Source:    "cli",
		DryRun:    true,
		ApplyDisk: true,
	})
	if err != nil {
		t.Fatalf("dry-run all-idle failed: %v", err)
	}
	if !dryRes.DryRun || dryRes.Switched || dryRes.From != "a@example.invalid" || dryRes.To != "b@example.invalid" {
		t.Fatalf("unexpected dry-run result: %+v", dryRes)
	}
	if got := a.credentials.StoredActiveEmail(); got != "a@example.invalid" {
		t.Fatalf("dry-run mutated disk active account to %q", got)
	}
	for pid := range live {
		if _, ok := hudipc.ReadSwitchRequest(a.paths.ConfigDir, pid); ok {
			t.Fatalf("dry-run wrote SwitchRequest for PID %d", pid)
		}
	}

	// Real all-idle: switches disk + idle+blocked tab only; skips working/waiting_user/subagents/legacy; noops already-B.
	res, err := a.executeSwitch(context.Background(), switchRequest{
		Target:       "Beta",
		Scope:        switchScopeAllIdle,
		Source:       "cli",
		ApplyDisk:    true,
		RecordManual: true,
	})
	if err != nil {
		t.Fatalf("all-idle failed: %v", err)
	}
	if !res.Switched || a.credentials.StoredActiveEmail() != "b@example.invalid" {
		t.Fatalf("expected disk switched to b@example.invalid, got switched=%v active=%q", res.Switched, a.credentials.StoredActiveEmail())
	}
	if marker, ok := hudipc.ReadLastDiskSwitch(a.paths.ConfigDir, now, 10*time.Second); !ok || marker.Alias != "Beta" {
		t.Fatalf("expected LastDiskSwitch Beta marker, got ok=%v marker=%+v", ok, marker)
	}
	outcomes := make(map[int]string, len(res.Tabs))
	for _, tab := range res.Tabs {
		outcomes[tab.PID] = tab.Outcome
	}
	if outcomes[pidIdleBlocked] != "requested" {
		t.Fatalf("blocked+idle tab expected requested, got %+v", outcomes)
	}
	for _, busyPID := range []int{pidWorking, pidWaitingUser, pidSubagents} {
		if outcomes[busyPID] != "skipped_busy" {
			t.Fatalf("pid %d expected skipped_busy, got %q", busyPID, outcomes[busyPID])
		}
		if _, exists := hudipc.ReadSwitchRequest(a.paths.ConfigDir, busyPID); exists {
			t.Fatalf("all-idle must not write SwitchRequest for busy pid %d", busyPID)
		}
	}
	if outcomes[pidLegacy] != "skipped_legacy" {
		t.Fatalf("legacy pid expected skipped_legacy, got %q", outcomes[pidLegacy])
	}
	if outcomes[pidAlreadyB] != "same_account_noop" {
		t.Fatalf("already-target pid expected same_account_noop, got %q", outcomes[pidAlreadyB])
	}
	if req, ok := hudipc.ReadSwitchRequest(a.paths.ConfigDir, pidIdleBlocked); !ok || req.TargetEmail != "b@example.invalid" || req.Force {
		t.Fatalf("expected unforced SwitchRequest for idle+blocked pid, got ok=%v req=%+v", ok, req)
	}

	// Clean up and verify --all dispatches to working/waiting_user/subagents with Force=false (queueable at turn boundary).
	for pid := range live {
		hudipc.RemoveSwitchRequest(a.paths.ConfigDir, pid)
	}
	allRes, err := a.executeSwitch(context.Background(), switchRequest{
		Target:    "Beta",
		Scope:     switchScopeAll,
		Source:    "cli",
		ApplyDisk: false,
	})
	if err != nil {
		t.Fatalf("all scope failed: %v", err)
	}
	allOutcomes := make(map[int]string, len(allRes.Tabs))
	for _, tab := range allRes.Tabs {
		allOutcomes[tab.PID] = tab.Outcome
	}
	if allOutcomes[pidWorking] != "requested" || allOutcomes[pidWaitingUser] != "requested" {
		t.Fatalf("expected working/waiting_user requested under --all, got %+v", allOutcomes)
	}
	if req, ok := hudipc.ReadSwitchRequest(a.paths.ConfigDir, pidWorking); !ok || req.Force {
		t.Fatalf("expected queued unforced SwitchRequest for working pid, got ok=%v req=%+v", ok, req)
	}
	if _, exists := hudipc.ReadSwitchRequest(a.paths.ConfigDir, pidLegacy); exists {
		t.Fatalf("legacy pid must never receive SwitchRequest")
	}
}

func TestSwitchCLIHelpAliasFlagsAndBackwardCompatJSON(t *testing.T) {
	origAlive := sessionProcessAliveFunc
	origNow := autoSwapNow
	now := time.Now().UTC()
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() {
		sessionProcessAliveFunc = origAlive
		autoSwapNow = origNow
	})

	a, stdout, stderr := setupManualSwitchTestAppWithBuffers(t, now)
	const (
		pidIdle   = 82001
		pidActive = 82002
	)
	sessionProcessAliveFunc = func(pid int) bool { return pid == pidIdle || pid == pidActive }
	_ = WriteSessionStateFile(a.paths, SessionStateRecord{
		PID: pidIdle, Account: "a@example.invalid", State: "blocked", WaitReason: "cooldown", TurnState: "idle", SupportsManualSwitch: true, UpdatedAt: isoTime(now),
	})
	_ = WriteSessionStateFile(a.paths, SessionStateRecord{
		PID: pidActive, Account: "a@example.invalid", State: "active", TurnState: "working", SupportsManualSwitch: true, UpdatedAt: isoTime(now),
	})

	// Subcommand help for both switch and sw.
	for _, cmd := range []string{"switch", "sw"} {
		stdout.Reset()
		stderr.Reset()
		if code := a.Run(context.Background(), []string{cmd, "--help"}); code != 0 {
			t.Fatalf("%s --help exit=%d stderr=%q", cmd, code, stderr.String())
		}
		out := stdout.String()
		if !strings.Contains(out, "--dry-run") || !strings.Contains(out, "--all-idle") || !strings.Contains(out, "--disk-only") || !strings.Contains(out, "--no-reload") {
			t.Fatalf("%s --help did not print switch-specific help: %q", cmd, out)
		}
	}

	// Conflicting scope flags fail with exit 2.
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"sw", "Beta", "--all", "--disk-only"}); code != 2 {
		t.Fatalf("conflicting scope flags expected exit 2, got %d stderr=%q", code, stderr.String())
	}

	// Non-TTY --all with active working tab refuses fail-closed without --force.
	a.stdinTTY = false
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"sw", "Beta", "--all"}); code == 0 {
		t.Fatalf("expected non-TTY --all without --force to refuse when working tab exists, got out=%q", stdout.String())
	}
	if got := a.credentials.StoredActiveEmail(); got != "a@example.invalid" {
		t.Fatalf("refused --all mutated disk to %q", got)
	}

	// switch --json without scope defaults to disk-only (100% backward compatible) and keeps legacy keys.
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"switch", "Beta", "--no-reload", "--json"}); code != 0 {
		t.Fatalf("switch --json exit=%d stderr=%q", code, stderr.String())
	}
	var env struct {
		OK      bool           `json:"ok"`
		Command string         `json:"command"`
		Data    map[string]any `json:"data"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &env); err != nil {
		t.Fatalf("decode switch JSON: %v (%q)", err, stdout.String())
	}
	if !env.OK || env.Command != "switch" || env.Data["switched"] != true || env.Data["from"] != "a@example.invalid" || env.Data["to"] != "b@example.invalid" || env.Data["name"] != "Beta" || env.Data["reload_mode"] != "manual" || env.Data["scope"] != "disk" {
		t.Fatalf("unexpected backward-compat switch JSON: %+v", env)
	}
	if _, exists := hudipc.ReadSwitchRequest(a.paths.ConfigDir, pidIdle); exists {
		t.Fatalf("default switch --json must be disk-only and not signal live tabs")
	}

	// sw --dry-run prints before -> after and tabs without mutating disk.
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"sw", "Gamma", "--dry-run"}); code != 0 {
		t.Fatalf("sw --dry-run exit=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "dry-run") || !strings.Contains(stdout.String(), "b@example.invalid") || !strings.Contains(stdout.String(), "c@example.invalid") {
		t.Fatalf("sw --dry-run missing summary: %q", stdout.String())
	}
	if got := a.credentials.StoredActiveEmail(); got != "b@example.invalid" {
		t.Fatalf("sw --dry-run mutated disk to %q", got)
	}

	// Default non-JSON CLI sw switches disk AND idle tab (all-idle) without touching active working tab.
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"sw", "Gamma"}); code != 0 {
		t.Fatalf("sw Gamma exit=%d stderr=%q", code, stderr.String())
	}
	if got := a.credentials.StoredActiveEmail(); got != "c@example.invalid" {
		t.Fatalf("sw Gamma did not switch disk, got %q", got)
	}
	if req, ok := hudipc.ReadSwitchRequest(a.paths.ConfigDir, pidIdle); !ok || req.TargetEmail != "c@example.invalid" {
		t.Fatalf("sw Gamma expected idle tab IPC request, got ok=%v req=%+v", ok, req)
	}
	if _, exists := hudipc.ReadSwitchRequest(a.paths.ConfigDir, pidActive); exists {
		t.Fatalf("sw Gamma (default all-idle) must not interrupt active working tab")
	}
}

func TestClickDebugAndSessionsSeparateTurnAndAutoSwap(t *testing.T) {
	origAlive := sessionProcessAliveFunc
	origNow := autoSwapNow
	now := time.Now().UTC()
	autoSwapNow = func() time.Time { return now }
	t.Cleanup(func() {
		sessionProcessAliveFunc = origAlive
		autoSwapNow = origNow
	})

	a, stdout, stderr := setupManualSwitchTestAppWithBuffers(t, now)
	pid := 83001
	sessionProcessAliveFunc = func(p int) bool { return p == pid }
	if err := WriteSessionStateFile(a.paths, SessionStateRecord{
		PID:                  pid,
		Account:              "a@example.invalid",
		State:                "blocked",
		WaitReason:           "cooldown",
		TurnState:            "idle",
		SupportsManualSwitch: true,
		UpdatedAt:            isoTime(now),
	}); err != nil {
		t.Fatal(err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"click-debug"}); code != 0 {
		t.Fatalf("click-debug exit=%d stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "turn=idle") || !strings.Contains(out, "autoswap=blocked(cooldown)") {
		t.Fatalf("click-debug did not separate turn/autoswap states: %q", out)
	}

	origDiscover := discoverLocalSessionsFunc
	t.Cleanup(func() { discoverLocalSessionsFunc = origDiscover })
	discoverLocalSessionsFunc = func(string) ([]LocalSessionInfo, error) {
		return []LocalSessionInfo{
			{
				SupervisedSession: SupervisedSession{PID: pid + 1, SupervisorPID: pid, TTY: "ttys009", Project: "demo", AutoSwap: true},
				State:             "idle",
				CPUPct:            0,
			},
		}, nil
	}
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"sessions"}); code != 0 {
		t.Fatalf("sessions exit=%d stderr=%q", code, stderr.String())
	}
	sessOut := stdout.String()
	if !strings.Contains(sessOut, "turn=idle") || !strings.Contains(sessOut, "autoswap=blocked(cooldown)") {
		t.Fatalf("sessions text did not separate turn/autoswap states: %q", sessOut)
	}
	stdout.Reset()
	stderr.Reset()
	if code := a.Run(context.Background(), []string{"sessions", "--json"}); code != 0 {
		t.Fatalf("sessions --json exit=%d stderr=%q", code, stderr.String())
	}
	var sessResp struct {
		OK   bool `json:"ok"`
		Data struct {
			Sessions []LocalSessionInfo `json:"sessions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &sessResp); err != nil {
		t.Fatalf("decode sessions JSON: %v (%q)", err, stdout.String())
	}
	if !sessResp.OK || len(sessResp.Data.Sessions) != 1 || sessResp.Data.Sessions[0].TurnState != "idle" || sessResp.Data.Sessions[0].AutoSwapState != "blocked" || sessResp.Data.Sessions[0].WaitReason != "cooldown" {
		t.Fatalf("unexpected sessions JSON enrichment: %+v", sessResp)
	}
}

func TestSwitchServicePreviewAndScopeSafety(t *testing.T) {
	a, stdout, _ := setupManualSwitchTestAppWithBuffers(t, time.Now().UTC())
	a.stdinTTY = true
	for _, argv := range [][]string{{"sw", "--dry-run"}, {"sw", "--pid", "99999"}, {"sw", "--dry-run", "--logout"}} {
		if _, err := parseCLI(argv); err == nil {
			t.Errorf("accepted unsafe arguments %v", argv)
		}
	}
	if tab := buildSwitchTabPlan(SessionStateRecord{TurnState: "working"}, "b@example.invalid", switchScopeAllIdle, true, true, ""); tab.PlannedAction != "skip" {
		t.Errorf("all-idle included busy session: %+v", tab)
	}
	for _, extra := range [][]string{nil, {"--json"}} {
		stdout.Reset()
		if code := a.Run(t.Context(), append([]string{"sw", "Beta", "--pid", "99999"}, extra...)); code == 0 {
			t.Errorf("missing PID reported success: %s", stdout)
		}
	}
}

func TestSwitchServiceCorrelatedResponses(t *testing.T) {
	dir := t.TempDir()
	tabs := []switchTabOutcome{{PID: 11, RequestID: "new", Outcome: "requested"}, {PID: 12, RequestID: "second", Outcome: "requested"}, {PID: 13, RequestID: "third", Outcome: "requested"}}
	hudipc.WriteSwitchAck(dir, 11, "old", "applied")
	hudipc.WriteSwitchAck(dir, 12, "second", "failed")
	hudipc.WriteSwitchAck(dir, 13, "third", "applied")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	awaitSwitchAcks(ctx, dir, tabs)
	if tabs[0].Outcome != "requested" || tabs[1].Outcome != "failed" || tabs[2].Outcome != "applied" {
		t.Fatalf("unexpected responses: %+v", tabs)
	}
}
