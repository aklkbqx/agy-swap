package app

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Unified plans arrived with agy 1.5.31. A unified sign-in carries no legacy
// Code Assist project: loadCodeAssist answers with allowedTiers only, and the
// quota endpoints take no project. retrieveUserQuotaSummary then returns one
// group of per-model buckets that hold just a bucketId, a displayName and a
// remainingFraction — no window name and no reset time.

// accountUsesUnifiedPlans reports whether the account's saved token is a
// unified-plan token ("unified": true in the agy token file).
func (q *QuotaService) accountUsesUnifiedPlans(ctx context.Context, account Account) bool {
	if q == nil || account == nil {
		return false
	}
	tokenData, err := accountToken(ctx, account, q.vault)
	if err != nil || tokenData == "" {
		return false
	}
	return tokenIsUnified(tokenData)
}

func tokenIsUnified(tokenData string) bool {
	decoded := decodeToken(tokenData)
	if decoded == nil {
		return false
	}
	if unified, ok := decoded["unified"].(bool); ok && unified {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(getString(decoded, "auth_method")), "unified") {
		return true
	}
	return false
}

// unifiedQuotaProject builds the quota memo for a unified-plan account from
// its loadCodeAssist response, which offers a tier but no project.
func unifiedQuotaProject(info map[string]any, now time.Time) quotaProject {
	tierID, tierName := "standard-tier", "Antigravity"
	for _, raw := range getSlice(info["allowedTiers"]) {
		tier := getMap(raw)
		if tier == nil {
			continue
		}
		if id := cleanText(getString(tier, "id")); id != "" {
			tierID = id
			if name := cleanText(getString(tier, "name")); name != "" {
				tierName = name
			}
			break
		}
	}
	return quotaProject{
		project:    "",
		tier:       map[string]any{"id": tierID, "name": tierName},
		tierSource: "current",
		tierPaid:   false,
		unified:    true,
		at:         now.UTC(),
	}
}

// unifiedPoolForBucket names the pool a unified per-model bucket belongs to.
func unifiedPoolForBucket(id string) string {
	lower := strings.ToLower(cleanText(id))
	switch {
	case strings.Contains(lower, "-argon-") || strings.HasPrefix(lower, "argon-"):
		return poolArgon
	case strings.HasPrefix(lower, "gemini-"):
		return poolGemini
	case strings.HasPrefix(lower, "claude-"), strings.HasPrefix(lower, "gpt-"), strings.HasPrefix(lower, "3p-"):
		return poolThirdParty
	}
	name := strings.NewReplacer("-", "_", ".", "_").Replace(lower)
	if validQuotaID(name) {
		return name
	}
	return ""
}

func unifiedPoolName(pool string) string {
	switch pool {
	case poolGemini:
		return "Gemini models"
	case poolThirdParty:
		return "Claude and GPT models"
	case poolArgon:
		return "Gemini 4 Argon"
	}
	return "Plan models"
}

// unifiedQuotaGroupsFromSummary folds a unified-plan quota summary into pool
// groups. Every model bucket reports how much of its tightest limit is left;
// a pool takes the tightest of its models, keeps that model's display name,
// and carries window "plan" without a reset time (Google exposes none).
func unifiedQuotaGroupsFromSummary(summary map[string]any) ([]any, []string) {
	type pick struct {
		name     string
		fraction float64
	}
	picks := map[string]pick{}
	order := make([]string, 0, 4)
	notes := make([]string, 0, 8)
	for _, rawGroup := range getSlice(summary["groups"]) {
		group := getMap(rawGroup)
		if group == nil {
			continue
		}
		for _, rawBucket := range getSlice(group["buckets"]) {
			bucket := getMap(rawBucket)
			if bucket == nil {
				continue
			}
			id := cleanText(getString(bucket, "bucketId"))
			if id == "" {
				continue
			}
			pool := unifiedPoolForBucket(id)
			if pool == "" {
				notes = append(notes, fmt.Sprintf("bucket %q: skipped, no pool name", id))
				continue
			}
			fraction, ok := getFloat(bucket["remainingFraction"])
			if !ok {
				if _, present := bucket["remainingFraction"]; present {
					notes = append(notes, fmt.Sprintf("bucket %q: skipped, no remaining fraction", id))
					continue
				}
				// Protobuf3 JSON omits zero-valued remainingFraction.
				fraction = 0
			}
			fraction = max(0, min(1, fraction))
			name := cleanText(getString(bucket, "displayName"))
			if name == "" {
				name = id
			}
			cur, seen := picks[pool]
			if !seen {
				order = append(order, pool)
				picks[pool] = pick{name: name, fraction: fraction}
			} else if fraction < cur.fraction {
				picks[pool] = pick{name: name, fraction: fraction}
			}
			notes = append(notes, fmt.Sprintf("bucket %q (%s): %.0f%% -> pool %s", id, name, fraction*100, pool))
		}
	}
	groups := make([]any, 0, len(order))
	for _, pool := range order {
		p := picks[pool]
		groups = append(groups, map[string]any{
			"id":   pool,
			"name": unifiedPoolName(pool),
			"buckets": []any{
				map[string]any{
					"id":                 pool + "_plan",
					"name":               p.name,
					"window":             "plan",
					"remaining_fraction": p.fraction,
					"reset_at":           "",
				},
			},
		})
	}
	return groups, notes
}
