package hud

import "strings"

type hudTierClass uint8

const (
	hudTierUnknown hudTierClass = iota
	hudTierFree
	hudTierOther
	hudTierPro
	hudTierUltraLite
	hudTierUltra
)

type hudRawTier struct {
	id              string
	name            string
	source          string
	explicitPaid    bool
	hasExplicitPaid bool
	trial           bool
}

var hudTierNames = map[string]string{
	"free-tier":          "Free",
	"g1-pro-tier":        "Google AI Pro",
	"g1-ultra-tier":      "Google AI Ultra",
	"g1-ultra-lite-tier": "Google AI Ultra Lite",
}

func hudIsPlaceholderTierToken(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "t", "unknown":
		return true
	default:
		return false
	}
}

func hudIsPlaceholderTier(id, name string) bool {
	return hudIsPlaceholderTierToken(id) && hudIsPlaceholderTierToken(name)
}

func hudRawTierIsPlaceholder(raw any) bool {
	switch v := raw.(type) {
	case nil:
		return true
	case string:
		return hudIsPlaceholderTierToken(v)
	case map[string]any:
		return hudIsPlaceholderTier(hudMapString(v, "id"), hudMapString(v, "name"))
	default:
		return true
	}
}

func hudClassifyTierToken(raw string) hudTierClass {
	s := strings.ToLower(strings.TrimSpace(raw))
	if hudIsPlaceholderTierToken(s) {
		return hudTierUnknown
	}
	if s == "free-tier" {
		return hudTierFree
	}
	switch {
	case (strings.Contains(s, "ultra") && strings.Contains(s, "lite")) || strings.Contains(s, "ulite"):
		return hudTierUltraLite
	case strings.Contains(s, "ultra"):
		return hudTierUltra
	case strings.Contains(s, "pro"):
		return hudTierPro
	case strings.Contains(s, "free"):
		return hudTierFree
	default:
		return hudTierOther
	}
}

func hudTierClassFromText(id, name string) hudTierClass {
	if cls := hudClassifyTierToken(id); cls != hudTierUnknown {
		return cls
	}
	return hudClassifyTierToken(name)
}

func hudIsWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func hudHasWord(lower, word string) bool {
	if word == "" || len(lower) < len(word) {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(lower[offset:], word)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(word)
		leftOK := start == 0 || !hudIsWordChar(lower[start-1])
		rightOK := end == len(lower) || !hudIsWordChar(lower[end])
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
}

func hudTierTextLooksTrial(s string) bool {
	return hudHasWord(strings.ToLower(strings.TrimSpace(s)), "trial")
}

func hudTierTextLooksNonPaid(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return false
	}
	return strings.Contains(low, "non-paid") || hudHasWord(low, "unpaid") || hudHasWord(low, "free")
}

func hudAnyString(v any) string {
	s, _ := v.(string)
	return s
}

func hudMapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return hudAnyString(m[key])
}

func hudTierMapExplicitPaid(tier map[string]any) (bool, bool) {
	if tier == nil {
		return false, false
	}
	for _, key := range []string{"paid", "isPaid", "is_paid"} {
		if v, exists := tier[key].(bool); exists {
			return v, true
		}
	}
	for _, key := range []string{"isFree", "is_free", "isTrial", "is_trial", "trial"} {
		if v, exists := tier[key].(bool); exists && v {
			return false, true
		}
	}
	return false, false
}

func hudTierMapIsTrial(tier map[string]any) bool {
	if tier == nil {
		return false
	}
	for _, key := range []string{"trial", "isTrial", "is_trial"} {
		if v, exists := tier[key].(bool); exists && v {
			return true
		}
	}
	for _, key := range []string{"name", "description", "upgradeSubscriptionText", "upgrade_subscription_text", "badge", "label"} {
		if hudTierTextLooksTrial(hudMapString(tier, key)) {
			return true
		}
	}
	return false
}

func hudAccountPaidOverride(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "paid":
		return "paid"
	case "unpaid":
		return "unpaid"
	default:
		return ""
	}
}

func hudCatalogLooksRestricted(snap *agySwapQuotaSnapshot) bool {
	if snap == nil || snap.Models == nil {
		return false
	}
	for _, id := range snap.Models.Disabled {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(id)), "gemini-") {
			return true
		}
	}
	return false
}

func hudBucketWindow(b agySwapQuotaBucket) string {
	if w := strings.ToLower(strings.TrimSpace(b.Window)); w != "" {
		return w
	}
	lowID := strings.ToLower(strings.TrimSpace(b.ID))
	switch {
	case strings.HasSuffix(lowID, "-5h") || strings.Contains(lowID, "_5h"):
		return "5h"
	case strings.HasSuffix(lowID, "-weekly") || strings.HasSuffix(lowID, "-7d") ||
		strings.Contains(lowID, "_weekly") || strings.Contains(lowID, "_7d"):
		return "weekly"
	default:
		return ""
	}
}

