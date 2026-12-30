package app

import (
	"strings"
	"time"
)

type quotaWindowReport struct {
	Window    string  `json:"window"`
	Remaining float64 `json:"remaining_pct"`
	ResetAt   string  `json:"reset_at,omitempty"`
	Expired   bool    `json:"expired,omitempty"`
}

type quotaPoolReport struct {
	ID             string              `json:"id"`
	Label          string              `json:"label"`
	Remaining      *float64            `json:"remaining_pct"`
	LimitingWindow string              `json:"limiting_window,omitempty"`
	ResetAt        string              `json:"reset_at,omitempty"`
	NextResetAt    string              `json:"next_reset_at,omitempty"`
	CooldownUntil  string              `json:"cooldown_until,omitempty"`
	CooldownReason string              `json:"cooldown_reason,omitempty"`
	Confidence     string              `json:"confidence"`
	Windows        []quotaWindowReport `json:"windows"`
}

func quotaConfidence(acc Account, s AppSettings, now time.Time) string {
	age, ok := quotaAge(acc, now)
	switch {
	case unverifiedPlanQuota(acc):
		return "unverified"
	case !ok:
		return "unknown"
	case age > candidateStaleWindow(s):
		return "stale"
	default:
		return "observed"
	}
}

// Window values describe the provider's observation. Availability comes
// from effectivePoolResetStates, which also accounts for local cooldowns.
func reportedWindows(acc Account, id string, now time.Time) ([]quotaWindowReport, string) {
	rows := make([]quotaWindowReport, 0)
	var next time.Time
	for _, raw := range quotaGroups(acc) {
		g := getMap(raw)
		if !strings.EqualFold(getString(g, "id"), id) {
			continue
		}
		for _, v := range getSlice(g["buckets"]) {
			b := getMap(v)
			pct, ok := getFloat(b["remaining_fraction"])
			if !ok {
				continue
			}
			row := quotaWindowReport{Window: cleanText(getString(b, "window")), Remaining: 100 * max(0, min(1, pct))}
			if reset, err := parseUTC(confirmedQuotaReset(b)); err == nil && !reset.IsZero() {
				row.Expired = !now.Before(reset.Add(quotaResetReboundSlack))
				row.ResetAt = isoTime(reset)
				if reset.After(now) && (next.IsZero() || reset.Before(next)) {
					next = reset
				}
			}
			rows = append(rows, row)
		}
	}
	if next.IsZero() {
		return rows, ""
	}
	return rows, isoTime(next)
}

func quotaReports(acc Account, s AppSettings, family string, now time.Time) []quotaPoolReport {
	result := make([]quotaPoolReport, 0)
	confidence := quotaConfidence(acc, s, now)
	// A local cooldown can synthesize a 5h or weekly limit. Keep it
	// separate from the actual provider windows and their reset times.
	snapshot := Account{"quota_snapshot": acc["quota_snapshot"]}
	for _, st := range effectivePoolResetStates(snapshot, now) {
		if family != "" && !poolInFamily(acc, st.ID, family) {
			continue
		}
		row := quotaPoolReport{ID: st.ID, Label: st.Label, LimitingWindow: st.LimitingWindow, Confidence: confidence}
		trusted := confidence == "observed" || confidence == "stale"
		if trusted {
			row.Windows, row.NextResetAt = reportedWindows(acc, st.ID, now)
		} else {
			row.LimitingWindow = ""
			row.Windows = []quotaWindowReport{}
		}
		reset := st.Limiting.resetAt
		pct := st.Limiting.fraction * 100
		cd := poolCooldownDetails(acc, st.ID, now)
		switch {
		case cd.maxWait > 0:
			pct = 0
			row.Remaining = &pct
			row.CooldownReason = firstString(cd.maxReason, "cooldown")
			if !cd.maxResetAt.IsZero() {
				row.CooldownUntil = isoTime(cd.maxResetAt)
			}
		case trusted && isLimitingWindowResetPassed(st, now):
			row.Confidence = "stale"
		case trusted:
			row.Remaining = &pct
		}
		if trusted && reset.After(now) {
			row.ResetAt = isoTime(reset)
		}
		result = append(result, row)
	}
	return result
}

// Retain the original summary fields for consumers of forecast --json.
func forecastItem(account Account, email string, s AppSettings, now time.Time) map[string]any {
	remaining, group, reset, known := snapshotMinimumAt(account, now)
	item := map[string]any{"email": email, "known": known, "remaining_pct": remaining, "group": group, "confidence": "low", "pools": quotaReports(account, s, "", now)}
	if known {
		confidence := quotaConfidence(account, s, now)
		item["confidence"] = confidence
		if confidence == "unknown" || confidence == "unverified" {
			item["known"] = false
			return item
		}
		if !reset.IsZero() {
			item["reset_at"] = isoTime(reset)
			if reset.Before(now) {
				item["confidence"] = "stale"
			}
		}
	}
	return item
}
