package app

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

// managedRunOpts carries supervisor-only launch hooks for runManagedChildSession
// without altering the exported managedLaunch struct in run_pty.go.
type managedRunOpts struct {
	ResumeFallbackArmed      bool
	HasSwarm                 bool
	RawTTY                   bool
	WatchManualSwitch        bool
	SwarmTracker             *swarmWorkerQuotaTracker
	ManualClickCh            <-chan hudipc.SwitchRequest
	ManualSwitchPollInterval time.Duration
	IsBusyForManualSwitch    func() bool
	OnAuthReady              func()
	OnChildStart             func(childPID int)
	OnCompletedTurn          func()
	OnTurnCompletedSignal    func()
	OnTurnStateChange        func(convID, turnState, detail, model string)
	// OnBlockedChange publishes why auto-swap is blocked while the child runs
	// ("" status clears it). It must never write to the child's terminal.
	OnBlockedChange func(status, reason string)
	// Notifier is shared by every watcher of one launch so a block is
	// reported once; watchers create a live notifier when it is nil.
	Notifier    *reactiveBlockedNotifier
	GuardCache  *reactiveGuardCache
	PTYActivity *ptySessionActivity
}

func (o *managedRunOpts) ptyActivity() *ptySessionActivity {
	if o == nil {
		return nil
	}
	if o.PTYActivity == nil {
		o.PTYActivity = &ptySessionActivity{}
	}
	return o.PTYActivity
}

// liveNotifier returns the launch-wide notifier, building one from
// OnBlockedChange when the caller did not provide it.
func (o managedRunOpts) liveNotifier() *reactiveBlockedNotifier {
	if o.Notifier != nil {
		return o.Notifier
	}
	return newLiveBlockedNotifier(o.OnBlockedChange)
}

// pendingResumeFallback tracks a one-shot clean-summary fallback for a resumed
// session or a one-shot slash-prefix downgrade for a clean-summary relaunch.
// Before the relaunched child completes its first turn, a post-relaunch fatal
// error or early non-zero exit drains and relaunches ONCE on the same account
// without burning swap budget, dwell, or tripping the circuit breaker.
type pendingResumeFallback struct {
	active             bool
	used               bool
	prefixDowngrade    bool
	slashPrefix        string
	modeState          handoffModeState
	briefFile          string
	briefRes           handoffBriefResult
	targetEmail        string
	firstTurnCompleted bool
	convID             string
	fallbackModel      bool
	activeModelArg     string
}

func (p *pendingResumeFallback) armedFor(sessionEmail string) bool {
	if p == nil || !p.active || p.used || strings.TrimSpace(p.briefFile) == "" {
		return false
	}
	if p.targetEmail != "" && sessionEmail != "" && !strings.EqualFold(p.targetEmail, sessionEmail) {
		return false
	}
	return true
}

func (p *pendingResumeFallback) clear() {
	if p == nil {
		return
	}
	p.active = false
	p.firstTurnCompleted = true
}

func isResumeFirstTurnCompletedLine(line string) bool {
	return ideTurnCompleteRE.MatchString(line) || ideTurnExitedRE.MatchString(line)
}

func extractStreamLifecycleConvID(line string) (convID string, isComplete, isExited bool) {
	if m := ideTurnCompleteRE.FindStringSubmatch(line); len(m) == 2 {
		return strings.TrimSpace(m[1]), true, false
	}
	if m := ideTurnExitedRE.FindStringSubmatch(line); len(m) == 2 {
		return strings.TrimSpace(m[1]), false, true
	}
	return "", false, false
}

func isShutdownLogLine(line string) bool {
	return strings.Contains(line, "Got signal terminated") ||
		strings.Contains(line, "Stopping conversation stream")
}

func extractObservedLogConvID(line string) string {
	m := handoffLogConvIDRE.FindStringSubmatch(line)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(m[1])
}

// detectTranscriptActiveWork performs a lightweight transcript scan to detect
// whether a conversation being resumed on the same account has an in-progress
// task or unanswered user turn (so --resume includes a native -i/-p continue
// prompt when mid-task and stays bare --resume when idle).
func detectTranscriptActiveWork(home, convID, cwd, fallbackPrompt string) bool {
	scan := newHandoffTranscriptScan(cwd)
	scan.readTranscript(home, convID)
	if !scan.hasUserTurn() && strings.TrimSpace(fallbackPrompt) != "" {
		if cleaned, _ := parseUserInputWithUploads(fallbackPrompt); cleaned != "" {
			return true
		}
	}
	return scan.activeStepCount() > 0 || scan.hasIncompletePreCheckpointSteps() || scan.lastTurnInterrupted
}

