package app

import (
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
	for rawID := range getMap(list["models"]) {
		id := strings.ToLower(strings.TrimSpace(rawID))
		if base, ok := strings.CutSuffix(id, disabledModelSuffix); ok {
			if validCatalogModelID(base) {
				disabled[base] = true
			}
			continue
		}
		if validCatalogModelID(id) {
			available[id] = true
		}
	}
	for id := range available {
		delete(disabled, id) // listed both ways: the usable entry wins
	}
	if len(available) == 0 && len(disabled) == 0 {
		return nil
	}
	return map[string]any{
		"observed_at": isoTime(observed),
		"available":   sortedCatalogIDs(available),
		"disabled":    sortedCatalogIDs(disabled),
	}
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
	available, disabled := read("available"), read("disabled")
	for id := range available {
		delete(disabled, id)
	}
	if len(available) == 0 && len(disabled) == 0 {
		return nil, false
	}
	return map[string]any{
		"observed_at": isoTime(observed),
		"available":   sortedCatalogIDs(available),
		"disabled":    sortedCatalogIDs(disabled),
	}, true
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
// account's stored catalog.
func accountModelMatch(account Account, label string) modelMatch {
	tokens := modelLabelTokens(label)
	if len(tokens) == 0 {
		return modelMatchUnknown
	}
	catalog, _, ok := storedModelCatalog(account)
	if !ok {
		return modelMatchUnknown
	}
	switch {
	case catalogHasModel(getSlice(catalog["available"]), tokens):
		return modelMatchAvailable
	case catalogHasModel(getSlice(catalog["disabled"]), tokens):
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

// accountAvailableModels returns up to limit available model ids from the
// account's stored catalog for display in model-compatibility prompts.
func accountAvailableModels(account Account, limit int) []string {
	catalog, _, ok := storedModelCatalog(account)
	if !ok {
		return nil
	}
	raw := getSlice(catalog["available"])
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if id, ok := item.(string); ok && id != "" {
			out = append(out, id)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out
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
