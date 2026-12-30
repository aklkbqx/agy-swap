package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

var (
	autoSwapNow = func() time.Time { return time.Now().UTC() }

	autoSwapWaitSleep = func(ctx context.Context, d time.Duration) {
		if d <= 0 {
			return
		}
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}

	autoSwapPollInterval        = 100 * time.Millisecond
	autoSwapSettleDelay         = 100 * time.Millisecond
	autoSwapFlushGrace          = 350 * time.Millisecond
	defaultDescendantSweepGrace = 500 * time.Millisecond
	autoSwapDrainHardCap        = 2 * time.Second
	autoSwapSwarmDrainHardCap   = 5 * time.Second
)

const (
	mcpDrainWriteFreshWindow = 500 * time.Millisecond
	mcpDrainDeferStep        = 100 * time.Millisecond
)

var mcpDrainDeferHook func()

func mcpOAuthTokenWriteInProgress(paths Paths, now time.Time) bool {
	p := paths.MCPOAuthTokensPath()
	if p == "" {
		return false
	}
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if info.Size() == 0 {
		return true
	}
	age := now.Sub(info.ModTime())
	return age >= -time.Second && age < mcpDrainWriteFreshWindow
}

func effectiveAutoSwapDrainHardCap(hasSwarm bool) time.Duration {
	if hasSwarm && autoSwapSwarmDrainHardCap > autoSwapDrainHardCap {
		return autoSwapSwarmDrainHardCap
	}
	return autoSwapDrainHardCap
}

type runChildOutcome struct {
	Trigger              string        // string(Class); "" when the child exited on its own
	Class                agyErrorClass // why the session was stopped for recovery
	Family               string        // quota family of the error or of the running model
	ActiveModelFamily    string        // active session model family observed before trigger/exit
	Model                string        // model key named by the error, if any
	Label                string        // session model label when the error hit
	ActiveModelLabel     string        // last observed session model label before exit
	ActiveModelSlug      string        // last observed resolved model slug before exit
	ActiveModelChanged   bool          // true when the session switched models mid-run
	ResetIn              time.Duration // parsed "Resets in <dur>" from error text, if present
	ActualEmail          string        // conflicting applyAuthResult email on auth_mismatch
	BlockedStatus        string        // last non-empty reason status when reactive guard blocked drain
	BlockedReason        string        // human-readable reason reactive guard blocked drain
	FatalLine            string        // raw fatal halt line (TOS_VIOLATION / VALIDATION_REQUIRED)
	FatalPersisted       bool          // true once circuit_open or verify_required was persisted
	FirstTurnCompleted   bool          // true once a resumed child completed a turn cleanly
	CompletedTurns       int           // number of clean completed turns observed on this attempt
	ObservedUserInputs   []string      // real HandleUserInput user texts captured during this attempt
	ResumeFallback       bool          // true when post-resume fatal error triggered 1-shot clean fallback
	ResumeFallbackReason string        // human-readable reason for 1-shot clean fallback
	ManualRequestID      string
	ManualReloadOverride string
	ManualTargetEmail    string    // target account email when stopped by manual switch trigger
	ManualTargetAlias    string    // display alias for target account when stopped by manual switch
	ExitedAt             time.Time // timestamp when child process exited/completed drain
	WaitErr              error
	ScreenKnown          bool // true when AltScreen reflects what the child's terminal showed
	AltScreen            bool // true when the child ended on the alternate screen
}

func isRealAgyBinary(execPath string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(execPath)))
	return base == "agy" || base == "agy.exe" || base == ".agy.real"
}

var builtinRunTargets = map[string]string{
	"agy":    "agy",
	"gemini": "gemini",
	"claude": "claude",
	"gpt":    "gpt",
}

func resolveRunTarget(settings AppSettings, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "agy"
	}
	if target, ok := settings.Targets[name]; ok {
		if !target.Enabled {
			return "", fmt.Errorf("target %q is disabled", name)
		}
		command := strings.TrimSpace(target.Command)
		if command == "" {
			return "", fmt.Errorf("target %q has no executable command", name)
		}
		return command, nil
	}
	if command, ok := builtinRunTargets[name]; ok {
		return command, nil
	}
	return "", fmt.Errorf("unknown target %q; configure it with 'agy-swap target set'", name)
}

func (a *Application) prepareRunAccount(ctx context.Context, target string, settings AppSettings) error {
	return a.prepareRunAccountWithManual(ctx, target, settings, true)
}

func (a *Application) prepareRunAccountWithManual(ctx context.Context, target string, settings AppSettings, recordManual bool) error {
	if strings.TrimSpace(target) == "" {
		return nil
	}
	accounts, err := a.store.Load(true)
	if err != nil {
		return err
	}
	email, err := resolveConfiguredTarget(target, accounts, settings)
	if err != nil {
		return err
	}
	if email == "" {
		return errors.New("account not found")
	}
	return a.switchRunAccount(ctx, email, accounts.ByEmail[email], recordManual)
}