func hudHasQuotaGroup(groups []agySwapQuotaGroup, id string) bool {
	for _, grp := range groups {
		if strings.EqualFold(strings.TrimSpace(grp.ID), id) {
			return true
		}
	}
	return false
}

func hudQuotaHasWindow(groups []agySwapQuotaGroup, window string) bool {
	for _, grp := range groups {
		for _, b := range grp.Buckets {
			if hudBucketWindow(b) == window {
				return true
			}
		}
	}
	return false
}

// hudProQuotaLooksWeeklyOnly mirrors internal/app.proQuotaLooksWeeklyOnly:
// Pro accounts with only a positive weekly bucket (no Argon or 5h bucket) are
// treated as non-paid, while exhausted 0% weekly buckets are ignored because
// Google can hide disabled 5h buckets at 0% weekly.
func hudProQuotaLooksWeeklyOnly(groups []agySwapQuotaGroup) bool {
	if len(groups) == 0 || hudHasQuotaGroup(groups, "argon") || hudQuotaHasWindow(groups, "5h") {
		return false
	}
	for _, grp := range groups {
		for _, b := range grp.Buckets {
			if hudBucketWindow(b) != "weekly" {
				continue
			}
			if b.RemainingFraction > 0 {
				return true
			}
		}
	}
	return false
}

func hudExtractRawTierFromMap(tier map[string]any, source string, meta map[string]any) (hudRawTier, bool) {
	id := strings.TrimSpace(hudMapString(tier, "id"))
	name := strings.TrimSpace(hudMapString(tier, "name"))
	if hudIsPlaceholderTier(id, name) {
		return hudRawTier{}, false
	}
	explicit, hasExplicit := hudTierMapExplicitPaid(meta)
	if !hasExplicit {
		explicit, hasExplicit = hudTierMapExplicitPaid(tier)
	}
	return hudRawTier{
		id:              id,
		name:            firstNonEmpty(name, hudTierNames[id]),
		source:          strings.ToLower(strings.TrimSpace(source)),
		explicitPaid:    explicit,
		hasExplicitPaid: hasExplicit,
		trial:           hudTierMapIsTrial(tier) || hudTierMapIsTrial(meta),
	}, true
}

func hudExtractRawTierFromString(label, source string) hudRawTier {
	clean := strings.TrimSpace(label)
	raw := hudRawTier{
		name:   clean,
		source: strings.ToLower(strings.TrimSpace(source)),
		trial:  hudTierTextLooksTrial(clean),
	}
	if hudTierTextLooksNonPaid(clean) {
		raw.explicitPaid = false
		raw.hasExplicitPaid = true
	}
	return raw
}

func hudExtractRawTier(acc agySwapAccount, snap *agySwapQuotaSnapshot, projCache map[string]any) hudRawTier {
	if snap != nil && snap.Tier != nil {
		switch v := snap.Tier.(type) {
		case map[string]any:
			if raw, ok := hudExtractRawTierFromMap(v, hudMapString(v, "source"), nil); ok {
				return raw
			}
		case string:
			if clean := strings.TrimSpace(v); !hudIsPlaceholderTierToken(clean) {
				return hudExtractRawTierFromString(clean, "")
			}
		}
	}
	if projCache != nil {
		if tier, ok := projCache["tier"].(map[string]any); ok {
			if raw, ok := hudExtractRawTierFromMap(tier, hudMapString(projCache, "tier_source"), projCache); ok {
				return raw
			}
		}
	}
	src := ""
	if strings.EqualFold(strings.TrimSpace(acc.TierSource), "manual") {
		src = "manual"
	}
	if label := strings.TrimSpace(firstNonEmpty(strings.TrimSpace(acc.Plan), strings.TrimSpace(hudAnyString(acc.Tier)))); !hudIsPlaceholderTierToken(label) {
		return hudExtractRawTierFromString(label, src)
	}
	if tier, ok := acc.Tier.(map[string]any); ok {
		if raw, ok := hudExtractRawTierFromMap(tier, firstNonEmpty(src, hudMapString(tier, "source")), nil); ok {
			return raw
		}
	}
	return hudRawTier{}
}

