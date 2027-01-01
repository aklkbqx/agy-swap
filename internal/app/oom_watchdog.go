package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	watchdogStateSchemaVersion = 1
	maxWatchdogStateBytes      = 16 * 1024
	defaultWatchdogInterval    = 10 * time.Second
	defaultWatchdogDwell       = 30 * time.Second
	defaultWatchdogSwapMB      = int64(6144)
	defaultWatchdogIdleAfter   = 5 * time.Minute
	defaultWatchdogNotifyGap   = 5 * time.Minute
)

type watchdogOptions struct {
	Subcommand string // "", "install-agent"
	Once       bool
	DryRun     bool
	NoLoad     bool
	JSON       bool
	Help       bool
	Interval   time.Duration
	Dwell      time.Duration
	SwapMB     int64
	IdleMin    time.Duration
	SysHoldBin string
	PlistPath  string
	// ShutdownSimulators allows the guard to close every booted iOS Simulator.
	// simctl cannot tell an idle device from one in use, so it stays off by default.
	ShutdownSimulators bool
}

type bootedSimulatorDevice struct {
	UDID  string `json:"udid"`
	Name  string `json:"name"`
	State string `json:"state"`
}

// WatchdogState persists high-pressure dwell and cumulative action counters at
// ~/.gemini/agy-swap/oom-watchdog-v1.json.
type WatchdogState struct {
	SchemaVersion     int    `json:"schema_version"`
	HighPressureSince string `json:"high_pressure_since,omitempty"`
	LastActionAt      string `json:"last_action_at,omitempty"`
	LastNotifyAt      string `json:"last_notify_at,omitempty"`
	TotalSimShutdowns int    `json:"total_sim_shutdowns,omitempty"`
	TotalIdleParked   int    `json:"total_idle_parked,omitempty"`
}

type watchdogVictim struct {
	Checkpoint      PaneCheckpoint
	FootprintMB     int64
	FootprintSource string
	IdleSince       time.Time
	IdleAge         time.Duration
}

type watchdogAction struct {
	Kind            string `json:"kind"` // shutdown_simulators | park_idle_pane | notify_pressure
	Target          string `json:"target,omitempty"`
	FootprintMB     int64  `json:"footprint_mb,omitempty"`
	FootprintSource string `json:"footprint_source,omitempty"`
	Executed        bool   `json:"executed"`
	Detail          string `json:"detail,omitempty"`
}

type watchdogTickReport struct {
	Status     string                  `json:"status"` // normal | pressure_dwell_pending | remediated | dry_run_action_planned | high_pressure_no_victims
	DryRun     bool                    `json:"dry_run,omitempty"`
	Memory     HostMemorySnapshot      `json:"memory"`
	BootedSims []bootedSimulatorDevice `json:"booted_simulators,omitempty"`
	Actions    []watchdogAction        `json:"actions,omitempty"`
	State      WatchdogState           `json:"state"`
}

type watchdogDeps struct {
	paths              Paths
	now                func() time.Time
	sleep              func(context.Context, time.Duration) error
	probeMem           func() HostMemorySnapshot
	listSimulators     func(context.Context) ([]bootedSimulatorDevice, error)
	shutdownSimulators func(context.Context) error
	probeFootprint     func(pid int) (int64, string)
	driver             recoverPaneDriver
	isProcessAlive     func(int) bool
}

func (a *Application) defaultWatchdogDeps(sysholdBin string) watchdogDeps {
	home := ""
	var paths Paths
	if a != nil {
		paths = a.paths
		home = a.paths.Home
	}
	return watchdogDeps{
		paths:              paths,
		now:                time.Now,
		sleep:              sleepWithContext,
		probeMem:           probeHostMemoryFunc,
		listSimulators:     listBootedSimulators,
		shutdownSimulators: shutdownBootedSimulators,
		probeFootprint:     probeProcessFootprintMB,
		driver:             newSysHoldCLIDriver(home, sysholdBin),
		isProcessAlive:     isProcessAlive,
	}
}

