package app

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

const defaultManualSwitchPollInterval = 250 * time.Millisecond

type manualSwitchPending struct {
	RequestID, Reload string
	Email             string
	Alias             string
	SetAt             time.Time
}

type manualSwitchWatcher struct {
	app        *Application
	launch     managedLaunch
	opts       managedRunOpts
	bridge     *ptyBridge
	trig       *childTrigger
	logTracker *logTurnTracker
	pid        int
	pending    *manualSwitchPending
}

func (a *Application) resolveAccountAlias(email string, acc Account, settings AppSettings) string {
	norm := normalizeEmail(email)
	if len(settings.Aliases) > 0 && norm != "" {
		keys := make([]string, 0, len(settings.Aliases))
		for k, target := range settings.Aliases {
			if strings.EqualFold(strings.TrimSpace(target), norm) {
				keys = append(keys, k)
			}
		}
		if len(keys) > 0 {
			sort.Strings(keys)
			return keys[0]
		}
	}
	if name := cleanText(getString(acc, "name")); name != "" {
		return name
	}
	if at := strings.IndexByte(email, '@'); at > 0 {
		return email[:at]
	}
	return strings.TrimSpace(email)
}

func (a *Application) resolveAccountByKeyOrEmail(targetEmail, accountKey string) (email, alias string, ok bool) {
	if a == nil || a.store == nil {
		return "", "", false
	}
	accounts, err := a.store.Load(false)
	if err != nil || accounts == nil {
		return "", "", false
	}
	settings, _ := a.loadSettings()

	if cleanEmail := normalizeEmail(targetEmail); cleanEmail != "" {
		if acc, found := accounts.Get(cleanEmail); found {
			resolvedEmail := cleanText(getString(acc, "email"))
			if resolvedEmail == "" {
				resolvedEmail = cleanEmail
			}
			return resolvedEmail, a.resolveAccountAlias(resolvedEmail, acc, settings), true
		}
	}

	wantKey := strings.ToLower(strings.TrimSpace(accountKey))
	if wantKey == "" {
		return "", "", false
	}
	for _, em := range accounts.Order {
		if hudipc.AccountKey(em) != wantKey {
			continue
		}
		acc := accounts.ByEmail[em]
		resolvedEmail := cleanText(getString(acc, "email"))
		if resolvedEmail == "" {
			resolvedEmail = em
		}
		return resolvedEmail, a.resolveAccountAlias(resolvedEmail, acc, settings), true
	}
	return "", "", false
}

func (a *Application) persistPendingManualSwitch(pid int, email, alias string, at time.Time) {
	if a == nil || pid <= 0 {
		return
	}
	ts := isoTime(at.UTC())
	_ = UpdateSessionStateFields(a.paths, pid, func(rec *SessionStateRecord) {
		rec.SupportsManualSwitch = true
		rec.PendingSwitchEmail = strings.TrimSpace(email)
		rec.PendingSwitchAlias = strings.TrimSpace(alias)
		rec.PendingSwitchAt = ts
	})
}

func (a *Application) clearPendingManualSwitch(pid int) {
	if a == nil || pid <= 0 {
		return
	}
	_ = UpdateSessionStateFields(a.paths, pid, func(rec *SessionStateRecord) {
		rec.SupportsManualSwitch = true
		rec.PendingSwitchEmail = ""
		rec.PendingSwitchAlias = ""
		rec.PendingSwitchAt = ""
	})
}

func consumeDiskSwitchRequest(swapDir string, pid int) (hudipc.SwitchRequest, bool) {
	if strings.TrimSpace(swapDir) == "" || pid <= 0 {
		return hudipc.SwitchRequest{}, false
	}
	req, ok := hudipc.ReadSwitchRequest(swapDir, pid)
	if !ok {
		return hudipc.SwitchRequest{}, false
	}
	hudipc.RemoveSwitchRequest(swapDir, pid)
	return req, true
}

func formatPTYTurnState(st ptyTurnState) string {
	switch st {
	case ptyTurnIdle:
		return "idle"
	case ptyTurnActive:
		return "active"
	default:
		return "unknown"
	}
}

