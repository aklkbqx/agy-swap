package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (a *Application) resolveOrAttemptAutoSwapFor(ctx context.Context, sessionEmail, profileName string, need autoSwapNeed, now time.Time) autoSwapOutcome {
	callerProvidedNow := !now.IsZero()
	if lockPath := autoSwapLockPath(a.paths.ConfigDir); lockPath != "" {
		if ensurePrivateDir(filepath.Dir(lockPath)) == nil {
			if lock, err := acquireFileLock(lockPath); err == nil {
				defer func() { _ = lock.Close() }()
			}
		}
	}
	if !callerProvidedNow {
		now = autoSwapNow().UTC()
	}
	settings, err := a.loadSettings()
	if err != nil {
		return autoSwapOutcome{Status: "error", Reason: err.Error()}
	}
	settings, err = normalizeSettings(settings)
	if err != nil {
		return autoSwapOutcome{Status: "error", Reason: err.Error()}
	}
	a.applyQuotaSettings(settings)
	accounts, err := a.store.Load(true)
	if err != nil {
		return autoSwapOutcome{Status: "error", Reason: err.Error()}
	}
	state := a.loadAutoSwapState()
	if halt, stopped := a.checkResolveCircuitOrTos(settings.AutoSwap, accounts, &state, now); stopped {
		a.traceJournal("resolve", "pre_check", sessionEmail, "", halt.Status, 0, 0, map[string]any{
			"reason": halt.Reason,
		})
		return halt
	}

	diskToken := a.credentials.Current(ctx)
	diskActive := a.activeEmail(ctx, accounts, diskToken)
	storedActive := a.credentials.StoredActiveEmail()
	if res, handled := a.resolveManualOrDiskAdoption(ctx, settings, accounts, state, sessionEmail, diskActive, profileName, need, now); handled {
		a.traceJournal("resolve", "manual_or_adopt", sessionEmail, res.TargetEmail, res.Status, 0, 0, map[string]any{
			"disk_active": diskActive,
			"reason":      res.Reason,
		})
		return res
	}
	if restored, ok := a.tryRestoreLastSwapEmailForSession(ctx, settings, accounts, state, sessionEmail, diskActive, profileName, need, false, now); ok {
		a.traceJournal("resolve", "restore_last_swap", sessionEmail, restored.TargetEmail, restored.Status, 0, 0, map[string]any{
			"reason": restored.Reason,
		})
		return restored
	}

	var outcome autoSwapOutcome
	sessionMatchesSavedDisk := false
	if diskActive != "" && sessionEmail != "" && strings.EqualFold(diskActive, sessionEmail) {
		_, sessionMatchesSavedDisk = accounts.Get(diskActive)
	}
	diskHijacked := !sessionMatchesSavedDisk && isDiskTokenHijackedForSessionAt(accounts, state, diskToken, diskActive, storedActive, now)
	skipDwell := !sessionMatchesSavedDisk && isDiskAccountUnsavedOrHijacked(accounts, state, diskToken, diskActive, sessionEmail)
	triggerEmail := firstString(sessionEmail, diskActive)
	// Do not silently bypass rapidPostSwap429Window on skipDwell or diskActive
	// drift unless disk was actually hijacked away from the expected account.
	triggeredOnActive := !diskHijacked && (sessionEmail == "" || strings.EqualFold(sessionEmail, state.LastSwapEmail) || strings.EqualFold(diskActive, sessionEmail))
	switch {
	case sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail):
		outcome = a.attemptGuardrailedAutoSwapWithOptions(ctx, diskActive, sessionEmail, profileName, need, now, triggeredOnActive, skipDwell)
	case skipDwell:
		outcome = a.attemptGuardrailedAutoSwapWithOptions(ctx, firstString(diskActive, sessionEmail), sessionEmail, profileName, need, now, triggeredOnActive, true)
	default:
		outcome = a.attemptGuardrailedAutoSwapWithOptions(ctx, triggerEmail, "", profileName, need, now, true, false)
	}
	if !outcome.Swapped && (outcome.Status == "no_candidate" || outcome.Status == "dwell_wait") && settings.AutoSwap.ModelPolicy == "allow-fallback" && need.checksModel(accounts) {
		if !diskHijacked && sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) && a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, diskActive, sessionEmail, profileName, need, true, adoptFloorLowWater, true, now) {
			return autoSwapOutcome{
				Swapped:     true,
				Adopted:     true,
				Fallback:    true,
				TargetEmail: diskActive,
				Status:      "adopted",
				Reason:      fmt.Sprintf("adopted active fallback account %s (already switched from %s)", diskActive, sessionEmail),
			}
		}
		if restored, ok := a.tryRestoreLastSwapEmailForSession(ctx, settings, accounts, state, sessionEmail, diskActive, profileName, need, true, now); ok {
			return restored
		}
	}
	return outcome
}

func (a *Application) checkResolveCircuitOrTos(cfg AutoSwapConfig, accounts *Accounts, state *AutoSwapState, now time.Time) (autoSwapOutcome, bool) {
	if state.CircuitOpen {
		return autoSwapOutcome{
			Status: "circuit_open",
			Reason: fmt.Sprintf("auto-swap circuit breaker is open (%s); run 'agy-swap auto-swap reset' after reviewing accounts", firstString(state.CircuitReason, "safety halt")),
		}, true
	}
	if cfg.HaltOnTosViolation {
		for _, email := range accounts.Order {
			if accountIsSuspended(accounts.ByEmail[email]) {
				reason := "suspended account detected: " + email
				a.tripAutoSwapCircuit(state, now, reason)
				return autoSwapOutcome{Status: "circuit_open", Reason: reason}, true
			}
		}
	}
	return autoSwapOutcome{}, false
}

