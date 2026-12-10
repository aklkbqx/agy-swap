package app

import (
	"slices"
	"strings"
)

func cleanModelSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if validCatalogModelID(s) {
		return s
	}
	return ""
}

func isModelChanged(firstLabel, curLabel, firstSlug, curSlug string) bool {
	if firstSlug != "" && curSlug != "" && !strings.EqualFold(firstSlug, curSlug) {
		return true
	}
	if firstLabel != "" && curLabel != "" && !strings.EqualFold(modelIdentity(firstLabel), modelIdentity(curLabel)) {
		return true
	}
	return false
}

func extractModelFlagValue(args []string) string {
	val := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-m" || arg == "--model":
			if i+1 < len(args) {
				i++
				if v := strings.TrimSpace(args[i]); v != "" {
					val = v
				}
			}
		case strings.HasPrefix(arg, "--model="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "--model=")); v != "" {
				val = v
			}
		case strings.HasPrefix(arg, "-m="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "-m=")); v != "" {
				val = v
			}
		}
	}
	return val
}

func withModelFlag(args []string, modelArg string) []string {
	modelArg = strings.TrimSpace(modelArg)
	if modelArg == "" {
		return append([]string(nil), args...)
	}
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			out = append(out, "--model", modelArg)
			return append(out, args[i:]...)
		case arg == "-m" || arg == "--model":
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(arg, "--model=") || strings.HasPrefix(arg, "-m="):
		default:
			out = append(out, arg)
		}
	}
	return append(out, "--model", modelArg)
}

func extractModelRoleFamilyEffort(words []string) (wantsOrch bool, family, effort string) {
	for _, w := range words {
		switch w {
		case "orchestrator":
			wantsOrch = true
		case "gemini", "claude", "gpt":
			if family == "" {
				family = w
			}
		case "xhigh", "high", "medium", "low":
			effort = w
		}
	}
	return wantsOrch, family, effort
}

func isCarbonBaseOrchestratorFallback(words, coreTokens []string) bool {
	if len(coreTokens) != 1 || coreTokens[0] != "carbon" || !slices.Contains(words, "orchestrator") {
		return false
	}
	for _, tok := range modelLabelTokens(strings.Join(words, " ")) {
		if tok != "pro" {
			return false
		}
	}
	return true
}

func scoreCatalogCandidate(words, labelWords []string) int {
	matched := 0
	for _, lw := range labelWords {
		if slices.Contains(words, lw) {
			matched++
		}
	}
	extra := 0
	for _, w := range words {
		if !slices.Contains(labelWords, w) {
			extra++
		}
	}
	return matched*10 - extra
}

func catalogHasOrchestratorIDs(avail, dis []any) bool {
	return catalogHasModel(avail, []string{"orchestrator"}) || catalogHasModel(dis, []string{"orchestrator"})
}

func resolveCatalogModelID(targetAcc Account, label string) string {
	if targetAcc == nil || strings.TrimSpace(label) == "" {
		return ""
	}
	catalog, _, ok := storedModelCatalog(targetAcc)
	if !ok {
		return ""
	}
	rawAvail := getSlice(catalog["available"])
	rawDis := getSlice(catalog["disabled"])
	return resolveCatalogModelFromIDs(rawAvail, label, catalogHasOrchestratorIDs(rawAvail, rawDis))
}

