package app

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// AutoSwapState persists rolling auto-swap budgets and the global circuit
// breaker inside runtime-state.json so safety limits survive process restarts.
type AutoSwapState struct {
	CircuitOpen         bool     `json:"circuit_open,omitempty"`
	CircuitReason       string   `json:"circuit_reason,omitempty"`
	CircuitTrippedAt    string   `json:"circuit_tripped_at,omitempty"`
	LastSwapAt          string   `json:"last_swap_at,omitempty"`
	LastSwapEmail       string   `json:"last_swap_email,omitempty"`
	SwapTimestamps      []string `json:"swap_timestamps,omitempty"`
	ConsecutiveFailures int      `json:"consecutive_failures,omitempty"`
}

const rapidPostSwap429Window = 60 * time.Second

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
	Swapped     bool   `json:"swapped"`
	Adopted     bool   `json:"adopted,omitempty"`
	TargetEmail string `json:"target_email,omitempty"`
	Status      string `json:"status"` // swapped, adopted, circuit_open, dwell_wait, hourly_budget_exceeded, daily_budget_exceeded, no_candidate, disabled
	Reason      string `json:"reason,omitempty"`
	WaitSeconds int    `json:"wait_seconds,omitempty"`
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
	return resolveAccountTier(account).Class == tierClassFree
}

func accountFamilyRemainingPct(account Account, family string) (float64, bool) {
	groups := quotaGroupHealths(account)
	var best *quotaGroupHealth
	for i := range groups {
		g := &groups[i]
		if !poolInFamily(account, g.id, family) {
			continue
		}
		if best == nil || g.fraction < best.fraction {
			best = g
		}
	}
	if best == nil {
		return 0, false
	}
	return best.fraction * 100, true
}

func (a *Application) loadAutoSwapState() AutoSwapState {
	rt := a.loadNotificationState()
	if rt.AutoSwap == nil {
		return AutoSwapState{}
	}
	return *rt.AutoSwap
}

func (a *Application) saveAutoSwapState(state AutoSwapState) {
	rt := a.loadNotificationState()
	copyState := state
	rt.AutoSwap = &copyState
	a.saveNotificationState(rt)
}

func (a *Application) tripAutoSwapCircuit(state *AutoSwapState, now time.Time, reason string) {
	state.CircuitOpen = true
	state.CircuitReason = strings.TrimSpace(reason)
	state.CircuitTrippedAt = isoTime(now.UTC())
	a.saveAutoSwapState(*state)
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
	Family string
	Model  string
}

// checksModel reports whether candidates are filtered by model. The filter is
// off when no model is named or no stored catalog lists it: then the label
// does not match Google's model ids and a missing entry proves nothing.
func (n autoSwapNeed) checksModel(accounts *Accounts) bool {
	return n.Model != "" && modelNamedInCatalogs(accounts, n.Model)
}

// lacksModel reports whether the account's catalog shows it cannot run the
// model. An unknown catalog never excludes an account.
func (n autoSwapNeed) lacksModel(acc Account) bool {
	supported, known := accountModelSupport(acc, n.Model)
	return known && !supported
}