func (a *Application) switchRunAccount(ctx context.Context, email string, account Account, recordManual bool) error {
	token, err := a.accountToken(ctx, account)
	if err != nil {
		return fmt.Errorf("read account credential: %w", err)
	}
	if !a.applyAccountWithModeManual(ctx, token, email, "", recordManual) {
		return fmt.Errorf("failed to switch to %s", email)
	}
	fmt.Fprint(a.Out, renderRunReceipt(
		makePalette(a.color),
		runToneSuccess,
		fmt.Sprintf("Switched to %s before running.", email),
		nil,
		resolveRunTUIWidth(a.Out),
		tuiUseASCII(os.Getenv),
	))
	return nil
}

const liveAttemptLogPruneAge = 10 * time.Minute

// pruneOldCLISwapLogs removes stale dead-process cli-swap-*.log files older
// than maxAge or exceeding keep, and prunes older attempts (>10m) for live
// supervisor PIDs while always retaining the latest 2 attempts per live PID.
func pruneOldCLISwapLogs(logDir string, keep int, maxAge time.Duration) {
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return
	}
	now := time.Now()
	type deadLog struct {
		path    string
		modTime time.Time
	}
	type liveAttemptLog struct {
		path    string
		attempt int
		modTime time.Time
	}
	var dead []deadLog
	liveByPID := make(map[int][]liveAttemptLog)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "cli-swap-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		fullPath := filepath.Join(logDir, name)
		if m := cliSwapLogAttemptRE.FindStringSubmatch(name); len(m) == 3 {
			pid, err1 := strconv.Atoi(m[1])
			attempt, err2 := strconv.Atoi(m[2])
			if err1 == nil && err2 == nil && pid > 0 && isProcessAlive(pid) {
				liveByPID[pid] = append(liveByPID[pid], liveAttemptLog{
					path:    fullPath,
					attempt: attempt,
					modTime: info.ModTime(),
				})
				continue
			}
		}
		if maxAge > 0 && now.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(fullPath)
			continue
		}
		dead = append(dead, deadLog{path: fullPath, modTime: info.ModTime()})
	}
	for _, logs := range liveByPID {
		if len(logs) <= 2 {
			continue
		}
		sort.Slice(logs, func(i, j int) bool {
			if logs[i].attempt != logs[j].attempt {
				return logs[i].attempt > logs[j].attempt
			}
			return logs[i].modTime.After(logs[j].modTime)
		})
		for _, old := range logs[2:] {
			if now.Sub(old.modTime) > liveAttemptLogPruneAge {
				_ = os.Remove(old.path)
			}
		}
	}
	if keep >= 0 && len(dead) > keep {
		sort.Slice(dead, func(i, j int) bool { return dead[i].modTime.After(dead[j].modTime) })
		for _, old := range dead[keep:] {
			_ = os.Remove(old.path)
		}
	}
}

// pruneSupervisorAttemptLogs retains only the latest keep attempt logs owned by
// supPID in logDir (never removing keepPath if non-empty).
func pruneSupervisorAttemptLogs(logDir string, supPID, keep int, keepPath string) {
	if strings.TrimSpace(logDir) == "" || supPID <= 0 || keep <= 0 {
		return
	}
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return
	}
	type attemptLog struct {
		path    string
		attempt int
		modTime time.Time
	}
	var owned []attemptLog
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		m := cliSwapLogAttemptRE.FindStringSubmatch(name)
		if len(m) != 3 {
			continue
		}
		pid, err1 := strconv.Atoi(m[1])
		attempt, err2 := strconv.Atoi(m[2])
		if err1 != nil || err2 != nil || pid != supPID {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		owned = append(owned, attemptLog{
			path:    filepath.Join(logDir, name),
			attempt: attempt,
			modTime: info.ModTime(),
		})
	}
	if len(owned) <= keep {
		return
	}
	sort.Slice(owned, func(i, j int) bool {
		if owned[i].attempt != owned[j].attempt {
			return owned[i].attempt > owned[j].attempt
		}
		return owned[i].modTime.After(owned[j].modTime)
	})
	cleanKeep := ""
	if keepPath != "" {
		cleanKeep = filepath.Clean(keepPath)
	}
	for _, old := range owned[keep:] {
		if cleanKeep != "" && filepath.Clean(old.path) == cleanKeep {
			continue
		}
		_ = os.Remove(old.path)
	}
}

func accountTierDisplayLabel(acc Account) string {
	if acc == nil {
		return ""
	}
	if info := resolveAccountTier(acc); info.Trial && !info.Paid && info.Class != tierClassUnknown {
		return accountTierFullLabel(acc)
	}
	snapshot := getMap(acc["quota_snapshot"])
	tier := getMap(snapshot["tier"])
	name := cleanText(getString(tier, "name"))
	id := cleanText(getString(tier, "id"))
	if name == "" && id != "" {
		name = tierNames[id]
	}
	if name == "" {
		name = id
	}
	return name
}