func parseWatchdogOptions(argv []string) (watchdogOptions, error) {
	argv = expandFlagEquals(argv)
	opts := watchdogOptions{
		Interval: defaultWatchdogInterval,
		Dwell:    defaultWatchdogDwell,
		SwapMB:   defaultWatchdogSwapMB,
		IdleMin:  defaultWatchdogIdleAfter,
	}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		take := func() (string, error) {
			if i+1 >= len(argv) {
				return "", fmt.Errorf("%s requires a value", arg)
			}
			i++
			return argv[i], nil
		}
		switch arg {
		case "-h", "--help":
			opts.Help = true
		case "--once":
			opts.Once = true
		case "--dry-run":
			opts.DryRun = true
		case "--no-load":
			opts.NoLoad = true
		case "--json":
			opts.JSON = true
		case "--shutdown-simulators":
			opts.ShutdownSimulators = true
		case "--interval":
			v, err := take()
			if err != nil {
				return opts, err
			}
			d, parseErr := time.ParseDuration(strings.TrimSpace(v))
			if parseErr != nil || d < time.Second {
				return opts, errors.New("--interval must be at least 1s")
			}
			opts.Interval = d
		case "--dwell":
			v, err := take()
			if err != nil {
				return opts, err
			}
			d, parseErr := time.ParseDuration(strings.TrimSpace(v))
			if parseErr != nil || d < 0 {
				return opts, errors.New("--dwell must be a non-negative duration")
			}
			opts.Dwell = d
		case "--swap-mb":
			v, err := take()
			if err != nil {
				return opts, err
			}
			n, convErr := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if convErr != nil || n < 0 {
				return opts, errors.New("--swap-mb must be a non-negative integer")
			}
			opts.SwapMB = n
		case "--idle-min":
			v, err := take()
			if err != nil {
				return opts, err
			}
			d, parseErr := time.ParseDuration(strings.TrimSpace(v))
			if parseErr != nil || d < 0 {
				return opts, errors.New("--idle-min must be a non-negative duration")
			}
			opts.IdleMin = d
		case "--syshold-bin":
			v, err := take()
			if err != nil {
				return opts, err
			}
			opts.SysHoldBin = strings.TrimSpace(v)
		case "--plist-path":
			v, err := take()
			if err != nil {
				return opts, err
			}
			opts.PlistPath = strings.TrimSpace(v)
		case "install-agent":
			if opts.Subcommand != "" {
				return opts, fmt.Errorf("unexpected argument %q", arg)
			}
			opts.Subcommand = arg
		default:
			return opts, fmt.Errorf("unknown watchdog option %q", arg)
		}
	}
	return opts, nil
}

func (a *Application) printWatchdogUsage() {
	fmt.Fprintln(a.Out, `usage: agy-swap watchdog [install-agent] [options]

Monitor host VM pressure and swap usage; park largest-footprint idle agy panes
before kernel OOM. iOS Simulators are left alone unless --shutdown-simulators is set.

options:
  --once                 Run a single evaluation tick and exit
  --dry-run              Evaluate pressure and report planned actions without acting
  --interval <dur>       Poll interval in daemon loop (default 10s)
  --dwell <dur>          Sustained high-pressure duration before acting (default 30s; critical=immediate)
  --swap-mb <mb>         Swap threshold in MB to trigger high-pressure guard (default 6144)
  --idle-min <dur>       Minimum idle age before parking an idle pane (default 5m)
  --shutdown-simulators  Also shut down all booted iOS Simulators, including any in use (default off)
  --syshold-bin <path>   Override syshold binary path
  --plist-path <path>    Override LaunchAgent plist output path (install-agent)
  --no-load              Write LaunchAgent plist without running launchctl bootstrap
  --json                 Output structured JSON`)
}

func (a *Application) cmdWatchdog(ctx context.Context, argv []string) int {
	opts, err := parseWatchdogOptions(argv)
	if err != nil {
		return a.extendedError("watchdog", extendedOptions{}, err)
	}
	if opts.Help {
		a.printWatchdogUsage()
		return 0
	}
	if opts.Subcommand == "install-agent" {
		xmlStr := buildWatchdogLaunchAgentPlist(a.paths.Home, resolveLaunchAgentExePath(), opts)
		return a.installLaunchAgentPlist(watchdogLaunchAgentLabel, opts.PlistPath, xmlStr, opts.DryRun, opts.NoLoad)
	}
	deps := a.defaultWatchdogDeps(opts.SysHoldBin)
	return a.runWatchdog(ctx, opts, deps)
}

