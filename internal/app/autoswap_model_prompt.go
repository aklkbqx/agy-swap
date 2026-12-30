package app

import (
	"context"
	"errors"
	"fmt"
	"os"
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

func renderModelMismatchCard(summary modelMismatchSummary, timeout time.Duration, hasWait bool, selectedIdx int, p palette, width int, lang string, ascii bool) []string {
	if width <= 0 {
		width = 80
	}
	innerW := maxInt(18, width-3)
	labelW := minInt(11, maxInt(7, innerW/7))

	rows := []string{
		renderRunKVRow(p, tuiT(lang, "run_lbl_model"), p.White+p.Bold+cleanText(summary.RequiredModel)+p.Reset, labelW, innerW),
		renderRunKVRow(p, tuiT(lang, "run_lbl_status"), p.Yellow+"Not confirmed on ready backup accounts"+p.Reset, labelW, innerW),
	}
	if len(summary.CooldownSame) > 0 {
		cool := summary.CooldownSame[0]
		rows = append(rows, renderRunKVRow(p, tuiT(lang, "run_lbl_next"), p.White+cleanText(cool.Email)+p.Reset+" "+p.muted()+"(↺ "+formatWaitCountdown(cool.Wait)+")"+p.Reset, labelW, innerW))
	}
	rows = append(rows, "", p.muted()+p.Bold+tuiT(lang, "run_sec_options")+p.Reset)

	itemIdx := 0
	if hasWait {
		waitMeta := ""
		if len(summary.CooldownSame) > 0 {
			waitMeta = summary.CooldownSame[0].Email + " · ↺ " + formatWaitCountdown(summary.CooldownSame[0].Wait)
		}
		rows = append(rows, renderRunOptionRow(
			p,
			"[w]",
			tuiT(lang, "run_act_wait_model"),
			waitMeta,
			firstString(p.Blue, p.Cyan)+p.Bold+tuiT(lang, "run_default_tag")+p.Reset,
			selectedIdx == itemIdx,
			false,
			innerW,
		))
		itemIdx++
	}

	barW := minInt(10, maxInt(4, innerW/8))
	for i, fb := range summary.Fallbacks {
		var metaParts []string
		if fb.Tier != "" {
			metaParts = append(metaParts, fb.Tier)
		}
		switch fb.Match {
		case modelMatchUnknown:
			metaParts = append(metaParts, "catalog unverified")
		case modelMatchDisabled:
			metaParts = append(metaParts, "model disabled")
		case modelMatchAbsent:
			metaParts = append(metaParts, "model absent")
		}
		if len(fb.ModelsHint) > 0 {
			metaParts = append(metaParts, "has "+strings.Join(fb.ModelsHint, ", "))
		}
		keyTag := fmt.Sprintf("[%d]", i+1)
		if len(summary.Fallbacks) == 1 {
			keyTag = "[f]"
		}
		rows = append(rows, renderRunOptionRow(
			p,
			keyTag,
			fb.Email,
			strings.Join(metaParts, " · "),
			renderRunQuotaMeter(p, fb.Pct, fb.Known, barW),
			selectedIdx == itemIdx,
			false,
			innerW,
		))
		itemIdx++
	}

	rows = append(rows, renderRunOptionRow(
		p,
		"[q]",
		tuiT(lang, "run_act_stop"),
		"",
		"",
		selectedIdx == itemIdx,
		false,
		innerW,
	))

	rightTag := fmt.Sprintf("%s %ds", tuiT(lang, "run_auto_in"), maxInt(1, int(timeout.Seconds())))
	var footer []keyHint
	footer = append(footer, keyHint{"[↑↓]", tuiT(lang, "key_move"), 2}, keyHint{"[Enter]", tuiT(lang, "key_choose"), 3})
	if hasWait {
		footer = append(footer, keyHint{"[w]", tuiT(lang, "run_act_wait_model"), 5})
	}
	footer = append(footer, keyHint{"[r]", tuiT(lang, "run_act_refresh"), 5}, keyHint{"[q]", tuiT(lang, "run_act_stop"), 5})

	return renderRunCard(p, runCardSpec{
		Title:    tuiT(lang, "run_title_model_compat"),
		RightTag: rightTag,
		Tone:     runToneWarn,
		Rows:     rows,
		Footer:   footer,
		Width:    width,
		Lang:     lang,
	}, ascii)
}

func renderModelMismatchPrompt(summary modelMismatchSummary, timeout time.Duration, hasWait, color bool) string {
	p := makePalette(color)
	defIdx := 0
	if !hasWait {
		defIdx = len(summary.Fallbacks)
	}
	lines := renderModelMismatchCard(summary, timeout, hasWait, defIdx, p, 80, "en", tuiUseASCII(os.Getenv))
	return strings.Join(lines, "\n") + "\n"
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

func buildModelMismatchPromptItems(summary modelMismatchSummary, hasWait bool) ([]inlinePromptItem, map[string]string, int) {
	items := make([]inlinePromptItem, 0, len(summary.Fallbacks)+2)
	hotkeys := map[string]string{
		"r": "r",
		"q": "q",
	}
	if hasWait {
		items = append(items, inlinePromptItem{ID: "wait", Hotkey: "w"})
		hotkeys["w"] = "w"
	}
	if len(summary.Fallbacks) > 0 {
		hotkeys["f"] = "f"
	}
	for i, fb := range summary.Fallbacks {
		hk := strconv.Itoa(i + 1)
		items = append(items, inlinePromptItem{ID: "fallback:" + fb.Email, Hotkey: hk})
		hotkeys[hk] = hk
	}
	stopIdx := len(items)
	items = append(items, inlinePromptItem{ID: "stop", Hotkey: "q"})
	defIdx := stopIdx
	if hasWait {
		defIdx = 0
	}
	return items, hotkeys, defIdx
}

func modelMismatchChoiceFromPromptResult(res inlinePromptResult, summary modelMismatchSummary, hasWait bool) modelMismatchChoice {
	switch res.Kind {
	case "cancel":
		return modelMismatchChoice{Action: "stop"}
	case "timeout":
		return defaultModelMismatchChoice(hasWait)
	case "wake":
		return modelMismatchChoice{Action: "wake"}
	case "hotkey":
		if ch, ok := parseModelMismatchInput(res.Hotkey, summary, hasWait); ok {
			return ch
		}
	case "item":
		if res.ItemID == "wait" {
			return modelMismatchChoice{Action: "wait"}
		}
		if res.ItemID == "stop" {
			return modelMismatchChoice{Action: "stop"}
		}
		if strings.HasPrefix(res.ItemID, "fallback:") {
			return modelMismatchChoice{Action: "fallback", FallbackEmail: strings.TrimPrefix(res.ItemID, "fallback:")}
		}
	}
	return defaultModelMismatchChoice(hasWait)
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

	lang := normalizeTUILanguage(s.settings.UI.Language)
	reduced := isAutoSwapReducedMotion()
	if s.ui != nil {
		reduced = s.ui.reducedMotion
	}
	if !reduced && readerIsTerminalFile(a.In) && writerTerminal(a.Err) {
		items, hotkeys, defIdx := buildModelMismatchPromptItems(summary, hasWait)
		p := makePalette(a.color)
		ascii := tuiUseASCII(os.Getenv)
		res, err := runInlinePrompt(ctx, inlinePromptConfig{
			In:           a.In,
			Out:          a.Err,
			Interactive:  true,
			Items:        items,
			DefaultIndex: defIdx,
			Timeout:      timeout,
			WakeCheck:    wakeCheck,
			Hotkeys:      hotkeys,
			RenderFn: func(selected int, rem time.Duration, width int) []string {
				return renderModelMismatchCard(summary, rem, hasWait, selected, p, width, lang, ascii)
			},
		})
		if err == nil {
			choice := modelMismatchChoiceFromPromptResult(res, summary, hasWait)
			switch res.Kind {
			case "wake":
				a.emitRuntimeNotice(s, runToneSuccess, "compatible account detected; switching...", "")
			case "timeout":
				a.emitRuntimeNotice(s, runToneInfo, fmt.Sprintf("prompt timed out; selecting %s.", choice.Action), "")
			}
			return choice, nil
		}
		if !errors.Is(err, errInlinePromptNotTTY) {
			return modelMismatchChoice{}, err
		}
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
			a.emitRuntimeNotice(s, runToneSuccess, "compatible account detected; switching...", "")
			return modelMismatchChoice{Action: "wake"}, nil
		}
		if timedOut {
			choice := defaultModelMismatchChoice(hasWait)
			a.emitRuntimeNotice(s, runToneInfo, fmt.Sprintf("prompt timed out; selecting %s.", choice.Action), "")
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

func (a *Application) refreshModelCatalogsForMismatchFor(ctx context.Context, excludeEmail, requiredModel, profileName string) int {
	if a.quota == nil || a.store == nil {
		return 0
	}
	settings, loadErr := a.loadSettings()
	if loadErr != nil {
		return 0
	}
	a.applyQuotaSettings(settings)
	accs, err := a.store.Load(false)
	if err != nil || accs == nil {
		return 0
	}
	now := time.Now().UTC()
	var targets []string
	for _, email := range accs.Order {
		if strings.EqualFold(email, excludeEmail) || !inRecommendationScope(settings, profileName, "", email) {
			continue
		}
		acc := accs.ByEmail[email]
		if accountIsProtected(acc) || accountIsSuspended(acc) || isAccountReauthRequired(acc) {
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
func (a *Application) attemptExplicitFallbackSwap(ctx context.Context, activeEmail, targetEmail, profileName string, need autoSwapNeed, now time.Time) autoSwapOutcome {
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
	if !ok || acc == nil || !inRecommendationScope(settings, profileName, "", targetEmail) {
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
	age, hasSnap := candidateQuotaAge(acc, now)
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
	if accountIsProtected(acc) || !freshCandidateQuota(acc, now, staleWindow) {
		return autoSwapOutcome{Status: "no_candidate", Reason: "fallback account unavailable or quota unverified"}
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
	return a.commitAutoSwapTarget(ctx, cfg, profileName, accounts, state, activeEmail, targetEmail, need, now, wallStart, true)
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
			fb := a.attemptExplicitFallbackSwap(ctx, sessionEmail, choice.FallbackEmail, s.opts.Profile, need, autoSwapNow())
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
			if a.refreshModelCatalogsForMismatchFor(ctx, sessionEmail, need.Model, s.opts.Profile) == 0 {
				a.emitRuntimeNotice(s, runToneInfo, "all backup model catalogs were already checked within the last 5m.", "")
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