func (a *Application) resolveOrAttemptAutoSwapFor(ctx context.Context, sessionEmail, profileName string, need autoSwapNeed, now time.Time) autoSwapOutcome {
	family := need.Family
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
	accounts, err := a.store.Load(true)
	if err != nil {
		return autoSwapOutcome{Status: "error", Reason: err.Error()}
	}
	diskActive := a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	if sessionEmail != "" && diskActive != "" && !strings.EqualFold(diskActive, sessionEmail) {
		if diskAcc, ok := accounts.ByEmail[diskActive]; ok &&
			!accountIsSuspended(diskAcc) &&
			(!settings.AutoSwap.ExcludeFreeTier || !accountIsFreeTier(diskAcc)) {
			if _, inelig := accountEligibility(diskAcc); !inelig {
				staleWindow := candidateStaleWindow(settings)
				age, hasSnap := quotaAge(diskAcc, now)
				refreshedOK := true
				if (!hasSnap || age > staleWindow) && a.quota != nil {
					failures := a.quota.RefreshEmails(ctx, accounts, []string{diskActive})
					if failures[diskActive] != "" {
						refreshedOK = false
					} else {
						diskAcc = accounts.ByEmail[diskActive]
					}
				}
				// Adopting an account that cannot run the session's model would
				// fail the next request the same way; pick a capable one instead.
				modelOK := !need.checksModel(accounts) || !need.lacksModel(diskAcc)
				if refreshedOK && modelOK && !accountIsSuspended(diskAcc) {
					if _, ineligAfter := accountEligibility(diskAcc); !ineligAfter {
						wait, hasWait := accountCooldown(diskAcc, now, family)
						pct, known := accountFamilyRemainingPct(diskAcc, family)
						if (!hasWait || wait <= 0) && (!known || pct >= float64(settings.AutoSwap.SwitchInPct)) {
							return autoSwapOutcome{
								Swapped:     true,
								Adopted:     true,
								TargetEmail: diskActive,
								Status:      "adopted",
								Reason:      fmt.Sprintf("adopted active account %s (already switched from %s)", diskActive, sessionEmail),
							}
						}
					}
				}
			}
		}
		return a.attemptGuardrailedAutoSwapLockedWithContext(ctx, diskActive, sessionEmail, profileName, need, now, false)
	}
	return a.attemptGuardrailedAutoSwapLockedWithContext(ctx, firstString(sessionEmail, diskActive), "", profileName, need, now, true)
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
	if lockPath := autoSwapLockPath(a.paths.ConfigDir); lockPath != "" {
		if ensurePrivateDir(filepath.Dir(lockPath)) == nil {
			if lock, err := acquireFileLock(lockPath); err == nil {
				defer func() { _ = lock.Close() }()
			}
		}
	}
	return a.attemptGuardrailedAutoSwapLockedWithContext(ctx, activeEmail, "", profileName, need, now, true)
}

type autoSwapCandidate struct {
	email     string
	tierRank  int
	tierScore int
	modelOK   bool // catalog shows it runs the session's model (filter on only)
	pct       float64
	known     bool
	age       time.Duration
	hasSnap   bool
	orderIdx  int
}

// autoSwapPool is the sorted candidate list plus what was left out of it.
type autoSwapPool struct {
	candidates       []autoSwapCandidate
	activeTierRank   int
	shortestCooldown time.Duration
	modelSkipped     int // accounts left out because they cannot run the model
}

func cooldownWaitSeconds(shortest time.Duration) int {
	if shortest > 0 && shortest <= 30*time.Minute {
		return int((shortest+time.Second-1)/time.Second) + 1
	}
	return 0
}

func recordShortestCooldown(shortest *time.Duration, wait time.Duration) {
	if wait > 0 && (*shortest == 0 || wait < *shortest) {
		*shortest = wait
	}
}

