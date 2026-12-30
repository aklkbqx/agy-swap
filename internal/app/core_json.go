package app

import (
	"context"
	"errors"
	"strings"
	"time"
)

type coreAccountJSON struct {
	Slot               int              `json:"slot"`
	Email              string           `json:"email"`
	Name               string           `json:"name"`
	Alias              string           `json:"alias,omitempty"`
	Tier               string           `json:"tier,omitempty"`
	Paid               bool             `json:"paid"`
	Trial              bool             `json:"trial"`
	Unified            bool             `json:"unified,omitempty"`
	TierUnverified     bool             `json:"tier_unverified,omitempty"`
	Active             bool             `json:"active"`
	Protected          bool             `json:"protected,omitempty"`
	Suspended          bool             `json:"suspended,omitempty"`
	VerifyRequired     bool             `json:"verify_required,omitempty"`
	ReauthRequired     bool             `json:"reauth_required,omitempty"`
	Status             string           `json:"status"`
	RemainingPct       *float64         `json:"remaining_pct"`
	UsableRemainingPct *float64         `json:"usable_remaining_pct"`
	LimitingPool       string           `json:"limiting_pool,omitempty"`
	EarliestResetAt    string           `json:"earliest_reset_at,omitempty"`
	ObservedAt         string           `json:"observed_at,omitempty"`
	ModelSummary       string           `json:"model_summary,omitempty"`
	UsableModels       []string         `json:"usable_models,omitempty"`
	DisabledModels     []string         `json:"disabled_models,omitempty"`
	Pools              []map[string]any `json:"pools,omitempty"`
}

func (a *Application) buildCoreAccountJSON(account Account, slot int, email, active, alias string, now time.Time) coreAccountJSON {
	plain := makePalette(false)
	tierInfo := resolveAccountTier(account)
	elig, isIneligible := accountEligibility(account)
	suspended := accountIsSuspended(account)
	verifyReq := isIneligible && !suspended && elig != nil
	reauthReq := isAccountReauthRequired(account)

	item := coreAccountJSON{
		Slot:           slot,
		Email:          email,
		Name:           firstString(account["name"], "Google User"),
		Alias:          alias,
		Tier:           accountTierDisplayLabel(account),
		Paid:           tierInfo.Paid,
		Trial:          tierInfo.Trial,
		Unified:        tierInfo.Unified,
		TierUnverified: tierInfo.UnifiedFallback,
		Active:         strings.EqualFold(active, email),
		Protected:      accountIsProtected(account),
		Suspended:      suspended,
		VerifyRequired: verifyReq,
		ReauthRequired: reauthReq,
		Status:         strings.TrimSpace(accountStatus(account, plain, now)),
		ModelSummary:   accountPositiveModelSummary(account),
		UsableModels:   accountAvailableModels(account, 0),
		DisabledModels: accountDisabledModels(account),
	}
	if snap := getMap(account["quota_snapshot"]); snap != nil {
		item.ObservedAt = getString(snap, "observed_at")
	}
	if rem, group, _, known := snapshotMinimumAt(account, now); known {
		r := rem
		item.RemainingPct = &r
		item.LimitingPool = group
	}
	if reset, ok := nextQuotaReset(account, now); ok {
		item.EarliestResetAt = isoTime(reset)
	}
	stateByID := map[string]effectivePoolState{}

	for _, st := range effectivePoolResetStates(account, now) {
		stateByID[st.ID] = st

	}
	if bestUsable, usableKnown := bestUsableSharedPoolRemainingPctAt(account, now); usableKnown {
		u := bestUsable
		item.UsableRemainingPct = &u

	}
	for _, rg := range quotaGroups(account) {
		g := getMap(rg)
		gid := getString(g, "id")
		gname := getString(g, "name")
		st, hasState := stateByID[strings.ToLower(cleanText(gid))]
		for _, rb := range getSlice(g["buckets"]) {
			b := getMap(rb)
			frac, ok := getFloat(b["remaining_fraction"])
			if !ok {
				continue
			}
			poolEntry := map[string]any{
				"group_id":           gid,
				"group_name":         gname,
				"id":                 getString(b, "id"),
				"name":               getString(b, "name"),
				"window":             getString(b, "window"),
				"remaining_fraction": frac,
				"remaining_pct":      frac * 100,
				"reset_at":           getString(b, "reset_at"),
			}
			if est, _ := b["reset_estimated"].(bool); est {
				poolEntry["reset_estimated"] = true
			}
			if hasState && st.CooldownActive {
				poolEntry["cooldown_active"] = true
				if st.CooldownReason != "" {
					poolEntry["cooldown_reason"] = st.CooldownReason
				}
				if !st.CooldownUntil.IsZero() {
					poolEntry["cooldown_until"] = isoTime(st.CooldownUntil)
				}
			}
			item.Pools = append(item.Pools, poolEntry)
		}
	}
	return item
}

