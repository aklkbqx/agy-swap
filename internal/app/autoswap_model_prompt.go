package app

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type modelMismatchCandidate struct {
	Email      string
	Name       string
	Tier       string
	Pct        float64
	Known      bool
	Match      modelMatch
	Wait       time.Duration
	ModelsHint []string
}

type modelMismatchSummary struct {
	RequiredModel string
	CooldownSame  []modelMismatchCandidate
	Fallbacks     []modelMismatchCandidate
	UnknownCount  int
}

type modelMismatchChoice struct {
	Action        string // wait, fallback, refresh, stop
	FallbackEmail string
}

func modelMismatchCandidateFor(email string, acc Account, family string, match modelMatch, wait time.Duration) modelMismatchCandidate {
	return modelMismatchCandidateForAt(email, acc, family, match, wait, autoSwapNow())
}

func modelMismatchCandidateForAt(email string, acc Account, family string, match modelMatch, wait time.Duration, now time.Time) modelMismatchCandidate {
	pct, known := accountFamilyRemainingPctAt(acc, family, now)
	return modelMismatchCandidate{
		Email:      email,
		Name:       firstString(tuiText(getString(acc, "name")), email),
		Tier:       accountTierDisplayLabel(acc),
		Pct:        pct,
		Known:      known,
		Match:      match,
		Wait:       wait,
		ModelsHint: accountAvailableModels(acc, 3),
	}
}

func (p *autoSwapPool) addFallback(cand modelMismatchCandidate) {
	for _, existing := range p.fallbacks {
		if strings.EqualFold(existing.Email, cand.Email) {
			return
		}
	}
	p.fallbacks = append(p.fallbacks, cand)
}

func (p *autoSwapPool) addCooldownSame(cand modelMismatchCandidate) {
	for _, existing := range p.cooldownSame {
		if strings.EqualFold(existing.Email, cand.Email) {
			return
		}
	}
	p.cooldownSame = append(p.cooldownSame, cand)
}

func (p *autoSwapPool) mismatchSummary(model string) *modelMismatchSummary {
	if model == "" {
		return nil
	}
	cool := append([]modelMismatchCandidate(nil), p.cooldownSame...)
	sort.Slice(cool, func(i, j int) bool { return cool[i].Wait < cool[j].Wait })
	fbs := append([]modelMismatchCandidate(nil), p.fallbacks...)
	sort.Slice(fbs, func(i, j int) bool {
		if fbs[i].Known != fbs[j].Known {
			return fbs[i].Known
		}
		return fbs[i].Pct > fbs[j].Pct
	})
	return &modelMismatchSummary{
		RequiredModel: model,
		CooldownSame:  cool,
		Fallbacks:     fbs,
		UnknownCount:  p.unknownCount,
	}
}

func formatModelMismatchFallbackLine(idx int, cand modelMismatchCandidate) string {
	var parts []string
	if cand.Tier != "" {
		parts = append(parts, cand.Tier)
	}
	if cand.Known {
		parts = append(parts, fmt.Sprintf("%.0f%% left", cand.Pct))
	}
	switch cand.Match {
	case modelMatchUnknown:
		parts = append(parts, "catalog unverified")
	case modelMatchDisabled:
		parts = append(parts, "model disabled")
	case modelMatchAbsent:
		parts = append(parts, "model absent")
	}
	if len(cand.ModelsHint) > 0 {
		parts = append(parts, "has "+strings.Join(cand.ModelsHint, ", "))
	}
	return fmt.Sprintf("[%d] %s (%s)", idx+1, cand.Email, strings.Join(parts, " · "))
}

func renderModelMismatchPrompt(summary modelMismatchSummary, timeout time.Duration, hasWait, color bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	var b strings.Builder
	fmt.Fprintf(&b, "\n%s%s%s %sagy-swap%s %s· model compatibility check%s\n",
		p.Yellow, rail, p.Reset, p.Bold+p.White, p.Reset, p.Gray, p.Reset)
	fmt.Fprintf(&b, "%s%s%s Current model %s%s%s is not confirmed available on any ready backup account.\n",
		p.Yellow, rail, p.Reset, p.Bold+p.White, summary.RequiredModel, p.Reset)
	for _, cool := range summary.CooldownSame {
		fmt.Fprintf(&b, "%s%s%s   same-model resetting: %s (%s)\n",
			p.Blue, rail, p.Reset, cool.Email, formatWaitCountdown(cool.Wait))
	}
	for i, fb := range summary.Fallbacks {
		fmt.Fprintf(&b, "%s%s%s   fallback candidate: %s\n",
			p.Gray, rail, p.Reset, formatModelMismatchFallbackLine(i, fb))
	}
	defaultAction := "q"
	if hasWait {
		defaultAction = "w"
	}
	var opts []string
	if hasWait {
		opts = append(opts, "[w] Wait for same model (default)")
	}
	if len(summary.Fallbacks) == 1 {
		opts = append(opts, "[f] Fallback to "+summary.Fallbacks[0].Email)
	} else if len(summary.Fallbacks) > 1 {
		opts = append(opts, fmt.Sprintf("[f/1-%d] Fallback", len(summary.Fallbacks)))
	}
	opts = append(opts, "[r] Refresh catalogs", "[q] Stop & keep handoff")
	fmt.Fprintf(&b, "%s%s%s %s\n", p.Blue, rail, p.Reset, strings.Join(opts, " · "))
	fmt.Fprintf(&b, "%s%s%s Choice [%s, auto in %ds]: ", p.Blue, rail, p.Reset, defaultAction, maxInt(1, int(timeout.Seconds())))
	return b.String()
}

