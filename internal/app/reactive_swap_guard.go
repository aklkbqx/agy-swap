package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const reactiveGuardNegativeCooldown = 15 * time.Second

func reactiveGuardRefreshLockPath(configDir string) string {
	if strings.TrimSpace(configDir) == "" {
		return ""
	}
	return filepath.Join(configDir, ".reactive-guard-refresh.lock")
}

func (a *Application) refreshReactiveCandidateInBatch(
	ctx context.Context,
	batch *quotaRefreshBatch,
	accounts *Accounts,
	email string,
	checkModel bool,
	staleWindow time.Duration,
	now time.Time,
) (Account, string) {
	if lockPath := reactiveGuardRefreshLockPath(a.paths.ConfigDir); lockPath != "" {
		if ensurePrivateDir(filepath.Dir(lockPath)) == nil {
			if lock, err := acquireFileLock(lockPath); err == nil {
				defer func() { _ = lock.Close() }()
			}
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err().Error()
	}
	if a.store != nil {
		if cache, _ := a.store.LoadQuotaCache(); cache != nil {
			if entry, ok := cache.Accounts[normalizeEmail(email)]; ok && entry.QuotaSnapshot != nil {
				if acc, exists := accounts.Get(email); exists && acc != nil {
					tmp := copyAccount(acc)
					tmp["quota_snapshot"] = deepCopyMap(entry.QuotaSnapshot)
					age, hasSnap := quotaAge(tmp, now)
					needsCatalog := checkModel && !modelCatalogFresh(tmp, now)
					if hasSnap && age <= staleWindow && !needsCatalog {
						acc["quota_snapshot"] = deepCopyMap(entry.QuotaSnapshot)
						reconcileSnapshotLogLimits(acc)
						return acc, ""
					}
				}
			}
		}
		if fresh, err := a.store.Load(true); err == nil && fresh != nil {
			if freshAcc, ok := fresh.Get(email); ok && freshAcc != nil {
				age, hasSnap := quotaAge(freshAcc, now)
				needsCatalog := checkModel && !modelCatalogFresh(freshAcc, now)
				if hasSnap && age <= staleWindow && !needsCatalog {
					if accounts != nil {
						accounts.Set(email, freshAcc)
					}
					return freshAcc, ""
				}
			}
		}
	}
	if batch == nil {
		return a.refreshReactiveCandidateUnlocked(ctx, accounts, email)
	}
	acc, _ := accounts.Get(email)
	needsCatalog := checkModel && !modelCatalogFresh(acc, now)
	err := batch.refreshOne(ctx, email, false, needsCatalog)
	batch.flush(ctx)
	refreshed, _ := accounts.Get(email)
	if err != nil {
		return refreshed, err.Error()
	}
	return refreshed, ""
}

func (a *Application) refreshReactiveCandidateUnlocked(ctx context.Context, accounts *Accounts, email string) (Account, string) {
	targetAccounts := accounts
	if a.store != nil {
		if fresh, err := a.store.Load(true); err == nil && fresh != nil {
			targetAccounts = fresh
		}
	}
	failures := a.quota.RefreshEmails(ctx, targetAccounts, []string{email})
	refreshed, _ := targetAccounts.Get(email)
	if accounts != nil && refreshed != nil {
		accounts.Set(email, refreshed)
	}
	return refreshed, failures[email]
}

// refreshReactiveCandidateLocked serializes candidate refresh probes across
// concurrent terminals and skips duplicate network requests when another
// terminal already wrote a fresh snapshot/catalog to disk.
func (a *Application) refreshReactiveCandidateLocked(
	ctx context.Context,
	accounts *Accounts,
	email string,
	checkModel bool,
	staleWindow time.Duration,
	now time.Time,
) (Account, string) {
	return a.refreshReactiveCandidateInBatch(ctx, nil, accounts, email, checkModel, staleWindow, now)
}

// reactiveSwapDecision describes whether draining a live supervised session can
// recover, and carries the block status/reason when it cannot.
type reactiveSwapDecision struct {
	Feasible bool
	Status   string
	Reason   string
}

type reactiveGuardKey struct {
	class  agyErrorClass
	family string
	model  string
}

// reactiveGuardCache throttles repeated feasibility checks when the same error
// class/family/model is already known to have no viable backup account.
type reactiveGuardCache struct {
	blocked map[reactiveGuardKey]time.Time
}

func newReactiveGuardCache() *reactiveGuardCache {
	return &reactiveGuardCache{blocked: make(map[reactiveGuardKey]time.Time)}
}

func (c *reactiveGuardCache) isBlocked(k reactiveGuardKey, now time.Time) bool {
	if c == nil || len(c.blocked) == 0 {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	for existing, until := range c.blocked {
		if !now.Before(until) {
			delete(c.blocked, existing)
		}
	}
	until, ok := c.blocked[k]
	return ok && now.Before(until)
}

func (c *reactiveGuardCache) block(k reactiveGuardKey, now time.Time) {
	if c == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	c.blocked[k] = now.Add(reactiveGuardNegativeCooldown)
}

// canDrainForRecovery decides whether draining a live supervised child can
// actually lead to a recovery relaunch, preventing agy-swap from killing a live
// session only to print "Skipped" or "halted" and exit.
func (a *Application) canDrainForRecovery(
	ctx context.Context,
	s *runNowSession,
	prev recoveryHistory,
	sessionEmail string,
	info agyErrorInfo,
	label, family string,
	now time.Time,
) bool {
	return a.assessDrainForRecovery(ctx, s, prev, sessionEmail, info, label, family, now).Feasible
}

func (a *Application) assessDrainForRecovery(
	ctx context.Context,
	s *runNowSession,
	prev recoveryHistory,
	sessionEmail string,
	info agyErrorInfo,
	label, family string,
	now time.Time,
) reactiveSwapDecision {
	if a == nil || s == nil {
		return reactiveSwapDecision{Feasible: true}
	}
	if now.IsZero() {
		now = autoSwapNow()
	}
	step := decideRecovery(info.Class, prev, now)
	switch step {
	case recoveryHalt:
		return reactiveSwapDecision{Status: "halted", Reason: recoveryHaltReason(info.Class)}
	case recoveryRetry:
		return reactiveSwapDecision{Feasible: true}
	case recoveryRefresh:
		if sessionEmail != "" && a.quota != nil {
			return reactiveSwapDecision{Feasible: true}
		}
	}
	targetFamily := firstString(s.opts.Family, family)
	need := autoSwapNeed{Family: targetFamily, Model: firstString(label, info.Model)}
	return a.evaluateReactiveSwapFeasibilityWithTTY(ctx, s.settings, sessionEmail, s.opts.Profile, need, s.interactiveTTY, now)
}

// reactiveSwapFeasible checks whether switching accounts can succeed before the
// live child is drained. Unlike resolveOrAttemptAutoSwapFor, it never trips
// circuit state or writes credentials on disk.
func (a *Application) reactiveSwapFeasible(
	ctx context.Context,
	fallbackSettings AppSettings,
	sessionEmail, profileName string,
	need autoSwapNeed,
	now time.Time,
) bool {
	return a.evaluateReactiveSwapFeasibility(ctx, fallbackSettings, sessionEmail, profileName, need, now).Feasible
}

func (a *Application) evaluateReactiveSwapFeasibility(
	ctx context.Context,
	fallbackSettings AppSettings,
	sessionEmail, profileName string,
	need autoSwapNeed,
	now time.Time,
) reactiveSwapDecision {
	return a.evaluateReactiveSwapFeasibilityWithTTY(ctx, fallbackSettings, sessionEmail, profileName, need, false, now)
}

func (a *Application) evaluateReactiveSwapFeasibilityWithTTY(
	ctx context.Context,
	fallbackSettings AppSettings,
	sessionEmail, profileName string,
	need autoSwapNeed,
	interactiveTTY bool,
	now time.Time,
) reactiveSwapDecision {
	if a == nil || a.store == nil || a.credentials == nil {
		return reactiveSwapDecision{}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	settings := fallbackSettings
	if loaded, err := a.loadSettings(); err == nil {
		settings = loaded
	}
	if norm, err := normalizeSettings(settings); err == nil {
		settings = norm
	} else {
		return reactiveSwapDecision{Status: "error", Reason: err.Error()}
	}
	a.applyQuotaSettings(settings)
	cfg := settings.AutoSwap
	state := a.loadAutoSwapState()
	if state.CircuitOpen {
		return reactiveSwapDecision{
			Status: "circuit_open",
			Reason: fmt.Sprintf("auto-swap circuit breaker is open (%s); run 'agy-swap auto-swap reset' after reviewing accounts", firstString(state.CircuitReason, "safety halt")),
		}
	}
	accounts, err := a.store.Load(true)
	if err != nil {
		return reactiveSwapDecision{Status: "error", Reason: err.Error()}
	}
	if accounts == nil || accounts.Len() == 0 {
		return reactiveSwapDecision{Status: "no_candidate", Reason: "no eligible backup account available"}
	}
	if cfg.HaltOnTosViolation {
		for _, email := range accounts.Order {
			if accountIsSuspended(accounts.ByEmail[email]) {
				return reactiveSwapDecision{Status: "circuit_open", Reason: "suspended account detected: " + email}
			}
		}
	}

	maxWait := cfg.MaxWaitSeconds
	if maxWait <= 0 {
		maxWait = 7200
	}
	diskToken := a.credentials.Current(ctx)
	diskActive := a.activeEmail(ctx, accounts, diskToken)
	if sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) {
		if a.isAdoptableAccount(ctx, settings, accounts, diskActive, need, now) {
			return reactiveSwapDecision{Feasible: true}
		}
	}
	if lastEmail := normalizeEmail(state.LastSwapEmail); lastEmail != "" && !strings.EqualFold(lastEmail, sessionEmail) && !strings.EqualFold(diskActive, lastEmail) {
		if a.isAdoptableAccount(ctx, settings, accounts, lastEmail, need, now) {
			return reactiveSwapDecision{Feasible: true}
		}
	}

	skipDwell := isDiskAccountUnsavedOrHijacked(accounts, state, diskToken, diskActive, sessionEmail)
	activeEmail := firstString(sessionEmail, diskActive)
	excludeEmail := ""
	triggeredOnActive := true
	if sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) {
		activeEmail = diskActive
		excludeEmail = sessionEmail
		triggeredOnActive = false
	} else if skipDwell {
		activeEmail = firstString(diskActive, sessionEmail)
		excludeEmail = sessionEmail
		triggeredOnActive = false
	}

	gateOutcome, stopped, trip := autoSwapGateCheckWithOptions(cfg, accounts, state, activeEmail, need.Family, triggeredOnActive, skipDwell, now)
	if trip != "" {
		return reactiveSwapDecision{Status: "circuit_open", Reason: trip}
	}
	checkNow := now
	if stopped {
		if (gateOutcome.Status != "dwell_wait" && gateOutcome.Status != "hourly_budget_exceeded") ||
			gateOutcome.WaitSeconds <= 0 || gateOutcome.WaitSeconds > maxWait {
			return reactiveSwapDecision{Status: gateOutcome.Status, Reason: gateOutcome.Reason}
		}
		checkNow = now.Add(time.Duration(gateOutcome.WaitSeconds) * time.Second)
	}

	pool := a.collectAutoSwapCandidates(cfg, accounts, settings, activeEmail, excludeEmail, profileName, need, checkNow)
	staleWindow := candidateStaleWindow(settings)
	checkModel := need.checksModel(accounts)
	strictModel := checkModel && cfg.ModelPolicy != "allow-fallback"
	var batch *quotaRefreshBatch
	if a.quota != nil {
		batch = a.quota.newRefreshBatch(accounts)
		defer batch.flush(ctx)
	}
	if dec, decided := a.verifyReactivePrimaryCandidates(ctx, cfg, batch, accounts, &pool, need, checkModel, strictModel, staleWindow, now, checkNow); decided {
		return dec
	}
	if waitSec := cooldownWaitSeconds(pool.shortestCooldown); waitSec > 0 && waitSec <= maxWait {
		return reactiveSwapDecision{Feasible: true}
	}
	if checkModel && cfg.ModelPolicy == "allow-fallback" {
		if len(pool.fallbacks) > 0 {
			fbDec := a.evaluateReactiveFallbackFeasibility(ctx, cfg, batch, accounts, &pool, need, staleWindow, now, checkNow)
			if fbDec.Feasible || fbDec.Status != "" {
				return fbDec
			}
		}
		if sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) &&
			a.isAdoptableFallbackAccount(ctx, settings, accounts, diskActive, need, now) {
			return reactiveSwapDecision{Feasible: true}
		}
		if lastEmail := normalizeEmail(state.LastSwapEmail); lastEmail != "" &&
			!strings.EqualFold(lastEmail, sessionEmail) && !strings.EqualFold(diskActive, lastEmail) &&
			a.isAdoptableFallbackAccount(ctx, settings, accounts, lastEmail, need, now) {
			return reactiveSwapDecision{Feasible: true}
		}
	}
	if interactiveTTY && cfg.ModelPolicy == "ask" && len(pool.fallbacks) > 0 {
		return reactiveSwapDecision{Feasible: true}
	}
	if strictModel && (pool.modelSkipped > 0 || pool.unknownCount > 0 || len(pool.fallbacks) > 0) {
		return reactiveSwapDecision{Status: "model_mismatch", Reason: "no backup account can run " + need.Model}
	}
	reason := fmt.Sprintf("no candidate meets switch_in_pct (>= %d%%)", cfg.SwitchInPct)
	if len(pool.candidates) == 0 {
		if pool.modelSkipped > 0 {
			reason = "no backup account can run " + need.Model
		} else {
			reason = "no eligible backup account available"
		}
	}
	return reactiveSwapDecision{Status: "no_candidate", Reason: reason}
}