func (n autoSwapNeed) isCrossActiveFamilyFor(acc Account) bool {
	activeFam := strings.ToLower(strings.TrimSpace(n.ActiveModelFamily))
	errFam := strings.ToLower(strings.TrimSpace(n.Family))
	if activeFam == "" || errFam == "" {
		return false
	}
	return !familiesOverlap(acc, activeFam, errFam)
}

func (n autoSwapNeed) allowsLowWaterFallback() bool {
	return strings.EqualFold(strings.TrimSpace(n.Class), string(agyErrClassQuota))
}

func accountHasDualFamilyHeadroom(acc Account, cfg AutoSwapConfig, need autoSwapNeed, now time.Time) bool {
	return accountHasDualFamilyHeadroomWithFloor(acc, cfg, need, adoptFloorLowWater, now)
}

func accountHasDualFamilyHeadroomWithFloor(acc Account, cfg AutoSwapConfig, need autoSwapNeed, floor adoptFloorMode, now time.Time) bool {
	activeFam := strings.ToLower(strings.TrimSpace(need.ActiveModelFamily))
	if activeFam == "" {
		return true
	}
	errFam := strings.ToLower(strings.TrimSpace(need.Family))
	if errFam != "" && familiesOverlap(acc, activeFam, errFam) {
		return true
	}
	if acc == nil {
		return false
	}
	if wait, hasWait := accountCooldown(acc, now, activeFam); hasWait && wait > 0 {
		return false
	}
	pct, known := accountFamilyRemainingPctAt(acc, activeFam, now)
	if !known {
		return false
	}
	if floor == adoptFloorPositive {
		return pct > 0
	}
	return pct > float64(cfg.SwitchOutPct)
}

const manualSwitchLockTTL = 15 * time.Minute

func isManualSwitchActiveOnDisk(state AutoSwapState, diskActive string) bool {
	return isManualSwitchActiveOnDiskAt(state, diskActive, autoSwapNow())
}

func isManualSwitchActiveOnDiskAt(state AutoSwapState, diskActive string, now time.Time) bool {
	manualEmail := normalizeEmail(state.LastManualSwitchEmail)
	if manualEmail == "" || !strings.EqualFold(normalizeEmail(diskActive), manualEmail) {
		return false
	}
	manualAt, errManual := parseUTC(state.LastManualSwitchAt)
	if errManual != nil {
		return false
	}
	if !now.IsZero() && now.Sub(manualAt) >= manualSwitchLockTTL {
		return false
	}
	if strings.TrimSpace(state.LastSwapAt) != "" {
		swapAt, errSwap := parseUTC(state.LastSwapAt)
		if errSwap == nil && swapAt.After(manualAt) {
			return false
		}
	}
	return true
}

func isManualSwitchSupersedingLastSwap(state AutoSwapState, diskActive string) bool {
	manualEmail := normalizeEmail(state.LastManualSwitchEmail)
	if manualEmail == "" || !strings.EqualFold(normalizeEmail(diskActive), manualEmail) {
		return false
	}
	manualAt, errManual := parseUTC(state.LastManualSwitchAt)
	if errManual != nil {
		return false
	}
	if strings.TrimSpace(state.LastSwapAt) != "" {
		swapAt, errSwap := parseUTC(state.LastSwapAt)
		if errSwap == nil && swapAt.After(manualAt) {
			return false
		}
	}
	return true
}

type adoptFloorMode int

const (
	adoptFloorSwitchIn adoptFloorMode = iota
	adoptFloorLowWater
	adoptFloorPositive
)

func (a *Application) resolveManualOrDiskAdoption(
	ctx context.Context,
	settings AppSettings,
	accounts *Accounts,
	state AutoSwapState,
	sessionEmail, diskActive, profileName string,
	need autoSwapNeed,
	now time.Time,
) (autoSwapOutcome, bool) {
	if sessionEmail == "" || diskActive == "" || strings.EqualFold(diskActive, sessionEmail) {
		return autoSwapOutcome{}, false
	}
	var diskToken, storedActive string
	if a != nil && a.credentials != nil {
		diskToken = a.credentials.Current(ctx)
		storedActive = a.credentials.StoredActiveEmail()
	}
	if isDiskTokenHijackedForSessionAt(accounts, state, diskToken, diskActive, storedActive, now) {
		return autoSwapOutcome{}, false
	}
	if isManualSwitchActiveOnDiskAt(state, diskActive, now) {
		if a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, diskActive, sessionEmail, profileName, need, false, adoptFloorPositive, true, now) {
			return autoSwapOutcome{
				Swapped:     true,
				Adopted:     true,
				TargetEmail: diskActive,
				Status:      "adopted",
				Reason:      fmt.Sprintf("adopted active account %s (already switched from %s)", diskActive, sessionEmail),
			}, true
		}
		if settings.AutoSwap.ModelPolicy == "allow-fallback" && need.checksModel(accounts) &&
			a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, diskActive, sessionEmail, profileName, need, true, adoptFloorPositive, true, now) {
			return autoSwapOutcome{
				Swapped:     true,
				Adopted:     true,
				Fallback:    true,
				TargetEmail: diskActive,
				Status:      "adopted",
				Reason:      fmt.Sprintf("adopted manually selected fallback account %s (already switched from %s)", diskActive, sessionEmail),
			}, true
		}
		return autoSwapOutcome{
			Swapped: false,
			Status:  "manual_switch_pause",
			Reason:  fmt.Sprintf("disk account %s was manually selected and is not usable; pausing without overwriting disk", diskActive),
		}, true
	}
	if a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, diskActive, sessionEmail, profileName, need, false, adoptFloorLowWater, true, now) {
		return autoSwapOutcome{
			Swapped:     true,
			Adopted:     true,
			TargetEmail: diskActive,
			Status:      "adopted",
			Reason:      fmt.Sprintf("adopted active account %s (already switched from %s)", diskActive, sessionEmail),
		}, true
	}
	return autoSwapOutcome{}, false
}