func (a *Application) checkAutoSwapPreGates(cfg AutoSwapConfig, accounts *Accounts, state *AutoSwapState, activeEmail string, triggeredOnActive bool, now time.Time) (autoSwapOutcome, bool) {
	if cfg.HaltOnTosViolation {
		for _, email := range accounts.Order {
			if accountIsSuspended(accounts.ByEmail[email]) {
				reason := "suspended account detected: " + email
				a.tripAutoSwapCircuit(state, now, reason)
				return autoSwapOutcome{Status: "circuit_open", Reason: reason}, true
			}
		}
	}
	if triggeredOnActive && state.LastSwapAt != "" && state.LastSwapEmail != "" && strings.EqualFold(state.LastSwapEmail, activeEmail) {
		if lastAt, parseErr := parseUTC(state.LastSwapAt); parseErr == nil {
			if since := now.Sub(lastAt); since >= 0 && since < rapidPostSwap429Window {
				reason := fmt.Sprintf("rapid exhaustion on %s (%ds after last swap); halting to protect accounts", activeEmail, int(since.Seconds()))
				a.tripAutoSwapCircuit(state, now, reason)
				return autoSwapOutcome{Status: "circuit_open", Reason: reason}, true
			}
		}
	}
	if state.LastSwapAt != "" {
		if lastAt, parseErr := parseUTC(state.LastSwapAt); parseErr == nil {
			dwell := time.Duration(cfg.MinDwellSeconds) * time.Second
			if remaining := dwell - now.Sub(lastAt); remaining > 0 {
				waitSec := max(1, int((remaining+time.Second-1)/time.Second))
				return autoSwapOutcome{
					Status:      "dwell_wait",
					Reason:      fmt.Sprintf("minimum dwell time active (%s remaining)", formatDuration(remaining.Seconds())),
					WaitSeconds: waitSec,
				}, true
			}
		}
	}
	kept, swaps1h, swaps24h := pruneRollingTimestamps(state.SwapTimestamps, now)
	state.SwapTimestamps = kept
	if swaps1h >= cfg.MaxSwapsPerHour {
		return hourlyBudgetOutcome(state.SwapTimestamps, swaps1h, cfg.MaxSwapsPerHour, now), true
	}
	if swaps24h >= cfg.MaxSwapsPerDay {
		return autoSwapOutcome{
			Status: "daily_budget_exceeded",
			Reason: fmt.Sprintf("daily auto-swap budget reached (%d/%d)", swaps24h, cfg.MaxSwapsPerDay),
		}, true
	}
	return autoSwapOutcome{}, false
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
	candidates := make([]autoSwapCandidate, 0, accounts.Len())
	var shortestCooldown time.Duration
	modelSkipped := 0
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
		if wait, hasWait := accountCooldown(acc, now, family); hasWait && wait > 0 {
			recordShortestCooldown(&shortestCooldown, wait)
			continue
		}
		modelOK := false
		if checkModel {
			supported, modelKnown := accountModelSupport(acc, need.Model)
			if modelKnown && !supported {
				modelSkipped++
				continue
			}
			modelOK = supported
		}
		pct, known := accountFamilyRemainingPct(acc, family)
		age, hasSnap := quotaAge(acc, now)
		candidates = append(candidates, autoSwapCandidate{
			email: email, tierRank: rank,
			tierScore: tierPriorityScore(activeTierRank, rank, cfg.TierPolicy, cfg.PreferPaidTiers),
			modelOK:   modelOK,
			pct:       pct, known: known, age: age, hasSnap: hasSnap, orderIdx: idx,
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].tierScore != candidates[j].tierScore {
			return candidates[i].tierScore < candidates[j].tierScore
		}
		if candidates[i].modelOK != candidates[j].modelOK {
			return candidates[i].modelOK // proven to run the model beats an unknown catalog
		}
		if candidates[i].known != candidates[j].known {
			return candidates[i].known
		}
		if candidates[i].pct != candidates[j].pct {
			return candidates[i].pct > candidates[j].pct
		}
		return candidates[i].orderIdx < candidates[j].orderIdx
	})
	return autoSwapPool{candidates: candidates, activeTierRank: activeTierRank, shortestCooldown: shortestCooldown, modelSkipped: modelSkipped}
}

