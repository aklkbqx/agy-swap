package app

import (
	"strings"
	"sync"
	"time"
)

// Executor lines that mean the turn ended in failure. Without one of these a
// transient or unknown error is a retry the agent runs by itself.
var agyTurnEndedMarkers = []string{
	"agent executor error:",
	"failed to construct executor",
	"generating and executing:",
}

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
// which is not glog-formatted.
func supervisorTriggerForOutput(line string) (agyErrorInfo, bool) {
	if strings.Contains(line, "llm_monitor.go") || strings.Contains(line, "runner.go") {
		return agyErrorInfo{}, false
	}
	return supervisorTrigger(line, true)
}

func supervisorTrigger(line string, authReady bool) (agyErrorInfo, bool) {
	info := classifyAgyErrorLine(line)
	if info.Class == agyErrClassNone || !info.Class.canSwap() {
		return agyErrorInfo{}, false
	}
	if info.Class == agyErrClassAuth && !authReady {
		return agyErrorInfo{}, false
	}
	switch info.Class {
	case agyErrClassTransient, agyErrClassUnknown:
		return info, containsAny(strings.ToLower(line), agyTurnEndedMarkers)
	}
	return info, true
}

const (
	retriedErrorWindow = 2 * time.Minute
	retriedErrorLimit  = 3
)

// retriedErrorGate counts errors the agent retries by itself. It fires once
// retriedErrorLimit of them land within retriedErrorWindow: the agent is stuck
// retrying and the supervisor should step in.
type retriedErrorGate struct {
	mu   sync.Mutex
	hits []time.Time
}

func newRetriedErrorGate() *retriedErrorGate { return &retriedErrorGate{} }

func (g *retriedErrorGate) admit(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	kept := g.hits[:0]
	for _, at := range g.hits {
		if now.Sub(at) < retriedErrorWindow {
			kept = append(kept, at)
		}
	}
	kept = append(kept, now)
	g.hits = kept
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
// The first failure tries the cheapest fix: retry for upstream and agent
// errors, a token refresh for auth, a switch for anything tied to the account.
// The same failure right after a retry or refresh escalates to a switch; right
// after a switch it halts, since another switch would likely loop. Quota and
// rate limits keep their own swap guardrails (cooldowns, the switch threshold).
func decideRecovery(class agyErrorClass, prev recoveryHistory, now time.Time) recoveryStep {
	repeat := prev.Step != "" &&
		recoveryGroup(prev.Class) == recoveryGroup(class) &&
		now.Sub(prev.At) < recoveryRepeatWindow &&
		class != agyErrClassQuota && class != agyErrClassRateLimit
	if repeat {
		if prev.Step == recoverySwitch {
			return recoveryHalt
		}
		return recoverySwitch
	}
	switch class {
	case agyErrClassTransient, agyErrClassUnknown:
		return recoveryRetry
	case agyErrClassAuth:
		return recoveryRefresh
	}
	return recoverySwitch
}

// recoveryHaltReason says why auto-swap stopped instead of recovering again.
func recoveryHaltReason(class agyErrorClass) string {
	return strings.ToLower(autoSwapReasonLabel(string(class))) + " again right after the last recovery; stopping auto-swap"
}

// recoveryPromptLead is the first sentence of the relaunch prompt: what
// happened to the previous session, so the agent does not guess.
func recoveryPromptLead(class agyErrorClass, step recoveryStep) string {
	switch step {
	case recoveryRetry:
		if class == agyErrClassUnknown {
			return "Session restarted on the same account after an agent error."
		}
		return "Session restarted on the same account after an upstream error."
	case recoveryRefresh:
		return "Session restarted after refreshing an expired sign-in."
	}
	switch class {
	case agyErrClassRateLimit:
		return "Session auto-swapped after a rate limit."
	case agyErrClassAuth:
		return "Session auto-swapped after the sign-in expired."
	case agyErrClassModelUnavailable:
		return "Session auto-swapped because the previous account could not run the selected model."
	case agyErrClassPermission:
		return "Session auto-swapped after the account was denied access."
	case agyErrClassNotProvisioned:
		return "Session auto-swapped because the previous account was not set up for Antigravity yet."
	case agyErrClassTransient, agyErrClassUnknown:
		return "Session auto-swapped after repeated agent errors."
	}
	return "Session auto-swapped due to quota."
}