func (w *manualSwitchWatcher) busyStatus() (busy, compactorBusy bool, bridgeState, logState string, swarmPaused int) {
	bridgeState = "none"
	logState = "none"
	if w.opts.IsBusyForManualSwitch != nil && w.opts.IsBusyForManualSwitch() {
		compactorBusy = true
		busy = true
	}
	if w.bridge != nil {
		st := w.bridge.currentTurnState()
		bridgeState = formatPTYTurnState(st)
		if st == ptyTurnActive {
			busy = true
		}
	}
	if w.logTracker != nil {
		st := w.logTracker.state()
		logState = formatPTYTurnState(st)
		if st == ptyTurnActive {
			busy = true
		}
	}
	if w.opts.SwarmTracker != nil {
		swarmPaused = w.opts.SwarmTracker.PausedWorkers()
		if swarmPaused > 0 {
			busy = true
		}
	}
	return busy, compactorBusy, bridgeState, logState, swarmPaused
}

func (w *manualSwitchWatcher) logEvent(event, outcome, reason string, data map[string]any) {
	if w == nil || w.app == nil {
		return
	}
	w.app.logClickDebug(w.pid, "supervisor", event, outcome, reason, data)
}

func (w *manualSwitchWatcher) handleRequest(req hudipc.SwitchRequest) bool {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "cancel" {
		w.pending = nil
		w.app.clearPendingManualSwitch(w.pid)
		w.logEvent("request_decision", "cancelled", "", map[string]any{
			"request_id": req.RequestID,
			"action":     action,
			"source":     req.Source,
		})
		return false
	}
	targetEmail, targetAlias, ok := w.app.resolveAccountByKeyOrEmail(req.TargetEmail, req.AccountKey)
	if !ok || targetEmail == "" {
		hudipc.WriteSwitchAck(w.app.paths.ConfigDir, w.pid, req.RequestID, "failed")
		w.logEvent("request_decision", "unresolved_account", "account_not_found", map[string]any{
			"request_id":    req.RequestID,
			"action":        action,
			"source":        req.Source,
			"account_key":   req.AccountKey,
			"target_email":  req.TargetEmail,
			"session_email": w.launch.SessionEmail,
		})
		return false
	}
	if strings.EqualFold(targetEmail, w.launch.SessionEmail) {
		hudipc.WriteSwitchAck(w.app.paths.ConfigDir, w.pid, req.RequestID, "same_account_noop")
		w.logEvent("request_decision", "same_account_noop", "target_matches_session_email", map[string]any{
			"request_id":    req.RequestID,
			"action":        action,
			"source":        req.Source,
			"account_key":   req.AccountKey,
			"target_email":  targetEmail,
			"target_alias":  targetAlias,
			"session_email": w.launch.SessionEmail,
		})
		return false
	}
	now := autoSwapNow()
	busy, compactorBusy, bridgeState, logState, swarmPaused := w.busyStatus()
	decisionData := map[string]any{
		"request_id":     req.RequestID,
		"action":         action,
		"source":         req.Source,
		"force":          req.Force,
		"target_email":   targetEmail,
		"target_alias":   targetAlias,
		"session_email":  w.launch.SessionEmail,
		"busy":           busy,
		"compactor_busy": compactorBusy,
		"bridge_state":   bridgeState,
		"log_state":      logState,
		"swarm_paused":   swarmPaused,
	}
	if req.Force || !busy {
		w.pending = nil
		w.app.clearPendingManualSwitch(w.pid)
		triggered := w.trig.setManualSwitch(targetEmail, targetAlias, req.RequestID, req.ReloadOverride)
		outcome := "triggered_now"
		reason := ""
		if !triggered {
			hudipc.WriteSwitchAck(w.app.paths.ConfigDir, w.pid, req.RequestID, "failed")
			outcome = "trigger_already_set"
			reason = "child_trigger_already_armed"
		}
		w.logEvent("request_decision", outcome, reason, decisionData)
		return triggered
	}
	w.pending = &manualSwitchPending{
		RequestID: req.RequestID, Reload: req.ReloadOverride,
		Email: targetEmail,
		Alias: targetAlias,
		SetAt: now,
	}
	w.app.persistPendingManualSwitch(w.pid, targetEmail, targetAlias, now)
	hudipc.WriteSwitchAck(w.app.paths.ConfigDir, w.pid, req.RequestID, "queued")
	w.logEvent("request_decision", "queued_pending", "session_busy", decisionData)
	return false
}

