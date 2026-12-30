package app

import "time"

type quotaWindowKey struct {
	pool, window string
}

// Only provider-dated windows can replace a confirmed limit. A full unused
// bucket with a guessed reset tells us nothing about the current reset cycle.
func activeQuotaWindows(snapshot map[string]any, at time.Time) map[quotaWindowKey]bool {
	windows := make(map[quotaWindowKey]bool)
	for _, raw := range getSlice(snapshot["groups"]) {
		group := getMap(raw)
		for _, item := range getSlice(group["buckets"]) {
			b := getMap(item)
			window := getString(b, "window")
			if window == "plan" || window == "" || b["reset_estimated"] == true {
				continue
			}
			// An undated low limit is still binding until the next
			// complete response. A partial Hub read cannot clear it.
			reset, err := parseUTC(getString(b, "reset_at"))
			fraction, known := getFloat(b["remaining_fraction"])
			if (err == nil && reset.After(at)) || (getMap(snapshot["tier"])["aicode"] == true && getString(b, "reset_at") == "" && known && fraction < .99) {
				windows[quotaWindowKey{getString(group, "id"), window}] = true
			}
		}
	}
	return windows
}

// Keep the original observation time on an incomplete reply. A normal
// refresh can then probe the cloud instead of caching a partial Hub result.
func checkedHubSnapshot(account Account, hub map[string]any) (map[string]any, bool) {
	if !accountHasVerifiedAICode(account) {
		return hub, hub != nil
	}
	previous := getMap(account["quota_snapshot"])
	observed, err := parseUTC(getString(hub, "observed_at"))
	last, _ := parseUTC(getString(previous, "observed_at"))
	id := getString(getMap(hub["tier"]), "id")
	if err != nil || observed.Before(last) || isPlaceholderTierToken(id) {
		return nil, false
	}
	priorTier := getMap(previous["tier"])
	if pc := getMap(account["cloud_project_cache"]); pc["aicode"] == true {
		if verified := getString(getMap(pc["tier"]), "id"); verified != "" && verified != id {
			return nil, false
		}
	}
	if priorTier["aicode"] == true && getString(priorTier, "id") != id {
		return nil, false
	}
	have := activeQuotaWindows(hub, observed)
	if len(have) == 0 {
		return nil, false
	}
	if priorTier["aicode"] == true {
		for key := range activeQuotaWindows(previous, observed) {
			if !have[key] {
				return nil, false
			}
		}
		// The Hub supplies usage only. Retain the verified license, including
		// trial status, for subsequent refreshes of this same tier.
		hub = deepCopyMap(hub)
		tier := deepCopyMap(priorTier)
		tier["hub"] = true
		hub["tier"] = tier
	}
	return hub, true
}
