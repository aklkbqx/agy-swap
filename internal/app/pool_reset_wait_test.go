package app

import (
	"testing"
	"time"
)

func TestBestSharedPoolRemainingPctAtEmptyFamilyDoesNotZeroOutHealthyGemini(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	acc := seedDualFamilyAccount("u@example.invalid", "g1-ultra-tier", "Google AI Ultra", 80, true, 0, now)

	if pct, ok := bestSharedPoolRemainingPctAt(acc, "", now); !ok || pct != 80 {
		t.Fatalf("empty family pct = (%v, %v), want (80, true) instead of min(80,0)=0", pct, ok)
	}
	if pct, ok := bestSharedPoolRemainingPctAt(acc, "claude", now); !ok || pct != 0 {
		t.Fatalf("claude pct = (%v, %v), want (0, true)", pct, ok)
	}
	if pct, ok := bestSharedPoolRemainingPctAt(acc, "gemini", now); !ok || pct != 80 {
		t.Fatalf("gemini pct = (%v, %v), want (80, true)", pct, ok)
	}
}

func TestPoolResetWaitSameAccountAllows5hResetWhenWeeklyAboveSwitchOut(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 8, 19, 0, time.UTC)
	cfg := defaultSettings().AutoSwap
	cfg.SwitchOutPct = 5
	cfg.SwitchInPct = 25
	cfg.MaxWaitSeconds = 7200 // 2h

	t.Run("same-account 5h=0% resets in 1h33m with weekly=18% (> SwitchOutPct=5%, < SwitchInPct=25%) enters wait", func(t *testing.T) {
		accs := NewAccounts()
		accs.Set("active@example.invalid", seedDualWindowPoolAccount(
			"active@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(93*time.Minute),
			18, now.Add(6*24*time.Hour),
			now,
		))
		got := earliestPoolRecovery(accs, cfg, "active@example.invalid", "", "gemini", now)
		if !got.Found || !got.SameAccountResume || got.Email != "active@example.invalid" {
			t.Fatalf("got %+v, want SameAccountResume=true on active@example.invalid", got)
		}
		if got.Wait != 93*time.Minute {
			t.Fatalf("Wait = %v, want 93m", got.Wait)
		}
	})

	t.Run("same-account 5h=0% with weekly<=SwitchOutPct (5%) waits for weekly reset not 5h", func(t *testing.T) {
		accs := NewAccounts()
		accs.Set("active@example.invalid", seedDualWindowPoolAccount(
			"active@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(93*time.Minute),
			5, now.Add(6*24*time.Hour),
			now,
		))
		got := earliestPoolRecovery(accs, cfg, "active@example.invalid", "", "gemini", now)
		if got.Found {
			t.Fatalf("weekly=5%% (<= SwitchOutPct=5%%) with 6d reset must exceed MaxWaitSeconds, got %+v", got)
		}
	})

	t.Run("non-active backup still requires weekly >= SwitchInPct (25%)", func(t *testing.T) {
		accs := NewAccounts()
		accs.Set("active@example.invalid", seedDualWindowPoolAccount(
			"active@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(5*24*time.Hour),
			0, now.Add(5*24*time.Hour),
			now,
		))
		accs.Set("backup@example.invalid", seedDualWindowPoolAccount(
			"backup@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(45*time.Minute),
			18, now.Add(6*24*time.Hour),
			now,
		))
		got := earliestPoolRecovery(accs, cfg, "active@example.invalid", "", "gemini", now)
		if got.Found {
			t.Fatalf("non-active backup with weekly=18%% (< SwitchInPct=25%%) must not wake on 5h reset, got %+v", got)
		}
	})

	t.Run("same-account with 5h=100% and weekly=18% does not wake on 5h reset", func(t *testing.T) {
		accs := NewAccounts()
		accs.Set("active@example.invalid", seedDualWindowPoolAccount(
			"active@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			100, now.Add(30*time.Minute),
			18, now.Add(6*24*time.Hour),
			now,
		))
		got := earliestPoolRecovery(accs, cfg, "active@example.invalid", "", "gemini", now)
		if got.Found {
			t.Fatalf("5h already 100%% should not trigger 30m 5h-reset wait, got %+v", got)
		}
	})

	t.Run("empty family picks earliest recovering shared pool instead of max across 6d 3P reset", func(t *testing.T) {
		accs := NewAccounts()
		acc := seedDualWindowPoolAccount(
			"active@example.invalid", "g1-ultra-tier", "Google AI Ultra",
			0, now.Add(60*time.Minute),
			40, now.Add(6*24*time.Hour),
			now,
		)
		snap := getMap(acc["quota_snapshot"])
		groups := getSlice(snap["groups"])
		groups = append(groups, map[string]any{
			"id":   poolThirdParty,
			"name": "Claude and GPT models",
			"buckets": []any{map[string]any{
				"id": "3p-weekly", "name": "Weekly", "window": "weekly",
				"remaining_fraction": 0.0,
				"reset_at":           isoTime(now.Add(5 * 24 * time.Hour)),
			}},
		})
		snap["groups"] = groups
		accs.Set("active@example.invalid", acc)

		got := earliestPoolRecovery(accs, cfg, "active@example.invalid", "", "", now)
		if !got.Found || got.Wait != 60*time.Minute {
			t.Fatalf("empty family recovery = %+v, want 60m Gemini reset (not 5d 3P reset)", got)
		}
	})

	t.Run("weekly-only snapshot with fresher 429 cooldown uses 5h cooldown wait when weekly is healthy", func(t *testing.T) {
		accs := NewAccounts()
		acc := seedDualFamilyAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 50, false, 0, now.Add(-2*time.Minute))
		apply429Cooldown(acc, "gemini", "Gemini 4 Neon (XHigh)", 90*time.Minute, now)
		accs.Set("active@example.invalid", acc)

		got := earliestPoolRecovery(accs, cfg, "active@example.invalid", "", "gemini", now)
		if !got.Found || !got.SameAccountResume || got.Wait != 90*time.Minute {
			t.Fatalf("weekly-only snapshot + fresher 90m 429 cooldown = %+v, want SameAccountResume wait=90m", got)
		}
	})

	t.Run("weekly-only exhausted snapshot with fresher 429 cooldown does not promise short 5h reset", func(t *testing.T) {
		accs := NewAccounts()
		acc := seedDualFamilyAccount("active@example.invalid", "g1-ultra-tier", "Google AI Ultra", 0, false, 0, now.Add(-2*time.Minute))
		apply429Cooldown(acc, "gemini", "Gemini 4 Neon (XHigh)", 90*time.Minute, now)
		accs.Set("active@example.invalid", acc)

		got := earliestPoolRecovery(accs, cfg, "active@example.invalid", "", "gemini", now)
		if got.Found {
			t.Fatalf("weekly=0%% (5d reset) must not promise 90m wait, got %+v", got)
		}
	})
}
