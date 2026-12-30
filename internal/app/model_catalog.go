package app

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// modelCatalogTTL is how long a stored model catalog is trusted before the
// next quota refresh asks Google for the model list again. Entitlements change
// rarely, so most refreshes keep their single request.
const modelCatalogTTL = 6 * time.Hour

// maxCatalogModels caps each list so a malformed response cannot grow the store.
const maxCatalogModels = 96

const disabledModelSuffix = "-disabled"

var catalogModelIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)

// modelCatalogFromModels reads which models an account can use from the
// fetchAvailableModels response. Google lists a model the account is not
// entitled to with a "-disabled" suffix; it is stored under its base id. Only
// model ids are kept. A list with no valid ids gives nil.
func modelCatalogFromModels(list map[string]any, observed time.Time) map[string]any {
	available, disabled := map[string]bool{}, map[string]bool{}
	for rawID, rawEntry := range getMap(list["models"]) {
		id := strings.ToLower(strings.TrimSpace(rawID))
		entry := getMap(rawEntry)
		entryDisabled := false
		if entry != nil {
			for _, key := range []string{"disabled", "isDisabled", "is_disabled"} {
				if v, ok := entry[key].(bool); ok && v {
					entryDisabled = true
					break
				}
			}
		}
		if base, ok := strings.CutSuffix(id, disabledModelSuffix); ok {
			if validCatalogModelID(base) {
				disabled[base] = true
			}
			continue
		}
		if !validCatalogModelID(id) {
			continue
		}
		if entryDisabled {
			disabled[stripCatalogEffortSuffix(id)] = true
			continue
		}
		available[id] = true
	}
	for id := range available {
		delete(disabled, id) // listed both ways: the usable entry wins
		delete(disabled, stripCatalogEffortSuffix(id))
	}
	agentModels := collectStructuredAgentModelIDs(list)
	if len(available) == 0 && len(disabled) == 0 && len(agentModels) == 0 {
		return nil
	}
	out := map[string]any{
		"observed_at": isoTime(observed),
		"available":   sortedCatalogIDs(available),
		"disabled":    sortedCatalogIDs(disabled),
	}
	if len(agentModels) > 0 {
		out["agent_models"] = sortedCatalogIDs(agentModels)
	}
	return out
}

func stripCatalogEffortSuffix(id string) string {
	for _, suf := range []string{"-xhigh", "-high", "-medium", "-low"} {
		if base, ok := strings.CutSuffix(id, suf); ok && validCatalogModelID(base) {
			return base
		}
	}
	return id
}

func collectStructuredAgentModelIDs(list map[string]any) map[string]bool {
	ids := map[string]bool{}
	addID := func(raw any) {
		s, ok := raw.(string)
		if !ok {
			return
		}
		clean := strings.ToLower(strings.TrimSpace(s))
		clean = strings.TrimSuffix(clean, disabledModelSuffix)
		if validCatalogModelID(clean) {
			ids[clean] = true
		}
	}
	for _, rawGroup := range getSlice(list["groupedModels"]) {
		switch g := rawGroup.(type) {
		case string:
			addID(g)
		case map[string]any:
			for _, key := range []string{"modelId", "model_id", "id", "model"} {
				addID(g[key])
			}
			for _, sub := range getSlice(g["models"]) {
				addID(sub)
				if m := getMap(sub); m != nil {
					for _, key := range []string{"modelId", "model_id", "id", "model"} {
						addID(m[key])
					}
				}
			}
			for _, sub := range getSlice(g["modelIds"]) {
				addID(sub)
			}
		}
	}
	for _, rawSort := range getSlice(list["agentModelSorts"]) {
		sMap := getMap(rawSort)
		for _, rawGroup := range getSlice(sMap["groups"]) {
			gMap := getMap(rawGroup)
			for _, id := range getSlice(gMap["modelIds"]) {
				addID(id)
			}
			for _, id := range getSlice(gMap["model_ids"]) {
				addID(id)
			}
			for _, sub := range getSlice(gMap["models"]) {
				addID(sub)
				if m := getMap(sub); m != nil {
					for _, key := range []string{"modelId", "model_id", "id", "model"} {
						addID(m[key])
					}
				}
			}
		}
	}
	return ids
}

