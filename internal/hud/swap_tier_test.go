package hud

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeHUDTestJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func ansiFGPrefix(c rgb) string {
	return fmt.Sprintf("38;2;%d;%d;%d", c.r, c.g, c.b)
}

func TestHUDTierRestrictedUltraAndPaidOverride(t *testing.T) {
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	obs := now.Add(-1 * time.Minute).Format(time.RFC3339)
	rst5h := now.Add(4 * time.Hour).Format(time.RFC3339)
	rst7d := now.Add(6 * 24 * time.Hour).Format(time.RFC3339)

	swapDir := t.TempDir()
	stateDir := t.TempDir()

	writeHUDTestJSON(t, filepath.Join(swapDir, "config.json"), map[string]any{
		"policy": map[string]any{"min_remaining_pct": 10},
	})
	writeHUDTestJSON(t, filepath.Join(swapDir, "accounts.json"), map[string]any{
		"active@example.com": map[string]any{
			"email":      "active@example.com",
			"name":       "Active Ultra",
			"secret_ref": "v0",
		},
		"ondatrack@example.com": map[string]any{
			"email":      "ondatrack@example.com",
			"name":       "On da track",
			"secret_ref": "v1",
			"quota_snapshot": map[string]any{
				"observed_at": obs,
				"tier": map[string]any{
					"id":     "g1-ultra-tier",
					"name":   "Google AI Ultra",
					"paid":   true,
					"source": "paid",
				},
				"models": map[string]any{
					"observed_at": obs,
					"available":   []string{"gemini-4-hydrogen-high"},
					"disabled":    []string{"gemini-4-carbon", "gemini-4-neon", "claude-opus-5-5"},
				},
				"groups": []map[string]any{{
					"id": "gemini",
					"buckets": []map[string]any{
						{"id": "gemini-weekly", "remaining_fraction": 1.0, "reset_at": rst7d, "window": "weekly"},
					},
				}},
			},
		},
		"paidpro@example.com": map[string]any{
			"email":      "paidpro@example.com",
			"name":       "Akalak",
			"secret_ref": "v2",
			"quota_snapshot": map[string]any{
				"observed_at": obs,
				"tier": map[string]any{
					"id":     "g1-pro-tier",
					"name":   "Google AI Pro",
					"paid":   true,
					"source": "paid",
				},
				"groups": []map[string]any{{
					"id": "gemini",
					"buckets": []map[string]any{
						{"id": "gemini-5h", "remaining_fraction": 0.80, "reset_at": rst5h, "window": "5h"},
						{"id": "gemini-weekly", "remaining_fraction": 0.90, "reset_at": rst7d, "window": "weekly"},
					},
				}},
			},
		},
		"overridepaid@example.com": map[string]any{
			"email":         "overridepaid@example.com",
			"name":          "Forced Paid",
			"secret_ref":    "v3",
			"paid_override": "paid",
			"quota_snapshot": map[string]any{
				"observed_at": obs,
				"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra", "paid": true, "source": "paid"},
				"models": map[string]any{
					"observed_at": obs,
					"available":   []string{"gemini-4-hydrogen-high"},
					"disabled":    []string{"gemini-4-neon"},
				},
				"groups": []map[string]any{{
					"id": "gemini",
					"buckets": []map[string]any{
						{"id": "gemini-5h", "remaining_fraction": 0.70, "reset_at": rst5h, "window": "5h"},
					},
				}},
			},
		},
		"overrideunpaid@example.com": map[string]any{
			"email":         "overrideunpaid@example.com",
			"name":          "Forced Unpaid",
			"secret_ref":    "v4",
			"paid_override": "unpaid",
			"quota_snapshot": map[string]any{
				"observed_at": obs,
				"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra", "paid": true, "source": "paid"},
				"groups": []map[string]any{{
					"id": "gemini",
					"buckets": []map[string]any{
						{"id": "gemini-5h", "remaining_fraction": 1.0, "reset_at": rst5h, "window": "5h"},
					},
				}},
			},
		},
	})

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"TERM":                     "xterm-256color",
	})

	if hudIsPaidTier("ULTRA·FREE") {
		t.Fatal("ULTRA·FREE must not count as paid tier")
	}

	// Hydrogen is available on all accounts: Paid Pro (80%) and Paid Override Ultra (70%) must rank ahead of ULTRA·FREE (100%).
	info := LoadAgySwapInfo(&StatusLineData{
		Email: "active@example.com",
		Model: &ModelInfo{ID: "gemini-4-hydrogen-high", DisplayName: "Gemini 4 Hydrogen (High)"},
	}, "gemini", nil, now, env)

	byEmail := make(map[string]FleetAccountView, len(info.Fleet))
	for _, fv := range info.Fleet {
		byEmail[fv.Email] = fv
	}
	if got := byEmail["ondatrack@example.com"].Tier; got != "ULTRA·FREE" {
		t.Fatalf("restricted Ultra Tier = %q, want ULTRA·FREE", got)
	}
	if got := byEmail["overridepaid@example.com"].Tier; got != "ULTRA" {
		t.Fatalf("paid_override=paid restricted Ultra Tier = %q, want ULTRA", got)
	}
	if got := byEmail["overrideunpaid@example.com"].Tier; got != "ULTRA·FREE" {
		t.Fatalf("paid_override=unpaid Ultra Tier = %q, want ULTRA·FREE", got)
	}
	if len(info.Fleet) < 4 || info.Fleet[0].Email != "paidpro@example.com" || info.Fleet[1].Email != "overridepaid@example.com" {
		t.Fatalf("paid accounts must sort before non-paid ULTRA·FREE 100%%, got order: %+v", info.Fleet)
	}

	pal, _ := lookupPalette("tokyo-night")
	amberFG := ansiFGPrefix(pal.Amber)
	purpleFG := ansiFGPrefix(pal.Purple)

	// Row 1 Active Pill must render On da track as ULTRA·FREE in Amber even if agy passes PlanTier="Google AI Ultra".
	renderedActive := Render(&StatusLineData{
		ConversationID: "c1",
		Email:          "ondatrack@example.com",
		PlanTier:       "Google AI Ultra",
		TerminalWidth:  212,
		Model:          &ModelInfo{ID: "gemini-4-hydrogen-high", DisplayName: "Gemini 4 Hydrogen"},
		ContextWindow:  &ContextInfo{ContextWindowSize: 1_000_000, UsedPercentage: f64Ptr(10)},
		Quota: map[string]QuotaBucket{
			"gemini-weekly": {RemainingFraction: f64Ptr(1.0), ResetInSeconds: i64Ptr(6 * 86400)},
		},
	}, now, env)
	row1 := strings.Split(renderedActive, "\n")[0]
	if !strings.Contains(stripANSI(row1), "ULTRA·FREE") {
		t.Fatalf("expected ULTRA·FREE in Row 1 active pill, got %q", stripANSI(row1))
	}
	if !strings.Contains(row1, amberFG) || !strings.Contains(row1, "ULTRA·FREE") {
		t.Fatalf("expected Amber color for ULTRA·FREE in Row 1, got %q", row1)
	}

	// Row 2 chip for On da track must use Amber (not Purple), while overridepaid uses Purple.
	renderedRow2 := Render(&StatusLineData{
		ConversationID: "c2",
		Email:          "active@example.com",
		TerminalWidth:  220,
		Model:          &ModelInfo{ID: "gemini-4-hydrogen-high", DisplayName: "Gemini 4 Hydrogen"},
		ContextWindow:  &ContextInfo{ContextWindowSize: 1_000_000, UsedPercentage: f64Ptr(10)},
		Quota: map[string]QuotaBucket{
			"gemini-5h": {RemainingFraction: f64Ptr(0.5), ResetInSeconds: i64Ptr(3600)},
		},
	}, now, env)
	row2 := strings.Split(renderedRow2, "\n")[1]
	idxFree := strings.Index(row2, "ULTRA·FREE")
	if idxFree < 0 {
		t.Fatalf("expected ULTRA·FREE chip on Row 2, got %q", stripANSI(row2))
	}
	windowBefore := row2[max(0, idxFree-64):idxFree]
	if !strings.Contains(windowBefore, amberFG) || strings.Contains(windowBefore, purpleFG) {
		t.Fatalf("expected Amber color prefix immediately before ULTRA·FREE, got %q", windowBefore)
	}
	idxPaid := strings.Index(row2, "Forced Paid")
	if idxPaid < 0 || !strings.Contains(row2[idxPaid:min(len(row2), idxPaid+120)], purpleFG) {
		t.Fatalf("expected Purple color for paid_override=paid Forced Paid chip, got %q", row2)
	}
}

