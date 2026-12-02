package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// runNowSession is the fixed state of one `run now` invocation that the
// supervisor loop and its recovery steps share.
type runNowSession struct {
	opts           extendedOptions
	settings       AppSettings
	command        string
	execPath       string
	handoffMode    string
	cwd            string
	autoSwapActive bool
	interactiveTTY bool
	isAgyTarget    bool
	ui             *autoSwapTransitionUI
	// compactor runs the proactive pre-compact on PTY sessions; nil when the
	// session runs on the shared terminal.
	compactor           *proactiveCompactor
	waitStdinParked     func()
	activeModelOverride string
}

// runRecovery is what the next launch needs after a recovery.
type runRecovery struct {
	Args           []string
	History        recoveryHistory
	AuthMismatches int
	ResumeFallback pendingResumeFallback
}

// resolveRunExecutable finds the command a run target names, falling back to
// the managed agy install when agy is not on PATH.
func (a *Application) resolveRunExecutable(settings AppSettings, target string) (command, path string, err error) {
	command, err = resolveRunTarget(settings, target)
	if err != nil {
		return "", "", err
	}
	path, err = exec.LookPath(command)
	if err != nil && (command == "agy" || command == "agy.exe" || target == "" || target == "agy") {
		if resolved := a.resolveAgyExecutable(); resolved != "" {
			path, err = resolved, nil
		}
	}
	if err != nil {
		return "", "", fmt.Errorf("%s is not available: %w (run 'agy-swap install-agy' to install Antigravity CLI)", command, err)
	}
	return command, path, nil
}

// prepareRunAccounts signs in the requested or bound account before launch.
// ok is false when the run must stop with code.
func (a *Application) prepareRunAccounts(ctx context.Context, opts extendedOptions, settings AppSettings) (code int, ok bool) {
	err := a.prepareRunAccount(ctx, opts.Account, settings)
	if err == nil && opts.Account == "" {
		err = a.prepareBoundRun(ctx, settings, opts.Profile)
	}
	if err == nil {
		return 0, true
	}
	if errors.Is(err, context.Canceled) && !opts.JSON {
		fmt.Fprintln(a.Out, "Cancelled.")
		return 1, false
	}
	return a.extendedError("run now", opts, err), false
}

// repairRunSessionToken restores StoredActiveEmail's credential on disk when
// antigravity-oauth-token was poisoned or replaced with an unsaved/foreign
// token while StoredActiveEmail is a saved account. --sync-session keeps leaving
// unsaved sign-ins alone; only `agy-swap run` repairs before spawning agy.
func (a *Application) repairRunSessionToken(ctx context.Context) {
	if a == nil || a.credentials == nil || a.store == nil {
		return
	}
	storedActive := a.credentials.StoredActiveEmail()
	if storedActive == "" {
		return
	}
	accounts, err := a.store.Load(false)
	if err != nil || accounts == nil {
		return
	}
	acc, ok := accounts.Get(storedActive)
	if !ok {
		return
	}
	if a.runSessionHealthy(ctx, accounts, storedActive, acc) {
		return
	}
	tok, err := a.accountToken(ctx, acc)
	if err != nil || strings.TrimSpace(tok) == "" {
		return
	}
	a.syncAccountLocalIdentity(storedActive)
	if a.credentials.ApplyWithoutReload(ctx, tok, storedActive) {
		fmt.Fprintf(a.Err, "agy-swap: repaired active session token for %s\n", storedActive)
	}
}

func (a *Application) runSessionHealthy(ctx context.Context, accounts *Accounts, storedActive string, acc Account) bool {
	if !a.credentials.useFileSessionStore() || a.paths.OAuthToken == "" {
		curTok := a.credentials.Current(ctx)
		if curTok == "" {
			return true
		}
		return a.tokenBelongsToAccount(ctx, accounts, storedActive, acc, curTok)
	}
	cliTok := readOAuthTokenFromFile(a.paths.OAuthToken)
	if cliTok == "" {
		if _, statErr := os.Stat(a.paths.OAuthToken); statErr != nil && !a.hasAnySurfaceSession() {
			// User signed out across every surface; do not resurrect the session.
			return true
		}
		return false
	}
	return a.tokenBelongsToAccount(ctx, accounts, storedActive, acc, cliTok)
}

