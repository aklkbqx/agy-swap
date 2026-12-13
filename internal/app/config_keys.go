package app

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// configSetter parses value and stores it in one settings field.
type configSetter func(settings *AppSettings, value string) error

// setConfigValue applies one `config set KEY VALUE` pair.
func setConfigValue(settings *AppSettings, key, value string) error {
	set, ok := configSetters[key]
	if !ok {
		return fmt.Errorf("unknown configuration key %q", key)
	}
	return set(settings, value)
}

func boolSetting(field func(*AppSettings) *bool) configSetter {
	return func(settings *AppSettings, value string) error {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("value must be true or false")
		}
		*field(settings) = parsed
		return nil
	}
}

func boolPtrSetting(field func(*AppSettings) **bool) configSetter {
	return func(settings *AppSettings, value string) error {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return errors.New("value must be true or false")
		}
		*field(settings) = boolPtr(parsed)
		return nil
	}
}

func intSetting(min, max int, field func(*AppSettings) *int) configSetter {
	return func(settings *AppSettings, value string) error {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < min || parsed > max {
			return fmt.Errorf("value must be between %d and %d", min, max)
		}
		*field(settings) = parsed
		return nil
	}
}

// enumSetting accepts one of options. normalize lowercases and trims the
// value first, for keys people often type by hand.
func enumSetting(message string, normalize bool, options []string, field func(*AppSettings) *string) configSetter {
	return func(settings *AppSettings, value string) error {
		if normalize {
			value = strings.ToLower(strings.TrimSpace(value))
		}
		if !oneOf(value, options...) {
			return errors.New(message)
		}
		*field(settings) = value
		return nil
	}
}

func containsControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func pathSetting(field func(*AppSettings) *string) configSetter {
	return func(settings *AppSettings, value string) error {
		if containsControlChar(value) {
			return errors.New("path cannot contain control characters")
		}
		*field(settings) = strings.TrimSpace(value)
		return nil
	}
}

func proxyURLSetting(field func(*AppSettings) *string) configSetter {
	return func(settings *AppSettings, value string) error {
		if containsControlChar(value) {
			return errors.New("proxy URL cannot contain control characters")
		}
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			*field(settings) = ""
			return nil
		}
		u, parseErr := url.Parse(trimmed)
		if parseErr != nil {
			return fmt.Errorf("invalid proxy URL: %w", parseErr)
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "socks5", "socks5h":
		default:
			return fmt.Errorf("proxy URL scheme must be http, https, socks5, or socks5h (got %q)", u.Scheme)
		}
		if u.User != nil {
			return errors.New("proxy URL cannot include embedded credentials")
		}
		if strings.TrimSpace(u.Host) == "" || strings.TrimSpace(u.Hostname()) == "" || strings.HasSuffix(u.Host, ":") {
			return errors.New("proxy URL must include a valid host")
		}
		if portStr := u.Port(); portStr != "" {
			port, portErr := strconv.Atoi(portStr)
			if portErr != nil || port <= 0 || port > 65535 {
				return errors.New("proxy URL port must be between 1 and 65535")
			}
		}
		if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("proxy URL cannot include a path, query, or fragment")
		}
		*field(settings) = trimmed
		return nil
	}
}

var (
	languageSetting = enumSetting("ui.language must be en, th, ja, ko, or zh", true,
		[]string{"en", "th", "ja", "ko", "zh"}, func(s *AppSettings) *string { return &s.UI.Language })
	motionSetting = enumSetting("ui.motion must be subtle or off", true,
		[]string{"subtle", "off"}, func(s *AppSettings) *string { return &s.UI.Motion })
	splitOffsetSetting = intSetting(-40, 40, func(s *AppSettings) *int { return &s.UI.SplitOffset })
)

