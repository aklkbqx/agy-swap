package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	defaultRecoverMaxSlots         = 5
	defaultRecoverMaxAge           = 24 * time.Hour
	defaultRecoverIdlePark         = 4 * time.Minute
	defaultRecoverPreflightTimeout = 90 * time.Second
	defaultRecoverPreflightPoll    = 2 * time.Second
	defaultRecoverPollInterval     = 10 * time.Second
	defaultRecoverReadinessTimeout = 25 * time.Second
	defaultRecoverFallbackAfter    = 15 * time.Second
	defaultRecoverExitWait         = 15 * time.Second
	defaultRecoverMaxCompressorMB  = int64(2600)
	defaultRecoverMaxSwapMB        = int64(2048)
	maxRecoverBlockedPolls         = 6
)

type recoverOptions struct {
	Subcommand       string // "", "status", "reset-breaker", "install-agent"
	Auto             bool
	DryRun           bool
	Force            bool
	NoLoad           bool
	JSON             bool
	Help             bool
	MaxSlots         int
	MaxAge           time.Duration
	IdlePark         time.Duration
	PreflightTimeout time.Duration
	WaitPaths        []string
	SysHoldBin       string
	PlistPath        string
}

type recoveryCandidate struct {
	PaneID          string    `json:"pane_id"`
	WorkspaceName   string    `json:"workspace_name,omitempty"`
	TabName         string    `json:"tab_name,omitempty"`
	ConversationID  string    `json:"conversation_id,omitempty"`
	CWD             string    `json:"cwd,omitempty"`
	Project         string    `json:"project,omitempty"`
	Account         string    `json:"account,omitempty"`
	TurnState       string    `json:"turn_state"`
	WaitDetail      string    `json:"wait_detail,omitempty"`
	HasSubagents    bool      `json:"has_subagents,omitempty"`
	TBTaskID        string    `json:"tb_task_id,omitempty"`
	UpdatedAt       string    `json:"updated_at,omitempty"`
	Source          string    `json:"source"` // checkpoint | syshold_labels
	SkipReason      string    `json:"skip_reason,omitempty"`
	updatedAtParsed time.Time `json:"-"`
}

type recoveryBuckets struct {
	AutoResume  []recoveryCandidate `json:"auto_resume_queue"`
	WaitingUser []recoveryCandidate `json:"waiting_user_notify"`
	Skipped     []recoveryCandidate `json:"skip_idle_or_stale"`
}

type activeRecoveredSlot struct {
	Candidate recoveryCandidate
	StartedAt time.Time
	IdleSince time.Time
}

type recoverDeps struct {
	paths            Paths
	driver           recoverPaneDriver
	bootID           func() string
	now              func() time.Time
	sleep            func(context.Context, time.Duration) error
	statPath         func(string) error
	isProcessAlive   func(int) bool
	probeBudget      func(maxSessions int, maxCompMB int64) LocalSessionBudget
	acquireBootGate  func(context.Context, BootGateOptions) (*BootGateLease, error)
	resolveSelfBin   func() string
	preflightPoll    time.Duration
	pollInterval     time.Duration
	readinessTimeout time.Duration
	fallbackAfter    time.Duration
	readinessPoll    time.Duration
	exitWaitTimeout  time.Duration
	exitPollInterval time.Duration
}

func (a *Application) defaultRecoverDeps(sysholdBin string) recoverDeps {
	home := ""
	var paths Paths
	if a != nil {
		paths = a.paths
		home = a.paths.Home
	}
	return recoverDeps{
		paths:            paths,
		driver:           newSysHoldCLIDriver(home, sysholdBin),
		bootID:           currentBootSessionID,
		now:              time.Now,
		sleep:            sleepWithContext,
		statPath:         func(p string) error { _, err := os.Stat(p); return err },
		isProcessAlive:   isProcessAlive,
		probeBudget:      probeLocalSessionBudgetFunc,
		acquireBootGate:  a.AcquireBootGate,
		resolveSelfBin:   resolveLaunchAgentExePath,
		preflightPoll:    defaultRecoverPreflightPoll,
		pollInterval:     defaultRecoverPollInterval,
		readinessTimeout: defaultRecoverReadinessTimeout,
		fallbackAfter:    defaultRecoverFallbackAfter,
		readinessPoll:    500 * time.Millisecond,
		exitWaitTimeout:  defaultRecoverExitWait,
		exitPollInterval: 500 * time.Millisecond,
	}
}

func parseRecoverOptions(argv []string) (recoverOptions, error) {
	argv = expandFlagEquals(argv)
	opts := recoverOptions{
		MaxSlots:         defaultRecoverMaxSlots,
		MaxAge:           defaultRecoverMaxAge,
		IdlePark:         defaultRecoverIdlePark,
		PreflightTimeout: defaultRecoverPreflightTimeout,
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
		case "--auto":
			opts.Auto = true
		case "--dry-run":
			opts.DryRun = true
		case "--force":
			opts.Force = true
		case "--no-load":
			opts.NoLoad = true
		case "--json":
			opts.JSON = true
		case "--max-slots":
			v, err := take()
			if err != nil {
				return opts, err
			}
			n, convErr := strconv.Atoi(strings.TrimSpace(v))
			if convErr != nil || n < 1 || n > 32 {
				return opts, errors.New("--max-slots must be between 1 and 32")
			}
			opts.MaxSlots = n
		case "--max-age":
			v, err := take()
			if err != nil {
				return opts, err
			}
			d, parseErr := time.ParseDuration(strings.TrimSpace(v))
			if parseErr != nil || d < 0 {
				return opts, errors.New("--max-age must be a valid non-negative duration")
			}
			opts.MaxAge = d
		case "--idle-park":
			v, err := take()
			if err != nil {
				return opts, err
			}
			d, parseErr := time.ParseDuration(strings.TrimSpace(v))
			if parseErr != nil || d < 0 {
				return opts, errors.New("--idle-park must be a valid non-negative duration (0 disables auto-park)")
			}
			opts.IdlePark = d
		case "--preflight-timeout":
			v, err := take()
			if err != nil {
				return opts, err
			}
			d, parseErr := time.ParseDuration(strings.TrimSpace(v))
			if parseErr != nil || d <= 0 {
				return opts, errors.New("--preflight-timeout must be a positive duration")
			}
			opts.PreflightTimeout = d
		case "--wait-path":
			v, err := take()
			if err != nil {
				return opts, err
			}
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				opts.WaitPaths = append(opts.WaitPaths, trimmed)
			}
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
		case "status", "reset-breaker", "install-agent":
			if opts.Subcommand != "" {
				return opts, fmt.Errorf("unexpected argument %q", arg)
			}
			opts.Subcommand = arg
		default:
			return opts, fmt.Errorf("unknown recover option %q", arg)
		}
	}
	return opts, nil
}

