package app

import (
	"context"
	"time"
)

const (
	proactiveVerifyMaxProbes   = 3
	proactiveVerifyFreshWindow = 5 * time.Minute
)

// proactiveSwapPossible is a dry run of the auto-swap guardrails for a swap
// the supervisor would start on its own, before the active account runs out.
// It reads the stored accounts and swap state only: it never refreshes quota,
// trips the circuit breaker, or records anything. A stale candidate counts as
// usable because the real attempt refreshes it first.
func (a *Application) proactiveSwapPossible(activeEmail, profileName string, need autoSwapNeed, now time.Time) bool {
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
	if _, stopped, _ := autoSwapGateCheck(cfg, accounts, state, activeEmail, need.Family, true, now); stopped {
		return false
	}
	pool := a.collectAutoSwapCandidates(cfg, accounts, settings, activeEmail, "", profileName, need, now)
	requireConfirmed := need.checksModel(accounts) && cfg.ModelPolicy != "allow-fallback"
	staleWindow := candidateStaleWindow(settings)
	for _, cand := range pool.candidates {
		if requireConfirmed && !cand.modelOK {
			if cand.modelMatch != modelMatchUnknown || modelCatalogFresh(accounts.ByEmail[cand.email], now) {
				continue
			}
		}
		if !cand.hasSnap || cand.age > staleWindow {
			return true
		}
		if cand.known && cand.pct >= float64(cfg.SwitchInPct) {
			return true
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
	if accounts == nil {
		var loadErr error
		accounts, loadErr = a.store.Load(false)
		if loadErr != nil || accounts == nil {
			return false
		}
	}
	if _, stopped, _ := autoSwapGateCheck(cfg, accounts, state, activeEmail, need.Family, true, now); stopped {
		return false
	}
	pool := a.collectAutoSwapCandidates(cfg, accounts, settings, activeEmail, "", profileName, need, now)
	if len(pool.candidates) == 0 {
		return false
	}
	checkModel := need.checksModel(accounts)
	requireConfirmed := checkModel && cfg.ModelPolicy != "allow-fallback"
	freshWindow := minDuration(candidateStaleWindow(settings), proactiveVerifyFreshWindow)
	for _, cand := range pool.candidates {
		acc := accounts.ByEmail[cand.email]
		if !cand.hasSnap || cand.age > freshWindow {
			continue
		}
		if requireConfirmed && (!cand.modelOK || !modelCatalogFresh(acc, now)) {
			continue
		}
		if cand.known && cand.pct >= float64(cfg.SwitchInPct) {
			return true
		}
	}
	if a.quota == nil {
		return false
	}
	a.applyQuotaSettings(settings)
	return a.verifyProactiveCandidatesOnEdge(ctx, cfg, accounts, pool, need, checkModel, requireConfirmed, freshWindow, now)
}

func (a *Application) verifyProactiveCandidatesOnEdge(ctx context.Context, cfg AutoSwapConfig, accounts *Accounts, pool autoSwapPool, need autoSwapNeed, checkModel, requireConfirmed bool, freshWindow time.Duration, now time.Time) bool {
	batch := a.quota.newRefreshBatch(accounts)
	defer batch.flush(ctx)
	probes := 0
	for _, cand := range pool.candidates {
		if probes >= proactiveVerifyMaxProbes || ctx.Err() != nil {
			break
		}
		acc := accounts.ByEmail[cand.email]
		needsCatalog := checkModel && (!modelCatalogFresh(acc, now) || (requireConfirmed && !cand.modelOK))
		needsQuota := !cand.hasSnap || cand.age > freshWindow
		if !needsQuota && !needsCatalog {
			continue
		}
		probes++
		if err := batch.refreshOne(ctx, cand.email, false, needsCatalog); err != nil {
			acc = accounts.ByEmail[cand.email]
			if cfg.HaltOnTosViolation && accountIsSuspended(acc) {
				return false
			}
			continue
		}
		acc = accounts.ByEmail[cand.email]
		if acc == nil || accountIsSuspended(acc) {
			if cfg.HaltOnTosViolation && accountIsSuspended(acc) {
				return false
			}
			continue
		}
		if _, ineligible := accountEligibility(acc); ineligible {
			continue
		}
		if (cfg.ExcludeFreeTier && accountIsFreeTier(acc)) ||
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
		if pct, known := accountFamilyRemainingPct(acc, need.Family); known && pct >= float64(cfg.SwitchInPct) {
			return true
		}
	}
	return false
}
