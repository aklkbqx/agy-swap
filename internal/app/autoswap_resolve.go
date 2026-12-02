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
	a.applyQuotaSettings(settings)
	accounts, err := a.store.Load(true)
	if err != nil {
		return autoSwapOutcome{Status: "error", Reason: err.Error()}
	}
	state := a.loadAutoSwapState()
	if halt, stopped := a.checkResolveCircuitOrTos(settings.AutoSwap, accounts, &state, now); stopped {
		return halt
	}

	diskToken := a.credentials.Current(ctx)
	diskActive := a.activeEmail(ctx, accounts, diskToken)
	if sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) {
		if a.isAdoptableAccount(ctx, settings, accounts, diskActive, need, now) {
			return autoSwapOutcome{
				Swapped:     true,
				Adopted:     true,
				TargetEmail: diskActive,
				Status:      "adopted",
				Reason:      fmt.Sprintf("adopted active account %s (already switched from %s)", diskActive, sessionEmail),
			}
		}
	}
	if restored, ok := a.tryRestoreLastSwapEmail(ctx, settings, accounts, state, sessionEmail, diskActive, need, now); ok {
		return restored
	}

	var outcome autoSwapOutcome
	skipDwell := isDiskAccountUnsavedOrHijacked(accounts, state, diskToken, diskActive, sessionEmail)
	switch {
	case sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail):
		outcome = a.attemptGuardrailedAutoSwapWithOptions(ctx, diskActive, sessionEmail, profileName, need, now, false, skipDwell)
	case skipDwell:
		outcome = a.attemptGuardrailedAutoSwapWithOptions(ctx, firstString(diskActive, sessionEmail), sessionEmail, profileName, need, now, false, true)
	default:
		outcome = a.attemptGuardrailedAutoSwapWithOptions(ctx, firstString(sessionEmail, diskActive), "", profileName, need, now, true, false)
	}
	if !outcome.Swapped && outcome.Status == "no_candidate" && settings.AutoSwap.ModelPolicy == "allow-fallback" && need.checksModel(accounts) {
		if sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) && a.isAdoptableFallbackAccount(ctx, settings, accounts, diskActive, need, now) {
			return autoSwapOutcome{
				Swapped:     true,
				Adopted:     true,
				Fallback:    true,
				TargetEmail: diskActive,
				Status:      "adopted",
				Reason:      fmt.Sprintf("adopted active fallback account %s (already switched from %s)", diskActive, sessionEmail),
			}
		}
		if restored, ok := a.tryRestoreLastSwapEmailWithFallback(ctx, settings, accounts, state, sessionEmail, diskActive, need, true, now); ok {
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

func (a *Application) isAdoptableAccount(ctx context.Context, settings AppSettings, accounts *Accounts, email string, need autoSwapNeed, now time.Time) bool {
	return a.isAdoptableAccountWithPolicy(ctx, settings, accounts, email, need, false, now)
}

func (a *Application) isAdoptableFallbackAccount(ctx context.Context, settings AppSettings, accounts *Accounts, email string, need autoSwapNeed, now time.Time) bool {
	return a.isAdoptableAccountWithPolicy(ctx, settings, accounts, email, need, true, now)
}

func (a *Application) isAdoptableAccountWithPolicy(ctx context.Context, settings AppSettings, accounts *Accounts, email string, need autoSwapNeed, allowModelFallback bool, now time.Time) bool {
	if accounts == nil || strings.TrimSpace(email) == "" {
		return false
	}
	acc, ok := accounts.Get(email)
	if !ok || accountIsSuspended(acc) || (settings.AutoSwap.ExcludeFreeTier && accountIsFreeTier(acc)) {
		return false
	}
	if _, inelig := accountEligibility(acc); inelig {
		return false
	}
	staleWindow := candidateStaleWindow(settings)
	checkModel := need.checksModel(accounts)
	age, hasSnap := quotaAge(acc, now)
	needsCatalog := checkModel && !allowModelFallback && !modelCatalogFresh(acc, now)
	if (!hasSnap || age > staleWindow || needsCatalog) && a.quota != nil {
		refreshed, failure := a.refreshReactiveCandidateLocked(ctx, accounts, email, checkModel && !allowModelFallback, staleWindow, now)
		if failure != "" || refreshed == nil {
			return false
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
	if accountIsSuspended(acc) {
		return false
	}
	if _, ineligAfter := accountEligibility(acc); ineligAfter {
		return false
	}
	wait, hasWait := accountCooldown(acc, now, need.Family)
	pct, known := accountFamilyRemainingPct(acc, need.Family)
	return (!hasWait || wait <= 0) && (!known || pct >= float64(settings.AutoSwap.SwitchInPct))
}

func (a *Application) tryRestoreLastSwapEmail(ctx context.Context, settings AppSettings, accounts *Accounts, state AutoSwapState, sessionEmail, diskActive string, need autoSwapNeed, now time.Time) (autoSwapOutcome, bool) {
	return a.tryRestoreLastSwapEmailWithFallback(ctx, settings, accounts, state, sessionEmail, diskActive, need, false, now)
}

func (a *Application) tryRestoreLastSwapEmailWithFallback(ctx context.Context, settings AppSettings, accounts *Accounts, state AutoSwapState, sessionEmail, diskActive string, need autoSwapNeed, allowModelFallback bool, now time.Time) (autoSwapOutcome, bool) {
	lastEmail := normalizeEmail(state.LastSwapEmail)
	if lastEmail == "" || strings.EqualFold(lastEmail, sessionEmail) || strings.EqualFold(diskActive, lastEmail) {
		return autoSwapOutcome{}, false
	}
	if !a.isAdoptableAccountWithPolicy(ctx, settings, accounts, lastEmail, need, allowModelFallback, now) {
		return autoSwapOutcome{}, false
	}
	acc, ok := accounts.Get(lastEmail)
	if !ok {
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
	return autoSwapOutcome{
		Swapped:     true,
		Adopted:     true,
		Fallback:    allowModelFallback,
		TargetEmail: lastEmail,
		Status:      "adopted",
		Reason:      fmt.Sprintf("restored active account %s (disk held %s)", lastEmail, firstString(diskActive, "unsaved session")),
	}, true
}

func isDiskAccountUnsavedOrHijacked(accounts *Accounts, state AutoSwapState, diskToken, diskActive, sessionEmail string) bool {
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
	if state.LastSwapEmail != "" {
		if _, lastSaved := accounts.Get(state.LastSwapEmail); lastSaved && !strings.EqualFold(diskActive, state.LastSwapEmail) {
			return true
		}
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
	if a == nil || a.store == nil || strings.TrimSpace(email) == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rec := (&eligibilityError{
		Reason:    "VALIDATION_REQUIRED",
		Message:   firstString(strings.TrimSpace(message), "Account verification required"),
		Suspended: false,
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

func (p *autoSwapPool) recordFallbackIfReady(email string, acc Account, cfg AutoSwapConfig, family string, match modelMatch, now time.Time) {
	if wait, hasWait := accountCooldown(acc, now, family); hasWait && wait > 0 {
		return
	}
	if pct, known := accountFamilyRemainingPct(acc, family); known && pct < float64(cfg.SwitchInPct) {
		return
	}
	p.addFallback(modelMismatchCandidateFor(email, acc, family, match, 0))
}

func (a *Application) collectAutoSwapCandidates(cfg AutoSwapConfig, accounts *Accounts, settings AppSettings, activeEmail, excludeEmail, profileName string, need autoSwapNeed, now time.Time) autoSwapPool {
	family := need.Family
	checkModel := need.checksModel(accounts)
	allowed := map[string]bool{}
	if profileName != "" {
		for _, e := range scopedEligibleEmails(accounts, settings, profileName, "") {
			allowed[e] = true
		}
	}
	activeTierRank := -1
	if activeAcc, ok := accounts.ByEmail[activeEmail]; ok && activeAcc != nil {
		activeTierRank = accountTierRank(activeAcc)
	}
	pool := autoSwapPool{
		candidates:     make([]autoSwapCandidate, 0, accounts.Len()),
		activeTierRank: activeTierRank,
	}
	for idx, email := range accounts.Order {
		if strings.EqualFold(email, activeEmail) || (excludeEmail != "" && strings.EqualFold(email, excludeEmail)) {
			continue
		}
		if len(allowed) > 0 && !allowed[email] {
			continue
		}
		acc := accounts.ByEmail[email]
		if accountIsProtected(acc) || accountIsSuspended(acc) {
			continue
		}
		if _, ineligible := accountEligibility(acc); ineligible || (cfg.ExcludeFreeTier && accountIsFreeTier(acc)) {
			continue
		}
		rank := accountTierRank(acc)
		if cfg.TierPolicy == "same-tier-only" && activeTierRank >= 0 && rank != activeTierRank {
			continue
		}
		// Check model support BEFORE cooldown so accounts that cannot run
		// need.Model never pollute shortestCooldown for same-model waits.
		match := modelMatchUnknown
		modelOK := false
		if checkModel {
			match = accountModelMatch(acc, need.Model)
			if match == modelMatchDisabled || match == modelMatchAbsent {
				if !modelCatalogFresh(acc, now) {
					// Demote stale (>6h) negative catalog so verification lazily refreshes
					// newly entitled models instead of permanent lock-out.
					match = modelMatchUnknown
				} else {
					pool.modelSkipped++
					pool.recordFallbackIfReady(email, acc, cfg, family, match, now)
					continue
				}
			}
			modelOK = match == modelMatchAvailable
		}
		if wait, hasWait := accountCooldown(acc, now, family); hasWait && wait > 0 {
			recordShortestCooldown(&pool.shortestCooldown, wait)
			if checkModel {
				pool.addCooldownSame(modelMismatchCandidateFor(email, acc, family, match, wait))
			}
			continue
		}
		pct, known := accountFamilyRemainingPct(acc, family)
		age, hasSnap := quotaAge(acc, now)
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
			reason := "suspended account discovered during candidate check: " + email
			a.tripAutoSwapCircuit(state, now, reason)
			return nil, false, &autoSwapOutcome{Status: "circuit_open", Reason: reason}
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
		reason := "suspended account detected: " + email
		a.tripAutoSwapCircuit(state, now, reason)
		return nil, false, &autoSwapOutcome{Status: "circuit_open", Reason: reason}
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
	for _, cand := range pool.candidates {
		acc := accounts.ByEmail[cand.email]
		needsCatalog := checkModel && !modelCatalogFresh(acc, now)
		needsRefresh := !cand.hasSnap || cand.age > staleWindow || needsCatalog
		verified, ok, circuitErr := a.verifyCandidateAccount(ctx, cfg, accounts, batch, state, pool.activeTierRank, cand.email, needsRefresh, needsCatalog, &attemptFailures, now)
		if circuitErr != nil {
			return "", circuitErr
		}
		if !ok {
			continue
		}
		match := modelMatchUnknown
		if checkModel {
			match = accountModelMatch(verified, need.Model)
			if match == modelMatchDisabled || match == modelMatchAbsent {
				pool.modelSkipped++
				pool.recordFallbackIfReady(cand.email, verified, cfg, family, match, now)
				continue
			}
			if strictModel && match != modelMatchAvailable {
				pool.unknownCount++
				pool.recordFallbackIfReady(cand.email, verified, cfg, family, match, now)
				continue
			}
		}
		if wait, hasWait := accountCooldown(verified, now, family); hasWait && wait > 0 {
			recordShortestCooldown(&pool.shortestCooldown, wait)
			if checkModel {
				pool.addCooldownSame(modelMismatchCandidateFor(cand.email, verified, family, match, wait))
			}
			continue
		}
		if pct, known := accountFamilyRemainingPct(verified, family); !known || pct < float64(cfg.SwitchInPct) {
			continue
		}
		return cand.email, nil
	}
	return "", nil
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
		age, hasSnap := quotaAge(acc, now)
		verified, ok, circuitErr := a.verifyCandidateAccount(ctx, cfg, accounts, batch, state, pool.activeTierRank, cand.email, !hasSnap || age > staleWindow, false, &attemptFailures, now)
		if circuitErr != nil {
			return "", circuitErr
		}
		if !ok {
			continue
		}
		if wait, hasWait := accountCooldown(verified, now, need.Family); hasWait && wait > 0 {
			continue
		}
		if pct, known := accountFamilyRemainingPct(verified, need.Family); !known || pct < float64(cfg.SwitchInPct) {
			continue
		}
		return cand.email, nil
	}
	return "", nil
}