// normalizeModelCatalog validates a stored catalog. A catalog that fails is
// dropped rather than failing the quota snapshot that carries it.
func normalizeModelCatalog(raw any) (map[string]any, bool) {
	catalog := getMap(raw)
	if catalog == nil {
		return nil, false
	}
	observed, err := parseUTC(getString(catalog, "observed_at"))
	if err != nil {
		return nil, false
	}
	read := func(key string) map[string]bool {
		ids := map[string]bool{}
		for _, item := range getSlice(catalog[key]) {
			if id, ok := item.(string); ok && validCatalogModelID(id) {
				ids[id] = true
			}
		}
		return ids
	}
	available, disabled, agentModels := read("available"), read("disabled"), read("agent_models")
	for id := range available {
		delete(disabled, id)
	}
	if len(available) == 0 && len(disabled) == 0 && len(agentModels) == 0 {
		return nil, false
	}
	out := map[string]any{
		"observed_at": isoTime(observed),
		"available":   sortedCatalogIDs(available),
		"disabled":    sortedCatalogIDs(disabled),
	}
	if len(agentModels) > 0 {
		out["agent_models"] = sortedCatalogIDs(agentModels)
	}
	return out, true
}

// storedModelCatalog returns the catalog kept in an account's quota snapshot.
func storedModelCatalog(account Account) (map[string]any, time.Time, bool) {
	catalog, ok := normalizeModelCatalog(getMap(account["quota_snapshot"])["models"])
	if !ok {
		return nil, time.Time{}, false
	}
	observed, _ := parseUTC(getString(catalog, "observed_at"))
	return catalog, observed, true
}

// modelCatalogFresh reports whether the stored catalog can stand in for the
// model list at now.
func modelCatalogFresh(account Account, now time.Time) bool {
	_, observed, ok := storedModelCatalog(account)
	return ok && now.Sub(observed) < modelCatalogTTL
}

// withStoredModelCatalog copies the account's stored catalog into a snapshot
// built without the model list.
func withStoredModelCatalog(snapshot map[string]any, account Account) map[string]any {
	if tier := getMap(snapshot["tier"]); tier["aicode"] == true {
		prior := getMap(account["quota_snapshot"])
		if getString(getMap(prior["tier"]), "id") == getString(tier, "id") {
			if candidates, ok := normalizeModelCatalog(prior["quota_models"]); ok {
				snapshot["quota_models"] = candidates
			}
		}
		return snapshot
	}
	if catalog, _, ok := storedModelCatalog(account); ok {
		snapshot["models"] = catalog
	}
	return snapshot
}

func validCatalogModelID(id string) bool {
	return catalogModelIDPattern.MatchString(id)
}

func sortedCatalogIDs(ids map[string]bool) []any {
	keys := make([]string, 0, len(ids))
	for id := range ids {
		keys = append(keys, id)
	}
	slices.Sort(keys)
	if len(keys) > maxCatalogModels {
		keys = keys[:maxCatalogModels]
	}
	out := make([]any, len(keys))
	for i, id := range keys {
		out[i] = id
	}
	return out
}

// modelMatch says what an account's catalog knows about one model.
type modelMatch int

const (
	modelMatchUnknown   modelMatch = iota // no catalog, or the label names no model
	modelMatchAbsent                      // catalog known; no entry for the model
	modelMatchDisabled                    // listed, but the account is not entitled to it
	modelMatchAvailable                   // listed and usable
)

// Words in a session label that do not name a model: families, roles, effort
// levels and version numbers. What is left ("neon", "sonnet") names the model.
var genericModelLabelWords = map[string]bool{
	"gemini": true, "claude": true, "gpt": true, "orchestrator": true, "model": true,
	"high": true, "low": true, "medium": true, "xhigh": true, "thinking": true, "preview": true,
}

// modelLabelTokens returns the words of a session label ("Orchestrator
// (Neon)", "Gemini 4 Neon (XHigh)") that name the model.
func modelLabelTokens(label string) []string {
	var out []string
	for _, word := range modelWords(label) {
		if genericModelLabelWords[word] || strings.Trim(word, "0123456789") == "" {
			continue
		}
		out = append(out, word)
	}
	return out
}

func modelWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
}

// catalogHasModel reports whether one of ids carries every model word.
func catalogHasModel(ids []any, tokens []string) bool {
	for _, item := range ids {
		id, _ := item.(string)
		words := modelWords(id)
		if len(words) > 0 && !slices.ContainsFunc(tokens, func(tok string) bool { return !slices.Contains(words, tok) }) {
			return true
		}
	}
	return false
}