func TestHUDTierUpgradeSubscriptionTextDoesNotLeakUltra(t *testing.T) {
	if got := parseTierLabel(map[string]any{
		"id":                      "g1-pro-tier",
		"name":                    "Google AI Pro",
		"upgradeSubscriptionText": "You can upgrade to a Google AI Ultra plan to unlock higher limits.",
	}); got != "PRO" {
		t.Fatalf("upgradeSubscriptionText mentioning Ultra leaked into parseTierLabel: got %q, want PRO", got)
	}
	if got := parseTierLabel(map[string]any{
		"id":                      "g1-pro-tier",
		"name":                    "Google AI Pro · Trial",
		"paid":                    false,
		"trial":                   true,
		"upgradeSubscriptionText": "You can upgrade to a Google AI Ultra plan.",
	}); got != "PRO·TRIAL" {
		t.Fatalf("trial tier with Ultra upgrade text = %q, want PRO·TRIAL", got)
	}
	if got := parseTierLabel(map[string]any{
		"id":                      "g1-pro-tier",
		"name":                    "Google AI Pro",
		"upgradeSubscriptionText": "Start your trial to unlock Google AI Ultra.",
	}); got != "PRO·TRIAL" {
		t.Fatalf("upgradeSubscriptionText with 'trial' = %q, want PRO·TRIAL", got)
	}
	if got := parseTierLabel(map[string]any{
		"id":          "g1-pro-tier",
		"name":        "Google AI Pro",
		"description": "Designed for industrial coding workloads.",
	}); got != "PRO" {
		t.Fatalf("substring 'trial' inside 'industrial' wrongly marked trial: got %q, want PRO", got)
	}

	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	obs := now.Add(-1 * time.Minute).Format(time.RFC3339)
	rst5h := now.Add(4 * time.Hour).Format(time.RFC3339)
	swapDir := t.TempDir()
	stateDir := t.TempDir()
	writeHUDTestJSON(t, filepath.Join(swapDir, "accounts.json"), map[string]any{
		"active@example.com": map[string]any{"email": "active@example.com", "name": "Active", "secret_ref": "v0"},
		"pro@example.com": map[string]any{
			"email":      "pro@example.com",
			"name":       "Akalak",
			"secret_ref": "v1",
			"quota_snapshot": map[string]any{
				"observed_at": obs,
				"tier": map[string]any{
					"id":                      "g1-pro-tier",
					"name":                    "Google AI Pro",
					"upgradeSubscriptionText": "You can upgrade to a Google AI Ultra plan.",
				},
				"groups": []map[string]any{{
					"id":      "gemini",
					"buckets": []map[string]any{{"id": "gemini-5h", "remaining_fraction": 0.9, "reset_at": rst5h, "window": "5h"}},
				}},
			},
		},
	})
	info := LoadAgySwapInfo(&StatusLineData{Email: "active@example.com"}, "gemini", nil, now, envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
	}))
	if len(info.Fleet) != 1 || info.Fleet[0].Tier != "PRO" {
		t.Fatalf("expected PRO (not ULTRA) when upgradeSubscriptionText mentions Ultra, got %+v", info.Fleet)
	}
}