func (w *manualSwitchWatcher) flushPendingIfIdle() bool {
	if w.pending == nil {
		return false
	}
	busy, compactorBusy, bridgeState, logState, swarmPaused := w.busyStatus()
	if busy {
		return false
	}
	chosen := *w.pending
	w.pending = nil
	w.app.clearPendingManualSwitch(w.pid)
	triggered := w.trig.setManualSwitch(chosen.Email, chosen.Alias, chosen.RequestID, chosen.Reload)
	outcome := "ok"
	if !triggered {
		hudipc.WriteSwitchAck(w.app.paths.ConfigDir, w.pid, chosen.RequestID, "failed")
		outcome = "trigger_already_set"
	}
	w.logEvent("pending_flushed", outcome, "", map[string]any{
		"target_email":   chosen.Email,
		"target_alias":   chosen.Alias,
		"waited_ms":      autoSwapNow().Sub(chosen.SetAt).Milliseconds(),
		"triggered":      triggered,
		"compactor_busy": compactorBusy,
		"bridge_state":   bridgeState,
		"log_state":      logState,
		"swarm_paused":   swarmPaused,
	})
	return triggered
}

func (w *manualSwitchWatcher) drainDisk() bool {
	if req, ok := consumeDiskSwitchRequest(w.app.paths.ConfigDir, w.pid); ok {
		w.logEvent("request_received", "ok", "", map[string]any{
			"channel":      "disk",
			"request_id":   req.RequestID,
			"action":       req.Action,
			"account_key":  req.AccountKey,
			"target_email": req.TargetEmail,
			"source":       req.Source,
			"force":        req.Force,
		})
		return w.handleRequest(req)
	}
	return false
}

func (a *Application) watchManualSwitchRequests(
	ctx context.Context,
	stopCh <-chan struct{},
	l managedLaunch,
	opts managedRunOpts,
	bridge *ptyBridge,
	trig *childTrigger,
	turnDoneCh <-chan struct{},
) {
	if a == nil || trig == nil {
		return
	}
	sigCh, stopSig := newManualSwitchSignalChannel()
	defer stopSig()

	var logTracker *logTurnTracker
	if bridge == nil && strings.TrimSpace(l.SessionLogPath) != "" {
		logTracker = newLogTurnTrackerWithSignals(l.SessionLogPath, l.InitialLogOffset, nil, a.paths.Home)
	}

	w := &manualSwitchWatcher{
		app:        a,
		launch:     l,
		opts:       opts,
		bridge:     bridge,
		trig:       trig,
		logTracker: logTracker,
		pid:        os.Getpid(),
	}

	pollInterval := opts.ManualSwitchPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultManualSwitchPollInterval
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	clickCh := opts.ManualClickCh
	ptyClickCh := bridge.manualClickCh()
	w.logEvent("watcher_started", "ok", "", map[string]any{
		"pid":              w.pid,
		"has_bridge":       bridge != nil,
		"has_pty_click_ch": ptyClickCh != nil,
		"poll_ms":          pollInterval.Milliseconds(),
		"session_email":    l.SessionEmail,
		"session_log_path": l.SessionLogPath,
	})
	for {
		if w.drainDisk() {
			return
		}
		select {
		case <-stopCh:
			return
		case <-ctx.Done():
			return
		case <-sigCh:
			w.logEvent("signal_received", "ok", "sigusr1", nil)
			if w.drainDisk() {
				return
			}
		case req, ok := <-clickCh:
			if !ok {
				clickCh = nil
				continue
			}
			w.logEvent("request_received", "ok", "", map[string]any{
				"channel":      "manual_click_ch",
				"request_id":   req.RequestID,
				"action":       req.Action,
				"account_key":  req.AccountKey,
				"target_email": req.TargetEmail,
				"source":       req.Source,
				"force":        req.Force,
			})
			if w.handleRequest(req) {
				return
			}
		case req, ok := <-ptyClickCh:
			if !ok {
				ptyClickCh = nil
				continue
			}
			w.logEvent("request_received", "ok", "", map[string]any{
				"channel":      "pty_click_ch",
				"request_id":   req.RequestID,
				"action":       req.Action,
				"account_key":  req.AccountKey,
				"target_email": req.TargetEmail,
				"source":       req.Source,
				"force":        req.Force,
			})
			if w.handleRequest(req) {
				return
			}
		case <-turnDoneCh:
			if w.drainDisk() || w.flushPendingIfIdle() {
				return
			}
		case <-ticker.C:
			if w.drainDisk() || w.flushPendingIfIdle() {
				return
			}
		}
	}
}

