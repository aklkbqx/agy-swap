package app

import (
	"context"
	"path/filepath"
	"strings"
	"time"
)

const (
	proactiveVerifyMaxProbes   = 3
	proactiveVerifyFreshWindow = 5 * time.Minute
)

func (a *Application) isProactiveBlockedByManualSwitch(ctx context.Context, accounts *Accounts, state AutoSwapState, cfg AutoSwapConfig, activeEmail string, now time.Time) bool {
	if a == nil || a.credentials == nil || accounts == nil || strings.TrimSpace(state.LastManualSwitchEmail) == "" {
		return false
	}
	diskActive := localActiveEmail(accounts, a.credentials.Current(ctx))
	if !isManualSwitchActiveOnDiskAt(state, diskActive, now) {
		return false
	}
	if activeEmail != "" && !strings.EqualFold(diskActive, activeEmail) {
		return true
	}
	return manualDwellActive(state, diskActive, cfg, now)
}

func manualDwellActive(state AutoSwapState, diskActive string, cfg AutoSwapConfig, now time.Time) bool {
	if !isManualSwitchActiveOnDiskAt(state, diskActive, now) {
		return false
	}
	if cfg.MinDwellSeconds > 0 {
		if manualAt, err := parseUTC(state.LastManualSwitchAt); err == nil && now.Sub(manualAt) < time.Duration(cfg.MinDwellSeconds)*time.Second {
			return true
		}
	}
	return false
}

// proactiveSwapPossible is a dry run of the auto-swap guardrails for a swap
// the supervisor would start on its own, before the active account runs out.
// It reads the stored accounts and swap state only: it never refreshes quota,
// trips the circuit breaker, or records anything. A stale candidate counts as
// usable because the real attempt refreshes it first.
func (a *Application) proactiveSwapPossible(activeEmail, profileName string, need autoSwapNeed, now time.Time) bool {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	settings, err := a.loadSettings()
	if err != nil {
		return false
	}
	cfg := settings.AutoSwap
	state := a.loadAutoSwapState()
	if state.CircuitOpen {
		return false
	}
	accounts, err := a.store.Load(false)
	if err != nil || accounts == nil {
		return false
	}
	if a.isProactiveBlockedByManualSwitch(context.Background(), accounts, state, cfg, activeEmail, now) {
		return false
	}
	if _, stopped, _ := autoSwapGateCheck(cfg, accounts, state, activeEmail, need.Family, true, now); stopped {
		return false
	}
	checkModel := need.checksModel(accounts)
	requireConfirmed := checkModel && cfg.ModelPolicy != "allow-fallback"
	allowFallbackPrompt := checkModel && cfg.ModelPolicy == "allow-fallback"
	if a.credentials != nil && activeEmail != "" {
		diskToken := a.credentials.Current(context.Background())
		diskActive := localActiveEmail(accounts, diskToken)
		storedActive := a.credentials.StoredActiveEmail()
		if diskActive != "" && !strings.EqualFold(diskActive, activeEmail) && !isDiskTokenHijackedForSessionAt(accounts, state, diskToken, diskActive, storedActive, now) {
			if a.isAdoptableAccountForSessionWithOptions(context.Background(), settings, accounts, &state, diskActive, activeEmail, profileName, need, false, adoptFloorLowWater, false, now) ||
				(allowFallbackPrompt && a.isAdoptableAccountForSessionWithOptions(context.Background(), settings, accounts, &state, diskActive, activeEmail, profileName, need, true, adoptFloorLowWater, false, now)) {
				return true
			}
		}
	}
	pool := a.collectAutoSwapCandidates(cfg, accounts, settings, activeEmail, "", profileName, need, now)
	staleWindow := candidateStaleWindow(settings)
	for _, cand := range pool.candidates {
		acc := accounts.ByEmail[cand.email]
		if isAccountReauthRequired(acc) {
			continue
		}
		if requireConfirmed && !cand.modelOK {
			if cand.modelMatch != modelMatchUnknown || modelCatalogFresh(acc, now) {
				continue
			}
		}
		if !cand.hasSnap || cand.age > staleWindow {
			return true
		}
		if cand.known && cand.pct >= float64(cfg.SwitchInPct) && accountHasDualFamilyHeadroom(acc, cfg, need, now) {
			return true
		}
	}
	if allowFallbackPrompt {
		for _, fb := range pool.fallbacks {
			acc, ok := accounts.Get(fb.Email)
			if !ok || acc == nil || isAccountReauthRequired(acc) {
				continue
			}
			age, hasSnap := candidateQuotaAge(acc, now)
			if !hasSnap || age > staleWindow {
				return true
			}
			if fb.Known && fb.Pct >= float64(cfg.SwitchInPct) && accountHasDualFamilyHeadroom(acc, cfg, need, now) {
				return true
			}
		}
	}
	return false
}

