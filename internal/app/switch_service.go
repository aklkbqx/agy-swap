package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/aklkbqx/agy-swap/v3/internal/hudipc"
)

type switchScope string

const (
	switchScopeDisk    switchScope = "disk"
	switchScopeCurrent switchScope = "current"
	switchScopePID     switchScope = "pid"
	switchScopeAllIdle switchScope = "all-idle"
	switchScopeAll     switchScope = "all"
)

type switchRequest struct {
	Target               string
	AccountKey           string
	Scope                switchScope
	TargetPID            int
	Source               string
	Force                bool
	DryRun               bool
	ReloadOverride       string
	RefreshQuota         bool
	RecordManual         bool
	ApplyDisk            bool
	RequireEligible      bool
	SkipDiskSwitch       bool
	SkipDispatchDebugLog bool
}

type switchTabPlan struct {
	PID           int    `json:"pid"`
	TTY           string `json:"tty,omitempty"`
	Project       string `json:"project,omitempty"`
	CWD           string `json:"cwd,omitempty"`
	Account       string `json:"account,omitempty"`
	TurnState     string `json:"turn_state"`
	AutoSwapState string `json:"autoswap_state"`
	WaitReason    string `json:"wait_reason,omitempty"`
	HasSubagents  bool   `json:"has_subagents,omitempty"`
	Eligible      bool   `json:"eligible"`
	SkipReason    string `json:"skip_reason,omitempty"`
	PlannedAction string `json:"planned_action"`
}

type switchTabOutcome struct {
	RequestID     string `json:"request_id,omitempty"`
	PID           int    `json:"pid"`
	TTY           string `json:"tty,omitempty"`
	Project       string `json:"project,omitempty"`
	Account       string `json:"account,omitempty"`
	TurnState     string `json:"turn_state"`
	AutoSwapState string `json:"autoswap_state"`
	WaitReason    string `json:"wait_reason,omitempty"`
	Outcome       string `json:"outcome"`
	Reason        string `json:"reason,omitempty"`
}

type switchPlan struct {
	From          string
	To            string
	Name          string
	Alias         string
	AccountKey    string
	Scope         switchScope
	ReloadMode    string
	ApplyDisk     bool
	AlreadyUsing  bool
	VerifyWarning string
	Tabs          []switchTabPlan
	account       Account
	token         string
}

type switchResult struct {
	Switched     bool
	DryRun       bool
	From         string
	To           string
	Name         string
	Alias        string
	AccountKey   string
	Scope        switchScope
	ReloadMode   string
	AlreadyUsing bool
	Tabs         []switchTabOutcome
	QuotaSummary string
	Warnings     []string
}

// classifySessionStates separates actual turn activity from paused auto-swap
// status so callers never mistake State="blocked" for an active turn.
func classifySessionStates(rec SessionStateRecord) (turnState, autoSwapState, waitReason string) {
	switch strings.ToLower(strings.TrimSpace(rec.TurnState)) {
	case "idle":
		turnState = "idle"
	case "working":
		turnState = "working"
	case "waiting_user":
		turnState = "waiting_user"
	default:
		turnState = "unknown"
	}
	if strings.EqualFold(strings.TrimSpace(rec.State), "blocked") {
		autoSwapState = "blocked"
	} else {
		autoSwapState = "ok"
	}
	waitReason = strings.TrimSpace(rec.WaitReason)
	if autoSwapState == "blocked" {
		if updated, err := parseUTC(rec.UpdatedAt); err == nil && autoSwapNow().Sub(updated) > blockedStateFreshness {
			autoSwapState, waitReason = "ok", ""
		}
	}
	return turnState, autoSwapState, waitReason
}

func formatAutoSwapTag(autoSwapState, waitReason string) string {
	if autoSwapState == "blocked" && waitReason != "" {
		return "blocked(" + waitReason + ")"
	}
	if autoSwapState == "" {
		return "ok"
	}
	return autoSwapState
}