func (a *Application) isAdoptableAccount(ctx context.Context, settings AppSettings, accounts *Accounts, email string, need autoSwapNeed, now time.Time) bool {
	return a.isAdoptableAccountWithPolicy(ctx, settings, accounts, email, need, false, now)
}

func (a *Application) isAdoptableAccountWithPolicy(ctx context.Context, settings AppSettings, accounts *Accounts, email string, need autoSwapNeed, allowModelFallback bool, now time.Time) bool {
	return a.isAdoptableAccountForSession(ctx, settings, accounts, email, "", "", need, allowModelFallback, now)
}

func (a *Application) isAdoptableAccountForSession(ctx context.Context, settings AppSettings, accounts *Accounts, email, sessionEmail, profileName string, need autoSwapNeed, allowModelFallback bool, now time.Time) bool {
	return a.isAdoptableAccountForSessionWithFloor(ctx, settings, accounts, email, sessionEmail, profileName, need, allowModelFallback, adoptFloorSwitchIn, now)
}

func (a *Application) isAdoptableAccountForSessionWithFloor(ctx context.Context, settings AppSettings, accounts *Accounts, email, sessionEmail, profileName string, need autoSwapNeed, allowModelFallback bool, floor adoptFloorMode, now time.Time) bool {
	return a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, nil, email, sessionEmail, profileName, need, allowModelFallback, floor, true, now)
}

func (a *Application) isAdoptableAccountForSessionWithOptions(ctx context.Context, settings AppSettings, accounts *Accounts, state *AutoSwapState, email, sessionEmail, profileName string, need autoSwapNeed, allowModelFallback bool, floor adoptFloorMode, allowRefresh bool, now time.Time) bool {
	if accounts == nil || strings.TrimSpace(email) == "" {
		return false
	}
	if !inRecommendationScope(settings, profileName, "", email) {
		return false
	}
	acc, ok := accounts.Get(email)
	if !ok || accountIsProtected(acc) || accountIsSuspended(acc) || accountTokenReauthRequired(acc) || (settings.AutoSwap.ExcludeFreeTier && accountIsFreeTier(acc)) {
		return false
	}
	if _, inelig := accountEligibility(acc); inelig {
		return false
	}
	if state != nil && state.accountCooldownRemaining(email, now) > 0 {
		return false
	}
	sessionTierRank := -1
	if sessionEmail != "" {
		if sessAcc, sessOK := accounts.Get(sessionEmail); sessOK && sessAcc != nil {
			sessionTierRank = accountTierRank(sessAcc)
		}
	}
	staleWindow := candidateStaleWindow(settings)
	checkModel := need.checksModel(accounts)
	age, hasSnap := candidateQuotaAge(acc, now)
	if settings.AutoSwap.TierPolicy == "same-tier-only" && sessionTierRank >= 0 && accountTierRank(acc) != sessionTierRank {
		if hasSnap || resolveAccountTier(acc).Class != tierClassUnknown {
			return false
		}
	}
	if !allowRefresh {
		if wait, hasWait := accountCooldown(acc, now, need.Family); hasWait && wait > 0 {
			return false
		}
		if checkModel && !allowModelFallback {
			match := accountModelMatch(acc, need.Model)
			if match == modelMatchDisabled || match == modelMatchAbsent {
				if modelCatalogFresh(acc, now) {
					return false
				}
			} else if settings.AutoSwap.ModelPolicy != "allow-fallback" && match != modelMatchAvailable && modelCatalogFresh(acc, now) {
				return false
			}
		}
		if !hasSnap || age > staleWindow {
			return true
		}
	} else {
		needsCatalog := checkModel && !allowModelFallback && !modelCatalogFresh(acc, now)
		if (!hasSnap || age > staleWindow || needsCatalog) && a.quota != nil {
			refreshed, failure := a.refreshReactiveCandidateLocked(ctx, accounts, email, checkModel && !allowModelFallback, staleWindow, now)
			if failure != "" || refreshed == nil {
				return false
			}
			// Refresh may outlive a profile edit. Check membership again before adoption.
			if profileName != "" {
				current, err := a.loadSettings()
				if err != nil || !inRecommendationScope(current, profileName, "", email) {
					return false
				}
			}
			acc = refreshed
		}
		if checkModel && !allowModelFallback {
			match := accountModelMatch(acc, need.Model)
			if settings.AutoSwap.ModelPolicy != "allow-fallback" {
				if match != modelMatchAvailable {
					return false
				}
			} else if match == modelMatchDisabled || match == modelMatchAbsent {
				return false
			}
		}
	}
	if !freshCandidateQuota(acc, now, staleWindow) || accountIsProtected(acc) || accountIsSuspended(acc) || accountTokenReauthRequired(acc) {
		return false
	}
	if _, ineligAfter := accountEligibility(acc); ineligAfter {
		return false
	}
	if settings.AutoSwap.ExcludeFreeTier && accountIsFreeTier(acc) {
		return false
	}
	if settings.AutoSwap.TierPolicy == "same-tier-only" && sessionTierRank >= 0 && accountTierRank(acc) != sessionTierRank {
		return false
	}
	if state != nil && state.accountCooldownRemaining(email, now) > 0 {
		return false
	}
	wait, hasWait := accountCooldown(acc, now, need.Family)
	pct, known := accountFamilyRemainingPctAt(acc, need.Family, now)
	if (hasWait && wait > 0) || !known {
		return false
	}
	switch floor {
	case adoptFloorPositive:
		if pct <= 0 {
			return false
		}
	case adoptFloorLowWater:
		if pct <= float64(settings.AutoSwap.SwitchOutPct) {
			return false
		}
	default:
		if pct < float64(settings.AutoSwap.SwitchInPct) {
			return false
		}
	}
	return accountHasDualFamilyHeadroomWithFloor(acc, settings.AutoSwap, need, floor, now)
}