func (a *Application) pickVerifiedAutoSwapCandidate(ctx context.Context, cfg AutoSwapConfig, settings AppSettings, accounts *Accounts, state *AutoSwapState, candidates []autoSwapCandidate, activeTierRank int, need autoSwapNeed, now time.Time, shortestCooldown *time.Duration) (string, *autoSwapOutcome) {
	family := need.Family
	checkModel := need.checksModel(accounts)
	staleWindow := candidateStaleWindow(settings)
	attemptFailures := 0
	for _, cand := range candidates {
		acc := accounts.ByEmail[cand.email]
		if !cand.hasSnap || cand.age > staleWindow {
			failures := a.quota.RefreshEmails(ctx, accounts, []string{cand.email})
			if accountIsSuspended(accounts.ByEmail[cand.email]) {
				reason := "suspended account discovered during candidate check: " + cand.email
				a.tripAutoSwapCircuit(state, now, reason)
				return "", &autoSwapOutcome{Status: "circuit_open", Reason: reason}
			}
			if failure := failures[cand.email]; failure != "" {
				if a.isAutoSwapFailureTrigger(failure) {
					attemptFailures++
					state.ConsecutiveFailures = attemptFailures
					if attemptFailures >= 2 {
						reason := fmt.Sprintf("%d consecutive candidate auth/eligibility failures (latest %s: %s)", attemptFailures, cand.email, failure)
						a.tripAutoSwapCircuit(state, now, reason)
						return "", &autoSwapOutcome{Status: "circuit_open", Reason: reason}
					}
				}
				continue
			}
			acc = accounts.ByEmail[cand.email]
		}
		if accountIsSuspended(acc) {
			reason := "suspended account detected: " + cand.email
			a.tripAutoSwapCircuit(state, now, reason)
			return "", &autoSwapOutcome{Status: "circuit_open", Reason: reason}
		}
		if _, ineligible := accountEligibility(acc); ineligible {
			attemptFailures++
			if attemptFailures >= 2 {
				reason := fmt.Sprintf("%d consecutive ineligible candidates", attemptFailures)
				a.tripAutoSwapCircuit(state, now, reason)
				return "", &autoSwapOutcome{Status: "circuit_open", Reason: reason}
			}
			continue
		}
		if (cfg.ExcludeFreeTier && accountIsFreeTier(acc)) || (cfg.TierPolicy == "same-tier-only" && activeTierRank >= 0 && accountTierRank(acc) != activeTierRank) {
			continue
		}
		if checkModel && need.lacksModel(acc) { // a refresh brought a catalog without the model
			continue
		}
		if wait, hasWait := accountCooldown(acc, now, family); hasWait && wait > 0 {
			recordShortestCooldown(shortestCooldown, wait)
			continue
		}
		if pct, known := accountFamilyRemainingPct(acc, family); !known || pct < float64(cfg.SwitchInPct) {
			continue
		}
		return cand.email, nil
	}
	return "", nil
}

func (a *Application) attemptGuardrailedAutoSwapLockedWithContext(ctx context.Context, activeEmail, excludeEmail, profileName string, need autoSwapNeed, now time.Time, triggeredOnActive bool) autoSwapOutcome {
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
	if halt, stopped := a.checkAutoSwapPreGates(cfg, accounts, &state, activeEmail, triggeredOnActive, now); stopped {
		return halt
	}
	pool := a.collectAutoSwapCandidates(cfg, accounts, settings, activeEmail, excludeEmail, profileName, need, now)
	shortestCooldown := pool.shortestCooldown
	if len(pool.candidates) == 0 {
		reason := "no eligible backup account available"
		if pool.modelSkipped > 0 {
			reason = "no backup account can run " + need.Model
		}
		return autoSwapOutcome{Status: "no_candidate", Reason: reason, WaitSeconds: cooldownWaitSeconds(shortestCooldown)}
	}
	chosenEmail, circuitErr := a.pickVerifiedAutoSwapCandidate(ctx, cfg, settings, accounts, &state, pool.candidates, pool.activeTierRank, need, now, &shortestCooldown)
	if circuitErr != nil {
		return *circuitErr
	}
	if chosenEmail == "" {
		return autoSwapOutcome{
			Status:      "no_candidate",
			Reason:      fmt.Sprintf("no candidate meets switch_in_pct (>= %d%%)", cfg.SwitchInPct),
			WaitSeconds: cooldownWaitSeconds(shortestCooldown),
		}
	}
	token, tokenErr := a.accountToken(ctx, accounts.ByEmail[chosenEmail])
	if tokenErr != nil {
		return autoSwapOutcome{Status: "error", Reason: fmt.Sprintf("read credential for %s: %v", chosenEmail, tokenErr)}
	}
	jitter := time.Duration(cfg.PaceJitterMinMs) * time.Millisecond
	if cfg.PaceJitterMaxMs > cfg.PaceJitterMinMs {
		jitter += time.Duration(rand.IntN(cfg.PaceJitterMaxMs-cfg.PaceJitterMinMs)) * time.Millisecond
	}
	autoSwapPaceSleep(ctx, jitter)
	if ctx.Err() != nil {
		return autoSwapOutcome{Status: "cancelled", Reason: ctx.Err().Error()}
	}
	reloadMode := settings.IDE.ReloadMode
	if reloadMode == "app-restart" {
		reloadMode = "hub-restart"
	}
	if !a.applyAccountWithMode(ctx, token, chosenEmail, reloadMode) {
		return autoSwapOutcome{Status: "error", Reason: "failed to apply credentials for " + chosenEmail}
	}
	completedAt := now.UTC().Add(time.Since(wallStart))
	state.LastSwapAt = isoTime(completedAt)
	state.LastSwapEmail = chosenEmail
	state.SwapTimestamps = append(state.SwapTimestamps, isoTime(completedAt))
	state.ConsecutiveFailures = 0
	a.saveAutoSwapState(state)
	return autoSwapOutcome{Swapped: true, TargetEmail: chosenEmail, Status: "swapped"}
}

