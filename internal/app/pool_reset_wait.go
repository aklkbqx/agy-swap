package app

import (
	"encoding/binary"
	"hash/fnv"
	"strings"
	"time"
)

const poolRecoveryPctEpsilon = 1e-6

// poolResetClockSkewSchedule is the bounded post-reset probe retry schedule
// when Google's backend briefly returns 0% after reset_at due to clock skew.
var poolResetClockSkewSchedule = []time.Duration{
	30 * time.Second,
	60 * time.Second,
	120 * time.Second,
	300 * time.Second,
}

// poolRecoveryTarget describes the earliest eligible account expected to
// recover above SwitchInPct (including same-account post-reset resume).
type poolRecoveryTarget struct {
	Email             string
	ResetAt           time.Time
	Wait              time.Duration
	WaitSeconds       int
	SameAccountResume bool
	Found             bool
}

// accountTokenReauthRequired reports whether an account has been quarantined
// after OAuth invalidation (token_status == "reauth_required").
func accountTokenReauthRequired(account Account) bool {
	if account == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(getString(account, "token_status")), "reauth_required")
}

// clockSkewRetryDelay returns the bounded retry backoff for 0-based post-reset
// clock-skew probe attempt (30s -> 60s -> 120s -> 300s).
func clockSkewRetryDelay(attempt int) (time.Duration, bool) {
	if attempt < 0 || attempt >= len(poolResetClockSkewSchedule) {
		return 0, false
	}
	return poolResetClockSkewSchedule[attempt], true
}

// pidWakeJitter returns a deterministic 0–20s per-PID wake stagger so multiple
// waiting terminals targeting the same reset_at do not stampede simultaneously.
func pidWakeJitter(pid int) time.Duration {
	if pid <= 0 {
		return 0
	}
	h := fnv.New32a()
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], uint64(pid))
	_, _ = h.Write(buf[:])
	return time.Duration(h.Sum32()%21) * time.Second
}

// wakeTimeWithJitter computes the jittered post-reset wake time:
// reset_at + 15s rebound slack + safeResetJitter(15–45s) + pidWakeJitter(0–20s).
func wakeTimeWithJitter(resetAt time.Time, targetEmail string, pid int) time.Time {
	if resetAt.IsZero() {
		return time.Time{}
	}
	email := normalizeEmail(targetEmail)
	return resetAt.UTC().
		Add(quotaResetReboundSlack).
		Add(safeResetJitter(email)).
		Add(pidWakeJitter(pid))
}

// earliestPoolRecovery finds the earliest eligible account across the pool
// (including activeEmail as a same-account reset candidate) expected to recover
// above cfg.SwitchInPct within cfg.MaxWaitSeconds.
func earliestPoolRecovery(accounts *Accounts, cfg AutoSwapConfig, activeEmail, profile, need string, now time.Time) poolRecoveryTarget {
	return earliestPoolRecoveryFor(accounts, AppSettings{AutoSwap: cfg}, activeEmail, profile, autoSwapNeed{Family: need}, now)
}