func (a *Application) tryRestoreLastSwapEmailForSession(ctx context.Context, settings AppSettings, accounts *Accounts, state AutoSwapState, sessionEmail, diskActive, profileName string, need autoSwapNeed, allowModelFallback bool, now time.Time) (autoSwapOutcome, bool) {
	lastEmail := normalizeEmail(state.LastSwapEmail)
	if lastEmail == "" || strings.EqualFold(lastEmail, sessionEmail) || strings.EqualFold(diskActive, lastEmail) {
		return autoSwapOutcome{}, false
	}
	if diskActive != "" && (isManualSwitchActiveOnDiskAt(state, diskActive, now) || isManualSwitchSupersedingLastSwap(state, diskActive)) {
		return autoSwapOutcome{}, false
	}
	// If disk and the running session agree on a saved account (e.g. an intentional
	// manual switch), do not yank disk back to an older LastSwapEmail behind the
	// normal candidate-ranking and runtime-state persistence path.
	if diskActive != "" && sessionEmail != "" && strings.EqualFold(diskActive, sessionEmail) {
		if _, diskSaved := accounts.Get(diskActive); diskSaved {
			return autoSwapOutcome{}, false
		}
	}
	if !a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, lastEmail, sessionEmail, profileName, need, allowModelFallback, adoptFloorLowWater, true, now) {
		return autoSwapOutcome{}, false
	}
	acc, settings, err := a.recheckAutoSwapTarget(ctx, sessionEmail, lastEmail, profileName, need, now, allowModelFallback, adoptFloorLowWater)
	if err != nil {
		return autoSwapOutcome{}, false
	}
	token, err := a.accountToken(ctx, acc)
	if err != nil || strings.TrimSpace(token) == "" {
		return autoSwapOutcome{}, false
	}
	reloadMode := settings.IDE.ReloadMode
	if reloadMode == "app-restart" {
		reloadMode = "hub-restart"
	}
	if !a.applyAccountWithAsyncIDE(ctx, token, lastEmail, reloadMode) {
		return autoSwapOutcome{}, false
	}
	// Preserve existing LastSwapAt on restore so re-applying a drifted token does
	// not re-arm rapidPostSwap429Window or reset min_dwell_seconds.
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if strings.TrimSpace(state.LastSwapAt) == "" {
		state.LastSwapAt = isoTime(now.UTC())
	}
	state.LastSwapEmail = lastEmail
	state.LastSwapFamily = strings.ToLower(strings.TrimSpace(need.Family))
	state.LastManualSwitchAt = ""
	state.LastManualSwitchEmail = ""
	a.saveAutoSwapState(state)
	return autoSwapOutcome{
		Swapped:     true,
		Adopted:     true,
		Fallback:    allowModelFallback,
		TargetEmail: lastEmail,
		Status:      "adopted",
		Reason:      fmt.Sprintf("restored active account %s (disk held %s)", lastEmail, firstString(diskActive, "unsaved session")),
	}, true
}

func isDiskTokenHijacked(accounts *Accounts, state AutoSwapState, diskToken, diskActive string) bool {
	return isDiskTokenHijackedForSession(accounts, state, diskToken, diskActive, "")
}

func isDiskTokenHijackedForSession(accounts *Accounts, state AutoSwapState, diskToken, diskActive, storedActive string) bool {
	return isDiskTokenHijackedForSessionAt(accounts, state, diskToken, diskActive, storedActive, autoSwapNow())
}

