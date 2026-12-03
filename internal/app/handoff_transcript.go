package app

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

func unquoteJSONStringIfNeeded(s string) string {
	s = strings.TrimSpace(s)
	for range 2 {
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			unquoted, err := strconv.Unquote(s)
			if err != nil {
				break
			}
			s = strings.TrimSpace(unquoted)
		} else {
			break
		}
	}
	return s
}

func toCleanWorkspacePath(raw, cwd, resolvedCwd string) (string, bool) {
	p := unquoteJSONStringIfNeeded(raw)
	if p == "" {
		return "", false
	}
	if isScratchArtifactPath(p) {
		return "", false
	}
	cleaned := filepath.Clean(p)
	for _, base := range []string{cwd, resolvedCwd} {
		if base == "" {
			continue
		}
		if rel, err := filepath.Rel(base, cleaned); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel), true
		}
	}
	return filepath.ToSlash(cleaned), true
}

func parseToolCallArgs(call map[string]any) map[string]any {
	if call == nil {
		return nil
	}
	for _, k := range []string{"arguments", "args"} {
		raw, ok := call[k]
		if !ok || raw == nil {
			continue
		}
		if m := getMap(raw); m != nil {
			return m
		}
		if s, ok := raw.(string); ok {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			var decoded map[string]any
			if json.Unmarshal([]byte(s), &decoded) == nil && decoded != nil {
				return decoded
			}
		}
	}
	return call
}

func extractToolCallID(m map[string]any) string {
	if m == nil {
		return ""
	}
	return strings.TrimSpace(firstNonEmptyText(m["tool_call_id"], m["call_id"], m["toolCallId"], m["callId"], m["id"]))
}

