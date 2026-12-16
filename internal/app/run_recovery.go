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
	compactor             *proactiveCompactor
	swarmTracker          *swarmWorkerQuotaTracker
	modeState             handoffModeState
	chain                 *HandoffChain
	sawHealthyMCPTokens   bool
	nextCrossAccount      bool
	lastSwapEpoch         int64
	waitStdinParked       func()
	activeModelOverride   string
	sessionStateOwned     bool
	sessionStartedAt      string
	lastManualSwitchEmail string
	lastManualSwitchAt    time.Time
}

// runRecovery is what the next launch needs after a recovery.
type runRecovery struct {
	Args             []string
	History          recoveryHistory
	AuthMismatches   int
	ResumeFallback   pendingResumeFallback
	CrossAccountPeer bool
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
	if errors.Is(err, context.Canceled) {
		return a.cancelledRunExit(opts, err), false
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
	if hasLiveLoginInProgress(a.paths) {
		return
	}
	if lockPath := strings.TrimSpace(a.paths.SessionLock); lockPath != "" {
		if err := ensurePrivateDir(filepath.Dir(lockPath)); err != nil {
			return
		}
		lock, err := acquireFileLock(lockPath)
		if err != nil {
			return
		}
		defer func() { _ = lock.Close() }()
	}
	if hasLiveLoginInProgress(a.paths) {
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
		a.traceJournal("token", "repair_failed", storedActive, "", "missing_or_unreadable_token", 0, 0, nil)
		return
	}
	installID, installUUID := a.resolveAccountIdentity(storedActive)
	if a.credentials.applyUnlockedWithIdentity(ctx, tok, storedActive, installID, installUUID, false) {
		a.traceJournal("token", "repaired", storedActive, "", "applied", 0, 0, nil)
		a.emitRuntimeNotice(nil, runToneInfo, fmt.Sprintf("repaired active session token for %s", storedActive), "")
	} else {
		a.traceJournal("token", "repair_failed", storedActive, "", "apply_rejected", 0, 0, nil)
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
	if s == nil || (!s.autoSwapActive && !s.isAgyTarget) {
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

func (a *Application) reconcileBootGateTargetDrift(s *runNowSession, currentArgs []string, bootHintEmail, sessionEmail string, now time.Time) ([]string, string) {
	if bootHintEmail == "" || sessionEmail == "" || strings.EqualFold(bootHintEmail, sessionEmail) {
		return currentArgs, ""
	}
	var accs *Accounts
	if a != nil && a.store != nil {
		if loaded, err := a.store.Load(false); err == nil {
			accs = loaded
		}
	}
	if modelVal := extractModelFlagValue(currentArgs); modelVal != "" && accs != nil {
		if targetAcc, ok := accs.Get(sessionEmail); ok && targetAcc != nil && modelCatalogFresh(targetAcc, now) {
			match := accountModelMatch(targetAcc, modelVal)
			if match == modelMatchDisabled || match == modelMatchAbsent {
				currentArgs = stripModelFlag(currentArgs)
				if s != nil {
					s.activeModelOverride = ""
				}
			}
		}
	}
	if convID := extractConversationArg(currentArgs); convID != "" {
		owner := ""
		if a != nil {
			owner = a.conversationOwner(convID)
		}
		if owner == "" {
			owner = bootHintEmail
		}
		if !strings.EqualFold(owner, sessionEmail) {
			handoffMode := ""
			allowCross := false
			if s != nil {
				handoffMode = firstString(s.handoffMode, s.settings.AutoSwap.HandoffMode)
				allowCross = s.settings.AutoSwap.AllowCrossAccountResume
			}
			var resolved string
			if a != nil {
				resolved = a.resolveSessionRelaunchHandoffMode(accs, handoffMode, owner, sessionEmail, convID, allowCross)
			} else {
				resolved = resolveRelaunchHandoffModeForSession(relaunchHandoffPolicy{
					Mode:              handoffMode,
					OwnerEmail:        owner,
					TargetEmail:       sessionEmail,
					AllowCrossAccount: allowCross,
				})
			}
			if resolved != "resume" {
				currentArgs = stripConversationFlags(currentArgs)
			}
		}
	}
	return currentArgs, bootHintEmail
}

func (a *Application) finishChildAttemptCleanup(sessionEmail, sessionLogPath string, createdSessionLog bool, launchTime time.Time) {
	if sessionEmail != "" && sessionLogPath != "" {
		if seenConvID := extractConversationIDFromLog(sessionLogPath); seenConvID != "" {
			a.recordConversationOwner(seenConvID, sessionEmail, launchTime)
		}
	}
	if createdSessionLog && sessionLogPath != "" {
		if info, statErr := os.Stat(sessionLogPath); statErr == nil && info.Size() == 0 {
			_ = os.Remove(sessionLogPath) // best-effort cleanup of empty log file
		}
		pruneSupervisorAttemptLogs(filepath.Dir(sessionLogPath), os.Getpid(), 2, sessionLogPath)
	}
}

func initSessionModeStateFromArgs(args []string) handoffModeState {
	var st handoffModeState
	if strings.EqualFold(extractModeFlagFromArgs(args), "plan") {
		st.PlanModeActive = true
	}
	if initPrompt := extractInitialPromptFromArgs(args); initPrompt != "" {
		updateModeStateFromText(&st, initPrompt)
		if lang := detectUserLanguage([]handoffTurn{{role: "user", text: initPrompt}}); lang != "" {
			st.UserLanguage = lang
		}
	}
	return st
}

func (a *Application) acquireSessionBootGate(ctx context.Context, s *runNowSession, attempt int, sessionEmail string) (*BootGateLease, error) {
	if s == nil || !s.isAgyTarget || !isRealAgyBinary(s.execPath) {
		return nil, nil
	}
	if rep := CheckMCPOAuthTokensHealth(a.paths); rep.LiveState == string(mcpFileValid) {
		s.sawHealthyMCPTokens = true
	}
	allowMissingMCP := attempt > 0 && s.sawHealthyMCPTokens
	crossPeer := s.nextCrossAccount
	s.nextCrossAccount = false
	swapEpoch := s.lastSwapEpoch
	if swapEpoch == 0 && crossPeer {
		swapEpoch = a.resolveSharedSwapEpoch(autoSwapNow())
	}

	cfg := s.settings.AutoSwap
	if !cfg.BootGateEnabledOrDefault() {
		_, _ = SnapshotOrRestoreMCPOAuthTokens(a.paths, allowMissingMCP)
		return nil, nil
	}
	lastReportedSec := -1
	lease, err := a.AcquireBootGate(ctx, BootGateOptions{
		Enabled:                true,
		MinGapMs:               cfg.BootGateMinGapMs,
		HoldCapMs:              cfg.BootGateHoldCapMs,
		CrossAccountPeer:       crossPeer,
		SwapEpoch:              swapEpoch,
		AllowMissingMCPRestore: allowMissingMCP,
		OnWait: func(elapsed time.Duration) {
			sec := int(elapsed / time.Second)
			if sec == lastReportedSec {
				return
			}
			lastReportedSec = sec
			s.ui.UpdateWait(elapsed, "boot_gate")
		},
	})
	s.ui.ClearWait()
	if err != nil {
		a.traceJournal("boot_gate", "aborted", sessionEmail, "", err.Error(), attempt, 0, map[string]any{
			"cross_account": crossPeer,
		})
		return nil, err
	}
	if lease != nil && lease.Waited() > 0 {
		stats := lease.WaitStats()
		a.traceJournal("boot_gate", "waited", sessionEmail, "", firstString(stats.WaitReason, "boot_gate"), attempt, lease.Waited().Milliseconds(), map[string]any{
			"crit_ms":       stats.CritMs,
			"lock_ms":       stats.LockMs,
			"gap_ms":        stats.GapMs,
			"last_pid":      stats.LastPID,
			"boot_seq":      lease.BootSeq(),
			"vm_pressure":   stats.VMPressure,
			"swap_used_mb":  stats.SwapMB,
			"cross_account": crossPeer,
		})
		mem := probeHostMemoryFunc()
		if hostMemoryPressureTier(mem) >= vmPressureWarn {
			_ = a.AppendEnduranceEvent(EnduranceEventMemPressurePace, sessionEmail, map[string]any{
				"waited_ms":     lease.Waited().Milliseconds(),
				"vm_pressure":   mem.VMPressureLevel,
				"swap_used_mb":  mem.SwapUsedMB,
				"cross_account": crossPeer,
			})
		}
	}
	return lease, nil
}

func shouldHijackBlockedExit(ctx context.Context, autoSwapActive bool, child runChildOutcome) bool {
	if !autoSwapActive || child.Trigger != "" || ctx == nil || ctx.Err() != nil || child.WaitErr == nil {
		return false
	}
	return oneOf(child.BlockedStatus, "dwell_wait", "hourly_budget_exceeded", "daily_budget_exceeded", "no_candidate", "all_exhausted_wait", "model_mismatch")
}

// superviseRunNow launches the target and, under auto-swap, recovers each time
// the supervisor stops it on an error, until a session ends on its own or
// recovery gives up.
func (a *Application) superviseRunNow(ctx context.Context, s *runNowSession) int {
	currentArgs := append([]string(nil), s.opts.RunArgs...)
	s.swarmTracker = newSwarmWorkerQuotaTracker()
	s.modeState = initSessionModeStateFromArgs(s.opts.RunArgs)
	if s.autoSwapActive && s.isAgyTarget && strings.TrimSpace(a.paths.ChainsDirPath()) != "" {
		if chain, err := LoadOrCreateHandoffChain(a.paths, "", s.cwd, os.Getpid()); err == nil && chain != nil {
			s.chain = chain
			defer func() {
				if s.chain != nil {
					_ = UpdateHandoffChain(a.paths, s.chain, HandoffChainUpdate{
						ModeState: &s.modeState,
						Status:    "completed",
					}, HandoffRedactionSet{})
				}
			}()
		}
	}
	var relay *stdinRelay
	shouldPTY, ptyReason := a.evaluateSessionPTY(ctx, s)
	if shouldPTY {
		if relay = newSessionStdinRelay(a.In); relay != nil {
			defer relay.close()
			s.waitStdinParked = func() { relay.waitParked(250 * time.Millisecond) }
			s.compactor = a.newProactiveCompactor(s)
		}
	}
	if s.autoSwapActive || s.isAgyTarget {
		ptyOutcome := "no_pty"
		if relay != nil {
			ptyOutcome = "pty"
		}
		a.logClickDebug(os.Getpid(), "supervisor", "pty_decision", ptyOutcome, ptyReason, map[string]any{
			"stage":               "session_init",
			"should_enable_pty":   shouldPTY,
			"on_pty":              relay != nil,
			"relay_ok":            relay != nil,
			"watch_quota":         s.autoSwapActive,
			"watch_manual_switch": s.autoSwapActive || s.isAgyTarget,
			"term_program":        strings.TrimSpace(os.Getenv("TERM_PROGRAM")),
			"term":                strings.TrimSpace(os.Getenv("TERM")),
		})
	}
	if s.autoSwapActive || s.isAgyTarget {
		s.sessionStateOwned = true
		s.sessionStartedAt = isoTime(autoSwapNow())
		_, _ = PruneDeadSessionStateFiles(a.paths)
		defer func() {
			_ = RemoveSessionStateFile(a.paths, os.Getpid())
		}()
	}
	var paneTracker *paneCheckpointTracker
	if s.isAgyTarget {
		paneTracker = a.newPaneCheckpointTracker(s.cwd, s.sessionStateOwned)
		defer paneTracker.Close()
	}
	var history recoveryHistory
	var pendingFallback pendingResumeFallback
	authMismatches := 0
	lastWasOneShotFallback := false
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			if freshSettings, err := a.loadSettings(); err == nil {
				if norm, normErr := normalizeSettings(freshSettings); normErr == nil {
					s.settings = norm
					a.applyQuotaSettings(norm)
					if s.compactor != nil {
						s.compactor.UpdateConfig(norm.AutoSwap)
					}
				}
			}
		}
		if s.swarmTracker != nil {
			s.swarmTracker.Clear()
		}
		if s.compactor != nil {
			s.compactor.SetAttempt(attempt)
		}
		bootHintEmail := ""
		if a.credentials != nil {
			bootHintEmail = a.credentials.StoredActiveEmail()
		}
		bootLease, gateErr := a.acquireSessionBootGate(ctx, s, attempt, bootHintEmail)
		if gateErr != nil {
			a.reconcileActiveSession(context.Background())
			return a.finishRunExit(ctx, s.command, s.opts, gateErr)
		}
		if attempt > 0 && s.isAgyTarget {
			a.repairRunSessionToken(ctx)
		}
		launchTime := autoSwapNow()
		sessionEmail := a.resolveLaunchSessionEmail(ctx, s, currentArgs, launchTime)
		bootGateDriftFrom := ""
		if attempt > 0 {
			currentArgs, bootGateDriftFrom = a.reconcileBootGateTargetDrift(s, currentArgs, bootHintEmail, sessionEmail, launchTime)
		}
		if s.sessionStateOwned {
			chainID := ""
			if s.chain != nil {
				chainID = s.chain.ChainID
			}
			_ = UpdateSessionStateFields(a.paths, os.Getpid(), func(rec *SessionStateRecord) {
				rec.Account = sessionEmail
				rec.State = "active"
				rec.CWD = s.cwd
				rec.ChainID = chainID
				rec.SwapCount = attempt
				rec.WaitReason = ""
				rec.BlockedReason = ""
				rec.ResumeAt = ""
				rec.SupportsManualSwitch = true
				if rec.StartedAt == "" {
					rec.StartedAt = s.sessionStartedAt
				}
				if s.lastManualSwitchEmail != "" && !s.lastManualSwitchAt.IsZero() && launchTime.Sub(s.lastManualSwitchAt) <= 10*time.Second {
					rec.LastSwitchedEmail = s.lastManualSwitchEmail
					rec.LastSwitchedAt = isoTime(s.lastManualSwitchAt.UTC())
				}
			})
		}
		childArgs, sessionLogPath, createdSessionLog := a.prepareSessionLog(s, currentArgs, attempt, launchTime)
		var initialLogOffset int64
		if !createdSessionLog && sessionLogPath != "" {
			initialLogOffset = logFileSize(sessionLogPath)
		}
		fallbackArmed := pendingFallback.armedFor(sessionEmail)
		launchConvID := extractConversationArg(currentArgs)
		if paneTracker != nil {
			paneTracker.RecordLaunch(sessionEmail, s.cwd, launchConvID, firstString(s.activeModelOverride, extractModelFlagValue(childArgs)), hasInitialPromptArg(childArgs))
		}
		hasSwarm := s.modeState.hasSlashMode("/swarm") || (launchConvID != "" && hasSwarmOrSubagents(a.paths.Home, launchConvID))
		launchMeta := map[string]any{
			"target":       s.command,
			"has_swarm":    hasSwarm,
			"pty":          relay != nil,
			"resume_armed": fallbackArmed,
			"boot_seq":     bootLease.BootSeq(),
		}
		if bootGateDriftFrom != "" {
			launchMeta["boot_gate_drift_from"] = bootGateDriftFrom
		}
		a.traceJournal("session", "launched", sessionEmail, "", s.handoffMode, attempt, 0, launchMeta)
		child := a.runManagedChildSession(ctx, managedLaunch{
			ExecPath: s.execPath, Args: childArgs, WatchQuota: s.autoSwapActive,
			LaunchTime: launchTime, SessionEmail: sessionEmail, SessionLogPath: sessionLogPath,
			InitialLogOffset: initialLogOffset, PTY: relay != nil, Relay: relay, Monitor: s.compactor.monitor(),
			AssessRecover: func(checkCtx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision {
				return a.assessDrainForRecovery(checkCtx, s, history, sessionEmail, info, label, family, autoSwapNow())
			},
		}, managedRunOpts{
			ResumeFallbackArmed: fallbackArmed,
			HasSwarm:            hasSwarm,
			WatchManualSwitch:   s.autoSwapActive || s.isAgyTarget,
			SwarmTracker:        s.swarmTracker,
			IsBusyForManualSwitch: func() bool {
				if launchConvID == "" || s.compactor == nil {
					return false
				}
				return hasSwarmDrainWork(s.compactor.swarmActivityFor(launchConvID))
			},
			OnBlockedChange: func(status, reason string) {
				a.publishSessionBlockedState(s, os.Getpid(), sessionEmail, attempt, status, reason)
			},
			OnAuthReady: func() {
				if bootLease != nil {
					bootLease.NotifyAuthReady()
				}
			},
			OnChildStart: func(childPID int) {
				if paneTracker != nil {
					paneTracker.RecordChildPID(childPID)
				}
			},
			OnCompletedTurn: func() {
				if s.compactor != nil {
					s.compactor.RecordCompletedTurn(sessionEmail)
				}
			},
			OnTurnStateChange: func(convID, turnState, detail, model string) {
				if paneTracker != nil {
					paneTracker.RecordTurnState(convID, turnState, detail, model)
				}
			},
		})
		ensureCookedTerminal(a.In, a.Err)
		resetChildTerminalModes(a.Err)
		if a.Out != nil && a.Out != a.Err {
			ensureCookedTerminal(nil, a.Out)
			resetChildTerminalModes(a.Out)
		}
		if bootLease != nil {
			bootLease.Release()
		}
		if s.isAgyTarget && isRealAgyBinary(s.execPath) {
			if rep := CheckMCPOAuthTokensHealth(a.paths); rep.LiveState == string(mcpFileValid) {
				s.sawHealthyMCPTokens = true
			}
		}
		a.finishChildAttemptCleanup(sessionEmail, sessionLogPath, createdSessionLog, launchTime)
		if len(child.ObservedUserInputs) > 0 {
			turns := make([]handoffTurn, 0, len(child.ObservedUserInputs))
			for _, text := range child.ObservedUserInputs {
				updateModeStateFromText(&s.modeState, text)
				turns = append(turns, handoffTurn{role: "user", text: text})
			}
			if lang := detectUserLanguage(turns); lang != "" {
				s.modeState.UserLanguage = lang
			}
		}
		attemptLifetime := autoSwapNow().Sub(launchTime)
		if child.CompletedTurns > 0 {
			authMismatches = 0
		}
		if s.autoSwapActive && (child.CompletedTurns > 0 || attemptLifetime >= zeroProgressMinChildLifetime) {
			_ = a.recordZeroProgressSwap(child.CompletedTurns, attemptLifetime, false)
		}
		if child.FirstTurnCompleted || child.Class == agyErrClassTOS || child.Class == agyErrClassVerify {
			pendingFallback.clear()
		} else if s.autoSwapActive && ctx.Err() == nil && fallbackArmed &&
			(child.ResumeFallback || (child.Trigger == "" && child.WaitErr != nil && !child.FirstTurnCompleted)) {
			reason := firstString(child.ResumeFallbackReason, "resumed session exited early before first turn")
			if next, ok := a.runOneShotResumeFallback(s, &pendingFallback, reason); ok {
				currentArgs = next.Args
				lastWasOneShotFallback = true
				continue
			}
		}
		if shouldHijackBlockedExit(ctx, s.autoSwapActive, child) {
			child.Trigger = string(agyErrClassQuota)
			child.Class = agyErrClassQuota
			child.Family = firstNonEmpty(child.Family, child.ActiveModelFamily, s.opts.Family)
			child.Label = firstString(child.Label, child.ActiveModelLabel)
		}
		if (!s.autoSwapActive && child.Class != agyErrClassManualSwitch) || child.Trigger == "" || ctx.Err() != nil {
			if s.autoSwapActive && child.Trigger == "" && ctx.Err() == nil && child.BlockedStatus != "" {
				s.ui.Skipped(child.BlockedStatus, child.BlockedReason)
			}
			a.traceJournal("session", "exited", sessionEmail, "", firstString(child.BlockedStatus, "ended"), attempt, attemptLifetime.Milliseconds(), map[string]any{
				"completed_turns": child.CompletedTurns,
				"trigger":         child.Trigger,
				"blocked_reason":  child.BlockedReason,
				"cancelled":       ctx.Err() != nil,
			})
			a.reconcileActiveSession(context.Background())
			exitCode := a.finishRunExit(ctx, s.command, s.opts, child.WaitErr)
			if paneTracker != nil && exitCode == 0 && ctx.Err() == nil && child.WaitErr == nil {
				paneTracker.MarkCleanExit()
			}
			return exitCode
		}
		pendingFallback.clear()
		next, code, relaunch := a.recoverRunNowWithContext(ctx, s, child, history, authMismatches, sessionEmail, sessionLogPath, currentArgs, attempt, launchTime, lastWasOneShotFallback)
		lastWasOneShotFallback = false
		if !relaunch {
			return code
		}
		currentArgs, history, authMismatches, pendingFallback = next.Args, next.History, next.AuthMismatches, next.ResumeFallback
		s.nextCrossAccount = next.CrossAccountPeer
	}
}

// prepareSessionLog picks the agy log file the supervisor watches for this
// launch, adding --log-file when the user did not pass one. created reports a
// file agy-swap made and should remove if agy never wrote to it.
func (a *Application) prepareSessionLog(s *runNowSession, args []string, attempt int, launchTime time.Time) (childArgs []string, logPath string, created bool) {
	childArgs = append([]string(nil), args...)
	if !s.isAgyTarget {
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
		adopted.AuthMismatches = authMismatches
		return adopted, 0, true
	}
	if actual := normalizeEmail(a.credentials.StoredActiveEmail()); actual != "" &&
		strings.EqualFold(actual, normalizeEmail(conflicting)) &&
		isManualSwitchActiveOnDisk(a.loadAutoSwapState(), actual) {
		s.ui.Skipped("manual_switch_pause", fmt.Sprintf("disk account %s was manually selected and is not usable; pausing without overwriting disk", actual))
		return stop()
	}
	if hasLiveLoginInProgress(a.paths) {
		s.ui.Skipped("halted", fmt.Sprintf("session authenticated as %s while account login is in progress; skipping token overwrite", conflicting))
		return stop()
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
	applied := a.applySessionWithoutReloadGuarded(ctx, tok, expected)
	if !applied {
		s.ui.Skipped("halted", fmt.Sprintf("session authenticated as %s and could not restore token for %s", conflicting, expected))
		return stop()
	}
	a.emitRuntimeNotice(s, runToneWarn, fmt.Sprintf("session authenticated as %s instead of %s; restored %s (%d/%d)", conflicting, expected, expected, authMismatches+1, maxAuthMismatchRelaunches), "")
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
	return a.recoverRunNowWithContext(ctx, s, child, prev, authMismatches, sessionEmail, sessionLogPath, currentArgs, 0, autoSwapNow(), false)
}

func (a *Application) recoverRunNowWithContext(ctx context.Context, s *runNowSession, child runChildOutcome, prev recoveryHistory, authMismatches int, sessionEmail, sessionLogPath string, currentArgs []string, attempt int, launchTime time.Time, lastWasOneShotFallback bool) (next runRecovery, code int, relaunch bool) {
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
	a.traceJournal("trigger", "recovery_start", sessionEmail, "", string(step), attempt, autoSwapNow().Sub(launchTime).Milliseconds(), map[string]any{
		"class":               string(class),
		"trigger":             child.Trigger,
		"family":              child.Family,
		"active_model_family": child.ActiveModelFamily,
		"model":               firstNonEmpty(child.Label, child.Model, child.ActiveModelLabel),
		"completed_turns":     child.CompletedTurns,
		"blocked_status":      child.BlockedStatus,
	})
	var convID string
	var skipHandoff bool
	if class == agyErrClassManualSwitch {
		convID = sessionOwnConversationID(sessionLogPath, currentArgs, a.paths.Home)
		skipHandoff = strings.TrimSpace(convID) == "" && child.CompletedTurns == 0
		a.logClickDebug(os.Getpid(), "supervisor", "manual_relaunch", "ok", "", map[string]any{
			"session_email":   sessionEmail,
			"target_email":    child.ManualTargetEmail,
			"own_conv_id":     convID,
			"skip_handoff":    skipHandoff,
			"completed_turns": child.CompletedTurns,
		})
	} else {
		convID = sessionConversationID(sessionLogPath, currentArgs, a.paths.Home, s.cwd)
	}
	seedCheckpoint, isProactive := "", false
	if step != recoveryHalt {
		convID, seedCheckpoint, isProactive = a.consumeProactiveCheckpoint(s, class, sessionEmail, convID)
	}
	bannerTrigger := child.Trigger
	bannerFamily := ""
	if class == agyErrClassQuota || class == agyErrClassRateLimit {
		bannerFamily = child.Family
	} else if isProactive && strings.TrimSpace(seedCheckpoint) == "" {
		bannerTrigger = proactiveLowQuotaTrigger
		bannerFamily = child.Family
	}
	s.ui.Start(bannerTrigger, bannerFamily)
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
	targetFamily := firstString(s.opts.Family, child.Family)
	need := autoSwapNeed{
		Family:            targetFamily,
		ActiveModelFamily: activeModelFamilyForChild(child, s.opts.RunArgs, s.activeModelOverride),
		Model:             firstNonEmpty(child.Label, child.Model, child.ActiveModelLabel),
		Class:             string(class),
		LockedFamily:      strings.TrimSpace(s.opts.Family) != "",
	}
	if attempt > 0 && step == recoverySwitch && class != agyErrClassProactive && class != agyErrClassManualSwitch {
		if !a.activeSessionMovedOffForProfile(ctx, s.settings, sessionEmail, s.opts.Profile, need) {
			if a.recordZeroProgressSwapForAccount(sessionEmail, child.CompletedTurns, autoSwapNow().Sub(launchTime), lastWasOneShotFallback) {
				st := a.loadAutoSwapState()
				s.ui.Skipped("circuit_open", firstString(st.CircuitReason, "consecutive zero-progress swaps"))
				return stop()
			}
		}
	}

	var briefCh <-chan handoffBriefMsg
	if !skipHandoff {
		briefCh = a.startRecoveryHandoffBrief(ctx, s, accounts, step, convID, sessionEmail, seedCheckpoint)
	}
	if step == recoveryRetry {
		// Upstream errors usually clear within seconds; give them that
		// before the same account starts the next request.
		autoSwapWaitSleep(ctx, recoveryRetryDelay)
		if ctx.Err() != nil {
			return stop()
		}
	}

	targetEmail, adopted, fallbackSwap, swapPaced := sessionEmail, false, false, false
	sameAccountModel := ""
	if step == recoverySwitch {
		var res recoverySwitchResult
		var next bool
		res, next = a.resolveRecoverySwitchBranch(ctx, s, accounts, child, class, sessionEmail, targetFamily, convID, briefCh, stop)
		if !next {
			return res.rec, res.code, res.relaunch
		}
		step, targetEmail, targetFamily = res.step, res.targetEmail, res.targetFamily
		adopted, fallbackSwap, swapPaced = res.adopted, res.fallbackSwap, res.swapPaced
		sameAccountModel = res.sameAccountModel
	}
	if freshAccs, reloadErr := a.store.Load(false); reloadErr == nil && freshAccs != nil {
		accounts = freshAccs
	}
	targetAcc := a.lookupRecoveryTargetAccount(accounts, targetEmail)
	return a.finishRecoveryRelaunch(ctx, s, accounts, recoveryRelaunchSpec{
		class:              class,
		step:               step,
		convID:             convID,
		sessionEmail:       sessionEmail,
		targetEmail:        targetEmail,
		targetFamily:       targetFamily,
		targetAccount:      targetAcc,
		sameAccountModel:   sameAccountModel,
		activeModelLabel:   firstString(child.ActiveModelLabel, child.Label),
		activeModelSlug:    child.ActiveModelSlug,
		activeModelChanged: child.ActiveModelChanged,
		adopted:            adopted,
		fallback:           fallbackSwap,
		forceClean:         isProactive,
		skipHandoff:        skipHandoff,
		hasSeedCP:          strings.TrimSpace(seedCheckpoint) != "",
		swapPaced:          swapPaced,
		swapStart:          swapStart,
	}, briefCh), 0, true
}

func (a *Application) canResumeProactiveAccount(ctx context.Context, email string) bool {
	if a == nil || a.store == nil || strings.TrimSpace(email) == "" {
		return false
	}
	accs, err := a.store.Load(false)
	if err != nil || accs == nil {
		return false
	}
	acc, ok := accs.Get(email)
	if !ok || acc == nil || accountIsSuspended(acc) || accountTokenReauthRequired(acc) {
		return false
	}
	if _, inelig := accountEligibility(acc); inelig {
		return false
	}
	if a.credentials != nil {
		diskActive := a.activeEmail(ctx, accs, a.credentials.Current(ctx))
		if diskActive != "" && !strings.EqualFold(diskActive, email) {
			if isManualSwitchActiveOnDisk(a.loadAutoSwapState(), diskActive) || hasLiveLoginInProgress(a.paths) {
				return false
			}
			tok, tokErr := a.accountToken(ctx, acc)
			if tokErr != nil || strings.TrimSpace(tok) == "" || !a.applySessionWithoutReloadGuarded(ctx, tok, email) {
				return false
			}
		}
	}
	return true
}

type recoverySwitchResult struct {
	step             recoveryStep
	targetEmail      string
	targetFamily     string
	sameAccountModel string
	adopted          bool
	fallbackSwap     bool
	swapPaced        bool
	rec              runRecovery
	code             int
	relaunch         bool
}

func (a *Application) resolveRecoverySwitchBranch(
	ctx context.Context,
	s *runNowSession,
	accounts *Accounts,
	child runChildOutcome,
	class agyErrorClass,
	sessionEmail, targetFamily, convID string,
	briefCh <-chan handoffBriefMsg,
	stop func() (runRecovery, int, bool),
) (recoverySwitchResult, bool) {
	if class == agyErrClassManualSwitch {
		outcome, ok := a.executeManualRecoverySwitch(ctx, s, accounts, child, sessionEmail)
		if !ok {
			if ctx.Err() != nil {
				rec, code, rel := stop()
				return recoverySwitchResult{rec: rec, code: code, relaunch: rel}, false
			}
			return recoverySwitchResult{step: recoveryRetry, targetEmail: sessionEmail, targetFamily: targetFamily}, true
		}
		s.lastSwapEpoch = a.resolveSharedSwapEpoch(autoSwapNow())
		return recoverySwitchResult{step: recoverySwitch, targetEmail: outcome.TargetEmail, targetFamily: targetFamily}, true
	}

	outcome, ok := a.executeRecoverySwitch(ctx, s, child, sessionEmail, targetFamily, convID)
	if ok {
		res := recoverySwitchResult{
			step:         recoverySwitch,
			targetEmail:  outcome.TargetEmail,
			targetFamily: targetFamily,
			adopted:      outcome.Adopted,
			fallbackSwap: outcome.Fallback,
			swapPaced:    outcome.paced,
		}
		if outcome.SameAccountModel {
			res.sameAccountModel = outcome.TargetModel
			res.targetFamily = firstString(outcome.TargetFamily, targetFamily)
		} else {
			s.lastSwapEpoch = a.resolveSharedSwapEpoch(autoSwapNow())
		}
		return res, true
	}

	if ctx.Err() != nil {
		rec, code, rel := stop()
		return recoverySwitchResult{rec: rec, code: code, relaunch: rel}, false
	}
	if outcome.Status == compactBeforeSwapStatus {
		// The user chose to swap at the prompt that runs before
		// /compact: resume here, compact, then swap without asking again.
		a.emitRuntimeNotice(s, runToneInfo, fmt.Sprintf("compacting on %s before swapping to a backup account...", sessionEmail), "")
		s.compactor.armCompactBeforeSwap(sessionEmail)
		return recoverySwitchResult{step: recoveryRetry, targetEmail: sessionEmail, targetFamily: targetFamily}, true
	}
	if class == agyErrClassProactive && !oneOf(outcome.Status, "circuit_open", "manual_switch_pause", "same_account_stopped") &&
		sessionEmail != "" && strings.TrimSpace(convID) != "" && a.canResumeProactiveAccount(ctx, sessionEmail) {
		a.emitRuntimeNotice(s, runToneWarn, fmt.Sprintf("no backup ready after compact (%s); resuming %s...", firstString(outcome.Reason, outcome.Status), sessionEmail), "")
		return recoverySwitchResult{step: recoveryRetry, targetEmail: sessionEmail, targetFamily: targetFamily}, true
	}
	a.reportSkippedRecoveryOutcome(s, outcome, briefCh)
	if outcome.Status == "same_account_stopped" {
		if _, exit, _ := stop(); exit != 0 {
			return recoverySwitchResult{code: exit}, false
		}
		return recoverySwitchResult{code: 1}, false
	}
	rec, code, rel := stop()
	return recoverySwitchResult{rec: rec, code: code, relaunch: rel}, false
}

// compactBeforeSwapStatus asks recovery to resume on the session account so the
// deferred /compact runs before the swap the user chose.
const compactBeforeSwapStatus = "compact_before_swap"

func (a *Application) executeRecoverySwitch(ctx context.Context, s *runNowSession, child runChildOutcome, sessionEmail, targetFamily, convID string) (autoSwapOutcome, bool) {
	need := autoSwapNeed{
		Family:            targetFamily,
		ActiveModelFamily: activeModelFamilyForChild(child, s.opts.RunArgs, s.activeModelOverride),
		Model:             firstNonEmpty(child.Label, child.Model, child.ActiveModelLabel),
		Class:             string(child.Class),
		LockedFamily:      strings.TrimSpace(s.opts.Family) != "",
	}
	record429 := func(outcome autoSwapOutcome, cancelled bool) {
		if child.Class != agyErrClassQuota && child.Class != agyErrClassRateLimit {
			return
		}
		if outcome.Swapped && !outcome.SameAccountModel {
			a.applyRecovery429Cooldown(s, child, sessionEmail)
			return
		}
		if !cancelled && !oneOf(outcome.Status, "circuit_open", "manual_switch_pause", "hourly_budget_exceeded", "daily_budget_exceeded", "dwell_wait", "cancelled", "error") {
			a.applyRecovery429Cooldown(s, child, sessionEmail)
		}
	}
	// A proactive attempt may have skipped /compact only to ask first; once
	// the user has answered "swap", the follow-up attempt must not ask again.
	// Both marks are consumed on every switch so a reactive error that lands
	// before the deferred /compact cannot leave them armed for later attempts.
	promptAnswered, compactDeferred := false, false
	if s.compactor != nil {
		armed := s.compactor.takeCompactBeforeSwap(sessionEmail)
		deferred := s.compactor.takeCompactDeferred(sessionEmail)
		if child.Class == agyErrClassProactive {
			promptAnswered, compactDeferred = armed, deferred
		}
	}
	var offered sameAccountModelChoice
	if !promptAnswered && a.shouldCheckSameAccountSwitchBeforeSwap(ctx, s, sessionEmail, need) {
		ch, resolved, cancelled := a.resolveSameAccountModelSwitchInteractive(ctx, s, sessionEmail, need)
		if cancelled {
			return autoSwapOutcome{Status: "cancelled", Reason: "cancelled at same-account model prompt"}, false
		}
		offered = ch
		if resolved {
			switch ch.Action {
			case "switch_model":
				// The prompt may have waited a while; re-check the circuit
				// breaker and disk ownership before relaunching on this account.
				if a.shouldCheckSameAccountSwitchBeforeSwap(ctx, s, sessionEmail, need) {
					out := sameAccountSwitchOutcome(sessionEmail, ch.ModelID, ch.Family)
					record429(out, false)
					return out, true
				}
				a.emitRuntimeNotice(s, runToneWarn, fmt.Sprintf("%s no longer owns the active sign-in; checking backup accounts instead of switching model.", sessionEmail), "")
				offered = sameAccountModelChoice{}
			case "stop":
				return autoSwapOutcome{Status: "same_account_stopped", Reason: "stopped at same-account model switch prompt"}, false
			}
		}
		if offered.Action == "swap_account" && compactDeferred && strings.TrimSpace(convID) != "" &&
			ctx.Err() == nil && a.canResumeProactiveAccount(ctx, sessionEmail) {
			return autoSwapOutcome{Status: compactBeforeSwapStatus, Reason: "compacting on the session account before swapping"}, false
		}
	}
	outcome, cancelled := a.awaitAutoSwapTarget(ctx, s, sessionEmail, need)
	if cancelled {
		return outcome, false
	}
	if !outcome.Swapped {
		if offered.FallbackModelID != "" && ctx.Err() == nil &&
			!oneOf(outcome.Status, "circuit_open", "manual_switch_pause", "cancelled") &&
			a.shouldCheckSameAccountSwitchBeforeSwap(ctx, s, sessionEmail, need) {
			a.emitRuntimeNotice(s, runToneInfo, fmt.Sprintf("no backup account ready (%s); switching %s to %s.",
				firstString(outcome.Reason, outcome.Status), sessionEmail, offered.FallbackModelID), "")
			out := sameAccountSwitchOutcome(sessionEmail, offered.FallbackModelID, offered.FallbackFamily)
			record429(out, false)
			return out, true
		}
		record429(outcome, false)
		if offered.Action == "swap_account" {
			outcome.preserveBrief = true
		}
		return outcome, false
	}
	record429(outcome, false)
	return outcome, true
}

func sameAccountSwitchOutcome(email, modelID, family string) autoSwapOutcome {
	return autoSwapOutcome{
		Swapped:          true,
		SameAccountModel: true,
		TargetEmail:      email,
		TargetModel:      modelID,
		TargetFamily:     family,
		Status:           "same_account_model_switched",
	}
}

func (a *Application) shouldCheckSameAccountSwitchBeforeSwap(ctx context.Context, s *runNowSession, sessionEmail string, need autoSwapNeed) bool {
	if a == nil || s == nil || strings.TrimSpace(sessionEmail) == "" {
		return false
	}
	if !oneOf(need.Class, "", string(agyErrClassQuota), string(agyErrClassRateLimit), string(agyErrClassProactive), string(agyErrClassModelUnavailable)) {
		return false
	}
	if !sameAccountPolicyAllowsCrossPool(s.settings.AutoSwap, s.interactiveTTY, need.LockedFamily) {
		return false
	}
	if a.loadAutoSwapState().CircuitOpen {
		return false
	}
	if a.credentials != nil && a.store != nil {
		accs, err := a.store.Load(false)
		if err != nil || accs == nil {
			return false
		}
		return a.sameAccountOwnsDisk(ctx, accs, sessionEmail)
	}
	return true
}

func (a *Application) startRecoveryHandoffBrief(ctx context.Context, s *runNowSession, accounts *Accounts, step recoveryStep, convID, sessionEmail, seedCheckpoint string) <-chan handoffBriefMsg {
	existingOwner := a.conversationOwner(convID)
	sameAccountResume := (step == recoveryRetry || step == recoveryRefresh) &&
		strings.TrimSpace(convID) != "" &&
		sessionEmail != "" &&
		(existingOwner == "" || strings.EqualFold(existingOwner, sessionEmail))
	if sameAccountResume {
		return nil
	}
	redactionSet := a.buildHandoffRedactionSet(accounts, convID, sessionEmail)
	speculativePaid := a.hasConfirmedPaidBackup(accounts, sessionEmail)
	return a.startHandoffBriefWithSet(ctx, s, convID, seedCheckpoint, redactionSet, speculativePaid)
}

func (a *Application) buildHandoffRedactionSet(accounts *Accounts, convID string, extraEmails ...string) HandoffRedactionSet {
	emails := a.handoffRedactEmails(accounts, extraEmails...)
	var uuids []string
	if id := strings.TrimSpace(convID); id != "" {
		uuids = append(uuids, id)
	}
	var literals []string
	seenLit := map[string]bool{}
	addLit := func(raw string) {
		v := strings.TrimSpace(raw)
		if len(v) < minRedactionLiteralLen || seenLit[v] {
			return
		}
		seenLit[v] = true
		literals = append(literals, v)
	}
	if accounts == nil && a != nil && a.store != nil {
		if loaded, err := a.store.Load(false); err == nil {
			accounts = loaded
		}
	}
	if accounts != nil {
		for _, email := range accounts.Order {
			acc := accounts.ByEmail[email]
			if acc == nil {
				continue
			}
			addLit(getString(acc, "installation_id"))
			addLit(getString(acc, "installation_uuid"))
			addLit(getString(acc, "project_id"))
			if pc := firstNonNilMap(getMap(acc["cloud_project_cache"]), getMap(acc["project_cache"])); pc != nil {
				addLit(getString(pc, "project_id"))
				addLit(getString(pc, "cloudaicompanionProject"))
			}
		}
	}
	return HandoffRedactionSet{
		UUIDs:    uuids,
		Emails:   emails,
		Literals: literals,
	}
}

func firstNonNilMap(maps ...map[string]any) map[string]any {
	for _, m := range maps {
		if m != nil {
			return m
		}
	}
	return nil
}

func (a *Application) hasConfirmedPaidBackup(accounts *Accounts, excludeEmail string) bool {
	if accounts == nil {
		return false
	}
	for _, email := range accounts.Order {
		if excludeEmail != "" && strings.EqualFold(email, excludeEmail) {
			continue
		}
		if isConfirmedPaidAccount(accounts.ByEmail[email]) {
			return true
		}
	}
	return false
}

func (a *Application) applyRecovery429Cooldown(s *runNowSession, child runChildOutcome, sessionEmail string) {
	// Best effort: a failed write only means the account may be picked again sooner.
	fallback := time.Duration(s.settings.AutoSwap.AccountCooldownAfter429Seconds) * time.Second
	resetIn := child.ResetIn
	coolFamily := firstString(child.Family, activeModelFamilyForChild(child, s.opts.RunArgs, s.activeModelOverride))
	_ = a.cool429AccountWithResetAt(sessionEmail, coolFamily, firstNonEmpty(child.Label, child.Model, child.ActiveModelLabel), fallback, resetIn, child.ExitedAt)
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
	if outcome.preserveBrief || oneOf(outcome.Status, "model_mismatch", "same_account_stopped") {
		if file, _ := a.collectHandoffBrief(s, "clean-summary", false, briefCh); file != "" {
			a.emitRuntimeNotice(s, runToneInfo, "preserved handoff brief", file)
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
	sameAccountModel   string
	activeModelLabel   string
	activeModelSlug    string
	activeModelChanged bool
	adopted            bool
	fallback           bool
	forceClean         bool
	skipHandoff        bool
	hasSeedCP          bool
	swapPaced          bool
	swapStart          time.Time
}

func (a *Application) finishRecoveryRelaunch(ctx context.Context, s *runNowSession, accounts *Accounts, spec recoveryRelaunchSpec, briefCh <-chan handoffBriefMsg) runRecovery {
	if spec.skipHandoff {
		tierLabel, remPct, remKnown := a.targetQuotaSummary(spec.targetEmail, spec.targetFamily)
		baseArgs := append([]string(nil), s.opts.RunArgs...)
		modelOverride, stripOrig := resolveRelaunchModelOverride(s, spec)
		s.activeModelOverride = modelOverride
		if modelOverride != "" {
			baseArgs = withModelFlag(baseArgs, modelOverride)
		} else if stripOrig {
			baseArgs = stripModelFlag(baseArgs)
		}
		s.ui.Switched("switched", spec.targetEmail, tierLabel, remPct, remKnown, time.Since(spec.swapStart), handoffBriefResult{}, "clean-switch")
		return runRecovery{
			Args:    baseArgs,
			History: recoveryHistory{Class: spec.class, At: autoSwapNow(), Step: spec.step},
		}
	}
	owner := a.recordConversationOwner(spec.convID, spec.sessionEmail, autoSwapNow())
	if owner == "" && (spec.step == recoveryRetry || spec.step == recoveryRefresh || spec.sameAccountModel != "") && spec.sessionEmail != "" && strings.EqualFold(spec.sessionEmail, spec.targetEmail) {
		owner = spec.sessionEmail
	}
	sameAccount := owner != "" && spec.targetEmail != "" && strings.EqualFold(owner, spec.targetEmail)
	handoffMode := a.resolveSessionRelaunchHandoffMode(
		accounts,
		s.handoffMode,
		owner,
		spec.targetEmail,
		spec.convID,
		s.settings.AutoSwap.AllowCrossAccountResume,
	)
	if handoffMode == "resume" && a.credentials != nil && spec.targetEmail != "" {
		if diskActive := a.activeEmail(ctx, accounts, a.credentials.Current(ctx)); diskActive != "" && !strings.EqualFold(diskActive, spec.targetEmail) {
			handoffMode = "clean-summary"
		}
	}
	if !sameAccount && s.handoffMode == "resume" && s.settings.AutoSwap.AllowCrossAccountResume && handoffMode == "clean-summary" && a.Err != nil {
		switch {
		case hasSwarmOrSubagents(a.paths.Home, spec.convID):
			a.emitRuntimeNotice(s, runToneWarn, fmt.Sprintf("active swarm/subagent state detected; forcing 2-tier clean-summary handoff for cross-account switch to %s", spec.targetEmail), "")
		case a.isAccountFreeTier(spec.targetEmail):
			a.emitRuntimeNotice(s, runToneWarn, fmt.Sprintf("target %s is Free-tier; falling back from cross-account --resume to 2-tier clean-summary handoff", spec.targetEmail), "")
		default:
			a.emitRuntimeNotice(s, runToneWarn, fmt.Sprintf("source or target %s is not a confirmed paid account; falling back from cross-account --resume to 2-tier clean-summary handoff", spec.targetEmail), "")
		}
	}
	crossAccount := handoffMode == "resume" && !sameAccount
	if crossAccount && s.compactor != nil {
		// Defense-in-depth: never run /compact on Account B when resuming Account A's trajectory.
		s.compactor.markAttempted(spec.targetEmail)
		s.compactor.markAttemptedForNextAttempt(spec.targetEmail)
	}
	targetConfirmedPaid := isConfirmedPaidAccount(spec.targetAccount)
	if !targetConfirmedPaid && spec.targetAccount == nil {
		targetConfirmedPaid = a.isAccountConfirmedPaid(spec.targetEmail)
	}

	handoffFile, briefRes, orchHints := a.collectHandoffBriefFull(s, handoffMode, crossAccount, targetConfirmedPaid, spec.targetEmail, briefCh)
	var reviveHints sessionResumeReviveHints
	if handoffMode == "resume" && sameAccount && strings.TrimSpace(spec.convID) != "" {
		detected := DetectSessionOrchestrationHints(a.paths.Home, spec.convID, s.cwd)
		reviveHints = toSessionResumeReviveHints(detected)
		if briefCh == nil {
			scan := newHandoffTranscriptScan(s.cwd)
			scan.readTranscript(a.paths.Home, spec.convID)
			updateModeStateFromScan(&s.modeState, scan)
			if scan.planModeExplicit {
				s.modeState.PlanModeActive = scan.planModeActive
			}
			briefRes.ActiveWork = detectTranscriptActiveWork(
				a.paths.Home,
				spec.convID,
				s.cwd,
				extractInitialPromptFromArgs(s.opts.RunArgs),
			) || detected.SwarmActive || detected.AliveSubagents > 0 || detected.InterruptedTasks > 0 ||
				(s.chain != nil && s.chain.HasUnattendedMode())
		} else if detected.SwarmActive || detected.AliveSubagents > 0 || detected.InterruptedTasks > 0 {
			briefRes.ActiveWork = true
		}
	} else if handoffMode == "resume" && briefCh == nil && strings.TrimSpace(spec.convID) != "" {
		briefRes.ActiveWork = detectTranscriptActiveWork(
			a.paths.Home,
			spec.convID,
			s.cwd,
			extractInitialPromptFromArgs(s.opts.RunArgs),
		)
	}

	slashPrefix := ""
	if handoffMode == "clean-summary" {
		slashPrefix = selectRelaunchSlashPrefix(s.modeState, len(orchHints.UnfinishedWorkers), briefRes.ActiveWork, targetConfirmedPaid)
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
	case sameAccount && spec.sameAccountModel != "":
		switchMode = "model_switched"
	case sameAccount && spec.step == recoverySwitch:
		switchMode = "retried"
	}
	uiHandoffMode := handoffMode
	if handoffMode == "clean-summary" && spec.forceClean && (spec.hasSeedCP || strings.Contains(briefRes.Markdown, "## Checkpoint Digest")) {
		uiHandoffMode = "clean+checkpoint"
	}
	uiDetail := tierLabel
	if spec.sameAccountModel != "" {
		uiDetail = spec.sameAccountModel
	}
	s.ui.Switched(switchMode, spec.targetEmail, uiDetail, remPct, remKnown, time.Since(spec.swapStart), briefRes, uiHandoffMode)

	args, resumeFallback := buildRelaunchArgsAndFallbackWithHints(s, spec, handoffMode, handoffFile, briefRes, s.modeState, slashPrefix, reviveHints)
	return runRecovery{
		Args:             args,
		History:          recoveryHistory{Class: spec.class, At: autoSwapNow(), Step: spec.step},
		ResumeFallback:   resumeFallback,
		CrossAccountPeer: !sameAccount && spec.adopted,
	}
}

// resolveSharedSwapEpoch derives a shared cross-process swap epoch from
// runtime-state.json's LastSwapAt when recent (within bootGateBurstWindow) so
// concurrent follower peers share one SwapEpoch and advance BootSeq cleanly.
func (a *Application) resolveSharedSwapEpoch(now time.Time) int64 {
	if now.IsZero() {
		now = autoSwapNow()
	}
	if a != nil && a.store != nil {
		if st := a.loadAutoSwapState(); strings.TrimSpace(st.LastSwapAt) != "" {
			if lastAt, err := parseUTC(st.LastSwapAt); err == nil && !lastAt.IsZero() {
				if age := now.Sub(lastAt); age >= -5*time.Second && age <= bootGateBurstWindow {
					return lastAt.UTC().UnixNano()
				}
			}
		}
	}
	return now.UTC().UnixNano()
}

// sessionOwnConversationID returns only the conversation belonging to this
// session's log or explicit args, never picking an unrelated cwd chat.
func sessionOwnConversationID(logPath string, args []string, home string) string {
	if id, fromUserMsg := extractConversationIDFromLogWithSource(logPath); id != "" {
		if !fromUserMsg {
			if explicit := extractConversationArg(args); explicit != "" && !strings.EqualFold(explicit, id) && isChildConversationOf(home, explicit, id) {
				return explicit
			}
		}
		return id
	}
	return extractConversationArg(args)
}

// sessionConversationID finds the conversation the stopped session was in:
// from its log, from the launch arguments, or the latest one for cwd.
func sessionConversationID(logPath string, args []string, home, cwd string) string {
	if id, fromUserMsg := extractConversationIDFromLogWithSource(logPath); id != "" {
		if !fromUserMsg {
			if fallback := firstString(extractConversationArg(args), findLatestConversationID(home, cwd)); fallback != "" && !strings.EqualFold(fallback, id) && isChildConversationOf(home, fallback, id) {
				return fallback
			}
		}
		return id
	}
	if id := extractConversationArg(args); id != "" {
		return id
	}
	return findLatestConversationID(home, cwd)
}

type handoffBriefMsg struct {
	res             handoffBriefResult
	err             error
	modeState       handoffModeState
	orch            SessionOrchestrationResult
	redactionSet    HandoffRedactionSet
	scan            *handoffTranscriptScan
	opts            handoffBriefOptions
	extra           handoffBriefExtra
	convID          string
	speculativePaid bool
}

func cloneHandoffChainSnapshot(c *HandoffChain) *HandoffChain {
	if c == nil {
		return nil
	}
	cp := *c
	cp.GoalAnchor.ModeState = c.GoalAnchor.ModeState.clone()
	cp.GoalAnchor.Refinements = append([]string(nil), c.GoalAnchor.Refinements...)
	cp.GoalAnchor.QADecisions = append([]handoffQAPair(nil), c.GoalAnchor.QADecisions...)
	cp.FailedApproaches = append([]string(nil), c.FailedApproaches...)
	cp.TouchedFiles = append([]string(nil), c.TouchedFiles...)
	cp.ReferencedBriefs = append([]string(nil), c.ReferencedBriefs...)
	cp.ReferencedMedia = append([]string(nil), c.ReferencedMedia...)
	return &cp
}

func hasPaidOnlySlashModes(st handoffModeState) bool {
	for _, m := range st.ActiveSlashModes {
		if isPaidOnlySlashMode(m) {
			return true
		}
	}
	return false
}

// startHandoffBriefWithSet builds the 2-Tier clean-summary handoff in the
// background while the swap runs (including under opt-in cross-account resume
// so the 1-shot clean fallback ladder has 0ms latency).
func (a *Application) startHandoffBriefWithSet(ctx context.Context, s *runNowSession, convID, seedCheckpoint string, baseSet HandoffRedactionSet, speculativePaid bool) <-chan handoffBriefMsg {
	ch := make(chan handoffBriefMsg, 1)
	if ctx != nil && ctx.Err() != nil {
		ch <- handoffBriefMsg{err: ctx.Err(), convID: convID, speculativePaid: speculativePaid}
		return ch
	}
	budget := s.settings.AutoSwap.HandoffMaxBytes
	if budget <= 0 {
		budget = defaultHandoffMaxBytes
	}
	opts := handoffBriefOptions{
		MaxBytes:        budget,
		ContextMaxBytes: defaultHandoffContextMaxBytes,
		SeedCheckpoint:  seedCheckpoint,
		FallbackPrompt:  extractInitialPromptFromArgs(s.opts.RunArgs),
		RedactEmails:    append([]string(nil), baseSet.Emails...),
	}
	origArgs := append([]string(nil), s.opts.RunArgs...)
	modeSnapshot := s.modeState.clone()
	chainSnapshot := cloneHandoffChainSnapshot(s.chain)
	go func(home, cwd string) {
		if ctx != nil && ctx.Err() != nil {
			ch <- handoffBriefMsg{err: ctx.Err(), convID: convID, speculativePaid: speculativePaid}
			return
		}
		redactionSet := baseSet.Merge(HandoffRedactionSet{})
		var orch SessionOrchestrationResult
		if strings.TrimSpace(convID) != "" {
			orch = HarvestSessionOrchestration(home, convID, cwd, "", &redactionSet)
		}
		scan := newHandoffTranscriptScan(cwd)
		scan.readTranscript(home, convID)
		updateModeStateFromScan(&modeSnapshot, scan)
		if scan.planModeExplicit {
			modeSnapshot.PlanModeActive = scan.planModeActive
		}
		if orch.Hints.SwarmActive {
			modeSnapshot.addSlashMode("/swarm")
		}
		if chainSnapshot != nil {
			applyHandoffChainUpdate(chainSnapshot, HandoffChainUpdate{
				Scan:           scan,
				FallbackPrompt: opts.FallbackPrompt,
				OrigArgs:       origArgs,
				ModeState:      &modeSnapshot,
				IncrementGen:   true,
				Status:         "active",
			}, redactionSet)
		}
		extra := handoffBriefExtra{
			ForceActiveWork:     orch.Active || orch.Hints.SwarmActive || orch.Hints.AliveSubagents > 0 || orch.Hints.InterruptedTasks > 0,
			RedactionSet:        redactionSet,
			Chain:               chainSnapshot,
			PreScanned:          scan,
			OrchestrationTier1:  orch.Tier1Markdown,
			OrchestrationTier2:  orch.Tier2Markdown,
			ExtraStagedFiles:    orch.StagedPatches,
			TargetConfirmedPaid: speculativePaid,
			UnfinishedWorkers:   len(orch.Hints.UnfinishedWorkers),
		}
		if ctx != nil && ctx.Err() != nil {
			ch <- handoffBriefMsg{err: ctx.Err(), convID: convID, speculativePaid: speculativePaid}
			return
		}
		res, err := buildCleanHandoffBriefWithChain(home, convID, cwd, opts, extra)
		ch <- handoffBriefMsg{
			res:             res,
			err:             err,
			modeState:       modeSnapshot,
			orch:            orch,
			redactionSet:    redactionSet,
			scan:            scan,
			opts:            opts,
			extra:           extra,
			convID:          convID,
			speculativePaid: speculativePaid,
		}
	}(a.paths.Home, s.cwd)
	return ch
}

// collectHandoffBrief waits for the 2-Tier brief and writes both Tier-1 and
// Tier-2 (-context.md) with mode 0600. On cross-account resume it also writes
// the pre-built brief so the 1-shot clean fallback can relaunch in 0ms.
func (a *Application) collectHandoffBrief(s *runNowSession, handoffMode string, crossAccount bool, briefCh <-chan handoffBriefMsg) (file string, res handoffBriefResult) {
	file, res, _ = a.collectHandoffBriefFull(s, handoffMode, crossAccount, true, "", briefCh)
	return file, res
}

func (a *Application) collectHandoffBriefFull(s *runNowSession, handoffMode string, crossAccount, targetConfirmedPaid bool, targetEmail string, briefCh <-chan handoffBriefMsg) (file string, res handoffBriefResult, orchHints SessionOrchestrationHints) {
	if handoffMode == "resume" && crossAccount {
		a.emitRuntimeNotice(s, runToneWarn, "warning: --handoff=resume reuses conversation trajectory across accounts.", "")
	}
	if briefCh == nil {
		return "", handoffBriefResult{}, SessionOrchestrationHints{}
	}
	msg := <-briefCh
	if msg.err != nil {
		return "", handoffBriefResult{}, SessionOrchestrationHints{}
	}
	if !targetConfirmedPaid && msg.speculativePaid && hasPaidOnlySlashModes(msg.modeState) {
		prevStaged := append([]string(nil), msg.res.StagedFiles...)
		msg.extra.TargetConfirmedPaid = false
		if rebuilt, err := buildCleanHandoffBriefWithChain(a.paths.Home, msg.convID, s.cwd, msg.opts, msg.extra); err == nil {
			msg.res = rebuilt
			cleanupOrphanedSpeculativeStagingDirs(a.paths.Home, prevStaged, rebuilt.StagedFiles)
		}
	}
	s.modeState = msg.modeState.clone()
	written, ctxWritten, writeErr := writeHandoffBriefWithContextAndProtectedMedia(
		a.paths.Home,
		s.cwd,
		msg.res.Markdown,
		msg.res.ContextMarkdown,
		msg.redactionSet,
		msg.res.StagedFiles,
	)
	if writeErr == nil {
		file = written
	}
	if s.chain != nil {
		_ = UpdateHandoffChain(a.paths, s.chain, HandoffChainUpdate{
			Scan:           msg.scan,
			FallbackPrompt: msg.opts.FallbackPrompt,
			OrigArgs:       s.opts.RunArgs,
			ModeState:      &s.modeState,
			BriefPath:      file,
			ContextPath:    ctxWritten,
			StagedMedia:    msg.res.StagedFiles,
			IncrementGen:   true,
			Status:         "active",
		}, msg.redactionSet)
		_ = a.AppendEnduranceEvent(EnduranceEventHandoffChainStep, targetEmail, map[string]any{
			"generation":     s.chain.Generation,
			"handoff_mode":   handoffMode,
			"active_work":    msg.res.ActiveWork,
			"swarm_active":   msg.orch.Hints.SwarmActive,
			"staged_patches": len(msg.orch.StagedPatches),
		})
	}
	a.traceJournal("handoff", "built", targetEmail, file, handoffMode, 0, 0, map[string]any{
		"cross_account":  crossAccount,
		"active_work":    msg.res.ActiveWork,
		"swarm_active":   msg.orch.Hints.SwarmActive,
		"staged_patches": len(msg.orch.StagedPatches),
	})
	return file, msg.res, msg.orch.Hints
}

// directMediaStagingChild normalizes a staged file path under
// ~/.gemini/agy-swap/handoffs/media/<dir>/... up to its direct child directory
// (<root>/<dir>). It returns false for paths outside mediaRoot or files
// directly inside mediaRoot with no child directory component.
func directMediaStagingChild(path, mediaRoot, resolvedRoot string) (string, bool) {
	if strings.TrimSpace(path) == "" {
		return "", false
	}
	cleanP := filepath.Clean(path)
	sep := string(filepath.Separator)
	for _, root := range []string{mediaRoot, resolvedRoot} {
		if root == "" {
			continue
		}
		rel, err := filepath.Rel(root, cleanP)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+sep) {
			continue
		}
		top, rest, hasRest := strings.Cut(rel, sep)
		if !hasRest || rest == "" || top == "" || top == "." || top == ".." {
			return "", false
		}
		return filepath.Join(root, top), true
	}
	return "", false
}

// cleanupOrphanedSpeculativeStagingDirs removes staging directories created by
// a discarded speculative paid handoff build when a non-paid rebuild produces
// different staged media directories. Removal is strictly bounded to direct,
// non-symlink child directories under ~/.gemini/agy-swap/handoffs/media/, and
// normalizes nested paths (e.g. <dir>/patches/w.patch) to their direct child
// <dir> so shared directories are never deleted.
func cleanupOrphanedSpeculativeStagingDirs(home string, prevStaged, nextStaged []string) {
	home = strings.TrimSpace(home)
	if home == "" || len(prevStaged) == 0 {
		return
	}
	mediaRoot := filepath.Clean(filepath.Join(handoffBaseDir(home), handoffMediaDirName))
	if _, statErr := os.Stat(mediaRoot); statErr != nil {
		mediaRoot = filepath.Clean(filepath.Join(legacyHandoffBaseDir(home), handoffMediaDirName))
	}
	resolvedRoot, err := filepath.EvalSymlinks(mediaRoot)
	if err != nil {
		return
	}
	resolvedRoot = filepath.Clean(resolvedRoot)

	keepDirs := make(map[string]bool, len(nextStaged)*2)
	for _, p := range nextStaged {
		if child, ok := directMediaStagingChild(p, mediaRoot, resolvedRoot); ok {
			keepDirs[child] = true
			if resolved, rErr := filepath.EvalSymlinks(child); rErr == nil {
				keepDirs[filepath.Clean(resolved)] = true
			}
		}
		if dir := filepath.Dir(filepath.Clean(p)); dir != "" {
			if resolvedParent, rErr := filepath.EvalSymlinks(dir); rErr == nil {
				if child, ok := directMediaStagingChild(filepath.Join(resolvedParent, filepath.Base(p)), mediaRoot, resolvedRoot); ok {
					keepDirs[child] = true
				}
			}
		}
	}

	seen := map[string]bool{}
	for _, p := range prevStaged {
		childDir, ok := directMediaStagingChild(p, mediaRoot, resolvedRoot)
		if !ok || seen[childDir] || keepDirs[childDir] {
			continue
		}
		seen[childDir] = true
		info, lErr := os.Lstat(childDir)
		if lErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		resolvedDir, rErr := filepath.EvalSymlinks(childDir)
		if rErr != nil {
			continue
		}
		resolvedDir = filepath.Clean(resolvedDir)
		if keepDirs[resolvedDir] || resolvedDir == resolvedRoot || filepath.Dir(resolvedDir) != resolvedRoot {
			continue
		}
		_ = os.RemoveAll(childDir)
	}
}

// refreshSessionAccount refreshes email's sign-in and makes it active again
// without triggering an IDE reload. It reports whether the same account can
// carry on.
func (a *Application) refreshSessionAccount(ctx context.Context, accounts *Accounts, email string) bool {
	if email == "" || a.quota == nil {
		return false
	}
	if failures := a.quota.RefreshEmails(ctx, accounts, []string{email}); failures[email] != "" {
		if authInvalidationError(errors.New(failures[email])) {
			a.markAccountReauthRequired(email)
		}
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
	if a.credentials != nil {
		diskActive := a.activeEmail(ctx, reloaded, a.credentials.Current(ctx))
		if isManualSwitchActiveOnDisk(a.loadAutoSwapState(), diskActive) && !strings.EqualFold(diskActive, email) {
			return false
		}
	}
	return a.applySessionWithoutReloadGuarded(ctx, tok, email)
}

func (a *Application) applySessionWithoutReloadGuarded(ctx context.Context, tok, email string) bool {
	if a == nil || a.credentials == nil || strings.TrimSpace(tok) == "" || strings.TrimSpace(email) == "" {
		return false
	}
	if hasLiveLoginInProgress(a.paths) {
		return false
	}
	if lockPath := strings.TrimSpace(a.paths.SessionLock); lockPath != "" {
		if err := ensurePrivateDir(filepath.Dir(lockPath)); err != nil {
			return false
		}
		lock, err := acquireFileLock(lockPath)
		if err != nil {
			return false
		}
		defer func() { _ = lock.Close() }()
	}
	if hasLiveLoginInProgress(a.paths) {
		return false
	}
	installID, installUUID := a.resolveAccountIdentity(email)
	return a.credentials.applyUnlockedWithIdentity(ctx, tok, email, installID, installUUID, false)
}

func (a *Application) clearExpiredAuto429Limits(email, family string, now time.Time) {
	if a == nil || a.store == nil || strings.TrimSpace(email) == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	for attempt := 0; attempt < 2; attempt++ {
		accs, err := a.store.Load(false)
		if err != nil || accs == nil {
			return
		}
		acc, ok := accs.Get(email)
		if !ok || acc == nil {
			return
		}
		limits := getMap(acc["quota_limits"])
		if len(limits) == 0 {
			return
		}
		changed := false
		for key, raw := range limits {
			lim := getMap(raw)
			if lim == nil {
				continue
			}
			source := strings.ToLower(strings.TrimSpace(getString(lim, "source")))
			if source != "auto_429" {
				continue
			}
			limFam := strings.TrimSpace(getString(lim, "family"))
			if family != "" && limFam != "" && !familiesOverlap(acc, limFam, family) {
				continue
			}
			resetAt, parseErr := parseUTC(getString(lim, "reset_at"))
			if parseErr == nil && !resetAt.After(now) {
				delete(limits, key)
				changed = true
			}
		}
		if !changed {
			return
		}
		if len(limits) == 0 {
			delete(acc, "quota_limits")
		} else {
			acc["quota_limits"] = limits
		}
		accs.Set(email, acc)
		saveErr := a.store.Save(accs)
		if saveErr == nil || !errors.Is(saveErr, errStoreConflict) {
			return
		}
	}
}

var (
	autoSwapWakeSubPoll    = time.Second
	autoSwapHotWakeStagger = pidHotWakeJitter
)

// pidHotWakeJitter returns a deterministic 0-300ms per-PID wake stagger on hot
// pool-change wakes so concurrent waiting terminals elect one leader and peers
// adopt without colliding on disk or swap budgets.
func pidHotWakeJitter(pid int) time.Duration {
	if pid <= 0 {
		return 0
	}
	return time.Duration((pid*97+13)%301) * time.Millisecond
}

func (a *Application) newPoolChangeWatch() *MultiFileWatch {
	if a == nil {
		return nil
	}
	var paths []string
	add := func(p string) {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			paths = append(paths, trimmed)
		}
	}
	add(a.paths.Accounts)
	if a.store != nil {
		add(a.store.QuotaCachePath())
	}
	add(a.paths.RuntimeState)
	add(a.paths.Settings)
	add(a.paths.PoolWakePath())
	if len(paths) == 0 {
		return nil
	}
	w := NewMultiFileWatch(paths...)
	w.Changed() // prime baseline fingerprints
	return w
}

func (a *Application) newPoolStructuralWatch() *MultiFileWatch {
	if a == nil {
		return nil
	}
	var paths []string
	add := func(p string) {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			paths = append(paths, trimmed)
		}
	}
	add(a.paths.Accounts)
	add(a.paths.Settings)
	add(a.paths.PoolWakePath())
	if len(paths) == 0 {
		return nil
	}
	w := NewMultiFileWatch(paths...)
	w.Changed() // prime baseline fingerprints
	return w
}

// sleepOrWake sleeps up to d in bounded sub-poll steps (default 1s) using
// autoSwapWaitSleep so unit test mocks remain intact while real wait screens
// wake within <=1s of an account add or pool state change.
func sleepOrWake(ctx context.Context, d time.Duration, watch *MultiFileWatch) (elapsed time.Duration, woke bool) {
	if d <= 0 {
		return 0, watch != nil && watch.Changed()
	}
	stepCap := autoSwapWakeSubPoll
	if stepCap <= 0 {
		stepCap = time.Second
	}
	rem := d
	for rem > 0 {
		step := min(rem, stepCap)
		autoSwapWaitSleep(ctx, step)
		elapsed += step
		rem -= step
		if ctx.Err() != nil {
			return elapsed, false
		}
		if watch != nil && watch.Changed() {
			return elapsed, true
		}
	}
	return elapsed, false
}

func sameAccountResumeMinPct(cfg AutoSwapConfig) float64 {
	minPct := cfg.SwitchOutPct
	if minPct < 1 {
		minPct = 1
	}
	return float64(minPct)
}

func (a *Application) poolChangeRevealedViableCandidate(
	ctx context.Context,
	fallbackSettings AppSettings,
	sessionEmail, profileName string,
	need autoSwapNeed,
	structuralChange, allowFallbackPrompt bool,
	now time.Time,
	probedNoSnap map[string]bool,
) bool {
	if a == nil || a.store == nil {
		return false
	}
	if now.IsZero() {
		now = autoSwapNow()
	}
	settings := fallbackSettings
	if loaded, err := a.loadSettings(); err == nil {
		settings = loaded
	}
	if norm, err := normalizeSettings(settings); err == nil {
		settings = norm
	}
	cfg := settings.AutoSwap
	accs, err := a.store.Load(false)
	if err != nil || accs == nil {
		return false
	}
	if cfg.HaltOnTosViolation {
		for _, email := range accs.Order {
			if accountIsSuspended(accs.ByEmail[email]) {
				// Wake immediately so resolveOrAttemptAutoSwapFor trips CircuitOpen fail-closed.
				return true
			}
		}
	}

	allowed := map[string]bool{}
	hasProfileScope := false
	if profileName != "" && len(settings.Profiles) > 0 {
		if _, ok := settings.Profiles[profileName]; ok {
			hasProfileScope = true
			for _, e := range scopedEligibleEmails(accs, settings, profileName, "") {
				allowed[strings.ToLower(e)] = true
			}
		}
	}

	activeTierRank := -1
	if sessionEmail != "" {
		if activeAcc, ok := accs.Get(sessionEmail); ok && activeAcc != nil {
			activeTierRank = accountTierRank(activeAcc)
		}
	}
	switchIn := float64(cfg.SwitchInPct)
	if cfg.SwitchInPct <= 0 {
		switchIn = float64(defaultSettings().AutoSwap.SwitchInPct)
	}
	sameMinPct := sameAccountResumeMinPct(cfg)
	checkModel := need.checksModel(accs)
	requireConfirmedModel := checkModel && !allowFallbackPrompt && cfg.ModelPolicy != "allow-fallback"
	staleWindow := candidateStaleWindow(settings)

	for _, email := range accs.Order {
		acc := accs.ByEmail[email]
		if acc == nil || accountIsSuspended(acc) || accountTokenReauthRequired(acc) {
			continue
		}
		if _, inelig := accountEligibility(acc); inelig {
			continue
		}
		isSelf := sessionEmail != "" && strings.EqualFold(email, sessionEmail)
		if !isSelf && hasProfileScope && !allowed[strings.ToLower(email)] {
			continue
		}
		if !isSelf && accountIsProtected(acc) {
			continue
		}
		if cfg.ExcludeFreeTier && accountIsFreeTier(acc) {
			continue
		}
		_, hasSnap := quotaAge(acc, now)
		if !isSelf && cfg.TierPolicy == "same-tier-only" && activeTierRank >= 0 && accountTierRank(acc) != activeTierRank {
			if hasSnap || !structuralChange || resolveAccountTier(acc).Class != tierClassUnknown {
				continue
			}
		}
		if !hasSnap && structuralChange && !isSelf && a.quota != nil {
			normEmail := normalizeEmail(email)
			if probedNoSnap == nil || !probedNoSnap[normEmail] {
				if probedNoSnap != nil {
					probedNoSnap[normEmail] = true
				}
				refreshed, failure := a.refreshReactiveCandidateLocked(ctx, accs, email, checkModel, staleWindow, now)
				if cfg.HaltOnTosViolation && accountIsSuspended(refreshed) {
					return true
				}
				if failure != "" || refreshed == nil {
					continue
				}
				acc = refreshed
				if accountIsProtected(acc) || accountIsSuspended(acc) || accountTokenReauthRequired(acc) {
					continue
				}
				if _, ineligAfter := accountEligibility(acc); ineligAfter {
					continue
				}
				if cfg.ExcludeFreeTier && accountIsFreeTier(acc) {
					continue
				}
				if cfg.TierPolicy == "same-tier-only" && activeTierRank >= 0 && accountTierRank(acc) != activeTierRank {
					continue
				}
			}
		}
		if !isSelf && checkModel {
			match := accountModelMatch(acc, need.Model)
			if requireConfirmedModel {
				if match != modelMatchAvailable {
					continue
				}
			} else if !allowFallbackPrompt && (match == modelMatchDisabled || match == modelMatchAbsent) {
				if modelCatalogFresh(acc, now) {
					continue
				}
			}
		}
		if isSelf {
			if need.isCrossActiveFamilyFor(acc) {
				continue
			}
		} else if !accountHasDualFamilyHeadroom(acc, cfg, need, now) {
			continue
		}
		waitFamily := need.Family
		if isSelf {
			waitFamily = firstString(need.Family, need.ActiveModelFamily)
		}
		if wait, hasWait := accountCooldown(acc, now, waitFamily); hasWait && wait > 0 {
			continue
		}
		pct, known := accountFamilyRemainingPctAt(acc, waitFamily, now)
		if !known {
			continue
		}
		if isSelf {
			if pct > sameMinPct {
				return true
			}
			continue
		}
		if pct >= switchIn || (need.allowsLowWaterFallback() && pct > float64(cfg.SwitchOutPct)) {
			return true
		}
	}
	return false
}

// awaitAutoSwapTarget asks for a swap target and, while the guardrails say to
// wait (dwell, hourly/daily budget, pool reset), waits zero-HTTP up to
// MaxWaitSeconds using MultiFileWatch, waking early on peer switches, cache
// refreshes, newly added eligible accounts, or CircuitOpen, and probing under
// .reactive-guard-refresh.lock with bounded clock-skew retries and same-account
// post-reset resume.
func (a *Application) awaitAutoSwapTarget(ctx context.Context, s *runNowSession, sessionEmail string, need autoSwapNeed) (outcome autoSwapOutcome, cancelled bool) {
	defer func() {
		s.ui.ClearWait()
	}()
	restoreEcho := func() {}
	if s.interactiveTTY && a != nil && a.stdinTTY {
		restoreEcho = suppressStdinEcho(a.In)
	}
	defer restoreEcho()

	maxWait := s.settings.AutoSwap.MaxWaitSeconds
	if maxWait <= 0 {
		maxWait = defaultMaxWaitSeconds
	}
	outcome = a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
	stateFileWritten := false
	defer func() {
		if !stateFileWritten {
			return
		}
		if s.sessionStateOwned {
			chainID := ""
			if s.chain != nil {
				chainID = s.chain.ChainID
			}
			_ = UpdateSessionStateFields(a.paths, os.Getpid(), func(rec *SessionStateRecord) {
				rec.Account = firstString(outcome.TargetEmail, sessionEmail)
				rec.State = "active"
				rec.CWD = s.cwd
				rec.ChainID = chainID
				rec.WaitReason = ""
				rec.BlockedReason = ""
				rec.ResumeAt = ""
				rec.SupportsManualSwitch = true
				if rec.StartedAt == "" {
					rec.StartedAt = s.sessionStartedAt
				}
			})
		} else {
			_ = RemoveSessionStateFile(a.paths, os.Getpid())
		}
	}()
	userChoseModelWait := false
	probedNoSnap := map[string]bool{}
	cumulativeDwellWait := time.Duration(0)
	dwellWaitCap := time.Duration(maxWait) * time.Second
	for !outcome.Swapped {
		if !userChoseModelWait && outcome.Status == "model_mismatch" && s.interactiveTTY && s.settings.AutoSwap.ModelPolicy == "ask" && outcome.Mismatch != nil {
			next, enterWait, aborted := a.resolveModelMismatchInteractive(ctx, s, sessionEmail, need, outcome, maxWait)
			if aborted {
				s.ui.ClearWait()
				return next, true
			}
			outcome = next
			if outcome.Swapped || !enterWait {
				break
			}
			if outcome.Status == "model_mismatch" {
				userChoseModelWait = true
			}
		}
		if outcome.WaitSeconds <= 0 || outcome.WaitSeconds > maxWait ||
			!oneOf(outcome.Status, "dwell_wait", "hourly_budget_exceeded", "daily_budget_exceeded", "no_candidate", "all_exhausted_wait", "model_mismatch") {
			break
		}

		waitDur := time.Duration(outcome.WaitSeconds) * time.Second
		if outcome.Status == "dwell_wait" && dwellWaitCap > 0 {
			if cumulativeDwellWait >= dwellWaitCap {
				break
			}
			if remainingCap := dwellWaitCap - cumulativeDwellWait; waitDur > remainingCap {
				waitDur = remainingCap
			}
			cumulativeDwellWait += waitDur
		}
		if !outcome.ResetAt.IsZero() {
			wakeAt := wakeTimeWithJitter(outcome.ResetAt, firstString(outcome.RecoveryEmail, sessionEmail), os.Getpid())
			if jittered := wakeAt.Sub(autoSwapNow()); jittered > waitDur && jittered <= time.Duration(maxWait)*time.Second+90*time.Second {
				waitDur = jittered
			}
		}
		waitUntil := autoSwapNow().Add(waitDur)
		chainID := ""
		if s.chain != nil {
			chainID = s.chain.ChainID
		}
		startedAt := s.sessionStartedAt
		if startedAt == "" {
			startedAt = isoTime(autoSwapNow())
		}
		_ = UpdateSessionStateFields(a.paths, os.Getpid(), func(rec *SessionStateRecord) {
			rec.Account = sessionEmail
			rec.State = "waiting_reset"
			rec.CWD = s.cwd
			rec.ChainID = chainID
			rec.WaitReason = outcome.Status
			rec.BlockedReason = ""
			rec.ResumeAt = isoTime(waitUntil)
			rec.SupportsManualSwitch = true
			if rec.StartedAt == "" {
				rec.StartedAt = startedAt
			}
		})
		stateFileWritten = true
		_ = a.AppendEnduranceEvent(EnduranceEventWaitForReset, sessionEmail, map[string]any{
			"status":              outcome.Status,
			"wait_seconds":        int(waitDur.Seconds()),
			"recovery_email":      outcome.RecoveryEmail,
			"same_account_resume": outcome.SameAccountResume,
		})

		watch := a.newPoolChangeWatch()
		structWatch := a.newPoolStructuralWatch()
		isResetWait := oneOf(outcome.Status, "no_candidate", "all_exhausted_wait", "model_mismatch")
		isGateWait := oneOf(outcome.Status, "dwell_wait", "hourly_budget_exceeded", "daily_budget_exceeded")
		sliceCap := 5 * time.Second
		if s.interactiveTTY && s.ui != nil && !s.ui.reducedMotion {
			sliceCap = time.Second
		} else if !s.interactiveTTY && isResetWait && waitDur > 60*time.Second {
			sliceCap = 60 * time.Second
		}

		nextEmail := firstString(outcome.RecoveryEmail, sessionEmail)
		nextTier := ""
		if nextEmail != "" && a.store != nil {
			if accs, lErr := a.store.Load(false); lErr == nil && accs != nil {
				if acc, ok := accs.Get(nextEmail); ok {
					nextTier = accountTierDisplayLabel(acc)
				}
			}
		}
		meta := waitCardMeta{
			AccountEmail: nextEmail,
			AccountTier:  nextTier,
			ResumeAt:     waitUntil,
			Reason:       outcome.Reason,
		}

		remaining := waitUntil.Sub(autoSwapNow())
		adoptedEarly := false
		circuitTripped := false
		peerCacheReady := false
		for remaining > 0 && !adoptedEarly && !circuitTripped && !peerCacheReady {
			s.ui.UpdateWaitDetail(remaining, waitDur, outcome.Status, meta)
			slice := min(remaining, sliceCap)
			_, filesChanged := sleepOrWake(ctx, slice, watch)
			if ctx.Err() != nil {
				s.ui.ClearWait()
				return outcome, true
			}
			remaining = waitUntil.Sub(autoSwapNow())
			if filesChanged {
				if freshSettings, sErr := a.loadSettings(); sErr == nil {
					if norm, nErr := normalizeSettings(freshSettings); nErr == nil {
						s.settings = norm
					}
				}
				if st := a.loadAutoSwapState(); st.CircuitOpen {
					circuitTripped = true
					outcome = autoSwapOutcome{
						Status: "circuit_open",
						Reason: firstString(st.CircuitReason, "auto-swap circuit breaker opened while waiting"),
					}
					break
				}
			}
			if a.activeSessionMovedOffForProfile(ctx, s.settings, sessionEmail, s.opts.Profile, need) {
				adoptedEarly = true
				break
			}
			if isGateWait && filesChanged {
				if accs, loadErr := a.store.Load(false); loadErr == nil && accs != nil {
					st := a.loadAutoSwapState()
					if _, stopped, _ := autoSwapGateCheckWithOptions(s.settings.AutoSwap, accs, st, sessionEmail, need.Family, true, false, autoSwapNow()); !stopped {
						peerCacheReady = true
						break
					}
				}
			}
			if isResetWait && filesChanged {
				structuralChanged := structWatch != nil && structWatch.Changed()
				allowFB := !userChoseModelWait && s.settings.AutoSwap.ModelPolicy == "allow-fallback"
				if a.poolChangeRevealedViableCandidate(ctx, s.settings, sessionEmail, s.opts.Profile, need, structuralChanged, allowFB, autoSwapNow(), probedNoSnap) {
					peerCacheReady = true
					break
				}
			}
		}
		if circuitTripped {
			break
		}

		// When a peer terminal's cache refresh or account add woke us early,
		// apply a small deterministic per-PID stagger (0-300ms) so one leader
		// swaps while followers adopt, then immediately attempt resolution
		// without entering the 4-retry clock-skew backoff loop.
		if peerCacheReady {
			if autoSwapHotWakeStagger != nil {
				if stagger := autoSwapHotWakeStagger(os.Getpid()); stagger > 0 {
					autoSwapWaitSleep(ctx, stagger)
					if ctx.Err() != nil {
						s.ui.ClearWait()
						return outcome, true
					}
				}
			}
			next := a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
			if next.Swapped || oneOf(next.Status, "circuit_open", "manual_switch_pause") {
				outcome = next
				break
			}
			if outcome.SameAccountResume {
				if probed, handled, aborted := a.probePostResetWake(ctx, s, sessionEmail, need, outcome, false); aborted {
					s.ui.ClearWait()
					return probed, true
				} else if handled && (probed.Swapped || oneOf(probed.Status, "circuit_open", "manual_switch_pause")) {
					outcome = probed
					break
				}
			}
			outcome = next
			continue
		}

		// Serialized post-wake probe for pool reset recovery with bounded
		// 4-attempt clock-skew retry schedule and same-account post-reset resume.
		if !adoptedEarly && (outcome.SameAccountResume || outcome.RecoveryEmail != "") && isResetWait {
			if probed, handled, aborted := a.probePostResetWake(ctx, s, sessionEmail, need, outcome, true); aborted {
				s.ui.ClearWait()
				return probed, true
			} else if handled {
				outcome = probed
				if outcome.Swapped || oneOf(outcome.Status, "circuit_open", "manual_switch_pause") {
					break
				}
			}
		}

		outcome = a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
		if adoptedEarly && outcome.Swapped {
			break
		}
	}
	s.ui.ClearWait()
	return outcome, false
}

func (a *Application) probePostResetWake(
	ctx context.Context,
	s *runNowSession,
	sessionEmail string,
	need autoSwapNeed,
	waitOutcome autoSwapOutcome,
	allowClockSkewRetries bool,
) (res autoSwapOutcome, handled, aborted bool) {
	probeEmail := firstString(waitOutcome.RecoveryEmail, sessionEmail)
	if probeEmail == "" {
		return autoSwapOutcome{}, false, false
	}
	sameMinPct := sameAccountResumeMinPct(s.settings.AutoSwap)
	maxRetries := 0
	if allowClockSkewRetries {
		maxRetries = len(poolResetClockSkewSchedule)
	}
	watch := a.newPoolChangeWatch()
	structWatch := a.newPoolStructuralWatch()
	probedNoSnap := map[string]bool{}
	for retry := 0; retry <= maxRetries; retry++ {
		if ctx.Err() != nil {
			return waitOutcome, true, true
		}
		if st := a.loadAutoSwapState(); st.CircuitOpen {
			return autoSwapOutcome{
				Status: "circuit_open",
				Reason: firstString(st.CircuitReason, "auto-swap circuit breaker is open"),
			}, true, false
		}
		accounts, err := a.store.Load(true)
		if err != nil || accounts == nil {
			return autoSwapOutcome{}, false, false
		}
		acc, _ := accounts.Get(probeEmail)
		if a.quota != nil {
			refreshed, _ := a.refreshReactiveCandidateLocked(ctx, accounts, probeEmail, need.checksModel(accounts), 15*time.Second, autoSwapNow())
			if ctx.Err() != nil {
				return waitOutcome, true, true
			}
			if refreshed != nil {
				acc = refreshed
			}
		}
		if s.settings.AutoSwap.HaltOnTosViolation && accountIsSuspended(acc) {
			reason := "suspended account detected: " + probeEmail
			a.tripAutoSwapCircuitLocked(autoSwapNow(), reason)
			return autoSwapOutcome{Status: "circuit_open", Reason: reason}, true, false
		}
		if waitOutcome.SameAccountResume && strings.EqualFold(probeEmail, sessionEmail) && acc != nil && !accountIsSuspended(acc) && !accountTokenReauthRequired(acc) {
			diskActive := a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
			manualElsewhere := diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) && isManualSwitchActiveOnDisk(a.loadAutoSwapState(), diskActive)
			if !manualElsewhere {
				if _, inelig := accountEligibility(acc); !inelig {
					waitFamily := firstString(need.Family, need.ActiveModelFamily)
					if pct, known := accountFamilyRemainingPctAt(acc, waitFamily, autoSwapNow()); known && pct > sameMinPct {
						if diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) {
							if hasLiveLoginInProgress(a.paths) {
								return autoSwapOutcome{}, false, false
							}
							tok, tokErr := a.accountToken(ctx, acc)
							if tokErr != nil || strings.TrimSpace(tok) == "" || !a.applySessionWithoutReloadGuarded(ctx, tok, sessionEmail) {
								return autoSwapOutcome{}, false, false
							}
						}
						a.clearExpiredAuto429Limits(sessionEmail, waitFamily, autoSwapNow())
						return autoSwapOutcome{
							Swapped:           true,
							TargetEmail:       sessionEmail,
							Status:            "same_account_resume",
							SameAccountResume: true,
							Reason:            fmt.Sprintf("same account %s recovered (%.0f%% > %d%%) after pool reset", sessionEmail, pct, int(sameMinPct)),
						}, true, false
					}
				}
			}
		}
		if !waitOutcome.SameAccountResume {
			next := a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
			if next.Swapped || next.Status == "circuit_open" || next.Status == "manual_switch_pause" {
				return next, true, false
			}
		}
		if retry >= maxRetries {
			break
		}
		delay, ok := clockSkewRetryDelay(retry)
		if !ok {
			break
		}
		s.ui.UpdateWait(delay, "reset_probe_retry")
		_, woke := sleepOrWake(ctx, delay, watch)
		if ctx.Err() != nil {
			return waitOutcome, true, true
		}
		if woke {
			if st := a.loadAutoSwapState(); st.CircuitOpen {
				return autoSwapOutcome{
					Status: "circuit_open",
					Reason: firstString(st.CircuitReason, "auto-swap circuit breaker opened while waiting"),
				}, true, false
			}
			structuralChanged := structWatch != nil && structWatch.Changed()
			allowFB := s.settings.AutoSwap.ModelPolicy == "allow-fallback"
			if a.activeSessionMovedOffForProfile(ctx, s.settings, sessionEmail, s.opts.Profile, need) ||
				a.poolChangeRevealedViableCandidate(ctx, s.settings, sessionEmail, s.opts.Profile, need, structuralChanged, allowFB, autoSwapNow(), probedNoSnap) {
				next := a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
				if next.Swapped || next.Status == "circuit_open" || next.Status == "manual_switch_pause" {
					return next, true, false
				}
			}
		}
	}
	return autoSwapOutcome{}, false, false
}

// activeSessionMovedOffFor reports whether the signed-in account moved to a
// different saved account that is adoptable right now.
func (a *Application) activeSessionMovedOffFor(ctx context.Context, settings AppSettings, sessionEmail string, need autoSwapNeed) bool {
	return a.activeSessionMovedOffForProfile(ctx, settings, sessionEmail, "", need)
}

func (a *Application) activeSessionMovedOffForProfile(ctx context.Context, settings AppSettings, sessionEmail, profileName string, need autoSwapNeed) bool {
	if sessionEmail == "" {
		return false
	}
	accs, err := a.store.Load(false)
	if err != nil || accs == nil {
		return false
	}
	diskToken := a.credentials.Current(ctx)
	nowEmail := a.activeEmail(ctx, accs, diskToken)
	if nowEmail == "" || strings.EqualFold(nowEmail, sessionEmail) {
		return false
	}
	if _, saved := accs.Get(nowEmail); !saved {
		return false
	}
	now := autoSwapNow()
	state := a.loadAutoSwapState()
	storedActive := a.credentials.StoredActiveEmail()
	if isDiskTokenHijackedForSessionAt(accs, state, diskToken, nowEmail, storedActive, now) {
		return false
	}
	if norm, normErr := normalizeSettings(settings); normErr == nil {
		settings = norm
	}
	floor := adoptFloorLowWater
	if isManualSwitchActiveOnDiskAt(state, nowEmail, now) {
		floor = adoptFloorPositive
	}
	return a.isAdoptableAccountForSessionWithOptions(ctx, settings, accs, &state, nowEmail, sessionEmail, profileName, need, false, floor, true, now)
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