func isDiskTokenHijackedForSessionAt(accounts *Accounts, state AutoSwapState, diskToken, diskActive, storedActive string, now time.Time) bool {
	if accounts == nil {
		return false
	}
	diskSaved := false
	if diskActive != "" {
		_, diskSaved = accounts.Get(diskActive)
	}
	if diskToken != "" && (diskActive == "" || !diskSaved) {
		return true
	}
	if storedActive != "" && diskActive != "" && !strings.EqualFold(diskActive, storedActive) {
		return true
	}
	if state.LastManualSwitchEmail != "" && isManualSwitchActiveOnDiskAt(state, state.LastManualSwitchEmail, now) &&
		diskActive != "" && !strings.EqualFold(diskActive, state.LastManualSwitchEmail) {
		return true
	}
	if (isManualSwitchActiveOnDiskAt(state, diskActive, now) || isManualSwitchSupersedingLastSwap(state, diskActive)) && (storedActive == "" || strings.EqualFold(diskActive, storedActive)) {
		return false
	}
	if state.LastSwapEmail != "" && diskActive != "" {
		if _, lastSaved := accounts.Get(state.LastSwapEmail); lastSaved && !strings.EqualFold(diskActive, state.LastSwapEmail) {
			return true
		}
	}
	return false
}

func isDiskAccountUnsavedOrHijacked(accounts *Accounts, state AutoSwapState, diskToken, diskActive, sessionEmail string) bool {
	if accounts == nil {
		return false
	}
	if diskActive != "" && sessionEmail != "" && strings.EqualFold(diskActive, sessionEmail) {
		if _, diskSaved := accounts.Get(diskActive); diskSaved {
			return false
		}
	}
	if isDiskTokenHijacked(accounts, state, diskToken, diskActive) {
		return true
	}
	if sessionEmail != "" {
		if _, sessSaved := accounts.Get(sessionEmail); !sessSaved {
			return true
		}
	}
	return false
}

// tripAutoSwapCircuitLocked acquires the auto-swap lock, persists
// CircuitOpen=true on disk, and ensures concurrent terminals see the halt.
func (a *Application) tripAutoSwapCircuitLocked(now time.Time, reason string) {
	if a == nil {
		return
	}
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
	state := a.loadAutoSwapState()
	a.tripAutoSwapCircuit(&state, now, reason)
}

// markAccountVerifyRequired persists a verify_required eligibility record for
// email so quota polling and auto-swap exclude it until the owner verifies.
func (a *Application) markAccountVerifyRequired(email, message string, now time.Time) bool {
	return a.markAccountEligibility(email, "VALIDATION_REQUIRED", firstString(strings.TrimSpace(message), "Account verification required"), false, now)
}

func (a *Application) markAccountSuspended(email, message string, now time.Time) bool {
	return a.markAccountEligibility(email, "TOS_VIOLATION", firstString(strings.TrimSpace(message), "Account suspended"), true, now)
}

func (a *Application) markAccountEligibility(email, reason, message string, suspended bool, now time.Time) bool {
	if a == nil || a.store == nil || strings.TrimSpace(email) == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rec := (&eligibilityError{
		Reason:    reason,
		Message:   message,
		Suspended: suspended,
	}).record(now.UTC())
	for attempt := 0; attempt < 2; attempt++ {
		accounts, err := a.store.Load(false)
		if err != nil || accounts == nil {
			return false
		}
		acc, ok := accounts.Get(email)
		if !ok || acc == nil {
			return false
		}
		acc["eligibility"] = rec
		accounts.Set(email, acc)
		saveErr := a.store.Save(accounts)
		if saveErr == nil {
			return true
		}
		if !errors.Is(saveErr, errStoreConflict) {
			return false
		}
	}
	return false
}

func accountFamilyRemainingPct(account Account, family string) (float64, bool) {
	return accountFamilyRemainingPctAt(account, family, autoSwapNow())
}

func accountFamilyRemainingPctAt(account Account, family string, now time.Time) (float64, bool) {
	return bestSharedPoolRemainingPctAt(account, family, now)
}

func rawAccountFamilyRemainingPct(account Account, family string) (float64, bool) {
	return accountFamilyRemainingPctAt(account, family, time.Time{})
}

func (p *autoSwapPool) recordFallbackIfReady(email string, acc Account, cfg AutoSwapConfig, need autoSwapNeed, match modelMatch, now time.Time) {
	if wait, hasWait := accountCooldown(acc, now, need.Family); hasWait && wait > 0 {
		return
	}
	if pct, known := accountFamilyRemainingPctAt(acc, need.Family, now); known && pct < float64(cfg.SwitchInPct) {
		return
	}
	if !accountHasDualFamilyHeadroomOrUnfetched(acc, cfg, need, now) {
		return
	}
	p.addFallback(modelMismatchCandidateForAt(email, acc, need.Family, match, 0, now))
}

func accountHasDualFamilyHeadroomOrUnfetched(acc Account, cfg AutoSwapConfig, need autoSwapNeed, now time.Time) bool {
	if accountHasDualFamilyHeadroom(acc, cfg, need, now) {
		return true
	}
	activeFam := strings.ToLower(strings.TrimSpace(need.ActiveModelFamily))
	if activeFam == "" {
		return true
	}
	if _, known := accountFamilyRemainingPctAt(acc, activeFam, now); known {
		return false
	}
	if rawPct, rawKnown := rawAccountFamilyRemainingPct(acc, activeFam); rawKnown {
		return rawPct > float64(cfg.SwitchOutPct)
	}
	return true
}

func (a *Application) collectAutoSwapCandidates(cfg AutoSwapConfig, accounts *Accounts, settings AppSettings, activeEmail, excludeEmail, profileName string, need autoSwapNeed, now time.Time) autoSwapPool {
	return a.collectAutoSwapCandidatesWithState(cfg, accounts, settings, nil, activeEmail, excludeEmail, profileName, need, now)
}