func (a *Application) cmdRunNow(ctx context.Context, opts extendedOptions, positional []string) int {
	if len(positional) > 0 && positional[0] == "now" {
		positional = positional[1:]
	}
	if len(positional) > 0 {
		return a.extendedError("run", opts, errors.New("usage: run [now] [--account ACCOUNT] [--target NAME] [--auto-swap] [--handoff clean-summary|resume] [-- AGY_ARGS...]"))
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("run now", opts, err)
	}
	command, path, err := a.resolveRunExecutable(settings, opts.Target)
	if err != nil {
		return a.extendedError("run now", opts, err)
	}
	if code, ok := a.prepareRunAccounts(ctx, &opts, settings); !ok {
		return code
	}

	handoffMode := opts.Handoff
	if handoffMode == "" {
		handoffMode = settings.AutoSwap.HandoffMode
	}
	if handoffMode == "" {
		handoffMode = "clean-summary"
	}
	cwd, _ := os.Getwd()
	s := &runNowSession{
		blockedJournal: &blockedJournalGate{},
		opts:           opts,
		settings:       settings,
		command:        command,
		execPath:       path,
		handoffMode:    handoffMode,
		cwd:            cwd,
		autoSwapActive: opts.AutoSwap || settings.AutoSwap.Enabled,
		interactiveTTY: a.stdinTTY && a.stdoutTTY,
		isAgyTarget:    opts.Target == "" || opts.Target == "agy" || command == "agy" || command == "agy.exe",
		ui:             newAutoSwapTransitionUIWithLang(a.Err, a.color, settings.UI.Language),
	}

	// For supervised agy runs, unwrap any agy-swap session-guard shell wrapper so
	// we spawn the real binary directly with AGY_SWAP_SKIP_SYNC=1 and
	// AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1, never injecting --dangerously-skip-permissions.
	if s.autoSwapActive && s.isAgyTarget {
		s.execPath = unwrapManagedAgyBinary(a.paths.Home, path)
	}

	// Let the foreground child own SIGINT directly while forwarding cancellation
	// cleanly via cross-OS process group / Job Object draining and restoring
	// terminal state + harvesting refreshed session tokens afterward.
	runTerm := captureTerminalState(a.In, a.Out)
	defer func() {
		// Each child's screen modes were already reset when it ended.
		runTerm.Restore(false)
		a.resetTerminalLineReader()
	}()
	sigintGuard := make(chan os.Signal, 1)
	signal.Notify(sigintGuard, os.Interrupt)
	defer signal.Stop(sigintGuard)

	if s.autoSwapActive && s.isAgyTarget && strings.TrimSpace(a.paths.Home) != "" {
		pruneOldCLISwapLogs(filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "log"), 20, 24*time.Hour)
	}
	if s.isAgyTarget {
		a.repairRunSessionToken(ctx)
		if s.interactiveTTY {
			a.warnStaleBackgroundSessions(ctx)
		}
		maybePrintWindowsCleanSummaryBanner(a.Err, s.interactiveTTY, s.autoSwapActive, s.isAgyTarget, runtime.GOOS, a.color)
		if _, allowed := a.checkLocalSessionAdmission(s); !allowed {
			return budgetAdmissionExitCode
		}
	}
	if s.autoSwapActive {
		a.warnAutoSwapCircuitOpen()
	}
	return a.superviseRunNow(ctx, s)
}

func (a *Application) warnAutoSwapCircuitOpen() {
	if a == nil || a.store == nil || a.Err == nil {
		return
	}
	state := a.loadAutoSwapState()
	if msg := formatAutoSwapCircuitOpenWarning(state, a.color); msg != "" {
		fmt.Fprint(a.Err, msg)
	}
}

func (a *Application) finishRunExit(ctx context.Context, command string, opts extendedOptions, waitErr error) int {
	if waitErr == nil {
		return 0
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return a.cancelledRunExit(opts, ctx.Err())
	}
	if ctx.Err() != nil {
		return a.extendedError("run now", opts, ctx.Err())
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode()
	}
	return a.extendedError("run now", opts, fmt.Errorf("%s exited: %w", command, waitErr))
}

func (a *Application) cancelledRunExit(opts extendedOptions, cause error) int {
	if opts.JSON {
		return a.extendedError("run now", opts, cause)
	}
	fmt.Fprintln(a.Out, "Cancelled.")
	return 1
}

func (a *Application) runManagedChild(ctx context.Context, execPath string, args []string, watchQuota bool, launchTime time.Time, sessionEmail, sessionLogPath string) runChildOutcome {
	return a.runManagedChildWith(ctx, managedLaunch{
		ExecPath:       execPath,
		Args:           args,
		WatchQuota:     watchQuota,
		LaunchTime:     launchTime,
		SessionEmail:   sessionEmail,
		SessionLogPath: sessionLogPath,
	})
}

func (a *Application) runManagedChildWith(ctx context.Context, l managedLaunch) runChildOutcome {
	return a.runManagedChildSession(ctx, l, managedRunOpts{})
}