func toSessionResumeReviveHints(h SessionOrchestrationHints) sessionResumeReviveHints {
	return sessionResumeReviveHints{
		SwarmActive:           h.SwarmActive,
		CoordLastReadSeq:      h.CoordLastReadSeq,
		MonitorName:           h.MonitorName,
		UnfinishedWorkers:     append([]string(nil), h.UnfinishedWorkers...),
		AliveSubagents:        h.AliveSubagents,
		InterruptedTasks:      h.InterruptedTasks,
		DirtyWorktreeBranches: append([]string(nil), h.DirtyWorktreeBranches...),
		UndeliveredCount:      h.UndeliveredCount,
	}
}

func stripContinueFlags(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "-c" || arg == "--continue" {
			continue
		}
		out = append(out, arg)
	}
	return out
}

// stripConversationFlags drops resume/continue flags so cross-account drift
// when cross-account resume is disallowed starts a fresh clean conversation.
func stripConversationFlags(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-c" || arg == "--continue":
		case arg == "--conversation" || arg == "--resume" || arg == "-r":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
			}
		case strings.HasPrefix(arg, "--conversation=") || strings.HasPrefix(arg, "--resume=") || strings.HasPrefix(arg, "-r="):
		default:
			out = append(out, arg)
		}
	}
	return out
}

// handoffRedactEmails collects active and saved account emails so the 2-Tier
// clean handoff redactor scrubs all known owner addresses.
func (a *Application) handoffRedactEmails(accounts *Accounts, extraEmails ...string) []string {
	seen := make(map[string]bool, len(extraEmails)+4)
	var out []string
	add := func(raw string) {
		e := normalizeEmail(raw)
		if e == "" || !strings.Contains(e, "@") || seen[e] {
			return
		}
		seen[e] = true
		out = append(out, e)
	}
	for _, e := range extraEmails {
		add(e)
	}
	if a != nil && a.credentials != nil {
		add(a.credentials.StoredActiveEmail())
	}
	if accounts == nil && a != nil && a.store != nil {
		if loaded, err := a.store.Load(false); err == nil {
			accounts = loaded
		}
	}
	if accounts != nil {
		for _, e := range accounts.Order {
			add(e)
		}
	}
	return out
}

// handleFatalHaltPersistence persists fail-closed safety state immediately on
// child-log or piped-output TOS_VIOLATION / VALIDATION_REQUIRED detection.
func (a *Application) handleFatalHaltPersistence(sessionEmail string, class agyErrorClass, line string) {
	if a == nil {
		return
	}
	now := autoSwapNow()
	switch class {
	case agyErrClassTOS:
		email := normalizeEmail(sessionEmail)
		if email == "" && a.credentials != nil {
			email = normalizeEmail(a.credentials.StoredActiveEmail())
		}
		reason := "TOS_VIOLATION detected in child session"
		if email != "" {
			a.markAccountSuspended(email, strings.TrimSpace(line), now)
			reason = fmt.Sprintf("TOS_VIOLATION detected for %s", email)
		}
		a.tripAutoSwapCircuitLocked(now, reason)
	case agyErrClassVerify:
		email := normalizeEmail(sessionEmail)
		if email == "" && a.credentials != nil {
			email = normalizeEmail(a.credentials.StoredActiveEmail())
		}
		reason := "VALIDATION_REQUIRED detected in child session"
		if email != "" {
			a.markAccountVerifyRequired(email, strings.TrimSpace(line), now)
			reason = fmt.Sprintf("VALIDATION_REQUIRED detected for %s", email)
		}
		a.tripAutoSwapCircuitLocked(now, reason)
	}
}

// runOneShotResumeFallback transitions a failed pre-first-turn resumed session
// (or a failed pre-first-turn slash-prefix clean-summary launch) ONCE to a
// clean relaunch on the same account without burning swap budget, dwell, or
// tripping the circuit breaker.
func (a *Application) runOneShotResumeFallback(s *runNowSession, pending *pendingResumeFallback, reason string) (runRecovery, bool) {
	if pending == nil || !pending.active || pending.used || strings.TrimSpace(pending.briefFile) == "" {
		return runRecovery{}, false
	}
	pending.used = true
	pending.active = false

	shortReason := summarizeResumeFallbackReason(reason)
	s.ui.ResumeFallback(pending.targetEmail, shortReason, pending.briefRes)

	baseArgs := s.opts.RunArgs
	if !pending.fallbackModel && strings.TrimSpace(pending.activeModelArg) != "" {
		baseArgs = withModelFlag(baseArgs, pending.activeModelArg)
	}
	lead := "Resumed session failed before completing its first turn; continuing cleanly from the handoff brief."
	if pending.prefixDowngrade {
		lead = "Previous relaunch with slash-mode prefix failed before completing its first turn; continuing cleanly from the handoff brief."
	}
	args := buildHandoffRelaunchArgsForRecoveryWithHints(
		baseArgs,
		"clean-summary",
		pending.briefFile,
		pending.convID,
		pending.briefRes.ActiveWork,
		lead,
		pending.fallbackModel,
		pending.modeState,
		"",
		sessionResumeReviveHints{},
	)
	return runRecovery{Args: args}, true
}

