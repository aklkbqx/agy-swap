package app

import (
	"testing"
)

func TestHandoffTimingDefaults(t *testing.T) {
	got := defaultSettings().AutoSwap
	if got.PreCompactPct != 12 || got.PreCompactMinContextTokens != 50000 {
		t.Fatalf("pre-compact defaults = %d%% / %d tokens", got.PreCompactPct, got.PreCompactMinContextTokens)
	}
	if got.IdleBeforeInjectMs != 2000 || got.ReadinessDeadlineMs != 10000 {
		t.Fatalf("idle/readiness defaults = %d / %d", got.IdleBeforeInjectMs, got.ReadinessDeadlineMs)
	}
	if got.AccountCooldownAfter429Seconds != 900 {
		t.Fatalf("429 cooldown default = %d", got.AccountCooldownAfter429Seconds)
	}
	if got.PreCompactPct <= got.SwitchOutPct {
		t.Fatalf("pre-compact %d%% must fire before the swap threshold %d%%", got.PreCompactPct, got.SwitchOutPct)
	}
}

func TestNormalizeHandoffTimingClamps(t *testing.T) {
	cases := []struct {
		name string
		in   AutoSwapConfig
		want AutoSwapConfig
	}{
		{
			name: "zero values take defaults",
			in:   AutoSwapConfig{SwitchOutPct: 5},
			want: AutoSwapConfig{PreCompactPct: 12, PreCompactMinContextTokens: 50000, IdleBeforeInjectMs: 2000, ReadinessDeadlineMs: 10000, AccountCooldownAfter429Seconds: 900},
		},
		{
			name: "too small clamps up",
			in:   AutoSwapConfig{SwitchOutPct: 5, PreCompactPct: 6, PreCompactMinContextTokens: 10, IdleBeforeInjectMs: 1, ReadinessDeadlineMs: 1, AccountCooldownAfter429Seconds: 1},
			want: AutoSwapConfig{PreCompactPct: 6, PreCompactMinContextTokens: 10000, IdleBeforeInjectMs: 500, ReadinessDeadlineMs: 2000, AccountCooldownAfter429Seconds: 60},
		},
		{
			name: "too large clamps down",
			in:   AutoSwapConfig{SwitchOutPct: 5, PreCompactPct: 99, PreCompactMinContextTokens: 9000000, IdleBeforeInjectMs: 999999, ReadinessDeadlineMs: 999999, AccountCooldownAfter429Seconds: 999999},
			want: AutoSwapConfig{PreCompactPct: 50, PreCompactMinContextTokens: 2000000, IdleBeforeInjectMs: 30000, ReadinessDeadlineMs: 120000, AccountCooldownAfter429Seconds: 86400},
		},
		{
			name: "pre-compact never at or below the swap threshold",
			in:   AutoSwapConfig{SwitchOutPct: 20, PreCompactPct: 10},
			want: AutoSwapConfig{PreCompactPct: 21, PreCompactMinContextTokens: 50000, IdleBeforeInjectMs: 2000, ReadinessDeadlineMs: 10000, AccountCooldownAfter429Seconds: 900},
		},
	}
	defaults := defaultSettings().AutoSwap
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.in
			normalizeHandoffTiming(&got, defaults)
			if got.PreCompactPct != tc.want.PreCompactPct ||
				got.PreCompactMinContextTokens != tc.want.PreCompactMinContextTokens ||
				got.IdleBeforeInjectMs != tc.want.IdleBeforeInjectMs ||
				got.ReadinessDeadlineMs != tc.want.ReadinessDeadlineMs ||
				got.AccountCooldownAfter429Seconds != tc.want.AccountCooldownAfter429Seconds {
				t.Fatalf("normalized = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSetConfigHandoffTiming(t *testing.T) {
	cases := []struct {
		key, ok, bad string
		read         func(AutoSwapConfig) int
		want         int
	}{
		{"auto_swap.pre_compact_pct", "15", "0", func(c AutoSwapConfig) int { return c.PreCompactPct }, 15},
		{"auto_swap.pre_compact_min_context_tokens", "200000", "5", func(c AutoSwapConfig) int { return c.PreCompactMinContextTokens }, 200000},
		{"auto_swap.idle_before_inject_ms", "3000", "100", func(c AutoSwapConfig) int { return c.IdleBeforeInjectMs }, 3000},
		{"auto_swap.readiness_deadline_ms", "15000", "500", func(c AutoSwapConfig) int { return c.ReadinessDeadlineMs }, 15000},
		{"auto_swap.account_cooldown_after_429_seconds", "1800", "10", func(c AutoSwapConfig) int { return c.AccountCooldownAfter429Seconds }, 1800},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			s := defaultSettings()
			if err := setConfigValue(&s, tc.key, tc.ok); err != nil {
				t.Fatal(err)
			}
			if got := tc.read(s.AutoSwap); got != tc.want {
				t.Fatalf("%s = %d, want %d", tc.key, got, tc.want)
			}
			if err := setConfigValue(&s, tc.key, tc.bad); err == nil {
				t.Fatalf("%s=%s must be rejected", tc.key, tc.bad)
			}
		})
	}
}