func (a *Application) attachChildPipeDrainHooks(
	ctx context.Context,
	l managedLaunch,
	cmd *exec.Cmd,
	handle *managedChildHandle,
	trig *childTrigger,
	hasSwarm bool,
) func() {
	var drainWg sync.WaitGroup
	var drainOnce sync.Once
	drainStop := make(chan struct{})
	triggerDrain := func() {
		drainOnce.Do(func() {
			handle.snapshotDescendants(cmd)
			handle.signalGraceful(cmd)
			drainWg.Add(1)
			go func() {
				defer drainWg.Done()
				a.escalateChildDrainWithCap(ctx, drainStop, cmd, handle, l.SessionLogPath, logFileSize(l.SessionLogPath), effectiveAutoSwapDrainHardCap(hasSwarm))
			}()
		})
	}
	trig.onFatal = func(info agyErrorInfo, line string) {
		a.handleFatalHaltPersistence(l.SessionEmail, info.Class, line)
		trig.markFatalPersisted()
		triggerDrain()
	}
	trig.onResumeFallback = func(string) {
		triggerDrain()
	}
	trig.onTrigger = func() {
		triggerDrain()
	}
	return func() {
		close(drainStop)
		drainWg.Wait()
	}
}

// lockedWriter serializes concurrent Write calls to an underlying io.Writer and
// intentionally omits io.ReaderFrom so os/exec uses serialized Write calls
// instead of unsynchronized bytes.(*Buffer).ReadFrom when cmd.Stderr shares a
// non-file writer with background watchers.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	if l == nil || l.w == nil {
		return len(p), nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func (a *Application) runManagedChildSession(ctx context.Context, l managedLaunch, opts managedRunOpts) runChildOutcome {
	execPath, args, watchQuota := l.ExecPath, l.Args, l.WatchQuota
	build := func() *exec.Cmd {
		cmd := exec.Command(execPath, args...)
		cmd.Env = childEnvForLaunch(watchQuota || opts.WatchManualSwitch, os.Environ(), runtime.GOOS, os.Getpid())
		return cmd
	}
	interactiveTTY := a.stdinTTY && a.stdoutTTY
	errOut := a.Err
	if errOut != nil {
		if _, isFile := errOut.(*os.File); !isFile {
			errOut = &lockedWriter{w: errOut}
		}
	}
	cmd, bridge, handle, onPTY := a.startManagedPTY(l, build)
	if !onPTY {
		cmd = build()
		handle = configureManagedChild(cmd, interactiveTTY)
	} else if bridge != nil && (watchQuota || opts.WatchManualSwitch) {
		bridge.enableManualClick(hudipc.ResolveHUDStateDir(os.Getenv), a.paths.ConfigDir, os.Getpid())
	}
	ptyOutcome := "pipe_fallback"
	if onPTY {
		ptyOutcome = "pty_started"
	}
	a.logClickDebug(os.Getpid(), "supervisor", "pty_decision", ptyOutcome, "", map[string]any{
		"stage":               "child_launch",
		"l_pty":               l.PTY,
		"on_pty":              onPTY,
		"stdin_tty":           a.stdinTTY,
		"stdout_tty":          a.stdoutTTY,
		"watch_quota":         watchQuota,
		"watch_manual_switch": opts.WatchManualSwitch,
		"enable_manual_click": onPTY && bridge != nil && (watchQuota || opts.WatchManualSwitch),
		"term_program":        strings.TrimSpace(os.Getenv("TERM_PROGRAM")),
		"term":                strings.TrimSpace(os.Getenv("TERM")),
	})
	defer handle.close()
	defer bridge.close()
	model := &sessionModel{}
	trig := &childTrigger{}
	trig.armResumeFallback(opts.ResumeFallbackArmed)

	var wg sync.WaitGroup
	var outPipe, errPipe io.ReadCloser
	if !onPTY {
		outPipe, errPipe = a.wireChildStdio(cmd, watchQuota, interactiveTTY)
		if errPipe == nil {
			cmd.Stderr = errOut
		}
		if err := cmd.Start(); err != nil {
			// Nothing ran, so the terminal is still on the screen it started on.
			return runChildOutcome{WaitErr: err, ScreenKnown: true}
		}
		handle.attachStarted(cmd)
	}
	if opts.OnChildStart != nil && cmd != nil && cmd.Process != nil && cmd.Process.Pid > 0 {
		opts.OnChildStart(cmd.Process.Pid)
	}
	stopPipeDrain := a.attachChildPipeDrainHooks(ctx, l, cmd, handle, trig, opts.HasSwarm)

	retried := newRetriedErrorGate()
	if outPipe != nil {
		wg.Add(1)
		go teeScanChildStream(&wg, outPipe, a.Out, retried, trig, false)
	}
	if errPipe != nil {
		wg.Add(1)
		go teeScanChildStream(&wg, errPipe, errOut, retried, trig, true)
	}

	waitCh := make(chan error, 1)
	go func() {
		wg.Wait()
		waitCh <- cmd.Wait()
	}()

	// Tail the child's dedicated --log-file for both interactive TTY and
	// non-TTY (-p) supervised runs, or fall back to Antigravity log polling on
	// interactive sessions without a dedicated log file.
	monitorCtx, cancelMonitor := context.WithCancel(ctx)
	defer cancelMonitor()
	watchLog := interactiveTTY || strings.TrimSpace(l.SessionLogPath) != ""
	logStop, logDone, monitorDone := a.startManagedWatchersWithOpts(ctx, monitorCtx, l, opts, cmd, handle, bridge, model, trig, errOut, watchQuota, watchLog, onPTY)

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		waitErr = drainManagedChild(cmd, handle, waitCh, effectiveAutoSwapDrainHardCap(opts.HasSwarm))
	}
	exitedAt := autoSwapNow()
	handle.sweepDescendants(defaultDescendantSweepGrace)
	if logStop != nil {
		close(logStop)
		<-logDone
	}
	cancelMonitor()
	if monitorDone != nil {
		<-monitorDone
	}
	stopPipeDrain()
	outcome := trig.snapshot()
	outcome.ExitedAt = exitedAt
	bridge.close()
	if onPTY && bridge != nil && bridge.screen != nil {
		outcome.ScreenKnown = true
		outcome.AltScreen, _, _, _, _, _ = bridge.screen.mouseSnapshot()
	}
	var modelFam string
	if outcome.ActiveModelLabel == "" || outcome.ActiveModelFamily == "" {
		var lbl string
		lbl, modelFam = model.get()
		if outcome.ActiveModelLabel == "" {
			outcome.ActiveModelLabel = lbl
		}
	}
	if outcome.ActiveModelFamily == "" {
		outcome.ActiveModelFamily = strings.ToLower(strings.TrimSpace(firstNonEmpty(
			modelFam,
			modelFamily(outcome.ActiveModelLabel),
			modelFamily(outcome.ActiveModelSlug),
		)))
	}
	outcome.WaitErr = waitErr
	return outcome
}