func parseModelMismatchInput(raw string, summary modelMismatchSummary, hasWait bool) (modelMismatchChoice, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "":
		if hasWait {
			return modelMismatchChoice{Action: "wait"}, true
		}
		return modelMismatchChoice{Action: "stop"}, true
	case "w", "wait":
		if hasWait {
			return modelMismatchChoice{Action: "wait"}, true
		}
		return modelMismatchChoice{}, false
	case "f", "fallback":
		if len(summary.Fallbacks) > 0 {
			return modelMismatchChoice{Action: "fallback", FallbackEmail: summary.Fallbacks[0].Email}, true
		}
		return modelMismatchChoice{}, false
	case "r", "refresh":
		return modelMismatchChoice{Action: "refresh"}, true
	case "q", "quit", "stop", "n":
		return modelMismatchChoice{Action: "stop"}, true
	}
	if idx, err := strconv.Atoi(v); err == nil && idx >= 1 && idx <= len(summary.Fallbacks) {
		return modelMismatchChoice{Action: "fallback", FallbackEmail: summary.Fallbacks[idx-1].Email}, true
	}
	return modelMismatchChoice{}, false
}

var promptWakePollInterval = time.Second

func (a *Application) promptModelMismatch(ctx context.Context, s *runNowSession, summary modelMismatchSummary, hasWait bool) (modelMismatchChoice, error) {
	return a.promptModelMismatchWithWake(ctx, s, summary, hasWait, nil)
}

func (a *Application) promptModelMismatchWithWake(ctx context.Context, s *runNowSession, summary modelMismatchSummary, hasWait bool, wakeCheck func() bool) (modelMismatchChoice, error) {
	timeoutSec := s.settings.AutoSwap.ModelPromptTimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 60
	}
	timeout := time.Duration(timeoutSec) * time.Second
	if a.modelMismatchPrompter != nil {
		return a.modelMismatchPrompter(ctx, summary, timeout)
	}
	if s.waitStdinParked != nil {
		s.waitStdinParked()
	}
	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return defaultModelMismatchChoice(hasWait), nil
		}
		_, _ = fmt.Fprint(a.Err, renderModelMismatchPrompt(summary, rem, hasWait, a.color))
		line, timedOut, woken, err := readPromptLineWithWake(ctx, a.In, rem, wakeCheck)
		if err != nil {
			return modelMismatchChoice{}, err
		}
		if woken {
			_, _ = fmt.Fprintln(a.Err, "\nagy-swap: compatible account detected; switching...")
			return modelMismatchChoice{Action: "wake"}, nil
		}
		if timedOut {
			choice := defaultModelMismatchChoice(hasWait)
			_, _ = fmt.Fprintf(a.Err, "\nagy-swap: prompt timed out; selecting %s.\n", choice.Action)
			return choice, nil
		}
		if choice, ok := parseModelMismatchInput(line, summary, hasWait); ok {
			return choice, nil
		}
		_, _ = fmt.Fprintln(a.Err, "agy-swap: unrecognized choice; enter w, f, r, or q.")
	}
}

func defaultModelMismatchChoice(hasWait bool) modelMismatchChoice {
	if hasWait {
		return modelMismatchChoice{Action: "wait"}
	}
	return modelMismatchChoice{Action: "stop"}
}

const mismatchCatalogFreshSkipWindow = 5 * time.Minute

