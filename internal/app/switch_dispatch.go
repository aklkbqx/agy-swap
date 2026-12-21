package app

import (
	"context"
	"crypto/rand"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

func (a *Application) dispatchSupervisorSwitch(plan switchPlan, tab switchTabPlan, req switchRequest) switchTabOutcome {
	out := switchTabOutcome{
		PID:           tab.PID,
		TTY:           tab.TTY,
		Project:       tab.Project,
		Account:       tab.Account,
		TurnState:     tab.TurnState,
		AutoSwapState: tab.AutoSwapState,
		WaitReason:    tab.WaitReason,
		Reason:        tab.SkipReason,
	}
	if !tab.Eligible {
		switch tab.SkipReason {
		case "legacy_supervisor_no_manual_switch":
			out.Outcome = "skipped_legacy"
		case "session_state_stale":
			out.Outcome = "skipped_stale"
		default:
			out.Outcome = "skipped_unavailable"
		}
		return out
	}
	if tab.PlannedAction == "unchanged" {
		out.Outcome = "same_account_noop"
		out.Reason = "target_matches_session_email"
		return out
	}
	if req.Scope == switchScopeAllIdle && tab.PlannedAction == "skip" {
		out.Outcome = "skipped_busy"
		return out
	}
	source := firstString(strings.TrimSpace(req.Source), "cli")
	reload := req.ReloadOverride
	if plan.ApplyDisk && !req.SkipDiskSwitch {
		reload = "manual"
	}
	ipcReq := hudipc.SwitchRequest{
		ReloadOverride: reload,
		RequestID:      rand.Text(),
		Action:         "switch",
		AccountKey:     plan.AccountKey,
		TargetEmail:    plan.To,
		Source:         source,
		RequestedAt:    isoTime(autoSwapNow().UTC()),
		Force:          req.Force && req.Scope != switchScopeAllIdle,
	}
	if err := hudipc.WriteSwitchRequest(a.paths.ConfigDir, tab.PID, ipcReq); err != nil {
		out.Outcome = "failed"
		out.Reason = err.Error()
		return out
	}
	sigErr := signalSupervisorManualSwitch(tab.PID)
	if !req.SkipDispatchDebugLog {
		a.logClickDebug(tab.PID, source, "dispatch_switch_supervised", "ok", "", map[string]any{
			"request_id":  ipcReq.RequestID,
			"account_key": plan.AccountKey,
			"alias":       plan.Alias,
			"force":       req.Force,
			"signal_err":  errText(sigErr),
		})
	}
	out.RequestID = ipcReq.RequestID
	out.Outcome = "requested"
	return out
}

// All tabs share one deadline. Older supervisors can accept a request without acknowledging it.
func awaitSwitchAcks(ctx context.Context, dir string, tabs []switchTabOutcome) {
	deadline := time.NewTimer(2 * defaultManualSwitchPollInterval)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		pending := false
		for i := range tabs {
			t := &tabs[i]
			if t.Outcome != "requested" {
				continue
			}
			status := hudipc.ReadSwitchAck(dir, t.PID, t.RequestID)
			if status == "" {
				pending = true
				continue
			}
			t.Outcome = status
			if status == "failed" {
				t.Reason = "supervisor rejected or could not apply the switch"
			}
		}
		if !pending {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-tick.C:
		}
	}
}