func (a *Application) printRecoverUsage() {
	fmt.Fprintln(a.Out, `usage: agy-swap recover [status|reset-breaker|install-agent] [options]

Recover interrupted agy sessions inside SysHold panes with per-boot idempotency,
a 15-minute crash-loop circuit breaker, slot-capped memory gating, and auto-park.

options:
  --auto                     Idempotent boot-recovery mode (honors boot_id and breaker)
  --dry-run                  Classify and print recovery plan without launching or writing
  --force                    Bypass boot_id idempotency and open crash-loop breaker
  --max-slots <n>            Max concurrent local sessions (default 5)
  --max-age <dur>            Ignore checkpoints older than max-age (default 24h)
  --idle-park <dur>          Auto-park idle recovered sessions after dur (default 4m; 0=off)
  --preflight-timeout <dur>  Max time to wait for mounts/SysHold/accounts (default 90s)
  --wait-path <path>         Path that must exist before recovery starts (repeatable)
  --syshold-bin <path>       Override syshold binary path
  --plist-path <path>        Override LaunchAgent plist output path (install-agent)
  --no-load                  Write LaunchAgent plist without running launchctl bootstrap
  --json                     Output structured JSON`)
}

func (a *Application) cmdRecover(ctx context.Context, argv []string) int {
	opts, err := parseRecoverOptions(argv)
	if err != nil {
		return a.extendedError("recover", extendedOptions{}, err)
	}
	if opts.Help {
		a.printRecoverUsage()
		return 0
	}
	switch opts.Subcommand {
	case "status":
		return a.cmdRecoverStatus(opts)
	case "reset-breaker":
		return a.cmdRecoverResetBreaker(opts)
	case "install-agent":
		xmlStr := buildRecoverLaunchAgentPlist(a.paths.Home, resolveLaunchAgentExePath(), opts)
		return a.installLaunchAgentPlist(recoverLaunchAgentLabel, opts.PlistPath, xmlStr, opts.DryRun, opts.NoLoad)
	}
	deps := a.defaultRecoverDeps(opts.SysHoldBin)
	return a.runRecover(ctx, opts, deps)
}

func (a *Application) cmdRecoverStatus(opts recoverOptions) int {
	ledger, err := readRecoveryLedger(a.paths)
	if err != nil {
		return a.extendedError("recover status", extendedOptions{JSON: opts.JSON}, err)
	}
	checkpoints, _ := ListPaneCheckpoints(a.paths)
	bootID := currentBootSessionID()
	if opts.JSON {
		return a.extendedResult("recover status", extendedOptions{JSON: true}, map[string]any{
			"boot_id":          bootID,
			"ledger":           ledger,
			"checkpoint_count": len(checkpoints),
			"checkpoints":      checkpoints,
		}, nil)
	}
	fmt.Fprintf(a.Out, "Boot ID: %s\n", bootID)
	fmt.Fprintf(a.Out, "Last started boot: %s (%s)\n", firstString(ledger.LastStartedBootID, "-"), firstString(ledger.LastStartedAt, "-"))
	fmt.Fprintf(a.Out, "Last completed boot: %s (%s)\n", firstString(ledger.LastCompletedBootID, "-"), firstString(ledger.LastCompletedAt, "-"))
	fmt.Fprintf(a.Out, "Circuit breaker open: %v", ledger.CircuitOpen)
	if ledger.CircuitOpen && ledger.CircuitReason != "" {
		fmt.Fprintf(a.Out, " (%s)", ledger.CircuitReason)
	}
	fmt.Fprintln(a.Out)
	fmt.Fprintf(a.Out, "Stored pane checkpoints: %d\n", len(checkpoints))
	return 0
}

func (a *Application) cmdRecoverResetBreaker(opts recoverOptions) int {
	ledger, err := resetRecoveryBreakerLedger(a.paths)
	if err != nil {
		return a.extendedError("recover reset-breaker", extendedOptions{JSON: opts.JSON}, err)
	}
	if opts.JSON {
		return a.extendedResult("recover reset-breaker", extendedOptions{JSON: true}, map[string]any{
			"ledger": ledger,
		}, nil)
	}
	fmt.Fprintln(a.Out, "Crash-recovery circuit breaker reset.")
	return 0
}