func sessionProjectFromCWD(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	clean := filepath.Clean(cwd)
	base := filepath.Base(clean)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return clean
	}
	return base
}

func (a *Application) resolveSwitchAccount(req switchRequest, accounts *Accounts, settings AppSettings) (email, alias string, err error) {
	if key := strings.TrimSpace(req.AccountKey); key != "" {
		resolved, al, ok := a.resolveAccountByKeyOrEmail("", key)
		if !ok || resolved == "" {
			return "", "", errors.New("target account not found for key")
		}
		return resolved, al, nil
	}
	target := strings.TrimSpace(req.Target)
	if target == "" {
		return "", "", errors.New("account target is required")
	}
	if resolved, al, ok := a.resolveAccountByKeyOrEmail("", target); ok {
		return resolved, al, nil
	}
	resolved, resolveErr := resolveConfiguredTarget(target, accounts, settings)
	if resolveErr != nil {
		return "", "", resolveErr
	}
	if resolved == "" {
		return "", "", fmt.Errorf("Account '%s' not found", req.Target)
	}
	return resolved, a.resolveAccountAlias(resolved, accounts.ByEmail[resolved], settings), nil
}

func buildSwitchTabPlan(rec SessionStateRecord, targetEmail string, scope switchScope, force bool, eligible bool, skipReason string) switchTabPlan {
	turnState, autoSwapState, waitReason := classifySessionStates(rec)
	plan := switchTabPlan{
		PID:           rec.PID,
		Project:       firstString(rec.Project, sessionProjectFromCWD(rec.CWD)),
		CWD:           rec.CWD,
		Account:       rec.Account,
		TurnState:     turnState,
		AutoSwapState: autoSwapState,
		WaitReason:    waitReason,
		HasSubagents:  rec.HasSubagents,
		Eligible:      eligible,
		SkipReason:    skipReason,
	}
	if !eligible {
		plan.PlannedAction = "skip"
		return plan
	}
	plan.SkipReason = ""
	if targetEmail != "" && strings.EqualFold(rec.Account, targetEmail) {
		plan.PlannedAction = "unchanged"
		return plan
	}
	busy := turnState != "idle" || rec.HasSubagents
	switch scope {
	case switchScopeAllIdle:
		if busy {
			plan.PlannedAction = "skip"
			switch {
			case rec.HasSubagents:
				plan.SkipReason = "subagents_active"
			case turnState == "unknown":
				plan.SkipReason = "turn_state_unknown"
			default:
				plan.SkipReason = "turn_" + turnState
			}
			return plan
		}
		plan.PlannedAction = "switch_now"
	case switchScopeAll, switchScopePID, switchScopeCurrent:
		if busy && !force {
			plan.PlannedAction = "queue_pending"
		} else {
			plan.PlannedAction = "switch_now"
		}
	default:
		plan.PlannedAction = "skip"
	}
	return plan
}

func (a *Application) inspectSwitchTabPlans(scope switchScope, targetPID int, targetEmail string, force bool) []switchTabPlan {
	if scope == switchScopeDisk || scope == "" {
		return nil
	}
	if scope == switchScopePID || scope == switchScopeCurrent {
		if targetPID <= 0 {
			return nil
		}
		_, _, rec, eligible, reason := a.inspectLiveSupervisorSessionForPID(targetPID)
		if !eligible && rec.PID == 0 {
			rec.PID = targetPID
		}
		return []switchTabPlan{buildSwitchTabPlan(rec, targetEmail, scope, force, eligible, reason)}
	}
	liveRecs, err := ReadLiveSessionStates(a.paths)
	if err != nil || len(liveRecs) == 0 {
		return nil
	}
	plans := make([]switchTabPlan, 0, len(liveRecs))
	for _, rec := range liveRecs {
		_, _, checked, eligible, reason := a.inspectLiveSupervisorSessionForPID(rec.PID)
		if checked.PID == 0 {
			checked = rec
		}
		plans = append(plans, buildSwitchTabPlan(checked, targetEmail, scope, force, eligible, reason))
	}
	return plans
}

