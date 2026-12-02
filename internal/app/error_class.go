package app

import (
	"regexp"
	"strings"
	"time"
)

// agyErrorClass names why an agy session stopped working, so the supervisor
// can decide between retrying the same account, switching, or stopping.
type agyErrorClass string

const (
	agyErrClassNone             agyErrorClass = ""
	agyErrClassQuota            agyErrorClass = "quota"             // family quota spent until a reset
	agyErrClassRateLimit        agyErrorClass = "rate_limit"        // short capacity window or server capacity
	agyErrClassTransient        agyErrorClass = "transient"         // 5xx, network, TLS during generation
	agyErrClassAuth             agyErrorClass = "auth"              // token expired or not signed in
	agyErrClassModelUnavailable agyErrorClass = "model_unavailable" // model missing from this account's catalog
	agyErrClassPermission       agyErrorClass = "permission"        // 403 permission denied
	agyErrClassVerify           agyErrorClass = "verify_required"   // account verification required (fail-closed halt)
	agyErrClassTOS              agyErrorClass = "tos"               // account disabled for terms of service
	agyErrClassNotProvisioned   agyErrorClass = "not_provisioned"   // account has no Code Assist project yet
	agyErrClassBadRequest       agyErrorClass = "bad_request"       // request itself is wrong; no account fixes it
	agyErrClassUnknown          agyErrorClass = "unknown"           // executor failed for a reason not listed here
	agyErrClassProactive        agyErrorClass = "proactive"         // supervisor compacted on low quota and moves on before the limit
	agyErrClassAuthMismatch     agyErrorClass = "auth_mismatch"     // child authenticated as a different account than expected
)

// agyErrorAction is the recovery the class calls for.
type agyErrorAction string

const (
	agyErrActionNone               agyErrorAction = ""
	agyErrActionRetrySame          agyErrorAction = "retry_same"           // backoff on the same account, switch after repeated failures
	agyErrActionBackoffThenSwitch  agyErrorAction = "backoff_then_switch"  // short wait, then another account
	agyErrActionRefreshThenSwitch  agyErrorAction = "refresh_then_switch"  // refresh credentials once, else switch
	agyErrActionSwitch             agyErrorAction = "switch"               // another account now
	agyErrActionSwitchModelCapable agyErrorAction = "switch_model_capable" // another account whose catalog has the model
	agyErrActionOnboardThenSwitch  agyErrorAction = "onboard_then_switch"  // provision once, else switch
	agyErrActionRetryThenSwitch    agyErrorAction = "retry_then_switch"    // retry once; switch if it repeats
	agyErrActionHalt               agyErrorAction = "halt"                 // stop auto-swap, the owner must act
)

// agyErrorInfo is the classification of one agy output or log line.
type agyErrorInfo struct {
	Class   agyErrorClass
	Action  agyErrorAction
	Family  string        // quota family for quota and rate-limit classes
	Model   string        // model key named by the error, when there is one
	ResetIn time.Duration // parsed "Resets in <dur>" when present on quota/rate-limit lines
}

var agyErrorActions = map[agyErrorClass]agyErrorAction{
	agyErrClassQuota:            agyErrActionSwitch,
	agyErrClassRateLimit:        agyErrActionBackoffThenSwitch,
	agyErrClassTransient:        agyErrActionRetrySame,
	agyErrClassAuth:             agyErrActionRefreshThenSwitch,
	agyErrClassModelUnavailable: agyErrActionSwitchModelCapable,
	agyErrClassPermission:       agyErrActionSwitch,
	agyErrClassVerify:           agyErrActionHalt,
	agyErrClassTOS:              agyErrActionHalt,
	agyErrClassNotProvisioned:   agyErrActionOnboardThenSwitch,
	agyErrClassUnknown:          agyErrActionRetryThenSwitch,
	agyErrClassProactive:        agyErrActionSwitch,
	agyErrClassAuthMismatch:     agyErrActionHalt,
}

// canSwap reports whether another account can recover from this class.
// A terms-of-service halt and a malformed request are not fixed by switching.
func (c agyErrorClass) canSwap() bool {
	switch agyErrorActions[c] {
	case agyErrActionNone, agyErrActionHalt:
		return false
	}
	return true
}

