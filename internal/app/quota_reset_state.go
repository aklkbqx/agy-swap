package app

import (
	"strings"
	"time"
)

const quotaResetReboundSlack = 15 * time.Second

// confirmedQuotaReset is for decisions and outputs without an estimate label.
func confirmedQuotaReset(bucket map[string]any) string {
	if bucket["reset_estimated"] == true {
		return ""
	}
	return getString(bucket, "reset_at")
}

// effectivePoolState is the single source of truth for time-aware pool reset
// state, feeding both quotaGroupHealthsAt (display.go) and poolViews
// (tui_pools.go) so CLI and TUI surfaces never disagree.
type effectivePoolState struct {
	ID                  string
	Label               string
	Weekly              poolLimit
	FiveHour            poolLimit
	Limiting            poolLimit
	LimitingWindow      string // provider window name
	Paused              bool   // weekly<=0 && !fiveHour.present && id!=poolArgon
	CooldownActive      bool   // active auto_429 or non-superseded log cooldown > 0 blocks rebound
	CooldownReason      string // "auto_429" | "manual" | "log" | ""
	CooldownUntil       time.Time
	ReportedFraction    float64 // raw limiting fraction before any cooldown clamping
	FiveHourResetPassed bool    // 5h reset_at + 15s <= now -> neutral "reset · verify" (NEVER 100%)
	WeeklyResetPassed   bool    // weekly reset_at + 15s <= now -> neutral "reset passed" (NEVER 100%)
	ReboundedToWeekly   bool    // FiveHourResetPassed && !CooldownActive && !Paused && weekly.present && weekly.fraction > 0 && !WeeklyResetPassed
	Stale               bool    // any bucket reset_at < now
	BackIn              time.Duration

	weeklyName   string
	fiveHourName string
	other        poolLimit
	otherName    string
	otherWindow  string
	limitingName string
}

type poolCooldownInfo struct {
	maxWait        time.Duration
	maxReason      string
	maxResetAt     time.Time
	fresherWait    time.Duration
	fresherReason  string
	fresherResetAt time.Time
	hasFresher     bool
}

func cooldownReasonLabel(source string) string {
	switch strings.TrimSpace(source) {
	case cooldown429Source:
		return "rate-limit cooldown"
	case "manual":
		return "manual cooldown"
	case "log":
		return "log cooldown"
	default:
		return "cooldown"
	}
}

func poolCooldownDetails(account Account, poolID string, now time.Time) poolCooldownInfo {
	if now.IsZero() {
		return poolCooldownInfo{}
	}
	var snapObs time.Time
	if snap := getMap(account["quota_snapshot"]); snap != nil {
		snapObs, _ = parseUTC(getString(snap, "observed_at"))
	}
	var info poolCooldownInfo
	for _, limit := range activeLimits(account, now) {
		if isStaleLogLimitSupersededBySnapshotAt(account, limit.Limit, now) {
			continue
		}
		limitFamily := getString(limit.Limit, "family")
		if limitFamily != "" && !familiesOverlap(account, limitFamily, poolID) {
			continue
		}
		src := strings.TrimSpace(getString(limit.Limit, "source"))
		resetAt, resetErr := parseUTC(getString(limit.Limit, "reset_at"))
		if resetErr != nil {
			resetAt = now.Add(limit.Remaining)
		}
		if limit.Remaining > info.maxWait {
			info.maxWait = limit.Remaining
			info.maxReason = src
			info.maxResetAt = resetAt
		}
		limitObs, obsErr := parseUTC(getString(limit.Limit, "observed_at"))
		isFreshAuto429 := src == cooldown429Source &&
			obsErr == nil && !snapObs.IsZero() && snapObs.Sub(limitObs) < auto429SnapshotSupersedeMinAge
		if (obsErr == nil && (snapObs.IsZero() || !limitObs.Before(snapObs))) || isFreshAuto429 {
			info.hasFresher = true
			if limit.Remaining > info.fresherWait {
				info.fresherWait = limit.Remaining
				info.fresherReason = src
				info.fresherResetAt = resetAt
			}
		}
	}
	return info
}

