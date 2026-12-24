package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"
)

// sessionModel is the model the running session last selected, as seen in
// its log file. Shared between the log watcher and the pre-compact monitor.
type sessionModel struct {
	mu     sync.Mutex
	label  string
	family string
}

// set records a model change. Empty values keep what was seen before.
func (m *sessionModel) set(label, family string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if label != "" {
		m.label = label
	}
	if family != "" {
		m.family = family
	}
}

func (m *sessionModel) get() (string, string) {
	if m == nil {
		return "", ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.label, m.family
}

// managedLaunch describes one supervised agy child.
type managedLaunch struct {
	ExecPath         string
	Args             []string
	WatchQuota       bool
	LaunchTime       time.Time
	SessionEmail     string
	SessionLogPath   string
	InitialLogOffset int64
	// PTY asks for the child to run on its own pseudo-terminal so the
	// supervisor can type into it. Falls back to the shared terminal when the
	// platform or stdin cannot do that.
	PTY   bool
	Relay *stdinRelay
	// Monitor runs while a PTY child is alive. It must return once stop closes.
	Monitor func(ctx context.Context, stop <-chan struct{}, sess *monitorSession)
	// CanRecover optionally checks whether draining a triggered child can
	// actually lead to a recovery relaunch before signaling termination.
	CanRecover func(ctx context.Context, info agyErrorInfo, label, family string) bool
	// AssessRecover is the richer form of CanRecover that also captures why
	// recovery was blocked so superviseRunNow can report it after child exit.
	AssessRecover func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision
}

func (l managedLaunch) recoverAssessor() func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision {
	if l.AssessRecover != nil {
		return l.AssessRecover
	}
	if l.CanRecover != nil {
		return func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision {
			return reactiveSwapDecision{Feasible: l.CanRecover(ctx, info, label, family)}
		}
	}
	return nil
}

// monitorSession is what a Monitor can see and do in the running child.
type monitorSession struct {
	bridge     *ptyBridge
	model      *sessionModel
	logPath    string
	args       []string
	launchTime time.Time
	email      string
	// requestSwap stops the child for the given reason and waits for it to
	// drain. It returns false when another trigger already stopped it.
	requestSwap func(info agyErrorInfo, label, family string) bool
}

// startManagedPTY tries to start the child on a pseudo-terminal. On failure
// the caller must build a fresh command: a failed start may leave stdio set.
func (a *Application) startManagedPTY(l managedLaunch, build func() *exec.Cmd) (*exec.Cmd, *ptyBridge, *managedChildHandle, bool) {
	if !l.PTY || !l.WatchQuota || !a.stdinTTY || !a.stdoutTTY {
		return nil, nil, nil, false
	}
	stdin, ok := a.In.(*os.File)
	if !ok {
		return nil, nil, nil, false
	}
	cmd := build()
	bridge, handle, err := startPTYChildWithRelay(cmd, stdin, a.Out, l.Relay)
	if err != nil {
		return nil, nil, nil, false
	}
	return cmd, bridge, handle, true
}

const minAgyPTYVersion = "1.5.20"

var (
	errInjectLogMismatch   = errors.New("agy log did not confirm the injected command")
	agySemverExtractRE     = regexp.MustCompile(`(?i)v?([0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?)`)
	handleUserInputMarker  = `HandleUserInput called with text: "`
	probeAgyPTYVersionFunc = probeAgyPTYVersion
)

func checkAgyPTYVersionString(raw string) (bool, string) {
	m := agySemverExtractRE.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 2 {
		return false, "unrecognized agy version"
	}
	cmp, err := compareVersions(m[1], minAgyPTYVersion)
	if err != nil || cmp < 0 {
		return false, fmt.Sprintf("agy %s < %s", m[1], minAgyPTYVersion)
	}
	return true, m[1]
}

func probeAgyPTYVersion(ctx context.Context, execPath string) (string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probeCtx, execPath, "--version").Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// shouldEnableSessionPTY decides whether a supervised run gets the PTY bridge.
// Side-effect-free checks run first; the agy version probe runs last because
// it executes the binary.
func (a *Application) shouldEnableSessionPTY(ctx context.Context, s *runNowSession) bool {
	ok, _ := a.evaluateSessionPTY(ctx, s)
	return ok
}

func (a *Application) evaluateSessionPTY(ctx context.Context, s *runNowSession) (bool, string) {
	if s == nil {
		return false, "nil_session"
	}
	if !s.autoSwapActive {
		return false, "auto_swap_inactive"
	}
	if !s.interactiveTTY {
		return false, "not_interactive_tty"
	}
	if !s.isAgyTarget {
		return false, "not_agy_target"
	}
	if runtime.GOOS == "windows" {
		return false, "windows"
	}
	if !isProactiveCompactMode(s.settings.AutoSwap.Mode) {
		return false, "non_proactive_mode"
	}
	if !isRealAgyBinary(s.execPath) {
		return false, "not_real_agy_binary"
	}
	if !readerIsTerminalFile(a.In) {
		return false, "stdin_not_tty"
	}
	raw, err := probeAgyPTYVersionFunc(ctx, s.execPath)
	if err != nil {
		return false, "version_probe_failed"
	}
	ok, reason := checkAgyPTYVersionString(raw)
	if !ok {
		if strings.Contains(reason, "<") {
			return false, "agy_version_too_old"
		}
		return false, "unrecognized_agy_version"
	}
	return true, "ok"
}

func readerIsTerminalFile(in io.Reader) bool {
	f, ok := in.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func confirmInjectedCommandInLog(ctx context.Context, logPath string, offset int64, command string, deadline time.Duration) error {
	if strings.TrimSpace(logPath) == "" {
		return errInjectLogMismatch
	}
	if deadline <= 0 {
		deadline = 2 * time.Second
	}
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	var carry string
	var lastMismatch string
	sawMismatch := false
	pos := offset
	checkChunk := func(text string) bool {
		for _, line := range strings.Split(text, "\n") {
			if got, ok := extractHandleUserInputText(line); ok {
				if got == command {
					return true
				}
				lastMismatch = got
				sawMismatch = true
			}
		}
		return false
	}
	for {
		raw, next := readLogChunkFrom(logPath, pos, 512*1024)
		if next < pos {
			carry = ""
		}
		pos = next
		if len(raw) > 0 {
			carry += string(raw)
			if nl := strings.LastIndexByte(carry, '\n'); nl >= 0 {
				complete := carry[:nl+1]
				carry = carry[nl+1:]
				if checkChunk(complete) {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			if checkChunk(carry) {
				return nil
			}
			if sawMismatch {
				return fmt.Errorf("%w: got %q, want %q", errInjectLogMismatch, lastMismatch, command)
			}
			return errInjectLogMismatch
		case <-ticker.C:
		}
	}
}

func extractHandleUserInputText(line string) (string, bool) {
	idx := strings.Index(line, handleUserInputMarker)
	if idx < 0 {
		return "", false
	}
	rest := line[idx+len(handleUserInputMarker):]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		return "", false
	}
	return rest[:end], true
}

// logTurnTracker incrementally tails a child session's log file to track
// whether an agent turn is currently open or has completed.
type logTurnTracker struct {
	mu            sync.Mutex
	logPath       string
	offset        int64
	partial       string
	openStreams   map[string]int64
	seq           int64
	sawCompleted  bool
	swarmPaused   *swarmWorkerQuotaTracker
	primaryConvID string
	latestConvID  string
	latestOpenAt  time.Time
	openBaseCP    int
	screen        *screenTracker
	home          string
	now           func() time.Time
	cpLastPath    string
	cpLastFP      FileFingerprint
}

func newLogTurnTracker(logPath string, initialOffset int64) *logTurnTracker {
	return newLogTurnTrackerWithSignals(logPath, initialOffset, nil, "")
}

func newLogTurnTrackerWithSignals(logPath string, initialOffset int64, screen *screenTracker, home string) *logTurnTracker {
	return &logTurnTracker{
		logPath:     logPath,
		offset:      initialOffset,
		openStreams: map[string]int64{},
		swarmPaused: newSwarmWorkerQuotaTracker(),
		screen:      screen,
		home:        strings.TrimSpace(home),
	}
}

func (t *logTurnTracker) nowTime() time.Time {
	if t != nil && t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *logTurnTracker) popLatestStreamLocked() {
	latestID := ""
	var latestSeq int64
	for id, seq := range t.openStreams {
		if seq > latestSeq {
			latestSeq = seq
			latestID = id
		}
	}
	if latestID != "" {
		delete(t.openStreams, latestID)
		t.sawCompleted = true
	}
}

func (t *logTurnTracker) state() ptyTurnState {
	if t == nil || strings.TrimSpace(t.logPath) == "" {
		return ptyTurnUnknown
	}
	t.mu.Lock()
	if t.swarmPaused == nil {
		t.swarmPaused = newSwarmWorkerQuotaTracker()
	}
	now := t.nowTime()
	chunk, nextOffset := readLogChunkFrom(t.logPath, t.offset, 512*1024)
	if nextOffset < t.offset {
		t.offset = nextOffset
		t.partial = ""
	}
	openedNewConv := ""
	if len(chunk) > 0 {
		t.offset = nextOffset
		text := t.partial + string(chunk)
		lines := strings.Split(text, "\n")
		if chunk[len(chunk)-1] != '\n' {
			t.partial = lines[len(lines)-1]
			lines = lines[:len(lines)-1]
		} else {
			t.partial = ""
		}
		for _, line := range lines {
			if _, ok := extractHandleUserInputText(line); ok {
				t.swarmPaused.noteCoordinatorProgress()
				continue
			}
			if m := ideTurnSendRE.FindStringSubmatch(line); len(m) == 2 {
				t.seq++
				t.openStreams[m[1]] = t.seq
				t.latestConvID = m[1]
				t.latestOpenAt = now
				openedNewConv = m[1]
				if t.primaryConvID == "" {
					t.primaryConvID = m[1]
				}
				if strings.EqualFold(m[1], t.primaryConvID) {
					t.swarmPaused.noteCoordinatorProgress()
				}
				continue
			}
			if m := ideTurnCompleteRE.FindStringSubmatch(line); len(m) == 2 {
				delete(t.openStreams, m[1])
				t.sawCompleted = true
				continue
			}
			if m := ideTurnExitedRE.FindStringSubmatch(line); len(m) == 2 {
				delete(t.openStreams, m[1])
				t.sawCompleted = true
				continue
			}
			t.swarmPaused.observe(line, now)
			if !isRealAgyLogErrorLine(line) {
				continue
			}
			if isQuotaExhaustedOutputLine(line) {
				info := classifyAgyErrorLine(line)
				if info.Class == agyErrClassQuota || info.Class == agyErrClassRateLimit {
					if t.swarmPaused.suppresses(line, info.Class, now) {
						t.popLatestStreamLocked()
					} else {
						// Session-wide or multi-worker quota exhaustion aborts
						// all in-flight streams so multi-stream swarms do not
						// stay stuck in ptyTurnActive.
						clear(t.openStreams)
						t.sawCompleted = true
					}
					continue
				}
			}
			if containsASCIIFold(line, "agent executor error:") || containsASCIIFold(line, "resource_exhausted") || containsASCIIFold(line, "resourceexhausted, http 429") {
				t.popLatestStreamLocked()
			}
		}
	}
	if openedNewConv != "" && t.home != "" {
		home := t.home
		t.mu.Unlock()
		baseCP := 0
		if cps, err := readTranscriptCheckpoints(home, openedNewConv); err == nil {
			baseCP = len(cps)
		}
		t.mu.Lock()
		if t.latestConvID == openedNewConv {
			t.openBaseCP = baseCP
			t.cpLastFP = FileFingerprint{}
		}
	}
	if len(t.openStreams) > 0 {
		if t.screen != nil && !t.latestOpenAt.IsZero() && t.screen.becameIdleSince(t.latestOpenAt) {
			clear(t.openStreams)
			t.sawCompleted = true
			t.mu.Unlock()
			return ptyTurnIdle
		}
		if t.home != "" && t.latestConvID != "" && !t.latestOpenAt.IsZero() {
			tp := conversationTranscriptPath(t.home, t.latestConvID)
			fp := StatFingerprint(tp)
			openGen := t.seq
			if fp.Exists && (tp != t.cpLastPath || !fp.Equal(t.cpLastFP)) {
				home, convID, baseCP, openAt := t.home, t.latestConvID, t.openBaseCP, t.latestOpenAt
				t.cpLastPath = tp
				t.cpLastFP = fp
				t.mu.Unlock()
				if cps, err := readTranscriptCheckpoints(home, convID); err == nil {
					if _, ok := newCheckpointSince(cps, baseCP, openAt); ok {
						t.mu.Lock()
						if t.seq == openGen {
							clear(t.openStreams)
							t.sawCompleted = true
							t.mu.Unlock()
							return ptyTurnIdle
						}
						t.mu.Unlock()
					}
				}
				t.mu.Lock()
			}
		}
		t.mu.Unlock()
		return ptyTurnActive
	}
	sawCompleted := t.sawCompleted
	t.mu.Unlock()
	if sawCompleted {
		return ptyTurnIdle
	}
	return ptyTurnUnknown
}

func (a *Application) buildProactiveRequestSwap(
	monitorCtx context.Context,
	logStop <-chan struct{},
	l managedLaunch,
	opts managedRunOpts,
	cmd *exec.Cmd,
	handle *managedChildHandle,
	trig *childTrigger,
	assess func(context.Context, agyErrorInfo, string, string) reactiveSwapDecision,
) func(info agyErrorInfo, label, family string) bool {
	return func(info agyErrorInfo, label, family string) bool {
		if assess != nil {
			if dec := assess(monitorCtx, info, label, family); !dec.Feasible {
				return false
			}
		}
		if !trig.set(info, label, family) {
			return false
		}
		offset := logFileSize(l.SessionLogPath)
		hasSwarm := opts.HasSwarm || (opts.SwarmTracker != nil && opts.SwarmTracker.PausedWorkers() > 0)
		if !hasSwarm && l.SessionLogPath != "" {
			if cid := extractConversationIDFromLog(l.SessionLogPath); cid != "" && hasSwarmOrSubagents(a.paths.Home, cid) {
				hasSwarm = true
			}
		}
		handle.snapshotDescendants(cmd)
		handle.signalGraceful(cmd)
		a.escalateChildDrainWithCap(monitorCtx, logStop, cmd, handle, l.SessionLogPath, offset, effectiveAutoSwapDrainHardCap(hasSwarm))
		return true
	}
}

func (a *Application) maybeTriggerPTYQuotaBanner(
	ctx context.Context,
	stop <-chan struct{},
	cmd *exec.Cmd,
	handle *managedChildHandle,
	bridge *ptyBridge,
	model *sessionModel,
	trig *childTrigger,
	guardCache *reactiveGuardCache,
	notifier *reactiveBlockedNotifier,
	assess func(context.Context, agyErrorInfo, string, string) reactiveSwapDecision,
	l managedLaunch,
	opts managedRunOpts,
	now time.Time,
) bool {
	if bridge == nil || bridge.screen == nil || trig == nil {
		return false
	}
	if trig.snapshot().Class != agyErrClassNone {
		return false
	}
	if strings.TrimSpace(l.SessionLogPath) != "" {
		if activity := opts.ptyActivity(); activity == nil || !activity.hasTurnStarted() {
			bridge.seedVisibleBanners()
			return false
		}
	}
	info, rawBanner, ok := bridge.scanQuotaBanner()
	if !ok || !info.Class.canSwap() {
		return false
	}
	curLabel, curFamily := model.get()
	effFamily := resolveEffectiveTriggerFamily(info.Family, rawBanner, curFamily)
	effLabel := triggerModelLabelForFamily(curLabel, curFamily, effFamily)
	if activeFam := strings.ToLower(strings.TrimSpace(firstString(curFamily, modelFamily(curLabel)))); activeFam != "" {
		info.ActiveModelFamily = activeFam
	}
	if !admitReactiveRecoveryWithNotifier(ctx, guardCache, notifier, assess, trig, info, effLabel, effFamily, now) {
		return false
	}
	// Re-read model metadata after potentially blocking network admission probes
	// so late-arriving model override logs are not lost.
	if latestLabel, latestFamily := model.get(); latestLabel != "" || latestFamily != "" {
		curLabel, curFamily = latestLabel, latestFamily
		effFamily = resolveEffectiveTriggerFamily(info.Family, rawBanner, curFamily)
		effLabel = triggerModelLabelForFamily(curLabel, curFamily, effFamily)
		if activeFam := strings.ToLower(strings.TrimSpace(firstString(curFamily, modelFamily(curLabel)))); activeFam != "" {
			info.ActiveModelFamily = activeFam
		}
	}
	if !trig.set(info, effLabel, effFamily) {
		return false
	}
	a.traceJournal("trigger", "fired", l.SessionEmail, "", string(info.Class), 0, 0, map[string]any{
		"source":        "pty_banner",
		"family":        effFamily,
		"active_family": info.ActiveModelFamily,
		"model":         firstString(effLabel, info.Model),
		"reset_in":      info.ResetIn.String(),
	})
	offset := logFileSize(l.SessionLogPath)
	hasSwarm := opts.HasSwarm || (opts.SwarmTracker != nil && opts.SwarmTracker.PausedWorkers() > 0)
	if !hasSwarm && l.SessionLogPath != "" {
		if cid := extractConversationIDFromLog(l.SessionLogPath); cid != "" && hasSwarmOrSubagents(a.paths.Home, cid) {
			hasSwarm = true
		}
	}
	handle.snapshotDescendants(cmd)
	handle.signalGraceful(cmd)
	a.escalateChildDrainWithCap(ctx, stop, cmd, handle, l.SessionLogPath, offset, effectiveAutoSwapDrainHardCap(hasSwarm))
	return true
}

func (a *Application) watchPTYQuotaBanners(
	ctx context.Context,
	stop <-chan struct{},
	cmd *exec.Cmd,
	handle *managedChildHandle,
	bridge *ptyBridge,
	model *sessionModel,
	trig *childTrigger,
	errOut io.Writer,
	assess func(context.Context, agyErrorInfo, string, string) reactiveSwapDecision,
	l managedLaunch,
	opts managedRunOpts,
) {
	if bridge == nil || bridge.screen == nil {
		return
	}
	poll := max(autoSwapPollInterval, 250*time.Millisecond)
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	guardCache := opts.GuardCache
	if guardCache == nil {
		guardCache = newReactiveGuardCache()
	}
	notifier := opts.liveNotifier()
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if trig.snapshot().Class != agyErrClassNone {
			return
		}
		if a.maybeTriggerPTYQuotaBanner(ctx, stop, cmd, handle, bridge, model, trig, guardCache, notifier, assess, l, opts, time.Now()) {
			return
		}
	}
}

func (a *Application) startManagedWatchersWithOpts(
	ctx context.Context,
	monitorCtx context.Context,
	l managedLaunch,
	opts managedRunOpts,
	cmd *exec.Cmd,
	handle *managedChildHandle,
	bridge *ptyBridge,
	model *sessionModel,
	trig *childTrigger,
	errOut io.Writer,
	watchQuota, interactiveTTY, onPTY bool,
) (logStop chan struct{}, logDone <-chan struct{}, monitorDone <-chan struct{}) {
	// One live notifier per launch: the log watcher and the PTY banner watcher
	// see the same block, and neither may write into agy's terminal.
	if opts.Notifier == nil {
		opts.Notifier = newLiveBlockedNotifier(opts.OnBlockedChange)
	}
	trig.setOnBlockedCleared(opts.Notifier.clear)
	if opts.GuardCache == nil {
		opts.GuardCache = newReactiveGuardCache()
	}
	_ = opts.ptyActivity()
	turnDoneCh := make(chan struct{}, 1)
	if origOnCompleted := opts.OnCompletedTurn; origOnCompleted != nil {
		opts.OnCompletedTurn = func() {
			select {
			case turnDoneCh <- struct{}{}:
			default:
			}
			origOnCompleted()
		}
	} else {
		opts.OnCompletedTurn = func() {
			select {
			case turnDoneCh <- struct{}{}:
			default:
			}
		}
	}
	if watchQuota && interactiveTTY {
		logStop = make(chan struct{})
		done := make(chan struct{})
		logDone = done
		go func() {
			defer close(done)
			assess := l.recoverAssessor()
			if l.SessionLogPath != "" {
				watchOpts := opts
				watchOpts.RawTTY = onPTY
				a.watchChildLogFileWithOpts(ctx, logStop, cmd, handle, l.SessionLogPath, l.InitialLogOffset, l.LaunchTime, l.SessionEmail, model, trig, errOut, assess, watchOpts)
				return
			}
			a.pollAntigravityQuotaLogs(ctx, logStop, cmd, handle, l.SessionEmail, l.LaunchTime, trig, opts.Notifier, assess)
		}()
	}
	shouldWatchManual := (watchQuota || opts.WatchManualSwitch) && a != nil && strings.TrimSpace(a.paths.ConfigDir) != ""
	if (onPTY && logStop != nil) || shouldWatchManual {
		assess := l.recoverAssessor()
		if bridge != nil && l.SessionLogPath != "" {
			tracker := newLogTurnTrackerWithSignals(l.SessionLogPath, l.InitialLogOffset, bridge.screen, a.paths.Home)
			bridge.setTurnState(tracker.state)
		}
		var monWg sync.WaitGroup
		done := make(chan struct{})
		monitorDone = done
		if onPTY && logStop != nil && bridge != nil && watchQuota {
			monWg.Add(1)
			go func() {
				defer monWg.Done()
				a.watchPTYQuotaBanners(monitorCtx, logStop, cmd, handle, bridge, model, trig, errOut, assess, l, opts)
			}()
		}
		if onPTY && logStop != nil && l.Monitor != nil {
			sess := &monitorSession{
				bridge:      bridge,
				model:       model,
				logPath:     l.SessionLogPath,
				args:        append([]string(nil), l.Args...),
				launchTime:  l.LaunchTime,
				email:       l.SessionEmail,
				requestSwap: a.buildProactiveRequestSwap(monitorCtx, logStop, l, opts, cmd, handle, trig, assess),
			}
			monWg.Add(1)
			go func() {
				defer monWg.Done()
				l.Monitor(monitorCtx, logStop, sess)
			}()
		}
		if shouldWatchManual {
			monWg.Add(1)
			go func() {
				defer monWg.Done()
				a.watchManualSwitchRequests(monitorCtx, logStop, l, opts, bridge, trig, turnDoneCh)
			}()
		}
		go func() {
			monWg.Wait()
			close(done)
		}()
	}
	return logStop, logDone, monitorDone
}

func formatWindowsCleanSummaryBanner(color bool) string {
	p := makePalette(color)
	return renderRunReceipt(
		p,
		runToneWarn,
		"PTY pre-compact is unavailable on Windows",
		[]string{"auto-swap uses clean-summary handoffs only."},
		80,
		tuiUseASCII(os.Getenv),
	)
}

func maybePrintWindowsCleanSummaryBanner(w io.Writer, interactiveTTY, autoSwapActive, isAgyTarget bool, goos string, color bool) {
	if w == nil || goos != "windows" || !interactiveTTY || !autoSwapActive || !isAgyTarget {
		return
	}
	fmt.Fprint(w, formatWindowsCleanSummaryBanner(color))
}

// logFileSize is the current end of the session log, where a drain started
// outside the log watcher begins looking for the flush marker.
func logFileSize(path string) int64 {
	if path == "" {
		return 0
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}