var (
	agyLogLinePattern              = regexp.MustCompile(`^([IWEF])\d{4} [0-9:.]+\s+\d+\s+([A-Za-z0-9_.\-]+\.go):\d+\]\s*(.*)$`)
	agyModelKeyPattern             = regexp.MustCompile(`(?i)unknown model key\s+([A-Za-z0-9_.\-]+)`)
	agyModelIDPattern              = regexp.MustCompile(`\bMODEL_[A-Z0-9_]+\b`)
	agyConversationNotFoundPattern = regexp.MustCompile(`conversation\b.{0,80}\bnot found`)
)

// Log sources whose errors never mean the account stopped working: monitors,
// tools with their own quota, MCP connectors, telemetry and local state.
var agyNoiseSources = map[string]bool{
	"llm_monitor.go":        true,
	"runner.go":             true,
	"rules.go":              true,
	"launchsteps.go":        true,
	"provider.go":           true,
	"repo.go":               true,
	"store_client.go":       true,
	"telemetry.go":          true,
	"client.go":             true,
	"search_web.go":         true,
	"connector.go":          true,
	"cascade_manager.go":    true,
	"server.go":             true,
	"server_oauth.go":       true,
	"error_parsing.go":      true,
	"conversation_title.go": true,
}

// Background work that fails on its own schedule; the session keeps going.
var agyBackgroundPrefixes = []string{
	"failed to poll ",
	"singleflight refresh failed",
	"failed to ensure trajectory",
	"loadtrajectory",
	"failed to get load code assist response",
	"post \"",
	"get \"",
	"conversation title generation",
}

var agyExecutorMarkers = []string{
	"agent executor error:",
	"generating and executing:",
	"failed to construct executor",
	"unknown model key",
	"transport error (",
}

// classifyAgyErrorLine maps one line of agy output or of its log file to an
// error class and the recovery that class calls for. Lines that do not say
// the account stopped working come back as agyErrClassNone.
func classifyAgyErrorLine(line string) agyErrorInfo {
	msg := strings.TrimSpace(line)
	if msg == "" {
		return agyErrorInfo{}
	}
	if m := agyLogLinePattern.FindStringSubmatch(msg); m != nil {
		if (m[1] != "E" && m[1] != "F") || agyNoiseSources[m[2]] {
			return agyErrorInfo{}
		}
		msg = m[3]
	}
	lower := strings.ToLower(msg)
	if hasAnyPrefix(lower, agyBackgroundPrefixes) {
		return agyErrorInfo{}
	}
	class := classifyAgyErrorMessage(lower)
	if class == agyErrClassNone {
		return agyErrorInfo{}
	}
	info := agyErrorInfo{Class: class, Action: agyErrorActions[class]}
	switch class {
	case agyErrClassQuota, agyErrClassRateLimit:
		info.Family = inferExhaustedFamilyFromLine(msg)
		info.ResetIn = parseResetsInDuration(msg)
	case agyErrClassModelUnavailable:
		info.Model = agyErrorModelKey(msg)
	}
	return info
}

// parseResetsInDuration extracts the first positive "Resets in <dur>" duration
// from text using the shared log regex and parseDuration helper.
func parseResetsInDuration(text string) time.Duration {
	m := resetsInPattern.FindStringSubmatch(text)
	if len(m) < 2 {
		return 0
	}
	dur, ok := parseDuration(m[1])
	if !ok || dur <= 0 {
		return 0
	}
	return dur
}

// parseLastResetsInDuration extracts the most recent positive "Resets in <dur>"
// duration from a multi-line buffer such as PTY screen scrollback.
func parseLastResetsInDuration(text string) time.Duration {
	matches := resetsInPattern.FindAllStringSubmatch(text, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		if len(matches[i]) < 2 {
			continue
		}
		if dur, ok := parseDuration(matches[i][1]); ok && dur > 0 {
			return dur
		}
	}
	return 0
}