func (a *Application) verifyReactivePrimaryCandidates(ctx context.Context, cfg AutoSwapConfig, batch *quotaRefreshBatch, accounts *Accounts, pool *autoSwapPool, need autoSwapNeed, checkModel, strictModel bool, staleWindow time.Duration, now, checkNow time.Time) (reactiveSwapDecision, bool) {
	for _, cand := range pool.candidates {
		acc := accounts.ByEmail[cand.email]
		needsCatalog := checkModel && !modelCatalogFresh(acc, now)
		if cand.hasSnap && cand.age <= staleWindow && !needsCatalog {
			if cand.known && cand.pct >= float64(cfg.SwitchInPct) {
				if !strictModel || cand.modelOK {
					return reactiveSwapDecision{Feasible: true}, true
				}
				pool.unknownCount++
				pool.addFallback(modelMismatchCandidateFor(cand.email, acc, need.Family, cand.modelMatch, 0))
			}
			continue
		}
		if a.quota == nil {
			if !strictModel || cand.modelOK {
				return reactiveSwapDecision{Feasible: true}, true
			}
			pool.unknownCount++
			pool.addFallback(modelMismatchCandidateFor(cand.email, acc, need.Family, cand.modelMatch, 0))
			continue
		}
		refreshed, failure := a.refreshReactiveCandidateInBatch(ctx, batch, accounts, cand.email, checkModel, staleWindow, now)
		if ctx.Err() != nil {
			return reactiveSwapDecision{}, true
		}
		acc = refreshed
		if cfg.HaltOnTosViolation && accountIsSuspended(acc) {
			return reactiveSwapDecision{Status: "circuit_open", Reason: "suspended account detected: " + cand.email}, true
		}
		if failure != "" || acc == nil || accountIsSuspended(acc) {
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
				pool.modelSkipped++
				pool.recordFallbackIfReady(cand.email, acc, cfg, need.Family, match, checkNow)
				continue
			}
			if strictModel && match != modelMatchAvailable {
				pool.unknownCount++
				pool.recordFallbackIfReady(cand.email, acc, cfg, need.Family, match, checkNow)
				continue
			}
		}
		if wait, hasWait := accountCooldown(acc, checkNow, need.Family); hasWait && wait > 0 {
			recordShortestCooldown(&pool.shortestCooldown, wait)
			continue
		}
		if pct, known := accountFamilyRemainingPct(acc, need.Family); known && pct >= float64(cfg.SwitchInPct) {
			return reactiveSwapDecision{Feasible: true}, true
		}
	}
	return reactiveSwapDecision{}, false
}

