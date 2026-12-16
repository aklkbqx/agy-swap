package app

import (
	"strings"
	"testing"
	"time"
)

func TestUnifiedQuotaGroupsFromSummaryFoldsPools(t *testing.T) {
	summary := map[string]any{
		"groups": []any{
			map[string]any{
				"displayName": "All Models",
				"buckets": []any{
					map[string]any{"bucketId": "gemini-4-carbon-high", "displayName": "Gemini 4 Carbon (High)", "remainingFraction": 0.8},
					map[string]any{"bucketId": "gemini-4-neon-low", "displayName": "Gemini 4 Neon (Low)", "remainingFraction": 0.4},
					map[string]any{"bucketId": "claude-opus-5-5-high", "displayName": "Claude Opus 5.5 (High)"},
					map[string]any{"bucketId": "claude-sonnet-5-5-low", "displayName": "Claude Sonnet 5.5 (Low)", "remainingFraction": 0.5},
					map[string]any{"bucketId": "gemini-4-argon-high", "displayName": "Gemini 4 Argon (High)", "remainingFraction": 1},
				},
			},
		},
	}
	groups, _ := unifiedQuotaGroupsFromSummary(summary)
	if len(groups) != 3 {
		t.Fatalf("want 3 pool groups, got %d: %#v", len(groups), groups)
	}
	now := time.Now().UTC()
	snap, err := normalizeQuotaSnapshot(map[string]any{
		"observed_at": isoTime(now),
		"tier":        map[string]any{"id": "standard-tier", "name": "Antigravity"},
		"groups":      groups,
	}, "user@example.com")
	if err != nil {
		t.Fatalf("normalizeQuotaSnapshot: %v", err)
	}
	acc := Account{"email": "user@example.com", "quota_snapshot": snap}
	views := poolViews(acc, now)
	if len(views) != 3 {
		t.Fatalf("want 3 pool views, got %d", len(views))
	}
	byID := map[string]poolView{}
	for _, v := range views {
		byID[v.id] = v
	}
	if g := byID[poolGemini]; g.limiting.fraction != 0.4 || !g.other.present || g.weekly.present {
		t.Fatalf("gemini view = %#v", g)
	}
	if g := byID[poolThirdParty]; g.limiting.fraction != 0 {
		t.Fatalf("third_party should take missing remainingFraction as exhausted: %#v", g)
	}
	if g := byID[poolArgon]; g.limiting.fraction != 1 {
		t.Fatalf("argon view = %#v", g)
	}
	// Renderers must not panic and should name the plan window.
	now2 := now
	p := palette{}
	for _, v := range views {
		out := strings.Join(tuiPoolPanelLines(p, v, now2, 60, digitsThree), "\n")
		if v.id == poolGemini && !strings.Contains(out, "Plan") {
			t.Fatalf("panel missing Plan row:\n%s", out)
		}
		_ = strings.Join(tuiPoolInlineLines(p, v, now2, 60), "\n")
		_ = strings.Join(tuiPoolCompactLines(p, v, now2, 60), "\n")
		_ = renderHorizonBayColumn(p, "en", v, 44, false, "", "", "", now2)
	}
	rows := renderCompactBayPoolRows(p, "en", views, 40, 8, now2)
	if len(rows) == 0 {
		t.Fatalf("compact rows empty")
	}
}