func (a *Application) tokenBelongsToAccount(ctx context.Context, accounts *Accounts, email string, acc Account, tok string) bool {
	if !hasOAuthSession(tok) {
		return false
	}
	if tokenMatchesAccountMetadata(acc, tok) {
		return true
	}
	return strings.EqualFold(a.matchAccountByToken(ctx, accounts, tok), email)
}

func (a *Application) resolveLaunchSessionEmail(ctx context.Context, s *runNowSession, currentArgs []string, launchTime time.Time) string {
	if !s.autoSwapActive {
		return ""
	}
	var sessionEmail string
	if accsBefore, loadErr := a.store.Load(false); loadErr == nil {
		sessionEmail = a.activeEmail(ctx, accsBefore, a.credentials.Current(ctx))
	}
	if sessionEmail != "" {
		if launchConvID := extractConversationArg(currentArgs); launchConvID != "" {
			a.recordConversationOwner(launchConvID, sessionEmail, launchTime)
		}
	}
	return sessionEmail
}

func (a *Application) finishChildAttemptCleanup(sessionEmail, sessionLogPath string, createdSessionLog bool, launchTime time.Time) {
	if sessionEmail != "" && sessionLogPath != "" {
		if seenConvID := extractConversationIDFromLog(sessionLogPath); seenConvID != "" {
			a.recordConversationOwner(seenConvID, sessionEmail, launchTime)
		}
	}
	if createdSessionLog {
		if info, statErr := os.Stat(sessionLogPath); statErr == nil && info.Size() == 0 {
			_ = os.Remove(sessionLogPath) // best-effort cleanup of empty log file
		}
	}
}

