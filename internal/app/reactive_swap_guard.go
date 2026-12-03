package app

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
)

const (
	reactiveGuardNegativeCooldown = 15 * time.Second
	reactiveBlockedNoticeInterval = 60 * time.Second
)

var reactiveGuardReevalInterval = reactiveGuardNegativeCooldown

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

func (c *reactiveGuardCache) clear(k reactiveGuardKey) {
	if c == nil || len(c.blocked) == 0 {
		return
	}
	delete(c.blocked, k)
}

// reactiveBlockedNotifier writes rate-limited live notices when auto-swap is
// blocked while an interactive child remains open, so users see why no swap
// occurred without spamming or corrupting raw PTY terminals.
type reactiveBlockedNotifier struct {
	w          io.Writer
	color      bool
	rawTTY     bool
	lastStatus string
	lastReason string
	lastAt     time.Time
}

func newReactiveBlockedNotifier(w io.Writer, color, rawTTY bool) *reactiveBlockedNotifier {
	if w == nil {
		return nil
	}
	return &reactiveBlockedNotifier{w: w, color: color, rawTTY: rawTTY}
}

func renderReactiveBlockedNotice(status, reason string, color, rawTTY bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	why := firstString(strings.TrimSpace(reason), "no eligible backup account available")
	line := fmt.Sprintf("%s%s%s %sagy-swap: auto-swap paused (%s): %s%s",
		p.Yellow, rail, p.Reset,
		p.Yellow, status, why, p.Reset,
	)
	if rawTTY {
		return "\r\n" + line + "\r\n"
	}
	return line + "\n"
}