// earliestPoolRecoveryFor is the full variant of earliestPoolRecovery with
// profile scoping and model-catalog filtering from AppSettings and autoSwapNeed.
func earliestPoolRecoveryFor(accounts *Accounts, settings AppSettings, activeEmail, profileName string, need autoSwapNeed, now time.Time) poolRecoveryTarget {
	if accounts == nil || accounts.Len() == 0 {
		return poolRecoveryTarget{}
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cfg := settings.AutoSwap
	switchIn := float64(cfg.SwitchInPct)
	if cfg.SwitchInPct <= 0 {
		switchIn = float64(defaultSettings().AutoSwap.SwitchInPct)
	}
	sameAccountFloor := float64(max(cfg.SwitchOutPct, 1))
	maxWaitSec := cfg.MaxWaitSeconds
	if maxWaitSec <= 0 {
		maxWaitSec = defaultMaxWaitSeconds
	}
	maxWait := time.Duration(maxWaitSec) * time.Second
	checkModel := need.checksModel(accounts)

	allowed := map[string]bool{}
	hasProfileScope := false
	if profileName != "" && len(settings.Profiles) > 0 {
		if _, ok := settings.Profiles[profileName]; ok {
			hasProfileScope = true
			for _, e := range scopedEligibleEmails(accounts, settings, profileName, "") {
				allowed[strings.ToLower(e)] = true
			}
		}
	}

	activeTierRank := -1
	if activeEmail != "" {
		if activeAcc, ok := accounts.Get(activeEmail); ok && activeAcc != nil {
			activeTierRank = accountTierRank(activeAcc)
		}
	}

	var best poolRecoveryTarget
	for _, email := range accounts.Order {
		acc := accounts.ByEmail[email]
		if acc == nil {
			continue
		}
		isActive := activeEmail != "" && strings.EqualFold(email, activeEmail)
		if hasProfileScope && !allowed[strings.ToLower(email)] && !isActive {
			continue
		}
		if accountIsSuspended(acc) || accountTokenReauthRequired(acc) {
			continue
		}
		if _, inelig := accountEligibility(acc); inelig {
			continue
		}
		if !isActive && accountIsProtected(acc) {
			continue
		}
		if cfg.ExcludeFreeTier && accountIsFreeTier(acc) {
			continue
		}
		if !isActive && cfg.TierPolicy == "same-tier-only" && activeTierRank >= 0 && accountTierRank(acc) != activeTierRank {
			continue
		}
		if checkModel && cfg.ModelPolicy != "allow-fallback" {
			match := accountModelMatch(acc, need.Model)
			if (match == modelMatchDisabled || match == modelMatchAbsent) && modelCatalogFresh(acc, now) {
				continue
			}
		}
		if need.isCrossActiveFamilyFor(acc) {
			if isActive {
				// Never drain a live session running ActiveModelFamily to wait for
				// a different error family to reset on the same account.
				continue
			}
			if !accountHasDualFamilyHeadroom(acc, cfg, need, now) {
				continue
			}
		}

		waitFamily := firstString(need.Family, need.ActiveModelFamily)
		wait, resetAt, ok := accountPoolRecoveryWaitForMode(acc, waitFamily, switchIn, sameAccountFloor, isActive, now)
		if !ok || wait <= 0 || wait > maxWait {
			continue
		}
		waitSec := cooldownWaitSecondsForMax(wait, maxWaitSec)
		if waitSec <= 0 {
			continue
		}
		if !best.Found || wait < best.Wait || (wait == best.Wait && best.SameAccountResume && !isActive) {
			best = poolRecoveryTarget{
				Email:             email,
				ResetAt:           resetAt.UTC(),
				Wait:              wait,
				WaitSeconds:       waitSec,
				SameAccountResume: isActive,
				Found:             true,
			}
		}
	}
	return best
}

func accountPoolRecoveryWait(acc Account, family string, switchIn float64, now time.Time) (time.Duration, time.Time, bool) {
	return accountPoolRecoveryWaitForMode(acc, family, switchIn, switchIn, false, now)
}

func accountPoolRecoveryWaitForMode(acc Account, family string, switchIn, sameAccountFloor float64, isActive bool, now time.Time) (time.Duration, time.Time, bool) {
	states := effectivePoolResetStates(acc, now)
	anyFamily := strings.TrimSpace(family) == ""
	var accWait time.Duration
	var accResetAt time.Time
	matchedPool := false
	hasRecoverable := false

	for _, st := range states {
		if !poolInFamily(acc, st.ID, family) {
			continue
		}
		matchedPool = true
		cooldown := poolCooldownRemaining(acc, st.ID, now)
		var bucketWait time.Duration
		var bucketResetAt time.Time
		unrecoverable := false

		if st.Limiting.fraction*100+poolRecoveryPctEpsilon < switchIn {
			targetReset := recoveryResetTimeForPoolMode(st, switchIn, sameAccountFloor, isActive)
			switch {
			case targetReset.IsZero():
				if cooldown <= 0 {
					if !anyFamily {
						return 0, time.Time{}, false
					}
					unrecoverable = true
				}
			case targetReset.After(now):
				bucketWait = targetReset.Sub(now)
				bucketResetAt = targetReset
			case targetReset.Add(quotaResetReboundSlack).After(now):
				bucketWait = targetReset.Add(quotaResetReboundSlack).Sub(now)
				bucketResetAt = targetReset
			default:
				if cooldown <= 0 {
					if !anyFamily {
						return 0, time.Time{}, false
					}
					unrecoverable = true
				}
			}
		}
		if unrecoverable {
			continue
		}

		poolWait := bucketWait
		poolResetAt := bucketResetAt
		if cooldown > poolWait {
			poolWait = cooldown
			poolResetAt = now.Add(cooldown)
		}
		if anyFamily {
			// For empty-family lookups, if any shared pool is already usable,
			// no wait is needed; otherwise take the earliest recovering pool.
			if poolWait <= 0 {
				return 0, time.Time{}, false
			}
			if !hasRecoverable || poolWait < accWait {
				hasRecoverable = true
				accWait = poolWait
				accResetAt = poolResetAt
			}
			continue
		}
		if poolWait > accWait {
			accWait = poolWait
			accResetAt = poolResetAt
		}
	}

	if !matchedPool {
		if cooldown, hasWait := accountCooldown(acc, now, family); hasWait && cooldown > 0 {
			return cooldown, now.Add(cooldown), true
		}
		return 0, time.Time{}, false
	}
	if accWait <= 0 {
		return 0, time.Time{}, false
	}
	return accWait, accResetAt, true
}

func recoveryResetTimeForPool(st effectivePoolState, switchIn float64) time.Time {
	return recoveryResetTimeForPoolMode(st, switchIn, switchIn, false)
}

func recoveryResetTimeForPoolMode(st effectivePoolState, switchIn, sameAccountFloor float64, isActive bool) time.Time {
	fiveHour := st.FiveHour
	if !fiveHour.present && st.LimitingWindow == "5h" && st.Limiting.present && !st.Limiting.resetAt.IsZero() {
		fiveHour = st.Limiting
	}
	switch {
	case fiveHour.present && st.Weekly.present:
		if isActive {
			fiveHourIsTighter := fiveHour.fraction+poolRecoveryPctEpsilon < st.Weekly.fraction
			if !st.Paused && fiveHourIsTighter && st.Weekly.fraction*100 > sameAccountFloor+poolRecoveryPctEpsilon {
				return fiveHour.resetAt
			}
			if !st.Weekly.resetAt.IsZero() && fiveHour.fraction*100 <= sameAccountFloor+poolRecoveryPctEpsilon && fiveHour.resetAt.After(st.Weekly.resetAt) {
				return fiveHour.resetAt
			}
			return st.Weekly.resetAt
		}
		if !st.Paused && st.Weekly.fraction*100+poolRecoveryPctEpsilon >= switchIn {
			return fiveHour.resetAt
		}
		if !st.Weekly.resetAt.IsZero() && fiveHour.fraction*100+poolRecoveryPctEpsilon < switchIn && fiveHour.resetAt.After(st.Weekly.resetAt) {
			return fiveHour.resetAt
		}
		return st.Weekly.resetAt
	case st.Weekly.present:
		return st.Weekly.resetAt
	case fiveHour.present:
		return fiveHour.resetAt
	default:
		return st.Limiting.resetAt
	}
}