// poolCooldownRemaining returns the longest active quota_limits cooldown
// (auto_429 or non-superseded log limit) overlapping poolID at now.
func poolCooldownRemaining(account Account, poolID string, now time.Time) time.Duration {
	return poolCooldownDetails(account, poolID, now).maxWait
}

// A duplicate from a completed cycle must not mask a still-binding limit.
// Keep an expired-only bucket for reset and rebound handling below.
func preferWindowLimit(cur, next poolLimit, now time.Time) bool {
	if cur.present && !now.IsZero() {
		expired := func(l poolLimit) bool {
			return !l.resetAt.IsZero() && !now.Before(l.resetAt.Add(quotaResetReboundSlack))
		}
		if expired(cur) != expired(next) {
			return expired(cur)
		}
	}
	return tighterPoolLimit(cur, next)
}

func tighterPoolLimit(cur, cand poolLimit) bool {
	if !cur.present {
		return true
	}
	if cand.fraction != cur.fraction {
		return cand.fraction < cur.fraction
	}
	if cand.resetAt.IsZero() {
		return false
	}
	if cur.resetAt.IsZero() {
		return true
	}
	if isPoolFractionUsedUp(cand.fraction) {
		return cand.resetAt.After(cur.resetAt)
	}
	return cand.resetAt.Before(cur.resetAt)
}

// effectivePoolResetStates computes time-aware reset state for every quota
// group in account. When now.IsZero(), it returns raw snapshot state without
// time-based rebound or expiry flags (preserving tier.go compatibility).
func effectivePoolResetStates(account Account, now time.Time) []effectivePoolState {
	groups := quotaGroups(account)
	states := make([]effectivePoolState, 0, len(groups))
	for _, raw := range groups {
		group := getMap(raw)
		id := strings.ToLower(cleanText(getString(group, "id")))
		st := effectivePoolState{
			ID:    id,
			Label: poolLabel(id, getString(group, "name")),
		}
		for _, rawBucket := range getSlice(group["buckets"]) {
			bucket := getMap(rawBucket)
			fraction, ok := getFloat(bucket["remaining_fraction"])
			if !ok {
				continue
			}
			resetAt, _ := parseUTC(confirmedQuotaReset(bucket))
			limit := poolLimit{present: true, fraction: max(0, min(1, fraction)), resetAt: resetAt}
			bucketName := cleanText(getString(bucket, "name"))
			switch getString(bucket, "window") {
			case "weekly":
				if preferWindowLimit(st.Weekly, limit, now) {
					st.Weekly = limit
					st.weeklyName = bucketName
				}
			case "5h":
				if preferWindowLimit(st.FiveHour, limit, now) {
					st.FiveHour = limit
					st.fiveHourName = bucketName
				}
			default:
				if !now.IsZero() && !resetAt.IsZero() && !now.Before(resetAt.Add(quotaResetReboundSlack)) {
					st.Stale = true
					continue
				}
				if tighterPoolLimit(st.other, limit) {
					st.otherWindow = getString(bucket, "window")
					st.other = limit
					st.otherName = bucketName
				}
				continue
			}
			if !now.IsZero() && !resetAt.IsZero() && resetAt.Before(now) {
				st.Stale = true
			}
		}
		if !st.Weekly.present && !st.FiveHour.present && !st.other.present {
			continue
		}
		states = append(states, resolveEffectivePoolState(account, st, now))
	}
	return states
}

// Additional windows (daily, monthly, etc.) also constrain a pool after
// the 5-hour limit resets. Preserve the legacy plan-only window label.
func (st *effectivePoolState) applyOtherLimit() {
	if st.other.present && tighterPoolLimit(st.Limiting, st.other) {
		st.Limiting, st.limitingName, st.LimitingWindow = st.other, st.otherName, st.otherWindow
		if st.LimitingWindow == "plan" {
			st.LimitingWindow = ""
		}
	}
}