func (a *Application) runRecover(ctx context.Context, opts recoverOptions, deps recoverDeps) int {
	if deps.now == nil {
		deps.now = time.Now
	}
	if deps.sleep == nil {
		deps.sleep = sleepWithContext
	}
	if deps.bootID == nil {
		deps.bootID = currentBootSessionID
	}
	if deps.statPath == nil {
		deps.statPath = func(p string) error { _, err := os.Stat(p); return err }
	}
	if deps.isProcessAlive == nil {
		deps.isProcessAlive = isProcessAlive
	}
	if deps.probeBudget == nil {
		deps.probeBudget = probeLocalSessionBudgetFunc
	}
	if deps.preflightPoll <= 0 {
		deps.preflightPoll = defaultRecoverPreflightPoll
	}
	if deps.pollInterval <= 0 {
		deps.pollInterval = defaultRecoverPollInterval
	}
	if deps.readinessTimeout <= 0 {
		deps.readinessTimeout = defaultRecoverReadinessTimeout
	}
	if deps.fallbackAfter <= 0 {
		deps.fallbackAfter = defaultRecoverFallbackAfter
	}
	if deps.readinessPoll <= 0 {
		deps.readinessPoll = 500 * time.Millisecond
	}
	if deps.exitWaitTimeout <= 0 {
		deps.exitWaitTimeout = defaultRecoverExitWait
	}
	if deps.exitPollInterval <= 0 {
		deps.exitPollInterval = 500 * time.Millisecond
	}

	bootID := strings.TrimSpace(deps.bootID())
	now := deps.now().UTC()

	var lock *fileLock
	if !opts.DryRun {
		var acquired bool
		var lockErr error
		lock, acquired, lockErr = tryAcquireRecoveryLock(deps.paths)
		if lockErr != nil {
			return a.extendedError("recover", extendedOptions{JSON: opts.JSON}, lockErr)
		}
		if !acquired {
			return a.recoverReportResult(opts, map[string]any{
				"boot_id": bootID,
				"status":  "already_running",
			}, "Recovery already running in another process.")
		}
		defer func() { _ = lock.Close() }()
	}

	gate, err := evaluateAndStartRecoveryBoot(deps.paths, bootID, opts.Auto, opts.Force, opts.DryRun, now)
	if err != nil {
		return a.extendedError("recover", extendedOptions{JSON: opts.JSON}, err)
	}
	if !gate.Allowed {
		if gate.TrippedCrashBreaker && deps.driver != nil {
			_ = deps.driver.Notify(
				ctx,
				"Auto-Recovery Paused (Crash-Loop Safe Mode)",
				gate.Reason+" — inspect sessions and run `agy-swap recover reset-breaker`.",
				"urgent",
				"agy-swap-recover-breaker",
			)
		}
		if gate.Status == "circuit_open_safe_mode" && !opts.Auto {
			if opts.JSON {
				a.writeJSON(extendedEnvelope{Schema: stateSchema, Command: "recover", Error: gate.Reason, Data: map[string]any{
					"boot_id": bootID,
					"status":  gate.Status,
					"ledger":  gate.Ledger,
				}})
				return 2
			}
			fmt.Fprintf(a.Err, "agy-swap recover: %s (run `agy-swap recover reset-breaker` or pass --force)\n", gate.Reason)
			return 2
		}
		return a.recoverReportResult(opts, map[string]any{
			"boot_id": bootID,
			"status":  gate.Status,
			"reason":  gate.Reason,
			"ledger":  gate.Ledger,
		}, fmt.Sprintf("Recover skipped (%s): %s", gate.Status, gate.Reason))
	}

	panes, preflightErr := waitForRecoveryPreflight(ctx, opts, deps)
	if preflightErr != nil {
		if deps.driver != nil && !opts.DryRun {
			_ = deps.driver.Notify(ctx, "Recovery Pre-Flight Timeout", preflightErr.Error(), "warning", "agy-swap-recover")
		}
		return a.extendedError("recover", extendedOptions{JSON: opts.JSON}, preflightErr)
	}

	checkpoints, cpErr := ListPaneCheckpoints(deps.paths)
	if cpErr != nil {
		return a.extendedError("recover", extendedOptions{JSON: opts.JSON}, cpErr)
	}
	buckets := classifyRecoveryCandidates(checkpoints, panes, opts.MaxAge, deps.now().UTC(), deps.isProcessAlive, deps.statPath)

	if opts.DryRun {
		budget := deps.probeBudget(opts.MaxSlots, defaultRecoverMaxCompressorMB)
		return a.recoverReportResult(opts, map[string]any{
			"boot_id":          bootID,
			"status":           "dry_run",
			"preflight_ok":     true,
			"pane_count":       len(panes),
			"checkpoint_count": len(checkpoints),
			"budget":           budget,
			"buckets":          buckets,
		}, renderDryRunRecoverySummary(bootID, buckets, budget))
	}

	if len(buckets.WaitingUser) > 0 && deps.driver != nil {
		_ = deps.driver.Notify(
			ctx,
			fmt.Sprintf("Waiting for Your Input (%d)", len(buckets.WaitingUser)),
			formatWaitingUserSummary(buckets.WaitingUser),
			"warning",
			"agy-swap-waiting",
		)
	}

	summary := RecoveryRunSummary{
		BootID:      bootID,
		Status:      "completed",
		StartedAt:   isoTime(now),
		Queued:      len(buckets.AutoResume),
		WaitingUser: len(buckets.WaitingUser),
		Skipped:     len(buckets.Skipped),
	}

	if len(buckets.AutoResume) > 0 {
		a.runRecoveryWaveLoop(ctx, opts, deps, buckets.AutoResume, &summary)
	}
	if ctx.Err() != nil {
		summary.Status = "interrupted"
	} else if summary.Status == "completed" {
		_ = completeRecoveryBootLedger(deps.paths, bootID, summary, deps.now().UTC())
		if deps.driver != nil && (summary.Launched > 0 || summary.Parked > 0 || summary.Failed > 0) {
			_ = deps.driver.Notify(
				ctx,
				"Session Recovery Complete",
				fmt.Sprintf("Launched %d · Parked %d · Waiting user %d · Failed %d", summary.Launched, summary.Parked, summary.WaitingUser, summary.Failed),
				"info",
				"agy-swap-recover",
			)
		}
	}

	return a.recoverReportResult(opts, map[string]any{
		"boot_id": bootID,
		"summary": summary,
		"buckets": buckets,
	}, fmt.Sprintf("Recovery %s: launched=%d parked=%d waiting_user=%d skipped=%d failed=%d",
		summary.Status, summary.Launched, summary.Parked, summary.WaitingUser, summary.Skipped, summary.Failed))
}

