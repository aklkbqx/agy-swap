package app

import (
	"fmt"
	"strings"
	"time"
)

// Unified plans arrived with agy 1.5.31. A unified sign-in carries no legacy
// Code Assist project: loadCodeAssist answers with allowedTiers only, and the
// quota endpoints take no project. retrieveUserQuotaSummary then returns one
// group of per-model buckets that hold just a bucketId, a displayName and a
// remainingFraction — no window name and no reset time.

func isUnifiedPayload(decoded map[string]any) bool {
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

const unifiedTierUnverifiedNote = "Plan name and reset timers unavailable for unified login; check one.google.com or 'agy' /usage. After changing plans, run 'agy-swap limits --refresh --force'."

// unifiedQuotaProject builds the quota memo for a unified-plan account from
// its loadCodeAssist response, which offers a tier but no project.
func unifiedQuotaProject(info map[string]any, now time.Time) quotaProject {
	if tier, source, paid := resolveCodeAssistTier(info, nil); tier != nil {
		return quotaProject{tier: tier, tierSource: source, tierPaid: paid, tierTrial: tierMapIsTrial(tier), unified: true, at: now.UTC()}
	}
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
		tierSource: "fallback",
		tierPaid:   false,
		unified:    true,
		at:         now.UTC(),
	}
}

