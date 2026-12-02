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

	autoSwapPollInterval = 100 * time.Millisecond
	autoSwapSettleDelay  = 100 * time.Millisecond
	autoSwapFlushGrace   = 350 * time.Millisecond
	autoSwapDrainHardCap = 2 * time.Second
)

type runChildOutcome struct {
	Trigger              string        // string(Class); "" when the child exited on its own
	Class                agyErrorClass // why the session was stopped for recovery
	Family               string        // quota family of the error or of the running model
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
	ResumeFallback       bool          // true when post-resume fatal error triggered 1-shot clean fallback
	ResumeFallbackReason string        // human-readable reason for 1-shot clean fallback
	WaitErr              error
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
	account := accounts.ByEmail[email]
	token, err := a.accountToken(ctx, account)
	if err != nil {
		return fmt.Errorf("read account credential: %w", err)
	}
	if !a.applyAccount(ctx, token, email) {
		return fmt.Errorf("failed to switch to %s", email)
	}
	fmt.Fprintf(a.Out, "✓ Switched to %s before running.\n", email)
	return nil
}

// pruneOldCLISwapLogs removes stale dead-process cli-swap-*.log files older
// than maxAge or exceeding keep, never touching logs owned by live PIDs.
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
	var dead []deadLog
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "cli-swap-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		if m := cliSwapLogAttemptRE.FindStringSubmatch(name); len(m) == 3 {
			if pid, convErr := strconv.Atoi(m[1]); convErr == nil && pid > 0 && isProcessAlive(pid) {
				continue
			}
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		fullPath := filepath.Join(logDir, name)
		if maxAge > 0 && now.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(fullPath)
			continue
		}
		dead = append(dead, deadLog{path: fullPath, modTime: info.ModTime()})
	}
	if keep >= 0 && len(dead) > keep {
		sort.Slice(dead, func(i, j int) bool { return dead[i].modTime.After(dead[j].modTime) })
		for _, old := range dead[keep:] {
			_ = os.Remove(old.path)
		}
	}
}