func (a *Application) runWatchdog(ctx context.Context, opts watchdogOptions, deps watchdogDeps) int {
	if opts.Once || opts.DryRun {
		rep := runWatchdogTick(ctx, opts, deps)
		if opts.JSON {
			return a.extendedResult("watchdog", extendedOptions{JSON: true}, rep, nil)
		}
		fmt.Fprintln(a.Out, formatWatchdogReport(rep))
		return 0
	}
	sleepFn := deps.sleep
	if sleepFn == nil {
		sleepFn = sleepWithContext
	}
	for {
		_ = runWatchdogTick(ctx, opts, deps)
		if ctx.Err() != nil {
			return 0
		}
		if err := sleepFn(ctx, opts.Interval); err != nil {
			return 0
		}
	}
}

func readWatchdogState(paths Paths) WatchdogState {
	path := paths.WatchdogStatePath()
	if path == "" {
		return WatchdogState{SchemaVersion: watchdogStateSchemaVersion}
	}
	raw, err := readLimited(path, maxWatchdogStateBytes)
	if errors.Is(err, os.ErrNotExist) || len(raw) == 0 {
		return WatchdogState{SchemaVersion: watchdogStateSchemaVersion}
	}
	if err != nil {
		return WatchdogState{SchemaVersion: watchdogStateSchemaVersion}
	}
	var st WatchdogState
	if err := json.Unmarshal(raw, &st); err != nil {
		return WatchdogState{SchemaVersion: watchdogStateSchemaVersion}
	}
	if st.SchemaVersion <= 0 {
		st.SchemaVersion = watchdogStateSchemaVersion
	}
	return st
}

func writeWatchdogState(paths Paths, st WatchdogState) error {
	path := paths.WatchdogStatePath()
	if path == "" {
		return nil
	}
	if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	st.SchemaVersion = watchdogStateSchemaVersion
	return atomicWriteJSON(path, st)
}

func isWatchdogHighPressure(mem HostMemorySnapshot, swapThresholdMB int64) bool {
	if !mem.Supported {
		return false
	}
	if mem.VMPressureLevel >= vmPressureWarn {
		return true
	}
	return swapThresholdMB > 0 && mem.SwapUsedMB >= swapThresholdMB
}

