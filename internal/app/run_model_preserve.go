package app

import "strings"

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

func resolveCatalogModelID(targetAcc Account, label string) string {
	if targetAcc == nil || strings.TrimSpace(label) == "" {
		return ""
	}
	catalog, _, ok := storedModelCatalog(targetAcc)
	if !ok {
		return ""
	}
	rawAvail := getSlice(catalog["available"])
	if len(rawAvail) == 0 {
		return ""
	}
	lower := strings.ToLower(strings.TrimSpace(label))
	for _, item := range rawAvail {
		if id, _ := item.(string); strings.EqualFold(id, lower) {
			return id
		}
	}
	tokens := modelLabelTokens(label)
	if len(tokens) == 0 {
		return ""
	}
	for _, item := range rawAvail {
		id, _ := item.(string)
		words := modelWords(id)
		if len(words) == 0 {
			continue
		}
		matched := true
		for _, tok := range tokens {
			found := false
			for _, w := range words {
				if w == tok {
					found = true
					break
				}
			}
			if !found {
				matched = false
				break
			}
		}
		if matched {
			return id
		}
	}
	return ""
}

func resolveTargetModelArg(activeLabel, activeSlug string, allowLabelKey bool, targetAcc Account) string {
	if slug := cleanModelSlug(activeSlug); slug != "" {
		if id := resolveCatalogModelID(targetAcc, slug); id != "" {
			return id
		}
		return slug
	}
	if id := resolveCatalogModelID(targetAcc, activeLabel); id != "" {
		return id
	}
	if slug := cleanModelSlug(activeLabel); slug != "" {
		return slug
	}
	if allowLabelKey {
		if key := quotaKey(activeLabel); validCatalogModelID(key) {
			return key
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