func (a *Application) executeManualRecoverySwitch(
	ctx context.Context,
	s *runNowSession,
	accounts *Accounts,
	child runChildOutcome,
	sessionEmail string,
) (autoSwapOutcome, bool) {
	failSafe := func(reason string) (autoSwapOutcome, bool) {
		hudipc.WriteSwitchAck(a.paths.ConfigDir, os.Getpid(), child.ManualRequestID, "failed")
		a.logClickDebug(os.Getpid(), "supervisor", "manual_exec", "skipped", reason, map[string]any{
			"session_email": sessionEmail,
			"target_email":  child.ManualTargetEmail,
		})
		detail := reason
		if stay := firstString(sessionEmail, "active account"); stay != "" && reason != "" {
			detail = fmt.Sprintf("%s · staying on %s", reason, stay)
		}
		if s != nil && s.ui != nil {
			s.ui.Skipped("manual_switch_failed", detail)
		} else if a != nil && a.Err != nil && detail != "" {
			a.emitRuntimeNotice(nil, runToneWarn, "manual switch skipped", detail)
		}
		return autoSwapOutcome{Status: "manual_switch_failed", Reason: reason}, false
	}

	targetEmail := normalizeEmail(child.ManualTargetEmail)
	if targetEmail == "" {
		return failSafe("missing target email")
	}
	if a.store != nil {
		if reloaded, err := a.store.Load(false); err == nil && reloaded != nil {
			accounts = reloaded
		}
	}
	if accounts == nil {
		return failSafe("account store unavailable")
	}
	acc, ok := accounts.Get(targetEmail)
	if !ok || acc == nil {
		return failSafe(fmt.Sprintf("target account %s not found", targetEmail))
	}
	if accountIsSuspended(acc) || accountTokenReauthRequired(acc) {
		return failSafe(fmt.Sprintf("target account %s requires re-authentication", targetEmail))
	}
	if _, inelig := accountEligibility(acc); inelig {
		return failSafe(fmt.Sprintf("target account %s is ineligible", targetEmail))
	}
	tok, err := a.accountToken(ctx, acc)
	if err != nil || strings.TrimSpace(tok) == "" {
		return failSafe(fmt.Sprintf("failed to load credentials for %s", targetEmail))
	}
	if !a.applyAccountWithAsyncIDE(ctx, tok, targetEmail, child.ManualReloadOverride) {
		return failSafe(fmt.Sprintf("failed to apply credentials for %s", targetEmail))
	}

	now := autoSwapNow().UTC()
	a.traceStateSaveError(a.recordManualSwitch(targetEmail))
	if s != nil {
		s.lastManualSwitchEmail = targetEmail
		s.lastManualSwitchAt = now
		if s.sessionStateOwned {
			_ = UpdateSessionStateFields(a.paths, os.Getpid(), func(rec *SessionStateRecord) {
				rec.Account = targetEmail
				rec.SupportsManualSwitch = true
				rec.PendingSwitchEmail = ""
				rec.PendingSwitchAlias = ""
				rec.PendingSwitchAt = ""
				rec.LastSwitchedEmail = targetEmail
				rec.LastSwitchedAt = isoTime(now)
			})
		}
	}
	hudipc.WriteSwitchAck(a.paths.ConfigDir, os.Getpid(), child.ManualRequestID, "applied")
	a.logClickDebug(os.Getpid(), "supervisor", "manual_exec", "switched", "", map[string]any{
		"session_email": sessionEmail,
		"target_email":  targetEmail,
	})
	return autoSwapOutcome{
		Swapped:     true,
		TargetEmail: targetEmail,
		Status:      "manual_switched",
	}, true
}
