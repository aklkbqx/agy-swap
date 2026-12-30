package app

import (
	"sort"
	"strings"
	"time"
)

type accountTierClass uint8

const (
	tierClassUnknown accountTierClass = iota
	tierClassFree
	tierClassOther
	tierClassPro
	tierClassUltraLite
	tierClassUltra
)

type accountTierInfo struct {
	ID              string
	Name            string
	Class           accountTierClass
	Paid            bool
	Trial           bool
	Unified         bool
	UnifiedFallback bool
	Source          string // "paid", "current", "hub", "fallback", "manual", ""
	Override        string // "", "paid", "unpaid"
}

type rawAccountTier struct {
	aicode          bool
	id              string
	name            string
	source          string
	explicitPaid    bool
	hasExplicitPaid bool
	trial           bool
	unified         bool
	legacyFallback  bool
}

func isPlaceholderTierToken(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "t", "unknown":
		return true
	default:
		return false
	}
}

func isPlaceholderTier(id, name string) bool {
	return isPlaceholderTierToken(id) && isPlaceholderTierToken(name)
}

func classifyTierToken(raw string) accountTierClass {
	s := strings.ToLower(strings.TrimSpace(raw))
	if isPlaceholderTierToken(s) {
		return tierClassUnknown
	}
	if s == "free-tier" || s == "g1-plus-tier" || strings.Contains(s, "starter quota") {
		return tierClassFree
	}
	switch {
	case strings.Contains(s, "ultra") && strings.Contains(s, "lite"):
		return tierClassUltraLite
	case strings.Contains(s, "ultra"):
		return tierClassUltra
	case strings.Contains(s, "pro"):
		return tierClassPro
	case strings.Contains(s, "free"):
		return tierClassFree
	default:
		return tierClassOther
	}
}

func tierClassFromText(id, name string) accountTierClass {
	if cls := classifyTierToken(id); cls != tierClassUnknown {
		return cls
	}
	return classifyTierToken(name)
}

func isFreeTierID(id string) bool {
	return tierClassFromText(id, "") == tierClassFree
}

func accountPaidOverride(account Account) string {
	if account == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(getString(account, "paid_override"))) {
	case "paid":
		return "paid"
	case "unpaid":
		return "unpaid"
	default:
		return ""
	}
}

