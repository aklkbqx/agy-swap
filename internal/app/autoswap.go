package app

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// AutoSwapTransition records one recent account transition for ping-pong and
// multi-account failure cascade detection.
type AutoSwapTransition struct {
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	At    string `json:"at,omitempty"`
	Class string `json:"class,omitempty"`
}

// AutoSwapState persists rolling auto-swap budgets and the global circuit
// breaker inside runtime-state.json so safety limits survive process restarts.
type AutoSwapState struct {
	CircuitOpen               bool                 `json:"circuit_open,omitempty"`
	CircuitReason             string               `json:"circuit_reason,omitempty"`
	CircuitTrippedAt          string               `json:"circuit_tripped_at,omitempty"`
	LastSwapAt                string               `json:"last_swap_at,omitempty"`
	LastSwapEmail             string               `json:"last_swap_email,omitempty"`
	LastSwapFamily            string               `json:"last_swap_family,omitempty"`
	SwapTimestamps            []string             `json:"swap_timestamps,omitempty"`
	ConsecutiveFailures       int                  `json:"consecutive_failures,omitempty"`
	RecentTransitions         []AutoSwapTransition `json:"recent_transitions,omitempty"`
	ConsecutiveZeroProgress   int                  `json:"consecutive_zero_progress,omitempty"`
	LastZeroProgressEmail     string               `json:"last_zero_progress_email,omitempty"`
	LastZeroProgressAt        string               `json:"last_zero_progress_at,omitempty"`
	LastManualSwitchAt        string               `json:"last_manual_switch_at,omitempty"`
	LastManualSwitchEmail     string               `json:"last_manual_switch_email,omitempty"`
	AccountCooldowns          map[string]string    `json:"account_cooldowns,omitempty"`
	AccountZeroProgress       map[string]int       `json:"account_zero_progress,omitempty"`
	AccountLastZeroProgressAt map[string]string    `json:"account_last_zero_progress_at,omitempty"`
}

const (
	rapidPostSwap429Window       = 60 * time.Second
	maxAutoSwapRecentTransitions = 8
	cascadeFailureWindow         = 10 * time.Minute
	cascadeDistinctFailureLimit  = 3
	zeroProgressMinChildLifetime = 90 * time.Second
	zeroProgressConsecutiveLimit = 2
	zeroProgressCrossTermDedupe  = 5 * time.Second
)

// autoSwapPaceSleep is overridden in unit tests to keep test runs instant.
var autoSwapPaceSleep = func(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

type autoSwapOutcome struct {
	Swapped           bool                  `json:"swapped"`
	Adopted           bool                  `json:"adopted,omitempty"`
	Fallback          bool                  `json:"fallback,omitempty"`
	SameAccountResume bool                  `json:"same_account_resume,omitempty"`
	SameAccountModel  bool                  `json:"same_account_model,omitempty"`
	TargetEmail       string                `json:"target_email,omitempty"`
	TargetModel       string                `json:"target_model,omitempty"`
	TargetFamily      string                `json:"target_family,omitempty"`
	RecoveryEmail     string                `json:"recovery_email,omitempty"`
	Status            string                `json:"status"` // swapped, adopted, circuit_open, dwell_wait, hourly_budget_exceeded, daily_budget_exceeded, no_candidate, model_mismatch, disabled
	Reason            string                `json:"reason,omitempty"`
	WaitSeconds       int                   `json:"wait_seconds,omitempty"`
	ResetAt           time.Time             `json:"-"`
	Mismatch          *modelMismatchSummary `json:"-"`
	paced             bool
	// preserveBrief keeps the handoff brief when a swap chosen at the
	// same-account prompt finds no target after agy was drained.
	preserveBrief bool
}

func autoSwapMarkerPath(configDir string) string {
	if strings.TrimSpace(configDir) == "" {
		return ""
	}
	return filepath.Join(configDir, ".auto-swap-enabled")
}

func syncAutoSwapMarker(configDir string, enabled bool) {
	marker := autoSwapMarkerPath(configDir)
	if marker == "" {
		return
	}
	if enabled {
		if info, err := os.Stat(marker); err == nil && !info.IsDir() && info.Size() > 0 {
			return
		}
		if ensurePrivateDir(filepath.Dir(marker)) == nil {
			_ = atomicWrite(marker, []byte("1\n"), 0o600)
		}
		return
	}
	if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		return
	}
	_ = os.Remove(marker)
}

func autoSwapLockPath(configDir string) string {
	if strings.TrimSpace(configDir) == "" {
		return ""
	}
	return filepath.Join(configDir, ".autoswap.lock")
}

// tierPriorityScore ranks candidates by tier policy (lower score is better).
func tierPriorityScore(activeTierRank, candTierRank int, tierPolicy string, preferPaid bool) int {
	if tierPolicy == "highest-paid" {
		if preferPaid {
			return -candTierRank
		}
		return 0
	}
	if activeTierRank >= 0 {
		if candTierRank == activeTierRank {
			return 0
		}
		if preferPaid {
			if candTierRank == 0 {
				return 100
			}
			return absInt(candTierRank-activeTierRank)*10 - candTierRank
		}
		return absInt(candTierRank - activeTierRank)
	}
	if preferPaid {
		return -candTierRank
	}
	return 0
}

func pruneRollingTimestamps(stamps []string, now time.Time) ([]string, int, int) {
	kept := make([]string, 0, len(stamps))
	swaps1h := 0
	swaps24h := 0
	for _, raw := range stamps {
		t, err := parseUTC(raw)
		if err != nil {
			continue
		}
		age := now.Sub(t)
		if age < 0 || age > 24*time.Hour {
			continue
		}
		kept = append(kept, isoTime(t))
		swaps24h++
		if age <= time.Hour {
			swaps1h++
		}
	}
	return kept, swaps1h, swaps24h
}

func accountTierRank(account Account) int {
	return accountAutoSwapTierRank(account)
}

func accountIsFreeTier(account Account) bool {
	info := resolveAccountTier(account)
	return info.Class == tierClassFree || (!info.Paid && info.Trial)
}

// breakerHoldRetry is how often a trip that could not be saved is tried again.
const breakerHoldRetry = 30 * time.Second

// breakerHold remembers a circuit breaker trip that never reached the disk, so
// this process keeps honoring it.
type breakerHold struct {
	reason    string
	trippedAt string
	retryAt   time.Time
}

// loadAutoSwapState reads the saved state and applies any unsaved trip on top.
func (a *Application) loadAutoSwapState() AutoSwapState {
	var state AutoSwapState
	if rt := a.loadNotificationState(); rt.AutoSwap != nil {
		state = *rt.AutoSwap
	}
	a.breakerMu.Lock()
	if a.breaker == nil || state.CircuitOpen {
		a.breaker = nil
		a.breakerMu.Unlock()
		return state
	}
	state.CircuitOpen = true
	state.CircuitReason = a.breaker.reason
	state.CircuitTrippedAt = a.breaker.trippedAt
	now := time.Now()
	retry := !now.Before(a.breaker.retryAt)
	if retry {
		a.breaker.retryAt = now.Add(breakerHoldRetry)
	}
	a.breakerMu.Unlock()
	if retry {
		a.traceStateSaveError(a.persistAutoSwapState(state))
	}
	return state
}