var configSetters = map[string]configSetter{
	"policy.name": func(s *AppSettings, value string) error {
		s.Policy.Name = value
		return nil
	},
	"policy.prefer_family": func(s *AppSettings, value string) error {
		if value != "" && !isQuotaFamily(value) {
			return errors.New("invalid policy family")
		}
		s.Policy.PreferFamily = value
		return nil
	},
	"policy.min_remaining_pct": intSetting(0, 100, func(s *AppSettings) *int { return &s.Policy.MinRemainingPct }),
	"policy.allow_apply":       boolSetting(func(s *AppSettings) *bool { return &s.Policy.AllowApply }),

	"notifications.enabled":          boolSetting(func(s *AppSettings) *bool { return &s.Notifications.Enabled }),
	"notifications.threshold":        intSetting(0, 100, func(s *AppSettings) *int { return &s.Notifications.Threshold }),
	"notifications.reset":            boolSetting(func(s *AppSettings) *bool { return &s.Notifications.Reset }),
	"notifications.auth_failure":     boolSetting(func(s *AppSettings) *bool { return &s.Notifications.AuthFailure }),
	"notifications.stale":            boolSetting(func(s *AppSettings) *bool { return &s.Notifications.Stale }),
	"notifications.cooldown_seconds": intSetting(0, 604800, func(s *AppSettings) *int { return &s.Notifications.CooldownSeconds }),

	"history.enabled":        boolSetting(func(s *AppSettings) *bool { return &s.History.Enabled }),
	"history.retention_days": intSetting(1, 3650, func(s *AppSettings) *int { return &s.History.RetentionDays }),
	"history.max_bytes":      intSetting(64*1024, 256*1024*1024, func(s *AppSettings) *int { return &s.History.MaxBytes }),

	"ui.split_offset": splitOffsetSetting,
	"split_offset":    splitOffsetSetting,
	"ui.language":     languageSetting,
	"language":        languageSetting,
	"ui.motion":       motionSetting,
	"motion":          motionSetting,

	"quota.poll_mode": enumSetting("quota.poll_mode must be safe, smart, balanced, or live", false,
		[]string{"safe", "smart", "balanced", "live"}, func(s *AppSettings) *string { return &s.Quota.PollMode }),
	"quota.active_min_gap_seconds":  intSetting(10, 3600, func(s *AppSettings) *int { return &s.Quota.ActiveMinGapSeconds }),
	"quota.candidate_stale_seconds": intSetting(60, 86400, func(s *AppSettings) *int { return &s.Quota.CandidateStaleSeconds }),
	"quota.project_memo_ttl_hours":  intSetting(1, 168, func(s *AppSettings) *int { return &s.Quota.ProjectMemoTTLHours }),
	"quota.max_concurrency":         intSetting(1, 8, func(s *AppSettings) *int { return &s.Quota.MaxConcurrency }),
	"ide.wait_for_idle_timeout_ms":  intSetting(1000, 120000, func(s *AppSettings) *int { return &s.IDE.WaitForIdleTimeoutMs }),
	"ide.reload_mode": enumSetting("ide.reload_mode must be hub-restart, app-restart, manual, or rpc-fast", false,
		[]string{"hub-restart", "app-restart", "manual", "rpc-fast"}, func(s *AppSettings) *string { return &s.IDE.ReloadMode }),

	"auto_swap.enabled": boolSetting(func(s *AppSettings) *bool { return &s.AutoSwap.Enabled }),
	"auto_swap.mode": enumSetting("auto_swap.mode must be turn-boundary or reactive-only", false,
		[]string{"turn-boundary", "reactive-only"}, func(s *AppSettings) *string { return &s.AutoSwap.Mode }),
	"auto_swap.handoff_mode": enumSetting("auto_swap.handoff_mode must be clean-summary or resume", false,
		[]string{"clean-summary", "resume"}, func(s *AppSettings) *string { return &s.AutoSwap.HandoffMode }),
	"auto_swap.allow_cross_account_resume": boolSetting(func(s *AppSettings) *bool { return &s.AutoSwap.AllowCrossAccountResume }),
	"auto_swap.pre_compact_pct": intSetting(minPreCompactPct, maxPreCompactPct,
		func(s *AppSettings) *int { return &s.AutoSwap.PreCompactPct }),
	"auto_swap.pre_compact_min_context_tokens": intSetting(minPreCompactContextTokens, maxPreCompactContextTokens,
		func(s *AppSettings) *int { return &s.AutoSwap.PreCompactMinContextTokens }),
	"auto_swap.idle_before_inject_ms": intSetting(minIdleBeforeInjectMs, maxIdleBeforeInjectMs,
		func(s *AppSettings) *int { return &s.AutoSwap.IdleBeforeInjectMs }),
	"auto_swap.readiness_deadline_ms": intSetting(minReadinessDeadlineMs, maxReadinessDeadlineMs,
		func(s *AppSettings) *int { return &s.AutoSwap.ReadinessDeadlineMs }),
	"auto_swap.account_cooldown_after_429_seconds": intSetting(minAccountCooldownAfter429Sec, maxAccountCooldownAfter429Sec,
		func(s *AppSettings) *int { return &s.AutoSwap.AccountCooldownAfter429Seconds }),
	"auto_swap.tier_policy": enumSetting("auto_swap.tier_policy must be same-tier-first, same-tier-only, or highest-paid", false,
		[]string{"same-tier-first", "same-tier-only", "highest-paid"}, func(s *AppSettings) *string { return &s.AutoSwap.TierPolicy }),
	"auto_swap.switch_out_pct":               intSetting(0, 50, func(s *AppSettings) *int { return &s.AutoSwap.SwitchOutPct }),
	"auto_swap.switch_in_pct":                intSetting(10, 100, func(s *AppSettings) *int { return &s.AutoSwap.SwitchInPct }),
	"auto_swap.min_dwell_seconds":            intSetting(300, 86400, func(s *AppSettings) *int { return &s.AutoSwap.MinDwellSeconds }),
	"auto_swap.max_swaps_per_hour":           intSetting(1, 4, func(s *AppSettings) *int { return &s.AutoSwap.MaxSwapsPerHour }),
	"auto_swap.max_swaps_per_day":            intSetting(1, 12, func(s *AppSettings) *int { return &s.AutoSwap.MaxSwapsPerDay }),
	"auto_swap.pace_jitter_min_ms":           intSetting(minPaceJitterMinMs, maxPaceJitterMinMs, func(s *AppSettings) *int { return &s.AutoSwap.PaceJitterMinMs }),
	"auto_swap.pace_jitter_max_ms":           intSetting(minPaceJitterMinMs, maxPaceJitterMaxMs, func(s *AppSettings) *int { return &s.AutoSwap.PaceJitterMaxMs }),
	"auto_swap.prefer_paid_tiers":            boolSetting(func(s *AppSettings) *bool { return &s.AutoSwap.PreferPaidTiers }),
	"auto_swap.exclude_free_tier":            boolSetting(func(s *AppSettings) *bool { return &s.AutoSwap.ExcludeFreeTier }),
	"auto_swap.handoff_max_bytes":            intSetting(4096, 65536, func(s *AppSettings) *int { return &s.AutoSwap.HandoffMaxBytes }),
	"auto_swap.max_wait_seconds":             intSetting(minMaxWaitSeconds, maxMaxWaitSeconds, func(s *AppSettings) *int { return &s.AutoSwap.MaxWaitSeconds }),
	"auto_swap.model_policy":                 enumSetting("auto_swap.model_policy must be ask, same-model-only, or allow-fallback", false, []string{"ask", "same-model-only", "allow-fallback"}, func(s *AppSettings) *string { return &s.AutoSwap.ModelPolicy }),
	"auto_swap.same_account_model_policy":    enumSetting("auto_swap.same_account_model_policy must be ask, auto, or off", false, []string{"ask", "auto", "off"}, func(s *AppSettings) *string { return &s.AutoSwap.SameAccountModelPolicy }),
	"auto_swap.model_prompt_timeout_seconds": intSetting(10, 600, func(s *AppSettings) *int { return &s.AutoSwap.ModelPromptTimeoutSeconds }),
	"auto_swap.boot_gate_enabled":            boolPtrSetting(func(s *AppSettings) **bool { return &s.AutoSwap.BootGateEnabled }),
	"auto_swap.boot_gate_min_gap_ms":         intSetting(minBootGateMinGapMs, maxBootGateMinGapMs, func(s *AppSettings) *int { return &s.AutoSwap.BootGateMinGapMs }),
	"auto_swap.boot_gate_hold_cap_ms":        intSetting(minBootGateHoldCapMs, maxBootGateHoldCapMs, func(s *AppSettings) *int { return &s.AutoSwap.BootGateHoldCapMs }),
	"auto_swap.swarm_drain_deadline_seconds": intSetting(minSwarmDrainDeadlineSec, maxSwarmDrainDeadlineSec, func(s *AppSettings) *int { return &s.AutoSwap.SwarmDrainDeadlineSeconds }),

	"colab.accounts_dir":         pathSetting(func(s *AppSettings) *string { return &s.Colab.AccountsDir }),
	"colab.ledger_path":          pathSetting(func(s *AppSettings) *string { return &s.Colab.LedgerPath }),
	"colab.fallback_proxy":       proxyURLSetting(func(s *AppSettings) *string { return &s.Colab.FallbackProxy }),
	"colab.live_timeout_seconds": intSetting(minColabLiveTimeoutSeconds, maxColabLiveTimeoutSeconds, func(s *AppSettings) *int { return &s.Colab.LiveTimeoutSeconds }),
	"colab.stale_after_seconds":  intSetting(minColabStaleAfterSeconds, maxColabStaleAfterSeconds, func(s *AppSettings) *int { return &s.Colab.StaleAfterSeconds }),
}