func (a *Application) aliasMapByEmail(settings AppSettings) map[string]string {
	out := make(map[string]string, len(settings.Aliases))
	for alias, email := range settings.Aliases {
		out[strings.ToLower(strings.TrimSpace(email))] = alias
	}
	return out
}

func (a *Application) coreJSONOk(command string, data any, warnings []string) int {
	return a.writeJSON(extendedEnvelope{
		Schema:   stateSchema,
		Command:  command,
		OK:       true,
		Data:     data,
		Warnings: warnings,
	})
}

func (a *Application) coreJSONErr(command string, err error) int {
	a.writeJSON(extendedEnvelope{
		Schema:  stateSchema,
		Command: command,
		OK:      false,
		Error:   err.Error(),
	})
	return 1
}

func (a *Application) cmdListJSON(ctx context.Context, args cliArgs, isLimits bool) int {
	cmdName := "list"
	if isLimits {
		cmdName = "limits"
	}
	accounts, err := a.loadOrSyncAccounts(true)
	if err != nil {
		return a.coreJSONErr(cmdName, err)
	}
	settings, _ := a.loadSettings()
	var warnings []string
	if accounts.Len() > 0 && (args.refresh || isLimits) {
		a.applyQuotaSettings(settings)
		var failures map[string]string
		if args.force && isLimits {
			failures = a.quota.RefreshForceProject(ctx, accounts, nil)
		} else {
			failures = a.quota.Refresh(ctx, accounts, args.refresh, nil)
		}
		for email, failure := range failures {
			warnings = append(warnings, email+": "+failure)
		}
	}
	current := a.credentials.Current(ctx)
	active := a.activeEmail(ctx, accounts, current)
	now := a.renderTime()
	aliasByEmail := a.aliasMapByEmail(settings)
	emails := orderedAccountEmails(accounts)
	rows := make([]coreAccountJSON, 0, len(emails))
	for i, email := range emails {
		rows = append(rows, a.buildCoreAccountJSON(accounts.ByEmail[email], i+1, email, active, aliasByEmail[strings.ToLower(email)], now))
	}
	return a.coreJSONOk(cmdName, map[string]any{
		"active":   active,
		"count":    len(rows),
		"accounts": rows,
	}, warnings)
}

func (a *Application) cmdStatusJSON(ctx context.Context) int {
	current := a.credentials.Current(ctx)
	if current == "" {
		return a.coreJSONOk("status", map[string]any{
			"logged_in": false,
			"active":    nil,
		}, nil)
	}
	accounts, err := a.loadOrSyncAccounts(true)
	if err != nil {
		return a.coreJSONErr("status", err)
	}
	settings, _ := a.loadSettings()
	email := a.activeEmail(ctx, accounts, current)
	aliasByEmail := a.aliasMapByEmail(settings)
	now := a.renderTime()
	if acc, ok := accounts.Get(email); ok {
		slot := 0
		for i, e := range orderedAccountEmails(accounts) {
			if strings.EqualFold(e, email) {
				slot = i + 1
				break
			}
		}
		row := a.buildCoreAccountJSON(acc, slot, email, email, aliasByEmail[strings.ToLower(email)], now)
		return a.coreJSONOk("status", map[string]any{
			"logged_in":      true,
			"managed":        true,
			"active":         row,
			"total_accounts": accounts.Len(),
		}, nil)
	}
	return a.coreJSONOk("status", map[string]any{
		"logged_in":      true,
		"managed":        false,
		"active_email":   email,
		"total_accounts": accounts.Len(),
	}, nil)
}