func TestHandoffTimingSettingsRoundTrip(t *testing.T) {
	a, _, _ := newPhaseTestApp(t)
	settings, err := a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.AutoSwap.PreCompactPct = 20
	settings.AutoSwap.PreCompactMinContextTokens = 300000
	settings.AutoSwap.IdleBeforeInjectMs = 4000
	settings.AutoSwap.ReadinessDeadlineMs = 20000
	settings.AutoSwap.AccountCooldownAfter429Seconds = 3600
	settings.AutoSwap.AllowCrossAccountResume = true
	if saveErr := a.store.SaveSettings(settings); saveErr != nil {
		t.Fatal(saveErr)
	}
	got, err := a.loadSettings()
	if err != nil {
		t.Fatal(err)
	}
	c := got.AutoSwap
	if c.PreCompactPct != 20 || c.PreCompactMinContextTokens != 300000 || c.IdleBeforeInjectMs != 4000 ||
		c.ReadinessDeadlineMs != 20000 || c.AccountCooldownAfter429Seconds != 3600 || !c.AllowCrossAccountResume {
		t.Fatalf("round trip lost values: %+v", c)
	}
}

func TestLegacyHandoffMaxBytesAutoUpgradePreservesExplicitV3(t *testing.T) {
	defaults := defaultSettings()

	// 1. Legacy v2 config (handoff_max_bytes=16384 with all v3 timing fields 0)
	// upgrades cleanly to v3 default (48 KB).
	legacy := defaultSettings()
	legacy.AutoSwap.HandoffMaxBytes = 16384
	legacy.AutoSwap.PreCompactPct = 0
	legacy.AutoSwap.PreCompactMinContextTokens = 0
	legacy.AutoSwap.IdleBeforeInjectMs = 0
	legacy.AutoSwap.ReadinessDeadlineMs = 0
	legacy.AutoSwap.AccountCooldownAfter429Seconds = 0
	normLegacy, err := normalizeSettings(legacy)
	if err != nil {
		t.Fatalf("normalizeSettings(legacy) failed: %v", err)
	}
	if normLegacy.AutoSwap.HandoffMaxBytes != defaults.AutoSwap.HandoffMaxBytes {
		t.Fatalf("legacy 16384 handoff_max_bytes = %d, want upgraded default %d", normLegacy.AutoSwap.HandoffMaxBytes, defaults.AutoSwap.HandoffMaxBytes)
	}

	// 2. Explicit v3 user choice of 16384 (v3 timing fields populated) is preserved.
	explicitV3 := defaultSettings()
	if setErr := setConfigValue(&explicitV3, "auto_swap.handoff_max_bytes", "16384"); setErr != nil {
		t.Fatalf("setConfigValue(16384) failed: %v", setErr)
	}
	normExplicit, err := normalizeSettings(explicitV3)
	if err != nil {
		t.Fatalf("normalizeSettings(explicit v3) failed: %v", err)
	}
	if normExplicit.AutoSwap.HandoffMaxBytes != 16384 {
		t.Fatalf("explicit v3 16384 handoff_max_bytes = %d, want 16384", normExplicit.AutoSwap.HandoffMaxBytes)
	}

	// 3. Non-default legacy custom value (e.g. 8192) is preserved even on v2 config.
	customLegacy := legacy
	customLegacy.AutoSwap.HandoffMaxBytes = 8192
	normCustom, err := normalizeSettings(customLegacy)
	if err != nil {
		t.Fatalf("normalizeSettings(custom legacy) failed: %v", err)
	}
	if normCustom.AutoSwap.HandoffMaxBytes != 8192 {
		t.Fatalf("custom legacy 8192 handoff_max_bytes = %d, want 8192", normCustom.AutoSwap.HandoffMaxBytes)
	}
}
