package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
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

func reactiveGuardRefreshLockPathForEmail(configDir, email string) string {
	if strings.TrimSpace(configDir) == "" {
		return ""
	}
	norm := normalizeEmail(email)
	if norm == "" {
		return reactiveGuardRefreshLockPath(configDir)
	}
	sum := sha256.Sum256([]byte(norm))
	return filepath.Join(configDir, ".reactive-guard-refresh-"+hex.EncodeToString(sum[:8])+".lock")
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
	if lockPath := reactiveGuardRefreshLockPathForEmail(a.paths.ConfigDir, email); lockPath != "" {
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
	// WaitSeconds is how long the block lasts when its end is known.
	WaitSeconds int
}

type reactiveGuardKey struct {
	class        agyErrorClass
	family       string
	activeFamily string
	model        string
}

// reactiveGuardCache throttles repeated feasibility checks when the same error
// class/family/model is already known to have no viable backup account.
type reactiveGuardCache struct {
	mu      sync.Mutex
	blocked map[reactiveGuardKey]time.Time
}

func newReactiveGuardCache() *reactiveGuardCache {
	return &reactiveGuardCache{blocked: make(map[reactiveGuardKey]time.Time)}
}

func (c *reactiveGuardCache) isBlocked(k reactiveGuardKey, now time.Time) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.blocked) == 0 {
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
	c.mu.Lock()
	c.blocked[k] = now.Add(reactiveGuardNegativeCooldown)
	c.mu.Unlock()
}

func (c *reactiveGuardCache) clear(k reactiveGuardKey) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.blocked, k)
	c.mu.Unlock()
}

