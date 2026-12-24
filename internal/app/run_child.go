package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	blockedTriggerTTL = 2 * time.Minute
	// A block with a known end stays armed until shortly after that end, but
	// never longer than blockedWaitMaxAge.
	blockedWaitGrace  = 30 * time.Second
	blockedWaitMaxAge = time.Hour
)

type ptySessionActivity struct {
	turnStarted atomic.Bool
}

func (p *ptySessionActivity) markTurnStarted() {
	if p != nil {
		p.turnStarted.Store(true)
	}
}

func (p *ptySessionActivity) hasTurnStarted() bool {
	return p != nil && p.turnStarted.Load()
}

type blockedTrigger struct {
	info    agyErrorInfo
	label   string
	family  string
	status  string
	reason  string
	firstAt time.Time
	at      time.Time
	// waitUntil is when a minimum-dwell wait ends; zero for other blocks.
	waitUntil time.Time
}

// expired reports whether a blocked trigger is too old to act on.
func (b blockedTrigger) expired(now time.Time) bool {
	since := b.firstAt
	if since.IsZero() {
		since = b.at
	}
	if since.IsZero() {
		return false
	}
	if b.waitUntil.IsZero() {
		return now.Sub(since) >= blockedTriggerTTL
	}
	return now.After(b.waitUntil.Add(blockedWaitGrace)) || now.Sub(since) >= blockedWaitMaxAge
}

// childTrigger records the first error that should end a managed child. Later
// reports only fill in a missing model family, except fail-closed halts which
// always take precedence.
type childTrigger struct {
	mu                   sync.Mutex
	outcome              runChildOutcome
	blocked              *blockedTrigger
	resumeFallbackActive bool
	onFatal              func(info agyErrorInfo, line string)
	onResumeFallback     func(reason string)
	onTrigger            func()
	onBlockedCleared     func()
}

// setOnBlockedCleared registers fn to run after a block is cleared. The first
// registration wins.
func (t *childTrigger) setOnBlockedCleared(fn func()) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.onBlockedCleared == nil {
		t.onBlockedCleared = fn
	}
}

// setBlockedWait records when the current block is known to end.
func (t *childTrigger) setBlockedWait(until time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.blocked != nil {
		t.blocked.waitUntil = until
	}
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

func (t *childTrigger) recordCompletedTurn() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.outcome.CompletedTurns++
	t.outcome.FirstTurnCompleted = true
	t.resumeFallbackActive = false
}

func (t *childTrigger) recordUserInput(text string) {
	if t == nil {
		return
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || isSyntheticAutoSwapPrompt(trimmed) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.outcome.ObservedUserInputs) >= 32 {
		t.outcome.ObservedUserInputs = append(t.outcome.ObservedUserInputs[1:], trimmed)
		return
	}
	t.outcome.ObservedUserInputs = append(t.outcome.ObservedUserInputs, trimmed)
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
		t.outcome.ActiveModelFamily = firstString(info.ActiveModelFamily, t.outcome.ActiveModelFamily)
		t.outcome.Model = info.Model
		t.outcome.Label = label
		t.outcome.ResetIn = info.ResetIn
		t.outcome.BlockedStatus = ""
		t.outcome.BlockedReason = ""
		t.blocked = nil
		return true
	}
	if t.outcome.Family == "" && family != "" {
		t.outcome.Family = family
	}
	if t.outcome.ActiveModelFamily == "" && info.ActiveModelFamily != "" {
		t.outcome.ActiveModelFamily = info.ActiveModelFamily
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
	t.blocked = nil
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
	t.blocked = nil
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
	t.blocked = nil
	return true
}