// persistAutoSwapState writes the state and reports a failed lock or write.
func (a *Application) persistAutoSwapState(state AutoSwapState) error {
	rt := a.loadNotificationState()
	return a.mergeRuntimeState(rt.Sent, rt.Last, &state, true)
}

// saveAutoSwapState writes the state. A trip that cannot be written stays in
// force in this process.
func (a *Application) saveAutoSwapState(state AutoSwapState) {
	err := a.persistAutoSwapState(state)
	if err == nil {
		return
	}
	a.traceStateSaveError(err)
	if state.CircuitOpen {
		a.breakerMu.Lock()
		a.breaker = &breakerHold{
			reason:    state.CircuitReason,
			trippedAt: state.CircuitTrippedAt,
			retryAt:   time.Now().Add(breakerHoldRetry),
		}
		a.breakerMu.Unlock()
	}
}

// saveAutoSwapReset writes a state whose breaker the user closed. The breaker
// stays open in this process when the write fails.
func (a *Application) saveAutoSwapReset(state AutoSwapState) error {
	if err := a.persistAutoSwapState(state); err != nil {
		a.traceStateSaveError(err)
		return err
	}
	a.breakerMu.Lock()
	a.breaker = nil
	a.breakerMu.Unlock()
	return nil
}

// lockAutoSwap takes the lock shared by every terminal that switches accounts.
// The returned lock may be nil when no config directory is set; closing it is safe.
func (a *Application) lockAutoSwap() (*fileLock, error) {
	lockPath := autoSwapLockPath(a.paths.ConfigDir)
	if lockPath == "" {
		return nil, nil
	}
	if err := ensurePrivateDir(filepath.Dir(lockPath)); err != nil {
		return nil, fmt.Errorf("lock auto-swap: %w", err)
	}
	lock, err := acquireFileLock(lockPath)
	if err != nil {
		return nil, fmt.Errorf("lock auto-swap: %w", err)
	}
	return lock, nil
}

// lockAutoSwapOrTrace is for bookkeeping that must still run without the lock.
func (a *Application) lockAutoSwapOrTrace() *fileLock {
	lock, err := a.lockAutoSwap()
	if err != nil {
		a.traceJournal("state", "lock_failed", "", "", err.Error(), 0, 0, nil)
	}
	return lock
}

func (a *Application) recordManualSwitch(email string) error {
	if a == nil || normalizeEmail(email) == "" || strings.TrimSpace(a.paths.RuntimeState) == "" {
		return nil
	}
	lock, err := a.lockAutoSwap()
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	return a.recordManualSwitchLocked(email)
}

// recordManualSwitchLocked requires the caller to hold the auto-swap lock.
func (a *Application) recordManualSwitchLocked(email string) error {
	state := a.loadAutoSwapState()
	state.LastManualSwitchEmail = normalizeEmail(email)
	state.LastManualSwitchAt = isoTime(autoSwapNow().UTC())
	return a.persistAutoSwapState(state)
}

func (a *Application) tripAutoSwapCircuit(state *AutoSwapState, now time.Time, reason string) {
	state.CircuitOpen = true
	state.CircuitReason = strings.TrimSpace(reason)
	state.CircuitTrippedAt = isoTime(now.UTC())
	a.saveAutoSwapState(*state)
	a.traceJournal("circuit", "tripped", state.LastSwapEmail, "", state.CircuitReason, 0, 0, nil)
}

// recordSwapTransitionAndCheckPingPong appends one transition (keeping the last
// 8) and trips CircuitOpen if A->B->A repeats within < 2*minDwell or >= 3
// distinct accounts fail within 10 minutes.
func (s *AutoSwapState) recordSwapTransitionAndCheckPingPong(from, to, class string, minDwell int, now time.Time) (string, bool) {
	return s.recordSwapTransitionAndCheckPingPongWithReset(from, to, class, minDwell, now, nil)
}