func (n *reactiveBlockedNotifier) notify(status, reason string, now time.Time) bool {
	if n == nil || n.w == nil {
		return false
	}
	status = strings.TrimSpace(status)
	if status == "" {
		return false
	}
	reason = firstString(strings.TrimSpace(reason), "no eligible backup account available")
	if now.IsZero() {
		now = time.Now()
	}
	if status == n.lastStatus && reason == n.lastReason && !n.lastAt.IsZero() && now.Sub(n.lastAt) < reactiveBlockedNoticeInterval {
		return false
	}
	n.lastStatus = status
	n.lastReason = reason
	n.lastAt = now
	_, _ = io.WriteString(n.w, renderReactiveBlockedNotice(status, reason, n.color, n.rawTTY))
	return true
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

// reactiveFeasibilityHint carries error context (class + extracted reset
// duration) into reactive drain feasibility checks without mutating disk state.
type reactiveFeasibilityHint struct {
	class   agyErrorClass
	resetIn time.Duration
}

func wouldTripSwapBreaker(state AutoSwapState, cfg AutoSwapConfig, from, to, class string, now time.Time) (string, bool) {
	if state.ConsecutiveZeroProgress >= zeroProgressConsecutiveLimit &&
		!strings.EqualFold(strings.TrimSpace(class), string(agyErrClassProactive)) {
		return fmt.Sprintf("%d consecutive zero-progress swaps; halting to protect accounts", state.ConsecutiveZeroProgress), true
	}
	sim := state
	if len(state.RecentTransitions) > 0 {
		sim.RecentTransitions = append([]AutoSwapTransition(nil), state.RecentTransitions...)
	}
	return sim.recordSwapTransitionAndCheckPingPong(from, to, class, cfg.MinDwellSeconds, now)
}

func accountHasMatchingQuotaGroup(acc Account, family string) bool {
	if acc == nil {
		return false
	}
	for _, raw := range quotaGroups(acc) {
		if poolInFamily(acc, getString(getMap(raw), "id"), family) {
			return true
		}
	}
	return false
}

// withVirtual429Cooldown returns an in-memory Accounts view with the current
// session's 429/quota reset cooldown applied on a copy of triggerEmail so
// earliestPoolRecoveryFor can see same-account reset waits even before
// accounts.json refreshes or applyRecovery429Cooldown persists to disk.
func withVirtual429Cooldown(
	accounts *Accounts,
	triggerEmail string,
	cfg AutoSwapConfig,
	need autoSwapNeed,
	hint reactiveFeasibilityHint,
	now time.Time,
) *Accounts {
	if accounts == nil || strings.TrimSpace(triggerEmail) == "" {
		return accounts
	}
	if hint.class != agyErrClassQuota && hint.class != agyErrClassRateLimit {
		return accounts
	}
	origAcc, ok := accounts.Get(triggerEmail)
	if !ok || origAcc == nil {
		return accounts
	}
	if hint.resetIn <= 0 && !accountHasMatchingQuotaGroup(origAcc, need.Family) {
		return accounts
	}
	fallback := time.Duration(cfg.AccountCooldownAfter429Seconds) * time.Second
	cd := effective429Cooldown(fallback, hint.resetIn)
	if cd <= 0 {
		return accounts
	}
	virtualAcc := copyAccount(origAcc)
	if !apply429Cooldown(virtualAcc, need.Family, need.Model, cd, now) {
		return accounts
	}
	cloned := &Accounts{
		Order:    append([]string(nil), accounts.Order...),
		ByEmail:  make(map[string]Account, len(accounts.ByEmail)),
		Revision: accounts.Revision,
	}
	for k, v := range accounts.ByEmail {
		cloned.ByEmail[k] = v
	}
	cloned.Set(triggerEmail, virtualAcc)
	return cloned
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
	resetIn := info.ResetIn
	if resetIn <= 0 && s.compactor != nil {
		resetIn = s.compactor.lastScreenResetIn()
	}
	targetFamily := firstString(s.opts.Family, family)
	need := autoSwapNeed{Family: targetFamily, Model: firstString(label, info.Model)}
	hint := reactiveFeasibilityHint{class: info.Class, resetIn: resetIn}
	return a.evaluateReactiveSwapFeasibilityWithHint(ctx, s.settings, sessionEmail, s.opts.Profile, need, s.interactiveTTY, hint, now)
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
	return a.evaluateReactiveSwapFeasibilityWithHint(ctx, fallbackSettings, sessionEmail, profileName, need, interactiveTTY, reactiveFeasibilityHint{}, now)
}

func (a *Application) evaluateReactiveSwapFeasibilityWithHint(
	ctx context.Context,
	fallbackSettings AppSettings,
	sessionEmail, profileName string,
	need autoSwapNeed,
	interactiveTTY bool,
	hint reactiveFeasibilityHint,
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
		maxWait = defaultMaxWaitSeconds
	}
	diskToken := a.credentials.Current(ctx)
	diskActive := a.activeEmail(ctx, accounts, diskToken)
	manualSavedSession := false
	if diskActive != "" && sessionEmail != "" && strings.EqualFold(diskActive, sessionEmail) {
		_, manualSavedSession = accounts.Get(diskActive)
	}
	if sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) {
		if a.isAdoptableAccountForSession(ctx, settings, accounts, diskActive, sessionEmail, profileName, need, false, now) {
			return reactiveSwapDecision{Feasible: true}
		}
	}
	if !manualSavedSession {
		if lastEmail := normalizeEmail(state.LastSwapEmail); lastEmail != "" && !strings.EqualFold(lastEmail, sessionEmail) && !strings.EqualFold(diskActive, lastEmail) {
			if a.isAdoptableAccountForSession(ctx, settings, accounts, lastEmail, sessionEmail, profileName, need, false, now) {
				return reactiveSwapDecision{Feasible: true}
			}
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
	triggerEmail := firstString(excludeEmail, activeEmail)

	gateOutcome, stopped, trip := autoSwapGateCheckWithOptions(cfg, accounts, state, triggerEmail, need.Family, triggeredOnActive, skipDwell, now)
	if trip != "" {
		return reactiveSwapDecision{Status: "circuit_open", Reason: trip}
	}
	checkNow := now
	if stopped {
		if !oneOf(gateOutcome.Status, "dwell_wait", "hourly_budget_exceeded", "daily_budget_exceeded") ||
			gateOutcome.WaitSeconds <= 0 || gateOutcome.WaitSeconds > maxWait {
			return reactiveSwapDecision{Status: gateOutcome.Status, Reason: gateOutcome.Reason}
		}
		checkNow = now.Add(time.Duration(gateOutcome.WaitSeconds) * time.Second)
	}

	pool := a.collectAutoSwapCandidates(cfg, accounts, settings, activeEmail, excludeEmail, profileName, need, checkNow)
	if triggerAcc, ok := accounts.Get(triggerEmail); ok && triggerAcc != nil {
		pool.activeTierRank = accountTierRank(triggerAcc)
	}
	staleWindow := candidateStaleWindow(settings)
	checkModel := need.checksModel(accounts)
	strictModel := checkModel && cfg.ModelPolicy != "allow-fallback"
	var batch *quotaRefreshBatch
	if a.quota != nil {
		batch = a.quota.newRefreshBatch(accounts)
		defer batch.flush(ctx)
	}
	errClass := string(hint.class)
	breakerReason := ""
	if dec, decided, bReason := a.verifyReactivePrimaryCandidatesWithBreaker(ctx, cfg, state, triggerEmail, errClass, batch, accounts, &pool, need, checkModel, strictModel, staleWindow, now, checkNow); decided {
		return dec
	} else if bReason != "" {
		breakerReason = bReason
	}
	if waitSec := cooldownWaitSecondsForMax(pool.shortestCooldown, maxWait); waitSec > 0 && waitSec <= maxWait {
		if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, "", errClass, checkNow); !tripped {
			return reactiveSwapDecision{Feasible: true}
		} else if breakerReason == "" {
			breakerReason = reason
		}
	}
	recoveryAccounts := withVirtual429Cooldown(accounts, triggerEmail, cfg, need, hint, now)
	if rec := earliestPoolRecoveryFor(recoveryAccounts, settings, triggerEmail, profileName, need, checkNow); rec.Found && rec.WaitSeconds > 0 && rec.WaitSeconds <= maxWait {
		if rec.SameAccountResume {
			return reactiveSwapDecision{Feasible: true}
		}
		if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, rec.Email, errClass, checkNow); !tripped {
			return reactiveSwapDecision{Feasible: true}
		} else if breakerReason == "" {
			breakerReason = reason
		}
	}
	if checkModel && cfg.ModelPolicy == "allow-fallback" {
		if len(pool.fallbacks) > 0 {
			fbDec, bReason := a.evaluateReactiveFallbackFeasibilityWithBreaker(ctx, cfg, state, triggerEmail, errClass, batch, accounts, &pool, need, staleWindow, now, checkNow)
			if fbDec.Feasible || fbDec.Status != "" {
				return fbDec
			}
			if bReason != "" && breakerReason == "" {
				breakerReason = bReason
			}
		}
		if sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) &&
			a.isAdoptableAccountForSession(ctx, settings, accounts, diskActive, sessionEmail, profileName, need, true, now) {
			return reactiveSwapDecision{Feasible: true}
		}
		if !manualSavedSession {
			if lastEmail := normalizeEmail(state.LastSwapEmail); lastEmail != "" &&
				!strings.EqualFold(lastEmail, sessionEmail) && !strings.EqualFold(diskActive, lastEmail) &&
				a.isAdoptableAccountForSession(ctx, settings, accounts, lastEmail, sessionEmail, profileName, need, true, now) {
				return reactiveSwapDecision{Feasible: true}
			}
		}
	}
	if interactiveTTY && cfg.ModelPolicy == "ask" {
		for _, fb := range pool.fallbacks {
			if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, fb.Email, errClass, checkNow); !tripped {
				return reactiveSwapDecision{Feasible: true}
			} else if breakerReason == "" {
				breakerReason = reason
			}
		}
		if sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) &&
			a.isAdoptableAccountForSession(ctx, settings, accounts, diskActive, sessionEmail, profileName, need, true, now) {
			return reactiveSwapDecision{Feasible: true}
		}
	}
	if breakerReason != "" {
		return reactiveSwapDecision{Status: "circuit_open", Reason: breakerReason}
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

func (a *Application) verifyReactivePrimaryCandidatesWithBreaker(
	ctx context.Context,
	cfg AutoSwapConfig,
	state AutoSwapState,
	triggerEmail, errClass string,
	batch *quotaRefreshBatch,
	accounts *Accounts,
	pool *autoSwapPool,
	need autoSwapNeed,
	checkModel, strictModel bool,
	staleWindow time.Duration,
	now, checkNow time.Time,
) (reactiveSwapDecision, bool, string) {
	breakerReason := ""
	for _, cand := range pool.candidates {
		acc := accounts.ByEmail[cand.email]
		needsCatalog := checkModel && !modelCatalogFresh(acc, now)
		if cand.hasSnap && cand.age <= staleWindow && !needsCatalog {
			pct, known := cand.pct, cand.known
			if strings.TrimSpace(need.Family) == "" {
				pct, known = bestSharedPoolRemainingPctAt(acc, need.Family, checkNow)
			}
			if known && pct >= float64(cfg.SwitchInPct) {
				if !strictModel || cand.modelOK {
					if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, cand.email, errClass, checkNow); tripped {
						if breakerReason == "" {
							breakerReason = reason
						}
						continue
					}
					return reactiveSwapDecision{Feasible: true}, true, ""
				}
				pool.unknownCount++
				pool.addFallback(modelMismatchCandidateForAt(cand.email, acc, need.Family, cand.modelMatch, 0, checkNow))
			}
			continue
		}
		if a.quota == nil {
			pct, known := cand.pct, cand.known
			if strings.TrimSpace(need.Family) == "" {
				pct, known = bestSharedPoolRemainingPctAt(acc, need.Family, checkNow)
			}
			if known && pct < float64(cfg.SwitchInPct) {
				continue
			}
			if !strictModel || cand.modelOK {
				if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, cand.email, errClass, checkNow); tripped {
					if breakerReason == "" {
						breakerReason = reason
					}
					continue
				}
				return reactiveSwapDecision{Feasible: true}, true, ""
			}
			pool.unknownCount++
			pool.addFallback(modelMismatchCandidateForAt(cand.email, acc, need.Family, cand.modelMatch, 0, checkNow))
			continue
		}
		refreshed, failure := a.refreshReactiveCandidateInBatch(ctx, batch, accounts, cand.email, checkModel, staleWindow, now)
		if ctx.Err() != nil {
			return reactiveSwapDecision{}, true, ""
		}
		acc = refreshed
		if cfg.HaltOnTosViolation && accountIsSuspended(acc) {
			reason := "suspended account detected: " + cand.email
			a.tripAutoSwapCircuitLocked(now, reason)
			return reactiveSwapDecision{Status: "circuit_open", Reason: reason}, true, ""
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
		if pct, known := bestSharedPoolRemainingPctAt(acc, need.Family, checkNow); known && pct >= float64(cfg.SwitchInPct) {
			if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, cand.email, errClass, checkNow); tripped {
				if breakerReason == "" {
					breakerReason = reason
				}
				continue
			}
			return reactiveSwapDecision{Feasible: true}, true, ""
		}
	}
	return reactiveSwapDecision{}, false, breakerReason
}