func (a *Application) recoverReportResult(opts recoverOptions, data map[string]any, plainLine string) int {
	if opts.JSON {
		return a.extendedResult("recover", extendedOptions{JSON: true}, data, nil)
	}
	fmt.Fprintln(a.Out, plainLine)
	return 0
}

func waitForRecoveryPreflight(ctx context.Context, opts recoverOptions, deps recoverDeps) ([]sysHoldPaneInfo, error) {
	deadline := deps.now().Add(opts.PreflightTimeout)
	for {
		ready := true
		var lastErr error

		for _, wp := range opts.WaitPaths {
			if err := deps.statPath(wp); err != nil {
				ready = false
				lastErr = fmt.Errorf("waiting for path %s: %w", wp, err)
				break
			}
		}
		if ready && strings.TrimSpace(deps.paths.Accounts) != "" {
			if err := deps.statPath(deps.paths.Accounts); err != nil {
				ready = false
				lastErr = fmt.Errorf("waiting for accounts store %s: %w", deps.paths.Accounts, err)
			}
		}
		var panes []sysHoldPaneInfo
		if ready {
			if deps.driver == nil {
				return nil, errors.New("recover driver unavailable")
			}
			var err error
			panes, err = deps.driver.ListPanes(ctx)
			if err != nil {
				ready = false
				lastErr = fmt.Errorf("waiting for syshold mux: %w", err)
			}
		}
		if ready {
			return panes, nil
		}
		if !deps.now().Before(deadline) {
			if lastErr == nil {
				lastErr = errors.New("recovery pre-flight timed out")
			}
			return nil, lastErr
		}
		if err := deps.sleep(ctx, deps.preflightPoll); err != nil {
			return nil, err
		}
	}
}