// superviseRunNow launches the target and, under auto-swap, recovers each time
// the supervisor stops it on an error, until a session ends on its own or
// recovery gives up.
func (a *Application) superviseRunNow(ctx context.Context, s *runNowSession) int {
	currentArgs := append([]string(nil), s.opts.RunArgs...)
	var relay *stdinRelay
	if a.shouldEnableSessionPTY(ctx, s) {
		if relay = newSessionStdinRelay(a.In); relay != nil {
			defer relay.close()
			s.waitStdinParked = func() { relay.waitParked(250 * time.Millisecond) }
			s.compactor = a.newProactiveCompactor(s)
		}
	}
	var history recoveryHistory
	var pendingFallback pendingResumeFallback
	authMismatches := 0
	for attempt := 0; ; attempt++ {
		if attempt > 0 && s.isAgyTarget {
			a.repairRunSessionToken(ctx)
		}
		launchTime := autoSwapNow()
		sessionEmail := a.resolveLaunchSessionEmail(ctx, s, currentArgs, launchTime)
		childArgs, sessionLogPath, createdSessionLog := a.prepareSessionLog(s, currentArgs, attempt, launchTime)
		var initialLogOffset int64
		if !createdSessionLog && sessionLogPath != "" {
			initialLogOffset = logFileSize(sessionLogPath)
		}
		fallbackArmed := pendingFallback.armedFor(sessionEmail)
		child := a.runManagedChildSession(ctx, managedLaunch{
			ExecPath: s.execPath, Args: childArgs, WatchQuota: s.autoSwapActive,
			LaunchTime: launchTime, SessionEmail: sessionEmail, SessionLogPath: sessionLogPath,
			InitialLogOffset: initialLogOffset, PTY: relay != nil, Relay: relay, Monitor: s.compactor.monitor(),
			AssessRecover: func(checkCtx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision {
				return a.assessDrainForRecovery(checkCtx, s, history, sessionEmail, info, label, family, autoSwapNow())
			},
		}, managedRunOpts{ResumeFallbackArmed: fallbackArmed})
		a.finishChildAttemptCleanup(sessionEmail, sessionLogPath, createdSessionLog, launchTime)
		if child.FirstTurnCompleted || child.Class == agyErrClassTOS || child.Class == agyErrClassVerify {
			pendingFallback.clear()
		} else if s.autoSwapActive && ctx.Err() == nil && fallbackArmed &&
			(child.ResumeFallback || (child.Trigger == "" && child.WaitErr != nil && !child.FirstTurnCompleted)) {
			reason := firstString(child.ResumeFallbackReason, "resumed session exited early before first turn")
			if next, ok := a.runOneShotResumeFallback(s, &pendingFallback, reason); ok {
				currentArgs = next.Args
				continue
			}
		}
		if !s.autoSwapActive || child.Trigger == "" || ctx.Err() != nil {
			if s.autoSwapActive && child.Trigger == "" && ctx.Err() == nil && child.BlockedStatus != "" {
				s.ui.Skipped(child.BlockedStatus, child.BlockedReason)
			}
			a.reconcileActiveSession(context.Background())
			return a.finishRunExit(ctx, s.command, s.opts, child.WaitErr)
		}
		pendingFallback.clear()
		next, code, relaunch := a.recoverRunNow(ctx, s, child, history, authMismatches, sessionEmail, sessionLogPath, currentArgs)
		if !relaunch {
			return code
		}
		currentArgs, history, authMismatches, pendingFallback = next.Args, next.History, next.AuthMismatches, next.ResumeFallback
	}
}

// prepareSessionLog picks the agy log file the supervisor watches for this
// launch, adding --log-file when the user did not pass one. created reports a
// file agy-swap made and should remove if agy never wrote to it.
func (a *Application) prepareSessionLog(s *runNowSession, args []string, attempt int, launchTime time.Time) (childArgs []string, logPath string, created bool) {
	childArgs = append([]string(nil), args...)
	if !s.autoSwapActive || !s.isAgyTarget {
		return childArgs, "", false
	}
	if explicit, has := hasLogFileFlag(childArgs); has && explicit != "" {
		return childArgs, explicit, false
	}
	if !isRealAgyBinary(s.execPath) || strings.TrimSpace(a.paths.Home) == "" {
		return childArgs, "", false
	}
	logDir := filepath.Join(a.paths.Home, ".gemini", "antigravity-cli", "log")
	if os.MkdirAll(logDir, 0o700) != nil {
		return childArgs, "", false
	}
	logPath = filepath.Join(logDir, fmt.Sprintf("cli-swap-%d-%d-%d.log", os.Getpid(), attempt, launchTime.UnixNano()))
	return append([]string{"--log-file", logPath}, childArgs...), logPath, true
}

const maxAuthMismatchRelaunches = 3

// recoverAuthMismatch handles a child process that authenticated as a different
// account than expectedEmail. It restores expectedEmail's token and relaunches
// immediately up to maxAuthMismatchRelaunches times without dwell_wait or swap
// budget burn, then halts naming the conflicting account.
func (a *Application) recoverAuthMismatch(ctx context.Context, s *runNowSession, child runChildOutcome, authMismatches int, expectedEmail string, currentArgs []string, swapStart time.Time) (runRecovery, int, bool) {
	stop := func() (runRecovery, int, bool) {
		a.reconcileActiveSession(context.Background())
		if exit := a.finishRunExit(ctx, s.command, s.opts, child.WaitErr); exit != 0 {
			return runRecovery{}, exit, false
		}
		return runRecovery{}, 1, false
	}
	s.ui.Start(child.Trigger, "")
	expected := normalizeEmail(firstString(expectedEmail, a.credentials.StoredActiveEmail()))
	conflicting := firstString(child.ActualEmail, "unknown account")
	if authMismatches >= maxAuthMismatchRelaunches {
		reason := fmt.Sprintf("session authenticated as %s instead of %s after %d relaunches; stopping auto-swap", conflicting, expected, authMismatches)
		s.ui.Skipped("halted", reason)
		return stop()
	}
	accounts, loadErr := a.store.Load(true)
	if loadErr != nil || accounts == nil {
		s.ui.Skipped("halted", fmt.Sprintf("session authenticated as %s instead of %s and account store could not be loaded", conflicting, expected))
		return stop()
	}
	if adopted, ok := a.tryAdoptAuthMismatchPeer(ctx, s, accounts, child, authMismatches, currentArgs, swapStart); ok {
		return adopted, 0, true
	}
	acc, ok := accounts.Get(expected)
	if !ok {
		s.ui.Skipped("halted", fmt.Sprintf("session authenticated as %s; expected account %s is not saved", conflicting, expected))
		return stop()
	}
	tok, tokErr := a.accountToken(ctx, acc)
	if tokErr != nil || strings.TrimSpace(tok) == "" {
		s.ui.Skipped("halted", fmt.Sprintf("session authenticated as %s and could not restore token for %s", conflicting, expected))
		return stop()
	}
	a.syncAccountLocalIdentity(expected)
	if !a.credentials.ApplyWithoutReload(ctx, tok, expected) {
		s.ui.Skipped("halted", fmt.Sprintf("session authenticated as %s and could not restore token for %s", conflicting, expected))
		return stop()
	}
	fmt.Fprintf(a.Err, "agy-swap: session authenticated as %s instead of %s; restored %s (%d/%d)\n", conflicting, expected, expected, authMismatches+1, maxAuthMismatchRelaunches)
	tierLabel, remPct, remKnown := a.targetQuotaSummary(expected, firstString(s.opts.Family, child.Family))
	s.ui.Switched("restored", expected, tierLabel, remPct, remKnown, time.Since(swapStart), handoffBriefResult{}, "relaunch")
	return runRecovery{
		Args:           append([]string(nil), currentArgs...),
		History:        recoveryHistory{Class: child.Class, At: autoSwapNow(), Step: recoveryRetry},
		AuthMismatches: authMismatches + 1,
	}, 0, true
}

// recoverRunNow carries out the recovery step for a session the supervisor
// stopped: retry or refresh on the same account, switch to another, or halt.
// relaunch is false when the run ends with code instead.
func (a *Application) recoverRunNow(ctx context.Context, s *runNowSession, child runChildOutcome, prev recoveryHistory, authMismatches int, sessionEmail, sessionLogPath string, currentArgs []string) (next runRecovery, code int, relaunch bool) {
	swapStart := time.Now()
	class := child.Class
	if class == agyErrClassAuthMismatch {
		return a.recoverAuthMismatch(ctx, s, child, authMismatches, sessionEmail, currentArgs, swapStart)
	}
	stop := func() (runRecovery, int, bool) {
		a.reconcileActiveSession(context.Background())
		return runRecovery{}, a.finishRunExit(ctx, s.command, s.opts, child.WaitErr), false
	}
	step := decideRecovery(class, prev, autoSwapNow())
	bannerFamily := ""
	if class == agyErrClassQuota || class == agyErrClassRateLimit {
		bannerFamily = child.Family
	}
	s.ui.Start(child.Trigger, bannerFamily)
	if step == recoveryHalt {
		if (class == agyErrClassTOS || class == agyErrClassVerify) && !child.FatalPersisted {
			a.handleFatalHaltPersistence(sessionEmail, class, child.FatalLine)
		}
		s.ui.Skipped("halted", recoveryHaltReason(class))
		if _, exit, _ := stop(); exit != 0 {
			return runRecovery{}, exit, false
		}
		// agy can exit 0 after a graceful stop; the run still failed.
		return runRecovery{}, 1, false
	}

	convID := sessionConversationID(sessionLogPath, currentArgs, a.paths.Home, s.cwd)
	convID, seedCheckpoint, isProactive := a.consumeProactiveCheckpoint(s, class, sessionEmail, convID)

	accounts, loadErr := a.store.Load(true)
	if loadErr != nil {
		return stop()
	}
	if sessionEmail == "" {
		sessionEmail = a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	}
	if step == recoveryRefresh && !a.refreshSessionAccount(ctx, accounts, sessionEmail) {
		step = recoverySwitch
	}

	briefCh := a.startRecoveryHandoffBrief(s, accounts, step, convID, sessionEmail, seedCheckpoint)
	if step == recoveryRetry {
		// Upstream errors usually clear within seconds; give them that
		// before the same account starts the next request.
		autoSwapWaitSleep(ctx, recoveryRetryDelay)
		if ctx.Err() != nil {
			return stop()
		}
	}

	targetFamily := firstString(s.opts.Family, child.Family)
	targetEmail, adopted, fallbackSwap, swapPaced := sessionEmail, false, false, false
	if step == recoverySwitch {
		outcome, ok := a.executeRecoverySwitch(ctx, s, child, sessionEmail, targetFamily, briefCh)
		if !ok {
			return stop()
		}
		targetEmail, adopted, fallbackSwap, swapPaced = outcome.TargetEmail, outcome.Adopted, outcome.Fallback, outcome.paced
	}
	targetAcc := a.lookupRecoveryTargetAccount(accounts, targetEmail)
	return a.finishRecoveryRelaunch(ctx, s, recoveryRelaunchSpec{
		class:              class,
		step:               step,
		convID:             convID,
		sessionEmail:       sessionEmail,
		targetEmail:        targetEmail,
		targetFamily:       targetFamily,
		targetAccount:      targetAcc,
		activeModelLabel:   firstString(child.ActiveModelLabel, child.Label),
		activeModelSlug:    child.ActiveModelSlug,
		activeModelChanged: child.ActiveModelChanged,
		adopted:            adopted,
		fallback:           fallbackSwap,
		forceClean:         isProactive,
		hasSeedCP:          strings.TrimSpace(seedCheckpoint) != "",
		swapPaced:          swapPaced,
		swapStart:          swapStart,
	}, briefCh), 0, true
}

func (a *Application) executeRecoverySwitch(ctx context.Context, s *runNowSession, child runChildOutcome, sessionEmail, targetFamily string, briefCh <-chan handoffBriefMsg) (autoSwapOutcome, bool) {
	if child.Class == agyErrClassQuota || child.Class == agyErrClassRateLimit {
		a.applyRecovery429Cooldown(s, child, sessionEmail)
	}
	need := autoSwapNeed{Family: targetFamily, Model: firstString(child.Label, child.Model)}
	outcome, cancelled := a.awaitAutoSwapTarget(ctx, s, sessionEmail, need)
	if cancelled {
		return outcome, false
	}
	if !outcome.Swapped {
		a.reportSkippedRecoveryOutcome(s, outcome, briefCh)
		return outcome, false
	}
	return outcome, true
}

func (a *Application) startRecoveryHandoffBrief(s *runNowSession, accounts *Accounts, step recoveryStep, convID, sessionEmail, seedCheckpoint string) <-chan handoffBriefMsg {
	existingOwner := a.conversationOwner(convID)
	sameAccountResume := (step == recoveryRetry || step == recoveryRefresh) &&
		strings.TrimSpace(convID) != "" &&
		sessionEmail != "" &&
		(existingOwner == "" || strings.EqualFold(existingOwner, sessionEmail))
	if sameAccountResume {
		return nil
	}
	redactEmails := a.handoffRedactEmails(accounts, sessionEmail)
	return a.startHandoffBriefWithOptions(s, convID, seedCheckpoint, redactEmails)
}

func (a *Application) applyRecovery429Cooldown(s *runNowSession, child runChildOutcome, sessionEmail string) {
	// Best effort: a failed write only means the account may be picked again sooner.
	fallback := time.Duration(s.settings.AutoSwap.AccountCooldownAfter429Seconds) * time.Second
	resetIn := child.ResetIn
	if resetIn <= 0 && s.compactor != nil {
		resetIn = s.compactor.lastScreenResetIn()
	}
	_ = a.cool429AccountWithReset(sessionEmail, child.Family, firstString(child.Label, child.Model), fallback, resetIn)
}

func (a *Application) lookupRecoveryTargetAccount(accounts *Accounts, targetEmail string) Account {
	if reloaded, err := a.store.Load(false); err == nil && reloaded != nil {
		if acc, ok := reloaded.Get(targetEmail); ok && acc != nil {
			return acc
		}
	}
	if accounts != nil {
		acc, _ := accounts.Get(targetEmail)
		return acc
	}
	return nil
}

func (a *Application) reportSkippedRecoveryOutcome(s *runNowSession, outcome autoSwapOutcome, briefCh <-chan handoffBriefMsg) {
	if outcome.Status == "model_mismatch" {
		if file, _ := a.collectHandoffBrief(s, "clean-summary", false, briefCh); file != "" {
			fmt.Fprintf(a.Err, "agy-swap: preserved handoff brief at %s\n", file)
		}
	}
	s.ui.Skipped(outcome.Status, outcome.Reason)
}

func (a *Application) consumeProactiveCheckpoint(s *runNowSession, class agyErrorClass, sessionEmail, convID string) (resolvedConvID, seedCheckpoint string, proactive bool) {
	if class != agyErrClassProactive {
		return convID, "", false
	}
	if s.compactor == nil {
		return convID, "", true
	}
	if res, ok := s.compactor.takeCheckpoint(sessionEmail); ok {
		return firstString(res.ConvID, convID), res.Checkpoint.Content, true
	}
	return convID, "", true
}

type recoveryRelaunchSpec struct {
	class              agyErrorClass
	step               recoveryStep
	convID             string
	sessionEmail       string
	targetEmail        string
	targetFamily       string
	targetAccount      Account
	activeModelLabel   string
	activeModelSlug    string
	activeModelChanged bool
	adopted            bool
	fallback           bool
	forceClean         bool
	hasSeedCP          bool
	swapPaced          bool
	swapStart          time.Time
}

func (a *Application) finishRecoveryRelaunch(ctx context.Context, s *runNowSession, spec recoveryRelaunchSpec, briefCh <-chan handoffBriefMsg) runRecovery {
	owner := a.recordConversationOwner(spec.convID, spec.sessionEmail, autoSwapNow())
	sameAccount := owner != "" && spec.targetEmail != "" && strings.EqualFold(owner, spec.targetEmail)
	targetIsFree := a.isAccountFreeTier(spec.targetEmail)
	handoffMode := resolveRelaunchHandoffMode(
		s.handoffMode,
		owner,
		spec.targetEmail,
		s.settings.AutoSwap.AllowCrossAccountResume,
		targetIsFree,
	)
	if !sameAccount && s.handoffMode == "resume" && s.settings.AutoSwap.AllowCrossAccountResume && targetIsFree && a.Err != nil {
		fmt.Fprintf(a.Err, "agy-swap: target %s is Free-tier; falling back from cross-account --resume to 2-tier clean-summary handoff\n", spec.targetEmail)
	}
	crossAccount := handoffMode == "resume" && !sameAccount
	if crossAccount && s.compactor != nil {
		// Defense-in-depth: never run /compact on Account B when resuming Account A's trajectory.
		s.compactor.markAttempted(spec.targetEmail)
	}
	handoffFile, briefRes := a.collectHandoffBrief(s, handoffMode, crossAccount, briefCh)
	if handoffMode == "resume" && briefCh == nil && strings.TrimSpace(spec.convID) != "" {
		briefRes.ActiveWork = detectTranscriptActiveWork(
			a.paths.Home,
			spec.convID,
			s.cwd,
			extractInitialPromptFromArgs(s.opts.RunArgs),
		)
	}
	if spec.class == agyErrClassProactive && !sameAccount && !spec.swapPaced {
		autoSwapPaceSleep(ctx, autoSwapJitter(s.settings.AutoSwap))
	}
	tierLabel, remPct, remKnown := a.targetQuotaSummary(spec.targetEmail, spec.targetFamily)
	switchMode := "switched"
	switch {
	case spec.step == recoveryRefresh:
		switchMode = "refreshed"
	case spec.step == recoveryRetry:
		switchMode = "retried"
	case spec.adopted:
		switchMode = "adopted"
	}
	uiHandoffMode := handoffMode
	if handoffMode == "clean-summary" && spec.forceClean && (spec.hasSeedCP || strings.Contains(briefRes.Markdown, "## Checkpoint Digest")) {
		uiHandoffMode = "clean+checkpoint"
	}
	s.ui.Switched(switchMode, spec.targetEmail, tierLabel, remPct, remKnown, time.Since(spec.swapStart), briefRes, uiHandoffMode)

	args, resumeFallback := buildRelaunchArgsAndFallback(s, spec, handoffMode, handoffFile, briefRes)
	return runRecovery{
		Args:           args,
		History:        recoveryHistory{Class: spec.class, At: autoSwapNow(), Step: spec.step},
		ResumeFallback: resumeFallback,
	}
}

// sessionConversationID finds the conversation the stopped session was in:
// from its log, from the launch arguments, or the latest one for cwd.
func sessionConversationID(logPath string, args []string, home, cwd string) string {
	if id := extractConversationIDFromLog(logPath); id != "" {
		return id
	}
	if id := extractConversationArg(args); id != "" {
		return id
	}
	return findLatestConversationID(home, cwd)
}

type handoffBriefMsg struct {
	res handoffBriefResult
	err error
}

// startHandoffBriefWithOptions builds the 2-Tier clean-summary handoff in the
// background while the swap runs (including under opt-in cross-account resume
// so the 1-shot clean fallback ladder has 0ms latency).
func (a *Application) startHandoffBriefWithOptions(s *runNowSession, convID, seedCheckpoint string, redactEmails []string) <-chan handoffBriefMsg {
	ch := make(chan handoffBriefMsg, 1)
	budget := s.settings.AutoSwap.HandoffMaxBytes
	if budget <= 0 {
		budget = defaultHandoffMaxBytes
	}
	opts := handoffBriefOptions{
		MaxBytes:        budget,
		ContextMaxBytes: defaultHandoffContextMaxBytes,
		SeedCheckpoint:  seedCheckpoint,
		FallbackPrompt:  extractInitialPromptFromArgs(s.opts.RunArgs),
		RedactEmails:    append([]string(nil), redactEmails...),
	}
	go func(home, cwd string) {
		res, err := buildCleanHandoffBriefWithOptions(home, convID, cwd, opts)
		ch <- handoffBriefMsg{res: res, err: err}
	}(a.paths.Home, s.cwd)
	return ch
}

// collectHandoffBrief waits for the 2-Tier brief and writes both Tier-1 and
// Tier-2 (-context.md) with mode 0600. On cross-account resume it also writes
// the pre-built brief so the 1-shot clean fallback can relaunch in 0ms.
func (a *Application) collectHandoffBrief(s *runNowSession, handoffMode string, crossAccount bool, briefCh <-chan handoffBriefMsg) (file string, res handoffBriefResult) {
	if handoffMode == "resume" && crossAccount {
		fmt.Fprintln(a.Err, "agy-swap: warning: --handoff=resume reuses conversation trajectory across accounts.")
	}
	if briefCh == nil {
		return "", handoffBriefResult{}
	}
	msg := <-briefCh
	if msg.err != nil {
		return "", handoffBriefResult{}
	}
	if written, _, err := writeHandoffBriefWithContext(a.paths.Home, s.cwd, msg.res.Markdown, msg.res.ContextMarkdown); err == nil {
		file = written
	}
	return file, msg.res
}

// refreshSessionAccount refreshes email's sign-in and makes it active again
// without triggering an IDE reload. It reports whether the same account can
// carry on.
func (a *Application) refreshSessionAccount(ctx context.Context, accounts *Accounts, email string) bool {
	if email == "" || a.quota == nil {
		return false
	}
	if failures := a.quota.RefreshEmails(ctx, accounts, []string{email}); failures[email] != "" {
		return false
	}
	reloaded, err := a.store.Load(false)
	if err != nil {
		return false
	}
	acc := reloaded.ByEmail[email]
	if acc == nil {
		return false
	}
	tok, err := a.accountToken(ctx, acc)
	if err != nil || strings.TrimSpace(tok) == "" {
		return false
	}
	a.syncAccountLocalIdentity(email)
	return a.credentials.ApplyWithoutReload(ctx, tok, email)
}

// awaitAutoSwapTarget asks for a swap target and, while the guardrails say to
// wait (dwell, hourly budget, no candidate yet), waits up to MaxWaitSeconds,
// stopping early once another session moves the account. cancelled reports
// ctx ending during the wait.
func (a *Application) awaitAutoSwapTarget(ctx context.Context, s *runNowSession, sessionEmail string, need autoSwapNeed) (outcome autoSwapOutcome, cancelled bool) {
	maxWait := s.settings.AutoSwap.MaxWaitSeconds
	if maxWait <= 0 {
		maxWait = 7200
	}
	outcome = a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
	for !outcome.Swapped {
		if outcome.Status == "model_mismatch" && s.interactiveTTY && s.settings.AutoSwap.ModelPolicy == "ask" && outcome.Mismatch != nil {
			next, enterWait, aborted := a.resolveModelMismatchInteractive(ctx, s, sessionEmail, need, outcome, maxWait)
			if aborted {
				s.ui.ClearWait()
				return next, true
			}
			outcome = next
			if outcome.Swapped || !enterWait {
				break
			}
		}
		if outcome.WaitSeconds <= 0 || outcome.WaitSeconds > maxWait ||
			!oneOf(outcome.Status, "dwell_wait", "hourly_budget_exceeded", "no_candidate", "model_mismatch") {
			break
		}
		remaining := time.Duration(outcome.WaitSeconds) * time.Second
		adoptedEarly := false
		for remaining > 0 && !adoptedEarly {
			s.ui.UpdateWait(remaining, outcome.Status)
			slice := min(remaining, 5*time.Second)
			autoSwapWaitSleep(ctx, slice)
			if ctx.Err() != nil {
				s.ui.ClearWait()
				return outcome, true
			}
			remaining -= slice
			adoptedEarly = a.activeSessionMovedOffFor(ctx, s.settings, sessionEmail, need)
		}
		outcome = a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
		if adoptedEarly && outcome.Swapped {
			break
		}
	}
	s.ui.ClearWait()
	return outcome, false
}

// activeSessionMovedOffFor reports whether the signed-in account moved to a
// different saved account that is adoptable right now.
func (a *Application) activeSessionMovedOffFor(ctx context.Context, settings AppSettings, sessionEmail string, need autoSwapNeed) bool {
	if sessionEmail == "" {
		return false
	}
	accs, err := a.store.Load(false)
	if err != nil || accs == nil {
		return false
	}
	nowEmail := a.activeEmail(ctx, accs, a.credentials.Current(ctx))
	if nowEmail == "" || strings.EqualFold(nowEmail, sessionEmail) {
		return false
	}
	if _, saved := accs.Get(nowEmail); !saved {
		return false
	}
	if norm, normErr := normalizeSettings(settings); normErr == nil {
		settings = norm
	}
	return a.isAdoptableAccount(ctx, settings, accs, nowEmail, need, autoSwapNow())
}

// targetQuotaSummary is the tier and remaining quota shown for the account a
// recovery lands on.
func (a *Application) targetQuotaSummary(email, family string) (tier string, pct float64, known bool) {
	accs, err := a.store.Load(false)
	if err != nil {
		return "", 0, false
	}
	acc := accs.ByEmail[email]
	if acc == nil {
		return "", 0, false
	}
	pct, known = accountFamilyRemainingPct(acc, family)
	return accountTierDisplayLabel(acc), pct, known
}
