package app

import "strings"

func isTransientUpstreamLine(lower string) bool {
	for _, transient := range []string{"500 internal", "502 bad gateway", "503 service", "504 gateway", "no such host", "connection reset", "i/o timeout", "tls handshake"} {
		if strings.Contains(lower, transient) {
			return true
		}
	}
	return false
}

// isQuotaExhaustedOutputLine detects real quota exhaustion signals in `agy`
// stdout/stderr/stream-json output while ignoring transient 5xx or DNS errors.
func isQuotaExhaustedOutputLine(line string) bool {
	lower := strings.ToLower(strings.TrimSpace(line))
	if lower == "" || isTransientUpstreamLine(lower) {
		return false
	}
	for _, marker := range []string{
		"resource_exhausted",
		"resourceexhausted, http 429",
		"resourceexhausted",
		"model_capacity_exhausted",
		"capacity exhausted",
		"quota_exhausted",
		"individual quota reached",
		"third-party quota reached",
		"quota reached",
		"usage limit reached",
		"quota exceeded",
		"exceeded your current quota",
		"insufficient quota",
		"out of quota",
		"no quota remaining",
		"credits exhausted",
		"out of credits",
		"insufficient credits",
		"rate limit exceeded",
		"rate limit reached",
		"too many requests",
		"http 429",
		"(code 429)",
		"status 429",
		"exhausted your capacity",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func isGlogFatalPrefix(s string) bool {
	if len(s) < 6 || s[0] != 'F' || s[5] != ' ' {
		return false
	}
	for i := 1; i <= 4; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isRealAgyLogErrorLine filters out informational monitor/runner lines and
// harmless startup polling noise so only genuine error log entries trigger auto-swap.
func isRealAgyLogErrorLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	if strings.Contains(trimmed, "llm_monitor.go") ||
		strings.Contains(trimmed, "runner.go") ||
		strings.Contains(trimmed, "conversation_title.go") ||
		strings.Contains(trimmed, "Failed to poll ListExperiments") ||
		strings.Contains(trimmed, "Singleflight refresh failed") {
		return false
	}
	return strings.HasPrefix(trimmed, "E") ||
		isGlogFatalPrefix(trimmed) ||
		strings.Contains(trimmed, "errorreport.go") ||
		strings.Contains(trimmed, "agent executor error:") ||
		strings.Contains(trimmed, "pre-invocation hook:") ||
		strings.Contains(trimmed, "transport error (")
}

// inferExhaustedFamilyFromLine infers the affected quota family from an
// exhaustion line ("claude" for third-party, "gemini" for individual/Gemini).
func inferExhaustedFamilyFromLine(line string) string {
	lower := strings.ToLower(line)
	if strings.Contains(lower, "third-party quota") || strings.Contains(lower, "3p quota") ||
		strings.Contains(lower, "claude") || strings.Contains(lower, "anthropic") ||
		strings.Contains(lower, "gpt") || strings.Contains(lower, "openai") {
		return "claude"
	}
	if strings.Contains(lower, "individual quota") || strings.Contains(lower, "gemini") {
		return "gemini"
	}
	return ""
}