func (a *Application) collectAutoSwapCandidatesWithState(cfg AutoSwapConfig, accounts *Accounts, settings AppSettings, state *AutoSwapState, activeEmail, excludeEmail, profileName string, need autoSwapNeed, now time.Time) autoSwapPool {
	family := need.Family
	checkModel := need.checksModel(accounts)
	tierRefEmail := firstString(excludeEmail, activeEmail)
	activeTierRank := -1
	if activeAcc, ok := accounts.ByEmail[tierRefEmail]; ok && activeAcc != nil {
		activeTierRank = accountTierRank(activeAcc)
	}
	pool := autoSwapPool{
		candidates:     make([]autoSwapCandidate, 0, accounts.Len()),
		activeTierRank: activeTierRank,
	}
	for idx, email := range accounts.Order {
		if excludeEmail != "" && strings.EqualFold(email, excludeEmail) {
			continue
		}
		isUnadoptedDiskActive := excludeEmail != "" && activeEmail != "" &&
			!strings.EqualFold(activeEmail, excludeEmail) && strings.EqualFold(email, activeEmail)
		if !isUnadoptedDiskActive && strings.EqualFold(email, activeEmail) {
			continue
		}
		if !inRecommendationScope(settings, profileName, "", email) {
			pool.recordRejected(email, "profile_scope")
			continue
		}
		acc := accounts.ByEmail[email]
		if accountIsProtected(acc) {
			pool.recordRejected(email, "protected")
			continue
		}
		if accountIsSuspended(acc) {
			pool.recordRejected(email, "suspended")
			continue
		}
		if accountTokenReauthRequired(acc) {
			pool.recordRejected(email, "reauth_required")
			continue
		}
		if _, ineligible := accountEligibility(acc); ineligible {
			pool.recordRejected(email, "ineligible")
			continue
		}
		if cfg.ExcludeFreeTier && accountIsFreeTier(acc) {
			pool.recordRejected(email, "free_tier")
			continue
		}
		rank := accountTierRank(acc)
		age, hasSnap := candidateQuotaAge(acc, now)
		if cfg.TierPolicy == "same-tier-only" && activeTierRank >= 0 && rank != activeTierRank {
			if hasSnap || resolveAccountTier(acc).Class != tierClassUnknown {
				pool.recordRejected(email, "tier_policy")
				continue
			}
		}
		// Check model support BEFORE cooldown so accounts that cannot run
		// need.Model never pollute shortestCooldown for same-model waits.
		match := modelMatchUnknown
		modelOK := false
		if checkModel {
			match = accountModelMatch(acc, need.Model)
			if match == modelMatchDisabled || match == modelMatchAbsent {
				if !modelCatalogFresh(acc, now) && !isUnadoptedDiskActive {
					// Demote stale (>6h) negative catalog so verification lazily refreshes
					// newly entitled models instead of permanent lock-out.
					match = modelMatchUnknown
				} else {
					pool.modelSkipped++
					pool.recordRejected(email, "model_mismatch")
					pool.recordFallbackIfReady(email, acc, cfg, need, match, now)
					continue
				}
			}
			if isUnadoptedDiskActive {
				if match == modelMatchUnknown && cfg.ModelPolicy != "allow-fallback" {
					pool.unknownCount++
					pool.recordFallbackIfReady(email, acc, cfg, need, match, now)
				}
				pool.recordRejected(email, "unadopted_disk_active")
				continue
			}
			modelOK = match == modelMatchAvailable
		} else if isUnadoptedDiskActive {
			pool.recordRejected(email, "unadopted_disk_active")
			continue
		}
		staleWindow := candidateStaleWindow(settings)
		if hasSnap && age <= staleWindow && !accountHasDualFamilyHeadroom(acc, cfg, need, now) {
			pool.recordRejected(email, "headroom")
			continue
		}
		if wait, hasWait := accountCooldown(acc, now, family); hasWait && wait > 0 {
			if a != nil && a.quota != nil && canProbeStaleAuto429Cooldown(acc, family, now) {
				age = staleWindow + time.Second
			} else {
				if !hasSnap || accountHasDualFamilyHeadroom(acc, cfg, need, now) {
					recordShortestCooldown(&pool.shortestCooldown, wait)
					if checkModel {
						pool.addCooldownSame(modelMismatchCandidateForAt(email, acc, family, match, wait, now))
					}
				}
				pool.recordRejected(email, fmt.Sprintf("cooldown:%s", wait.Round(time.Second)))
				continue
			}
		}
		if stateWait := state.accountCooldownRemaining(email, now); stateWait > 0 {
			recordShortestCooldown(&pool.shortestCooldown, stateWait)
			if checkModel {
				pool.addCooldownSame(modelMismatchCandidateForAt(email, acc, family, match, stateWait, now))
			}
			pool.recordRejected(email, fmt.Sprintf("state_cooldown:%s", stateWait.Round(time.Second)))
			continue
		}
		pct, known := accountFamilyRemainingPctAt(acc, family, now)
		pool.candidates = append(pool.candidates, autoSwapCandidate{
			email: email, tierRank: rank,
			tierScore:  tierPriorityScore(activeTierRank, rank, cfg.TierPolicy, cfg.PreferPaidTiers),
			modelOK:    modelOK,
			modelMatch: match,
			pct:        pct, known: known, age: age, hasSnap: hasSnap, orderIdx: idx,
		})
	}
	sortAutoSwapCandidates(pool.candidates, checkModel)
	return pool
}

