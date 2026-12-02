package app

import (
	"bufio"
	"context"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// childTrigger records the first error that should end a managed child. Later
// reports only fill in a missing model family, except fail-closed halts which
// always take precedence.
type childTrigger struct {
	mu                   sync.Mutex
	outcome              runChildOutcome
	resumeFallbackActive bool
	onFatal              func(info agyErrorInfo, line string)
	onResumeFallback     func(reason string)
}

func (t *childTrigger) armResumeFallback(armed bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resumeFallbackActive = armed
}

func (t *childTrigger) resumeFallbackArmed() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.resumeFallbackActive &&
		!t.outcome.FirstTurnCompleted &&
		!t.outcome.ResumeFallback &&
		t.outcome.Class == agyErrClassNone
}

func (t *childTrigger) markFirstTurnCompleted() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.outcome.FirstTurnCompleted = true
	t.resumeFallbackActive = false
}

func (t *childTrigger) recordActiveModel(label, slug string, changed bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if label != "" {
		t.outcome.ActiveModelLabel = label
	}
	if slug != "" {
		t.outcome.ActiveModelSlug = slug
	}
	if changed {
		t.outcome.ActiveModelChanged = true
	}
}

func (t *childTrigger) set(info agyErrorInfo, label, family string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.outcome.Class == agyErrClassNone {
		t.outcome.Class = info.Class
		t.outcome.Trigger = string(info.Class)
		t.outcome.Family = family
		t.outcome.Model = info.Model
		t.outcome.Label = label
		t.outcome.ResetIn = info.ResetIn
		t.outcome.BlockedStatus = ""
		t.outcome.BlockedReason = ""
		return true
	}
	if t.outcome.Family == "" && family != "" {
		t.outcome.Family = family
	}
	if t.outcome.ResetIn <= 0 && info.ResetIn > 0 {
		t.outcome.ResetIn = info.ResetIn
	}
	return false
}

func (t *childTrigger) setFatal(info agyErrorInfo, label, family, line string, persisted bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.outcome.Class == agyErrClassTOS || t.outcome.Class == agyErrClassVerify {
		if persisted {
			t.outcome.FatalPersisted = true
		}
		return false
	}
	t.outcome.Class = info.Class
	t.outcome.Trigger = string(info.Class)
	t.outcome.Family = firstString(family, t.outcome.Family)
	t.outcome.Model = firstString(info.Model, t.outcome.Model)
	t.outcome.Label = firstString(label, t.outcome.Label)
	t.outcome.FatalLine = strings.TrimSpace(line)
	t.outcome.FatalPersisted = t.outcome.FatalPersisted || persisted
	t.outcome.BlockedStatus = ""
	t.outcome.BlockedReason = ""
	t.outcome.ResumeFallback = false
	t.outcome.ResumeFallbackReason = ""
	t.resumeFallbackActive = false
	return true
}

func (t *childTrigger) markFatalPersisted() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.outcome.FatalPersisted = true
}

func (t *childTrigger) notifyFatal(info agyErrorInfo, line string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	fn := t.onFatal
	t.mu.Unlock()
	if fn != nil {
		fn(info, line)
	}
}

func (t *childTrigger) setPostResumeFallback(reason string) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.resumeFallbackActive || t.outcome.FirstTurnCompleted || t.outcome.ResumeFallback || t.outcome.Class != agyErrClassNone {
		return false
	}
	t.outcome.ResumeFallback = true
	t.outcome.ResumeFallbackReason = strings.TrimSpace(reason)
	t.outcome.BlockedStatus = ""
	t.outcome.BlockedReason = ""
	t.resumeFallbackActive = false
	return true
}

func (t *childTrigger) notifyResumeFallback(reason string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	fn := t.onResumeFallback
	t.mu.Unlock()
	if fn != nil {
		fn(reason)
	}
}

func (t *childTrigger) setResetIn(d time.Duration) {
	if t == nil || d <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if (t.outcome.Class == agyErrClassQuota || t.outcome.Class == agyErrClassRateLimit) && t.outcome.ResetIn <= 0 {
		t.outcome.ResetIn = d
	}
}

func (t *childTrigger) setAuthMismatch(actualEmail string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.outcome.Class != agyErrClassNone {
		return false
	}
	t.outcome.Class = agyErrClassAuthMismatch
	t.outcome.Trigger = string(agyErrClassAuthMismatch)
	t.outcome.ActualEmail = actualEmail
	t.outcome.BlockedStatus = ""
	t.outcome.BlockedReason = ""
	return true
}