func (s *AutoSwapState) recordSwapTransitionAndCheckPingPongWithReset(from, to, class string, minDwell int, now time.Time, toResetSince func(time.Time) bool) (string, bool) {
	if s == nil {
		return "", false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	from = normalizeEmail(from)
	to = normalizeEmail(to)
	class = strings.ToLower(strings.TrimSpace(class))
	if minDwell <= 0 {
		minDwell = minAutoSwapDwellSeconds
	}
	entry := AutoSwapTransition{
		From:  from,
		To:    to,
		At:    isoTime(now.UTC()),
		Class: class,
	}
	s.RecentTransitions = append(s.RecentTransitions, entry)
	if len(s.RecentTransitions) > maxAutoSwapRecentTransitions {
		s.RecentTransitions = s.RecentTransitions[len(s.RecentTransitions)-maxAutoSwapRecentTransitions:]
	}

	if from != "" && to != "" && !strings.EqualFold(from, to) {
		pingPongWindow := time.Duration(2*minDwell) * time.Second
		for i := len(s.RecentTransitions) - 2; i >= 0; i-- {
			prev := s.RecentTransitions[i]
			if !strings.EqualFold(prev.From, to) || !strings.EqualFold(prev.To, from) {
				continue
			}
			prevAt, err := parseUTC(prev.At)
			if err != nil {
				continue
			}
			elapsed := now.Sub(prevAt)
			if elapsed >= 0 && elapsed < pingPongWindow {
				if toResetSince != nil && toResetSince(prevAt) {
					continue
				}
				reason := fmt.Sprintf("ping-pong loop detected (%s -> %s -> %s within %s)", to, from, to, formatDuration(elapsed.Seconds()))
				s.CircuitOpen = true
				s.CircuitReason = reason
				s.CircuitTrippedAt = isoTime(now.UTC())
				return reason, true
			}
		}
	}

	distinctFailed := map[string]bool{}
	for _, tr := range s.RecentTransitions {
		if tr.From == "" ||
			strings.EqualFold(tr.Class, string(agyErrClassProactive)) ||
			strings.EqualFold(tr.Class, string(agyErrClassQuota)) {
			continue
		}
		trAt, err := parseUTC(tr.At)
		if err != nil {
			continue
		}
		age := now.Sub(trAt)
		if age >= 0 && age <= cascadeFailureWindow {
			distinctFailed[strings.ToLower(tr.From)] = true
		}
	}
	if len(distinctFailed) >= cascadeDistinctFailureLimit {
		reason := fmt.Sprintf("%d distinct accounts failed within %s; halting to prevent cascade", len(distinctFailed), formatDuration(cascadeFailureWindow.Seconds()))
		s.CircuitOpen = true
		s.CircuitReason = reason
		s.CircuitTrippedAt = isoTime(now.UTC())
		return reason, true
	}
	return "", false
}

// recordZeroProgressSwap tracks consecutive swaps with 0 completed turns AND
// child lifetime < 90s (excluding 1-shot pendingResumeFallback). It resets on
// any completed turn or lifetime >= 90s and trips CircuitOpen on 2 consecutive
// zero-progress swaps.
func (s *AutoSwapState) recordZeroProgressSwap(completedTurns int, lifetime time.Duration, isOneShotFallback bool) bool {
	if s == nil || isOneShotFallback {
		return false
	}
	if completedTurns > 0 || lifetime >= zeroProgressMinChildLifetime {
		s.ConsecutiveZeroProgress = 0
		s.LastZeroProgressEmail = ""
		s.LastZeroProgressAt = ""
		return false
	}
	s.ConsecutiveZeroProgress++
	if s.ConsecutiveZeroProgress >= zeroProgressConsecutiveLimit {
		s.CircuitOpen = true
		s.CircuitReason = fmt.Sprintf(
			"%d consecutive zero-progress swaps (completed_turns=%d, lifetime=%s); halting to protect accounts",
			s.ConsecutiveZeroProgress, completedTurns, formatDuration(lifetime.Seconds()),
		)
		s.CircuitTrippedAt = isoTime(autoSwapNow().UTC())
		return true
	}
	return false
}

func (s *AutoSwapState) setAccountCooldown(email string, until time.Time) {
	norm := normalizeEmail(email)
	if s == nil || norm == "" || until.IsZero() {
		return
	}
	if s.AccountCooldowns == nil {
		s.AccountCooldowns = map[string]string{}
	}
	if prev, err := parseUTC(s.AccountCooldowns[norm]); err == nil && prev.After(until) {
		return
	}
	s.AccountCooldowns[norm] = isoTime(until.UTC())
}

func (s *AutoSwapState) accountCooldownRemaining(email string, now time.Time) time.Duration {
	norm := normalizeEmail(email)
	if s == nil || norm == "" || len(s.AccountCooldowns) == 0 {
		return 0
	}
	raw := strings.TrimSpace(s.AccountCooldowns[norm])
	if raw == "" {
		return 0
	}
	until, err := parseUTC(raw)
	if err != nil || !until.After(now) {
		return 0
	}
	return until.Sub(now)
}

func (s *AutoSwapState) pruneExpiredAccountCooldowns(now time.Time) {
	if s == nil || len(s.AccountCooldowns) == 0 {
		return
	}
	for email, raw := range s.AccountCooldowns {
		if until, err := parseUTC(raw); err != nil || !until.After(now) {
			delete(s.AccountCooldowns, email)
		}
	}
}

// recordZeroProgressSwapForAccount tracks consecutive zero-progress swaps
// per account (excluding 1-shot pendingResumeFallback) so concurrent sessions
// failing on different accounts apply a per-account cooldown instead of
// tripping the global CircuitOpen breaker.
func (s *AutoSwapState) recordZeroProgressSwapForAccount(email string, completedTurns int, lifetime time.Duration, isOneShotFallback bool, now time.Time) bool {
	if s == nil || isOneShotFallback {
		return false
	}
	if now.IsZero() {
		now = autoSwapNow().UTC()
	}
	norm := normalizeEmail(email)
	if completedTurns > 0 || lifetime >= zeroProgressMinChildLifetime {
		if norm != "" {
			delete(s.AccountZeroProgress, norm)
			delete(s.AccountLastZeroProgressAt, norm)
		}
		s.ConsecutiveZeroProgress = 0
		s.LastZeroProgressEmail = ""
		s.LastZeroProgressAt = ""
		return false
	}
	if norm == "" {
		return false
	}
	if s.AccountLastZeroProgressAt != nil {
		if lastAt, err := parseUTC(s.AccountLastZeroProgressAt[norm]); err == nil {
			age := now.Sub(lastAt)
			if age >= 0 && age <= zeroProgressCrossTermDedupe {
				return false
			}
		}
	}
	if s.AccountZeroProgress == nil {
		s.AccountZeroProgress = map[string]int{}
	}
	if s.AccountLastZeroProgressAt == nil {
		s.AccountLastZeroProgressAt = map[string]string{}
	}
	s.AccountZeroProgress[norm]++
	s.AccountLastZeroProgressAt[norm] = isoTime(now.UTC())
	if s.AccountZeroProgress[norm] >= zeroProgressConsecutiveLimit {
		s.setAccountCooldown(norm, now.Add(rapidPostSwap429Window))
	}
	return false
}

func (a *Application) recordSwapTransitionAndCheckPingPong(from, to, class string, minDwell int, now time.Time) (string, bool) {
	if a == nil {
		return "", false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	lock := a.lockAutoSwapOrTrace()
	defer func() { _ = lock.Close() }()
	state := a.loadAutoSwapState()
	reason, tripped := state.recordSwapTransitionAndCheckPingPong(from, to, class, minDwell, now)
	a.saveAutoSwapState(state)
	return reason, tripped
}

func (a *Application) recordZeroProgressSwap(completedTurns int, lifetime time.Duration, isOneShotFallback bool) bool {
	if a == nil || isOneShotFallback {
		return false
	}
	lock := a.lockAutoSwapOrTrace()
	defer func() { _ = lock.Close() }()
	state := a.loadAutoSwapState()
	tripped := state.recordZeroProgressSwap(completedTurns, lifetime, false)
	a.saveAutoSwapState(state)
	return tripped
}

func (a *Application) recordZeroProgressSwapForAccount(email string, completedTurns int, lifetime time.Duration, isOneShotFallback bool) bool {
	if a == nil || isOneShotFallback {
		return false
	}
	lock := a.lockAutoSwapOrTrace()
	defer func() { _ = lock.Close() }()
	state := a.loadAutoSwapState()
	tripped := state.recordZeroProgressSwapForAccount(email, completedTurns, lifetime, false, autoSwapNow().UTC())
	a.saveAutoSwapState(state)
	return tripped
}

func (a *Application) isAutoSwapFailureTrigger(errMsg string) bool {
	lower := strings.ToLower(strings.TrimSpace(errMsg))
	if lower == "" {
		return false
	}
	return strings.HasPrefix(errMsg, eligibilityErrorPrefix) ||
		strings.Contains(lower, "401") ||
		strings.Contains(lower, "403") ||
		strings.Contains(lower, "oauth") ||
		strings.Contains(lower, "token") ||
		strings.Contains(lower, "invalid_grant") ||
		strings.Contains(lower, "verify") ||
		strings.Contains(lower, "suspend")
}

// resolveOrAttemptAutoSwap coordinates multi-window sessions under a shared
// file lock: if another session already switched the on-disk active account to
// a healthy account different from sessionEmail, this session adopts it cleanly
// without tripping rapid-429 breakers or consuming swap budgets.
func (a *Application) resolveOrAttemptAutoSwap(ctx context.Context, sessionEmail, profileName, family string, now time.Time) autoSwapOutcome {
	return a.resolveOrAttemptAutoSwapFor(ctx, sessionEmail, profileName, autoSwapNeed{Family: family}, now)
}

// autoSwapNeed is what the session needs from the next account: quota left in
// Family and, when the session named one, the ability to run Model (a session
// label such as "Orchestrator (Neon)").
type autoSwapNeed struct {
	Family            string
	ActiveModelFamily string
	Model             string
	Class             string
	LockedFamily      bool
}

// checksModel reports whether candidates are filtered by model. The filter is
// off when no model is named or no stored catalog lists it: then the label
// does not match Google's model ids and a missing entry proves nothing.
func (n autoSwapNeed) checksModel(accounts *Accounts) bool {
	return n.Model != "" && modelNamedInCatalogs(accounts, n.Model)
}

// attemptGuardrailedAutoSwap enforces every non-bypassable safety guardrail
// (global circuit breaker, TOS_VIOLATION halt, rapid-429 detection, dwell time,
// rolling 1h/24h budgets, protected/suspended exclusion, paid-tier preference,
// lazy single-candidate refresh, hysteresis >= switch_in_pct, and 3-8s human
// pacing jitter) before switching credentials.
func (a *Application) attemptGuardrailedAutoSwap(ctx context.Context, activeEmail, profileName, family string, now time.Time) autoSwapOutcome {
	return a.attemptGuardrailedAutoSwapFor(ctx, activeEmail, profileName, autoSwapNeed{Family: family}, now)
}

func (a *Application) attemptGuardrailedAutoSwapFor(ctx context.Context, activeEmail, profileName string, need autoSwapNeed, now time.Time) autoSwapOutcome {
	lock := a.lockAutoSwapOrTrace()
	defer func() { _ = lock.Close() }()
	return a.attemptGuardrailedAutoSwapLockedWithContext(ctx, activeEmail, "", profileName, need, now, true)
}

type autoSwapCandidate struct {
	email      string
	tierRank   int
	tierScore  int
	modelOK    bool // catalog shows it runs the session's model (filter on only)
	modelMatch modelMatch
	pct        float64
	known      bool
	age        time.Duration
	hasSnap    bool
	orderIdx   int
}

// autoSwapPool is the sorted candidate list plus what was left out of it.
type autoSwapPool struct {
	candidates       []autoSwapCandidate
	activeTierRank   int
	shortestCooldown time.Duration
	modelSkipped     int // accounts left out because they cannot run the model
	unknownCount     int // accounts with unknown model catalog
	fallbacks        []modelMismatchCandidate
	cooldownSame     []modelMismatchCandidate
	rejected         map[string]string
}

func (p *autoSwapPool) recordRejected(email, reason string) {
	if p == nil || email == "" || reason == "" {
		return
	}
	if p.rejected == nil {
		p.rejected = make(map[string]string)
	}
	if _, exists := p.rejected[email]; !exists {
		p.rejected[email] = reason
	}
}

func cooldownWaitSecondsForMax(shortest time.Duration, maxWaitSeconds int) int {
	if shortest <= 0 {
		return 0
	}
	if maxWaitSeconds <= 0 {
		maxWaitSeconds = defaultMaxWaitSeconds
	}
	if shortest > time.Duration(maxWaitSeconds)*time.Second {
		return 0
	}
	waitSec := int((shortest+time.Second-1)/time.Second) + 1
	if waitSec > maxWaitSeconds {
		waitSec = maxWaitSeconds
	}
	return waitSec
}

func recordShortestCooldown(shortest *time.Duration, wait time.Duration) {
	if wait > 0 && (*shortest == 0 || wait < *shortest) {
		*shortest = wait
	}
}

func (a *Application) checkAutoSwapPreGates(cfg AutoSwapConfig, accounts *Accounts, state *AutoSwapState, activeEmail, needFamily string, triggeredOnActive, skipDwell bool, now time.Time) (autoSwapOutcome, bool) {
	state.SwapTimestamps, _, _ = pruneRollingTimestamps(state.SwapTimestamps, now)
	state.pruneExpiredAccountCooldowns(now)
	sameRapidFamily := state.LastSwapFamily == "" || strings.TrimSpace(needFamily) == "" || strings.EqualFold(state.LastSwapFamily, strings.TrimSpace(needFamily))
	if triggeredOnActive && sameRapidFamily && state.LastSwapAt != "" && state.LastSwapEmail != "" && strings.EqualFold(state.LastSwapEmail, activeEmail) {
		if lastAt, parseErr := parseUTC(state.LastSwapAt); parseErr == nil {
			if since := now.Sub(lastAt); since >= 0 && since < rapidPostSwap429Window {
				state.setAccountCooldown(activeEmail, lastAt.Add(rapidPostSwap429Window))
				a.saveAutoSwapState(*state)
			}
		}
	}
	outcome, stopped, trip := autoSwapGateCheckWithOptions(cfg, accounts, *state, activeEmail, needFamily, triggeredOnActive, skipDwell, now)
	if trip != "" {
		a.tripAutoSwapCircuit(state, now, trip)
	}
	return outcome, stopped
}

// autoSwapGateCheck applies the pre-swap guardrails without changing any
// state. trip is the reason to open the circuit breaker, or "" when the
// guardrails only ask to wait or let the swap go ahead.
func autoSwapGateCheck(cfg AutoSwapConfig, accounts *Accounts, state AutoSwapState, activeEmail, needFamily string, triggeredOnActive bool, now time.Time) (outcome autoSwapOutcome, stopped bool, trip string) {
	return autoSwapGateCheckWithOptions(cfg, accounts, state, activeEmail, needFamily, triggeredOnActive, false, now)
}

func autoSwapGateCheckWithOptions(cfg AutoSwapConfig, accounts *Accounts, state AutoSwapState, activeEmail, needFamily string, triggeredOnActive, skipDwell bool, now time.Time) (outcome autoSwapOutcome, stopped bool, trip string) {
	if cfg.HaltOnTosViolation {
		for _, email := range accounts.Order {
			if accountIsSuspended(accounts.ByEmail[email]) {
				reason := "suspended account detected: " + email
				return autoSwapOutcome{Status: "circuit_open", Reason: reason}, true, reason
			}
		}
	}
	if !skipDwell && state.LastSwapAt != "" {
		if lastAt, parseErr := parseUTC(state.LastSwapAt); parseErr == nil {
			dwell := time.Duration(cfg.MinDwellSeconds) * time.Second
			if remaining := dwell - now.Sub(lastAt); remaining > 0 {
				waitSec := max(1, int((remaining+time.Second-1)/time.Second))
				return autoSwapOutcome{
					Status:      "dwell_wait",
					Reason:      fmt.Sprintf("minimum dwell time active (%s remaining)", formatDuration(remaining.Seconds())),
					WaitSeconds: waitSec,
				}, true, ""
			}
		}
	}
	kept, swaps1h, swaps24h := pruneRollingTimestamps(state.SwapTimestamps, now)
	if swaps1h >= cfg.MaxSwapsPerHour {
		return hourlyBudgetOutcome(kept, swaps1h, cfg.MaxSwapsPerHour, now), true, ""
	}
	if swaps24h >= cfg.MaxSwapsPerDay {
		return dailyBudgetOutcome(kept, swaps24h, cfg.MaxSwapsPerDay, cfg.MaxWaitSeconds, now), true, ""
	}
	return autoSwapOutcome{}, false, ""
}

// autoSwapJitter is a random human-like pause from the configured pacing range.
func autoSwapJitter(cfg AutoSwapConfig) time.Duration {
	jitter := time.Duration(cfg.PaceJitterMinMs) * time.Millisecond
	if cfg.PaceJitterMaxMs > cfg.PaceJitterMinMs {
		jitter += time.Duration(rand.IntN(cfg.PaceJitterMaxMs-cfg.PaceJitterMinMs)) * time.Millisecond
	}
	return jitter
}

func hourlyBudgetOutcome(stamps []string, swaps1h, maxPerHour int, now time.Time) autoSwapOutcome {
	waitSec := 0
	var earliest1h time.Time
	for _, raw := range stamps {
		if t, parseErr := parseUTC(raw); parseErr == nil {
			if age := now.Sub(t); age >= 0 && age <= time.Hour {
				if earliest1h.IsZero() || t.Before(earliest1h) {
					earliest1h = t
				}
			}
		}
	}
	if !earliest1h.IsZero() {
		if rem := earliest1h.Add(time.Hour).Sub(now); rem > 0 {
			waitSec = max(5, int((rem+time.Second-1)/time.Second))
		}
	}
	return autoSwapOutcome{
		Status:      "hourly_budget_exceeded",
		Reason:      fmt.Sprintf("hourly auto-swap budget reached (%d/%d)", swaps1h, maxPerHour),
		WaitSeconds: waitSec,
	}
}

func dailyBudgetOutcome(stamps []string, swaps24h, maxPerDay, maxWaitSeconds int, now time.Time) autoSwapOutcome {
	waitSec := 0
	var earliest24h time.Time
	for _, raw := range stamps {
		if t, parseErr := parseUTC(raw); parseErr == nil {
			if age := now.Sub(t); age >= 0 && age <= 24*time.Hour {
				if earliest24h.IsZero() || t.Before(earliest24h) {
					earliest24h = t
				}
			}
		}
	}
	if !earliest24h.IsZero() {
		if rem := earliest24h.Add(24 * time.Hour).Sub(now); rem > 0 {
			maxWait := maxWaitSeconds
			if maxWait <= 0 {
				maxWait = defaultMaxWaitSeconds
			}
			if rem <= time.Duration(maxWait)*time.Second {
				waitSec = max(5, int((rem+time.Second-1)/time.Second))
				if waitSec > maxWait {
					waitSec = maxWait
				}
			}
		}
	}
	return autoSwapOutcome{
		Status:      "daily_budget_exceeded",
		Reason:      fmt.Sprintf("daily auto-swap budget reached (%d/%d)", swaps24h, maxPerDay),
		WaitSeconds: waitSec,
	}
}

func (a *Application) attemptGuardrailedAutoSwapLockedWithContext(ctx context.Context, activeEmail, excludeEmail, profileName string, need autoSwapNeed, now time.Time, triggeredOnActive bool) autoSwapOutcome {
	return a.attemptGuardrailedAutoSwapWithOptions(ctx, activeEmail, excludeEmail, profileName, need, now, triggeredOnActive, false)
}

func (a *Application) attemptGuardrailedAutoSwapWithOptions(ctx context.Context, activeEmail, excludeEmail, profileName string, need autoSwapNeed, now time.Time, triggeredOnActive, skipDwell bool) autoSwapOutcome {
	wallStart := time.Now()
	if now.IsZero() {
		now = time.Now().UTC()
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
	cfg := settings.AutoSwap
	state := a.loadAutoSwapState()
	state.SwapTimestamps, _, _ = pruneRollingTimestamps(state.SwapTimestamps, now)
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
	triggerEmail := firstString(excludeEmail, activeEmail)
	if halt, stopped := a.checkAutoSwapPreGates(cfg, accounts, &state, triggerEmail, need.Family, triggeredOnActive, skipDwell, now); stopped {
		a.traceJournal("resolve", "pre_gate", triggerEmail, "", halt.Status, 0, time.Since(wallStart).Milliseconds(), map[string]any{
			"family":       need.Family,
			"wait_seconds": halt.WaitSeconds,
			"reason":       halt.Reason,
		})
		return halt
	}
	pool := a.collectAutoSwapCandidatesWithState(cfg, accounts, settings, &state, activeEmail, excludeEmail, profileName, need, now)
	checkModel := need.checksModel(accounts)
	chosenEmail := ""
	if len(pool.candidates) > 0 {
		var circuitErr *autoSwapOutcome
		chosenEmail, circuitErr = a.pickVerifiedAutoSwapCandidate(ctx, cfg, settings, accounts, &state, &pool, need, now)
		if circuitErr != nil {
			a.traceResolveOutcome(triggerEmail, "", pool, *circuitErr, time.Since(wallStart).Milliseconds(), need)
			return *circuitErr
		}
	}
	fallback := false
	if chosenEmail == "" && checkModel && cfg.ModelPolicy == "allow-fallback" && len(pool.fallbacks) > 0 {
		var circuitErr *autoSwapOutcome
		chosenEmail, circuitErr = a.pickVerifiedFallbackCandidate(ctx, cfg, settings, accounts, &state, &pool, need, now)
		if circuitErr != nil {
			a.traceResolveOutcome(triggerEmail, "", pool, *circuitErr, time.Since(wallStart).Milliseconds(), need)
			return *circuitErr
		}
		fallback = chosenEmail != ""
	}
	if chosenEmail == "" {
		recovery := earliestPoolRecoveryFor(accounts, settings, triggerEmail, profileName, need, now)
		waitSec := cooldownWaitSecondsForMax(pool.shortestCooldown, cfg.MaxWaitSeconds)
		sameAccountResume := false
		recoveryEmail := ""
		var resetAt time.Time
		if recovery.Found && recovery.WaitSeconds > 0 && (waitSec <= 0 || recovery.WaitSeconds <= waitSec) {
			waitSec = recovery.WaitSeconds
			sameAccountResume = recovery.SameAccountResume
			recoveryEmail = recovery.Email
			resetAt = recovery.ResetAt
		}
		if checkModel && cfg.ModelPolicy != "allow-fallback" && (pool.modelSkipped > 0 || pool.unknownCount > 0 || len(pool.fallbacks) > 0 || len(pool.cooldownSame) > 0) {
			out := autoSwapOutcome{
				Status:            "model_mismatch",
				Reason:            "no backup account can run " + need.Model,
				WaitSeconds:       waitSec,
				SameAccountResume: sameAccountResume,
				RecoveryEmail:     recoveryEmail,
				ResetAt:           resetAt,
				Mismatch:          pool.mismatchSummary(need.Model),
			}
			a.traceResolveOutcome(triggerEmail, "", pool, out, time.Since(wallStart).Milliseconds(), need)
			return out
		}
		reason := fmt.Sprintf("no candidate meets switch_in_pct (>= %d%%)", cfg.SwitchInPct)
		if len(pool.candidates) == 0 {
			reason = "no eligible backup account available"
			if pool.modelSkipped > 0 {
				reason = "no backup account can run " + need.Model
			}
		}
		out := autoSwapOutcome{
			Status:            "no_candidate",
			Reason:            reason,
			WaitSeconds:       waitSec,
			SameAccountResume: sameAccountResume,
			RecoveryEmail:     recoveryEmail,
			ResetAt:           resetAt,
		}
		a.traceResolveOutcome(triggerEmail, "", pool, out, time.Since(wallStart).Milliseconds(), need)
		return out
	}
	if fallback && activeEmail != "" && excludeEmail != "" &&
		!strings.EqualFold(activeEmail, excludeEmail) &&
		strings.EqualFold(chosenEmail, activeEmail) {
		if _, _, err := a.recheckAutoSwapTarget(ctx, triggerEmail, chosenEmail, profileName, need, now.Add(time.Since(wallStart)), true, adoptFloorSwitchIn); err != nil {
			return autoSwapOutcome{Status: "no_candidate", Reason: err.Error()}
		}
		out := autoSwapOutcome{
			Swapped:     true,
			Adopted:     true,
			Fallback:    true,
			TargetEmail: chosenEmail,
			Status:      "adopted",
			Reason:      fmt.Sprintf("adopted active fallback account %s (already switched from %s)", chosenEmail, excludeEmail),
		}
		a.traceResolveOutcome(triggerEmail, chosenEmail, pool, out, time.Since(wallStart).Milliseconds(), need)
		return out
	}
	out := a.commitAutoSwapTarget(ctx, cfg, profileName, accounts, state, triggerEmail, chosenEmail, need, now, wallStart, fallback)
	a.traceResolveOutcome(triggerEmail, out.TargetEmail, pool, out, time.Since(wallStart).Milliseconds(), need)
	return out
}

func (a *Application) traceResolveOutcome(account, target string, pool autoSwapPool, outcome autoSwapOutcome, elapsedMs int64, need autoSwapNeed) {
	data := map[string]any{
		"family":        need.Family,
		"active_family": need.ActiveModelFamily,
		"model":         need.Model,
		"candidates":    len(pool.candidates),
		"wait_seconds":  outcome.WaitSeconds,
		"reason":        outcome.Reason,
	}
	if len(pool.rejected) > 0 {
		data["rejected"] = pool.rejected
	}
	a.traceJournal("resolve", "result", account, target, outcome.Status, 0, elapsedMs, data)
}

func accountHadPoolResetSince(acc Account, family string, since, now time.Time) bool {
	if acc == nil || since.IsZero() {
		return false
	}
	snap := getMap(acc["quota_snapshot"])
	if snap == nil {
		return false
	}
	snapObs, snapObsErr := parseUTC(getString(snap, "observed_at"))
	family = strings.ToLower(strings.TrimSpace(family))
	for _, rawGroup := range getSlice(snap["groups"]) {
		group := getMap(rawGroup)
		if group == nil {
			continue
		}
		groupID := getString(group, "id")
		if family != "" && !poolInFamily(acc, groupID, family) {
			continue
		}
		for _, rawBucket := range getSlice(group["buckets"]) {
			bucket := getMap(rawBucket)
			if bucket == nil {
				continue
			}
			resetAt, err := parseUTC(confirmedQuotaReset(bucket))
			if err != nil {
				continue
			}
			if resetAt.After(since) && !resetAt.After(now) {
				return true
			}
			if frac, hasFrac := getFloat(bucket["remaining_fraction"]); hasFrac && !isPoolFractionUsedUp(frac) &&
				snapObsErr == nil && snapObs.After(since) && resetAt.After(now) {
				var windowDur time.Duration
				switch strings.ToLower(strings.TrimSpace(getString(bucket, "window"))) {
				case "5h":
					windowDur = 5 * time.Hour
				case "weekly":
					windowDur = 7 * 24 * time.Hour
				}
				if windowDur > 0 {
					prevReset := resetAt.Add(-windowDur)
					if prevReset.After(since) && !prevReset.After(now) {
						return true
					}
				}
			}
		}
	}
	return false
}

// Re-read both files after prompts, quota verification and pacing. Never refresh
// again here: a changed or stale target must be ranked again by the next attempt.
func (a *Application) recheckAutoSwapTarget(ctx context.Context, from, email, profile string, need autoSwapNeed, now time.Time, fallback bool, floor adoptFloorMode) (Account, AppSettings, error) {
	settings, err := a.loadSettings()
	if err != nil {
		return nil, settings, err
	}
	accounts, err := a.store.Load(true)
	if err != nil {
		return nil, settings, err
	}
	acc := accounts.ByEmail[email]
	state := a.loadAutoSwapState()
	if state.CircuitOpen || !freshCandidateQuota(acc, now, candidateStaleWindow(settings)) ||
		!a.isAdoptableAccountForSessionWithOptions(ctx, settings, accounts, &state, email, from, profile, need, fallback, floor, false, now) {
		return nil, settings, errors.New("selected account is no longer eligible")
	}
	return acc, settings, nil
}

func (a *Application) commitAutoSwapTarget(ctx context.Context, cfg AutoSwapConfig, profileName string, accounts *Accounts, state AutoSwapState, fromEmail, chosenEmail string, need autoSwapNeed, now, wallStart time.Time, fallback bool) autoSwapOutcome {
	toResetSince := func(prevAt time.Time) bool {
		return accountHadPoolResetSince(accounts.ByEmail[chosenEmail], need.Family, prevAt, now)
	}
	if reason, tripped := state.recordSwapTransitionAndCheckPingPongWithReset(fromEmail, chosenEmail, need.Class, cfg.MinDwellSeconds, now, toResetSince); tripped {
		a.tripAutoSwapCircuit(&state, now, reason)
		return autoSwapOutcome{Status: "circuit_open", Reason: reason}
	}
	autoSwapPaceSleep(ctx, autoSwapJitter(cfg))
	if ctx.Err() != nil {
		return autoSwapOutcome{Status: "cancelled", Reason: ctx.Err().Error()}
	}
	floor := adoptFloorSwitchIn
	if need.allowsLowWaterFallback() && !fallback {
		floor = adoptFloorLowWater
	}
	current, settings, err := a.recheckAutoSwapTarget(ctx, fromEmail, chosenEmail, profileName, need, now.Add(time.Since(wallStart)), fallback, floor)
	if err != nil {
		return autoSwapOutcome{Status: "no_candidate", Reason: err.Error()}
	}
	token, tokenErr := a.accountToken(ctx, current)
	if tokenErr != nil {
		return autoSwapOutcome{Status: "error", Reason: fmt.Sprintf("read credential for %s: %v", chosenEmail, tokenErr)}
	}
	reloadMode := settings.IDE.ReloadMode
	if reloadMode == "app-restart" {
		reloadMode = "hub-restart"
	}
	if !a.applyAccountWithAsyncIDE(ctx, token, chosenEmail, reloadMode) {
		return autoSwapOutcome{Status: "error", Reason: "failed to apply credentials for " + chosenEmail}
	}
	completedAt := now.UTC().Add(time.Since(wallStart))
	if n := len(state.RecentTransitions); n > 0 {
		state.RecentTransitions[n-1].At = isoTime(completedAt)
	}
	state.LastSwapAt = isoTime(completedAt)
	state.LastSwapEmail = chosenEmail
	state.LastSwapFamily = strings.ToLower(strings.TrimSpace(need.Family))
	state.LastManualSwitchAt = ""
	state.LastManualSwitchEmail = ""
	state.SwapTimestamps = append(state.SwapTimestamps, isoTime(completedAt))
	state.ConsecutiveFailures = 0
	a.saveAutoSwapState(state)
	return autoSwapOutcome{Swapped: true, Fallback: fallback, TargetEmail: chosenEmail, Status: "swapped", paced: true}
}

func latestHandoffFileInfo(home string) map[string]any {
	home = strings.TrimSpace(home)
	if home == "" {
		return nil
	}
	var bestName string
	var bestPath string
	var bestSize int64
	var bestMod time.Time
	for _, dir := range []string{handoffBaseDir(home), legacyHandoffBaseDir(home)} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasPrefix(name, "handoff-") || !strings.HasSuffix(name, ".md") || strings.HasSuffix(name, "-context.md") {
				continue
			}
			info, infoErr := entry.Info()
			if infoErr != nil {
				continue
			}
			if bestName == "" || info.ModTime().After(bestMod) || (info.ModTime().Equal(bestMod) && entry.Name() > bestName) {
				bestName = entry.Name()
				bestPath = filepath.Join(dir, bestName)
				bestSize = info.Size()
				bestMod = info.ModTime().UTC()
			}
		}
	}
	if bestName == "" {
		return nil
	}
	return map[string]any{
		"file":        bestName,
		"path":        bestPath,
		"size_bytes":  bestSize,
		"modified_at": isoTime(bestMod),
	}
}

func (a *Application) cmdAutoSwap(_ context.Context, opts extendedOptions, positional []string) int {
	sub := "status"
	if len(positional) > 0 {
		sub = strings.ToLower(strings.TrimSpace(positional[0]))
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("auto-swap "+sub, opts, err)
	}
	accounts, err := a.store.Load(false)
	if err != nil {
		return a.extendedError("auto-swap "+sub, opts, err)
	}
	now := time.Now().UTC()
	state := a.loadAutoSwapState()
	kept, swaps1h, swaps24h := pruneRollingTimestamps(state.SwapTimestamps, now)
	state.SwapTimestamps = kept
	var protectedEmails, suspendedEmails []string
	for _, email := range accounts.Order {
		acc := accounts.ByEmail[email]
		if accountIsProtected(acc) {
			protectedEmails = append(protectedEmails, email)
		}
		if accountIsSuspended(acc) {
			suspendedEmails = append(suspendedEmails, email)
		}
	}
	switch sub {
	case "enable", "disable":
		return a.cmdAutoSwapToggle(opts, sub == "enable", accounts, protectedEmails, suspendedEmails)
	case "sessions":
		return a.cmdAutoSwapSessions(opts)
	case "status":
		return a.cmdAutoSwapStatus(opts, settings, state, swaps1h, swaps24h, protectedEmails, suspendedEmails, now)
	case "reset":
		return a.cmdAutoSwapReset(opts, suspendedEmails)
	default:
		return a.extendedError("auto-swap", opts, errors.New("usage: auto-swap <enable|disable|status|sessions|reset>"))
	}
}

func (a *Application) cmdAutoSwapToggle(opts extendedOptions, enable bool, accounts *Accounts, protectedEmails, suspendedEmails []string) int {
	sub := "disable"
	if enable {
		sub = "enable"
	}
	updated, updateErr := a.store.UpdateSettings(func(s *AppSettings) error {
		s.AutoSwap.Enabled = enable
		if enable && opts.Handoff != "" {
			s.AutoSwap.HandoffMode = opts.Handoff
		}
		return nil
	})
	if updateErr != nil {
		return a.extendedError("auto-swap "+sub, opts, updateErr)
	}
	var warnings []string
	if enable && len(protectedEmails) == 0 && accounts.Len() > 0 {
		warnings = append(warnings, "no primary account is protected; run 'agy-swap account protect <email>' to keep a primary account out of automatic rotation")
	}
	if warning := resumeHandoffWarning(updated.AutoSwap); enable && warning != "" {
		warnings = append(warnings, warning)
	}
	if enable && len(suspendedEmails) > 0 {
		warnings = append(warnings, fmt.Sprintf("%d account(s) marked SUSPENDED (%s); auto-swap will halt until resolved", len(suspendedEmails), strings.Join(suspendedEmails, ", ")))
	}
	data := map[string]any{
		"enabled":      updated.AutoSwap.Enabled,
		"handoff_mode": updated.AutoSwap.HandoffMode,
	}
	if opts.JSON {
		return a.extendedResult("auto-swap "+sub, opts, data, warnings)
	}
	if enable {
		fmt.Fprintf(a.Out, "✓ Auto-swap enabled (handoff=%s). Launch supervised sessions with 'agy-swap run' or 'agy-swap run -c'.\n", updated.AutoSwap.HandoffMode)
	} else {
		fmt.Fprintln(a.Out, "✓ Auto-swap disabled.")
	}
	for _, w := range warnings {
		fmt.Fprintf(a.Err, "! %s\n", w)
	}
	return 0
}

func (a *Application) cmdAutoSwapStatus(opts extendedOptions, settings AppSettings, state AutoSwapState, swaps1h, swaps24h int, protectedEmails, suspendedEmails []string, now time.Time) int {
	dwellRemaining := 0
	if state.LastSwapAt != "" {
		if lastAt, parseErr := parseUTC(state.LastSwapAt); parseErr == nil {
			if rem := time.Duration(settings.AutoSwap.MinDwellSeconds)*time.Second - now.Sub(lastAt); rem > 0 {
				dwellRemaining = int(rem.Seconds())
			}
		}
	}
	sessions, _ := discoverSupervisedSessionsFunc(a.paths.Home)
	autoSessions := 0
	for _, s := range sessions {
		if s.AutoSwap {
			autoSessions++
		}
	}
	latestHandoff := latestHandoffFileInfo(a.paths.Home)
	data := map[string]any{
		"enabled":                      settings.AutoSwap.Enabled,
		"mode":                         settings.AutoSwap.Mode,
		"handoff_mode":                 settings.AutoSwap.HandoffMode,
		"handoff_max_bytes":            settings.AutoSwap.HandoffMaxBytes,
		"max_wait_seconds":             settings.AutoSwap.MaxWaitSeconds,
		"tier_policy":                  settings.AutoSwap.TierPolicy,
		"model_policy":                 settings.AutoSwap.ModelPolicy,
		"same_account_model_policy":    settings.AutoSwap.SameAccountModelPolicy,
		"model_prompt_timeout_seconds": settings.AutoSwap.ModelPromptTimeoutSeconds,
		"exclude_free_tier":            settings.AutoSwap.ExcludeFreeTier,
		"circuit_open":                 state.CircuitOpen,
		"circuit_reason":               state.CircuitReason,
		"circuit_tripped_at":           state.CircuitTrippedAt,
		"consecutive_zero_progress":    state.ConsecutiveZeroProgress,
		"last_swap_at":                 state.LastSwapAt,
		"last_swap_email":              state.LastSwapEmail,
		"last_manual_switch_at":        state.LastManualSwitchAt,
		"last_manual_switch_email":     state.LastManualSwitchEmail,
		"swaps_1h":                     swaps1h,
		"max_swaps_per_hour":           settings.AutoSwap.MaxSwapsPerHour,
		"swaps_24h":                    swaps24h,
		"max_swaps_per_day":            settings.AutoSwap.MaxSwapsPerDay,
		"min_dwell_seconds":            settings.AutoSwap.MinDwellSeconds,
		"dwell_remaining_seconds":      dwellRemaining,
		"switch_out_pct":               settings.AutoSwap.SwitchOutPct,
		"switch_in_pct":                settings.AutoSwap.SwitchInPct,
		"active_sessions":              len(sessions),
		"supervised_sessions":          autoSessions,
		"protected_accounts":           protectedEmails,
		"suspended_accounts":           suspendedEmails,
	}
	if latestHandoff != nil {
		data["latest_handoff"] = latestHandoff
	}
	if opts.JSON {
		return a.extendedResult("auto-swap status", opts, data, nil)
	}
	circuitLabel := "closed (armed)"
	if state.CircuitOpen {
		circuitLabel = "OPEN (" + firstString(state.CircuitReason, "halted") + ")"
	}
	fmt.Fprintf(a.Out, "Auto-swap:        enabled=%v · mode=%s · handoff=%s\n", settings.AutoSwap.Enabled, settings.AutoSwap.Mode, settings.AutoSwap.HandoffMode)
	fmt.Fprintf(a.Out, "Tier policy:      %s · exclude_free_tier=%v\n", settings.AutoSwap.TierPolicy, settings.AutoSwap.ExcludeFreeTier)
	fmt.Fprintf(a.Out, "Model policy:     %s · same-account %s · prompt timeout %ds\n", settings.AutoSwap.ModelPolicy, settings.AutoSwap.SameAccountModelPolicy, settings.AutoSwap.ModelPromptTimeoutSeconds)
	fmt.Fprintf(a.Out, "Circuit breaker:  %s\n", circuitLabel)
	fmt.Fprintf(a.Out, "Budgets:          %d/%d per hour · %d/%d per 24h · min dwell %ds\n", swaps1h, settings.AutoSwap.MaxSwapsPerHour, swaps24h, settings.AutoSwap.MaxSwapsPerDay, settings.AutoSwap.MinDwellSeconds)
	fmt.Fprintf(a.Out, "Thresholds:       switch_out <= %d%% · switch_in >= %d%%\n", settings.AutoSwap.SwitchOutPct, settings.AutoSwap.SwitchInPct)
	handoffLine := fmt.Sprintf("max %d KB · max wait %s", settings.AutoSwap.HandoffMaxBytes/1024, formatDuration(float64(settings.AutoSwap.MaxWaitSeconds)))
	if latestHandoff != nil {
		if sz, ok := latestHandoff["size_bytes"].(int64); ok {
			handoffLine += fmt.Sprintf(" · latest %s (%.1f KB)", getString(latestHandoff, "file"), float64(sz)/1024.0)
		}
	}
	fmt.Fprintf(a.Out, "Handoff:          %s\n", handoffLine)
	fmt.Fprintf(a.Out, "Sessions:         %d active (%d auto-swap)\n", len(sessions), autoSessions)
	if state.LastSwapEmail != "" {
		fmt.Fprintf(a.Out, "Last swap:        %s at %s\n", state.LastSwapEmail, state.LastSwapAt)
	}
	if state.LastManualSwitchEmail != "" {
		fmt.Fprintf(a.Out, "Last manual:      %s at %s\n", state.LastManualSwitchEmail, state.LastManualSwitchAt)
	}
	if len(protectedEmails) > 0 {
		fmt.Fprintf(a.Out, "Protected:        %s\n", strings.Join(protectedEmails, ", "))
	}
	if len(suspendedEmails) > 0 {
		fmt.Fprintf(a.Out, "Suspended:        %s (circuit will trip again until resolved)\n", strings.Join(suspendedEmails, ", "))
	}
	return 0
}

func (a *Application) cmdAutoSwapReset(opts extendedOptions, suspendedEmails []string) int {
	lock, err := a.lockAutoSwap()
	if err != nil {
		return a.extendedError("auto-swap reset", opts, err)
	}
	defer func() { _ = lock.Close() }()
	state := a.loadAutoSwapState()
	kept, swaps1h, swaps24h := pruneRollingTimestamps(state.SwapTimestamps, time.Now().UTC())
	state.SwapTimestamps = kept
	wasOpen := state.CircuitOpen
	state.CircuitOpen = false
	state.CircuitReason = ""
	state.CircuitTrippedAt = ""
	state.LastSwapAt = ""
	state.LastSwapEmail = ""
	state.LastSwapFamily = ""
	state.ConsecutiveFailures = 0
	state.ConsecutiveZeroProgress = 0
	state.LastZeroProgressEmail = ""
	state.LastZeroProgressAt = ""
	state.LastManualSwitchAt = ""
	state.LastManualSwitchEmail = ""
	state.AccountCooldowns = nil
	state.AccountZeroProgress = nil
	state.AccountLastZeroProgressAt = nil
	state.RecentTransitions = nil
	if err := a.saveAutoSwapReset(state); err != nil {
		return a.extendedError("auto-swap reset", opts, err)
	}
	var warnings []string
	if len(suspendedEmails) > 0 {
		warnings = append(warnings, fmt.Sprintf("%d account(s) still marked SUSPENDED (%s); remove or resolve them before auto-swapping", len(suspendedEmails), strings.Join(suspendedEmails, ", ")))
	}
	data := map[string]any{
		"reset":              true,
		"previously_open":    wasOpen,
		"swaps_1h":           swaps1h,
		"swaps_24h":          swaps24h,
		"suspended_accounts": suspendedEmails,
	}
	if opts.JSON {
		return a.extendedResult("auto-swap reset", opts, data, warnings)
	}
	fmt.Fprintln(a.Out, "✓ Auto-swap circuit breaker reset (rolling hourly/daily budgets preserved).")
	for _, w := range warnings {
		fmt.Fprintf(a.Err, "! %s\n", w)
	}
	return 0
}