func sortAutoSwapCandidates(candidates []autoSwapCandidate, checkModel bool) {
	sort.Slice(candidates, func(i, j int) bool {
		if checkModel && candidates[i].modelOK != candidates[j].modelOK {
			return candidates[i].modelOK // proven to run the model beats an unknown catalog
		}
		if candidates[i].tierScore != candidates[j].tierScore {
			return candidates[i].tierScore < candidates[j].tierScore
		}
		if candidates[i].known != candidates[j].known {
			return candidates[i].known
		}
		if candidates[i].pct != candidates[j].pct {
			return candidates[i].pct > candidates[j].pct
		}
		return candidates[i].orderIdx < candidates[j].orderIdx
	})
}

// verifyCandidateAccount refreshes a stale/missing snapshot or model catalog,
// enforces suspended/eligibility/tier gates, and trips the circuit breaker on
// TOS suspension or repeated auth/eligibility failures.
func (a *Application) verifyCandidateAccount(
	ctx context.Context,
	cfg AutoSwapConfig,
	accounts *Accounts,
	batch *quotaRefreshBatch,
	state *AutoSwapState,
	activeTierRank int,
	email string,
	needsRefresh bool,
	forceModels bool,
	attemptFailures *int,
	now time.Time,
) (Account, bool, *autoSwapOutcome) {
	acc := accounts.ByEmail[email]
	if needsRefresh && a.quota != nil {
		var failure string
		if batch != nil {
			if err := batch.refreshOne(ctx, email, false, forceModels); err != nil {
				failure = err.Error()
			}
		} else {
			failures := a.quota.RefreshEmails(ctx, accounts, []string{email})
			failure = failures[email]
		}
		if accountIsSuspended(accounts.ByEmail[email]) {
			if cfg.HaltOnTosViolation {
				reason := "suspended account discovered during candidate check: " + email
				a.tripAutoSwapCircuit(state, now, reason)
				return nil, false, &autoSwapOutcome{Status: "circuit_open", Reason: reason}
			}
			return nil, false, nil
		}
		if failure != "" {
			if a.isAutoSwapFailureTrigger(failure) {
				*attemptFailures++
				state.ConsecutiveFailures = *attemptFailures
				if *attemptFailures >= 2 {
					reason := fmt.Sprintf("%d consecutive candidate auth/eligibility failures (latest %s: %s)", *attemptFailures, email, failure)
					a.tripAutoSwapCircuit(state, now, reason)
					return nil, false, &autoSwapOutcome{Status: "circuit_open", Reason: reason}
				}
			}
			return nil, false, nil
		}
		acc = accounts.ByEmail[email]
	}
	if acc == nil {
		return nil, false, nil
	}
	if accountIsSuspended(acc) {
		if cfg.HaltOnTosViolation {
			reason := "suspended account detected: " + email
			a.tripAutoSwapCircuit(state, now, reason)
			return nil, false, &autoSwapOutcome{Status: "circuit_open", Reason: reason}
		}
		return nil, false, nil
	}
	if accountTokenReauthRequired(acc) {
		return nil, false, nil
	}
	if _, ineligible := accountEligibility(acc); ineligible {
		*attemptFailures++
		if *attemptFailures >= 2 {
			reason := fmt.Sprintf("%d consecutive ineligible candidates", *attemptFailures)
			a.tripAutoSwapCircuit(state, now, reason)
			return nil, false, &autoSwapOutcome{Status: "circuit_open", Reason: reason}
		}
		return nil, false, nil
	}
	if (cfg.ExcludeFreeTier && accountIsFreeTier(acc)) ||
		(cfg.TierPolicy == "same-tier-only" && activeTierRank >= 0 && accountTierRank(acc) != activeTierRank) {
		return nil, false, nil
	}
	return acc, true, nil
}

func (a *Application) pickVerifiedAutoSwapCandidate(ctx context.Context, cfg AutoSwapConfig, settings AppSettings, accounts *Accounts, state *AutoSwapState, pool *autoSwapPool, need autoSwapNeed, now time.Time) (string, *autoSwapOutcome) {
	family := need.Family
	checkModel := need.checksModel(accounts)
	strictModel := checkModel && cfg.ModelPolicy != "allow-fallback"
	staleWindow := candidateStaleWindow(settings)
	attemptFailures := 0
	var batch *quotaRefreshBatch
	if a.quota != nil {
		batch = a.quota.newRefreshBatch(accounts)
		defer batch.flush(ctx)
	}
	allowLowWater := need.allowsLowWaterFallback()
	var lowWater []autoSwapCandidate
	for _, cand := range pool.candidates {
		acc := accounts.ByEmail[cand.email]
		needsCatalog := checkModel && !modelCatalogFresh(acc, now)
		needsRefresh := !cand.hasSnap || cand.age > staleWindow || needsCatalog
		verified, ok, circuitErr := a.verifyCandidateAccount(ctx, cfg, accounts, batch, state, pool.activeTierRank, cand.email, needsRefresh, needsCatalog, &attemptFailures, now)
		if circuitErr != nil {
			return "", circuitErr
		}
		if !ok || accountIsProtected(verified) || !freshCandidateQuota(verified, now, staleWindow) {
			continue
		}
		match := modelMatchUnknown
		modelOK := false
		if checkModel {
			match = accountModelMatch(verified, need.Model)
			if match == modelMatchDisabled || match == modelMatchAbsent {
				pool.modelSkipped++
				pool.recordFallbackIfReady(cand.email, verified, cfg, need, match, now)
				continue
			}
			if strictModel && match != modelMatchAvailable {
				pool.unknownCount++
				pool.recordFallbackIfReady(cand.email, verified, cfg, need, match, now)
				continue
			}
			modelOK = match == modelMatchAvailable
		}
		if !accountHasDualFamilyHeadroom(verified, cfg, need, now) {
			continue
		}
		if wait, hasWait := accountCooldown(verified, now, family); hasWait && wait > 0 {
			recordShortestCooldown(&pool.shortestCooldown, wait)
			if checkModel {
				pool.addCooldownSame(modelMismatchCandidateForAt(cand.email, verified, family, match, wait, now))
			}
			continue
		}
		pct, known := accountFamilyRemainingPctAt(verified, family, now)
		if !known {
			continue
		}
		if pct >= float64(cfg.SwitchInPct) {
			return cand.email, nil
		}
		if allowLowWater && pct > float64(cfg.SwitchOutPct) {
			lowWater = append(lowWater, autoSwapCandidate{
				email:     cand.email,
				tierRank:  cand.tierRank,
				tierScore: cand.tierScore,
				modelOK:   modelOK,
				pct:       pct,
				known:     known,
				orderIdx:  cand.orderIdx,
			})
		}
	}
	if allowLowWater && len(lowWater) > 0 {
		sortLowWaterCandidates(lowWater, checkModel)
		return lowWater[0].email, nil
	}
	return "", nil
}

