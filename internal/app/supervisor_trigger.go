package app

import (
	"strings"
	"sync"
	"time"
)

// supervisorTriggerForLine decides whether one line of the agy log file should
// stop the session for recovery. ended is false when the agent keeps retrying
// on its own; such lines only count once they repeat (retriedErrorGate).
// authReady is false until token storage has loaded: every session logs auth
// errors at startup before that.
func supervisorTriggerForLine(line string, authReady bool) (agyErrorInfo, bool) {
	if !isRealAgyLogErrorLine(line) {
		return agyErrorInfo{}, false
	}
	return supervisorTrigger(line, authReady)
}

// supervisorTriggerForOutput is supervisorTriggerForLine for piped output,
// which is not glog-formatted. Quoted/markdown model prose is filtered out so
// assistant text does not false-trigger a reactive swap in -p mode.
func supervisorTriggerForOutput(line string) (agyErrorInfo, bool) {
	if strings.Contains(line, "llm_monitor.go") || strings.Contains(line, "runner.go") {
		return agyErrorInfo{}, false
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return agyErrorInfo{}, false
	}
	if strings.HasPrefix(trimmed, ">") || strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.Contains(trimmed, "`") {
		return agyErrorInfo{}, false
	}
	lower := strings.ToLower(trimmed)
	isStructured := isGlogErrorOrFatalPrefix(trimmed) ||
		strings.HasPrefix(trimmed, "⚠") ||
		strings.HasPrefix(lower, "error:") ||
		strings.HasPrefix(lower, "fatal:") ||
		strings.HasPrefix(lower, "invalid_grant") ||
		strings.HasPrefix(lower, "individual quota reached") ||
		strings.HasPrefix(lower, "third-party quota reached") ||
		strings.HasPrefix(lower, "3p quota reached") ||
		strings.HasPrefix(lower, "quota reached") ||
		strings.HasPrefix(lower, "resource_exhausted") ||
		(strings.HasPrefix(trimmed, "{") && (strings.Contains(lower, `"type":"error"`) || strings.Contains(lower, `"status":"resource_exhausted"`) || strings.Contains(lower, `"status":"unauthenticated"`))) ||
		strings.Contains(lower, "transport error (") ||
		strings.Contains(lower, "agent executor error:") ||
		strings.Contains(lower, "failed to construct executor:") ||
		strings.Contains(lower, "errorreport.go")
	if !isStructured {
		return agyErrorInfo{}, false
	}
	return supervisorTrigger(line, true)
}

func isTurnErrorClass(info agyErrorInfo, authReady bool) bool {
	if info.Class == agyErrClassNone || info.Class == agyErrClassBadRequest {
		return false
	}
	if info.Class == agyErrClassAuth && !authReady {
		return false
	}
	return true
}

func isRealAgyTurnErrorLine(line string, authReady bool) bool {
	if !isRealAgyLogErrorLine(line) {
		return false
	}
	return isTurnErrorClass(classifyAgyErrorLine(line), authReady)
}

func isRealAgyTurnErrorOutput(line string) bool {
	if strings.Contains(line, "llm_monitor.go") || strings.Contains(line, "runner.go") {
		return false
	}
	return isTurnErrorClass(classifyAgyErrorLine(line), true)
}

func supervisorTrigger(line string, authReady bool) (agyErrorInfo, bool) {
	if strings.Contains(strings.ToLower(line), "pre-invocation hook:") {
		return agyErrorInfo{}, false
	}
	info := classifyAgyErrorLine(line)
	if !isTurnErrorClass(info, authReady) {
		return agyErrorInfo{}, false
	}
	switch info.Class {
	case agyErrClassTOS, agyErrClassVerify:
		return agyErrorInfo{}, false
	case agyErrClassRateLimit, agyErrClassTransient, agyErrClassUnknown:
		// Retried errors route through retriedErrorGate before triggering recovery (rate_limit promotes to quota after 3 hits).
		return info, false
	}
	if !info.Class.canSwap() {
		return agyErrorInfo{}, false
	}
	return info, true
}

func isGlogErrorOrFatalPrefix(s string) bool {
	if len(s) < 6 || (s[0] != 'E' && s[0] != 'F') || s[5] != ' ' {
		return false
	}
	for i := 1; i <= 4; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// supervisorFatalHaltForLine reports fail-closed account halts (TOS_VIOLATION
// and VALIDATION_REQUIRED / verify_required) from a child agy log line so the
// supervisor can persist CircuitOpen / verify_required and stop auto-swap
// instead of cascading onto another account.
//
// All glog E/F lines from core backend and executor sources are scanned before
// core agyNoiseSources filtering, while always-ignore external/MCP/monitor
// sources and non-error info/plain continuation lines stay excluded.
func supervisorFatalHaltForLine(line string) (agyErrorInfo, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return agyErrorInfo{}, false
	}
	if agyLogLinePattern.MatchString(trimmed) {
		return supervisorFatalHalt(trimmed)
	}
	if !isRealAgyLogErrorLine(trimmed) {
		return agyErrorInfo{}, false
	}
	if !isGlogErrorOrFatalPrefix(trimmed) &&
		!strings.Contains(trimmed, "errorreport.go") &&
		!containsAny(strings.ToLower(trimmed), agyExecutorMarkers) {
		return agyErrorInfo{}, false
	}
	return supervisorFatalHalt(trimmed)
}

// supervisorFatalHaltForOutput is supervisorFatalHaltForLine for piped
// stdout/stderr output, which is not glog-formatted.
func supervisorFatalHaltForOutput(line string) (agyErrorInfo, bool) {
	if strings.Contains(line, "llm_monitor.go") || strings.Contains(line, "runner.go") {
		return agyErrorInfo{}, false
	}
	return supervisorFatalHalt(line)
}