func resolveCatalogModelFromIDs(rawAvail []any, label string, catalogHasOrchestrator bool) string {
	if len(rawAvail) == 0 || strings.TrimSpace(label) == "" {
		return ""
	}
	lower := strings.ToLower(strings.TrimSpace(label))
	for _, item := range rawAvail {
		if id, _ := item.(string); strings.EqualFold(id, lower) {
			return id
		}
	}
	labelWords := modelWords(label)
	coreTokens := modelLabelTokens(label)
	if len(coreTokens) == 0 && len(labelWords) == 0 {
		return ""
	}
	wantsOrch, wantFamily, wantEffort := extractModelRoleFamilyEffort(labelWords)

	pickBest := func(allowCarbonOrchFallback, allowEffortlessBase, allowLegacyEffortlessOrch bool) string {
		bestID := ""
		bestScore := 0
		hasBest := false
		for _, item := range rawAvail {
			id, _ := item.(string)
			words := modelWords(id)
			if len(words) == 0 {
				continue
			}
			candOrch, _, candEffort := extractModelRoleFamilyEffort(words)
			if candOrch != wantsOrch {
				if !allowLegacyEffortlessOrch || !wantsOrch || candOrch || candEffort != "" || len(coreTokens) == 0 {
					continue
				}
			}
			if wantFamily != "" && !slices.Contains(words, wantFamily) {
				continue
			}
			if wantEffort != "" {
				if candEffort != "" {
					if candEffort != wantEffort {
						continue
					}
				} else if !allowEffortlessBase {
					continue
				}
			}
			if !catalogHasModel([]any{id}, coreTokens) {
				if !allowCarbonOrchFallback || !isCarbonBaseOrchestratorFallback(words, coreTokens) {
					continue
				}
			}
			sc := scoreCatalogCandidate(words, labelWords)
			if !hasBest || sc > bestScore || (sc == bestScore && (len(id) < len(bestID) || (len(id) == len(bestID) && id < bestID))) {
				bestID = id
				bestScore = sc
				hasBest = true
			}
		}
		return bestID
	}

	if id := pickBest(false, false, false); id != "" {
		return id
	}
	if wantsOrch {
		if id := pickBest(true, false, false); id != "" {
			return id
		}
	}
	if wantEffort != "" {
		if id := pickBest(false, true, false); id != "" {
			return id
		}
	}
	if wantsOrch && len(coreTokens) > 0 && !catalogHasOrchestrator {
		if id := pickBest(false, true, true); id != "" {
			return id
		}
	}
	return ""
}

func resolveTargetModelArg(activeLabel, activeSlug string, allowLabelKey bool, targetAcc Account) string {
	_, _, hasCatalog := storedModelCatalog(targetAcc)
	if slug := cleanModelSlug(activeSlug); slug != "" {
		if id := resolveCatalogModelID(targetAcc, slug); id != "" {
			return id
		}
		if !hasCatalog {
			return slug
		}
	}
	if id := resolveCatalogModelID(targetAcc, activeLabel); id != "" {
		return id
	}
	if !hasCatalog {
		if slug := cleanModelSlug(activeLabel); slug != "" {
			return slug
		}
		if allowLabelKey {
			if key := quotaKey(activeLabel); validCatalogModelID(key) {
				return key
			}
		}
	}
	return ""
}

func modelsRoughlyMatch(flagVal, candidate string) bool {
	flagVal = strings.ToLower(strings.TrimSpace(flagVal))
	candidate = strings.ToLower(strings.TrimSpace(candidate))
	if flagVal == "" || candidate == "" {
		return false
	}
	if flagVal == candidate || quotaKey(flagVal) == quotaKey(candidate) {
		return true
	}
	// Preserve generic family aliases like `--model gemini` when the active
	// session stayed within that same family and did not switch models.
	if len(modelLabelTokens(flagVal)) == 0 {
		if fam := modelFamily(flagVal); fam != "" && fam == modelFamily(candidate) {
			return true
		}
	}
	return false
}

// resolveCleanSummaryModelOverride determines whether a clean-summary relaunch
// should inject or update --model to preserve an interactive /model switch,
// without breaking explicit user --model flags when the user did not switch.
func resolveCleanSummaryModelOverride(
	origArgs []string,
	prevOverride string,
	activeLabel string,
	activeSlug string,
	activeChanged bool,
	targetAcc Account,
) string {
	origModel := extractModelFlagValue(origArgs)
	if origModel != "" {
		if activeChanged {
			candidate := resolveTargetModelArg(activeLabel, activeSlug, true, targetAcc)
			if candidate != "" && !modelsRoughlyMatch(origModel, candidate) {
				return candidate
			}
			return ""
		}
		if prevOverride != "" && !modelsRoughlyMatch(origModel, prevOverride) {
			return prevOverride
		}
		return ""
	}
	if activeChanged {
		if candidate := resolveTargetModelArg(activeLabel, activeSlug, true, targetAcc); candidate != "" {
			return candidate
		}
	}
	if candidate := resolveTargetModelArg(activeLabel, activeSlug, false, targetAcc); candidate != "" {
		return candidate
	}
	return prevOverride
}