func summarizeResumeFallbackReason(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "early exit before first turn"
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.Contains(lower, "invalid_argument") || strings.Contains(lower, "invalidargument") || strings.Contains(lower, "http 400"):
		return "HTTP 400 INVALID_ARGUMENT"
	case strings.Contains(lower, "loadtrajectory") || strings.Contains(lower, "failed to ensure trajectory") || strings.Contains(lower, "failed to load trajectory"):
		return "trajectory load failed"
	case agyConversationNotFoundPattern.MatchString(lower):
		return "conversation not found"
	case strings.Contains(lower, "permission_denied") || strings.Contains(lower, "permissiondenied") || strings.Contains(lower, "http 403"):
		return "permission denied"
	case strings.Contains(lower, "unknown model key") || strings.Contains(lower, "model not found") || strings.Contains(lower, "model_not_found") || strings.Contains(lower, "model is not available"):
		return "model unavailable"
	}
	if len(trimmed) > 72 {
		return truncateRunes(trimmed, 72)
	}
	return trimmed
}

func activeModelFamilyForChild(child runChildOutcome, runArgs []string, activeModelOverride string) string {
	return strings.ToLower(strings.TrimSpace(firstNonEmpty(
		child.ActiveModelFamily,
		modelFamily(child.ActiveModelLabel),
		modelFamily(child.ActiveModelSlug),
		modelFamily(child.Label),
		modelFamily(activeModelOverride),
		modelFamily(extractModelFlagValue(runArgs)),
	)))
}

// tryAdoptAuthMismatchPeer checks whether an auth_mismatch child actually
// authenticated as the healthy saved account currently active on disk (rotated
// by a peer terminal). If so, it adopts that account cleanly without clobbering
// disk credentials back to expectedEmail.
func (a *Application) tryAdoptAuthMismatchPeer(
	ctx context.Context,
	s *runNowSession,
	accounts *Accounts,
	child runChildOutcome,
	authMismatches int,
	currentArgs []string,
	swapStart time.Time,
) (runRecovery, bool) {
	actual := normalizeEmail(child.ActualEmail)
	storedActive := normalizeEmail(a.credentials.StoredActiveEmail())
	if actual == "" || storedActive == "" || !strings.EqualFold(actual, storedActive) {
		return runRecovery{}, false
	}
	settings := s.settings
	if norm, normErr := normalizeSettings(settings); normErr == nil {
		settings = norm
	}
	need := autoSwapNeed{
		Family:            firstString(s.opts.Family, child.Family),
		ActiveModelFamily: activeModelFamilyForChild(child, s.opts.RunArgs, s.activeModelOverride),
		Model:             firstString(child.Label, child.Model),
	}
	now := autoSwapNow()
	state := a.loadAutoSwapState()
	floor := adoptFloorLowWater
	if isManualSwitchActiveOnDiskAt(state, actual, now) {
		floor = adoptFloorPositive
	}
	if !a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, actual, "", s.opts.Profile, need, false, floor, true, now) {
		return runRecovery{}, false
	}
	a.syncAccountLocalIdentity(actual)

	relaunchArgs := stripContinueFlags(currentArgs)
	uiMode := "relaunch"
	var briefRes handoffBriefResult
	convID := extractConversationArg(currentArgs)
	if convID == "" {
		convID = findLatestConversationID(a.paths.Home, s.cwd)
	}
	if convID != "" {
		owner := a.conversationOwner(convID)
		if owner != "" && !strings.EqualFold(owner, actual) {
			mode := a.resolveSessionRelaunchHandoffMode(
				accounts,
				s.handoffMode,
				owner,
				actual,
				convID,
				settings.AutoSwap.AllowCrossAccountResume,
			)
			if mode == "clean-summary" {
				budget := settings.AutoSwap.HandoffMaxBytes
				if budget <= 0 {
					budget = defaultHandoffMaxBytes
				}
				redactionSet := a.buildHandoffRedactionSet(accounts, convID, actual, owner)
				orch := HarvestSessionOrchestration(a.paths.Home, convID, s.cwd, "", &redactionSet)
				targetAcc, _ := accounts.Get(actual)
				targetPaid := isConfirmedPaidAccount(targetAcc)
				built, buildErr := buildCleanHandoffBriefWithChain(a.paths.Home, convID, s.cwd, handoffBriefOptions{
					MaxBytes:        budget,
					ContextMaxBytes: defaultHandoffContextMaxBytes,
					FallbackPrompt:  extractInitialPromptFromArgs(s.opts.RunArgs),
					RedactEmails:    redactionSet.Emails,
				}, handoffBriefExtra{
					ForceActiveWork:     orch.Active || orch.Hints.SwarmActive || orch.Hints.AliveSubagents > 0 || orch.Hints.InterruptedTasks > 0,
					RedactionSet:        redactionSet,
					Chain:               s.chain,
					OrchestrationTier1:  orch.Tier1Markdown,
					OrchestrationTier2:  orch.Tier2Markdown,
					ExtraStagedFiles:    orch.StagedPatches,
					TargetConfirmedPaid: targetPaid,
					UnfinishedWorkers:   len(orch.Hints.UnfinishedWorkers),
				})
				if buildErr == nil {
					if briefPath, _, writeErr := writeHandoffBriefWithContextAndSet(a.paths.Home, s.cwd, built.Markdown, built.ContextMarkdown, redactionSet); writeErr == nil && briefPath != "" {
						briefRes = built
						uiMode = "clean-summary"
						slashPrefix := selectRelaunchSlashPrefix(s.modeState, len(orch.Hints.UnfinishedWorkers), built.ActiveWork, targetPaid)
						relaunchArgs = buildHandoffRelaunchArgsForRecoveryWithHints(
							s.opts.RunArgs,
							"clean-summary",
							briefPath,
							convID,
							built.ActiveWork,
							"Continuing the task cleanly from the handoff brief.",
							false,
							s.modeState,
							slashPrefix,
							sessionResumeReviveHints{},
						)
					}
				}
			}
		}
	}

	fmt.Fprintf(a.Err, "agy-swap: session authenticated as %s (active on disk after peer swap); adopting %s\n", actual, actual)
	tierLabel, remPct, remKnown := a.targetQuotaSummary(actual, need.Family)
	s.ui.Switched("adopted", actual, tierLabel, remPct, remKnown, time.Since(swapStart), briefRes, uiMode)
	return runRecovery{
		Args:             relaunchArgs,
		History:          recoveryHistory{Class: child.Class, At: autoSwapNow(), Step: recoverySwitch},
		AuthMismatches:   authMismatches + 1,
		CrossAccountPeer: true,
	}, true
}

