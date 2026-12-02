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

// poolCooldownRemaining returns the longest active quota_limits cooldown
// (auto_429 or non-superseded log limit) overlapping poolID at now.
func poolCooldownRemaining(account Account, poolID string, now time.Time) time.Duration {
	if now.IsZero() {
		return 0
	}
	var maxWait time.Duration
	for _, limit := range activeLimits(account, now) {
		if isStaleLogLimitSupersededBySnapshot(account, limit.Limit) {
			continue
		}
		limitFamily := getString(limit.Limit, "family")
		if limitFamily == "" || familiesOverlap(account, limitFamily, poolID) {
			if limit.Remaining > maxWait {
				maxWait = limit.Remaining
			}
		}
	}
	return maxWait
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
				st.Weekly = limit
				st.weeklyName = bucketName
			case "5h":
				st.FiveHour = limit
				st.fiveHourName = bucketName
			default:
				if !st.other.present || limit.fraction < st.other.fraction {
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
	st.Paused = st.Weekly.present && st.Weekly.fraction <= 0 && !st.FiveHour.present && st.ID != poolArgon
	if now.IsZero() {
		return st
	}
	cooldownWait := poolCooldownRemaining(account, st.ID, now)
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
		st.Weekly.fraction > 0 &&
		!st.WeeklyResetPassed
	if st.ReboundedToWeekly {
		st.Limiting = st.Weekly
		st.LimitingWindow = "weekly"
		st.limitingName = st.weeklyName
	}
	if st.Limiting.fraction <= 0 {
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
