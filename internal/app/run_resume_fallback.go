package app

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// managedRunOpts carries supervisor-only launch hooks for runManagedChildSession
// without altering the exported managedLaunch struct in run_pty.go.
type managedRunOpts struct {
	ResumeFallbackArmed bool
}

// pendingResumeFallback tracks a one-shot clean-summary fallback for a resumed
// session. Before the resumed child completes its first turn, a post-resume
// fatal error or early non-zero exit drains and relaunches ONCE on the same
// account using the pre-built 2-Tier brief, without burning swap budget, dwell,
// or tripping the circuit breaker.
type pendingResumeFallback struct {
	active             bool
	used               bool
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
	return scan.activeStepCount() > 0 || scan.lastTurnInterrupted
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
		reason := "TOS_VIOLATION detected in child session"
		if email := normalizeEmail(sessionEmail); email != "" {
			reason = fmt.Sprintf("TOS_VIOLATION detected for %s", email)
		}
		a.tripAutoSwapCircuitLocked(now, reason)
	case agyErrClassVerify:
		email := normalizeEmail(sessionEmail)
		if email == "" && a.credentials != nil {
			email = normalizeEmail(a.credentials.StoredActiveEmail())
		}
		if email != "" {
			a.markAccountVerifyRequired(email, strings.TrimSpace(line), now)
		}
	}
}