func TestHUDTierUltraLiteWeeklyOnlyProAndCloudProjectCache(t *testing.T) {
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	oldObs := now.Add(-10 * time.Minute).Format(time.RFC3339)
	newObs := now.Add(-1 * time.Minute).Format(time.RFC3339)
	rst7d := now.Add(6 * 24 * time.Hour).Format(time.RFC3339)

	swapDir := t.TempDir()
	stateDir := t.TempDir()

	writeHUDTestJSON(t, filepath.Join(swapDir, "accounts.json"), map[string]any{
		"active@example.com": map[string]any{"email": "active@example.com", "name": "Active", "secret_ref": "v0"},
		"ulite-paid@example.com": map[string]any{
			"email":      "ulite-paid@example.com",
			"name":       "ULite Paid",
			"secret_ref": "v1",
			"quota_snapshot": map[string]any{
				"observed_at": newObs,
				"tier":        map[string]any{"id": "g1-ultra-lite-tier", "name": "Google AI Ultra Lite", "paid": true, "source": "paid"},
				"groups": []map[string]any{{
					"id":      "gemini",
					"buckets": []map[string]any{{"id": "gemini-weekly", "remaining_fraction": 1.0, "reset_at": rst7d, "window": "weekly"}},
				}},
			},
		},
		"ulite-free@example.com": map[string]any{
			"email":      "ulite-free@example.com",
			"name":       "ULite Free",
			"secret_ref": "v2",
			"quota_snapshot": map[string]any{
				"observed_at": newObs,
				"tier":        map[string]any{"id": "g1-ultra-lite-tier", "name": "Google AI Ultra Lite", "paid": true, "source": "paid"},
				"models":      map[string]any{"observed_at": newObs, "disabled": []string{"gemini-4-neon"}},
				"groups": []map[string]any{{
					"id":      "gemini",
					"buckets": []map[string]any{{"id": "gemini-weekly", "remaining_fraction": 1.0, "reset_at": rst7d, "window": "weekly"}},
				}},
			},
		},
		"weekly-pro@example.com": map[string]any{
			"email":      "weekly-pro@example.com",
			"name":       "Weekly Only Pro",
			"secret_ref": "v3",
			"quota_snapshot": map[string]any{
				"observed_at": newObs,
				"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true, "source": "paid"},
				"groups": []map[string]any{{
					"id":      "gemini",
					"buckets": []map[string]any{{"id": "gemini-weekly", "remaining_fraction": 0.80, "reset_at": rst7d, "window": "weekly"}},
				}},
			},
		},
		"exhausted-pro@example.com": map[string]any{
			"email":      "exhausted-pro@example.com",
			"name":       "Exhausted Paid Pro",
			"secret_ref": "v4",
			"quota_snapshot": map[string]any{
				"observed_at": newObs,
				"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true, "source": "paid"},
				"groups": []map[string]any{{
					"id":      "gemini",
					"buckets": []map[string]any{{"id": "gemini-weekly", "remaining_fraction": 0.0, "reset_at": rst7d, "window": "weekly"}},
				}},
			},
		},
		"argon-pro@example.com": map[string]any{
			"email":      "argon-pro@example.com",
			"name":       "Argon Pro",
			"secret_ref": "v5",
			"quota_snapshot": map[string]any{
				"observed_at": newObs,
				"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "source": "paid"},
				"groups": []map[string]any{
					{"id": "gemini", "buckets": []map[string]any{{"id": "gemini-weekly", "remaining_fraction": 0.90, "reset_at": rst7d, "window": "weekly"}}},
					{"id": "argon", "buckets": []map[string]any{{"id": "argon-weekly", "remaining_fraction": 0.90, "reset_at": rst7d, "window": "weekly"}}},
				},
			},
		},
		"manual-pro@example.com": map[string]any{
			"email":       "manual-pro@example.com",
			"name":        "Manual Pro",
			"secret_ref":  "v6",
			"plan":        "Pro",
			"tier_source": "manual",
		},
		"projcache@example.com": map[string]any{
			"email":      "projcache@example.com",
			"name":       "Project Cache Tier",
			"secret_ref": "v7",
			"cloud_project_cache": map[string]any{
				"cached_at":   oldObs,
				"tier_source": "current",
				"tier":        map[string]any{"id": "free-tier", "name": "Free"},
			},
			"quota_snapshot": map[string]any{
				"observed_at": oldObs,
				"tier":        map[string]any{"id": "t"},
			},
		},
		// Simulates On da track when quota-cache.json has a newer snapshot omitting models.
		"preserve-cat@example.com": map[string]any{
			"email":      "preserve-cat@example.com",
			"name":       "Preserve Disabled Catalog",
			"secret_ref": "v8",
			"quota_snapshot": map[string]any{
				"observed_at": oldObs,
				"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra", "paid": true, "source": "paid"},
				"models":      map[string]any{"observed_at": oldObs, "disabled": []string{"gemini-4-neon"}},
				"groups": []map[string]any{{
					"id":      "gemini",
					"buckets": []map[string]any{{"id": "gemini-weekly", "remaining_fraction": 0.9, "reset_at": rst7d, "window": "weekly"}},
				}},
			},
		},
	})

	writeHUDTestJSON(t, filepath.Join(swapDir, "quota-cache.json"), map[string]any{
		"schema": 1,
		"accounts": map[string]any{
			"projcache@example.com": map[string]any{
				"cloud_project_cache": map[string]any{
					"cached_at":   newObs,
					"tier_source": "paid",
					"tier":        map[string]any{"id": "g1-ultra-lite-tier", "name": "Google AI Ultra Lite", "paid": true},
				},
			},
			"preserve-cat@example.com": map[string]any{
				"quota_snapshot": map[string]any{
					"observed_at": newObs,
					"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra", "paid": true, "source": "paid"},
					"groups": []map[string]any{{
						"id":      "gemini",
						"buckets": []map[string]any{{"id": "gemini-weekly", "remaining_fraction": 1.0, "reset_at": rst7d, "window": "weekly"}},
					}},
				},
			},
		},
	})

	if hudTierRank("ULTRA") >= hudTierRank("ULITE") || hudTierRank("ULITE") >= hudTierRank("PRO") {
		t.Fatalf("unexpected paid tier rank ordering: ULTRA=%d ULITE=%d PRO=%d", hudTierRank("ULTRA"), hudTierRank("ULITE"), hudTierRank("PRO"))
	}
	if !hudIsPaidTier("ULITE") || hudIsPaidTier("ULITE·FREE") || hudIsPaidTier("PRO·FREE") {
		t.Fatal("hudIsPaidTier mismatch for ULite/Pro-free")
	}

	info := LoadAgySwapInfo(&StatusLineData{Email: "active@example.com"}, "gemini", nil, now, envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
	}))
	byEmail := make(map[string]FleetAccountView, len(info.Fleet))
	for _, fv := range info.Fleet {
		byEmail[fv.Email] = fv
	}

	wants := map[string]string{
		"ulite-paid@example.com":    "ULITE",
		"ulite-free@example.com":    "ULITE·FREE",
		"weekly-pro@example.com":    "PRO·FREE",
		"exhausted-pro@example.com": "PRO",
		"argon-pro@example.com":     "PRO",
		"manual-pro@example.com":    "PRO·FREE",
		"projcache@example.com":     "ULITE",
		"preserve-cat@example.com":  "ULTRA·FREE",
	}
	for email, want := range wants {
		if got := byEmail[email].Tier; got != want {
			t.Errorf("%s Tier = %q, want %q (view=%+v)", email, got, want, byEmail[email])
		}
	}
}