func (a *Application) refreshModelCatalogsForMismatchFor(ctx context.Context, excludeEmail, requiredModel string) int {
	if a.quota == nil || a.store == nil {
		return 0
	}
	if settings, loadErr := a.loadSettings(); loadErr == nil {
		a.applyQuotaSettings(settings)
	}
	accs, err := a.store.Load(false)
	if err != nil || accs == nil {
		return 0
	}
	now := time.Now().UTC()
	var targets []string
	for _, email := range accs.Order {
		if strings.EqualFold(email, excludeEmail) {
			continue
		}
		acc := accs.ByEmail[email]
		if accountIsProtected(acc) || accountIsSuspended(acc) {
			continue
		}
		if _, inelig := accountEligibility(acc); inelig {
			continue
		}
		if _, obs, ok := storedModelCatalog(acc); ok && now.Sub(obs) < mismatchCatalogFreshSkipWindow {
			continue
		}
		if requiredModel != "" && accountModelMatch(acc, requiredModel) == modelMatchAvailable {
			continue
		}
		targets = append(targets, email)
	}
	if len(targets) > 0 {
		_ = a.quota.RefreshEmailsForceModels(ctx, accs, targets)
	}
	return len(targets)
}

// attemptExplicitFallbackSwap switches to a user-approved fallback account
// while preserving all non-bypassable safety guardrails (circuit breaker, TOS
// halt, eligibility, protected exclusion, budgets, and pacing).
func (a *Application) attemptExplicitFallbackSwap(ctx context.Context, activeEmail, targetEmail string, need autoSwapNeed, now time.Time) autoSwapOutcome {
	wallStart := time.Now()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if lockPath := autoSwapLockPath(a.paths.ConfigDir); lockPath != "" {
		if ensurePrivateDir(filepath.Dir(lockPath)) == nil {
			if lock, err := acquireFileLock(lockPath); err == nil {
				defer func() { _ = lock.Close() }()
			}
		}
	}
	settings, err := a.loadSettings()
	if err != nil {
		return autoSwapOutcome{Status: "error", Reason: err.Error()}
	}
	settings, err = normalizeSettings(settings)
	if err != nil {
		return autoSwapOutcome{Status: "error", Reason: err.Error()}
	}
	cfg := settings.AutoSwap
	state := a.loadAutoSwapState()
	if state.CircuitOpen {
		return autoSwapOutcome{
			Status: "circuit_open",
			Reason: fmt.Sprintf("auto-swap circuit breaker is open (%s); run 'agy-swap auto-swap reset' after reviewing accounts", firstString(state.CircuitReason, "safety halt")),
		}
	}
	accounts, err := a.store.Load(true)
	if err != nil {
		return autoSwapOutcome{Status: "error", Reason: err.Error()}
	}
	if halt, stopped := a.checkAutoSwapPreGates(cfg, accounts, &state, activeEmail, need.Family, false, true, now); stopped {
		return halt
	}
	acc, ok := accounts.Get(targetEmail)
	if !ok || acc == nil {
		return autoSwapOutcome{Status: "no_candidate", Reason: "selected fallback account not found: " + targetEmail}
	}
	if accountIsProtected(acc) || accountIsSuspended(acc) {
		return autoSwapOutcome{Status: "no_candidate", Reason: "selected fallback account is protected or suspended: " + targetEmail}
	}
	if accountTokenReauthRequired(acc) {
		return autoSwapOutcome{Status: "no_candidate", Reason: "selected fallback account requires re-authentication: " + targetEmail}
	}
	if _, ineligible := accountEligibility(acc); ineligible {
		return autoSwapOutcome{Status: "no_candidate", Reason: "selected fallback account requires verification: " + targetEmail}
	}
	if cfg.ExcludeFreeTier && accountIsFreeTier(acc) {
		return autoSwapOutcome{Status: "no_candidate", Reason: "selected fallback account is Free-tier (exclude_free_tier is enabled): " + targetEmail}
	}
	staleWindow := candidateStaleWindow(settings)
	age, hasSnap := quotaAge(acc, now)
	if (!hasSnap || age > staleWindow) && a.quota != nil {
		refreshed, failure := a.refreshReactiveCandidateLocked(ctx, accounts, targetEmail, false, staleWindow, now)
		checkedAcc := refreshed
		if checkedAcc == nil {
			checkedAcc, _ = accounts.Get(targetEmail)
		}
		if checkedAcc != nil && accountIsSuspended(checkedAcc) {
			reason := "suspended account detected: " + targetEmail
			if cfg.HaltOnTosViolation {
				a.tripAutoSwapCircuit(&state, now, reason)
				return autoSwapOutcome{Status: "circuit_open", Reason: reason}
			}
			return autoSwapOutcome{Status: "no_candidate", Reason: "selected fallback account is suspended: " + targetEmail}
		}
		if failure != "" || refreshed == nil {
			return autoSwapOutcome{Status: "no_candidate", Reason: fmt.Sprintf("could not verify quota for fallback account %s: %s", targetEmail, firstString(failure, "unavailable"))}
		}
		acc = refreshed
		if accountTokenReauthRequired(acc) {
			return autoSwapOutcome{Status: "no_candidate", Reason: "selected fallback account requires re-authentication: " + targetEmail}
		}
		if _, ineligible := accountEligibility(acc); ineligible {
			return autoSwapOutcome{Status: "no_candidate", Reason: "selected fallback account requires verification: " + targetEmail}
		}
		if cfg.ExcludeFreeTier && accountIsFreeTier(acc) {
			return autoSwapOutcome{Status: "no_candidate", Reason: "selected fallback account is Free-tier (exclude_free_tier is enabled): " + targetEmail}
		}
	}
	if !accountHasDualFamilyHeadroom(acc, cfg, need, now) {
		return autoSwapOutcome{
			Status: "no_candidate",
			Reason: fmt.Sprintf("selected fallback account %s does not have dual-family headroom for active model", targetEmail),
		}
	}
	if wait, hasWait := accountCooldown(acc, now, need.Family); hasWait && wait > 0 {
		return autoSwapOutcome{
			Status:      "no_candidate",
			Reason:      fmt.Sprintf("selected fallback account %s is in cooldown (%s remaining)", targetEmail, formatDuration(wait.Seconds())),
			WaitSeconds: cooldownWaitSecondsForMax(wait, cfg.MaxWaitSeconds),
		}
	}
	if pct, known := accountFamilyRemainingPctAt(acc, need.Family, now); !known || pct < float64(cfg.SwitchInPct) {
		return autoSwapOutcome{
			Status: "no_candidate",
			Reason: fmt.Sprintf("selected fallback account %s does not meet switch_in_pct (>= %d%%)", targetEmail, cfg.SwitchInPct),
		}
	}
	return a.commitAutoSwapTarget(ctx, cfg, settings, accounts, state, activeEmail, targetEmail, need, now, wallStart, true)
}