func (t *childTrigger) setManualSwitch(email, alias, requestID, reload string) bool {
	if t == nil {
		return false
	}
	email = strings.TrimSpace(email)
	if email == "" {
		return false
	}
	t.mu.Lock()
	if t.outcome.Class != agyErrClassNone {
		t.mu.Unlock()
		return false
	}
	t.outcome.Class = agyErrClassManualSwitch
	t.outcome.Trigger = string(agyErrClassManualSwitch)
	t.outcome.ManualRequestID = requestID
	t.outcome.ManualReloadOverride = reload
	t.outcome.ManualTargetEmail = email
	t.outcome.ManualTargetAlias = strings.TrimSpace(alias)
	t.outcome.BlockedStatus = ""
	t.outcome.BlockedReason = ""
	t.blocked = nil
	fn := t.onTrigger
	t.mu.Unlock()
	if fn != nil {
		fn()
	}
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

func (t *childTrigger) setBlockedTrigger(info agyErrorInfo, label, family, status, reason string, at time.Time) {
	if t == nil {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.outcome.Class != agyErrClassNone {
		return
	}
	if strings.TrimSpace(status) != "" {
		t.outcome.BlockedStatus = status
		t.outcome.BlockedReason = reason
	}
	firstAt := at
	if t.blocked != nil && t.blocked.info.Class == info.Class && strings.EqualFold(t.blocked.family, family) && !t.blocked.firstAt.IsZero() {
		firstAt = t.blocked.firstAt
	}
	t.blocked = &blockedTrigger{
		info:    info,
		label:   label,
		family:  family,
		status:  status,
		reason:  reason,
		firstAt: firstAt,
		at:      at,
	}
}

func (t *childTrigger) isBlocked() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.outcome.Class == agyErrClassNone && (t.blocked != nil || t.outcome.BlockedStatus != "")
}

func (t *childTrigger) blockedSnapshot() (blockedTrigger, bool) {
	if t == nil {
		return blockedTrigger{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.outcome.Class != agyErrClassNone || t.blocked == nil {
		return blockedTrigger{}, false
	}
	return *t.blocked, true
}

func (t *childTrigger) clearBlocked() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.blocked = nil
	t.outcome.BlockedStatus = ""
	t.outcome.BlockedReason = ""
	fn := t.onBlockedCleared
	t.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (t *childTrigger) notifyTrigger() {
	if t == nil {
		return
	}
	t.mu.Lock()
	fn := t.onTrigger
	t.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (t *childTrigger) snapshot() runChildOutcome {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := t.outcome
	if len(t.outcome.ObservedUserInputs) > 0 {
		out.ObservedUserInputs = append([]string(nil), t.outcome.ObservedUserInputs...)
	}
	return out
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
			if err != nil {
				_ = outPipe.Close()
				outPipe = nil
			}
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
	teeScanChildStream(wg, r, dst, retried, trig, true)
}

func isStructuredFatalOutputLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	if agyLogLinePattern.MatchString(trimmed) {
		return true
	}
	return containsAny(strings.ToLower(trimmed), agyExecutorMarkers)
}

const maxChildStreamInspectBytes = 4 * 1024 * 1024

type childStreamLineState struct {
	sawTurnError bool
	turnActive   bool
	sawStreamGen bool
	shuttingDown bool
}

func inspectChildStreamLine(line string, retried *retriedErrorGate, trig *childTrigger, allowPlainFatal bool, st *childStreamLineState) {
	if ideTurnSendRE.MatchString(line) {
		st.sawTurnError = false
		st.turnActive = true
		st.sawStreamGen = false
	}
	if st.turnActive && isAgyStreamGenerateLine(line) {
		st.sawStreamGen = true
	}
	if isShutdownLogLine(line) {
		st.shuttingDown = true
	}
	if allowPlainFatal || isStructuredFatalOutputLine(line) {
		if fatalInfo, isFatal := supervisorFatalHaltForOutput(line); isFatal {
			st.sawTurnError = true
			if trig.setFatal(fatalInfo, "", fatalInfo.Family, line, false) {
				trig.notifyFatal(fatalInfo, line)
			}
			return
		}
	}
	if trig.resumeFallbackArmed() && isPostResumeFatalLine(line) {
		st.sawTurnError = true
		trimmed := strings.TrimSpace(line)
		if trig.setPostResumeFallback(trimmed) {
			trig.notifyResumeFallback(trimmed)
		}
		return
	}
	if trig.resumeFallbackArmed() && isResumeFirstTurnCompletedLine(line) && !st.sawTurnError && !st.shuttingDown && st.turnActive && st.sawStreamGen {
		trig.markFirstTurnCompleted()
		return
	}
	if info, ended := supervisorTriggerForOutput(line); info.Class != agyErrClassNone && (ended || (info.Class == agyErrClassRateLimit && retried.admitRateLimit(time.Now())) || (info.Class != agyErrClassRateLimit && retried.admit(time.Now()))) {
		if info.Class == agyErrClassRateLimit {
			info.Class = agyErrClassQuota
			info.Action = agyErrorActions[agyErrClassQuota]
		}
		st.sawTurnError = true
		if trig.set(info, "", info.Family) {
			trig.notifyTrigger()
		}
		return
	}
	if isRealAgyTurnErrorOutput(line) {
		st.sawTurnError = true
	}
	if dur := parseResetsInDuration(line); dur > 0 {
		trig.setResetIn(dur)
	}
}

// teeScanChildStream copies each line of r to dst. When allowPlainFatal is
// false (child stdout), fail-closed ToS/Verify halts only fire on structured
// glog or executor error lines so model prose quoting "terms of service" or
// "policy violation" cannot trip the persistent circuit breaker.
// Oversized lines (>4 MiB) stream straight to dst without blocking the child pipe.
func teeScanChildStream(wg *sync.WaitGroup, r io.ReadCloser, dst io.Writer, retried *retriedErrorGate, trig *childTrigger, allowPlainFatal bool) {
	defer wg.Done()
	br := bufio.NewReaderSize(r, 64*1024)
	var lineBuf bytes.Buffer
	var st childStreamLineState
	overflow := false

	for {
		frag, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			switch {
			case overflow:
				_, _ = dst.Write(frag)
			case lineBuf.Len()+len(frag) > maxChildStreamInspectBytes:
				if lineBuf.Len() > 0 {
					_, _ = dst.Write(lineBuf.Bytes())
					lineBuf.Reset()
				}
				_, _ = dst.Write(frag)
				overflow = true
			default:
				_, _ = lineBuf.Write(frag)
			}
			continue
		}

		if overflow {
			if len(frag) > 0 {
				_, _ = dst.Write(frag)
			}
			overflow = false
			if err != nil {
				return
			}
			continue
		}

		if len(frag) > 0 || lineBuf.Len() > 0 {
			var raw []byte
			if lineBuf.Len() == 0 {
				raw = frag
			} else {
				lineBuf.Write(frag)
				raw = lineBuf.Bytes()
			}
			hasNL := len(raw) > 0 && raw[len(raw)-1] == '\n'
			trimmed := raw
			if hasNL {
				trimmed = trimmed[:len(trimmed)-1]
			}
			if len(trimmed) > 0 && trimmed[len(trimmed)-1] == '\r' {
				trimmed = trimmed[:len(trimmed)-1]
			}
			line := string(trimmed)
			lineBuf.Reset()
			inspectChildStreamLine(line, retried, trig, allowPlainFatal, &st)
			_, _ = io.WriteString(dst, line+"\n")
		}
		if err != nil {
			return
		}
	}
}

// pollAntigravityQuotaLogs scans the Antigravity logs for the session's
// account when the child has no dedicated log file, and drains the child on
// the first fresh quota exhaustion.
func (a *Application) pollAntigravityQuotaLogs(ctx context.Context, stop <-chan struct{}, cmd *exec.Cmd, handle *managedChildHandle, sessionEmail string, launchTime time.Time, trig *childTrigger, notifier *reactiveBlockedNotifier, assessRecover func(ctx context.Context, info agyErrorInfo, label, family string) reactiveSwapDecision) {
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
	if notifier == nil {
		notifier = newLiveBlockedNotifier(nil)
	}
	stateWatch := a.newReactiveStateWatch()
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
				now := time.Now()
				if stateWatch != nil && stateWatch.Changed() {
					guardCache.clear(reactiveGuardKey{class: info.Class, family: fam, model: info.Model})
				}
				if !admitReactiveRecoveryWithNotifier(watchCtx, guardCache, notifier, assessRecover, trig, info, "", fam, now) {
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