func latestHandoffFileInfo(home string) map[string]any {
	home = strings.TrimSpace(home)
	if home == "" {
		return nil
	}
	dir := filepath.Join(home, ".gemini", "agy-swap", "handoffs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var bestName string
	var bestPath string
	var bestSize int64
	var bestMod time.Time
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "handoff-") || !strings.HasSuffix(entry.Name(), ".md") {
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
		return a.cmdAutoSwapReset(opts, state, swaps1h, swaps24h, suspendedEmails)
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
	if enable && updated.AutoSwap.HandoffMode == "resume" {
		warnings = append(warnings, "handoff_mode=resume reuses conversation trajectory across accounts; prefer clean-summary")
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
	sessions, _ := discoverSupervisedSessions(a.paths.Home)
	autoSessions := 0
	for _, s := range sessions {
		if s.AutoSwap {
			autoSessions++
		}
	}
	latestHandoff := latestHandoffFileInfo(a.paths.Home)
	data := map[string]any{
		"enabled":                 settings.AutoSwap.Enabled,
		"mode":                    settings.AutoSwap.Mode,
		"handoff_mode":            settings.AutoSwap.HandoffMode,
		"handoff_max_bytes":       settings.AutoSwap.HandoffMaxBytes,
		"max_wait_seconds":        settings.AutoSwap.MaxWaitSeconds,
		"tier_policy":             settings.AutoSwap.TierPolicy,
		"exclude_free_tier":       settings.AutoSwap.ExcludeFreeTier,
		"circuit_open":            state.CircuitOpen,
		"circuit_reason":          state.CircuitReason,
		"circuit_tripped_at":      state.CircuitTrippedAt,
		"last_swap_at":            state.LastSwapAt,
		"last_swap_email":         state.LastSwapEmail,
		"swaps_1h":                swaps1h,
		"max_swaps_per_hour":      settings.AutoSwap.MaxSwapsPerHour,
		"swaps_24h":               swaps24h,
		"max_swaps_per_day":       settings.AutoSwap.MaxSwapsPerDay,
		"min_dwell_seconds":       settings.AutoSwap.MinDwellSeconds,
		"dwell_remaining_seconds": dwellRemaining,
		"switch_out_pct":          settings.AutoSwap.SwitchOutPct,
		"switch_in_pct":           settings.AutoSwap.SwitchInPct,
		"active_sessions":         len(sessions),
		"supervised_sessions":     autoSessions,
		"protected_accounts":      protectedEmails,
		"suspended_accounts":      suspendedEmails,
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
	if len(protectedEmails) > 0 {
		fmt.Fprintf(a.Out, "Protected:        %s\n", strings.Join(protectedEmails, ", "))
	}
	if len(suspendedEmails) > 0 {
		fmt.Fprintf(a.Out, "Suspended:        %s (circuit will trip again until resolved)\n", strings.Join(suspendedEmails, ", "))
	}
	return 0
}

func (a *Application) cmdAutoSwapReset(opts extendedOptions, state AutoSwapState, swaps1h, swaps24h int, suspendedEmails []string) int {
	wasOpen := state.CircuitOpen
	state.CircuitOpen = false
	state.CircuitReason = ""
	state.CircuitTrippedAt = ""
	state.ConsecutiveFailures = 0
	a.saveAutoSwapState(state)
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