// unifiedPoolForBucket names the pool a unified per-model bucket belongs to.
func unifiedPoolForBucket(id string) string {
	lower := strings.ToLower(cleanText(id))
	switch {
	case isArgonToken(lower):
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
		if group == nil || group["disabled"] == true {
			continue
		}
		for _, rawBucket := range getSlice(group["buckets"]) {
			bucket := getMap(rawBucket)
			if bucket == nil || bucket["disabled"] == true {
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

func aicodeLicenseRank(cls accountTierClass, paid, trial bool) int {
	switch cls {
	case tierClassUltra:
		if paid {
			return 12
		}
		return pick2(trial, 7, 8)
	case tierClassUltraLite:
		if paid {
			return 11
		}
		return pick2(trial, 5, 6)
	case tierClassPro:
		if paid {
			return 10
		}
		return pick2(trial, 3, 4)
	case tierClassOther:
		return pick2(paid, 9, 2)
	case tierClassFree:
		return 1
	default:
		return 0
	}
}

// aicodeTierFromLicenses extracts the active tier from AICode's
// v1alpha:fetchLicenses response for unified sign-ins whose legacy CCPA
// loadCodeAssist call answers with allowedTiers / GOOGLE_TOS_NOT_SUPPORTED_BY_CLIENT.
// Upsell text in upgradeSubscription is intentionally excluded from trial
// detection so paid accounts seeing an Ultra trial banner stay paid.
func aicodeTierFromLicenses(resp map[string]any) (tier map[string]any, source string, paid, trial bool) {
	var (
		bestTier  map[string]any
		bestPaid  bool
		bestTrial bool
		bestRank  = -1
	)
	for _, raw := range getSlice(resp["licenses"]) {
		lic := getMap(raw)
		if lic == nil {
			continue
		}
		id := cleanText(getString(lic, "userTier"))
		if id == "" {
			continue
		}
		name := firstNonEmptyText(lic["tierDisplayName"], tierNames[id], id)
		out := map[string]any{"id": id, "name": name}
		for _, key := range []string{"trial", "isTrial", "is_trial", "paid", "isPaid", "is_paid", "isFree", "is_free"} {
			if v, ok := lic[key].(bool); ok {
				out[key] = v
			}
		}
		isTrial := tierMapIsTrial(out)
		cls := classifyTierToken(id)
		if cls == tierClassUnknown || cls == tierClassOther {
			if nameCls := classifyTierToken(name); nameCls != tierClassUnknown {
				cls = nameCls
			}
		}
		isPaid := cls != tierClassFree && cls != tierClassUnknown && !isTrial
		if explicit, ok := tierMapExplicitPaid(out); ok {
			isPaid = isPaid && explicit
		}
		rank := aicodeLicenseRank(cls, isPaid, isTrial)
		if bestTier == nil || rank > bestRank {
			bestTier, bestPaid, bestTrial, bestRank = out, isPaid, isTrial, rank
		}
	}
	if bestTier == nil {
		return nil, "", false, false
	}
	return bestTier, "paid", bestPaid, bestTrial
}

// inferAICodeBucketWindow resolves the window label on an AICode quotaSummary
// bucket, which carries refreshWindowLabel rather than CCPA's window field.
func inferAICodeBucketWindow(bucket map[string]any) string {
	if w := strings.ToLower(strings.TrimSpace(getString(bucket, "window"))); validQuotaWindow(w) {
		return w
	}
	label := strings.ToLower(cleanText(getString(bucket, "refreshWindowLabel")))
	id := strings.ToLower(cleanText(getString(bucket, "bucketId")))
	switch {
	case strings.Contains(label, "5-hour"), strings.Contains(label, "5 hour"), strings.Contains(label, "five hour"), strings.HasSuffix(id, "-5h"):
		return "5h"
	case strings.Contains(label, "weekly"), strings.HasSuffix(id, "-weekly"):
		return "weekly"
	case strings.Contains(label, "daily"), strings.HasSuffix(id, "-daily"):
		return "daily"
	case strings.Contains(label, "monthly"), strings.HasSuffix(id, "-monthly"):
		return "monthly"
	default:
		return ""
	}
}

// AICode identifies some models with quota, not a complete model catalog.
// Limit same-account suggestions to explicitly usable IDs from this reply.
func aicodeModelIDs(resp map[string]any, requireRemaining bool) map[string]bool {
	ids := map[string]bool{}
	for _, raw := range getSlice(resp["buckets"]) {
		bucket := getMap(raw)
		model := getMap(bucket["model"])
		id := strings.ToLower(cleanText(getString(model, "modelId")))
		if !validCatalogModelID(id) || strings.HasSuffix(id, disabledModelSuffix) || bucket["disabled"] == true || model["disabled"] == true {
			continue
		}
		if remaining, ok := getFloat(bucket["remainingFraction"]); requireRemaining && (!ok || remaining <= 0 || remaining > 1) {
			continue
		}
		ids[id] = true
	}
	return ids
}

func aicodeActivePools(resp map[string]any) map[string]bool {
	pools := map[string]bool{}
	for modelID := range aicodeModelIDs(resp, false) {
		if pool := unifiedPoolForBucket(modelID); pool != "" {
			pools[pool] = true
		}
	}
	return pools
}

// aicodeQuotaSummary adapts an AICode v1alpha:fetchQuotaStatus payload into
// the CCPA retrieveUserQuotaSummary shape so quotaGroupsFromSummaryAt can parse
// weekly and 5-hour windows directly. Resetless buckets are kept only when the
// response's active model buckets confirm that pool is enabled on the account.
func aicodeQuotaSummary(resp map[string]any) map[string]any {
	qs := getMap(resp["quotaSummary"])
	if qs == nil {
		return nil
	}
	activePools := aicodeActivePools(resp)
	groups := make([]any, 0, len(getSlice(qs["groups"])))
	for _, rawGroup := range getSlice(qs["groups"]) {
		group := getMap(rawGroup)
		if group == nil || group["disabled"] == true {
			continue
		}
		buckets := make([]any, 0, len(getSlice(group["buckets"])))
		for _, rawBucket := range getSlice(group["buckets"]) {
			src := getMap(rawBucket)
			if src == nil {
				continue
			}
			id := cleanText(getString(src, "bucketId"))
			window := inferAICodeBucketWindow(src)
			if id == "" || window == "" {
				continue
			}
			reset := getString(src, "resetTime")
			if reset == "" {
				if pool := quotaPoolForBucket(id, window); pool == "" || !activePools[pool] {
					continue
				}
			}
			dst := deepCopyMap(src)
			dst["window"] = window
			buckets = append(buckets, dst)
		}
		groups = append(groups, map[string]any{
			"displayName": cleanText(getString(group, "displayName")),
			"description": cleanText(getString(group, "description")),
			"buckets":     buckets,
		})
	}
	return map[string]any{
		"description":  cleanText(getString(qs, "description")),
		"quota_models": sortedCatalogIDs(aicodeModelIDs(resp, true)),
		"groups":       groups,
	}
}

// A manual paid override controls tier presentation, not quota provenance.
// A fallback plan percentage alone cannot verify headroom for a switch.
func unverifiedPlanQuota(account Account) bool {
	raw := extractRawAccountTier(account)
	return raw.unified && (raw.source == "fallback" || raw.legacyFallback) && !raw.aicode && quotaHasWindow(quotaGroups(account), "plan")
}

func candidateQuotaAge(account Account, now time.Time) (time.Duration, bool) {
	age, ok := quotaAge(account, now)
	return age, ok && !unverifiedPlanQuota(account)
}

func freshCandidateQuota(account Account, now time.Time, window time.Duration) bool {
	age, ok := candidateQuotaAge(account, now)
	return ok && age <= window
}