func hudResolveTierPaid(raw hudRawTier, cls hudTierClass, override string, snap *agySwapQuotaSnapshot) bool {
	if cls == hudTierFree || cls == hudTierUnknown {
		return false
	}
	if override == "paid" {
		return true
	}
	if override == "unpaid" {
		return false
	}
	if raw.trial {
		return false
	}
	if raw.source == "manual" || raw.source == "current" {
		return false
	}
	if raw.hasExplicitPaid && !raw.explicitPaid {
		return false
	}
	switch cls {
	case hudTierPro:
		if hudCatalogLooksRestricted(snap) {
			return false
		}
		var groups []agySwapQuotaGroup
		if snap != nil {
			groups = snap.Groups
		}
		if hudHasQuotaGroup(groups, "argon") || hudQuotaHasWindow(groups, "5h") {
			return true
		}
		if hudProQuotaLooksWeeklyOnly(groups) {
			return false
		}
		return raw.source == "paid" || (raw.hasExplicitPaid && raw.explicitPaid)
	case hudTierUltra, hudTierUltraLite:
		return !hudCatalogLooksRestricted(snap)
	default:
		return raw.source == "paid" || (raw.hasExplicitPaid && raw.explicitPaid)
	}
}

func formatHUDTierBadge(cls hudTierClass, paid, trial bool) string {
	switch cls {
	case hudTierUltra:
		if paid {
			return "ULTRA"
		}
		if trial {
			return "ULTRA·TRIAL"
		}
		return "ULTRA·FREE"
	case hudTierUltraLite:
		if paid {
			return "ULITE"
		}
		if trial {
			return "ULITE·TRIAL"
		}
		return "ULITE·FREE"
	case hudTierPro:
		if paid {
			return "PRO"
		}
		if trial {
			return "PRO·TRIAL"
		}
		return "PRO·FREE"
	case hudTierFree:
		return "FREE"
	default:
		return ""
	}
}

func resolveHUDAccountTier(acc agySwapAccount, snap *agySwapQuotaSnapshot, projCache map[string]any) string {
	raw := hudExtractRawTier(acc, snap, projCache)
	cls := hudTierClassFromText(raw.id, raw.name)
	override := hudAccountPaidOverride(acc.PaidOverride)
	paid := hudResolveTierPaid(raw, cls, override, snap)
	return formatHUDTierBadge(cls, paid, raw.trial)
}

func parseTierLabel(raw any) string {
	switch v := raw.(type) {
	case string:
		return normalizeTierText(v)
	case map[string]any:
		extracted, ok := hudExtractRawTierFromMap(v, hudMapString(v, "source"), nil)
		if !ok {
			return ""
		}
		cls := hudTierClassFromText(extracted.id, extracted.name)
		paid := cls != hudTierFree && cls != hudTierUnknown &&
			!extracted.trial &&
			extracted.source != "manual" && extracted.source != "current" &&
			(!extracted.hasExplicitPaid || extracted.explicitPaid)
		return formatHUDTierBadge(cls, paid, extracted.trial)
	default:
		return ""
	}
}

func normalizeTierText(s string) string {
	clean := strings.TrimSpace(s)
	if hudIsPlaceholderTierToken(clean) {
		return ""
	}
	cls := hudClassifyTierToken(clean)
	trial := hudTierTextLooksTrial(clean)
	nonPaid := hudTierTextLooksNonPaid(clean)
	paid := cls != hudTierFree && cls != hudTierUnknown && !trial && !nonPaid
	return formatHUDTierBadge(cls, paid, trial)
}

func hudAccountIsIneligible(acc agySwapAccount) bool {
	if strings.EqualFold(strings.TrimSpace(acc.TokenStatus), "reauth_required") {
		return true
	}
	if acc.Eligibility == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(acc.Eligibility.State)) {
	case "verify_required", "suspended":
		return true
	default:
		return false
	}
}

func hudIsPaidTier(tier string) bool {
	switch tier {
	case "ULTRA", "ULITE", "PRO":
		return true
	default:
		return false
	}
}

func hudTierRank(tier string) int {
	switch tier {
	case "ULTRA":
		return 0
	case "ULITE":
		return 1
	case "PRO":
		return 2
	case "ULTRA·FREE":
		return 3
	case "ULTRA·TRIAL":
		return 4
	case "ULITE·FREE":
		return 5
	case "ULITE·TRIAL":
		return 6
	case "PRO·FREE":
		return 7
	case "PRO·TRIAL":
		return 8
	case "FREE":
		return 9
	default:
		return 10
	}
}

func hudTierColor(tier string, p ThemePalette) rgb {
	switch tier {
	case "ULTRA", "ULITE":
		return p.Purple
	case "PRO":
		return p.Cyan
	default:
		if strings.Contains(tier, "TRIAL") || strings.Contains(tier, "FREE") {
			return p.Amber
		}
		return p.Cyan
	}
}