func classifyRecoveryCandidates(
	checkpoints []PaneCheckpoint,
	panes []sysHoldPaneInfo,
	maxAge time.Duration,
	now time.Time,
	isAlive func(int) bool,
	statPath func(string) error,
) recoveryBuckets {
	if isAlive == nil {
		isAlive = isProcessAlive
	}
	if statPath == nil {
		statPath = func(p string) error { _, err := os.Stat(p); return err }
	}
	panesByID := make(map[string]sysHoldPaneInfo, len(panes))
	for _, p := range panes {
		panesByID[p.PaneID] = p
	}

	var out recoveryBuckets
	seenPanes := make(map[string]bool, len(checkpoints))

	classifyEntry := func(cand recoveryCandidate, pane sysHoldPaneInfo, cleanOrParked bool, procPID int, hasTimestamp bool) {
		cand.WorkspaceName = pane.WorkspaceName
		cand.TabName = pane.TabName
		if cand.Project == "" && cand.CWD != "" {
			cand.Project = projectNameForCWD(cand.CWD)
		}
		if !pane.isBareShell() {
			cand.SkipReason = "pane_not_bare_shell"
			out.Skipped = append(out.Skipped, cand)
			return
		}
		if procPID > 0 && isAlive(procPID) {
			cand.SkipReason = "process_already_alive"
			out.Skipped = append(out.Skipped, cand)
			return
		}
		if cleanOrParked {
			cand.SkipReason = "clean_exit_or_parked"
			out.Skipped = append(out.Skipped, cand)
			return
		}
		stale := false
		if maxAge > 0 {
			if !hasTimestamp || now.Sub(cand.updatedAtParsed) > maxAge {
				stale = true
			}
		}

		switch {
		case cand.TurnState == "waiting_user":
			if stale {
				cand.SkipReason = "stale_waiting_user"
				out.Skipped = append(out.Skipped, cand)
				return
			}
			out.WaitingUser = append(out.WaitingUser, cand)
		case cand.TurnState == "working" || (cand.HasSubagents && cand.TurnState != "waiting_user"):
			if stale {
				cand.SkipReason = "stale_working"
				out.Skipped = append(out.Skipped, cand)
				return
			}
			if strings.TrimSpace(cand.ConversationID) == "" || !isSafeIdentifierToken(cand.ConversationID) || !isSafeConversationIDSegment(cand.ConversationID) {
				cand.SkipReason = "missing_conversation_id"
				out.Skipped = append(out.Skipped, cand)
				return
			}
			if strings.TrimSpace(cand.CWD) == "" || strings.IndexFunc(cand.CWD, unicode.IsControl) >= 0 || statPath(cand.CWD) != nil {
				cand.SkipReason = "missing_cwd"
				out.Skipped = append(out.Skipped, cand)
				return
			}
			out.AutoResume = append(out.AutoResume, cand)
		default:
			cand.SkipReason = "idle"
			out.Skipped = append(out.Skipped, cand)
		}
	}

	for _, cp := range checkpoints {
		seenPanes[cp.PaneID] = true
		pane, ok := panesByID[cp.PaneID]
		if !ok {
			out.Skipped = append(out.Skipped, recoveryCandidate{
				PaneID:         cp.PaneID,
				ConversationID: cp.ConversationID,
				CWD:            cp.CWD,
				Project:        firstString(cp.Project, projectNameForCWD(cp.CWD)),
				TurnState:      cp.TurnState,
				UpdatedAt:      cp.UpdatedAt,
				Source:         "checkpoint",
				SkipReason:     "pane_missing_in_syshold",
			})
			continue
		}
		ts, parseErr := parseUTC(cp.UpdatedAt)
		hasTS := parseErr == nil
		if !hasTS && pane.StatusUpdatedAtMs > 0 {
			ts = time.UnixMilli(pane.StatusUpdatedAtMs).UTC()
			hasTS = true
		}
		cwd := firstNonEmpty(strings.TrimSpace(cp.CWD), strings.TrimSpace(pane.FgCwd), strings.TrimSpace(pane.Cwd))
		cand := recoveryCandidate{
			PaneID:          cp.PaneID,
			ConversationID:  strings.TrimSpace(cp.ConversationID),
			CWD:             cwd,
			Project:         firstString(cp.Project, projectNameForCWD(cwd)),
			Account:         cp.Account,
			TurnState:       normalizeTurnState(cp.TurnState),
			WaitDetail:      cp.WaitDetail,
			HasSubagents:    cp.HasSubagents,
			TBTaskID:        cp.TBTaskID,
			UpdatedAt:       firstString(cp.UpdatedAt, formatUnixMsISO(pane.StatusUpdatedAtMs)),
			Source:          "checkpoint",
			updatedAtParsed: ts,
		}
		classifyEntry(cand, pane, cp.CleanExit || cp.ParkedByRecover, cp.PID, hasTS)
	}

	// Salvage panes carrying syshold.last_* labels when no checkpoint exists.
	for _, pane := range panes {
		if seenPanes[pane.PaneID] {
			continue
		}
		lastAgent := strings.TrimSpace(pane.Labels["syshold.last_agent"])
		lastSess := strings.TrimSpace(pane.Labels["syshold.last_session"])
		rawState := strings.TrimSpace(pane.Labels["syshold.last_state"])
		if !strings.EqualFold(lastAgent, "agy") || lastSess == "" || rawState == "" {
			continue
		}
		var ts time.Time
		hasTS := false
		if pane.StatusUpdatedAtMs > 0 {
			ts = time.UnixMilli(pane.StatusUpdatedAtMs).UTC()
			hasTS = true
		}
		cwd := firstString(strings.TrimSpace(pane.FgCwd), strings.TrimSpace(pane.Cwd))
		cand := recoveryCandidate{
			PaneID:          pane.PaneID,
			ConversationID:  lastSess,
			CWD:             cwd,
			Project:         projectNameForCWD(cwd),
			TurnState:       normalizeTurnState(rawState),
			TBTaskID:        detectActiveTBTaskID(cwd),
			UpdatedAt:       formatUnixMsISO(pane.StatusUpdatedAtMs),
			Source:          "syshold_labels",
			updatedAtParsed: ts,
		}
		classifyEntry(cand, pane, false, 0, hasTS)
	}

	sort.Slice(out.AutoResume, func(i, j int) bool {
		a, b := out.AutoResume[i], out.AutoResume[j]
		aHasTB, bHasTB := a.TBTaskID != "", b.TBTaskID != ""
		if aHasTB != bHasTB {
			return aHasTB
		}
		if a.HasSubagents != b.HasSubagents {
			return a.HasSubagents
		}
		if !a.updatedAtParsed.Equal(b.updatedAtParsed) {
			return a.updatedAtParsed.After(b.updatedAtParsed)
		}
		return a.PaneID < b.PaneID
	})
	return out
}

func formatUnixMsISO(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return isoTime(time.UnixMilli(ms).UTC())
}

func canAdmitRecoverySlot(budget LocalSessionBudget, maxSlots int) bool {
	if maxSlots <= 0 {
		maxSlots = defaultRecoverMaxSlots
	}
	if budget.TotalSessions >= maxSlots {
		return false
	}
	if !budget.Supported {
		return true
	}
	if budget.VMPressureLevel > vmPressureNormal {
		return false
	}
	compCap := defaultRecoverMaxCompressorMB
	if budget.TotalMemMB > 0 {
		if dyn := dynamicCompressorCeilingMB(budget.TotalMemMB); dyn < compCap {
			compCap = dyn
		}
	}
	if budget.CompressorMB >= compCap {
		return false
	}
	if budget.SwapUsedMB >= defaultRecoverMaxSwapMB {
		return false
	}
	return true
}

func buildRecoveryPrompt(cand recoveryCandidate) string {
	var extras []string
	if isSafeIdentifierToken(cand.TBTaskID) {
		extras = append(extras, "tb="+cand.TBTaskID)
	}
	if cand.HasSubagents {
		extras = append(extras, "subagents=active")
	}
	suffix := ""
	if len(extras) > 0 {
		suffix = " [" + strings.Join(extras, " ") + "]"
	}
	return stripControlChars("[agy-swap recover] Resumed after unexpected shutdown" + suffix + ". Check git status and tb list, verify or revive any interrupted subagents/tasks, and continue from where you stopped without repeating completed work.")
}