func TestHUDActiveTierOverridesPlanTierAndPersistsToFleetJSON(t *testing.T) {
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	obs := now.Add(-1 * time.Minute).Format(time.RFC3339)
	rst7d := now.Add(6 * 24 * time.Hour).Format(time.RFC3339)

	swapDir := t.TempDir()
	stateDir := t.TempDir()

	writeHUDTestJSON(t, filepath.Join(swapDir, "accounts.json"), map[string]any{
		"tase05@example.com": map[string]any{
			"email":      "tase05@example.com",
			"name":       "Tase 05",
			"secret_ref": "v1",
			"quota_snapshot": map[string]any{
				"observed_at": obs,
				"tier": map[string]any{
					"id":    "g1-pro-tier",
					"name":  "Google AI Pro · Trial",
					"paid":  false,
					"trial": true,
				},
				"groups": []map[string]any{{
					"id":      "gemini",
					"buckets": []map[string]any{{"id": "gemini-weekly", "remaining_fraction": 0.99, "reset_at": rst7d, "window": "weekly"}},
				}},
			},
		},
		"other@example.com": map[string]any{"email": "other@example.com", "name": "Other", "secret_ref": "v2"},
	})

	// Seed previously poisoned fleet.json with raw "PRO" instead of "PRO·TRIAL".
	writeHUDTestJSON(t, filepath.Join(stateDir, "fleet.json"), map[string]any{
		"tase05@example.com": map[string]any{
			"observed_at": obs,
			"updated_at":  now.Unix() - 5,
			"tier":        "PRO",
			"quota": map[string]any{
				"gemini-weekly": map[string]any{"remaining_fraction": 0.99},
			},
		},
	})

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"TERM":                     "xterm-256color",
	})
	rendered := Render(&StatusLineData{
		ConversationID: "conv-tase05",
		Email:          "tase05@example.com",
		PlanTier:       "Google AI Pro",
		TerminalWidth:  212,
		Model:          &ModelInfo{ID: "gemini-4-hydrogen-high", DisplayName: "Gemini 4 Hydrogen"},
		ContextWindow:  &ContextInfo{ContextWindowSize: 1_000_000, UsedPercentage: f64Ptr(12)},
		Quota: map[string]QuotaBucket{
			"gemini-weekly": {RemainingFraction: f64Ptr(0.99), ResetInSeconds: i64Ptr(6 * 86400)},
		},
	}, now, env)

	pal, _ := lookupPalette("tokyo-night")
	row1 := strings.Split(rendered, "\n")[0]
	if !strings.Contains(stripANSI(row1), "PRO·TRIAL") {
		t.Fatalf("expected active pill to show PRO·TRIAL over raw PlanTier=Google AI Pro, got %q", stripANSI(row1))
	}
	if !strings.Contains(row1, ansiFGPrefix(pal.Amber)) {
		t.Fatalf("expected Amber color for active PRO·TRIAL pill, got %q", row1)
	}

	cache := readFleetCache(filepath.Join(stateDir, "fleet.json"))
	if got := cache["tase05@example.com"].Tier; got != "PRO·TRIAL" {
		t.Fatalf("expected fleet.json to self-heal tier to PRO·TRIAL, got %q", got)
	}
}