func supervisorFatalHalt(line string) (agyErrorInfo, bool) {
	info := classifyAgyErrorLine(line)
	if info.Class == agyErrClassTOS || info.Class == agyErrClassVerify {
		return info, true
	}
	return agyErrorInfo{}, false
}

const (
	retriedErrorWindow = 2 * time.Minute
	retriedErrorLimit  = 3
)

// retriedErrorGate counts errors the agent retries by itself. It fires once
// retriedErrorLimit of them land within retriedErrorWindow: the agent is stuck
// retrying and the supervisor should step in.
type retriedErrorGate struct {
	mu            sync.Mutex
	hits          []time.Time
	rateLimitHits []time.Time
}

func newRetriedErrorGate() *retriedErrorGate { return &retriedErrorGate{} }

func (g *retriedErrorGate) admit(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return admitRetriedHit(&g.hits, now)
}

func (g *retriedErrorGate) admitRateLimit(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return admitRetriedHit(&g.rateLimitHits, now)
}

func admitRetriedHit(hits *[]time.Time, now time.Time) bool {
	kept := (*hits)[:0]
	for _, at := range *hits {
		if now.Sub(at) < retriedErrorWindow {
			kept = append(kept, at)
		}
	}
	kept = append(kept, now)
	*hits = kept
	return len(kept) >= retriedErrorLimit
}

// recoveryStep is what the supervisor does after a session stops on an error.
type recoveryStep string

const (
	recoveryRetry   recoveryStep = "retry"   // relaunch on the same account
	recoveryRefresh recoveryStep = "refresh" // refresh the same account's sign-in, then relaunch
	recoverySwitch  recoveryStep = "switch"  // move to another account
	recoveryHalt    recoveryStep = "halt"    // stop: recovering again would loop
)

// recoveryRetryDelay is the pause before relaunching on the same account
// after an upstream error.
const recoveryRetryDelay = 3 * time.Second

// recoveryRepeatWindow is how soon the same error must come back after a
// recovery to count as that recovery having failed.
const recoveryRepeatWindow = 60 * time.Second

// recoveryHistory is the last recovery the supervisor made in this run.
type recoveryHistory struct {
	Class agyErrorClass
	At    time.Time
	Step  recoveryStep
}

// recoveryGroup puts classes that share a recovery path together, so an
// unknown error after a transient retry still counts as a repeat.
func recoveryGroup(class agyErrorClass) agyErrorClass {
	if class == agyErrClassUnknown {
		return agyErrClassTransient
	}
	return class
}

// decideRecovery picks the next step for class given the last recovery.
// Only account-level failures recover: auth tries a token refresh first and
// escalates to a switch on repeat; model_unavailable, permission,
// not_provisioned, quota, and proactive switch accounts (halting on immediate
// repeat for non-quota classes). Non-account classes (transient, unknown,
// short rate_limit, bad_request) and fail-closed halts return recoveryHalt.
func decideRecovery(class agyErrorClass, prev recoveryHistory, now time.Time) recoveryStep {
	if !class.canSwap() {
		return recoveryHalt
	}
	repeat := prev.Step != "" &&
		recoveryGroup(prev.Class) == recoveryGroup(class) &&
		now.Sub(prev.At) < recoveryRepeatWindow &&
		class != agyErrClassQuota && class != agyErrClassRateLimit && class != agyErrClassProactive && class != agyErrClassManualSwitch
	if repeat {
		if prev.Step == recoverySwitch {
			return recoveryHalt
		}
		return recoverySwitch
	}
	if class == agyErrClassAuth {
		return recoveryRefresh
	}
	return recoverySwitch
}

// recoveryHaltReason says why auto-swap stopped instead of recovering again.
func recoveryHaltReason(class agyErrorClass) string {
	switch class {
	case agyErrClassTOS:
		return "terms of service violation detected; stopping auto-swap"
	case agyErrClassVerify:
		return "account verification required; stopping auto-swap to avoid cascading across accounts"
	}
	return strings.ToLower(autoSwapReasonLabel(string(class))) + " again right after the last recovery; stopping auto-swap"
}

const proactiveLowQuotaPromptLead = "Continuing the task cleanly in a fresh session after checkpointing."

// sameAccountModelPromptLead opens the relaunch prompt after the operator
// switched to another model pool on the same account (no compaction ran).
const sameAccountModelPromptLead = "Continuing on the same account with a different model after the previous model's quota ran low."

// recoveryPromptLead is the first sentence of the relaunch prompt: what
// happened to the previous session, so the agent does not guess.
func recoveryPromptLead(class agyErrorClass, step recoveryStep) string {
	switch step {
	case recoveryRetry:
		if class == agyErrClassUnknown {
			return "Session restarted after an agent error."
		}
		return "Session restarted after an upstream error."
	case recoveryRefresh:
		return "Session restarted after refreshing an expired sign-in."
	}
	switch class {
	case agyErrClassProactive:
		return "Continuing the task cleanly after compacting the conversation."
	case agyErrClassRateLimit:
		return "Continuing the task cleanly in a fresh session after a rate limit."
	case agyErrClassAuth:
		return "Continuing the task cleanly in a fresh session after re-authentication."
	case agyErrClassModelUnavailable:
		return "Continuing the task cleanly in a fresh session for the selected model."
	case agyErrClassPermission:
		return "Continuing the task cleanly in a fresh session."
	case agyErrClassNotProvisioned:
		return "Continuing the task cleanly in a fresh session."
	case agyErrClassTransient, agyErrClassUnknown:
		return "Continuing the task cleanly in a fresh session after an interrupted run."
	}
	return "Continuing the task cleanly in a fresh session."
}