type childLogWatchState struct {
	seenAuthLoaded     bool
	authReadyFired     bool
	sawTurnError       bool
	shuttingDown       bool
	turnActive         bool
	sawStreamGen       bool
	primaryConvID      string
	observedConvID     string
	firstLabel         string
	firstSlug          string
	lastSlug           string
	currentLabel       string
	currentLabelFamily string
	waitingUser        bool
	waitingDetail      string
	turnState          string
	ptyActivity        *ptySessionActivity
	onAuthReady        func()
	onCompletedTurn    func()
	onTurnStateChange  func(convID, turnState, detail, model string)
}

var agyLifecycleConvIDRE = regexp.MustCompile(`(?:Created conversation|Streaming conversation)\s+([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)

func extractLifecycleConvID(line string) string {
	if m := agyLifecycleConvIDRE.FindStringSubmatch(line); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	return extractObservedLogConvID(line)
}

func detectAgyWaitingUserDetail(line string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(line))
	if lower == "" {
		return "", false
	}
	switch {
	case strings.Contains(lower, "surfacing ask_question"):
		return "ask_question", true
	case strings.Contains(lower, "surfacing permission"),
		strings.Contains(lower, "requesting user permission"),
		strings.Contains(lower, "waiting for user approval"),
		strings.Contains(lower, "awaiting user confirmation"):
		return "permission_prompt", true
	case strings.Contains(lower, "requestfeedback: true"),
		strings.Contains(lower, "waiting for plan approval"):
		return "plan_approval", true
	default:
		return "", false
	}
}

func (st *childLogWatchState) emitTurnState(convID, state, detail string) {
	if st == nil {
		return
	}
	st.turnState = normalizeTurnState(state)
	if st.onTurnStateChange == nil {
		return
	}
	resolvedConv := firstNonEmpty(convID, st.primaryConvID, st.observedConvID)
	st.onTurnStateChange(resolvedConv, st.turnState, detail, st.currentLabel)
}

func isAgyStreamGenerateLine(line string) bool {
	return strings.Contains(line, "streamGenerateContent") &&
		!strings.Contains(line, "llm_monitor.go") &&
		!strings.Contains(line, "runner.go")
}

func isAgyTurnCompletionSignalLine(line string) bool {
	// Only quota reloads approximate turn completion when "Stream completed" is
	// omitted. UI redraws (RerenderAll) fire on resize/tab switch mid-turn.
	return strings.Contains(line, "doRefreshQuota: starting reload")
}

func (st *childLogWatchState) recordHealthyTurn(trig *childTrigger) {
	st.turnActive = false
	st.sawStreamGen = false
	trig.recordCompletedTurn()
	trig.clearBlocked()
	if st.waitingUser {
		st.emitTurnState(st.primaryConvID, "waiting_user", st.waitingDetail)
	} else {
		st.emitTurnState(st.primaryConvID, "idle", "")
	}
	if st.onCompletedTurn != nil {
		st.onCompletedTurn()
	}
}

func (st *childLogWatchState) observeMetadata(a *Application, line, expectedEmail string, model *sessionModel, trig *childTrigger) (mismatchEmail string) {
	if m := ideTurnSendRE.FindStringSubmatch(line); len(m) == 2 {
		if st.primaryConvID == "" {
			st.primaryConvID = m[1]
		}
		if strings.EqualFold(m[1], st.primaryConvID) {
			st.sawTurnError = false
			st.turnActive = true
			st.sawStreamGen = false
			st.waitingUser = false
			st.waitingDetail = ""
			st.ptyActivity.markTurnStarted()
			st.emitTurnState(st.primaryConvID, "working", "")
		}
	}
	if text, ok := extractHandleUserInputText(line); ok {
		trig.recordUserInput(text)
		st.ptyActivity.markTurnStarted()
		st.waitingUser = false
		st.waitingDetail = ""
		st.emitTurnState(st.primaryConvID, "working", "")
	}
	if strings.Contains(line, "keyringAuth: loaded token") {
		st.seenAuthLoaded = true
	}
	if containsASCIIFold(line, "applyauthresult:") {
		st.seenAuthLoaded = true
		if !st.authReadyFired {
			st.authReadyFired = true
			if st.onAuthReady != nil {
				st.onAuthReady()
			}
		}
		if actual := parseApplyAuthResultEmail(line); actual != "" && expectedEmail != "" && !strings.EqualFold(actual, expectedEmail) {
			return actual
		}
	}
	if m := agyLifecycleConvIDRE.FindStringSubmatch(line); len(m) == 2 {
		if cid := strings.TrimSpace(m[1]); cid != "" && st.primaryConvID == "" {
			st.primaryConvID = cid
			st.emitTurnState(st.primaryConvID, firstString(st.turnState, "idle"), st.waitingDetail)
		}
	}
	lineConvID := extractLifecycleConvID(line)
	if lineConvID != "" && lineConvID != st.observedConvID {
		st.observedConvID = lineConvID
		if expectedEmail != "" {
			a.recordConversationOwner(lineConvID, expectedEmail, autoSwapNow())
		}
	}
	isOtherConv := st.primaryConvID != "" && lineConvID != "" && !strings.EqualFold(lineConvID, st.primaryConvID)
	if !isOtherConv && containsASCIIFold(line, "label") && strings.Contains(line, "=") {
		if m, ok := detectModel(labelPattern, line); ok {
			if st.firstLabel == "" {
				st.firstLabel = m.Label
			}
			st.currentLabel, st.currentLabelFamily = m.Label, m.Family
			model.set(st.currentLabel, st.currentLabelFamily)
			trig.recordActiveModel(st.currentLabel, st.lastSlug, isModelChanged(st.firstLabel, st.currentLabel, st.firstSlug, st.lastSlug))
		}
		return ""
	}
	if !isOtherConv && containsASCIIFold(line, "resolving model") {
		if m, ok := detectModel(resolvedPattern, line); ok {
			if slug := cleanModelSlug(m.Label); slug != "" {
				if st.firstSlug == "" {
					st.firstSlug = slug
				}
				st.lastSlug = slug
			}
			st.currentLabel, st.currentLabelFamily = firstString(m.Label, st.currentLabel), m.Family
			model.set(st.currentLabel, st.currentLabelFamily)
			trig.recordActiveModel(st.currentLabel, st.lastSlug, isModelChanged(st.firstLabel, st.currentLabel, st.firstSlug, st.lastSlug))
		}
	}
	return ""
}

// triggerModelLabelForFamily returns currentLabel only when its model family is
// compatible with errFamily. When a Gemini session hits a Third-party (claude)
// quota error, clearing the mismatched Gemini model label prevents candidate
// selection from requiring a Gemini model on a Claude target account.
func triggerModelLabelForFamily(currentLabel, currentLabelFamily, errFamily string) string {
	currentLabel = strings.TrimSpace(currentLabel)
	errFamily = strings.ToLower(strings.TrimSpace(errFamily))
	if currentLabel == "" || errFamily == "" {
		return currentLabel
	}
	labelFam := strings.ToLower(strings.TrimSpace(firstString(currentLabelFamily, modelFamily(currentLabel))))
	if labelFam == "" {
		return currentLabel
	}
	if labelFam == "argon" && errFamily == "gemini" {
		return ""
	}
	if !familiesOverlap(nil, labelFam, errFamily) {
		return ""
	}
	return currentLabel
}

// handleChildLogLine processes one line from watchChildLogFile and reports
// whether the watcher should drain and terminate the child process.
func (a *Application) handleChildLogLine(
	watchCtx context.Context,
	st *childLogWatchState,
	line string,
	launchTime time.Time,
	expectedEmail string,
	model *sessionModel,
	trig *childTrigger,
	retried *retriedErrorGate,
	swarmPaused *swarmWorkerQuotaTracker,
	guardCache *reactiveGuardCache,
	assessRecover func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision,
) bool {
	return a.handleChildLogLineWithNotifier(watchCtx, st, line, launchTime, expectedEmail, model, trig, retried, swarmPaused, guardCache, nil, assessRecover)
}

func (a *Application) handleChildLogLineWithNotifier(
	watchCtx context.Context,
	st *childLogWatchState,
	line string,
	launchTime time.Time,
	expectedEmail string,
	model *sessionModel,
	trig *childTrigger,
	retried *retriedErrorGate,
	swarmPaused *swarmWorkerQuotaTracker,
	guardCache *reactiveGuardCache,
	notifier *reactiveBlockedNotifier,
	assessRecover func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision,
) bool {
	if trig != nil && trig.snapshot().Class != agyErrClassNone {
		return false
	}
	if isShutdownLogLine(line) {
		st.shuttingDown = true
	}
	if m := ideTurnSendRE.FindStringSubmatch(line); len(m) == 2 {
		isCoord := st.primaryConvID == "" || strings.EqualFold(m[1], st.primaryConvID)
		if isCoord {
			if st.turnActive && st.sawStreamGen && !st.sawTurnError {
				st.recordHealthyTurn(trig)
			}
			st.primaryConvID = m[1]
			swarmPaused.noteCoordinatorProgress()
		}
	} else if _, ok := extractHandleUserInputText(line); ok {
		if st.turnActive && st.sawStreamGen && !st.sawTurnError {
			st.recordHealthyTurn(trig)
		}
		swarmPaused.noteCoordinatorProgress()
	}
	if actual := st.observeMetadata(a, line, expectedEmail, model, trig); actual != "" {
		a.traceJournal("trigger", "auth_mismatch", expectedEmail, actual, "detected", 0, 0, nil)
		trig.setAuthMismatch(actual)
		return true
	}
	if detail, isWaiting := detectAgyWaitingUserDetail(line); isWaiting {
		st.waitingUser = true
		st.waitingDetail = detail
		st.emitTurnState(st.primaryConvID, "waiting_user", detail)
	}
	// Fail-closed account halts (TOS_VIOLATION / VALIDATION_REQUIRED) always
	// take precedence over swap triggers and post-resume clean fallbacks.
	if fatalInfo, isFatal := supervisorFatalHaltForLine(line); isFatal {
		st.sawTurnError = true
		a.handleFatalHaltPersistence(expectedEmail, fatalInfo.Class, line)
		a.traceJournal("trigger", "fatal_halt", expectedEmail, "", string(fatalInfo.Class), 0, 0, map[string]any{
			"family": fatalInfo.Family,
		})
		trig.setFatal(fatalInfo, st.currentLabel, firstString(fatalInfo.Family, st.currentLabelFamily), line, true)
		return true
	}
	if isAgyStreamGenerateLine(line) {
		st.ptyActivity.markTurnStarted()
		if st.turnActive {
			st.sawStreamGen = true
		} else if !st.sawTurnError && !st.waitingUser && !st.shuttingDown {
			// A multi-step agent turn can resume streamGenerateContent after a
			// mid-turn doRefreshQuota cleared turnActive; restore working state
			// without double-counting turns or clobbering waiting/error states.
			st.turnActive = true
			st.sawStreamGen = true
			if st.turnState != "working" {
				st.emitTurnState(st.primaryConvID, "working", "")
			}
		}
	}
	if streamConvID, isComplete, isExited := extractStreamLifecycleConvID(line); (isComplete || isExited) && !st.sawTurnError && !st.shuttingDown {
		isPrimary := st.primaryConvID == "" || strings.EqualFold(streamConvID, st.primaryConvID)
		if isPrimary {
			if st.turnActive && st.sawStreamGen {
				st.recordHealthyTurn(trig)
			} else if isComplete && st.primaryConvID == "" {
				// Preserve unit-test compatibility when a bare Stream completed line
				// clears a stale blocked trigger without preceding turn lines.
				trig.markFirstTurnCompleted()
				trig.clearBlocked()
			}
		}
	} else if st.turnActive && st.sawStreamGen && !st.sawTurnError && !st.shuttingDown && isAgyTurnCompletionSignalLine(line) {
		st.recordHealthyTurn(trig)
	}
	if trig.resumeFallbackArmed() {
		if isPostResumeFatalLine(line) {
			st.sawTurnError = true
			if trig.setPostResumeFallback(strings.TrimSpace(line)) {
				a.traceJournal("trigger", "post_resume_fallback", expectedEmail, "", "fallback_clean_summary", 0, 0, nil)
				return true
			}
			return false
		}
	}
	now := time.Now()
	swarmPaused.observe(line, now)
	authReady := st.seenAuthLoaded || time.Since(launchTime) > 5*time.Second
	if isRealAgyTurnErrorLine(line, authReady) {
		st.sawTurnError = true
	}
	info, ended := supervisorTriggerForLine(line, authReady)
	if info.Class == agyErrClassNone {
		return false
	}
	if !ended {
		if info.Class == agyErrClassRateLimit {
			if !retried.admitRateLimit(now) {
				a.traceJournal("guard", "retried_suppressed", expectedEmail, "", string(info.Class), 0, 0, map[string]any{
					"family": info.Family,
				})
				return false
			}
			info.Class = agyErrClassQuota
			info.Action = agyErrorActions[agyErrClassQuota]
			a.traceJournal("guard", "retried_promoted", expectedEmail, "", string(info.Class), 0, 0, map[string]any{
				"family": info.Family,
			})
		} else if !retried.admit(now) {
			a.traceJournal("guard", "retried_suppressed", expectedEmail, "", string(info.Class), 0, 0, map[string]any{
				"family": info.Family,
			})
			return false
		}
	}
	if swarmPaused.suppresses(line, info.Class, now) {
		a.traceJournal("guard", "swarm_suppressed", expectedEmail, "", string(info.Class), 0, 0, map[string]any{
			"paused_workers": swarmPaused.PausedWorkers(),
		})
		return false
	}
	effFamily := resolveEffectiveTriggerFamily(info.Family, line, st.currentLabelFamily)
	effLabel := triggerModelLabelForFamily(st.currentLabel, st.currentLabelFamily, effFamily)
	curLbl, curFam := model.get()
	if activeFam := strings.ToLower(strings.TrimSpace(firstNonEmpty(
		st.currentLabelFamily,
		curFam,
		modelFamily(st.currentLabel),
		modelFamily(curLbl),
		modelFamily(st.lastSlug),
	))); activeFam != "" {
		info.ActiveModelFamily = activeFam
	}
	if !admitReactiveRecoveryWithNotifier(watchCtx, guardCache, notifier, assessRecover, trig, info, effLabel, effFamily, now) {
		return false
	}
	if !trig.set(info, effLabel, effFamily) {
		return false
	}
	a.traceJournal("trigger", "fired", expectedEmail, "", string(info.Class), 0, 0, map[string]any{
		"source":        "log_line",
		"family":        effFamily,
		"active_family": info.ActiveModelFamily,
		"model":         firstString(effLabel, info.Model),
		"reset_in":      info.ResetIn.String(),
		"ended":         ended,
	})
	return true
}

func crossFamilyModelMismatch(targetFamily, activeLabel, activeSlug string) bool {
	targetFamily = strings.ToLower(strings.TrimSpace(targetFamily))
	if targetFamily == "" {
		return false
	}
	activeFam := strings.ToLower(strings.TrimSpace(firstString(modelFamily(activeLabel), modelFamily(activeSlug))))
	if activeFam == "" {
		return false
	}
	return !familiesOverlap(nil, activeFam, targetFamily)
}

func accountHasUsableFamilyQuota(acc Account, family string, switchInPct int, now time.Time) bool {
	if acc == nil || strings.TrimSpace(family) == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if wait, hasWait := accountCooldown(acc, now, family); hasWait && wait > 0 {
		return false
	}
	pct, known := accountFamilyRemainingPct(acc, family)
	if !known {
		return false
	}
	minPct := float64(switchInPct)
	if switchInPct <= 0 {
		minPct = float64(defaultSettings().AutoSwap.SwitchInPct)
	}
	return pct >= minPct
}

func resolveCatalogModelForFamily(targetAcc Account, family string) string {
	family = strings.ToLower(strings.TrimSpace(family))
	if targetAcc == nil || family == "" {
		return ""
	}
	catalog, _, ok := storedModelCatalog(targetAcc)
	if !ok {
		return ""
	}
	var exactMatches, poolMatches []string
	for _, item := range getSlice(catalog["available"]) {
		id, _ := item.(string)
		if !validCatalogModelID(id) {
			continue
		}
		idFam := modelFamily(id)
		if idFam == "" || !familiesOverlap(targetAcc, idFam, family) {
			continue
		}
		poolMatches = append(poolMatches, id)
		if strings.EqualFold(idFam, family) {
			exactMatches = append(exactMatches, id)
		}
	}
	if len(exactMatches) > 0 {
		rankModelIDsByPreference(exactMatches)
		return exactMatches[0]
	}
	if len(poolMatches) > 0 {
		rankModelIDsByPreference(poolMatches)
		return poolMatches[0]
	}
	return ""
}

func stripModelFlag(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return append(out, args[i:]...)
		case arg == "-m" || arg == "--model":
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(arg, "--model=") || strings.HasPrefix(arg, "-m="):
		default:
			out = append(out, arg)
		}
	}
	return out
}

func resolveRelaunchModelOverride(s *runNowSession, spec recoveryRelaunchSpec) (modelOverride string, stripOrigModel bool) {
	if crossFamilyModelMismatch(spec.targetFamily, spec.activeModelLabel, spec.activeModelSlug) {
		activeFam := firstString(modelFamily(spec.activeModelLabel), modelFamily(spec.activeModelSlug))
		if !accountHasUsableFamilyQuota(spec.targetAccount, activeFam, s.settings.AutoSwap.SwitchInPct, autoSwapNow()) {
			if famModel := resolveCatalogModelForFamily(spec.targetAccount, spec.targetFamily); famModel != "" {
				return famModel, false
			}
			origModel := extractModelFlagValue(s.opts.RunArgs)
			origMismatch := origModel != "" && crossFamilyModelMismatch(spec.targetFamily, origModel, "")
			return "", origMismatch
		}
	}
	return resolveCleanSummaryModelOverride(
		s.opts.RunArgs,
		s.activeModelOverride,
		spec.activeModelLabel,
		spec.activeModelSlug,
		spec.activeModelChanged,
		spec.targetAccount,
	), false
}

func buildRelaunchArgsAndFallbackWithHints(
	s *runNowSession,
	spec recoveryRelaunchSpec,
	handoffMode string,
	handoffFile string,
	briefRes handoffBriefResult,
	modeState handoffModeState,
	slashPrefix string,
	reviveHints sessionResumeReviveHints,
) ([]string, pendingResumeFallback) {
	lead := recoveryPromptLead(spec.class, spec.step)
	if spec.class == agyErrClassProactive && spec.step == recoverySwitch && !spec.hasSeedCP {
		lead = proactiveLowQuotaPromptLead
	}
	if strings.TrimSpace(spec.sameAccountModel) != "" {
		lead = sameAccountModelPromptLead
	}
	if spec.fallback {
		lead = ""
	}
	baseArgs := s.opts.RunArgs
	modelOverride := ""
	switch {
	case spec.fallback:
		s.activeModelOverride = ""
	case strings.TrimSpace(spec.sameAccountModel) != "":
		modelOverride = strings.TrimSpace(spec.sameAccountModel)
		s.activeModelOverride = modelOverride
		baseArgs = withModelFlag(baseArgs, modelOverride)
	default:
		var stripOrig bool
		modelOverride, stripOrig = resolveRelaunchModelOverride(s, spec)
		if handoffMode == "clean-summary" {
			s.activeModelOverride = modelOverride
			if modelOverride != "" {
				baseArgs = withModelFlag(baseArgs, modelOverride)
			} else if stripOrig {
				baseArgs = stripModelFlag(baseArgs)
			}
		} else if active := strings.TrimSpace(s.activeModelOverride); active != "" {
			// Keep a model chosen earlier in this run (e.g. a same-account
			// switch) instead of replaying the original --model.
			baseArgs = withModelFlag(baseArgs, active)
		}
	}
	args := buildHandoffRelaunchArgsForRecoveryWithHints(
		baseArgs,
		handoffMode,
		handoffFile,
		spec.convID,
		briefRes.ActiveWork,
		lead,
		spec.fallback,
		modeState,
		slashPrefix,
		reviveHints,
	)
	var resumeFallback pendingResumeFallback
	switch {
	case handoffMode == "resume" && strings.TrimSpace(spec.convID) != "" && strings.TrimSpace(handoffFile) != "":
		resumeFallback = pendingResumeFallback{
			active:         true,
			modeState:      modeState.clone(),
			briefFile:      handoffFile,
			briefRes:       briefRes,
			targetEmail:    spec.targetEmail,
			convID:         spec.convID,
			fallbackModel:  spec.fallback,
			activeModelArg: modelOverride,
		}
	case handoffMode == "clean-summary" && briefRes.ActiveWork && strings.TrimSpace(slashPrefix) != "" && strings.TrimSpace(handoffFile) != "":
		resumeFallback = pendingResumeFallback{
			active:          true,
			prefixDowngrade: true,
			slashPrefix:     strings.TrimSpace(slashPrefix),
			modeState:       modeState.clone(),
			briefFile:       handoffFile,
			briefRes:        briefRes,
			targetEmail:     spec.targetEmail,
			convID:          spec.convID,
			fallbackModel:   spec.fallback,
			activeModelArg:  modelOverride,
		}
	}
	return args, resumeFallback
}