func (a *Application) evaluateReactiveFallbackFeasibilityWithBreaker(
	ctx context.Context,
	cfg AutoSwapConfig,
	state AutoSwapState,
	triggerEmail, errClass string,
	batch *quotaRefreshBatch,
	accounts *Accounts,
	pool *autoSwapPool,
	need autoSwapNeed,
	staleWindow time.Duration,
	now, checkNow time.Time,
) (reactiveSwapDecision, string) {
	ranked := a.rankFallbackCandidates(cfg, accounts, pool)
	breakerReason := ""
	for _, cand := range ranked {
		acc := accounts.ByEmail[cand.email]
		if acc == nil {
			continue
		}
		age, hasSnap := quotaAge(acc, now)
		if hasSnap && age <= staleWindow {
			if pct, known := bestSharedPoolRemainingPctAt(acc, need.Family, checkNow); known && pct >= float64(cfg.SwitchInPct) {
				if wait, hasWait := accountCooldown(acc, checkNow, need.Family); !hasWait || wait <= 0 {
					if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, cand.email, errClass, checkNow); tripped {
						if breakerReason == "" {
							breakerReason = reason
						}
						continue
					}
					return reactiveSwapDecision{Feasible: true}, ""
				}
			}
			continue
		}
		if a.quota == nil {
			if pct, known := bestSharedPoolRemainingPctAt(acc, need.Family, checkNow); known && pct >= float64(cfg.SwitchInPct) {
				if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, cand.email, errClass, checkNow); tripped {
					if breakerReason == "" {
						breakerReason = reason
					}
					continue
				}
				return reactiveSwapDecision{Feasible: true}, ""
			}
			continue
		}
		refreshed, failure := a.refreshReactiveCandidateInBatch(ctx, batch, accounts, cand.email, false, staleWindow, now)
		if ctx.Err() != nil {
			return reactiveSwapDecision{}, ""
		}
		if cfg.HaltOnTosViolation && accountIsSuspended(refreshed) {
			reason := "suspended account detected: " + cand.email
			a.tripAutoSwapCircuitLocked(now, reason)
			return reactiveSwapDecision{Status: "circuit_open", Reason: reason}, ""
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
		if pct, known := bestSharedPoolRemainingPctAt(refreshed, need.Family, checkNow); known && pct >= float64(cfg.SwitchInPct) {
			if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, cand.email, errClass, checkNow); tripped {
				if breakerReason == "" {
					breakerReason = reason
				}
				continue
			}
			return reactiveSwapDecision{Feasible: true}, ""
		}
	}
	return reactiveSwapDecision{}, breakerReason
}

func admitReactiveRecoveryWithNotifier(
	ctx context.Context,
	guardCache *reactiveGuardCache,
	notifier *reactiveBlockedNotifier,
	assessRecover func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision,
	trig *childTrigger,
	info agyErrorInfo,
	label, family string,
	now time.Time,
) bool {
	if assessRecover == nil {
		return true
	}
	if now.IsZero() {
		now = time.Now()
	}
	key := reactiveGuardKey{class: info.Class, family: family, model: firstString(label, info.Model)}
	if guardCache.isBlocked(key, now) {
		return false
	}
	dec := assessRecover(ctx, info, label, family)
	if !dec.Feasible {
		status := firstString(strings.TrimSpace(dec.Status), "no_candidate")
		reason := strings.TrimSpace(dec.Reason)
		trig.setBlockedTrigger(info, label, family, status, reason, now)
		notifier.notify(status, reason, now)
		guardCache.block(key, now)
		return false
	}
	trig.clearBlocked()
	return true
}