func resolveEffectivePoolState(account Account, st effectivePoolState, now time.Time) effectivePoolState {
	switch {
	case st.Weekly.present:
		st.Limiting, st.LimitingWindow, st.limitingName = st.Weekly, "weekly", st.weeklyName
		if st.FiveHour.present && st.FiveHour.fraction < st.Weekly.fraction {
			st.Limiting, st.LimitingWindow, st.limitingName = st.FiveHour, "5h", st.fiveHourName
		}
	case st.FiveHour.present:
		st.Limiting, st.LimitingWindow, st.limitingName = st.FiveHour, "5h", st.fiveHourName
	}
	st.applyOtherLimit()
	// Argon is weekly-only and has no 5-hour limit to pause.
	st.Paused = st.Weekly.present && isPoolFractionUsedUp(st.Weekly.fraction) && !st.FiveHour.present && st.ID != poolArgon
	st.ReportedFraction = st.Limiting.fraction
	if now.IsZero() {
		return st
	}
	cd := poolCooldownDetails(account, st.ID, now)
	cooldownWait := cd.maxWait
	st.CooldownActive = cooldownWait > 0
	if st.CooldownActive {
		st.CooldownReason = cd.maxReason
		st.CooldownUntil = cd.maxResetAt
	}
	if st.FiveHour.present && !st.FiveHour.resetAt.IsZero() && !now.Before(st.FiveHour.resetAt.Add(quotaResetReboundSlack)) {
		st.FiveHourResetPassed = true
	}
	if st.Weekly.present && !st.Weekly.resetAt.IsZero() && !now.Before(st.Weekly.resetAt.Add(quotaResetReboundSlack)) {
		st.WeeklyResetPassed = true
	}
	st.ReboundedToWeekly = st.FiveHourResetPassed &&
		!st.CooldownActive &&
		!st.Paused &&
		st.Weekly.present &&
		!isPoolFractionUsedUp(st.Weekly.fraction) &&
		!st.WeeklyResetPassed
	if st.ReboundedToWeekly {
		st.Limiting = st.Weekly
		st.LimitingWindow = "weekly"
		st.limitingName = st.weeklyName
		st.applyOtherLimit()
		st.ReboundedToWeekly = st.LimitingWindow == "weekly"
		st.ReportedFraction = st.Limiting.fraction
	}
	// If a live 429/log/manual cooldown was observed at or after the cached quota
	// snapshot, clamp effective availability to 0 while preserving raw window
	// values and labeling the block with its cooldown reason rather than a
	// spoofed provider window name.
	if cd.hasFresher && cd.fresherWait > 0 && !isPoolFractionUsedUp(st.Limiting.fraction) {
		st.Limiting = poolLimit{present: true, fraction: 0, resetAt: cd.fresherResetAt}
		if !st.CooldownActive || cd.fresherWait >= cd.maxWait {
			st.CooldownReason = cd.fresherReason
			st.CooldownUntil = cd.fresherResetAt
			st.limitingName = cooldownReasonLabel(cd.fresherReason)
		} else {
			st.limitingName = cooldownReasonLabel(st.CooldownReason)
		}
		if cd.fresherWait <= 6*time.Hour {
			st.LimitingWindow = "5h"
			if st.FiveHour.present {
				st.FiveHour.fraction = 0
				st.FiveHour.resetAt = cd.fresherResetAt
			}
		} else {
			st.LimitingWindow = "weekly"
			if st.Weekly.present {
				st.Weekly.fraction = 0
				st.Weekly.resetAt = cd.fresherResetAt
			}
		}
	}
	if isPoolFractionUsedUp(st.Limiting.fraction) || st.CooldownActive {
		if isPoolFractionUsedUp(st.Limiting.fraction) && !st.Limiting.resetAt.IsZero() {
			if left := st.Limiting.resetAt.Sub(now); left > 0 {
				st.BackIn = left
			}
		}
		if cooldownWait > st.BackIn {
			st.BackIn = cooldownWait
		}
	}
	return st
}
