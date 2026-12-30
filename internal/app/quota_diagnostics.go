package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// describeQuotaGroup names a group's fields and bucket fields, never values, so
// a missing model group can be traced to the shape of Google's answer.
func describeQuotaGroup(group map[string]any) string {
	buckets := getSlice(group["buckets"])
	line := fmt.Sprintf("group %q: %d buckets, fields: %s", cleanText(getString(group, "displayName")), len(buckets), sortedKeys(group))
	fields := map[string]any{}
	for _, raw := range buckets {
		for key := range getMap(raw) {
			fields[key] = true
		}
	}
	if len(fields) > 0 {
		line += "; bucket fields: " + sortedKeys(fields)
	}
	return line
}

// shapeOf names the fields of a JSON value, never its values, to the given depth.
func shapeOf(value any, depth int) string {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			safeKey := cleanText(key)
			child := ""
			if depth > 0 {
				child = shapeOf(typed[key], depth-1)
			}
			if child != "" {
				parts = append(parts, safeKey+":"+child)
			} else {
				parts = append(parts, safeKey)
			}
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case []any:
		if len(typed) == 0 || depth <= 0 {
			return fmt.Sprintf("[%d]", len(typed))
		}
		return fmt.Sprintf("[%d]", len(typed)) + shapeOf(typed[0], depth-1)
	}
	return ""
}

func sortedKeys(values map[string]any) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, cleanText(key))
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

// describeModelList asks for the model list and writes only its field names,
// to see where Google reports quota that the summary does not carry.
func (q *QuotaService) describeModelList(models map[string]any, err error) {
	if err != nil {
		fmt.Fprintf(q.diagnostics, "quota: fetchAvailableModels failed: %v\n", err)
		return
	}
	shape := shapeOf(models, 1)
	fmt.Fprintf(q.diagnostics, "quota: fetchAvailableModels fields: %s\n", shape)
	if lines := modelQuotaLines(models); len(lines) > 0 {
		fmt.Fprint(q.diagnostics, "quota: models\n  "+strings.Join(lines, "\n  ")+"\n")
	}
}

func oauthClientKind(clientID string) string {
	switch clientID {
	case "":
		return "none"
	case wifOAuthClientID:
		return "wif"
	case gcpOAuthClientID:
		return "gcp"
	case defaultOAuthClientID:
		return "default"
	default:
		return "other"
	}
}

func safeAuthMethodLabel(authMethod string) string {
	switch strings.ToLower(strings.TrimSpace(authMethod)) {
	case "":
		return "none"
	case "consumer":
		return "consumer"
	case "gcp":
		return "gcp"
	case "wif":
		return "wif"
	case "oauth":
		return "oauth"
	default:
		return "other"
	}
}

func (q *QuotaService) describeRequestContext(authMethod string, unified bool, clientKind string) {
	host := "(unparsed)"
	if u, err := url.Parse(q.http.cloudEndpointFor(authMethod)); err == nil && u.Hostname() != "" {
		host = cleanText(u.Hostname())
	}
	fmt.Fprintf(q.diagnostics, "quota: request authMethod=%s unified=%v oauthClient=%s endpointHost=%s\n", safeAuthMethodLabel(authMethod), unified, cleanText(clientKind), host)
}

// describeLoadCodeAssist writes the shape of Google's answer, its reason codes
// and the hosts of any links: never a token, email, project or full link.
func (q *QuotaService) describeLoadCodeAssist(info map[string]any, err error) {
	var cloud *cloudError
	if errors.As(err, &cloud) {
		var body map[string]any
		_ = json.Unmarshal(cloud.Body, &body)
		lines := []string{fmt.Sprintf("loadCodeAssist HTTP %d body fields: %s", cloud.Status, shapeOf(body, 3))}
		for _, raw := range getSlice(getMap(body["error"])["details"]) {
			detail := getMap(raw)
			lines = append(lines, "reason: "+cleanText(getString(detail, "reason")))
			lines = append(lines, linkHosts(getMap(detail["metadata"]))...)
		}
		fmt.Fprint(q.diagnostics, "quota: "+strings.Join(lines, "\n  ")+"\n")
		return
	}
	if err != nil {
		fmt.Fprintf(q.diagnostics, "quota: loadCodeAssist failed: %v\n", err)
		return
	}
	lines := []string{"loadCodeAssist fields: " + shapeOf(info, 2)}
	for _, raw := range getSlice(info["ineligibleTiers"]) {
		tier := getMap(raw)
		tierID := cleanText(getString(tier, "tierId"))
		reason := cleanText(getString(tier, "reasonCode"))
		if tierID != "" {
			lines = append(lines, "ineligible tier id="+tierID+" reason: "+reason)
		} else {
			lines = append(lines, "ineligible tier reason: "+reason)
		}
		lines = append(lines, linkHosts(tier)...)
	}
	fmt.Fprint(q.diagnostics, "quota: "+strings.Join(lines, "\n  ")+"\n")
}

// linkHosts names each link field with its host only.
func linkHosts(fields map[string]any) []string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		lower := strings.ToLower(key)
		if strings.HasSuffix(lower, "url") || strings.HasSuffix(lower, "uri") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		host := "(unparsed)"
		if u, err := url.Parse(getString(fields, key)); err == nil && u.Hostname() != "" {
			host = cleanText(u.Hostname())
		}
		lines = append(lines, cleanText(key)+" host "+host)
	}
	return lines
}

func quotaInfoSummary(info map[string]any) string {
	parts := make([]string, 0, len(info))
	for _, key := range strings.Split(sortedKeys(info), ", ") {
		if number, ok := getFloat(info[key]); ok {
			parts = append(parts, fmt.Sprintf("%s=%.4g", key, number))
		} else if text, ok := info[key].(string); ok {
			parts = append(parts, key+"="+cleanText(text))
		} else {
			parts = append(parts, fmt.Sprintf("%s=(%T)", key, info[key]))
		}
	}
	return strings.Join(parts, ", ")
}

// modelQuotaLines lists each model that carries quotaInfo (field names only)
// and how the model groups are made up.
func modelQuotaLines(models map[string]any) []string {
	lines := make([]string, 0)
	byID := getMap(models["models"])
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if info := getMap(getMap(byID[id])["quotaInfo"]); info != nil {
			// Quota percentages and reset times are what `list` prints; no identity here.
			lines = append(lines, fmt.Sprintf("model %s: quotaInfo %s", cleanText(id), quotaInfoSummary(info)))
		}
	}
	for _, rawSort := range getSlice(models["agentModelSorts"]) {
		sorted := getMap(rawSort)
		for index, rawGroup := range getSlice(sorted["groups"]) {
			members := make([]string, 0)
			for _, id := range getSlice(getMap(rawGroup)["modelIds"]) {
				if text, ok := id.(string); ok {
					members = append(members, cleanText(text))
				}
			}
			lines = append(lines, fmt.Sprintf("model group %q %d: %s", cleanText(getString(sorted, "displayName")), index+1, strings.Join(members, ", ")))
		}
	}
	return lines
}