func (a *Application) resolveModelMismatchInteractive(
	ctx context.Context,
	s *runNowSession,
	sessionEmail string,
	need autoSwapNeed,
	outcome autoSwapOutcome,
	maxWait int,
) (res autoSwapOutcome, enterWait, cancelled bool) {
	if outcome.Mismatch == nil {
		return outcome, false, false
	}
	poolWatch := a.newPoolChangeWatch()
	probedNoSnap := map[string]bool{}
	wakeCheck := func() bool {
		if poolWatch == nil || !poolWatch.Changed() {
			return false
		}
		if a.loadAutoSwapState().CircuitOpen {
			return true
		}
		return a.poolChangeRevealedViableCandidate(ctx, s.settings, sessionEmail, s.opts.Profile, need, true, false, autoSwapNow(), probedNoSnap)
	}
	for {
		hasWait := outcome.WaitSeconds > 0 && outcome.WaitSeconds <= maxWait
		s.ui.ClearWait()
		choice, err := a.promptModelMismatchWithWake(ctx, s, *outcome.Mismatch, hasWait, wakeCheck)
		if err != nil {
			return outcome, false, true
		}
		switch choice.Action {
		case "wait":
			if hasWait {
				return outcome, true, false
			}
			return outcome, false, false
		case "fallback":
			fb := a.attemptExplicitFallbackSwap(ctx, sessionEmail, choice.FallbackEmail, need, autoSwapNow())
			return fb, false, fb.Status == "cancelled"
		case "wake":
			next := a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
			if next.Swapped || next.Status == "circuit_open" {
				return next, false, false
			}
			if next.Status != "model_mismatch" || next.Mismatch == nil {
				canWait := next.WaitSeconds > 0 && next.WaitSeconds <= maxWait &&
					oneOf(next.Status, "dwell_wait", "hourly_budget_exceeded", "daily_budget_exceeded", "no_candidate", "all_exhausted_wait")
				return next, canWait, false
			}
			outcome = next
		case "refresh":
			if a.refreshModelCatalogsForMismatchFor(ctx, sessionEmail, need.Model) == 0 {
				_, _ = fmt.Fprintln(a.Err, "agy-swap: all backup model catalogs were already checked within the last 5m.")
			}
			next := a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, s.opts.Profile, need, autoSwapNow())
			if next.Swapped || next.Status == "circuit_open" {
				return next, false, false
			}
			if next.Status != "model_mismatch" || next.Mismatch == nil {
				canWait := next.WaitSeconds > 0 && next.WaitSeconds <= maxWait &&
					oneOf(next.Status, "dwell_wait", "hourly_budget_exceeded", "daily_budget_exceeded", "no_candidate", "all_exhausted_wait")
				return next, canWait, false
			}
			outcome = next
		default:
			return outcome, false, false
		}
	}
}