func runWatchdogTick(ctx context.Context, opts watchdogOptions, deps watchdogDeps) watchdogTickReport {
	if deps.now == nil {
		deps.now = time.Now
	}
	if deps.sleep == nil {
		deps.sleep = sleepWithContext
	}
	if deps.probeMem == nil {
		deps.probeMem = probeHostMemoryFunc
	}
	if deps.isProcessAlive == nil {
		deps.isProcessAlive = isProcessAlive
	}

	now := deps.now().UTC()
	state := readWatchdogState(deps.paths)
	mem := deps.probeMem()
	rep := watchdogTickReport{
		DryRun: opts.DryRun,
		Memory: mem,
		State:  state,
	}

	if !isWatchdogHighPressure(mem, opts.SwapMB) {
		if state.HighPressureSince != "" {
			state.HighPressureSince = ""
			if !opts.DryRun {
				_ = writeWatchdogState(deps.paths, state)
			}
		}
		rep.Status = "normal"
		rep.State = state
		return rep
	}

	if state.HighPressureSince == "" {
		state.HighPressureSince = isoTime(now)
	}
	since, sinceErr := parseUTC(state.HighPressureSince)
	if sinceErr != nil || since.After(now) {
		since = now
		state.HighPressureSince = isoTime(now)
	}
	critical := mem.VMPressureLevel >= vmPressureCritical
	if !critical && opts.Dwell > 0 && now.Sub(since) < opts.Dwell {
		if !opts.DryRun {
			_ = writeWatchdogState(deps.paths, state)
		}
		rep.Status = "pressure_dwell_pending"
		rep.State = state
		return rep
	}

	// Step 1: Shut down all booted iOS Simulators first, only when the user opted in.
	if opts.ShutdownSimulators && deps.listSimulators != nil {
		if sims, err := deps.listSimulators(ctx); err == nil && len(sims) > 0 {
			rep.BootedSims = sims
			act := watchdogAction{
				Kind:     "shutdown_simulators",
				Target:   fmt.Sprintf("%d simulator(s)", len(sims)),
				Executed: false,
			}
			if !opts.DryRun && deps.shutdownSimulators != nil {
				if shutdownErr := deps.shutdownSimulators(ctx); shutdownErr != nil {
					act.Detail = shutdownErr.Error()
				} else {
					act.Executed = true
					state.TotalSimShutdowns += len(sims)
					state.LastActionAt = isoTime(now)
					mem = deps.probeMem()
					rep.Memory = mem
				}
			}
			rep.Actions = append(rep.Actions, act)
			if !opts.DryRun && !isWatchdogHighPressure(mem, opts.SwapMB) {
				state.HighPressureSince = ""
				_ = writeWatchdogState(deps.paths, state)
				if deps.driver != nil {
					_ = deps.driver.Notify(ctx, "Pre-OOM Guard", fmt.Sprintf("Shut down %d booted simulator(s) to relieve memory pressure", len(sims)), "info", "agy-swap-watchdog")
				}
				rep.Status = "remediated"
				rep.State = state
				return rep
			}
		}
	}

	// Step 2: Find largest-footprint idle agy panes (never touch working/waiting_user/subagents).
	victims := collectWatchdogIdleVictims(deps, opts.IdleMin, now)
	for _, v := range victims {
		act := watchdogAction{
			Kind:            "park_idle_pane",
			Target:          firstString(v.Checkpoint.Project, v.Checkpoint.PaneID),
			FootprintMB:     v.FootprintMB,
			FootprintSource: v.FootprintSource,
			Detail:          fmt.Sprintf("pane=%s idle=%s", v.Checkpoint.PaneID, v.IdleAge.Round(time.Second)),
			Executed:        false,
		}
		if opts.DryRun {
			rep.Actions = append(rep.Actions, act)
			continue
		}
		if parkWatchdogVictim(ctx, deps, v.Checkpoint) {
			act.Executed = true
			state.TotalIdleParked++
			state.LastActionAt = isoTime(now)
			mem = deps.probeMem()
			rep.Memory = mem
		} else {
			act.Detail += " (park_failed)"
		}
		rep.Actions = append(rep.Actions, act)
		if !isWatchdogHighPressure(mem, opts.SwapMB) {
			state.HighPressureSince = ""
			_ = writeWatchdogState(deps.paths, state)
			rep.Status = "remediated"
			rep.State = state
			return rep
		}
	}

	if opts.DryRun {
		if len(rep.Actions) > 0 {
			rep.Status = "dry_run_action_planned"
		} else {
			rep.Status = "high_pressure_no_victims"
		}
		rep.State = state
		return rep
	}

	// Step 3: Still under pressure after available remediation -> rate-limited urgent notification.
	shouldNotify := true
	if lastNotify, notifyErr := parseUTC(state.LastNotifyAt); notifyErr == nil {
		if gap := now.Sub(lastNotify); gap >= 0 && gap < defaultWatchdogNotifyGap {
			shouldNotify = false
		}
	}
	if shouldNotify && deps.driver != nil {
		msg := fmt.Sprintf("vm_pressure=%d swap=%dMB comp=%dMB; close or offload heavy sessions.", mem.VMPressureLevel, mem.SwapUsedMB, mem.CompressorMB)
		notifyErr := deps.driver.Notify(ctx, "High Memory Pressure Alert", msg, "urgent", "agy-swap-watchdog")
		act := watchdogAction{
			Kind:     "notify_pressure",
			Target:   "owner",
			Executed: notifyErr == nil,
			Detail:   msg,
		}
		if notifyErr == nil {
			state.LastNotifyAt = isoTime(now)
		} else {
			act.Detail += " (" + notifyErr.Error() + ")"
		}
		rep.Actions = append(rep.Actions, act)
	}
	_ = writeWatchdogState(deps.paths, state)
	if len(rep.Actions) > 0 && hasExecutedAction(rep.Actions) {
		rep.Status = "remediated"
	} else {
		rep.Status = "high_pressure_no_victims"
	}
	rep.State = state
	return rep
}