func (a *Application) planSwitch(ctx context.Context, accounts *Accounts, settings AppSettings, req switchRequest) (switchPlan, error) {
	if accounts == nil || accounts.Len() == 0 {
		return switchPlan{}, errors.New("no accounts found")
	}
	scope := req.Scope
	if scope == "" {
		scope = switchScopeDisk
	}
	email, alias, err := a.resolveSwitchAccount(req, accounts, settings)
	if err != nil {
		return switchPlan{}, err
	}
	account := accounts.ByEmail[email]
	if account == nil {
		return switchPlan{}, fmt.Errorf("target account %s missing from store", email)
	}
	if req.RequireEligible {
		if accountIsSuspended(account) || accountTokenReauthRequired(account) {
			return switchPlan{}, fmt.Errorf("account %s requires re-authentication", email)
		}
		if _, inelig := accountEligibility(account); inelig {
			return switchPlan{}, fmt.Errorf("account %s is ineligible", email)
		}
	}
	token, tokenErr := a.accountToken(ctx, account)
	if tokenErr != nil || strings.TrimSpace(token) == "" {
		if tokenErr != nil {
			return switchPlan{}, fmt.Errorf("failed to read account credential: %w", tokenErr)
		}
		return switchPlan{}, fmt.Errorf("failed to read credentials for %s", email)
	}
	current := ""
	from := ""
	if a.credentials != nil {
		current = a.credentials.Current(ctx)
		from = a.activeEmail(ctx, accounts, current)
	}
	verifyWarning := ""
	if _, verify := accountEligibility(account); verify {
		verifyWarning = fmt.Sprintf("%s requires Google verification before Antigravity can use it", email)
	}
	reloadMode := firstString(strings.TrimSpace(req.ReloadOverride), settings.IDE.ReloadMode)
	return switchPlan{
		From:          from,
		To:            email,
		Name:          firstString(account["name"], "Google User"),
		Alias:         alias,
		AccountKey:    hudipc.AccountKey(email),
		Scope:         scope,
		ReloadMode:    reloadMode,
		ApplyDisk:     req.ApplyDisk,
		AlreadyUsing:  current != "" && tokensMatchCredential(current, token),
		VerifyWarning: verifyWarning,
		Tabs:          a.inspectSwitchTabPlans(scope, req.TargetPID, email, req.Force),
		account:       account,
		token:         token,
	}, nil
}

func (a *Application) executeSwitch(ctx context.Context, req switchRequest) (switchResult, error) {
	accounts, err := a.loadOrSyncAccounts(false)
	if err != nil {
		return switchResult{}, err
	}
	settings, _ := a.loadSettings()
	plan, err := a.planSwitch(ctx, accounts, settings, req)
	if err != nil {
		return switchResult{}, err
	}
	return a.executeSwitchPlan(ctx, accounts, settings, plan, req)
}

