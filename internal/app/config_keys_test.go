package app

import (
	"reflect"
	"testing"
)

// Every key `config set` accepted before the table refactor, with one valid
// value, the field it must land in, and one rejected value with its error.
func TestSetConfigValueKeepsEveryKey(t *testing.T) {
	cases := []struct {
		key, good string
		got       func(AppSettings) any
		want      any
		bad, err  string
	}{
		{"policy.name", "night", func(s AppSettings) any { return s.Policy.Name }, "night", "", ""},
		{"policy.prefer_family", "gemini", func(s AppSettings) any { return s.Policy.PreferFamily }, "gemini", "nope", "invalid policy family"},
		{"policy.min_remaining_pct", "42", func(s AppSettings) any { return s.Policy.MinRemainingPct }, 42, "101", "value must be between 0 and 100"},
		{"policy.allow_apply", "true", func(s AppSettings) any { return s.Policy.AllowApply }, true, "maybe", "value must be true or false"},
		{"notifications.enabled", "false", func(s AppSettings) any { return s.Notifications.Enabled }, false, "x", "value must be true or false"},
		{"notifications.threshold", "7", func(s AppSettings) any { return s.Notifications.Threshold }, 7, "-1", "value must be between 0 and 100"},
		{"notifications.reset", "true", func(s AppSettings) any { return s.Notifications.Reset }, true, "x", "value must be true or false"},
		{"notifications.auth_failure", "true", func(s AppSettings) any { return s.Notifications.AuthFailure }, true, "x", "value must be true or false"},
		{"notifications.stale", "true", func(s AppSettings) any { return s.Notifications.Stale }, true, "x", "value must be true or false"},
		{"notifications.cooldown_seconds", "60", func(s AppSettings) any { return s.Notifications.CooldownSeconds }, 60, "604801", "value must be between 0 and 604800"},
		{"history.enabled", "true", func(s AppSettings) any { return s.History.Enabled }, true, "x", "value must be true or false"},
		{"history.retention_days", "30", func(s AppSettings) any { return s.History.RetentionDays }, 30, "0", "value must be between 1 and 3650"},
		{"history.max_bytes", "65536", func(s AppSettings) any { return s.History.MaxBytes }, 65536, "1", "value must be between 65536 and 268435456"},
		{"ui.split_offset", "-5", func(s AppSettings) any { return s.UI.SplitOffset }, -5, "41", "value must be between -40 and 40"},
		{"split_offset", "5", func(s AppSettings) any { return s.UI.SplitOffset }, 5, "x", "value must be between -40 and 40"},
		{"ui.language", " TH ", func(s AppSettings) any { return s.UI.Language }, "th", "fr", "ui.language must be en, th, ja, ko, or zh"},
		{"language", "ja", func(s AppSettings) any { return s.UI.Language }, "ja", "fr", "ui.language must be en, th, ja, ko, or zh"},
		{"ui.motion", "OFF", func(s AppSettings) any { return s.UI.Motion }, "off", "fast", "ui.motion must be subtle or off"},
		{"motion", "subtle", func(s AppSettings) any { return s.UI.Motion }, "subtle", "fast", "ui.motion must be subtle or off"},
		{"quota.poll_mode", "smart", func(s AppSettings) any { return s.Quota.PollMode }, "smart", "LIVE", "quota.poll_mode must be safe, smart, balanced, or live"},
		{"quota.active_min_gap_seconds", "10", func(s AppSettings) any { return s.Quota.ActiveMinGapSeconds }, 10, "9", "value must be between 10 and 3600"},
		{"quota.candidate_stale_seconds", "60", func(s AppSettings) any { return s.Quota.CandidateStaleSeconds }, 60, "59", "value must be between 60 and 86400"},
		{"quota.project_memo_ttl_hours", "168", func(s AppSettings) any { return s.Quota.ProjectMemoTTLHours }, 168, "169", "value must be between 1 and 168"},
		{"quota.max_concurrency", "8", func(s AppSettings) any { return s.Quota.MaxConcurrency }, 8, "9", "value must be between 1 and 8"},
		{"ide.reload_mode", "rpc-fast", func(s AppSettings) any { return s.IDE.ReloadMode }, "rpc-fast", "x", "ide.reload_mode must be hub-restart, app-restart, manual, or rpc-fast"},
		{"ide.wait_for_idle_timeout_ms", "1000", func(s AppSettings) any { return s.IDE.WaitForIdleTimeoutMs }, 1000, "999", "value must be between 1000 and 120000"},
		{"auto_swap.enabled", "true", func(s AppSettings) any { return s.AutoSwap.Enabled }, true, "x", "value must be true or false"},
		{"auto_swap.mode", "reactive-only", func(s AppSettings) any { return s.AutoSwap.Mode }, "reactive-only", "x", "auto_swap.mode must be turn-boundary or reactive-only"},
		{"auto_swap.handoff_mode", "resume", func(s AppSettings) any { return s.AutoSwap.HandoffMode }, "resume", "x", "auto_swap.handoff_mode must be clean-summary or resume"},
		{"auto_swap.allow_cross_account_resume", "true", func(s AppSettings) any { return s.AutoSwap.AllowCrossAccountResume }, true, "x", "value must be true or false"},
		{"auto_swap.pre_compact_pct", "30", func(s AppSettings) any { return s.AutoSwap.PreCompactPct }, 30, "51", "value must be between 1 and 50"},
		{"auto_swap.pre_compact_min_context_tokens", "", nil, nil, "x", ""},
		{"auto_swap.idle_before_inject_ms", "", nil, nil, "x", ""},
		{"auto_swap.readiness_deadline_ms", "", nil, nil, "x", ""},
		{"auto_swap.account_cooldown_after_429_seconds", "", nil, nil, "x", ""},
		{"auto_swap.tier_policy", "highest-paid", func(s AppSettings) any { return s.AutoSwap.TierPolicy }, "highest-paid", "x", "auto_swap.tier_policy must be same-tier-first, same-tier-only, or highest-paid"},
		{"auto_swap.switch_out_pct", "50", func(s AppSettings) any { return s.AutoSwap.SwitchOutPct }, 50, "51", "value must be between 0 and 50"},
		{"auto_swap.switch_in_pct", "10", func(s AppSettings) any { return s.AutoSwap.SwitchInPct }, 10, "9", "value must be between 10 and 100"},
		{"auto_swap.min_dwell_seconds", "300", func(s AppSettings) any { return s.AutoSwap.MinDwellSeconds }, 300, "299", "value must be between 300 and 86400"},
		{"auto_swap.max_swaps_per_hour", "4", func(s AppSettings) any { return s.AutoSwap.MaxSwapsPerHour }, 4, "5", "value must be between 1 and 4"},
		{"auto_swap.max_swaps_per_day", "12", func(s AppSettings) any { return s.AutoSwap.MaxSwapsPerDay }, 12, "13", "value must be between 1 and 12"},
		{"auto_swap.pace_jitter_min_ms", "3000", func(s AppSettings) any { return s.AutoSwap.PaceJitterMinMs }, 3000, "2999", "value must be between 3000 and 30000"},
		{"auto_swap.pace_jitter_max_ms", "60000", func(s AppSettings) any { return s.AutoSwap.PaceJitterMaxMs }, 60000, "60001", "value must be between 3000 and 60000"},
		{"auto_swap.prefer_paid_tiers", "false", func(s AppSettings) any { return s.AutoSwap.PreferPaidTiers }, false, "x", "value must be true or false"},
		{"auto_swap.exclude_free_tier", "true", func(s AppSettings) any { return s.AutoSwap.ExcludeFreeTier }, true, "x", "value must be true or false"},
		{"auto_swap.handoff_max_bytes", "4096", func(s AppSettings) any { return s.AutoSwap.HandoffMaxBytes }, 4096, "4095", "value must be between 4096 and 65536"},
		{"auto_swap.max_wait_seconds", "28800", func(s AppSettings) any { return s.AutoSwap.MaxWaitSeconds }, 28800, "28801", "value must be between 300 and 28800"},
		{"auto_swap.model_policy", "same-model-only", func(s AppSettings) any { return s.AutoSwap.ModelPolicy }, "same-model-only", "x", "auto_swap.model_policy must be ask, same-model-only, or allow-fallback"},
		{"auto_swap.same_account_model_policy", "auto", func(s AppSettings) any { return s.AutoSwap.SameAccountModelPolicy }, "auto", "x", "auto_swap.same_account_model_policy must be ask, auto, or off"},
		{"auto_swap.model_prompt_timeout_seconds", "120", func(s AppSettings) any { return s.AutoSwap.ModelPromptTimeoutSeconds }, 120, "9", "value must be between 10 and 600"},
		{"auto_swap.boot_gate_enabled", "false", func(s AppSettings) any { return s.AutoSwap.BootGateEnabledOrDefault() }, false, "x", "value must be true or false"},
		{"auto_swap.boot_gate_min_gap_ms", "0", func(s AppSettings) any { return s.AutoSwap.BootGateMinGapMs }, 0, "15001", "value must be between 0 and 15000"},
		{"auto_swap.boot_gate_hold_cap_ms", "12000", func(s AppSettings) any { return s.AutoSwap.BootGateHoldCapMs }, 12000, "1999", "value must be between 2000 and 30000"},
		{"auto_swap.swarm_drain_deadline_seconds", "180", func(s AppSettings) any { return s.AutoSwap.SwarmDrainDeadlineSeconds }, 180, "14", "value must be between 15 and 600"},
		{"colab.accounts_dir", "/tmp/colab-accounts", func(s AppSettings) any { return s.Colab.AccountsDir }, "/tmp/colab-accounts", "/tmp/bad\npath", "path cannot contain control characters"},
		{"colab.ledger_path", "/tmp/ledger.json", func(s AppSettings) any { return s.Colab.LedgerPath }, "/tmp/ledger.json", "/tmp/bad\x00ledger", "path cannot contain control characters"},
		{"colab.fallback_proxy", "http://127.0.0.1:8080", func(s AppSettings) any { return s.Colab.FallbackProxy }, "http://127.0.0.1:8080", "ftp://127.0.0.1:8080", `proxy URL scheme must be http, https, socks5, or socks5h (got "ftp")`},
		{"colab.live_timeout_seconds", "20", func(s AppSettings) any { return s.Colab.LiveTimeoutSeconds }, 20, "1", "value must be between 2 and 120"},
		{"colab.stale_after_seconds", "600", func(s AppSettings) any { return s.Colab.StaleAfterSeconds }, 600, "10", "value must be between 30 and 86400"},
	}
	if len(configSetters) != len(cases) {
		t.Fatalf("configSetters has %d keys, test covers %d", len(configSetters), len(cases))
	}
	for _, tc := range cases {
		if tc.got != nil {
			settings := defaultSettings()
			if err := setConfigValue(&settings, tc.key, tc.good); err != nil {
				t.Fatalf("%s=%q: %v", tc.key, tc.good, err)
			}
			if got := tc.got(settings); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("%s=%q stored %v, want %v", tc.key, tc.good, got, tc.want)
			}
		}
		if tc.bad == "" {
			continue
		}
		settings := defaultSettings()
		err := setConfigValue(&settings, tc.key, tc.bad)
		if err == nil {
			t.Fatalf("%s=%q must be rejected", tc.key, tc.bad)
		}
		if tc.err != "" && err.Error() != tc.err {
			t.Fatalf("%s=%q error = %q, want %q", tc.key, tc.bad, err.Error(), tc.err)
		}
		if !reflect.DeepEqual(settings, defaultSettings()) {
			t.Fatalf("%s=%q changed settings on a rejected value", tc.key, tc.bad)
		}
	}
	settings := defaultSettings()
	if err := setConfigValue(&settings, "nope.key", "1"); err == nil || err.Error() != `unknown configuration key "nope.key"` {
		t.Fatalf("unknown key error = %v", err)
	}
}