func classifyAgyErrorMessage(lower string) agyErrorClass {
	executor := containsAny(lower, agyExecutorMarkers)
	switch {
	case containsAny(lower, []string{"tos_violation", "terms of service", "violating the terms", "account has been suspended", "account suspended"}):
		return agyErrClassTOS
	case containsAny(lower, []string{"unknown model key", "model not found", "model_not_found", "model is not available", "model is disabled"}):
		return agyErrClassModelUnavailable
	case containsAny(lower, []string{"individual quota reached", "third-party quota reached", "quota_exhausted", "quota exceeded"}),
		strings.Contains(lower, "resource_exhausted") && strings.Contains(lower, "resets in"):
		return agyErrClassQuota
	case containsAny(lower, []string{"exhausted your capacity", "model_capacity_exhausted", "rate limit exceeded", "resource_exhausted", "resourceexhausted"}):
		return agyErrClassRateLimit
	case containsAny(lower, []string{"http 401", "unauthenticated", "invalid_grant", "token expired", "expired=true", "invalid authentication credentials"}),
		// Every session logs "not logged in" at startup before token storage
		// loads; only the executor saying so means the account is signed out.
		executor && strings.Contains(lower, "not logged into antigravity"):
		return agyErrClassAuth
	case containsAny(lower, []string{"not been onboarded", "not onboarded", "not been provisioned", "failed_precondition", "failedprecondition"}):
		return agyErrClassNotProvisioned
	case containsAny(lower, []string{"validation_required", "validationrequired", "verify your account", "account verification required"}):
		return agyErrClassVerify
	case containsAny(lower, []string{"permission_denied", "permissiondenied", "http 403", "does not have permission"}):
		return agyErrClassPermission
	case containsAny(lower, []string{"invalid_argument", "invalidargument", "http 400"}):
		return agyErrClassBadRequest
	}
	// The user stopping a turn (Esc) cancels the executor; nothing is wrong.
	if !executor || containsAny(lower, []string{"context canceled", "operation was canceled"}) {
		return agyErrClassNone
	}
	if isTransientUpstreamLine(lower) || containsAny(lower, []string{
		"context deadline exceeded", "deadline_exceeded", "(unavailable", "http 500", "http 502", "http 503", "http 504",
		"failed to verify certificate", "unexpected eof",
	}) {
		return agyErrClassTransient
	}
	return agyErrClassUnknown
}

func agyErrorModelKey(msg string) string {
	if m := agyModelKeyPattern.FindStringSubmatch(msg); m != nil {
		return strings.TrimRight(m[1], ":.")
	}
	return agyModelIDPattern.FindString(msg)
}

func containsAny(s string, markers []string) bool {
	for _, marker := range markers {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// parseAgyErrorLogBody strips an error/fatal glog prefix and returns the message
// body plus source file. Non-error glog lines (I/W) return ok=false.
func parseAgyErrorLogBody(line string) (body, source string, ok bool) {
	msg := strings.TrimSpace(line)
	if msg == "" {
		return "", "", false
	}
	if m := agyLogLinePattern.FindStringSubmatch(msg); m != nil {
		if m[1] != "E" && m[1] != "F" {
			return "", m[2], false
		}
		return m[3], m[2], true
	}
	return msg, "", true
}

// isPostResumeFatalLine reports whether line indicates a pre-first-turn failure
// after launching with --resume (bad_request / 400 INVALID_ARGUMENT, trajectory
// load failure, missing conversation, model_unavailable, or permission_denied)
// that should trigger the 1-shot clean-summary fallback ladder. Fail-closed
// account halts (TOS_VIOLATION, VALIDATION_REQUIRED) always return false.
func isPostResumeFatalLine(line string) bool {
	body, source, ok := parseAgyErrorLogBody(line)
	if !ok {
		return false
	}
	lower := strings.ToLower(body)
	// Never mask fail-closed account halts as clean-fallback triggers.
	if cls := classifyAgyErrorMessage(lower); cls == agyErrClassTOS || cls == agyErrClassVerify {
		return false
	}
	isTrajectoryErr := strings.Contains(lower, "loadtrajectory") ||
		strings.Contains(lower, "failed to ensure trajectory") ||
		strings.Contains(lower, "failed to load trajectory") ||
		agyConversationNotFoundPattern.MatchString(lower)
	if source != "" && agyNoiseSources[source] {
		if !isTrajectoryErr || (source != "cascade_manager.go" && source != "server.go" && source != "store_client.go") {
			return false
		}
	}
	if isTrajectoryErr {
		return true
	}
	switch classifyAgyErrorLine(line).Class {
	case agyErrClassBadRequest, agyErrClassModelUnavailable, agyErrClassPermission:
		return true
	}
	return false
}