// reactiveBlockedNotifier reports, rate-limited and deduplicated, why auto-swap
// is blocked while a supervised child is still running.
//
// A live child (agy) owns the terminal and redraws its footer in place, so the
// live notifier never writes to the terminal: any out-of-band line shifts the
// rows agy tracks and corrupts its next frame. It publishes the state through
// a callback instead (session state file, shown by the statusline), and the
// supervisor prints the final reason once the child has exited. One notifier is
// shared by every watcher of a launch so the same block is reported once per
// interval. publish runs under mu and must not call back into the notifier.
type reactiveBlockedNotifier struct {
	mu         sync.Mutex
	w          io.Writer
	color      bool
	rawTTY     bool
	publish    func(status, reason string)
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

// newLiveBlockedNotifier returns a notifier for a running child that never
// touches the terminal. publish may be nil.
func newLiveBlockedNotifier(publish func(status, reason string)) *reactiveBlockedNotifier {
	return &reactiveBlockedNotifier{publish: publish}
}

func renderReactiveBlockedNotice(status, reason string, color, rawTTY bool) string {
	p := makePalette(color)
	rail := runCardRailGlyph(p)
	why := firstString(strings.TrimSpace(reason), "no eligible backup account available")
	var line string
	if p.Reset == "" {
		line = fmt.Sprintf("%s agy/swap  ⚠ auto-swap paused (%s): %s", rail, status, why)
	} else {
		line = fmt.Sprintf("%s%s%s %s  %s⚠%s %sauto-swap paused (%s):%s %s%s%s",
			p.Yellow, rail, p.Reset,
			tuiWordmark(p),
			p.Yellow, p.Reset,
			p.Yellow+p.Bold, status, p.Reset,
			p.secondary(), why, p.Reset,
		)
	}
	if rawTTY {
		return "\r\n" + line + "\r\n"
	}
	return line + "\n"
}

func (n *reactiveBlockedNotifier) notify(status, reason string, now time.Time) bool {
	if n == nil {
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
	n.mu.Lock()
	defer n.mu.Unlock()
	if status == n.lastStatus && reason == n.lastReason && !n.lastAt.IsZero() && now.Sub(n.lastAt) < reactiveBlockedNoticeInterval {
		return false
	}
	changed := status != n.lastStatus || reason != n.lastReason
	n.lastStatus = status
	n.lastReason = reason
	n.lastAt = now

	if n.w == nil {
		// Publish while holding mu so a racing clear() cannot be overtaken by
		// this stale record. A repeat of the same block republishes once per
		// interval so the record's UpdatedAt stays within blockedStateFreshness.
		if n.publish != nil {
			n.publish(status, reason)
		}
		return changed
	}
	_, _ = io.WriteString(n.w, renderReactiveBlockedNotice(status, reason, n.color, n.rawTTY))
	return true
}

// clear resets the notifier after recovery became feasible again and
// publishes an empty state once.
func (n *reactiveBlockedNotifier) clear() {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	had := n.lastStatus != ""
	n.lastStatus, n.lastReason, n.lastAt = "", "", time.Time{}
	if had && n.publish != nil {
		n.publish("", "")
	}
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

const (
	blockedJournalInterval = 5 * time.Minute
	blockedJournalMaxKeys  = 64
)

// blockedJournalKey identifies one kind of blocked result. The reason is left
// out because it can carry a countdown.
type blockedJournalKey struct {
	status       string
	class        agyErrorClass
	family       string
	activeFamily string
	model        string
	account      string
}

// blockedJournalGate keeps a waiting session from journaling the same blocked
// result on every re-evaluation. The log and PTY watchers share it. A nil gate
// admits everything.
type blockedJournalGate struct {
	mu   sync.Mutex
	last map[blockedJournalKey]time.Time
}

func (g *blockedJournalGate) admit(key blockedJournalKey, now time.Time) bool {
	if g == nil {
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if at, ok := g.last[key]; ok && now.Sub(at) < blockedJournalInterval {
		return false
	}
	if g.last == nil || len(g.last) >= blockedJournalMaxKeys {
		g.last = make(map[blockedJournalKey]time.Time)
	}
	g.last[key] = now
	return true
}

func (g *blockedJournalGate) reset() {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.last = nil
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
	targetFamily := firstString(s.opts.Family, family)
	activeFam := strings.ToLower(strings.TrimSpace(firstNonEmpty(
		info.ActiveModelFamily,
		modelFamily(label),
		modelFamily(s.activeModelOverride),
		modelFamily(extractModelFlagValue(s.opts.RunArgs)),
	)))
	need := autoSwapNeed{
		Family:            targetFamily,
		ActiveModelFamily: activeFam,
		Model:             firstString(label, info.Model),
		Class:             string(info.Class),
		LockedFamily:      strings.TrimSpace(s.opts.Family) != "",
	}
	hint := reactiveFeasibilityHint{class: info.Class, resetIn: resetIn}
	dec := a.evaluateReactiveSwapFeasibilityWithHint(ctx, s.settings, sessionEmail, s.opts.Profile, need, s.interactiveTTY, hint, now)
	if dec.Feasible {
		s.blockedJournal.reset()
		return dec
	}
	status := firstString(dec.Status, "blocked")
	if s.blockedJournal.admit(blockedJournalKey{
		status:       status,
		class:        info.Class,
		family:       need.Family,
		activeFamily: need.ActiveModelFamily,
		model:        need.Model,
		account:      sessionEmail,
	}, now) {
		a.traceJournal("guard", "blocked", sessionEmail, "", status, 0, 0, map[string]any{
			"class":         string(info.Class),
			"family":        need.Family,
			"active_family": need.ActiveModelFamily,
			"model":         need.Model,
			"reason":        dec.Reason,
		})
	}
	return dec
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
	if need.Class == "" && hint.class != "" {
		need.Class = string(hint.class)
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
	diskHijacked := !manualSavedSession && isDiskTokenHijackedForSessionAt(accounts, state, diskToken, diskActive, a.credentials.StoredActiveEmail(), now)
	if !diskHijacked {
		if res, handled := a.resolveManualOrDiskAdoption(ctx, settings, accounts, state, sessionEmail, diskActive, profileName, need, now); handled {
			if res.Swapped {
				return reactiveSwapDecision{Feasible: true}
			}
			return reactiveSwapDecision{Status: res.Status, Reason: res.Reason}
		}
	}
	if !manualSavedSession && !diskHijacked && !isManualSwitchActiveOnDiskAt(state, diskActive, now) && !isManualSwitchSupersedingLastSwap(state, diskActive) {
		if lastEmail := normalizeEmail(state.LastSwapEmail); lastEmail != "" && !strings.EqualFold(lastEmail, sessionEmail) && !strings.EqualFold(diskActive, lastEmail) {
			if a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, lastEmail, sessionEmail, profileName, need, false, adoptFloorLowWater, true, now) {
				return reactiveSwapDecision{Feasible: true}
			}
		}
	}

	skipDwell := !manualSavedSession && isDiskAccountUnsavedOrHijacked(accounts, state, diskToken, diskActive, sessionEmail)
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
	// A same-account model switch reuses the disk token, so only admit it
	// while the session account still owns the disk (recovery re-checks this).
	if triggeredOnActive && oneOf(need.Class, "", string(agyErrClassQuota), string(agyErrClassRateLimit), string(agyErrClassProactive), string(agyErrClassModelUnavailable)) {
		if a.sameAccountCrossPoolFeasible(ctx, settings, accounts, triggerEmail, need, interactiveTTY, nil, now) {
			return reactiveSwapDecision{Feasible: true}
		}
	}

	gateOutcome, stopped, trip := autoSwapGateCheckWithOptions(cfg, accounts, state, triggerEmail, need.Family, triggeredOnActive, skipDwell, now)
	if trip != "" {
		return reactiveSwapDecision{Status: "circuit_open", Reason: trip}
	}
	checkNow := now
	if stopped {
		return reactiveSwapDecision{Status: gateOutcome.Status, Reason: gateOutcome.Reason, WaitSeconds: gateOutcome.WaitSeconds}
	}

	pool := a.collectAutoSwapCandidatesWithState(cfg, accounts, settings, &state, activeEmail, excludeEmail, profileName, need, checkNow)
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
		if !diskHijacked && sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) &&
			a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, diskActive, sessionEmail, profileName, need, true, adoptFloorLowWater, true, now) {
			return reactiveSwapDecision{Feasible: true}
		}
		if !manualSavedSession && !diskHijacked && !isManualSwitchActiveOnDiskAt(state, diskActive, now) && !isManualSwitchSupersedingLastSwap(state, diskActive) {
			if lastEmail := normalizeEmail(state.LastSwapEmail); lastEmail != "" &&
				!strings.EqualFold(lastEmail, sessionEmail) && !strings.EqualFold(diskActive, lastEmail) &&
				a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, lastEmail, sessionEmail, profileName, need, true, adoptFloorLowWater, true, now) {
				return reactiveSwapDecision{Feasible: true}
			}
		}
	}
	if interactiveTTY && cfg.ModelPolicy == "ask" {
		for _, fb := range pool.fallbacks {
			if !fb.Known {
				if a.quota == nil {
					continue
				}
				refreshed, failure := a.refreshReactiveCandidateInBatch(ctx, batch, accounts, fb.Email, false, staleWindow, now)
				if failure != "" || refreshed == nil {
					continue
				}
				if wait, hasWait := accountCooldown(refreshed, checkNow, need.Family); hasWait && wait > 0 {
					continue
				}
				pct, known := accountFamilyRemainingPctAt(refreshed, need.Family, checkNow)
				if !known || pct < float64(cfg.SwitchInPct) || !accountHasDualFamilyHeadroom(refreshed, cfg, need, checkNow) {
					continue
				}
			}
			if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, fb.Email, errClass, checkNow); !tripped {
				return reactiveSwapDecision{Feasible: true}
			} else if breakerReason == "" {
				breakerReason = reason
			}
		}
		if !diskHijacked && sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) &&
			a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, diskActive, sessionEmail, profileName, need, true, adoptFloorSwitchIn, true, now) {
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
	allowLowWater := need.allowsLowWaterFallback()
	var lowWater []autoSwapCandidate
	recordLowWater := func(cand autoSwapCandidate, modelOK bool, pct float64, known bool) {
		if !allowLowWater || !known || pct <= float64(cfg.SwitchOutPct) {
			return
		}
		if strictModel && !modelOK {
			return
		}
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
	for _, cand := range pool.candidates {
		acc := accounts.ByEmail[cand.email]
		needsCatalog := checkModel && !modelCatalogFresh(acc, now)
		if cand.hasSnap && cand.age <= staleWindow && !needsCatalog {
			pct, known := cand.pct, cand.known
			if strings.TrimSpace(need.Family) == "" {
				pct, known = bestSharedPoolRemainingPctAt(acc, need.Family, checkNow)
			}
			if known && accountHasDualFamilyHeadroom(acc, cfg, need, checkNow) {
				if pct >= float64(cfg.SwitchInPct) {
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
				} else {
					recordLowWater(cand, cand.modelOK, pct, known)
				}
			}
			continue
		}
		if a.quota == nil {
			pct, known := cand.pct, cand.known
			if strings.TrimSpace(need.Family) == "" {
				pct, known = bestSharedPoolRemainingPctAt(acc, need.Family, checkNow)
			}
			if !known || !accountHasDualFamilyHeadroom(acc, cfg, need, checkNow) {
				continue
			}
			if pct >= float64(cfg.SwitchInPct) {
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
			} else {
				recordLowWater(cand, cand.modelOK, pct, known)
			}
			continue
		}
		refreshed, failure := a.refreshReactiveCandidateInBatch(ctx, batch, accounts, cand.email, checkModel, staleWindow, now)
		if ctx.Err() != nil {
			return reactiveSwapDecision{}, true, ""
		}
		acc = refreshed
		if cfg.HaltOnTosViolation && accountIsSuspended(acc) {
			reason := "suspended account detected: " + cand.email
			return reactiveSwapDecision{Status: "circuit_open", Reason: reason}, true, ""
		}
		if failure != "" || acc == nil || accountIsSuspended(acc) || accountTokenReauthRequired(acc) {
			continue
		}
		if _, ineligible := accountEligibility(acc); ineligible {
			continue
		}
		if (cfg.ExcludeFreeTier && accountIsFreeTier(acc)) ||
			(cfg.TierPolicy == "same-tier-only" && pool.activeTierRank >= 0 && accountTierRank(acc) != pool.activeTierRank) {
			continue
		}
		modelOK := cand.modelOK
		if checkModel {
			match := accountModelMatch(acc, need.Model)
			if match == modelMatchDisabled || match == modelMatchAbsent {
				pool.modelSkipped++
				pool.recordFallbackIfReady(cand.email, acc, cfg, need, match, checkNow)
				continue
			}
			if strictModel && match != modelMatchAvailable {
				pool.unknownCount++
				pool.recordFallbackIfReady(cand.email, acc, cfg, need, match, checkNow)
				continue
			}
			modelOK = match == modelMatchAvailable
		}
		if !accountHasDualFamilyHeadroom(acc, cfg, need, checkNow) {
			continue
		}
		if wait, hasWait := accountCooldown(acc, checkNow, need.Family); hasWait && wait > 0 {
			recordShortestCooldown(&pool.shortestCooldown, wait)
			continue
		}
		pct, known := bestSharedPoolRemainingPctAt(acc, need.Family, checkNow)
		if !known {
			continue
		}
		if pct >= float64(cfg.SwitchInPct) {
			if reason, tripped := wouldTripSwapBreaker(state, cfg, triggerEmail, cand.email, errClass, checkNow); tripped {
				if breakerReason == "" {
					breakerReason = reason
				}
				continue
			}
			return reactiveSwapDecision{Feasible: true}, true, ""
		}
		recordLowWater(cand, modelOK, pct, known)
	}
	if allowLowWater && len(lowWater) > 0 {
		sortLowWaterCandidates(lowWater, checkModel)
		for _, cand := range lowWater {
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
			if pct, known := bestSharedPoolRemainingPctAt(acc, need.Family, checkNow); known && pct >= float64(cfg.SwitchInPct) && accountHasDualFamilyHeadroom(acc, cfg, need, checkNow) {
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
			if pct, known := bestSharedPoolRemainingPctAt(acc, need.Family, checkNow); known && pct >= float64(cfg.SwitchInPct) && accountHasDualFamilyHeadroom(acc, cfg, need, checkNow) {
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
		if !accountHasDualFamilyHeadroom(refreshed, cfg, need, checkNow) {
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
	key := reactiveGuardKey{
		class:        info.Class,
		family:       family,
		activeFamily: strings.ToLower(strings.TrimSpace(info.ActiveModelFamily)),
		model:        firstString(label, info.Model),
	}
	if guardCache.isBlocked(key, now) {
		return false
	}
	dec := assessRecover(ctx, info, label, family)
	if !dec.Feasible {
		status := firstString(strings.TrimSpace(dec.Status), "no_candidate")
		reason := strings.TrimSpace(dec.Reason)
		trig.setBlockedTrigger(info, label, family, status, reason, now)
		if status == "dwell_wait" && dec.WaitSeconds > 0 {
			trig.setBlockedWait(now.Add(time.Duration(dec.WaitSeconds) * time.Second))
		}
		notifier.notify(status, reason, now)
		if trig != nil && !trig.isBlocked() {
			// A turn completed while the block was being published.
			notifier.clear()
		}
		guardCache.block(key, now)
		return false
	}
	trig.clearBlocked()
	notifier.clear()
	return true
}
