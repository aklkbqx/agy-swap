package app

import (
	"strings"
	"time"
)

const quotaResetReboundSlack = 15 * time.Second

// effectivePoolState is the single source of truth for time-aware pool reset
// state, feeding both quotaGroupHealthsAt (display.go) and poolViews
// (tui_pools.go) so CLI and TUI surfaces never disagree.
type effectivePoolState struct {
	ID                  string
	Label               string
	Weekly              poolLimit
	FiveHour            poolLimit
	Limiting            poolLimit
	LimitingWindow      string // "weekly" | "5h"
	Paused              bool   // weekly<=0 && !fiveHour.present && id!=poolArgon
	CooldownActive      bool   // active auto_429 or non-superseded log cooldown > 0 blocks rebound
	FiveHourResetPassed bool   // 5h reset_at + 15s <= now -> neutral "reset · verify" (NEVER 100%)
	WeeklyResetPassed   bool   // weekly reset_at + 15s <= now -> neutral "reset passed" (NEVER 100%)
	ReboundedToWeekly   bool   // FiveHourResetPassed && !CooldownActive && !Paused && weekly.present && weekly.fraction > 0 && !WeeklyResetPassed
	Stale               bool   // any bucket reset_at < now
	BackIn              time.Duration

	weeklyName   string
	fiveHourName string
	other        poolLimit
	otherName    string
	limitingName string
}

// isLogLimitSupersededByRawSnapshot mirrors isStaleLogLimitSupersededBySnapshot
// using the raw (zero-time) snapshot so poolCooldownDetails never recurses back
// into effectivePoolResetStates via accountFamilyRemainingPct.
func isLogLimitSupersededByRawSnapshot(account Account, limit map[string]any) bool {
	if account == nil || limit == nil || getString(limit, "source") != "log" {
		return false
	}
	snapshot := getMap(account["quota_snapshot"])
	if snapshot == nil {
		return false
	}
	snapObs, err1 := parseUTC(getString(snapshot, "observed_at"))
	limitObs, err2 := parseUTC(getString(limit, "observed_at"))
	if err1 != nil || err2 != nil || !snapObs.After(limitObs) {
		return false
	}
	limitFamily := getString(limit, "family")
	wait, matched := quotaWait(account, snapObs, limitFamily)
	if !matched || wait > 0 {
		return false
	}
	pct, known := rawAccountFamilyRemainingPct(account, limitFamily)
	return known && pct >= 5.0
}

type poolCooldownInfo struct {
	maxWait        time.Duration
	fresherWait    time.Duration
	fresherResetAt time.Time
	hasFresher     bool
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
		if isLogLimitSupersededByRawSnapshot(account, limit.Limit) {
			continue
		}
		limitFamily := getString(limit.Limit, "family")
		if limitFamily != "" && !familiesOverlap(account, limitFamily, poolID) {
			continue
		}
		if limit.Remaining > info.maxWait {
			info.maxWait = limit.Remaining
		}
		limitObs, obsErr := parseUTC(getString(limit.Limit, "observed_at"))
		if obsErr == nil && (snapObs.IsZero() || !limitObs.Before(snapObs)) {
			info.hasFresher = true
			if limit.Remaining > info.fresherWait {
				info.fresherWait = limit.Remaining
				if resetAt, resetErr := parseUTC(getString(limit.Limit, "reset_at")); resetErr == nil {
					info.fresherResetAt = resetAt
				} else {
					info.fresherResetAt = now.Add(limit.Remaining)
				}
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
			resetAt, _ := parseUTC(getString(bucket, "reset_at"))
			limit := poolLimit{present: true, fraction: max(0, min(1, fraction)), resetAt: resetAt}
			bucketName := cleanText(getString(bucket, "name"))
			switch getString(bucket, "window") {
			case "weekly":
				if tighterPoolLimit(st.Weekly, limit) {
					st.Weekly = limit
					st.weeklyName = bucketName
				}
			case "5h":
				if tighterPoolLimit(st.FiveHour, limit) {
					st.FiveHour = limit
					st.fiveHourName = bucketName
				}
			default:
				if tighterPoolLimit(st.other, limit) {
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

func resolveEffectivePoolState(account Account, st effectivePoolState, now time.Time) effectivePoolState {
	switch {
	case st.Weekly.present:
		st.Limiting, st.LimitingWindow, st.limitingName = st.Weekly, "weekly", st.weeklyName
		if st.FiveHour.present && st.FiveHour.fraction < st.Weekly.fraction {
			st.Limiting, st.LimitingWindow, st.limitingName = st.FiveHour, "5h", st.fiveHourName
		}
	case st.FiveHour.present:
		st.Limiting, st.LimitingWindow, st.limitingName = st.FiveHour, "5h", st.fiveHourName
	default:
		st.Limiting, st.limitingName = st.other, st.otherName
	}
	// Argon is weekly-only and has no 5-hour limit to pause.
	st.Paused = st.Weekly.present && isPoolFractionUsedUp(st.Weekly.fraction) && !st.FiveHour.present && st.ID != poolArgon
	if now.IsZero() {
		return st
	}
	cd := poolCooldownDetails(account, st.ID, now)
	cooldownWait := cd.maxWait
	st.CooldownActive = cooldownWait > 0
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
	}
	// If a live 429/log cooldown was observed at or after the cached quota
	// snapshot, do not let a stale non-zero snapshot mask the active exhaustion.
	if cd.hasFresher && cd.fresherWait > 0 && !isPoolFractionUsedUp(st.Limiting.fraction) {
		st.Limiting = poolLimit{present: true, fraction: 0, resetAt: cd.fresherResetAt}
		if cd.fresherWait <= 6*time.Hour {
			st.LimitingWindow = "5h"
			st.limitingName = firstString(st.fiveHourName, "5-Hour")
			if st.FiveHour.present {
				st.FiveHour.fraction = 0
				st.FiveHour.resetAt = cd.fresherResetAt
			}
		} else {
			st.LimitingWindow = "weekly"
			st.limitingName = firstString(st.weeklyName, "Weekly")
			if st.Weekly.present {
				st.Weekly.fraction = 0
				st.Weekly.resetAt = cd.fresherResetAt
			}
		}
	}
	if isPoolFractionUsedUp(st.Limiting.fraction) {
		if !st.Limiting.resetAt.IsZero() {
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