func tierMapExplicitPaid(tier map[string]any) (bool, bool) {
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

func tierTextLooksTrial(s string) bool {
	return wordPresent(strings.ToLower(strings.TrimSpace(s)), "trial")
}

func tierMapIsTrial(tier map[string]any) bool {
	if tier == nil {
		return false
	}
	for _, key := range []string{"trial", "isTrial", "is_trial"} {
		if v, exists := tier[key].(bool); exists && v {
			return true
		}
	}
	for _, key := range []string{"name", "description", "upgradeSubscriptionText", "upgrade_subscription_text", "badge", "label"} {
		if tierTextLooksTrial(getString(tier, key)) {
			return true
		}
	}
	return false
}

func quotaHasWindow(groups []any, window string) bool {
	for _, rawGroup := range groups {
		for _, rawBucket := range getSlice(getMap(rawGroup)["buckets"]) {
			if getString(getMap(rawBucket), "window") == window {
				return true
			}
		}
	}
	return false
}

// proQuotaLooksWeeklyOnly identifies Pro accounts that only receive a shared
// weekly bucket without Argon or a 5-hour limit. Exhausted 0% weekly buckets
// are excluded because Google hides disabled 5-hour buckets at 0% weekly.
func proQuotaLooksWeeklyOnly(groups []any) bool {
	if len(groups) == 0 || hasQuotaGroup(groups, poolArgon) || quotaHasWindow(groups, "5h") {
		return false
	}
	for _, rawGroup := range groups {
		for _, rawBucket := range getSlice(getMap(rawGroup)["buckets"]) {
			bucket := getMap(rawBucket)
			if getString(bucket, "window") != "weekly" {
				continue
			}
			if frac, ok := getFloat(bucket["remaining_fraction"]); ok && frac > 0 {
				return true
			}
		}
	}
	return false
}

func resolveCodeAssistTier(info, onboardedTier map[string]any) (map[string]any, string, bool) {
	if paidMap := getMap(info["paidTier"]); paidMap != nil && cleanText(getString(paidMap, "id")) != "" {
		paid := !isFreeTierID(getString(paidMap, "id"))
		if tierMapIsTrial(paidMap) {
			paid = false
		} else if explicit, ok := tierMapExplicitPaid(paidMap); ok {
			paid = paid && explicit
		}
		return paidMap, "paid", paid
	}
	if cur := getMap(info["currentTier"]); cur != nil && cleanText(getString(cur, "id")) != "" {
		return cur, "current", false
	}
	if onboardedTier != nil {
		return onboardedTier, "current", false
	}
	return nil, "", false
}

func extractRawAccountTier(account Account) rawAccountTier {
	cached := getMap(account["cloud_project_cache"])
	cachedUnified, _ := cached["unified"].(bool)
	cachedProject := strings.TrimSpace(getString(cached, "project_id"))
	if snap := getMap(account["quota_snapshot"]); snap != nil {
		if tier := getMap(snap["tier"]); tier != nil {
			id, name := cleanText(getString(tier, "id")), cleanText(getString(tier, "name"))
			if !isPlaceholderTier(id, name) {
				explicit, hasExplicit := tierMapExplicitPaid(tier)
				source := cleanText(getString(tier, "source"))
				tierUnified, _ := tier["unified"].(bool)
				unified := tierUnified || cachedUnified
				legacyFallback := unified && cachedProject == "" && source == "current" && strings.EqualFold(id, "standard-tier") && strings.EqualFold(name, "Antigravity")
				return rawAccountTier{
					id:              id,
					name:            firstString(name, tierNames[id]),
					source:          source,
					explicitPaid:    explicit,
					hasExplicitPaid: hasExplicit,
					trial:           tierMapIsTrial(tier),
					unified:         unified,
					aicode:          tier["aicode"] == true,
					legacyFallback:  legacyFallback,
				}
			}
		}
	}
	if cached != nil {
		if tier := getMap(cached["tier"]); tier != nil {
			id, name := cleanText(getString(tier, "id")), cleanText(getString(tier, "name"))
			if !isPlaceholderTier(id, name) {
				explicit, hasExplicit := tierMapExplicitPaid(cached)
				if !hasExplicit {
					explicit, hasExplicit = tierMapExplicitPaid(tier)
				}
				source := cleanText(getString(cached, "tier_source"))
				legacyFallback := cachedUnified && cachedProject == "" && source == "current" && strings.EqualFold(id, "standard-tier") && strings.EqualFold(name, "Antigravity")
				return rawAccountTier{
					id:              id,
					name:            firstString(name, tierNames[id]),
					source:          source,
					explicitPaid:    explicit,
					hasExplicitPaid: hasExplicit,
					trial:           tierMapIsTrial(tier) || tierMapIsTrial(cached),
					unified:         cachedUnified,
					aicode:          cached["aicode"] == true,
					legacyFallback:  legacyFallback,
				}
			}
		}
	}
	label := cleanText(firstString(account["plan"], getString(account, "tier")))
	if getString(account, "tier_source") == "manual" && label != "" {
		return rawAccountTier{name: label, source: "manual", trial: tierTextLooksTrial(label)}
	}
	if label != "" {
		return rawAccountTier{name: label, trial: tierTextLooksTrial(label)}
	}
	return rawAccountTier{}
}

func resolveTierPaid(account Account, raw rawAccountTier, cls accountTierClass, override string) bool {
	if cls == tierClassFree || cls == tierClassUnknown {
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
	if raw.source == "manual" || raw.source == "current" || raw.source == "fallback" {
		return false
	}
	if raw.hasExplicitPaid && !raw.explicitPaid {
		return false
	}
	switch cls {
	case tierClassPro:
		// A verified license survives usage-only updates that omit the 5h window.
		if raw.aicode && raw.hasExplicitPaid && raw.explicitPaid {
			return true
		}
		if catalogLooksRestricted(account) {
			return false
		}
		groups := quotaGroups(account)
		if hasQuotaGroup(groups, poolArgon) || quotaHasWindow(groups, "5h") {
			return true
		}
		if proQuotaLooksWeeklyOnly(groups) {
			return false
		}
		return raw.source == "paid" || (raw.hasExplicitPaid && raw.explicitPaid)
	case tierClassUltra, tierClassUltraLite:
		return !catalogLooksRestricted(account)
	default:
		return raw.source == "paid" || (raw.hasExplicitPaid && raw.explicitPaid)
	}
}

func resolveAccountTier(account Account) accountTierInfo {
	if account == nil {
		return accountTierInfo{Class: tierClassUnknown}
	}
	raw := extractRawAccountTier(account)
	cls := tierClassFromText(raw.id, raw.name)
	override := accountPaidOverride(account)
	paid := resolveTierPaid(account, raw, cls, override)
	unifiedFallback := raw.unified && !paid && !raw.trial && override == "" && (raw.source == "fallback" || raw.legacyFallback)
	return accountTierInfo{
		ID:              raw.id,
		Name:            raw.name,
		Class:           cls,
		Paid:            paid,
		Trial:           raw.trial,
		Unified:         raw.unified,
		UnifiedFallback: unifiedFallback,
		Source:          raw.source,
		Override:        override,
	}
}

func accountTierSortRank(account Account) int {
	info := resolveAccountTier(account)
	switch info.Class {
	case tierClassUltra:
		if info.Paid {
			return 12
		}
		return pick2(info.Trial, 7, 8)
	case tierClassUltraLite:
		if info.Paid {
			return 11
		}
		return pick2(info.Trial, 5, 6)
	case tierClassPro:
		if info.Paid {
			return 10
		}
		return pick2(info.Trial, 3, 4)
	case tierClassOther:
		return pick2(info.Paid, 9, 2)
	case tierClassFree:
		return 1
	default:
		return 0
	}
}

func accountAutoSwapTierRank(account Account) int {
	info := resolveAccountTier(account)
	switch info.Class {
	case tierClassUltra:
		return pick2(info.Paid, 6, 2)
	case tierClassUltraLite:
		return pick2(info.Paid, 5, 2)
	case tierClassPro:
		if info.Paid {
			return 4
		}
		return pick2(info.Trial, 0, 1)
	case tierClassOther:
		return pick2(info.Paid, 3, 1)
	default:
		return 0
	}
}

type accountSortKey struct {
	tierRank       int
	readinessRank  int
	hasShared      bool
	minShared      float64
	geminiFrac     float64
	thirdPartyFrac float64
}

func accountReadinessRank(account Account, pools []poolView) int {
	if _, ineligible := accountEligibility(account); ineligible {
		return 0
	}
	switch accountStatusFor(pools, false) {
	case statusReady:
		return 6
	case statusLow:
		return 5
	case statusGeminiOnly:
		return 4
	case statusClaudeGPTOnly:
		return 3
	case statusPending:
		return 2
	case statusLimited:
		return 1
	default:
		return 0
	}
}

func accountSortKeyFor(account Account) accountSortKey {
	pools := poolViews(account, time.Time{})
	var hasShared bool
	var minShared, geminiFrac, thirdPartyFrac float64
	for _, pool := range pools {
		switch pool.id {
		case poolGemini:
			geminiFrac = pool.limiting.fraction
		case poolThirdParty:
			thirdPartyFrac = pool.limiting.fraction
		default:
			continue
		}
		if !hasShared || pool.limiting.fraction < minShared {
			minShared = pool.limiting.fraction
			hasShared = true
		}
	}
	return accountSortKey{
		tierRank:       accountTierSortRank(account),
		readinessRank:  accountReadinessRank(account, pools),
		hasShared:      hasShared,
		minShared:      minShared,
		geminiFrac:     geminiFrac,
		thirdPartyFrac: thirdPartyFrac,
	}
}

func accountSortKeyBetter(a, b accountSortKey) bool {
	if a.tierRank != b.tierRank {
		return a.tierRank > b.tierRank
	}
	if a.readinessRank != b.readinessRank {
		return a.readinessRank > b.readinessRank
	}
	if a.hasShared != b.hasShared {
		return a.hasShared
	}
	if a.minShared != b.minShared {
		return a.minShared > b.minShared
	}
	if a.geminiFrac != b.geminiFrac {
		return a.geminiFrac > b.geminiFrac
	}
	return a.thirdPartyFrac > b.thirdPartyFrac
}

func orderedAccountEmails(accounts *Accounts) []string {
	if accounts == nil || len(accounts.Order) == 0 {
		return nil
	}
	ordered := append([]string(nil), accounts.Order...)
	keys := make(map[string]accountSortKey, len(ordered))
	for _, email := range ordered {
		keys[email] = accountSortKeyFor(accounts.ByEmail[email])
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return accountSortKeyBetter(keys[ordered[i]], keys[ordered[j]])
	})
	return ordered
}

func accountTierBadgeForWidth(account Account, width int) string {
	info := resolveAccountTier(account)
	switch info.Class {
	case tierClassUltra:
		if info.Paid {
			return "Ultra"
		}
		if info.Trial {
			return trialCompactLabel("Ult", width)
		}
		return unpaidCompactLabel("Ult", width)
	case tierClassUltraLite:
		if info.Paid {
			return "ULite"
		}
		if info.Trial {
			return trialCompactLabel("ULt", width)
		}
		return unpaidCompactLabel("ULt", width)
	case tierClassPro:
		if info.Paid {
			return "Pro"
		}
		if info.Trial {
			return trialCompactLabel("Pro", width)
		}
		return unpaidCompactLabel("Pro", width)
	case tierClassFree:
		return "Free"
	case tierClassOther:
		label := firstString(info.Name, info.ID)
		if !info.Paid && width >= 8 && len([]rune(label))+2 <= width {
			if info.UnifiedFallback {
				return label + "·u"
			}
			return label + "·f"
		}
		return truncateVisible(label, maxInt(1, width), palette{})
	default:
		return "—"
	}
}

func unpaidCompactLabel(prefix string, width int) string {
	if width >= 8 {
		return prefix + "·free"
	}
	return prefix + "·f"
}

func trialCompactLabel(prefix string, width int) string {
	switch {
	case width >= 9:
		return prefix + "·trial"
	case width >= 6:
		return prefix + "·tr"
	default:
		return prefix + "·t"
	}
}

func accountTierFullLabel(account Account) string {
	info := resolveAccountTier(account)
	switch info.Class {
	case tierClassUnknown:
		return "—"
	case tierClassFree:
		return "Free"
	default:
		base := firstString(info.Name, accountTierBadgeForWidth(account, 9))
		if !info.Paid {
			if info.Trial {
				if tierTextLooksTrial(base) {
					return base
				}
				return base + " · Trial"
			}
			if info.UnifiedFallback {
				return base + " (unified)"
			}
			return base + " (non-paid)"
		}
		return base
	}
}

// cyclePaidOverride toggles manual paid/non-paid status in the TUI between an
// explicit opposite override and automatic detection.
func cyclePaidOverride(account Account) (string, string, bool) {
	info := resolveAccountTier(account)
	email := getString(account, "email")
	if info.Class == tierClassFree || info.Class == tierClassUnknown {
		return "", "Tier is synced from Google (" + firstString(info.Name, "Free") + ")", false
	}
	if info.Override != "" {
		raw := extractRawAccountTier(account)
		autoPaid := resolveTierPaid(account, raw, info.Class, "")
		label := "non-paid"
		if autoPaid {
			label = "paid"
		}
		return "", "Reset " + email + " paid status to auto (" + label + ")", true
	}
	if info.Paid {
		return "unpaid", "Marked " + email + " as non-paid (override)", true
	}
	return "paid", "Marked " + email + " as paid (override)", true
}

type accountTierGroup struct {
	Key      string
	TUILabel string
	CLILabel string
	Paid     bool
}

type accountGroupSection struct {
	Group  accountTierGroup
	Emails []string
}

// accountTierGroupFor maps each account to the same 10 paid-aware buckets used by
// accountTierSortRank so ordered sections remain contiguous with unique headers.
func accountTierGroupFor(account Account) accountTierGroup {
	info := resolveAccountTier(account)
	switch info.Class {
	case tierClassUltra:
		if info.Paid {
			return accountTierGroup{Key: "ultra-paid", TUILabel: "ULTRA", CLILabel: "Google AI Ultra", Paid: true}
		}
		if info.Trial {
			return accountTierGroup{Key: "ultra-trial", TUILabel: "ULTRA · TRIAL", CLILabel: "Google AI Ultra (trial)"}
		}
		return accountTierGroup{Key: "ultra-unpaid", TUILabel: "ULTRA · NON-PAID", CLILabel: "Google AI Ultra (non-paid)"}
	case tierClassUltraLite:
		if info.Paid {
			return accountTierGroup{Key: "ultra-lite-paid", TUILabel: "ULTRA LITE", CLILabel: "Google AI Ultra Lite", Paid: true}
		}
		if info.Trial {
			return accountTierGroup{Key: "ultra-lite-trial", TUILabel: "ULTRA LITE · TRIAL", CLILabel: "Google AI Ultra Lite (trial)"}
		}
		return accountTierGroup{Key: "ultra-lite-unpaid", TUILabel: "ULTRA LITE · NON-PAID", CLILabel: "Google AI Ultra Lite (non-paid)"}
	case tierClassPro:
		if info.Paid {
			return accountTierGroup{Key: "pro-paid", TUILabel: "PRO", CLILabel: "Google AI Pro", Paid: true}
		}
		if info.Trial {
			return accountTierGroup{Key: "pro-trial", TUILabel: "PRO · TRIAL", CLILabel: "Google AI Pro (trial)"}
		}
		return accountTierGroup{Key: "pro-unpaid", TUILabel: "PRO · NON-PAID", CLILabel: "Google AI Pro (non-paid)"}
	case tierClassOther:
		if info.Paid {
			return accountTierGroup{Key: "other-paid", TUILabel: "PAID PLAN", CLILabel: "Paid Plan", Paid: true}
		}
		if info.UnifiedFallback {
			return accountTierGroup{Key: "other-unified", TUILabel: "UNIFIED", CLILabel: "Unified (tier unverified)"}
		}
		return accountTierGroup{Key: "other-unpaid", TUILabel: "OTHER · NON-PAID", CLILabel: "Other (non-paid)"}
	case tierClassFree:
		return accountTierGroup{Key: "free", TUILabel: "FREE", CLILabel: "Free"}
	default:
		return accountTierGroup{Key: "unknown", TUILabel: "UNKNOWN", CLILabel: "Other / Unknown"}
	}
}

func groupAccountEmailsByTier(accounts *Accounts, emails []string) []accountGroupSection {
	if len(emails) == 0 {
		return nil
	}
	sections := make([]accountGroupSection, 0, len(emails))
	for _, email := range emails {
		var account Account
		if accounts != nil {
			account = accounts.ByEmail[email]
		}
		group := accountTierGroupFor(account)
		if n := len(sections); n > 0 && sections[n-1].Group.Key == group.Key {
			sections[n-1].Emails = append(sections[n-1].Emails, email)
			continue
		}
		sections = append(sections, accountGroupSection{Group: group, Emails: []string{email}})
	}
	return sections
}

func shouldShowTierGroupHeaders(sections []accountGroupSection) bool {
	if len(sections) >= 2 {
		return true
	}
	return len(sections) == 1 && sections[0].Group.Key != "unknown"
}

// catalogLooksRestricted reports whether the account's stored model catalog
// turns off Gemini models, as Free accounts do. Google can label an account
// Ultra while serving it the Free catalog; ranking it as paid Ultra makes
// auto-swap pick it first and then fail on models it cannot run. Quota is no
// substitute: Google omits unused and paused windows, so a genuine Ultra can
// show the same weekly-only Gemini bucket as a Free account.
func catalogLooksRestricted(account Account) bool {
	catalog, _, ok := storedModelCatalog(account)
	if !ok {
		return false
	}
	for _, id := range getSlice(catalog["disabled"]) {
		if name, _ := id.(string); strings.HasPrefix(name, "gemini-") {
			return true
		}
	}
	return false
}