// runOneShotResumeFallback transitions a failed pre-first-turn resumed session
// ONCE to the pre-built 2-Tier clean handoff brief on the same account without
// burning swap budget, dwell, or tripping the circuit breaker.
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
	lead := "Resumed cross-account session failed before completing its first turn; continuing cleanly from the handoff brief."
	args := buildHandoffRelaunchArgsForRecovery(
		baseArgs,
		"clean-summary",
		pending.briefFile,
		pending.convID,
		pending.briefRes.ActiveWork,
		lead,
		pending.fallbackModel,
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
		Family: firstString(s.opts.Family, child.Family),
		Model:  firstString(child.Label, child.Model),
	}
	if !a.isAdoptableAccount(ctx, settings, accounts, actual, need, autoSwapNow()) {
		return runRecovery{}, false
	}
	a.syncAccountLocalIdentity(actual)

	relaunchArgs := append([]string(nil), currentArgs...)
	uiMode := "relaunch"
	var briefRes handoffBriefResult
	if convID := extractConversationArg(currentArgs); convID != "" {
		owner := a.conversationOwner(convID)
		if owner != "" && !strings.EqualFold(owner, actual) {
			mode := resolveRelaunchHandoffMode(
				s.handoffMode,
				owner,
				actual,
				settings.AutoSwap.AllowCrossAccountResume,
				a.isAccountFreeTier(actual),
			)
			if mode == "clean-summary" {
				budget := settings.AutoSwap.HandoffMaxBytes
				if budget <= 0 {
					budget = defaultHandoffMaxBytes
				}
				built, buildErr := buildCleanHandoffBriefWithOptions(a.paths.Home, convID, s.cwd, handoffBriefOptions{
					MaxBytes:        budget,
					ContextMaxBytes: defaultHandoffContextMaxBytes,
					FallbackPrompt:  extractInitialPromptFromArgs(s.opts.RunArgs),
					RedactEmails:    a.handoffRedactEmails(accounts, actual),
				})
				if buildErr == nil {
					if briefPath, _, writeErr := writeHandoffBriefWithContext(a.paths.Home, s.cwd, built.Markdown, built.ContextMarkdown); writeErr == nil && briefPath != "" {
						briefRes = built
						uiMode = "clean-summary"
						relaunchArgs = buildHandoffRelaunchArgsForRecovery(
							s.opts.RunArgs,
							"clean-summary",
							briefPath,
							convID,
							built.ActiveWork,
							"Session adopted the active account after another terminal switched.",
							false,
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
		Args:           relaunchArgs,
		History:        recoveryHistory{Class: child.Class, At: autoSwapNow(), Step: recoverySwitch},
		AuthMismatches: authMismatches + 1,
	}, true
}

type childLogWatchState struct {
	seenAuthLoaded     bool
	sawTurnError       bool
	observedConvID     string
	firstLabel         string
	firstSlug          string
	lastSlug           string
	currentLabel       string
	currentLabelFamily string
}

func (st *childLogWatchState) observeMetadata(a *Application, line, expectedEmail string, model *sessionModel, trig *childTrigger) (mismatchEmail string) {
	if ideTurnSendRE.MatchString(line) {
		st.sawTurnError = false
	}
	if strings.Contains(line, "keyringAuth: loaded token") {
		st.seenAuthLoaded = true
	}
	if containsASCIIFold(line, "applyauthresult:") {
		st.seenAuthLoaded = true
		if actual := parseApplyAuthResultEmail(line); actual != "" && expectedEmail != "" && !strings.EqualFold(actual, expectedEmail) {
			return actual
		}
	}
	if convID := extractObservedLogConvID(line); convID != "" && convID != st.observedConvID {
		st.observedConvID = convID
		if expectedEmail != "" {
			a.recordConversationOwner(convID, expectedEmail, autoSwapNow())
		}
	}
	if containsASCIIFold(line, "label") && strings.Contains(line, "=") {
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
	if containsASCIIFold(line, "resolving model") {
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
	if actual := st.observeMetadata(a, line, expectedEmail, model, trig); actual != "" {
		trig.setAuthMismatch(actual)
		return true
	}
	// Fail-closed account halts (TOS_VIOLATION / VALIDATION_REQUIRED) always
	// take precedence over swap triggers and post-resume clean fallbacks.
	if fatalInfo, isFatal := supervisorFatalHaltForLine(line); isFatal {
		st.sawTurnError = true
		a.handleFatalHaltPersistence(expectedEmail, fatalInfo.Class, line)
		trig.setFatal(fatalInfo, st.currentLabel, firstString(fatalInfo.Family, st.currentLabelFamily), line, true)
		return true
	}
	if trig.resumeFallbackArmed() {
		if isPostResumeFatalLine(line) {
			st.sawTurnError = true
			return trig.setPostResumeFallback(strings.TrimSpace(line))
		}
		if isResumeFirstTurnCompletedLine(line) && !st.sawTurnError {
			trig.markFirstTurnCompleted()
		}
	}
	now := time.Now()
	swarmPaused.observe(line, now)
	authReady := st.seenAuthLoaded || time.Since(launchTime) > 5*time.Second
	info, ended := supervisorTriggerForLine(line, authReady)
	if info.Class != agyErrClassNone {
		st.sawTurnError = true
	}
	if info.Class == agyErrClassNone || (!ended && !retried.admit(now)) {
		return false
	}
	if swarmPaused.suppresses(line, info.Class, now) {
		return false
	}
	effFamily := firstString(info.Family, st.currentLabelFamily)
	if !admitReactiveRecovery(watchCtx, guardCache, assessRecover, trig, info, st.currentLabel, effFamily, now) {
		return false
	}
	trig.set(info, st.currentLabel, effFamily)
	return true
}

func buildRelaunchArgsAndFallback(
	s *runNowSession,
	spec recoveryRelaunchSpec,
	handoffMode string,
	handoffFile string,
	briefRes handoffBriefResult,
) ([]string, pendingResumeFallback) {
	lead := recoveryPromptLead(spec.class, spec.step)
	if spec.fallback {
		lead = ""
	}
	baseArgs := s.opts.RunArgs
	modelOverride := ""
	if spec.fallback {
		s.activeModelOverride = ""
	} else {
		modelOverride = resolveCleanSummaryModelOverride(
			s.opts.RunArgs,
			s.activeModelOverride,
			spec.activeModelLabel,
			spec.activeModelSlug,
			spec.activeModelChanged,
			spec.targetAccount,
		)
		if handoffMode == "clean-summary" {
			s.activeModelOverride = modelOverride
			if modelOverride != "" {
				baseArgs = withModelFlag(baseArgs, modelOverride)
			}
		}
	}
	args := buildHandoffRelaunchArgsForRecovery(baseArgs, handoffMode, handoffFile, spec.convID, briefRes.ActiveWork, lead, spec.fallback)
	var resumeFallback pendingResumeFallback
	if handoffMode == "resume" && strings.TrimSpace(spec.convID) != "" && strings.TrimSpace(handoffFile) != "" {
		resumeFallback = pendingResumeFallback{
			active:         true,
			briefFile:      handoffFile,
			briefRes:       briefRes,
			targetEmail:    spec.targetEmail,
			convID:         spec.convID,
			fallbackModel:  spec.fallback,
			activeModelArg: modelOverride,
		}
	}
	return args, resumeFallback
}