func readLogChunkFrom(logPath string, offset int64, maxBytes int64) ([]byte, int64) {
	f, err := os.Open(logPath)
	if err != nil {
		return nil, offset
	}
	defer func() { _ = f.Close() }()
	info, statErr := f.Stat()
	if statErr != nil {
		return nil, offset
	}
	if info.Size() < offset {
		offset = 0
	}
	if info.Size() <= offset {
		return nil, offset
	}
	if _, seekErr := f.Seek(offset, io.SeekStart); seekErr != nil {
		return nil, offset
	}
	chunk, readErr := io.ReadAll(io.LimitReader(f, maxBytes))
	if readErr != nil || len(chunk) == 0 {
		return nil, offset
	}
	return chunk, offset + int64(len(chunk))
}

func (a *Application) newReactiveStateWatch() *MultiFileWatch {
	if a == nil {
		return nil
	}
	paths := make([]string, 0, 5)
	if p := strings.TrimSpace(a.paths.Accounts); p != "" {
		paths = append(paths, p)
	}
	if a.store != nil {
		if p := strings.TrimSpace(a.store.QuotaCachePath()); p != "" {
			paths = append(paths, p)
		}
	}
	if p := strings.TrimSpace(a.paths.RuntimeState); p != "" {
		paths = append(paths, p)
	}
	if p := strings.TrimSpace(a.paths.Settings); p != "" {
		paths = append(paths, p)
	}
	if p := a.paths.PoolWakePath(); p != "" {
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		return nil
	}
	w := NewMultiFileWatch(paths...)
	w.Changed() // prime baseline fingerprints
	return w
}

func hasChildFlushMarker(text string) bool {
	return strings.Contains(text, "Stopping conversation stream")
}

func (a *Application) escalateChildDrain(
	ctx context.Context,
	stopCh <-chan struct{},
	cmd *exec.Cmd,
	handle *managedChildHandle,
	logPath string,
	offset int64,
) {
	a.escalateChildDrainWithCap(ctx, stopCh, cmd, handle, logPath, offset, autoSwapDrainHardCap)
}

func (a *Application) escalateChildDrainWithCap(
	ctx context.Context,
	stopCh <-chan struct{},
	cmd *exec.Cmd,
	handle *managedChildHandle,
	logPath string,
	offset int64,
	hardCap time.Duration,
) {
	if hardCap <= 0 {
		hardCap = autoSwapDrainHardCap
	}
	hardTimer := time.NewTimer(hardCap)
	defer hardTimer.Stop()
	pollTicker := time.NewTicker(50 * time.Millisecond)
	defer pollTicker.Stop()

	var graceTimer *time.Timer
	var graceCh <-chan time.Time
	defer func() {
		if graceTimer != nil {
			graceTimer.Stop()
		}
	}()

	drainStart := time.Now()
	var tailBuf strings.Builder
	for {
		select {
		case <-stopCh:
			a.traceJournal("drain", "completed", "", "", "exited", 0, time.Since(drainStart).Milliseconds(), nil)
			return
		case <-ctx.Done():
			handle.forceKill(cmd)
			a.traceJournal("drain", "completed", "", "", "cancelled_force_kill", 0, time.Since(drainStart).Milliseconds(), nil)
			return
		case <-hardTimer.C:
			handle.forceKill(cmd)
			a.traceJournal("drain", "completed", "", "", "hard_cap_force_kill", 0, time.Since(drainStart).Milliseconds(), nil)
			return
		case <-graceCh:
			if a != nil && mcpOAuthTokenWriteInProgress(a.paths, time.Now()) {
				if mcpDrainDeferHook != nil {
					mcpDrainDeferHook()
				}
				graceTimer = time.NewTimer(mcpDrainDeferStep)
				graceCh = graceTimer.C
				continue
			}
			handle.forceKill(cmd)
			a.traceJournal("drain", "completed", "", "", "flush_grace_force_kill", 0, time.Since(drainStart).Milliseconds(), nil)
			return
		case <-pollTicker.C:
			if graceTimer != nil || logPath == "" {
				continue
			}
			chunk, nextOffset := readLogChunkFrom(logPath, offset, 512*1024)
			offset = nextOffset
			if len(chunk) > 0 {
				tailBuf.Write(chunk)
				if tailBuf.Len() > 64*1024 {
					s := tailBuf.String()
					tailBuf.Reset()
					tailBuf.WriteString(s[len(s)-32*1024:])
				}
				if hasChildFlushMarker(tailBuf.String()) {
					graceTimer = time.NewTimer(autoSwapFlushGrace)
					graceCh = graceTimer.C
				}
			}
		}
	}
}

