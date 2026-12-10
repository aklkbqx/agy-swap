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
	return isGlogErrorOrFatalPrefix(trimmed) ||
		strings.Contains(trimmed, "errorreport.go") ||
		strings.Contains(trimmed, "agent executor error:") ||
		strings.Contains(trimmed, "pre-invocation hook:") ||
		strings.Contains(trimmed, "transport error (")
}

// isLogScannerErrorLine allows structured [IWEF]dddd glog log lines (including
// I-prefixed RESOURCE_EXHAUSTED entries) and real error-log markers while rejecting
// agy noise sources and unprefixed prose in historical log scans.
func isLogScannerErrorLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	if m := agyLogLinePattern.FindStringSubmatch(trimmed); m != nil {
		source := m[2]
		if agyNoiseSources[source] || agyExternalNoiseSources[source] {
			return false
		}
	}
	if strings.Contains(trimmed, "llm_monitor.go") ||
		strings.Contains(trimmed, "runner.go") ||
		strings.Contains(trimmed, "conversation_title.go") ||
		strings.Contains(trimmed, "Failed to poll ListExperiments") ||
		strings.Contains(trimmed, "Singleflight refresh failed") {
		return false
	}
	if len(trimmed) >= 6 &&
		(trimmed[0] == 'I' || trimmed[0] == 'W' || trimmed[0] == 'E' || trimmed[0] == 'F') &&
		trimmed[5] == ' ' &&
		trimmed[1] >= '0' && trimmed[1] <= '9' &&
		trimmed[2] >= '0' && trimmed[2] <= '9' &&
		trimmed[3] >= '0' && trimmed[3] <= '9' &&
		trimmed[4] >= '0' && trimmed[4] <= '9' {
		return true
	}
	return isRealAgyLogErrorLine(trimmed)
}

// inferExhaustedFamilyFromLine infers the affected quota family from an
// exhaustion line ("claude" for third-party, "argon" for Argon, "gemini" for
// individual/Gemini).
func inferExhaustedFamilyFromLine(line string) string {
	lower := strings.ToLower(line)
	if strings.Contains(lower, "third-party quota") || strings.Contains(lower, "3p quota") ||
		wordPresent(lower, "claude") || wordPresent(lower, "anthropic") ||
		wordPresent(lower, "opus") || wordPresent(lower, "sonnet") || wordPresent(lower, "haiku") ||
		wordPresent(lower, "gpt") || wordPresent(lower, "openai") {
		return "claude"
	}
	if wordPresent(lower, "argon") {
		return "argon"
	}
	if strings.Contains(lower, "individual quota") ||
		wordPresent(lower, "gemini") || wordPresent(lower, "neon") ||
		wordPresent(lower, "carbon") || wordPresent(lower, "hydrogen") || wordPresent(lower, "flash") {
		return "gemini"
	}
	return ""
}

// resolveEffectiveTriggerFamily combines a parsed error family with the active
// session family so generic "individual quota" banners do not clobber an active
// non-Gemini pool such as Argon.
func resolveEffectiveTriggerFamily(errFamily, rawText, curFamily string) string {
	errFam := strings.ToLower(strings.TrimSpace(errFamily))
	curFam := strings.ToLower(strings.TrimSpace(curFamily))
	if errFam == "" {
		return curFam
	}
	if errFam == "gemini" && curFam == "argon" {
		lower := strings.ToLower(rawText)
		if !wordPresent(lower, "gemini") && !wordPresent(lower, "neon") &&
			!wordPresent(lower, "carbon") && !wordPresent(lower, "hydrogen") && !wordPresent(lower, "flash") {
			return "argon"
		}
	}
	return errFam
}