func (a *Application) evaluateReactiveFallbackFeasibility(
	ctx context.Context,
	cfg AutoSwapConfig,
	batch *quotaRefreshBatch,
	accounts *Accounts,
	pool *autoSwapPool,
	need autoSwapNeed,
	staleWindow time.Duration,
	now, checkNow time.Time,
) reactiveSwapDecision {
	ranked := a.rankFallbackCandidates(cfg, accounts, pool)
	for _, cand := range ranked {
		acc := accounts.ByEmail[cand.email]
		if acc == nil {
			continue
		}
		age, hasSnap := quotaAge(acc, now)
		if hasSnap && age <= staleWindow {
			if pct, known := accountFamilyRemainingPct(acc, need.Family); known && pct >= float64(cfg.SwitchInPct) {
				if wait, hasWait := accountCooldown(acc, checkNow, need.Family); !hasWait || wait <= 0 {
					return reactiveSwapDecision{Feasible: true}
				}
			}
			continue
		}
		if a.quota == nil {
			if pct, known := accountFamilyRemainingPct(acc, need.Family); known && pct >= float64(cfg.SwitchInPct) {
				return reactiveSwapDecision{Feasible: true}
			}
			continue
		}
		refreshed, failure := a.refreshReactiveCandidateInBatch(ctx, batch, accounts, cand.email, false, staleWindow, now)
		if ctx.Err() != nil {
			return reactiveSwapDecision{}
		}
		if cfg.HaltOnTosViolation && accountIsSuspended(refreshed) {
			return reactiveSwapDecision{Status: "circuit_open", Reason: "suspended account detected: " + cand.email}
		}
		if failure != "" || refreshed == nil || accountIsSuspended(refreshed) {
			continue
		}
		if _, ineligible := accountEligibility(refreshed); ineligible {
			continue
		}
		if (cfg.ExcludeFreeTier && accountIsFreeTier(refreshed)) ||
			(cfg.TierPolicy == "same-tier-only" && pool.activeTierRank >= 0 && accountTierRank(refreshed) != pool.activeTierRank) {
			continue
		}
		if wait, hasWait := accountCooldown(refreshed, checkNow, need.Family); hasWait && wait > 0 {
			continue
		}
		if pct, known := accountFamilyRemainingPct(refreshed, need.Family); known && pct >= float64(cfg.SwitchInPct) {
			return reactiveSwapDecision{Feasible: true}
		}
	}
	return reactiveSwapDecision{}
}

func admitReactiveRecovery(
	ctx context.Context,
	guardCache *reactiveGuardCache,
	assessRecover func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision,
	trig *childTrigger,
	info agyErrorInfo,
	label, family string,
	now time.Time,
) bool {
	if assessRecover == nil {
		return true
	}
	key := reactiveGuardKey{class: info.Class, family: family, model: firstString(label, info.Model)}
	if guardCache.isBlocked(key, now) {
		return false
	}
	dec := assessRecover(ctx, info, label, family)
	if !dec.Feasible {
		trig.setBlocked(dec.Status, dec.Reason)
		guardCache.block(key, now)
		return false
	}
	return true
}