func (t *childTrigger) setBlocked(status, reason string) {
	if t == nil || strings.TrimSpace(status) == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.outcome.Class == agyErrClassNone {
		t.outcome.BlockedStatus = status
		t.outcome.BlockedReason = reason
	}
}

func (t *childTrigger) snapshot() runChildOutcome {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.outcome
}

// parseApplyAuthResultEmail extracts the normalized email from an agy
// applyAuthResult log line, or "" when none is present.
func parseApplyAuthResultEmail(line string) string {
	if !containsASCIIFold(line, "applyauthresult:") {
		return ""
	}
	m := emailLogPattern.FindStringSubmatch(line)
	if len(m) < 2 {
		return ""
	}
	email := normalizeEmail(strings.Trim(m[1], `"'<>`))
	if !strings.Contains(email, "@") {
		return ""
	}
	return email
}

// wireChildStdio connects a non-PTY child to the terminal. When quota is
// watched outside an interactive terminal, stdout and stderr come back as
// pipes to scan; if a pipe cannot be opened the child writes straight through.
func (a *Application) wireChildStdio(cmd *exec.Cmd, watchQuota, interactiveTTY bool) (outPipe, errPipe io.ReadCloser) {
	cmd.Stdin = a.In
	if watchQuota && !interactiveTTY {
		var err error
		outPipe, err = cmd.StdoutPipe()
		if err == nil {
			errPipe, err = cmd.StderrPipe()
		}
		if err == nil {
			return outPipe, errPipe
		}
	}
	cmd.Stdout = a.Out
	cmd.Stderr = a.Err
	return nil, nil
}

// teeScanChild copies each line of r to dst and reports error lines the
// supervisor acts on. Fail-closed account halts (TOS_VIOLATION and
// VALIDATION_REQUIRED) take priority over swap triggers and resume fallbacks.
func teeScanChild(wg *sync.WaitGroup, r io.ReadCloser, dst io.Writer, retried *retriedErrorGate, trig *childTrigger) {
	defer wg.Done()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	sawTurnError := false
	for scanner.Scan() {
		line := scanner.Text()
		if ideTurnSendRE.MatchString(line) {
			sawTurnError = false
		}
		if fatalInfo, isFatal := supervisorFatalHaltForOutput(line); isFatal {
			sawTurnError = true
			if trig.setFatal(fatalInfo, "", fatalInfo.Family, line, false) {
				trig.notifyFatal(fatalInfo, line)
			}
		} else if trig.resumeFallbackArmed() && isPostResumeFatalLine(line) {
			sawTurnError = true
			trimmed := strings.TrimSpace(line)
			if trig.setPostResumeFallback(trimmed) {
				trig.notifyResumeFallback(trimmed)
			}
		} else if trig.resumeFallbackArmed() && isResumeFirstTurnCompletedLine(line) && !sawTurnError {
			trig.markFirstTurnCompleted()
		} else if info, ended := supervisorTriggerForOutput(line); info.Class != agyErrClassNone && (ended || retried.admit(time.Now())) {
			sawTurnError = true
			trig.set(info, "", info.Family)
		} else if dur := parseResetsInDuration(line); dur > 0 {
			trig.setResetIn(dur)
		}
		_, _ = io.WriteString(dst, line+"\n")
	}
}

// pollAntigravityQuotaLogs scans the Antigravity logs for the session's
// account when the child has no dedicated log file, and drains the child on
// the first fresh quota exhaustion.
func (a *Application) pollAntigravityQuotaLogs(ctx context.Context, stop <-chan struct{}, cmd *exec.Cmd, handle *managedChildHandle, sessionEmail string, launchTime time.Time, trig *childTrigger, assessRecover func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	go func() {
		select {
		case <-stop:
			cancelWatch()
		case <-watchCtx.Done():
		}
	}()
	guardCache := newReactiveGuardCache()
	scanner := NewLogScanner(a.paths)
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			if hit, fam := detectFreshQuotaExhaustion(scanner, sessionEmail, launchTime); hit {
				info := agyErrorInfo{Class: agyErrClassQuota, Action: agyErrorActions[agyErrClassQuota], Family: fam}
				if !admitReactiveRecovery(watchCtx, guardCache, assessRecover, trig, info, "", fam, time.Now()) {
					continue
				}
				trig.set(info, "", fam)
				handle.signalGraceful(cmd)
				a.escalateChildDrain(ctx, stop, cmd, handle, "", 0)
				return
			}
		}
	}
}