// ensureProactiveSwapReady verifies that at least one backup candidate is live-ready
// before injecting proactive /compact, lazily verifying up to 3 stale/unknown top
// candidates under per-email singleflight lock with 1 hoisted hot-cache write.
func (a *Application) ensureProactiveSwapReady(ctx context.Context, accounts *Accounts, settings AppSettings, activeEmail string, now time.Time) bool {
	return a.ensureProactiveSwapReadyFor(ctx, accounts, settings, activeEmail, "", autoSwapNeed{}, now)
}

func (a *Application) ensureProactiveSwapReadyFor(ctx context.Context, accounts *Accounts, settings AppSettings, activeEmail, profileName string, need autoSwapNeed, now time.Time) bool {
	if a == nil || a.store == nil {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	norm, err := normalizeSettings(settings)
	if err != nil {
		return false
	}
	settings = norm
	cfg := settings.AutoSwap
	state := a.loadAutoSwapState()
	if state.CircuitOpen {
		return false
	}
	loadedFromDisk := false
	if accounts == nil {
		var loadErr error
		accounts, loadErr = a.store.Load(false)
		if loadErr != nil || accounts == nil {
			return false
		}
		loadedFromDisk = true
	}
	if a.isProactiveBlockedByManualSwitch(ctx, accounts, state, cfg, activeEmail, now) {
		return false
	}
	if _, stopped, _ := autoSwapGateCheck(cfg, accounts, state, activeEmail, need.Family, true, now); stopped {
		return false
	}
	checkModel := need.checksModel(accounts)
	requireConfirmed := checkModel && cfg.ModelPolicy != "allow-fallback"
	allowFallbackPrompt := checkModel && cfg.ModelPolicy == "allow-fallback"
	if a.credentials != nil && activeEmail != "" {
		diskToken := a.credentials.Current(ctx)
		diskActive := localActiveEmail(accounts, diskToken)
		storedActive := a.credentials.StoredActiveEmail()
		if diskActive != "" && !strings.EqualFold(diskActive, activeEmail) && !isDiskTokenHijackedForSessionAt(accounts, state, diskToken, diskActive, storedActive, now) {
			if a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, diskActive, activeEmail, profileName, need, false, adoptFloorLowWater, true, now) ||
				(allowFallbackPrompt && a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, diskActive, activeEmail, profileName, need, true, adoptFloorLowWater, true, now)) {
				return true
			}
		}
	}
	pool := a.collectAutoSwapCandidatesWithState(cfg, accounts, settings, &state, activeEmail, "", profileName, need, now)
	if len(pool.candidates) == 0 && (!allowFallbackPrompt || len(pool.fallbacks) == 0) {
		return false
	}
	freshWindow := minDuration(candidateStaleWindow(settings), proactiveVerifyFreshWindow)
	for _, cand := range pool.candidates {
		acc := accounts.ByEmail[cand.email]
		if isAccountReauthRequired(acc) {
			continue
		}
		if !cand.hasSnap || cand.age > freshWindow {
			continue
		}
		if requireConfirmed && (!cand.modelOK || !modelCatalogFresh(acc, now)) {
			continue
		}
		if cand.known && cand.pct >= float64(cfg.SwitchInPct) && accountHasDualFamilyHeadroom(acc, cfg, need, now) {
			return true
		}
	}
	if allowFallbackPrompt {
		for _, fb := range pool.fallbacks {
			acc, ok := accounts.Get(fb.Email)
			if !ok || acc == nil || isAccountReauthRequired(acc) {
				continue
			}
			age, hasSnap := candidateQuotaAge(acc, now)
			if !hasSnap || age > freshWindow {
				continue
			}
			if wait, hasWait := accountCooldown(acc, now, need.Family); hasWait && wait > 0 {
				continue
			}
			if pct, known := accountFamilyRemainingPctAt(acc, need.Family, now); known && pct >= float64(cfg.SwitchInPct) && accountHasDualFamilyHeadroom(acc, cfg, need, now) {
				return true
			}
		}
	}
	if a.quota == nil {
		return false
	}
	a.applyQuotaSettings(settings)
	return a.verifyProactiveCandidatesOnEdge(ctx, cfg, accounts, pool, need, checkModel, requireConfirmed, allowFallbackPrompt, freshWindow, loadedFromDisk, now)
}