func probeProcessFootprintWithRunners(
	ctx context.Context,
	pid int,
	runTop, runPS func(context.Context, int) ([]byte, error),
) (int64, string) {
	if pid <= 0 {
		return 0, ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if runTop != nil {
		topCtx, cancelTop := context.WithTimeout(ctx, 750*time.Millisecond)
		out, err := runTop(topCtx, pid)
		cancelTop()
		if err == nil {
			if mb, ok := parseTopMemMB(string(out), pid); ok {
				return mb, "phys_footprint"
			}
		}
	}
	if runPS != nil {
		psCtx, cancelPS := context.WithTimeout(ctx, 750*time.Millisecond)
		out, err := runPS(psCtx, pid)
		cancelPS()
		if err == nil {
			if kb, convErr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); convErr == nil && kb > 0 {
				return kb / 1024, "rss_fallback"
			}
		}
	}
	return 0, ""
}

func hasExecutedAction(actions []watchdogAction) bool {
	for _, a := range actions {
		if a.Executed && a.Kind != "notify_pressure" {
			return true
		}
	}
	return false
}

func collectWatchdogIdleVictims(deps watchdogDeps, idleMin time.Duration, now time.Time) []watchdogVictim {
	checkpoints, err := ListPaneCheckpoints(deps.paths)
	if err != nil || len(checkpoints) == 0 {
		return nil
	}
	swarmProbe := newSwarmActivityProbe(deps.paths.Home, nil)
	victims := make([]watchdogVictim, 0, len(checkpoints))
	for _, cp := range checkpoints {
		if !cp.InSysHold || strings.TrimSpace(cp.PaneID) == "" {
			continue
		}
		var targetPID int
		switch {
		case cp.ChildPID > 0 && deps.isProcessAlive(cp.ChildPID):
			targetPID = cp.ChildPID
		case cp.PID > 0 && deps.isProcessAlive(cp.PID):
			targetPID = cp.PID
		default:
			continue
		}
		if cp.CleanExit || cp.ParkedByRecover || cp.TurnState != "idle" || cp.HasSubagents {
			continue
		}
		if cp.ConversationID != "" {
			snap := swarmProbe.Snapshot(cp.ConversationID)
			if snap.HasSwarm || snap.ActiveWorkers > 0 || snap.ActiveSubagents > 0 {
				continue
			}
		}
		idleSince, idleErr := parseUTC(firstString(cp.LastTurnAt, cp.UpdatedAt))
		if idleErr != nil {
			continue
		}
		idleAge := now.Sub(idleSince)
		if idleMin > 0 && idleAge < idleMin {
			continue
		}
		var mb int64
		var src string
		if deps.probeFootprint != nil && targetPID > 0 {
			mb, src = deps.probeFootprint(targetPID)
		}
		victims = append(victims, watchdogVictim{
			Checkpoint:      cp,
			FootprintMB:     mb,
			FootprintSource: src,
			IdleSince:       idleSince,
			IdleAge:         idleAge,
		})
	}
	sort.Slice(victims, func(i, j int) bool {
		if victims[i].FootprintMB != victims[j].FootprintMB {
			return victims[i].FootprintMB > victims[j].FootprintMB
		}
		if !victims[i].IdleSince.Equal(victims[j].IdleSince) {
			return victims[i].IdleSince.Before(victims[j].IdleSince)
		}
		return victims[i].Checkpoint.PaneID < victims[j].Checkpoint.PaneID
	})
	return victims
}