// accountModelMatch looks the model named by a session label up in the
// account's stored catalog using unified role, family, codename, and effort matching.
func accountModelMatch(account Account, label string) modelMatch {
	labelWords := modelWords(label)
	tokens := modelLabelTokens(label)
	wantsOrch, _, _ := extractModelRoleFamilyEffort(labelWords)
	if len(labelWords) == 0 || (!wantsOrch && len(tokens) == 0) {
		return modelMatchUnknown
	}
	catalog, _, ok := storedModelCatalog(account)
	if !ok {
		return modelMatchUnknown
	}
	rawAvail := getSlice(catalog["available"])
	rawDis := getSlice(catalog["disabled"])
	lower := strings.ToLower(strings.TrimSpace(label))
	for _, item := range rawAvail {
		if id, _ := item.(string); id != "" && strings.EqualFold(id, lower) {
			return modelMatchAvailable
		}
	}
	if resolveCatalogModelFromIDs(rawAvail, label, catalogHasOrchestratorIDs(rawAvail, rawDis)) != "" {
		return modelMatchAvailable
	}
	for _, item := range rawDis {
		if id, _ := item.(string); id != "" && strings.EqualFold(id, lower) {
			return modelMatchDisabled
		}
	}
	if len(tokens) > 0 && catalogHasModel(rawDis, tokens) {
		return modelMatchDisabled
	}
	if wantsOrch && len(tokens) == 0 && catalogHasModel(rawDis, []string{"orchestrator"}) {
		return modelMatchDisabled
	}
	return modelMatchAbsent
}

// accountModelSupport reports whether the account can run the model named by
// a session label. known is false when there is nothing to judge by; callers
// must not exclude an account on an unknown answer.
func accountModelSupport(account Account, label string) (supported, known bool) {
	switch accountModelMatch(account, label) {
	case modelMatchAvailable:
		return true, true
	case modelMatchDisabled, modelMatchAbsent:
		return false, true
	}
	return false, false
}

func modelCatalogFamilyKey(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	id = strings.TrimSuffix(id, "-thinking")
	return stripCatalogEffortSuffix(id)
}

func modelPriorityScore(id string) int {
	lower := strings.ToLower(strings.TrimSpace(id))
	score := 0
	switch {
	case strings.Contains(lower, "gemini-4-neon"):
		score = 950
	case strings.Contains(lower, "gemini-4-argon"):
		score = 940
	case strings.Contains(lower, "gemini-4-carbon"):
		score = 930
	case strings.Contains(lower, "gemini-4-hydrogen"):
		score = 920
	case strings.HasPrefix(lower, "gemini-4-"):
		score = 900
	case strings.Contains(lower, "pro-orchestrator"):
		score = 880
	case strings.Contains(lower, "claude-opus-5"):
		score = 860
	case strings.Contains(lower, "claude-sonnet-5"):
		score = 840
	case strings.Contains(lower, "claude-opus-4"):
		score = 820
	case strings.Contains(lower, "claude-sonnet-4"):
		score = 800
	case strings.Contains(lower, "claude-"):
		score = 760
	case strings.Contains(lower, "gpt"):
		score = 740
	case strings.HasPrefix(lower, "gemini-3-") && !strings.Contains(lower, "flash"):
		score = 650
	case strings.HasPrefix(lower, "gemini-3-flash"):
		score = 500
	case strings.HasPrefix(lower, "gemini-2.5-") && !strings.Contains(lower, "flash"):
		score = 450
	case strings.HasPrefix(lower, "gemini-2.5-flash"):
		score = 350
	default:
		score = 400
	}
	switch {
	case strings.Contains(lower, "-high"):
		score += 8
	case strings.Contains(lower, "-xhigh"):
		score += 7
	case strings.Contains(lower, "-medium"):
		score += 5
	case strings.Contains(lower, "-low"):
		score += 2
	}
	if isSecondaryModelVariant(lower) {
		score -= 200
	}
	return score
}