func sortLowWaterCandidates(lowWater []autoSwapCandidate, checkModel bool) {
	sort.Slice(lowWater, func(i, j int) bool {
		if checkModel && lowWater[i].modelOK != lowWater[j].modelOK {
			return lowWater[i].modelOK
		}
		if lowWater[i].pct != lowWater[j].pct {
			return lowWater[i].pct > lowWater[j].pct
		}
		if lowWater[i].tierScore != lowWater[j].tierScore {
			return lowWater[i].tierScore < lowWater[j].tierScore
		}
		return lowWater[i].orderIdx < lowWater[j].orderIdx
	})
}

func (a *Application) rankFallbackCandidates(cfg AutoSwapConfig, accounts *Accounts, pool *autoSwapPool) []autoSwapCandidate {
	if accounts == nil || pool == nil || len(pool.fallbacks) == 0 {
		return nil
	}
	orderByEmail := make(map[string]int, len(accounts.Order))
	for i, email := range accounts.Order {
		orderByEmail[strings.ToLower(email)] = i
	}
	ranked := make([]autoSwapCandidate, 0, len(pool.fallbacks))
	for _, fb := range pool.fallbacks {
		acc, ok := accounts.Get(fb.Email)
		if !ok || acc == nil {
			continue
		}
		rank := accountTierRank(acc)
		ranked = append(ranked, autoSwapCandidate{
			email:      fb.Email,
			tierRank:   rank,
			tierScore:  tierPriorityScore(pool.activeTierRank, rank, cfg.TierPolicy, cfg.PreferPaidTiers),
			modelMatch: fb.Match,
			pct:        fb.Pct,
			known:      fb.Known,
			orderIdx:   orderByEmail[strings.ToLower(fb.Email)],
		})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].tierScore != ranked[j].tierScore {
			return ranked[i].tierScore < ranked[j].tierScore
		}
		if ranked[i].known != ranked[j].known {
			return ranked[i].known
		}
		if ranked[i].pct != ranked[j].pct {
			return ranked[i].pct > ranked[j].pct
		}
		return ranked[i].orderIdx < ranked[j].orderIdx
	})
	return ranked
}

func (a *Application) pickVerifiedFallbackCandidate(
	ctx context.Context,
	cfg AutoSwapConfig,
	settings AppSettings,
	accounts *Accounts,
	state *AutoSwapState,
	pool *autoSwapPool,
	need autoSwapNeed,
	now time.Time,
) (string, *autoSwapOutcome) {
	ranked := a.rankFallbackCandidates(cfg, accounts, pool)
	if len(ranked) == 0 {
		return "", nil
	}
	staleWindow := candidateStaleWindow(settings)
	attemptFailures := 0
	var batch *quotaRefreshBatch
	if a.quota != nil {
		batch = a.quota.newRefreshBatch(accounts)
		defer batch.flush(ctx)
	}
	for _, cand := range ranked {
		acc := accounts.ByEmail[cand.email]
		if acc == nil {
			continue
		}
		age, hasSnap := candidateQuotaAge(acc, now)
		verified, ok, circuitErr := a.verifyCandidateAccount(ctx, cfg, accounts, batch, state, pool.activeTierRank, cand.email, !hasSnap || age > staleWindow, false, &attemptFailures, now)
		if circuitErr != nil {
			return "", circuitErr
		}
		if !ok || accountIsProtected(verified) || !freshCandidateQuota(verified, now, staleWindow) {
			continue
		}
		if wait, hasWait := accountCooldown(verified, now, need.Family); hasWait && wait > 0 {
			continue
		}
		if !accountHasDualFamilyHeadroom(verified, cfg, need, now) {
			continue
		}
		if pct, known := accountFamilyRemainingPctAt(verified, need.Family, now); !known || pct < float64(cfg.SwitchInPct) {
			continue
		}
		return cand.email, nil
	}
	return "", nil
}