func TestHUDEligibilityAndReauthUnavailableAndCacheV5(t *testing.T) {
	now := time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)
	obs := now.Add(-1 * time.Minute).Format(time.RFC3339)
	rst5h := now.Add(4 * time.Hour).Format(time.RFC3339)
	rst7d := now.Add(6 * 24 * time.Hour).Format(time.RFC3339)

	swapDir := t.TempDir()
	stateDir := t.TempDir()

	fullSnap := func() map[string]any {
		return map[string]any{
			"observed_at": obs,
			"tier":        map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra", "paid": true, "source": "paid"},
			"groups": []map[string]any{{
				"id": "gemini",
				"buckets": []map[string]any{
					{"id": "gemini-5h", "remaining_fraction": 1.0, "reset_at": rst5h, "window": "5h"},
					{"id": "gemini-weekly", "remaining_fraction": 1.0, "reset_at": rst7d, "window": "weekly"},
				},
			}},
		}
	}

	writeHUDTestJSON(t, filepath.Join(swapDir, "accounts.json"), map[string]any{
		"active@example.com": map[string]any{"email": "active@example.com", "name": "Active", "secret_ref": "v0"},
		"verify@example.com": map[string]any{
			"email":          "verify@example.com",
			"name":           "Verify Me",
			"secret_ref":     "v1",
			"eligibility":    map[string]any{"state": "verify_required"},
			"quota_snapshot": fullSnap(),
		},
		"suspended@example.com": map[string]any{
			"email":          "suspended@example.com",
			"name":           "Suspended",
			"secret_ref":     "v2",
			"eligibility":    map[string]any{"state": "suspended"},
			"quota_snapshot": fullSnap(),
		},
		"reauth@example.com": map[string]any{
			"email":          "reauth@example.com",
			"name":           "Reauth",
			"secret_ref":     "v3",
			"token_status":   "reauth_required",
			"quota_snapshot": fullSnap(),
		},
	})

	// Seed an obsolete swapCacheVersion=4 cache file to ensure v5 invalidates and rebuilds it.
	cachePath := filepath.Join(stateDir, "swap-cache.bin")
	if err := os.WriteFile(cachePath, []byte("AGYS\x04\x00stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
	})

	check := func(pass string, info AgySwapInfo) {
		t.Helper()
		if info.ReadyReserves != 0 || bestReadyAccount(info) != nil {
			t.Fatalf("%s: ineligible accounts counted as ready reserves: %+v", pass, info)
		}
		if len(info.Fleet) != 3 {
			t.Fatalf("%s: expected 3 fleet accounts, got %+v", pass, info.Fleet)
		}
		for _, fv := range info.Fleet {
			if fv.Status != "unavailable" {
				t.Fatalf("%s: %s Status = %q, want unavailable", pass, fv.Email, fv.Status)
			}
		}
	}

	check("cold", LoadAgySwapInfo(&StatusLineData{Email: "active@example.com"}, "gemini", nil, now, env))

	rawCache, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read rebuilt swap-cache.bin: %v", err)
	}
	if len(rawCache) < 6 || binary.LittleEndian.Uint16(rawCache[4:6]) != 5 {
		t.Fatalf("expected swap-cache.bin header version 5, got %x", rawCache[:min(len(rawCache), 6)])
	}

	check("warm-v5", LoadAgySwapInfo(&StatusLineData{Email: "active@example.com"}, "gemini", nil, now, env))
}