func (a *Application) watchChildLogFileWithOpts(
	ctx context.Context,
	stopCh <-chan struct{},
	cmd *exec.Cmd,
	handle *managedChildHandle,
	logPath string,
	initialOffset int64,
	launchTime time.Time,
	expectedEmail string,
	model *sessionModel,
	trig *childTrigger,
	errOut io.Writer,
	assessRecover func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision,
	opts managedRunOpts,
) {
	ticker := time.NewTicker(autoSwapPollInterval)
	defer ticker.Stop()

	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	go func() {
		select {
		case <-stopCh:
			cancelWatch()
		case <-watchCtx.Done():
		}
	}()

	offset := initialOffset
	var partial string
	st := childLogWatchState{
		ptyActivity:       opts.ptyActivity(),
		onAuthReady:       opts.OnAuthReady,
		onCompletedTurn:   opts.OnCompletedTurn,
		onTurnStateChange: opts.OnTurnStateChange,
	}
	retried := newRetriedErrorGate()
	swarmPaused := opts.SwarmTracker
	if swarmPaused == nil {
		swarmPaused = newSwarmWorkerQuotaTracker()
	}
	guardCache := opts.GuardCache
	if guardCache == nil {
		guardCache = newReactiveGuardCache()
	}
	notifier := opts.liveNotifier()
	trig.setOnBlockedCleared(notifier.clear)
	stateWatch := a.newReactiveStateWatch()
	var lastReevalAt time.Time
	// cleanTurn is set while a turn runs without an error so far.
	var cleanTurn bool
	var cleanTurnSince time.Time

	drainChild := func() {
		handle.snapshotDescendants(cmd)
		timer := time.NewTimer(autoSwapSettleDelay)
		select {
		case <-stopCh:
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
		hasSwarm := opts.HasSwarm || swarmPaused.PausedWorkers() > 0 || (st.observedConvID != "" && hasSwarmOrSubagents(a.paths.Home, st.observedConvID))
		handle.signalGraceful(cmd)
		a.escalateChildDrainWithCap(ctx, stopCh, cmd, handle, logPath, offset, effectiveAutoSwapDrainHardCap(hasSwarm))
	}

	pollLog := func(exited bool) bool {
		if trig.snapshot().Class != agyErrClassNone {
			return true
		}
		chunk, nextOffset := readLogChunkFrom(logPath, offset, 2*1024*1024)
		if nextOffset < offset {
			offset = nextOffset
			partial = ""
		}
		if len(chunk) > 0 {
			offset = nextOffset
			text := partial + string(chunk)
			lines := strings.Split(text, "\n")
			if !bytes.HasSuffix(chunk, []byte("\n")) {
				partial = lines[len(lines)-1]
				lines = lines[:len(lines)-1]
			} else {
				partial = ""
			}
			for _, line := range lines {
				if trig.snapshot().Class != agyErrClassNone {
					return true
				}
				if !a.handleChildLogLineWithNotifier(watchCtx, &st, line, launchTime, expectedEmail, model, trig, retried, swarmPaused, guardCache, notifier, assessRecover) {
					continue
				}
				if snap := trig.snapshot(); !exited && !snap.FatalPersisted && !snap.ResumeFallback {
					drainChild()
				}
				return true
			}
		}
		return false
	}

	for {
		select {
		case <-stopCh:
			// A resumed child can finish between polls. Consume its final
			// log lines before the caller decides whether to relaunch it.
			if trig.resumeFallbackArmed() && ctx.Err() == nil {
				pollLog(true)
			}
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			if pollLog(false) {
				return
			}
			if trig.snapshot().Class != agyErrClassNone {
				return
			}
			if clean := st.turnActive && !st.sawTurnError; clean != cleanTurn {
				cleanTurn, cleanTurnSince = clean, time.Now()
			}
			// Re-evaluate a previously blocked reactive trigger periodically
			// (every reactiveGuardReevalInterval) or immediately when disk
			// state (accounts, quota cache, or runtime state) changes.
			if assessRecover != nil && trig.isBlocked() {
				if blocked, ok := trig.blockedSnapshot(); ok {
					now := time.Now()
					if blocked.expired(now) {
						trig.clearBlocked()
						continue
					}
					// The user moved on to a new turn during the wait. Let it
					// finish: success clears the block, another error keeps it.
					if !blocked.waitUntil.IsZero() && cleanTurn && cleanTurnSince.After(blocked.at) {
						continue
					}
					filesChanged := stateWatch != nil && stateWatch.Changed()
					interval := reactiveGuardReevalInterval
					if interval <= 0 {
						interval = reactiveGuardNegativeCooldown
					}
					minFilesGap := min(time.Second, interval)
					if (filesChanged && (lastReevalAt.IsZero() || now.Sub(lastReevalAt) >= minFilesGap)) || now.Sub(blocked.at) >= interval {
						lastReevalAt = now
						key := reactiveGuardKey{
							class:        blocked.info.Class,
							family:       blocked.family,
							activeFamily: strings.ToLower(strings.TrimSpace(blocked.info.ActiveModelFamily)),
							model:        firstString(blocked.label, blocked.info.Model),
						}
						guardCache.clear(key)
						admitted := admitReactiveRecoveryWithNotifier(watchCtx, guardCache, notifier, assessRecover, trig, blocked.info, blocked.label, blocked.family, now)
						if stateWatch != nil {
							stateWatch.Changed()
						}
						if admitted {
							if !trig.set(blocked.info, blocked.label, blocked.family) {
								return
							}
							a.traceJournal("guard", "reeval_fired", expectedEmail, "", string(blocked.info.Class), 0, 0, map[string]any{
								"files_changed": filesChanged,
								"family":        blocked.family,
							})
							if snap := trig.snapshot(); !snap.FatalPersisted && !snap.ResumeFallback {
								drainChild()
							}
							return
						}
					}
				}
			} else if stateWatch != nil {
				// Keep baseline fingerprints fresh while unblocked so an
				// unrelated older write does not look like a post-block change.
				stateWatch.Changed()
			}
		}
	}
}

func detectFreshQuotaExhaustion(scanner *LogScanner, sessionEmail string, since time.Time) (bool, string) {
	if scanner == nil {
		return false, ""
	}
	_, evidence, _ := scanner.Scan()
	for email, byFamily := range evidence {
		if sessionEmail != "" && !strings.EqualFold(email, sessionEmail) {
			continue
		}
		for _, rec := range byFamily {
			if rec.State != "limited" || rec.Limit == nil {
				continue
			}
			obs, errObs := parseUTC(rec.ObservedAt)
			resetAt, errReset := parseUTC(rec.Limit.ResetAt)
			if errObs == nil && errReset == nil && !obs.Before(since) && resetAt.Sub(obs) > longQuotaResetThreshold {
				return true, rec.Family
			}
		}
	}
	return false, ""
}

func resolveBinding(settings AppSettings, path string) Binding {
	path = cleanBindingPath(path)
	best := Binding{}
	bestLen := 0
	for _, binding := range settings.Bindings {
		canonical := cleanBindingPath(binding.Path)
		if canonical == "" {
			continue
		}
		rel, err := filepath.Rel(canonical, path)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && len(canonical) > bestLen {
			best = binding
			bestLen = len(canonical)
		}
	}
	return best
}

// Directory bindings are evaluated by run now. Merely listing or inspecting
func renderBoundProfilePrompt(p palette, profileName, email string, acc Account, selectedIdx, width int, lang string, ascii bool, now time.Time) []string {
	if width <= 0 {
		width = 80
	}
	innerW := maxInt(18, width-3)
	labelW := minInt(11, maxInt(7, innerW/7))

	accVal := p.White + cleanText(email) + p.Reset
	if tier := accountTierDisplayLabel(acc); tier != "" {
		accVal += " " + p.muted() + "[" + cleanText(tier) + "]" + p.Reset
	}
	rows := []string{
		renderRunKVRow(p, tuiT(lang, "run_lbl_profile"), p.White+p.Bold+cleanText(profileName)+p.Reset, labelW, innerW),
		renderRunKVRow(p, tuiT(lang, "run_lbl_account"), accVal, labelW, innerW),
	}
	barW := minInt(10, maxInt(4, innerW/8))
	for _, pool := range tuiOrderPoolsForBay(poolViews(acc, now)) {
		rows = append(rows, renderRunKVRow(p, pool.label, renderRunQuotaMeter(p, pool.limiting.fraction*100, true, barW), labelW, innerW))
	}
	rows = append(rows, "", p.muted()+p.Bold+tuiT(lang, "run_sec_options")+p.Reset)
	rows = append(rows,
		renderRunOptionRow(p, "[y]", tuiT(lang, "run_act_switch"), email, "", selectedIdx == 0, false, innerW),
		renderRunOptionRow(p, "[n]", tuiT(lang, "run_act_keep"), "", tuiT(lang, "run_default_tag"), selectedIdx == 1, false, innerW),
	)
	footer := []keyHint{
		{"[↑↓]", tuiT(lang, "key_move"), 3},
		{"[Enter]", tuiT(lang, "key_choose"), 5},
		{"[y]", tuiT(lang, "run_act_switch"), 4},
		{"[n]", tuiT(lang, "run_act_keep"), 4},
	}
	return renderRunCard(p, runCardSpec{
		Title:  tuiT(lang, "run_title_profile"),
		Tone:   runToneInfo,
		Rows:   rows,
		Footer: footer,
		Width:  width,
		Lang:   lang,
	}, ascii)
}

// prepareBoundRun enforces a directory-bound profile or explicit --profile on
// run now before the wrapped tool starts. By default it recommends or prompts
// (without editing settings); automatic switching requires
// policy.allow_apply=true and never forces a switch when the user cancels or
// accounts never changes the session. An explicit --account takes precedence.
func (a *Application) prepareBoundRun(ctx context.Context, settings AppSettings, opts *extendedOptions) error {
	path, err := os.Getwd()
	if err != nil {
		return err
	}
	binding := resolveBinding(settings, path)
	explicit := opts.Profile != ""
	if explicit {
		binding = Binding{Profile: opts.Profile, Mode: "prompt"}
	}
	if binding.Profile == "" || binding.Mode == "disabled" {
		return nil
	}
	if _, ok := settings.Profiles[binding.Profile]; !ok {
		return errors.New("bound profile not found")
	}
	// Carry the effective scope through recovery and model fallback.
	opts.Profile = binding.Profile
	accounts, err := a.store.Load(true)
	if err != nil {
		return err
	}
	a.applyQuotaSettings(settings)
	active := ""
	if a.credentials != nil {
		active = a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	}
	failures := a.verifyTopCandidatesLazy(ctx, accounts, settings, active, binding.Profile, "", "", false, false, true)
	if failure := failures["store"]; failure != "" {
		return errors.New(failure)
	}
	choices := a.buildRecommendations(ctx, accounts, settings, binding.Profile, "", "")
	if len(choices) == 0 || !choices[0].Ready {
		return errors.New("bound profile has no eligible account with fresh quota")
	}
	email := choices[0].Email
	acc := accounts.ByEmail[email]
	lang := normalizeTUILanguage(settings.UI.Language)
	p := makePalette(a.color)
	ascii := tuiUseASCII(os.Getenv)
	width := resolveRunTUIWidth(a.Out)

	if binding.Mode == "recommend" || binding.Mode == "auto" {
		var details []string
		if tier := accountTierDisplayLabel(acc); tier != "" {
			details = append(details, tier)
		}
		fmt.Fprint(a.Out, renderRunReceipt(
			p,
			runToneInfo,
			fmt.Sprintf("Project profile %s recommends %s.", binding.Profile, email),
			details,
			width,
			ascii,
		))
	}
	if binding.Mode == "recommend" {
		return nil
	}
	apply := func() error {
		if !explicit {
			current, err := a.loadSettings()
			if err != nil {
				return err
			}
			if resolveBinding(current, path) != binding {
				return errors.New("directory binding changed before switch")
			}
		}
		chosen, err := a.recheckRecommendation(ctx, email, binding.Profile, "", "", binding.Mode == "auto")
		if err != nil {
			return err
		}
		return a.switchRunAccount(ctx, email, chosen, binding.Mode != "auto")
	}
	if binding.Mode == "auto" {
		if !settings.Policy.AllowApply {
			return errors.New("automatic binding requires policy.allow_apply=true")
		}
	} else {
		if !a.stdinTTY {
			return errors.New("binding needs confirmation; use --account explicitly or configure auto mode")
		}
		if !isAutoSwapReducedMotion() && readerIsTerminalFile(a.In) && writerTerminal(a.Out) {
			now := time.Now().UTC()
			res, promptErr := runInlinePrompt(ctx, inlinePromptConfig{
				In:           a.In,
				Out:          a.Out,
				Interactive:  true,
				DefaultIndex: 1,
				Items: []inlinePromptItem{
					{ID: "switch", Hotkey: "y"},
					{ID: "keep", Hotkey: "n"},
				},
				Hotkeys: map[string]string{"y": "y", "n": "n"},
				RenderFn: func(selected int, _ time.Duration, w int) []string {
					return renderBoundProfilePrompt(p, binding.Profile, email, acc, selected, w, lang, ascii, now)
				},
			})
			if promptErr == nil {
				switchToTarget := (res.Kind == "item" && res.ItemID == "switch") || (res.Kind == "hotkey" && res.Hotkey == "y")
				if !switchToTarget {
					fmt.Fprint(a.Out, renderRunReceipt(p, runToneInfo, "Keeping current account.", nil, width, ascii))
					return nil
				}
				return apply()
			}
			if !errors.Is(promptErr, errInlinePromptNotTTY) {
				return promptErr
			}
		}
		fmt.Fprint(a.Out, strings.Join(renderBoundProfilePrompt(p, binding.Profile, email, acc, 1, width, lang, ascii, time.Now().UTC()), "\n")+"\n")
		answer, readErr := a.readLine(ctx, "Switch to this account before running? [y/N]: ")
		if readErr != nil {
			return readErr
		}
		yes, valid := parseYesNo(answer, false)
		if !valid || !yes {
			return nil
		}
	}
	return apply()
}