func accountTierDisplayLabel(acc Account) string {
	if acc == nil {
		return ""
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
	if code, ok := a.prepareRunAccounts(ctx, opts, settings); !ok {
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
		opts:           opts,
		settings:       settings,
		command:        command,
		execPath:       path,
		handoffMode:    handoffMode,
		cwd:            cwd,
		autoSwapActive: opts.AutoSwap || settings.AutoSwap.Enabled,
		interactiveTTY: a.stdinTTY && a.stdoutTTY,
		isAgyTarget:    opts.Target == "" || opts.Target == "agy" || command == "agy" || command == "agy.exe",
		ui:             newAutoSwapTransitionUI(a.Err, a.color),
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
		runTerm.Restore(true)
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
		a.warnLocalSessionBudget()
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
	if ctx.Err() != nil {
		return a.extendedError("run now", opts, ctx.Err())
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitCode()
	}
	return a.extendedError("run now", opts, fmt.Errorf("%s exited: %w", command, waitErr))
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
) func() {
	var drainWg sync.WaitGroup
	var drainOnce sync.Once
	drainStop := make(chan struct{})
	triggerDrain := func() {
		drainOnce.Do(func() {
			handle.signalGraceful(cmd)
			drainWg.Add(1)
			go func() {
				defer drainWg.Done()
				a.escalateChildDrain(ctx, drainStop, cmd, handle, l.SessionLogPath, logFileSize(l.SessionLogPath))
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
	return func() {
		close(drainStop)
		drainWg.Wait()
	}
}

func (a *Application) runManagedChildSession(ctx context.Context, l managedLaunch, opts managedRunOpts) runChildOutcome {
	execPath, args, watchQuota := l.ExecPath, l.Args, l.WatchQuota
	build := func() *exec.Cmd {
		cmd := exec.Command(execPath, args...)
		if watchQuota {
			cmd.Env = buildSupervisedAgyEnv(os.Environ(), runtime.GOOS)
		}
		return cmd
	}
	interactiveTTY := a.stdinTTY && a.stdoutTTY
	cmd, bridge, handle, onPTY := a.startManagedPTY(l, build)
	if !onPTY {
		cmd = build()
		handle = configureManagedChild(cmd, interactiveTTY)
	}
	defer handle.close()
	defer bridge.close()
	model := &sessionModel{}
	trig := &childTrigger{}
	trig.armResumeFallback(opts.ResumeFallbackArmed)

	var wg sync.WaitGroup
	var outPipe, errPipe io.ReadCloser
	if !onPTY {
		outPipe, errPipe = a.wireChildStdio(cmd, watchQuota, interactiveTTY)
		if err := cmd.Start(); err != nil {
			return runChildOutcome{WaitErr: err}
		}
		handle.attachStarted(cmd)
	}
	stopPipeDrain := a.attachChildPipeDrainHooks(ctx, l, cmd, handle, trig)

	retried := newRetriedErrorGate()
	if outPipe != nil {
		wg.Add(1)
		go teeScanChild(&wg, outPipe, a.Out, retried, trig)
	}
	if errPipe != nil {
		wg.Add(1)
		go teeScanChild(&wg, errPipe, a.Err, retried, trig)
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
	logStop, logDone, monitorDone := a.startManagedWatchers(ctx, monitorCtx, l, cmd, handle, bridge, model, trig, watchQuota, watchLog, onPTY)

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		waitErr = drainManagedChild(cmd, handle, waitCh, autoSwapDrainHardCap)
	}
	if logStop != nil {
		close(logStop)
		<-logDone
	}
	stopPipeDrain()
	cancelMonitor()
	if monitorDone != nil {
		<-monitorDone
	}
	outcome := trig.snapshot()
	if bridge != nil && outcome.ResetIn <= 0 && (outcome.Class == agyErrClassQuota || outcome.Class == agyErrClassRateLimit) {
		outcome.ResetIn = bridge.lastResetIn()
	}
	bridge.close()
	if outcome.ActiveModelLabel == "" {
		outcome.ActiveModelLabel, _ = model.get()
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
	if statErr != nil || info.Size() <= offset {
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
	hardTimer := time.NewTimer(autoSwapDrainHardCap)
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

	var tailBuf strings.Builder
	for {
		select {
		case <-stopCh:
			return
		case <-ctx.Done():
			handle.forceKill(cmd)
			return
		case <-hardTimer.C:
			handle.forceKill(cmd)
			return
		case <-graceCh:
			handle.forceKill(cmd)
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

func (a *Application) watchChildLogFile(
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
	assessRecover func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision,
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
	var st childLogWatchState
	retried := newRetriedErrorGate()
	swarmPaused := newSwarmWorkerQuotaTracker()
	guardCache := newReactiveGuardCache()

	for {
		select {
		case <-stopCh:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			chunk, nextOffset := readLogChunkFrom(logPath, offset, 2*1024*1024)
			if len(chunk) == 0 {
				continue
			}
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
				if !a.handleChildLogLine(watchCtx, &st, line, launchTime, expectedEmail, model, trig, retried, swarmPaused, guardCache, assessRecover) {
					continue
				}
				timer := time.NewTimer(autoSwapSettleDelay)
				select {
				case <-stopCh:
				case <-ctx.Done():
				case <-timer.C:
				}
				timer.Stop()
				handle.signalGraceful(cmd)
				a.escalateChildDrain(ctx, stopCh, cmd, handle, logPath, offset)
				return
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
			if rec.State != "limited" {
				continue
			}
			if obs, err := parseUTC(rec.ObservedAt); err == nil && !obs.Before(since) {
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
// accounts never changes the session. An explicit --account takes precedence.
func (a *Application) prepareBoundRun(ctx context.Context, settings AppSettings, profileName string) error {
	path, err := os.Getwd()
	if err != nil {
		return err
	}
	binding := resolveBinding(settings, path)
	if profileName != "" {
		binding = Binding{Profile: profileName, Mode: "prompt"}
	}
	if binding.Profile == "" || binding.Mode == "disabled" {
		return nil
	}
	if _, ok := settings.Profiles[binding.Profile]; !ok {
		return errors.New("bound profile not found")
	}
	accounts, err := a.store.Load(true)
	if err != nil {
		return err
	}
	a.applyQuotaSettings(settings)
	active := ""
	if a.credentials != nil {
		active = a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	}
	failures := a.verifyTopCandidatesLazy(ctx, accounts, settings, active, binding.Profile, "", "", false, false, false, true)
	if failure := failures["store"]; failure != "" {
		return errors.New(failure)
	}
	choices := a.buildRecommendations(ctx, accounts, settings, binding.Profile, "", "")
	if len(choices) == 0 || !choices[0].Ready {
		return errors.New("bound profile has no eligible account with fresh quota")
	}
	email := choices[0].Email
	fmt.Fprintf(a.Out, "Project profile %s recommends %s.\n", binding.Profile, email)
	if binding.Mode == "recommend" {
		return nil
	}
	if binding.Mode == "auto" {
		if !settings.Policy.AllowApply {
			return errors.New("automatic binding requires policy.allow_apply=true")
		}
	} else {
		if !a.stdinTTY {
			return errors.New("binding needs confirmation; use --account explicitly or configure auto mode")
		}
		answer, readErr := a.readLine(ctx, "Switch to this account before running? [y/N]: ")
		if readErr != nil {
			return readErr
		}
		yes, valid := parseYesNo(answer, false)
		if !valid || !yes {
			return nil
		}
	}
	return a.prepareRunAccount(ctx, email, settings)
}