func TestActiveFamilyWordBoundaries(t *testing.T) {
	cases := []struct {
		id, name, want string
	}{
		{"gemini-3-pro", "Gemini 3 Pro", "gemini"},
		{"my-repo3-custom", "Model v2o1", "gemini"},
		{"o3-mini", "OpenAI o3 mini", "3p"},
		{"o4-mini-high", "o4 mini", "3p"},
		{"claude-3p", "Claude 3P", "3p"},
		{"gpt-5", "GPT 5", "3p"},
	}
	for _, tc := range cases {
		if got := ActiveFamily(&ModelInfo{ID: tc.id, DisplayName: tc.name}); got != tc.want {
			t.Fatalf("ActiveFamily(%q, %q) = %q, want %q", tc.id, tc.name, got, tc.want)
		}
	}
}

func TestHUDCatalogSupportsModelExplicitDisabledID(t *testing.T) {
	if hudCatalogSupportsModel(nil, []string{"gemini-4-neon"}, "gemini-4-neon", "Gemini 4 Neon") {
		t.Fatal("expected explicitly disabled ID with empty available list to return false")
	}
	if hudCatalogSupportsModel([]string{"gemini-4-hydrogen-high"}, []string{"gemini-4-neon"}, "gemini-4-neon", "") {
		t.Fatal("expected explicitly disabled ID not in available to return false")
	}
	if !hudCatalogSupportsModel([]string{"gemini-4-neon"}, []string{"gemini-4-neon"}, "gemini-4-neon", "") {
		t.Fatal("expected usable entry in available to take precedence over disabled")
	}
}