func acquireReactiveGuardLock(configDir string) (*fileLock, bool) {
	lockPath := reactiveGuardRefreshLockPath(configDir)
	if lockPath == "" || ensurePrivateDir(filepath.Dir(lockPath)) != nil {
		return nil, false
	}
	if lock, err := tryAcquireFileLock(lockPath); err == nil {
		return lock, false
	}
	lock, err := acquireFileLock(lockPath)
	if err != nil {
		return nil, false
	}
	return lock, true
}

func (a *Application) verifyProactiveCandidatesOnEdge(ctx context.Context, cfg AutoSwapConfig, accounts *Accounts, pool autoSwapPool, need autoSwapNeed, checkModel, requireConfirmed, allowFallbackPrompt bool, freshWindow time.Duration, loadedFromDisk bool, now time.Time) bool {
	ready, suspendedEmail := a.verifyProactiveCandidatesOnEdgeLocked(ctx, cfg, accounts, pool, need, checkModel, requireConfirmed, allowFallbackPrompt, freshWindow, loadedFromDisk, now)
	if suspendedEmail != "" && cfg.HaltOnTosViolation {
		// Persist CircuitOpen=true strictly after releasing .reactive-guard-refresh.lock
		// so lock ordering against .autoswap.lock remains acyclic.
		a.tripAutoSwapCircuitLocked(now, "suspended account detected: "+suspendedEmail)
		return false
	}
	return ready
}

func (a *Application) verifyProactiveCandidatesOnEdgeLocked(ctx context.Context, cfg AutoSwapConfig, accounts *Accounts, pool autoSwapPool, need autoSwapNeed, checkModel, requireConfirmed, allowFallbackPrompt bool, freshWindow time.Duration, loadedFromDisk bool, now time.Time) (bool, string) {
	lock, waited := acquireReactiveGuardLock(a.paths.ConfigDir)
	if lock != nil {
		defer func() { _ = lock.Close() }()
	}
	if ctx.Err() != nil {
		return false, ""
	}
	shouldRecheckDisk := waited
	if shouldRecheckDisk && a.loadAutoSwapState().CircuitOpen {
		return false, ""
	}
	var freshAccounts *Accounts
	if shouldRecheckDisk && a.store != nil {
		if loaded, err := a.store.Load(false); err == nil && loaded != nil {
			freshAccounts = loaded
		}
	}
	batch := a.quota.newRefreshBatch(accounts)
	defer batch.flush(ctx)
	probes := 0
	for _, cand := range pool.candidates {
		if probes >= proactiveVerifyMaxProbes || ctx.Err() != nil {
			break
		}
		acc := accounts.ByEmail[cand.email]
		if isAccountReauthRequired(acc) {
			continue
		}
		refreshedFromDisk := false
		if freshAccounts != nil {
			if freshAcc, ok := freshAccounts.Get(cand.email); ok && freshAcc != nil {
				accounts.Set(cand.email, freshAcc)
				acc = freshAcc
				if accountIsSuspended(acc) {
					if cfg.HaltOnTosViolation {
						return false, cand.email
					}
					continue
				}
				if isAccountReauthRequired(acc) {
					continue
				}
				age, hasSnap := candidateQuotaAge(acc, now)
				needsDiskCatalog := checkModel && !modelCatalogFresh(acc, now)
				if hasSnap && age <= freshWindow && !needsDiskCatalog {
					refreshedFromDisk = true
				}
			}
		}
		if !refreshedFromDisk {
			needsCatalog := checkModel && (!modelCatalogFresh(acc, now) || (requireConfirmed && !cand.modelOK))
			needsQuota := !cand.hasSnap || cand.age > freshWindow
			if !needsQuota && !needsCatalog {
				continue
			}
			probes++
			if err := batch.refreshOne(ctx, cand.email, false, needsCatalog); err != nil {
				acc = accounts.ByEmail[cand.email]
				if cfg.HaltOnTosViolation && accountIsSuspended(acc) {
					return false, cand.email
				}
				continue
			}
			acc = accounts.ByEmail[cand.email]
		}
		if acc == nil || accountIsSuspended(acc) {
			if cfg.HaltOnTosViolation && accountIsSuspended(acc) {
				return false, cand.email
			}
			continue
		}
		if _, ineligible := accountEligibility(acc); ineligible {
			continue
		}
		if isAccountReauthRequired(acc) {
			continue
		}
		if accountIsProtected(acc) || !freshCandidateQuota(acc, now, freshWindow) || (cfg.ExcludeFreeTier && accountIsFreeTier(acc)) ||
			(cfg.TierPolicy == "same-tier-only" && pool.activeTierRank >= 0 && accountTierRank(acc) != pool.activeTierRank) {
			continue
		}
		if checkModel {
			match := accountModelMatch(acc, need.Model)
			if match == modelMatchDisabled || match == modelMatchAbsent {
				continue
			}
			if requireConfirmed && match != modelMatchAvailable {
				continue
			}
		}
		if wait, hasWait := accountCooldown(acc, now, need.Family); hasWait && wait > 0 {
			continue
		}
		if !accountHasDualFamilyHeadroom(acc, cfg, need, now) {
			continue
		}
		if pct, known := accountFamilyRemainingPctAt(acc, need.Family, now); known && pct >= float64(cfg.SwitchInPct) {
			return true, ""
		}
	}
	if allowFallbackPrompt && len(pool.fallbacks) > 0 {
		return a.verifyProactiveFallbacksOnEdgeLocked(ctx, cfg, accounts, batch, freshAccounts, &pool, need, freshWindow, probes, now)
	}
	return false, ""
}