func buildRecoveryShellCommand(selfBin string, cand recoveryCandidate, prompt string) (string, error) {
	if strings.TrimSpace(selfBin) == "" {
		selfBin = "agy-swap"
	}
	if strings.IndexFunc(cand.CWD, unicode.IsControl) >= 0 || strings.IndexFunc(selfBin, unicode.IsControl) >= 0 {
		return "", errors.New("recovery command contains unsafe control characters")
	}
	if !isSafeIdentifierToken(cand.ConversationID) {
		return "", errors.New("recovery conversation_id contains unsafe characters")
	}
	cleanPrompt := stripControlChars(prompt)
	return fmt.Sprintf(
		"cd %s && %s run --auto-swap -- --resume %s -i %s",
		shellSingleQuote(cand.CWD),
		shellSingleQuote(selfBin),
		shellSingleQuote(cand.ConversationID),
		shellSingleQuote(cleanPrompt),
	), nil
}

func (a *Application) runRecoveryWaveLoop(
	ctx context.Context,
	opts recoverOptions,
	deps recoverDeps,
	queue []recoveryCandidate,
	summary *RecoveryRunSummary,
) {
	pending := append([]recoveryCandidate(nil), queue...)
	active := make([]*activeRecoveredSlot, 0, opts.MaxSlots)
	swarmProbe := newSwarmActivityProbe(deps.paths.Home, nil)
	blockedPolls := 0

	for len(pending) > 0 || len(active) > 0 {
		if ctx.Err() != nil {
			return
		}
		panes, listErr := deps.driver.ListPanes(ctx)
		panesByID := make(map[string]sysHoldPaneInfo, len(panes))
		if listErr == nil {
			for _, p := range panes {
				panesByID[p.PaneID] = p
			}
		}

		// 1. Inspect active slots for completion, waiting_user, or idle auto-park.
		nextActive := active[:0]
		for _, slot := range active {
			now := deps.now().UTC()
			cp, hasCP := ReadPaneCheckpoint(deps.paths, slot.Candidate.PaneID)
			pane, hasPane := panesByID[slot.Candidate.PaneID]
			if listErr == nil && !hasPane {
				continue
			}
			if listErr == nil && pane.Exited {
				continue
			}
			procPID := cp.ChildPID
			if procPID <= 0 {
				procPID = cp.PID
			}
			cpAlive := hasCP && procPID > 0 && deps.isProcessAlive(procPID)
			if listErr == nil && pane.isBareShell() && !cpAlive && now.Sub(slot.StartedAt) >= deps.readinessTimeout {
				continue
			}

			convID := firstString(cp.ConversationID, slot.Candidate.ConversationID)
			swarmSnap := swarmProbe.Snapshot(convID)
			liveSubagents := cp.HasSubagents || swarmSnap.HasSwarm || swarmSnap.ActiveWorkers > 0 || swarmSnap.ActiveSubagents > 0

			if hasCP && cp.TurnState == "waiting_user" {
				_ = deps.driver.Notify(
					ctx,
					"Waiting for Your Input: "+firstString(slot.Candidate.Project, slot.Candidate.PaneID),
					firstString(cp.WaitDetail, "Recovered session paused for user response"),
					"warning",
					"agy-swap-waiting",
				)
				// Hand off to user; never auto-park a waiting_user session.
				continue
			}

			if hasCP && cp.TurnState == "idle" && !liveSubagents {
				if opts.IdlePark == 0 {
					if cpAt, parseErr := parseUTC(cp.UpdatedAt); parseErr == nil && !cpAt.Before(slot.StartedAt) {
						continue
					}
				}
				if slot.IdleSince.IsZero() {
					slot.IdleSince = now
				}
				if opts.IdlePark > 0 && now.Sub(slot.IdleSince) >= opts.IdlePark {
					if parkRecoveredSlot(ctx, deps, slot, cp, summary) {
						continue
					}
					// A draft or an unreadable pane keeps the slot. Look again after
					// another idle period instead of capturing the screen every poll.
					slot.IdleSince = now
				}
			} else {
				slot.IdleSince = time.Time{}
			}
			nextActive = append(nextActive, slot)
		}
		active = nextActive

		// 2. Promote pending items while slots and host RAM allow.
		for len(pending) > 0 && len(active) < opts.MaxSlots {
			budget := deps.probeBudget(opts.MaxSlots, defaultRecoverMaxCompressorMB)
			if !canAdmitRecoverySlot(budget, opts.MaxSlots) {
				break
			}
			cand := pending[0]
			pending = pending[1:]
			slot, launchErr := launchRecoveredPane(ctx, deps, cand)
			switch {
			case launchErr == nil:
				summary.Launched++
				active = append(active, slot)
				blockedPolls = 0
			case errors.Is(launchErr, errRecoveryPaneInUse), errors.Is(launchErr, errRecoveryPaneClosed):
				summary.Skipped++
			default:
				summary.Failed++
			}
		}

		if len(pending) == 0 && len(active) == 0 {
			break
		}
		if len(pending) > 0 && len(active) == 0 {
			blockedPolls++
			if blockedPolls >= maxRecoverBlockedPolls {
				summary.Status = "deferred_resource_pressure"
				if deps.driver != nil {
					_ = deps.driver.Notify(
						ctx,
						"Recovery Deferred (Resource Cap)",
						fmt.Sprintf("%d queued session(s) deferred until RAM/slots free up", len(pending)),
						"warning",
						"agy-swap-recover",
					)
				}
				break
			}
		} else {
			blockedPolls = 0
		}
		if err := deps.sleep(ctx, deps.pollInterval); err != nil {
			return
		}
	}
}

var (
	errRecoveryPaneInUse  = errors.New("pane is no longer an idle shell")
	errRecoveryPaneClosed = errors.New("pane was closed before recovery")
	errRecoveryNotReady   = errors.New("recovered session did not become ready")
)