func (a *Application) cmdSwitchJSON(ctx context.Context, args cliArgs) int {
	accounts, err := a.loadOrSyncAccounts(false)
	if err != nil {
		return a.coreJSONErr("switch", err)
	}
	if accounts.Len() == 0 {
		return a.coreJSONErr("switch", errors.New("no accounts found"))
	}
	if args.account == "" {
		return a.coreJSONErr("switch", errors.New("switch --json requires an account email, alias, or slot"))
	}
	settings, _ := a.loadSettings()
	scope := resolveSwitchScopeFromArgs(args, true)
	req := switchRequest{
		Target:         args.account,
		Scope:          scope,
		TargetPID:      args.pid,
		Source:         "cli",
		Force:          args.force,
		DryRun:         args.dryRun,
		ReloadOverride: reloadOverrideFromArgs(args),
		RefreshQuota:   args.refresh,
		RecordManual:   true,
		ApplyDisk:      scope != switchScopePID,
	}
	plan, err := a.planSwitch(ctx, accounts, settings, req)
	if err != nil {
		return a.coreJSONErr("switch", err)
	}
	if scope == switchScopeAll && !args.dryRun && !args.force && countActiveWorkingTabs(plan.Tabs) > 0 {
		return a.coreJSONErr("switch", errors.New("refusing to switch active session(s) in non-interactive mode (use --force or --all-idle)"))
	}
	res, execErr := a.executeSwitchPlan(ctx, accounts, settings, plan, req)
	if execErr != nil {
		return a.coreJSONErr("switch", execErr)
	}
	payload := map[string]any{
		"switched":    res.Switched,
		"from":        res.From,
		"to":          res.To,
		"name":        res.Name,
		"reload_mode": res.ReloadMode,
		"scope":       string(res.Scope),
	}
	if res.DryRun {
		payload["dry_run"] = true
	}
	if len(res.Tabs) > 0 {
		payload["tabs"] = res.Tabs
	}
	if res.QuotaSummary != "" {
		payload["quota"] = res.QuotaSummary
	}
	return a.coreJSONOk("switch", payload, res.Warnings)
}

func (a *Application) cmdNextJSON(ctx context.Context, args cliArgs) int {
	accounts, err := a.loadOrSyncAccounts(true)
	if err != nil {
		return a.coreJSONErr("next", err)
	}
	if accounts.Len() == 0 {
		return a.coreJSONErr("next", errors.New("no accounts found"))
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.coreJSONErr("next", err)
	}
	a.applyQuotaSettings(settings)
	if settings.Policy.Name == "sticky" {
		settings.Policy.Name = "round-robin"
	}
	active := a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	failures := a.verifyTopCandidatesLazy(ctx, accounts, settings, active, "", args.family, "", true, false, false)
	if failure := failures["store"]; failure != "" {
		return a.coreJSONErr("next", errors.New(failure))
	}
	var warnings []string
	for email, failure := range failures {
		warnings = append(warnings, "quota refresh failed for "+email+": "+failure)
	}
	ranked := rankAccounts(accounts, settings, active, "", args.family, "")
	filtered := make([]recommendation, 0, len(ranked))
	for _, item := range ranked {
		if accountIsProtected(accounts.ByEmail[item.Email]) && !strings.EqualFold(item.Email, active) {
			continue
		}
		filtered = append(filtered, item)
	}
	choice, ok := nextEligible(filtered, active)
	if !ok {
		return a.coreJSONErr("next", errors.New("no eligible account with fresh quota"))
	}
	nextAcc, err := a.recheckRecommendation(ctx, choice.Email, "", args.family, "", false)
	if err != nil {
		return a.coreJSONErr("next", err)
	}
	token, tokenErr := a.accountToken(ctx, nextAcc)
	if tokenErr != nil {
		return a.coreJSONErr("next", tokenErr)
	}
	reloadMode := reloadOverrideFromArgs(args)
	if !a.applyAccountWithMode(ctx, token, choice.Email, reloadMode) {
		return a.coreJSONErr("next", errors.New("failed to rotate account"))
	}
	return a.coreJSONOk("next", map[string]any{
		"switched":      true,
		"from":          active,
		"to":            choice.Email,
		"family":        args.family,
		"remaining_pct": choice.Remaining,
		"reasons":       choice.Reasons,
		"reload_mode":   firstString(reloadMode, settings.IDE.ReloadMode),
	}, warnings)
}