func (a *Application) verifyProactiveFallbacksOnEdgeLocked(
	ctx context.Context,
	cfg AutoSwapConfig,
	accounts *Accounts,
	batch *quotaRefreshBatch,
	freshAccounts *Accounts,
	pool *autoSwapPool,
	need autoSwapNeed,
	freshWindow time.Duration,
	probes int,
	now time.Time,
) (bool, string) {
	for _, fb := range a.rankFallbackCandidates(cfg, accounts, pool) {
		if probes >= proactiveVerifyMaxProbes || ctx.Err() != nil {
			break
		}
		acc := accounts.ByEmail[fb.email]
		if acc == nil || isAccountReauthRequired(acc) {
			continue
		}
		refreshedFromDisk := false
		if freshAccounts != nil {
			if freshAcc, ok := freshAccounts.Get(fb.email); ok && freshAcc != nil {
				accounts.Set(fb.email, freshAcc)
				acc = freshAcc
				if accountIsSuspended(acc) {
					if cfg.HaltOnTosViolation {
						return false, fb.email
					}
					continue
				}
				if isAccountReauthRequired(acc) {
					continue
				}
				age, hasSnap := candidateQuotaAge(acc, now)
				if hasSnap && age <= freshWindow {
					refreshedFromDisk = true
				}
			}
		}
		if !refreshedFromDisk {
			age, hasSnap := candidateQuotaAge(acc, now)
			if !hasSnap || age > freshWindow {
				probes++
				if err := batch.refreshOne(ctx, fb.email, false, false); err != nil {
					acc = accounts.ByEmail[fb.email]
					if cfg.HaltOnTosViolation && accountIsSuspended(acc) {
						return false, fb.email
					}
					continue
				}
				acc = accounts.ByEmail[fb.email]
			}
		}
		if acc == nil || accountIsSuspended(acc) {
			if cfg.HaltOnTosViolation && accountIsSuspended(acc) {
				return false, fb.email
			}
			continue
		}
		if _, ineligible := accountEligibility(acc); ineligible || isAccountReauthRequired(acc) {
			continue
		}
		if accountIsProtected(acc) || !freshCandidateQuota(acc, now, freshWindow) || (cfg.ExcludeFreeTier && accountIsFreeTier(acc)) ||
			(cfg.TierPolicy == "same-tier-only" && pool.activeTierRank >= 0 && accountTierRank(acc) != pool.activeTierRank) {
			continue
		}
		if wait, hasWait := accountCooldown(acc, now, need.Family); hasWait && wait > 0 {
			continue
		}
		if !accountHasDualFamilyHeadroom(acc, cfg, need, now) {
			continue
		}
		if pct, known := accountFamilyRemainingPctAt(acc, need.Family, now); known && pct >= float64(cfg.SwitchInPct) {
			return true, ""
		}
	}
	return false, ""
}