func requireFreeRecoveryPane(ctx context.Context, deps recoverDeps, paneID string) error {
	panes, err := deps.driver.ListPanes(ctx)
	if err != nil {
		return err
	}
	for _, p := range panes {
		if p.PaneID != paneID {
			continue
		}
		if p.isBareShell() {
			return nil
		}
		return errRecoveryPaneInUse
	}
	return errRecoveryPaneClosed
}

func launchRecoveredPane(ctx context.Context, deps recoverDeps, cand recoveryCandidate) (*activeRecoveredSlot, error) {
	if deps.acquireBootGate != nil {
		lease, err := deps.acquireBootGate(ctx, BootGateOptions{Enabled: true})
		if err != nil {
			return nil, err
		}
		if lease != nil {
			defer lease.Release()
		}
	}

	selfBin := ""
	if deps.resolveSelfBin != nil {
		selfBin = deps.resolveSelfBin()
	}
	prompt := buildRecoveryPrompt(cand)
	cmdStr, cmdErr := buildRecoveryShellCommand(selfBin, cand, prompt)
	if cmdErr != nil {
		return nil, cmdErr
	}
	// A queued session can wait minutes for a free slot, so the pane may have
	// been put to other use since the plan was made.
	if err := requireFreeRecoveryPane(ctx, deps, cand.PaneID); err != nil {
		return nil, err
	}
	launchedAt := deps.now().UTC()
	if err := deps.driver.SendText(ctx, cand.PaneID, cmdStr, true); err != nil {
		return nil, err
	}

	deadline := launchedAt.Add(deps.readinessTimeout)
	fallbackInjected := false
	confirmedAlive := false

	for {
		now := deps.now().UTC()
		cp, hasCP := ReadPaneCheckpoint(deps.paths, cand.PaneID)
		cpFresh := false
		if hasCP {
			if cpAt, parseErr := parseUTC(cp.UpdatedAt); parseErr == nil && !cpAt.Before(launchedAt) {
				cpFresh = true
				if cp.CleanExit {
					return nil, errRecoveryNotReady
				}
				confirmedAlive = true
				if cp.TurnState == "working" || cp.TurnState == "waiting_user" {
					return &activeRecoveredSlot{Candidate: cand, StartedAt: launchedAt}, nil
				}
			}
		}

		elapsed := now.Sub(launchedAt)
		if !fallbackInjected && elapsed >= deps.fallbackAfter {
			alive := false
			if cpFresh && !cp.CleanExit {
				alive = (cp.ChildPID > 0 && deps.isProcessAlive(cp.ChildPID)) || (cp.PID > 0 && deps.isProcessAlive(cp.PID))
			}
			if !alive {
				if panes, err := deps.driver.ListPanes(ctx); err == nil {
					for _, p := range panes {
						if p.PaneID == cand.PaneID && !p.Exited && !p.isBareShell() {
							alive = true
							break
						}
					}
				}
			}
			if !alive {
				if scr, err := deps.driver.CaptureScreen(ctx, cand.PaneID, 25); err == nil && looksLikeAgyTUIScreen(scr) {
					alive = true
				}
			}
			if alive {
				confirmedAlive = true
				fallbackInjected = true
				_ = deps.driver.SendText(ctx, cand.PaneID, prompt, true)
			}
		}

		if !now.Before(deadline) {
			break
		}
		if err := deps.sleep(ctx, deps.readinessPoll); err != nil {
			return nil, err
		}
	}

	if cp, hasCP := ReadPaneCheckpoint(deps.paths, cand.PaneID); hasCP && cp.CleanExit {
		if cpAt, parseErr := parseUTC(cp.UpdatedAt); parseErr == nil && !cpAt.Before(launchedAt) {
			return nil, errRecoveryNotReady
		}
	}
	if confirmedAlive {
		return &activeRecoveredSlot{Candidate: cand, StartedAt: launchedAt}, nil
	}
	if panes, err := deps.driver.ListPanes(ctx); err == nil {
		for _, p := range panes {
			if p.PaneID == cand.PaneID && !p.Exited && !p.isBareShell() {
				return &activeRecoveredSlot{Candidate: cand, StartedAt: launchedAt}, nil
			}
		}
	}
	return nil, errRecoveryNotReady
}

func looksLikeAgyTUIScreen(screenText string) bool {
	lower := strings.ToLower(screenText)
	return strings.Contains(lower, "antigravity") ||
		strings.Contains(lower, "ask anything") ||
		strings.Contains(lower, "type / for commands") ||
		strings.Contains(lower, "agy-swap")
}

// screenPromptIsEmpty reports whether the agy prompt box is empty. The box sits
// between the last two horizontal rules of the screen and holds a lone ">"
// when nothing is typed. Anything else, including a screen without that
// layout (a menu, a modal, a shell), counts as possibly holding a draft.
func screenPromptIsEmpty(screen string) bool {
	lines := strings.Split(ansiPattern.ReplaceAllString(oscPattern.ReplaceAllString(screen, ""), ""), "\n")
	var rules []int
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "───") {
			rules = append(rules, i)
		}
	}
	if len(rules) < 2 {
		return false
	}
	// The lower rule carries the context gauge, which output text never draws.
	if !strings.Contains(lines[rules[len(rules)-1]], "ctx ") {
		return false
	}
	var box []string
	for _, line := range lines[rules[len(rules)-2]+1 : rules[len(rules)-1]] {
		if text := strings.TrimSpace(line); text != "" {
			box = append(box, text)
		}
	}
	return len(box) == 1 && box[0] == ">"
}

