package app

// Bounds for the handoff timing settings. The config setter rejects values
// outside them; normalizeHandoffTiming clamps hand-edited files into them.
const (
	minPreCompactPct, maxPreCompactPct                           = 1, 50
	minPreCompactContextTokens, maxPreCompactContextTokens       = 10000, 2000000
	minIdleBeforeInjectMs, maxIdleBeforeInjectMs                 = 500, 30000
	minReadinessDeadlineMs, maxReadinessDeadlineMs               = 2000, 120000
	minAccountCooldownAfter429Sec, maxAccountCooldownAfter429Sec = 60, 86400
	legacyHandoffMaxBytes                                        = 16 * 1024
)

// normalizeHandoffTiming fills unset handoff timing values from defaults and
// clamps the rest into range. The pre-compact threshold always stays above
// the swap threshold, so the compact runs while the account still has quota.
// Legacy v2 configs carrying the old 16 KB handoff_max_bytes default with none
// of the v3 timing fields populated are upgraded to the v3 48 KB default, while
// explicit v3 user choices (including 16384) are preserved.
func normalizeHandoffTiming(c *AutoSwapConfig, defaults AutoSwapConfig) {
	if c.HandoffMaxBytes == legacyHandoffMaxBytes &&
		defaults.HandoffMaxBytes > legacyHandoffMaxBytes &&
		c.PreCompactPct == 0 &&
		c.PreCompactMinContextTokens == 0 &&
		c.IdleBeforeInjectMs == 0 &&
		c.ReadinessDeadlineMs == 0 &&
		c.AccountCooldownAfter429Seconds == 0 {
		c.HandoffMaxBytes = defaults.HandoffMaxBytes
	}
	c.PreCompactPct = clampOrDefault(c.PreCompactPct, defaults.PreCompactPct, minPreCompactPct, maxPreCompactPct)
	if c.PreCompactPct <= c.SwitchOutPct {
		c.PreCompactPct = min(c.SwitchOutPct+1, maxPreCompactPct)
	}
	c.PreCompactMinContextTokens = clampOrDefault(c.PreCompactMinContextTokens, defaults.PreCompactMinContextTokens, minPreCompactContextTokens, maxPreCompactContextTokens)
	c.IdleBeforeInjectMs = clampOrDefault(c.IdleBeforeInjectMs, defaults.IdleBeforeInjectMs, minIdleBeforeInjectMs, maxIdleBeforeInjectMs)
	c.ReadinessDeadlineMs = clampOrDefault(c.ReadinessDeadlineMs, defaults.ReadinessDeadlineMs, minReadinessDeadlineMs, maxReadinessDeadlineMs)
	c.AccountCooldownAfter429Seconds = clampOrDefault(c.AccountCooldownAfter429Seconds, defaults.AccountCooldownAfter429Seconds, minAccountCooldownAfter429Sec, maxAccountCooldownAfter429Sec)
}

func clampOrDefault(value, fallback, lo, hi int) int {
	if value <= 0 {
		value = fallback
	}
	return max(lo, min(value, hi))
}