func rankModelIDsByPreference(ids []string) {
	slices.SortStableFunc(ids, func(a, b string) int {
		sa, sb := modelPriorityScore(a), modelPriorityScore(b)
		if sa != sb {
			if sa > sb {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
}

func catalogSliceStrings(raw []any) []string {
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if id, ok := item.(string); ok && validCatalogModelID(id) {
			out = append(out, id)
		}
	}
	return out
}

func deduplicateCatalogFamilyIDs(ranked []string) []string {
	if len(ranked) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(ranked))
	out := make([]string, 0, len(ranked))
	for _, id := range ranked {
		key := modelCatalogFamilyKey(id)
		if key == "" {
			key = id
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, id)
	}
	return out
}

// accountAvailableModels returns up to limit ranked, family-deduplicated
// available model ids from the account's stored catalog.
func accountAvailableModels(account Account, limit int) []string {
	catalog, _, ok := storedModelCatalog(account)
	if !ok {
		return nil
	}
	raw := catalogSliceStrings(getSlice(catalog["available"]))
	if len(raw) == 0 {
		return nil
	}
	rankModelIDsByPreference(raw)
	out := deduplicateCatalogFamilyIDs(raw)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func accountDisabledModels(account Account) []string {
	catalog, _, ok := storedModelCatalog(account)
	if !ok {
		return nil
	}
	return catalogSliceStrings(getSlice(catalog["disabled"]))
}

func isThirdPartyModelID(id string) bool {
	fam := modelFamily(id)
	return fam == "claude" || fam == "gpt"
}

func accountExcludesThirdParty(account Account) bool {
	if account == nil {
		return false
	}
	groups := quotaGroups(account)
	if len(groups) == 0 || hasQuotaGroup(groups, poolThirdParty) {
		return false
	}
	for _, id := range accountDisabledModels(account) {
		if isThirdPartyModelID(id) {
			return true
		}
	}
	info := resolveAccountTier(account)
	return info.Class == tierClassFree || (!info.Paid && info.Trial)
}

func accountDisabledModelsByScope(account Account) (gemDisabled, thirdPartyDisabled []string) {
	seenGem, seen3P := map[string]bool{}, map[string]bool{}
	for _, id := range accountDisabledModels(account) {
		short := shortCatalogModelName(id)
		if isThirdPartyModelID(id) {
			if !seen3P[short] {
				seen3P[short] = true
				thirdPartyDisabled = append(thirdPartyDisabled, short)
			}
			continue
		}
		if !seenGem[short] {
			seenGem[short] = true
			gemDisabled = append(gemDisabled, short)
		}
	}
	return gemDisabled, thirdPartyDisabled
}

func shortPositiveModelLabel(id string) string {
	lower := strings.ToLower(strings.TrimSpace(id))
	switch {
	case strings.Contains(lower, "hydrogen"):
		return "Hydrogen"
	case strings.Contains(lower, "carbon"):
		return "Carbon"
	case strings.Contains(lower, "neon"):
		return "Neon"
	case strings.Contains(lower, "argon"):
		return "Argon"
	case strings.Contains(lower, "3-flash"):
		return "3-flash"
	case strings.Contains(lower, "flash"):
		if trimmed, ok := strings.CutPrefix(lower, "gemini-"); ok && trimmed != "" {
			return trimmed
		}
		return shortCatalogModelName(id)
	default:
		return shortCatalogModelName(id)
	}
}

func accountGeminiPositiveNote(account Account) string {
	gemDis, _ := accountDisabledModelsByScope(account)
	if len(gemDis) == 0 {
		return ""
	}
	var usableTier4, usableFlash []string
	seen := map[string]bool{}
	for _, id := range accountAvailableModels(account, 0) {
		if isThirdPartyModelID(id) || isSecondaryModelVariant(id) {
			continue
		}
		label := shortPositiveModelLabel(id)
		if seen[label] {
			continue
		}
		seen[label] = true
		if strings.HasPrefix(strings.ToLower(id), "gemini-4-") {
			usableTier4 = append(usableTier4, label)
		} else {
			usableFlash = append(usableFlash, label)
		}
	}
	usable := usableTier4
	if len(usable) == 0 {
		usable = usableFlash
	}
	disHint := strings.Join(gemDis[:minInt(len(gemDis), 3)], ", ")
	if len(gemDis) > 3 {
		disHint += fmt.Sprintf(" +%d", len(gemDis)-3)
	}
	if len(usable) > 0 {
		lead := strings.Join(usable[:minInt(len(usable), 2)], "/")
		if len(usable) == 1 {
			return fmt.Sprintf("models: %s only (no %s)", lead, disHint)
		}
		return fmt.Sprintf("models: %s (no %s)", lead, disHint)
	}
	return "no " + disHint
}

func accountThirdPartyExcludedNote(account Account) string {
	_, tpDis := accountDisabledModelsByScope(account)
	if len(tpDis) == 0 {
		return ""
	}
	limit := minInt(len(tpDis), 4)
	note := "no " + strings.Join(tpDis[:limit], ", ")
	if extra := len(tpDis) - limit; extra > 0 {
		note += fmt.Sprintf(" +%d", extra)
	}
	return note
}

func accountPositiveModelSummary(account Account) string {
	if note := accountGeminiPositiveNote(account); note != "" {
		return note
	}
	_, tpDis := accountDisabledModelsByScope(account)
	if len(tpDis) > 0 && !accountExcludesThirdParty(account) {
		return accountThirdPartyExcludedNote(account)
	}
	return ""
}

// modelNamedInCatalogs reports whether any stored catalog lists the model,
// usable or not. When none does, the label does not match Google's model ids
// and "absent" says nothing about entitlement.
func modelNamedInCatalogs(accounts *Accounts, label string) bool {
	if accounts == nil || len(modelLabelTokens(label)) == 0 {
		return false
	}
	for _, email := range accounts.Order {
		switch accountModelMatch(accounts.ByEmail[email], label) {
		case modelMatchAvailable, modelMatchDisabled:
			return true
		}
	}
	return false
}