// oscPattern matches an OSC sequence with its payload (titles, hyperlinks).
var oscPattern = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// paneSafeToExit checks the pane before /exit is typed into it. It reports
// false unless the pane is listed and still running agy, its screen is
// readable, and the prompt is confirmed empty. That keeps /exit out of a shell
// that replaced an exited agy and keeps a draft from being submitted.
func paneSafeToExit(ctx context.Context, driver recoverPaneDriver, paneID string) (string, bool) {
	panes, err := driver.ListPanes(ctx)
	if err != nil {
		return "", false
	}
	found := false
	for _, p := range panes {
		if p.PaneID != paneID {
			continue
		}
		if p.Exited || p.isBareShell() {
			return "", false
		}
		found = true
		break
	}
	if !found {
		return "", false
	}
	screen, err := driver.CaptureScreen(ctx, paneID, 40)
	if err != nil || !screenPromptIsEmpty(screen) {
		return screen, false
	}
	return screen, true
}

func parkRecoveredSlot(ctx context.Context, deps recoverDeps, slot *activeRecoveredSlot, cp PaneCheckpoint, summary *RecoveryRunSummary) bool {
	if deps.driver == nil {
		return false
	}
	screenText, safe := paneSafeToExit(ctx, deps.driver, slot.Candidate.PaneID)
	if !safe {
		return false
	}
	tail := extractTailSummary(screenText, 240)
	if tail == "" {
		tail = "Session reached idle after recovery and was parked to free memory."
	}
	if err := deps.driver.SendText(ctx, slot.Candidate.PaneID, "/exit", true); err != nil {
		return false
	}
	procPID := cp.ChildPID
	if procPID <= 0 {
		procPID = cp.PID
	}
	if !waitExitForPane(ctx, deps, slot.Candidate.PaneID, procPID) {
		return false
	}
	_ = deps.driver.Notify(
		ctx,
		"Recovered & Parked: "+firstString(slot.Candidate.Project, slot.Candidate.PaneID),
		tail,
		"info",
		"agy-swap-recover",
	)

	if fresh, ok := ReadPaneCheckpoint(deps.paths, slot.Candidate.PaneID); ok {
		cp = fresh
	}
	convID := firstString(cp.ConversationID, slot.Candidate.ConversationID)
	_ = deps.driver.SetPaneStatus(ctx, slot.Candidate.PaneID, "done", "agy", convID, "parked after recovery", true)
	cp.PaneID = slot.Candidate.PaneID
	cp.ConversationID = convID
	cp.TurnState = "idle"
	cp.WaitDetail = ""
	cp.CleanExit = true
	cp.ParkedByRecover = true
	cp.UpdatedAt = isoTime(deps.now().UTC())
	_ = WritePaneCheckpoint(deps.paths, cp)
	if summary != nil {
		summary.Parked++
	}
	return true
}

func waitExitForPane(ctx context.Context, deps recoverDeps, paneID string, pid int) bool {
	deadline := deps.now().Add(deps.exitWaitTimeout)
	for {
		pidDead := pid <= 0 || !deps.isProcessAlive(pid)
		shellBack := false
		if panes, err := deps.driver.ListPanes(ctx); err == nil {
			paneFound := false
			for _, p := range panes {
				if p.PaneID == paneID {
					paneFound = true
					if p.Exited || p.isBareShell() {
						shellBack = true
					}
					break
				}
			}
			if !paneFound {
				shellBack = true
			}
		}
		if pidDead && shellBack {
			return true
		}
		if !deps.now().Before(deadline) {
			return false
		}
		if err := deps.sleep(ctx, deps.exitPollInterval); err != nil {
			return false
		}
	}
}

func extractTailSummary(screenText string, maxChars int) string {
	lines := strings.Split(screenText, "\n")
	var kept []string
	for i := len(lines) - 1; i >= 0 && len(kept) < 3; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		kept = append(kept, trimmed)
	}
	if len(kept) == 0 {
		return ""
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	joined := strings.Join(kept, " · ")
	runes := []rune(joined)
	if maxChars > 0 && len(runes) > maxChars {
		if maxChars <= 3 {
			return string(runes[:maxChars])
		}
		return strings.TrimSpace(string(runes[:maxChars-3])) + "..."
	}
	return joined
}

func formatWaitingUserSummary(items []recoveryCandidate) string {
	parts := make([]string, 0, len(items))
	for _, it := range items {
		label := firstString(it.Project, it.PaneID)
		if it.WaitDetail != "" {
			label += " (" + it.WaitDetail + ")"
		}
		parts = append(parts, label)
	}
	return strings.Join(parts, ", ")
}

func renderDryRunRecoverySummary(bootID string, buckets recoveryBuckets, budget LocalSessionBudget) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Dry-run recovery plan (boot_id=%s, sessions=%d/%d, comp=%dMB, swap=%dMB, pressure=%d):\n",
		bootID, budget.TotalSessions, budget.MaxLocalSessions, budget.CompressorMB, budget.SwapUsedMB, budget.VMPressureLevel)
	fmt.Fprintf(&b, "  auto_resume_queue (%d):\n", len(buckets.AutoResume))
	for _, c := range buckets.AutoResume {
		fmt.Fprintf(&b, "    - %s [%s] conv=%s source=%s tb=%s subagents=%v\n", c.PaneID, firstString(c.Project, c.CWD), c.ConversationID, c.Source, firstString(c.TBTaskID, "-"), c.HasSubagents)
	}
	fmt.Fprintf(&b, "  waiting_user_notify (%d):\n", len(buckets.WaitingUser))
	for _, c := range buckets.WaitingUser {
		fmt.Fprintf(&b, "    - %s [%s] detail=%s conv=%s\n", c.PaneID, firstString(c.Project, c.CWD), firstString(c.WaitDetail, "waiting_user"), c.ConversationID)
	}
	fmt.Fprintf(&b, "  skip_idle_or_stale (%d)\n", len(buckets.Skipped))
	return b.String()
}