func extractPositiveIntArg(args map[string]any, keys ...string) int {
	for _, k := range keys {
		raw, ok := args[k]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case float64:
			if v > 0 {
				return int(v)
			}
		case int:
			if v > 0 {
				return v
			}
		case int64:
			if v > 0 {
				return int(v)
			}
		case string:
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func collectEntryToolCalls(entry map[string]any) []map[string]any {
	var calls []map[string]any
	if name := strings.TrimSpace(firstNonEmptyText(entry["name"], entry["tool"], entry["tool_name"])); name != "" {
		calls = append(calls, entry)
	}
	for _, key := range []string{"tool_calls", "toolCalls", "calls"} {
		for _, item := range getSlice(entry[key]) {
			if m := getMap(item); m != nil {
				calls = append(calls, m)
			}
		}
	}
	return calls
}

func parseStepsSlice(raw any) []handoffStep {
	if raw == nil {
		return nil
	}
	var items []any
	switch typed := raw.(type) {
	case []any:
		items = typed
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return nil
		}
		_ = json.Unmarshal([]byte(trimmed), &items)
	}
	steps := make([]handoffStep, 0, len(items))
	for _, item := range items {
		m := getMap(item)
		if m == nil {
			continue
		}
		title := strings.TrimSpace(getString(m, "title"))
		if title == "" {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(getString(m, "status")))
		if status == "" {
			status = "pending"
		}
		steps = append(steps, handoffStep{Title: title, Status: status})
	}
	return steps
}

// SanitizeTranscriptEntry recursively strips internal reasoning/thinking blocks,
// cryptographic signatures, step indices, and prompt cache keys from a decoded
// transcript JSON entry (including nested maps and slices such as parts[]). It
// returns false when the entire entry must be dropped (nil, SYSTEM_MESSAGE, or
// ERROR_MESSAGE).
func SanitizeTranscriptEntry(entry map[string]any) bool {
	if entry == nil {
		return false
	}
	kind := strings.ToUpper(strings.TrimSpace(getString(entry, "type")))
	if kind == "SYSTEM_MESSAGE" || kind == "ERROR_MESSAGE" {
		return false
	}
	sanitizeTranscriptMap(entry)
	return true
}

func isStrippedTranscriptKey(key string) bool {
	switch lowerASCII(strings.TrimSpace(key)) {
	case "thinking",
		"thought",
		"redacted_thinking",
		"reasoning",
		"thoughtsignature",
		"thought_signature",
		"signature",
		"step_index",
		"prompt_cache_key":
		return true
	default:
		return false
	}
}

func isHiddenReasoningBlock(m map[string]any) bool {
	if m == nil {
		return false
	}
	switch lowerASCII(strings.TrimSpace(getString(m, "type"))) {
	case "thinking", "thought", "redacted_thinking", "reasoning":
		return true
	}
	for _, flagKey := range []string{"thought", "thinking", "redacted_thinking", "reasoning"} {
		if b, ok := m[flagKey].(bool); ok && b {
			return true
		}
	}
	return false
}

func sanitizeTranscriptMap(m map[string]any) {
	for k, v := range m {
		if isStrippedTranscriptKey(k) {
			delete(m, k)
			continue
		}
		switch typed := v.(type) {
		case map[string]any:
			if isHiddenReasoningBlock(typed) {
				delete(m, k)
				continue
			}
			sanitizeTranscriptMap(typed)
		case []any:
			m[k] = sanitizeTranscriptSlice(typed)
		}
	}
}

func sanitizeTranscriptSlice(items []any) []any {
	out := make([]any, 0, len(items))
	for _, elem := range items {
		switch typed := elem.(type) {
		case map[string]any:
			if isHiddenReasoningBlock(typed) {
				continue
			}
			sanitizeTranscriptMap(typed)
			out = append(out, typed)
		case []any:
			out = append(out, sanitizeTranscriptSlice(typed))
		default:
			out = append(out, elem)
		}
	}
	return out
}

func extractTranscriptText(entry map[string]any, fields ...string) string {
	for _, field := range fields {
		raw, ok := entry[field]
		if !ok || raw == nil {
			continue
		}
		switch typed := raw.(type) {
		case string:
			if trimmed := strings.TrimSpace(typed); trimmed != "" {
				return trimmed
			}
		case map[string]any:
			if isHiddenReasoningBlock(typed) {
				continue
			}
			if s := extractTranscriptText(typed, "text", "content", "parts", "summary", "message", "response", "user_response"); s != "" {
				return s
			}
		case []any:
			var parts []string
			for _, elem := range typed {
				switch e := elem.(type) {
				case string:
					if s := strings.TrimSpace(e); s != "" {
						parts = append(parts, s)
					}
				case map[string]any:
					// Explicitly skip thinking/thought/redacted_thinking/reasoning blocks so internal scratchpads never leak.
					if isHiddenReasoningBlock(e) {
						continue
					}
					if s := extractTranscriptText(e, "text", "content", "parts"); s != "" {
						parts = append(parts, s)
					}
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
	}
	return ""
}

func readTranscriptLine(r *bufio.Reader, maxLen int) (string, error) {
	var b strings.Builder
	tooLong := false
	for {
		frag, err := r.ReadSlice('\n')
		if !tooLong {
			if b.Len()+len(frag) > maxLen {
				tooLong = true
				b.Reset()
			} else {
				b.Write(frag)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err == nil {
			if tooLong {
				return "", nil
			}
			return b.String(), nil
		}
		if errors.Is(err, io.EOF) {
			if tooLong {
				return "", io.EOF
			}
			return b.String(), io.EOF
		}
		return "", err
	}
}

func parseUserInputWithUploads(raw string) (string, []string) {
	var uploads []string
	seen := map[string]bool{}
	for _, m := range handoffAdditionalMetaRE.FindAllStringSubmatch(raw, -1) {
		for _, pathMatch := range handoffUploadedPathRE.FindAllString(m[1], -1) {
			cleaned := filepath.Clean(strings.TrimSpace(pathMatch))
			if cleaned != "" && !seen[cleaned] {
				seen[cleaned] = true
				uploads = append(uploads, cleaned)
			}
		}
	}
	if len(uploads) == 0 {
		for _, pathMatch := range handoffUploadedPathRE.FindAllString(raw, -1) {
			cleaned := filepath.Clean(strings.TrimSpace(pathMatch))
			if cleaned != "" && !seen[cleaned] {
				seen[cleaned] = true
				uploads = append(uploads, cleaned)
			}
		}
	}

	cleaned := raw
	if reqMatch := handoffUserRequestRE.FindStringSubmatch(raw); len(reqMatch) == 2 {
		cleaned = strings.TrimSpace(reqMatch[1])
	} else {
		cleaned = handoffAdditionalMetaRE.ReplaceAllString(cleaned, "")
		cleaned = strings.TrimSpace(cleaned)
	}
	if cleaned == "" {
		cleaned = strings.TrimSpace(raw)
	}
	return cleaned, uploads
}

func firstRawText(values ...any) string {
	for _, v := range values {
		if s, ok := v.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}
