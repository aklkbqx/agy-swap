package app

import (
	"time"
)

// The pool model behind the dashboard: each account has the shared model pools
// (Gemini, Claude/GPT) and, on some Pro accounts, a weekly Argon pool; each pool has a weekly
// and an optional 5-hour limit. These functions only read the saved quota
// snapshot; they draw nothing.

// Thresholds match the quota bars and the CLI list: green above 30%, yellow at
// 30% or less, red at 10% or less, and used up below 0.5% (which displays as 0%).
const (
	poolLowFraction       = .3
	poolNearlyOutFraction = .1
	poolUsedUpFraction    = .005
)

func isPoolFractionUsedUp(fraction float64) bool {
	return fraction < poolUsedUpFraction
}

type poolState uint8

const (
	poolPlenty poolState = iota
	poolLow
	poolNearlyOut
	poolUsedUp
)

func poolStateFor(fraction float64) poolState {
	switch {
	case isPoolFractionUsedUp(fraction):
		return poolUsedUp
	case fraction <= poolNearlyOutFraction:
		return poolNearlyOut
	case fraction <= poolLowFraction:
		return poolLow
	}
	return poolPlenty
}

type poolLimit struct {
	present  bool
	fraction float64
	resetAt  time.Time
}

type poolView struct {
	id             string
	label          string
	weekly         poolLimit
	fiveHour       poolLimit
	other          poolLimit
	otherWindow    string
	limiting       poolLimit
	limitingWindow string
	state          poolState
	// paused: the weekly limit is used up and Google reports no active 5-hour
	// limit, so the 5-hour limit waits for the weekly reset. Weekly-only pools
	// (Argon) are never paused.
	paused bool
	// backIn is how long until a used-up pool has quota again, 0 otherwise.
	backIn time.Duration
	// stale: a reset time has already passed, so the saved numbers are old.
	stale               bool
	fiveHourResetPassed bool
	weeklyResetPassed   bool
	reboundedToWeekly   bool
	cooldownActive      bool
}

func poolLabel(id, name string) string {
	return quotaGroupLabel(map[string]any{"id": id, "name": name})
}

func poolViews(account Account, now time.Time) []poolView {
	var gemini, others []poolView
	for _, st := range effectivePoolResetStates(account, now) {
		if !st.Weekly.present && !st.FiveHour.present && !st.other.present {
			continue
		}
		view := poolView{
			id:                  st.ID,
			label:               st.Label,
			weekly:              st.Weekly,
			fiveHour:            st.FiveHour,
			other:               st.other,
			otherWindow:         st.otherWindow,
			limiting:            st.Limiting,
			limitingWindow:      st.LimitingWindow,
			state:               poolStateFor(st.Limiting.fraction),
			paused:              st.Paused,
			backIn:              st.BackIn,
			stale:               st.Stale,
			fiveHourResetPassed: st.FiveHourResetPassed,
			weeklyResetPassed:   st.WeeklyResetPassed,
			reboundedToWeekly:   st.ReboundedToWeekly,
			cooldownActive:      st.CooldownActive,
		}
		if view.id == "gemini" {
			gemini = append(gemini, view)
		} else {
			others = append(others, view)
		}
	}
	return append(gemini, others...)
}

type tuiAccountStatus uint8

const (
	statusPending tuiAccountStatus = iota
	statusReady
	statusLow
	statusGeminiOnly
	statusClaudeGPTOnly
	statusLimited
	statusNoToken
	statusAttention
	statusVerify
)

func (s tuiAccountStatus) String() string {
	switch s {
	case statusReady:
		return "READY"
	case statusLow:
		return "LOW"
	case statusGeminiOnly:
		return "GEMINI ONLY"
	case statusClaudeGPTOnly:
		return "CLAUDE/GPT ONLY"
	case statusLimited:
		return "LIMITED"
	case statusNoToken:
		return "NO TOKEN"
	case statusAttention:
		return "ATTENTION"
	case statusVerify:
		return "VERIFY"
	}
	return "…"
}

// accountStatusFor says what an account can be used for right now. The words
// are about the shared Gemini and Claude/GPT pools; a used-up Argon pool shows
// in its own meter without benching the account. An account that reports only
// one of the two shared pools (e.g. Gemini without Claude/GPT) is marked for
// that pool rather than READY for both.
func accountStatusFor(pools []poolView, needsToken bool) tuiAccountStatus {
	if needsToken {
		return statusNoToken
	}
	shared := make([]poolView, 0, len(pools))
	var hasGemini, hasThirdParty bool
	for _, pool := range pools {
		if oneOf(pool.id, poolGemini, poolThirdParty) {
			shared = append(shared, pool)
			if pool.id == poolGemini {
				hasGemini = true
			} else {
				hasThirdParty = true
			}
		}
	}
	if len(shared) > 0 {
		pools = shared
	}
	if len(pools) == 0 {
		return statusPending
	}
	usable, usedUp, low := 0, 0, false
	var geminiUsable, otherUsable bool
	for _, pool := range pools {
		if pool.state == poolUsedUp || pool.cooldownActive {
			usedUp++
			continue
		}
		usable++
		if pool.state != poolPlenty {
			low = true
		}
		if pool.id == poolGemini {
			geminiUsable = true
		} else {
			otherUsable = true
		}
	}
	switch {
	case usable == 0:
		return statusLimited
	case geminiUsable && !otherUsable && (usedUp > 0 || !hasThirdParty):
		return statusGeminiOnly
	case otherUsable && !geminiUsable && (usedUp > 0 || (hasThirdParty && !hasGemini)):
		return statusClaudeGPTOnly
	case low:
		return statusLow
	}
	return statusReady
}

// accountBackIn is the soonest time a used-up pool has quota again, 0 when
// nothing is used up.
func accountBackIn(pools []poolView) time.Duration {
	soonest, _ := accountBackInWindow(pools)
	return soonest
}

// accountBackInWindow returns the soonest recovery duration of any used-up pool
// along with its limiting window ("5h" or "weekly").
func accountBackInWindow(pools []poolView) (time.Duration, string) {
	var soonest time.Duration
	window := ""
	for _, pool := range pools {
		if pool.state != poolUsedUp || pool.backIn <= 0 {
			continue
		}
		if soonest == 0 || pool.backIn < soonest {
			soonest = pool.backIn
			window = pool.limitingWindow
		}
	}
	return soonest, window
}