func parkWatchdogVictim(ctx context.Context, deps watchdogDeps, cp PaneCheckpoint) bool {
	if deps.driver == nil || !cp.InSysHold || strings.TrimSpace(cp.PaneID) == "" {
		return false
	}
	// A draft typed in the prompt would be lost on /exit; leave the pane for a later tick.
	if _, safe := paneSafeToExit(ctx, deps.driver, cp.PaneID); !safe {
		return false
	}
	if err := deps.driver.SendText(ctx, cp.PaneID, "/exit", true); err != nil {
		return false
	}
	targetPID := 0
	switch {
	case cp.ChildPID > 0 && deps.isProcessAlive(cp.ChildPID):
		targetPID = cp.ChildPID
	case cp.PID > 0 && deps.isProcessAlive(cp.PID):
		targetPID = cp.PID
	}
	rDeps := recoverDeps{
		driver:           deps.driver,
		now:              deps.now,
		sleep:            deps.sleep,
		isProcessAlive:   deps.isProcessAlive,
		exitWaitTimeout:  defaultRecoverExitWait,
		exitPollInterval: 500 * time.Millisecond,
	}
	if !waitExitForPane(ctx, rDeps, cp.PaneID, targetPID) {
		return false
	}
	if fresh, ok := ReadPaneCheckpoint(deps.paths, cp.PaneID); ok {
		cp = fresh
	}
	_ = deps.driver.SetPaneStatus(ctx, cp.PaneID, "done", "agy", cp.ConversationID, "parked by memory watchdog", true)
	_ = deps.driver.Notify(
		ctx,
		"Parked Idle Session: "+firstString(cp.Project, cp.PaneID),
		fmt.Sprintf("Released memory under pressure (pane %s)", cp.PaneID),
		"info",
		"agy-swap-watchdog",
	)
	cp.CleanExit = true
	cp.ParkedByRecover = true
	cp.TurnState = "idle"
	cp.WaitDetail = ""
	cp.UpdatedAt = isoTime(deps.now().UTC())
	_ = WritePaneCheckpoint(deps.paths, cp)
	return true
}

func formatWatchdogReport(rep watchdogTickReport) string {
	return fmt.Sprintf("Watchdog [%s]: vm_pressure=%d swap=%dMB comp=%dMB sims=%d actions=%d",
		rep.Status, rep.Memory.VMPressureLevel, rep.Memory.SwapUsedMB, rep.Memory.CompressorMB, len(rep.BootedSims), len(rep.Actions))
}

// parseTopMemMB parses the MEM column from macOS `top -l 1 -stats pid,mem -pid <pid>`
// (representing physical footprint) and converts it to MiB.
func parseTopMemMB(raw string, wantPID int) (int64, bool) {
	pidStr := strconv.Itoa(wantPID)
	lines := strings.Split(raw, "\n")
	for _, line := range lines {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 || fields[0] != pidStr {
			continue
		}
		return parseHumanMemoryTokenMB(fields[1])
	}
	return 0, false
}

func parseHumanMemoryTokenMB(tok string) (int64, bool) {
	s := strings.TrimSpace(tok)
	s = strings.TrimRight(s, "+-")
	if s == "" {
		return 0, false
	}
	unit := s[len(s)-1]
	mult := 1.0
	numStr := s
	switch unit {
	case 'B', 'b':
		mult = 1.0 / (1024 * 1024)
		numStr = s[:len(s)-1]
	case 'K', 'k':
		mult = 1.0 / 1024
		numStr = s[:len(s)-1]
	case 'M', 'm':
		mult = 1.0
		numStr = s[:len(s)-1]
	case 'G', 'g':
		mult = 1024.0
		numStr = s[:len(s)-1]
	case 'T', 't':
		mult = 1024.0 * 1024.0
		numStr = s[:len(s)-1]
	}
	val, err := strconv.ParseFloat(strings.TrimSpace(numStr), 64)
	if err != nil || val < 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, false
	}
	mb := int64(math.Round(val * mult))
	if mb == 0 && val > 0 {
		mb = 1
	}
	return mb, true
}

func parseSimctlBootedJSON(raw []byte) ([]bootedSimulatorDevice, error) {
	var doc struct {
		Devices map[string][]bootedSimulatorDevice `json:"devices"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var out []bootedSimulatorDevice
	for _, devs := range doc.Devices {
		for _, d := range devs {
			if strings.EqualFold(strings.TrimSpace(d.State), "Booted") {
				out = append(out, d)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UDID < out[j].UDID
	})
	return out, nil
}