func TestCeilSecondsRemainingCooldownAndBuckets(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	nowNano := now.UnixNano()
	resetNano := now.Add(1500 * time.Millisecond).UnixNano()

	if got := maxCompiledCooldown([]compiledCooldown{{Family: "gemini", ResetUnixNano: resetNano}}, "gemini", nowNano); got != 2 {
		t.Fatalf("maxCompiledCooldown = %d, want 2s ceiling", got)
	}
	b := compiledBucket{ID: "gemini-5h", RemainingFraction: 0.25, HasReset: true, ResetUnixNano: resetNano}
	_, rst, hasRst := evalCompiledBucket(b, true, nowNano, nowNano)
	if !hasRst || rst != 2 {
		t.Fatalf("evalCompiledBucket = (rst=%d, has=%v), want (2, true)", rst, hasRst)
	}
	acc := &compiledSwapAccount{Buckets: []compiledBucket{b}}
	m := evalCompiledBucketsMap(acc, nowNano)
	if m["gemini-5h"].ResetInSeconds == nil || *m["gemini-5h"].ResetInSeconds != 2 {
		t.Fatalf("evalCompiledBucketsMap ResetInSeconds = %v, want 2", m["gemini-5h"].ResetInSeconds)
	}
}

func TestCompiledSwapCacheDoesNotPersistOnCorruptJSON(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	swapDir := t.TempDir()
	stateDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(swapDir, "accounts.json"), []byte(`{"broken": `), 0o600); err != nil {
		t.Fatal(err)
	}
	env := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
	})
	_ = LoadAgySwapInfo(&StatusLineData{Email: "a@example.com"}, "gemini", nil, now, env)
	cachePath := filepath.Join(stateDir, "swap-cache.bin")
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Fatalf("expected corrupt accounts.json not to persist swap-cache.bin, stat err=%v", err)
	}

	writeHUDTestJSON(t, filepath.Join(swapDir, "accounts.json"), map[string]any{
		"a@example.com": map[string]any{"email": "a@example.com", "name": "Valid", "secret_ref": "v1"},
	})
	_ = LoadAgySwapInfo(&StatusLineData{Email: "a@example.com"}, "gemini", nil, now, env)
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("expected valid accounts.json to persist swap-cache.bin: %v", err)
	}
}