func (a *Application) executeSwitchPlan(ctx context.Context, accounts *Accounts, settings AppSettings, plan switchPlan, req switchRequest) (switchResult, error) {
	res := switchResult{
		DryRun:       req.DryRun,
		From:         plan.From,
		To:           plan.To,
		Name:         plan.Name,
		Alias:        plan.Alias,
		AccountKey:   plan.AccountKey,
		Scope:        plan.Scope,
		ReloadMode:   plan.ReloadMode,
		AlreadyUsing: plan.AlreadyUsing,
	}
	if plan.VerifyWarning != "" {
		res.Warnings = append(res.Warnings, plan.VerifyWarning)
	}
	if req.DryRun {
		res.Tabs = make([]switchTabOutcome, 0, len(plan.Tabs))
		for _, tab := range plan.Tabs {
			outcome := "dry_run_" + tab.PlannedAction
			if !tab.Eligible && tab.SkipReason == "legacy_supervisor_no_manual_switch" {
				outcome = "skipped_legacy"
			} else if tab.PlannedAction == "unchanged" {
				outcome = "same_account_noop"
			}
			res.Tabs = append(res.Tabs, switchTabOutcome{
				PID:           tab.PID,
				TTY:           tab.TTY,
				Project:       tab.Project,
				Account:       tab.Account,
				TurnState:     tab.TurnState,
				AutoSwapState: tab.AutoSwapState,
				WaitReason:    tab.WaitReason,
				Outcome:       outcome,
				Reason:        tab.SkipReason,
			})
		}
		res.QuotaSummary = a.switchQuotaSummary(ctx, accounts, settings, plan.account, false)
		return res, nil
	}

	if plan.ApplyDisk && !req.SkipDiskSwitch {
		if !a.applyAccountWithModeManual(ctx, plan.token, plan.To, req.ReloadOverride, req.RecordManual) {
			return res, errors.New("failed to switch account")
		}
		res.Switched = true
		_ = hudipc.WriteLastDiskSwitch(a.paths.ConfigDir, hudipc.LastDiskSwitch{
			AccountKey: plan.AccountKey,
			Alias:      plan.Alias,
			SwitchedAt: isoTime(autoSwapNow().UTC()),
		})
	}

	if len(plan.Tabs) > 0 {
		res.Tabs = make([]switchTabOutcome, 0, len(plan.Tabs))
		for _, tab := range plan.Tabs {
			outcome := a.dispatchSupervisorSwitch(plan, tab, req)
			res.Tabs = append(res.Tabs, outcome)
			if req.Scope == switchScopePID && (!tab.Eligible || outcome.Outcome == "failed") {
				return res, fmt.Errorf("cannot switch session %d: %s", tab.PID, outcome.Reason)
			}
		}
		awaitSwitchAcks(ctx, a.paths.ConfigDir, res.Tabs)
		for _, outcome := range res.Tabs {
			if outcome.Outcome == "failed" && req.Scope == switchScopePID {
				return res, fmt.Errorf("cannot switch session %d: %s", outcome.PID, outcome.Reason)
			}
			if outcome.Outcome == "applied" {
				res.Switched = true
			}
		}
	}
	res.QuotaSummary = a.switchQuotaSummary(ctx, accounts, settings, plan.account, req.RefreshQuota)
	return res, nil
}

func (a *Application) switchQuotaSummary(ctx context.Context, accounts *Accounts, settings AppSettings, account Account, refresh bool) string {
	if account == nil {
		return ""
	}
	if refresh && a.quota != nil && accounts != nil {
		a.applyQuotaSettings(settings)
		_ = a.quota.Refresh(ctx, accounts, true, nil)
		if refreshed, ok := accounts.Get(getString(account, "email")); ok {
			account = refreshed
		}
	}
	rem, pool, reset, known := snapshotMinimum(account)
	tier := accountTierDisplayLabel(account)
	if !known {
		if tier != "" {
			return fmt.Sprintf("%s · quota unknown", tier)
		}
		return "quota unknown"
	}
	parts := []string{}
	if tier != "" {
		parts = append(parts, tier)
	}
	pct := fmt.Sprintf("%.0f%% left", max(0, min(100, rem)))
	if pool != "" {
		pct += " (" + pool + ")"
	}
	parts = append(parts, pct)
	if !reset.IsZero() {
		parts = append(parts, "resets "+reset.Local().Format("15:04"))
	}
	return strings.Join(parts, " · ")
}

func countActiveWorkingTabs(tabs []switchTabPlan) int {
	n := 0
	for _, tab := range tabs {
		if tab.Eligible && tab.PlannedAction != "unchanged" && (tab.TurnState != "idle" || tab.HasSubagents) {
			n++
		}
	}
	return n
}
