package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func (a *Application) applyQuotaSettings(settings AppSettings) {
	if a == nil || a.quota == nil {
		return
	}
	if settings.Quota.MaxConcurrency >= 1 {
		a.quota.setConcurrency(settings.Quota.MaxConcurrency)
	}
	if settings.Quota.ProjectMemoTTLHours >= 1 {
		hours := minInt(168, settings.Quota.ProjectMemoTTLHours)
		a.quota.setProjectMemoTTL(time.Duration(hours) * time.Hour)
	}
}

func (a *Application) cmdList(ctx context.Context, args cliArgs) int {
	accounts, err := a.loadOrSyncAccounts(true)
	if err != nil {
		return a.storeError(err)
	}
	if accounts.Len() == 0 {
		fmt.Fprintf(a.Out, "%sNo accounts added yet. Run 'agy-swap add' to save a Google account.%s\n", a.p.Gray, a.p.Reset)
		return 0
	}
	if args.refresh {
		if settings, loadErr := a.loadSettings(); loadErr == nil {
			a.applyQuotaSettings(settings)
		}
		for email, failure := range a.quota.Refresh(ctx, accounts, true, nil) {
			fmt.Fprintf(a.Err, "Quota refresh failed for %s: %s\n", email, failure)
		}
	}
	return a.renderAccountList(ctx, accounts, args)
}

func (a *Application) cliTierGroupHeader(group accountTierGroup, count int) string {
	ruleFg := firstString(a.p.Track, a.p.Gray)
	labelFg := a.p.muted()
	if group.Paid {
		labelFg = a.p.Bold + a.p.secondary()
	}
	label := fmt.Sprintf("%s (%d)", group.CLILabel, count)
	prefix := ruleFg + "── " + a.p.Reset + labelFg + label + a.p.Reset + " " + ruleFg
	dashCount := maxInt(3, 65-visibleWidth(prefix))
	return prefix + strings.Repeat("─", dashCount) + a.p.Reset
}

func (a *Application) renderAccountListEntry(account Account, slot int, email, active string, args cliArgs, now time.Time) {
	isActive := strings.EqualFold(active, email)
	marker := a.p.Gray + "○" + a.p.Reset
	activeLabel := ""
	if isActive {
		marker = a.p.Green + "●" + a.p.Reset
		activeLabel = " " + a.p.Green + "(Active)" + a.p.Reset
	}
	fmt.Fprintf(a.Out, " %s [%d] %s %s%s%s %s<%s>%s%s\n", marker, slot, avatar(getString(account, "name"), email, a.color), a.p.Bold, getString(account, "name"), a.p.Reset, a.p.Gray, email, a.p.Reset, activeLabel)
	fmt.Fprintf(a.Out, "       ↳ Status: %s\n", accountStatus(account, a.p, now))
	if resolveAccountTier(account).UnifiedFallback {
		fmt.Fprintf(a.Out, "       ↳ %sNote: %s%s\n", a.p.Yellow, unifiedTierUnverifiedNote, a.p.Reset)
	}
	_, verify := accountEligibility(account)
	if !verify && len(quotaGroups(account)) > 0 {
		stateByID := map[string]effectivePoolState{}
		for _, st := range effectivePoolResetStates(account, now) {
			stateByID[st.ID] = st
		}
		for _, rg := range quotaGroups(account) {
			group := getMap(rg)
			fmt.Fprintf(a.Out, "       ↳ %s\n", getString(group, "name"))
			for _, rb := range getSlice(group["buckets"]) {
				bucket := getMap(rb)
				fmt.Fprintf(a.Out, "          %-6s: %s\n", quotaBucketLabel(bucket), formatQuotaBar(bucket, a.p, now, 12))
			}
			gid := strings.ToLower(cleanText(getString(group, "id")))
			if st, ok := stateByID[gid]; ok && st.CooldownActive && (!isPoolFractionUsedUp(st.ReportedFraction) || st.CooldownUntil.After(st.Limiting.resetAt)) {
				wait := st.CooldownUntil.Sub(now)
				if wait < 0 {
					wait = 0
				}
				fmt.Fprintf(a.Out, "          %s↳ Cooldown (%s): retry in %s%s\n", a.p.Yellow, cooldownReasonLabel(st.CooldownReason), formatDuration(wait.Seconds()), a.p.Reset)
			}
		}
	} else if !verify {
		for _, limit := range activeLimits(account, now) {
			if bar := formatCooldownBar(limit.Limit, a.p, now, 12); bar != "" {
				fmt.Fprintf(a.Out, "       ↳ %s: %s · resets in %s\n", getString(limit.Limit, "model"), bar, formatDuration(limit.Remaining.Seconds()))
			}
		}
	}
	if args.verbose {
		if age, ok := quotaAge(account, now); ok {
			fmt.Fprintf(a.Out, "       ↳ Google quota synced %s ago\n", formatDuration(age.Seconds()))
		}
		for _, limit := range activeLimits(account, now) {
			observed, _ := parseUTC(getString(limit.Limit, "observed_at"))
			var source string
			switch getString(limit.Limit, "source") {
			case "manual":
				source = "manual"
			case cooldown429Source:
				source = "auto-swap cooldown after a rate limit"
			default:
				source = "local log " + firstString(limit.Limit["source_file"], "(unknown file)")
			}
			fmt.Fprintf(a.Out, "       ↳ %s: observed %s · source %s\n", getString(limit.Limit, "model"), observed.Format("2006-01-02 15:04:05 UTC"), source)
		}
	}
}

func (a *Application) renderAccountList(ctx context.Context, accounts *Accounts, args cliArgs) int {
	if accounts.Len() == 0 {
		fmt.Fprintf(a.Out, "%sNo accounts added yet. Run 'agy-swap add' to save a Google account.%s\n", a.p.Gray, a.p.Reset)
		return 0
	}
	current := a.credentials.Current(ctx)
	active := a.activeEmail(ctx, accounts, current)
	now := a.renderTime()
	fmt.Fprintf(a.Out, "\n%sMANAGED ACCOUNTS%s\n%s%s%s\n", a.p.Bold, a.p.Reset, a.p.Gray, strings.Repeat("─", 65), a.p.Reset)
	emails := orderedAccountEmails(accounts)
	hasQuota, hasLimits := false, false
	for _, email := range emails {
		account := accounts.ByEmail[email]
		hasQuota = hasQuota || len(quotaGroups(account)) > 0
		hasLimits = hasLimits || len(activeLimits(account, now)) > 0
	}
	if hasQuota {
		fmt.Fprintf(a.Out, "%sQuota comes from Google; grouped models share weekly and optional 5-hour limits.%s\n", a.p.Gray, a.p.Reset)
	} else if hasLimits {
		fmt.Fprintf(a.Out, "%sGoogle usage unavailable; cooldown bars below come from recent local errors.%s\n", a.p.Gray, a.p.Reset)
	}
	sections := groupAccountEmailsByTier(accounts, emails)
	showGroups := shouldShowTierGroupHeaders(sections)
	slot := 0
	for _, sec := range sections {
		if showGroups {
			fmt.Fprintf(a.Out, "%s\n", a.cliTierGroupHeader(sec.Group, len(sec.Emails)))
		}
		for _, email := range sec.Emails {
			slot++
			a.renderAccountListEntry(accounts.ByEmail[email], slot, email, active, args, now)
		}
	}
	fmt.Fprintf(a.Out, "%s%s%s\n\n", a.p.Gray, strings.Repeat("─", 65), a.p.Reset)
	return 0
}

func (a *Application) activeEmail(ctx context.Context, accounts *Accounts, current string) string {
	claimed := localActiveEmail(accounts, current)
	if claimed != "" {
		return claimed
	}
	currentHash := hashToken(current)
	for _, email := range accounts.Order {
		acc := accounts.ByEmail[email]
		if token, err := a.accountToken(ctx, acc); err == nil {
			if token == current || (currentHash != "" && hashToken(token) == currentHash) {
				if getString(acc, "token_hash") == "" && currentHash != "" {
					acc["token_hash"] = currentHash
					_ = a.store.Save(accounts)
				}
				return email
			}
		}
	}
	currentRefresh := tokenRefreshToken(current)
	currentRefreshHash := hashToken(currentRefresh)
	if currentRefresh != "" {
		matchedEmail := ""
		for _, email := range accounts.Order {
			acc := accounts.ByEmail[email]
			if token, err := a.accountToken(ctx, acc); err == nil && tokenRefreshToken(token) == currentRefresh {
				if matchedEmail != "" && !strings.EqualFold(matchedEmail, email) {
					matchedEmail = ""
					break
				}
				matchedEmail = email
			}
		}
		if matchedEmail != "" {
			acc := accounts.ByEmail[matchedEmail]
			if getString(acc, "refresh_hash") == "" && currentRefreshHash != "" {
				acc["refresh_hash"] = currentRefreshHash
				_ = a.store.Save(accounts)
			}
			return matchedEmail
		}
	}
	inner := tokenObject(decodeToken(current))
	if inner != nil {
		if info := a.http.userInfo(ctx, getString(inner, "access_token")); info != nil {
			claimed = normalizeEmail(getString(info, "email"))
		}
	}
	if claimed != "" {
		for _, email := range accounts.Order {
			if strings.EqualFold(email, claimed) {
				return email
			}
		}
	}
	return claimed
}

func localActiveEmail(accounts *Accounts, current string) string {
	if current == "" || accounts == nil {
		return ""
	}
	currentHash := hashToken(current)
	for _, email := range accounts.Order {
		acc := accounts.ByEmail[email]
		if getString(acc, "token_data") == current {
			return email
		}
		if currentHash != "" && getString(acc, "token_hash") == currentHash {
			return email
		}
	}
	claimed := extractEmailHint(current)
	if claimed != "" {
		for _, email := range accounts.Order {
			if strings.EqualFold(email, claimed) {
				return email
			}
		}
		return claimed
	}
	currentRefresh := tokenRefreshToken(current)
	currentRefreshHash := hashToken(currentRefresh)
	if currentRefresh != "" {
		matchedEmail := ""
		for _, email := range accounts.Order {
			acc := accounts.ByEmail[email]
			matched := false
			if currentRefreshHash != "" && getString(acc, "refresh_hash") == currentRefreshHash {
				matched = true
			} else if stored := getString(acc, "token_data"); stored != "" && tokenRefreshToken(stored) == currentRefresh {
				matched = true
			}
			if matched {
				if matchedEmail != "" && !strings.EqualFold(matchedEmail, email) {
					matchedEmail = ""
					break
				}
				matchedEmail = email
			}
		}
		if matchedEmail != "" {
			return matchedEmail
		}
	}
	currentAccess := tokenAccessToken(current)
	if currentAccess != "" {
		matchedEmail := ""
		for _, email := range accounts.Order {
			acc := accounts.ByEmail[email]
			if stored := getString(acc, "token_data"); stored != "" && tokenAccessToken(stored) == currentAccess {
				if matchedEmail != "" && !strings.EqualFold(matchedEmail, email) {
					return ""
				}
				matchedEmail = email
			}
		}
		if matchedEmail != "" {
			return matchedEmail
		}
	}
	return ""
}

func resolveTarget(target string, accounts *Accounts) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" || accounts.Len() == 0 {
		return "", nil
	}
	if number, err := strconv.Atoi(target); err == nil {
		emails := orderedAccountEmails(accounts)
		if number >= 1 && number <= len(emails) {
			return emails[number-1], nil
		}
		return "", nil
	}
	for _, email := range accounts.Order {
		if strings.EqualFold(email, target) {
			return email, nil
		}
	}
	var matches []string
	for _, email := range accounts.Order {
		if strings.Contains(strings.ToLower(email), strings.ToLower(target)) {
			matches = append(matches, email)
		}
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("%w: Account target '%s' matches: %s", errAmbiguous, target, strings.Join(matches, ", "))
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return "", nil
}

func accountCooldown(account Account, now time.Time, family string) (time.Duration, bool) {
	maxWait, found := quotaWait(account, now, family)
	for _, limit := range activeLimits(account, now) {
		if isStaleLogLimitSupersededBySnapshotAt(account, limit.Limit, now) {
			continue
		}
		if limitFamily := getString(limit.Limit, "family"); limitFamily == "" || familiesOverlap(account, limitFamily, family) {
			found = true
			if limit.Remaining > maxWait {
				maxWait = limit.Remaining
			}
		}
	}
	return maxWait, found
}
func selectNext(accounts *Accounts, active, family string) (Account, int) {
	if accounts.Len() == 0 {
		return nil, -1
	}
	activeIndex := -1
	for i, email := range accounts.Order {
		if active != "" && strings.EqualFold(email, active) {
			activeIndex = i
			break
		}
	}
	type candidate struct {
		account Account
		wait    time.Duration
		known   bool
	}
	list := make([]candidate, 0, accounts.Len())
	now := time.Now()
	for offset := 1; offset <= accounts.Len(); offset++ {
		account := accounts.ByEmail[accounts.Order[(activeIndex+offset)%accounts.Len()]]
		if _, ineligible := accountEligibility(account); ineligible {
			continue
		}
		if accountIsProtected(account) || accountTokenReauthRequired(account) {
			continue
		}
		wait, known := accountCooldown(account, now, family)
		list = append(list, candidate{account, wait, known})
	}
	if len(list) == 0 {
		for offset := 1; offset <= accounts.Len(); offset++ {
			account := accounts.ByEmail[accounts.Order[(activeIndex+offset)%accounts.Len()]]
			// Never fall back to suspended (TOS_VIOLATION) or protected accounts.
			if accountIsSuspended(account) || accountIsProtected(account) || accountTokenReauthRequired(account) {
				continue
			}
			wait, known := accountCooldown(account, now, family)
			list = append(list, candidate{account, wait, known})
		}
	}
	if len(list) == 0 {
		return nil, -1
	}
	for _, item := range list {
		if item.known && item.wait == 0 {
			return item.account, 0
		}
	}
	for _, item := range list {
		if !item.known {
			return item.account, -1
		}
	}
	best := list[0]
	for _, item := range list[1:] {
		if item.wait < best.wait {
			best = item
		}
	}
	return best.account, 1
}

// nextEligible picks the best-ranked ready account other than the active one.
// Balanced ranking can put the active account first, and next must move away
// from it; it is kept only when no other account is ready.
func nextEligible(ranked []recommendation, active string) (recommendation, bool) {
	for _, item := range ranked {
		if item.Ready && !strings.EqualFold(item.Email, active) {
			return item, true
		}
	}
	if len(ranked) > 0 && ranked[0].Ready {
		return ranked[0], true
	}
	return recommendation{}, false
}

func reloadOverrideFromArgs(args cliArgs) string {
	switch {
	case args.restartIDE:
		return "app-restart"
	case args.noRestartIDE:
		return "manual"
	default:
		return ""
	}
}

func (a *Application) cmdNext(ctx context.Context, args cliArgs) int {
	stopUpdateCheck := a.startBackgroundUpdateCheck(ctx)
	defer stopUpdateCheck()
	accounts, err := a.loadOrSyncAccounts(true)
	if err != nil {
		return a.storeError(err)
	}
	if accounts.Len() == 0 {
		fmt.Fprintf(a.Out, "%sNo accounts found. Add one with 'agy-swap add' first.%s\n", a.p.Gray, a.p.Reset)
		return 1
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.storeError(err)
	}
	a.applyQuotaSettings(settings)
	// Explicit next advances the rotation; recommendation sticky policy is for reuse.
	if settings.Policy.Name == "sticky" {
		settings.Policy.Name = "round-robin"
	}
	active := a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	failures := a.verifyTopCandidatesLazy(ctx, accounts, settings, active, "", args.family, "", true, false, false)
	if failure := failures["store"]; failure != "" {
		return a.storeError(errors.New(failure))
	}
	for email, failure := range failures {
		fmt.Fprintf(a.Err, "Quota refresh failed for %s: %s\n", email, failure)
	}
	ranked := rankAccounts(accounts, settings, active, "", args.family, "")
	// Never rotate into protected accounts via next.
	filtered := make([]recommendation, 0, len(ranked))
	for _, item := range ranked {
		if accountIsProtected(accounts.ByEmail[item.Email]) && !strings.EqualFold(item.Email, active) {
			continue
		}
		filtered = append(filtered, item)
	}
	choice, ok := nextEligible(filtered, active)
	if !ok {
		fmt.Fprintln(a.Err, "No eligible account with fresh quota; use switch ACCOUNT for an explicit override.")
		return 1
	}
	next, err := a.recheckRecommendation(ctx, choice.Email, "", args.family, "", false)
	if err != nil {
		return a.storeError(err)
	}
	fmt.Fprintf(a.Out, "Rotating to %s...\n", getString(next, "email"))
	token, tokenErr := a.accountToken(ctx, next)
	if tokenErr == nil && a.applyAccountWithMode(ctx, token, getString(next, "email"), reloadOverrideFromArgs(args)) {
		fmt.Fprintf(a.Out, "%s✓ Successfully auto-rotated to %s.%s\n", a.p.Green, getString(next, "email"), a.p.Reset)
		return 0
	}
	fmt.Fprintf(a.Err, "%s✕ Failed to rotate account.%s\n", a.p.Red, a.p.Reset)
	return 1
}

func resolveSwitchScopeFromArgs(args cliArgs, jsonOut bool) switchScope {
	switch {
	case args.allTabs:
		return switchScopeAll
	case args.allIdle:
		return switchScopeAllIdle
	case args.diskOnly:
		return switchScopeDisk
	case args.pid > 0:
		return switchScopePID
	case jsonOut:
		return switchScopeDisk
	default:
		return switchScopeAllIdle
	}
}

func (a *Application) cmdSwitch(ctx context.Context, args cliArgs) int {
	accounts, err := a.loadOrSyncAccounts(false)
	if err != nil {
		return a.storeError(err)
	}
	if accounts.Len() == 0 {
		fmt.Fprintf(a.Out, "%sNo accounts found. Add one with 'agy-swap add' first.%s\n", a.p.Gray, a.p.Reset)
		return 1
	}
	if args.account == "" {
		if a.stdinTTY {
			return a.cmdInteractive(ctx)
		}
		fmt.Fprintf(a.Err, "%sInteractive mode requires TTY.%s\n", a.p.Red, a.p.Reset)
		return 1
	}
	settings, _ := a.loadSettings()
	scope := resolveSwitchScopeFromArgs(args, false)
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
		msg := strings.TrimPrefix(err.Error(), errAmbiguous.Error()+": ")
		fmt.Fprintf(a.Err, "%s%s%s\n", a.p.Red, msg, a.p.Reset)
		return 1
	}
	if args.dryRun {
		res, execErr := a.executeSwitchPlan(ctx, accounts, settings, plan, req)
		if execErr != nil {
			fmt.Fprintf(a.Err, "%s✕ Failed to plan switch: %v.%s\n", a.p.Red, execErr, a.p.Reset)
			return 1
		}
		a.renderSwitchDryRun(res)
		return 0
	}
	if scope == switchScopeAll && !args.force && !a.confirmActiveSwitchTabs(ctx, plan.Tabs) {
		return 1
	}
	fmt.Fprintf(a.Out, "Switching to %s%s%s %s<%s>%s...\n", a.p.Bold, plan.Name, a.p.Reset, a.p.Gray, plan.To, a.p.Reset)
	res, execErr := a.executeSwitchPlan(ctx, accounts, settings, plan, req)
	if execErr != nil {
		fmt.Fprintf(a.Err, "%s✕ Failed to switch account.%s\n", a.p.Red, a.p.Reset)
		return 1
	}
	a.renderSwitchResult(plan, res)
	return 0
}

func (a *Application) cmdSetLimit(_ context.Context, args cliArgs) int {
	accounts, err := a.loadOrSyncAccounts(true)
	if err != nil {
		return a.storeError(err)
	}
	if accounts.Len() == 0 {
		fmt.Fprintf(a.Out, "%sNo accounts found.%s\n", a.p.Gray, a.p.Reset)
		return 1
	}
	settings, _ := a.loadSettings()
	email, err := resolveConfiguredTarget(args.account, accounts, settings)
	if err != nil {
		fmt.Fprintf(a.Err, "%s%s%s\n", a.p.Red, strings.TrimPrefix(err.Error(), errAmbiguous.Error()+": "), a.p.Reset)
		return 1
	}
	if email == "" {
		fmt.Fprintf(a.Err, "%sAccount '%s' not found.%s\n", a.p.Red, args.account, a.p.Reset)
		return 1
	}
	duration, ok := parseDuration(args.duration)
	if !ok {
		fmt.Fprintf(a.Err, "%sInvalid duration format or duration exceeds 7 days.%s\n", a.p.Red, a.p.Reset)
		return 1
	}
	account := accounts.ByEmail[email]
	limits := getMap(account["quota_limits"])
	if limits == nil {
		limits = make(map[string]any)
	}
	key := "manual:" + args.group
	if duration == 0 {
		if args.limitClear && !args.groupSet {
			delete(account, "quota_limits")
		} else {
			delete(limits, key)
			if len(limits) == 0 {
				delete(account, "quota_limits")
			} else {
				account["quota_limits"] = limits
			}
		}
		if err := a.store.Save(accounts); err != nil {
			return a.storeError(err)
		}
		touchPoolWake(a.paths, "limit_cleared")
		fmt.Fprintf(a.Out, "%s✓ Cleared rate limit cooldown for '%s'.%s\n", a.p.Green, email, a.p.Reset)
		return 0
	}
	now := time.Now().UTC()
	name := titleWord(args.group)
	if args.group == "gpt" {
		name = "GPT"
	}
	limits[key] = map[string]any{"model": name, "family": args.group, "reset_at": isoTime(now.Add(duration)), "observed_at": isoTime(now), "source": "manual"}
	account["quota_limits"] = limits
	if err := a.store.Save(accounts); err != nil {
		return a.storeError(err)
	}
	fmt.Fprintf(a.Out, "%s✓ Set %s rate limit cooldown for '%s' (%s).%s\n", a.p.Green, name, email, now.Add(duration).Format("15:04:05 UTC"), a.p.Reset)
	return 0
}

func (a *Application) cmdLimits(ctx context.Context, args cliArgs) int {
	stopUpdateCheck := a.startBackgroundUpdateCheck(ctx)
	defer stopUpdateCheck()
	accounts, err := a.loadOrSyncAccounts(true)
	if err != nil {
		return a.storeError(err)
	}
	var failures map[string]string
	if accounts.Len() > 0 {
		if settings, loadErr := a.loadSettings(); loadErr == nil {
			a.applyQuotaSettings(settings)
		}
		if args.force {
			failures = a.quota.RefreshForceProject(ctx, accounts, nil)
		} else {
			failures = a.quota.Refresh(ctx, accounts, args.refresh, nil)
		}
	}
	code := a.renderAccountList(ctx, accounts, args)
	if len(failures) > 0 {
		if storeFailure := failures["store"]; storeFailure != "" {
			fmt.Fprintf(a.Err, "%sCould not persist refreshed usage: %s%s\n", a.p.Yellow, storeFailure, a.p.Reset)
		}
		accountFailures := len(failures)
		if _, hasStore := failures["store"]; hasStore {
			accountFailures--
		}
		if accountFailures > 0 {
			fmt.Fprintf(a.Err, "%sUsage refresh failed for %d account(s); cached data kept.%s\n", a.p.Yellow, accountFailures, a.p.Reset)
		}
	}
	return code
}

func (a *Application) cmdRemove(ctx context.Context, args cliArgs) int {
	accounts, err := a.loadOrSyncAccounts(false)
	if err != nil {
		return a.storeError(err)
	}
	if accounts.Len() == 0 {
		fmt.Fprintf(a.Out, "%sNo accounts found.%s\n", a.p.Gray, a.p.Reset)
		return 1
	}
	if args.account == "" {
		if a.stdinTTY {
			return a.cmdInteractive(ctx)
		}
		fmt.Fprintf(a.Err, "%sInteractive mode requires TTY.%s\n", a.p.Red, a.p.Reset)
		return 1
	}
	settings, _ := a.loadSettings()
	email, err := resolveConfiguredTarget(args.account, accounts, settings)
	if err != nil {
		fmt.Fprintf(a.Err, "%s%s%s\n", a.p.Red, strings.TrimPrefix(err.Error(), errAmbiguous.Error()+": "), a.p.Reset)
		return 1
	}
	if email == "" {
		fmt.Fprintf(a.Err, "%sAccount '%s' not found.%s\n", a.p.Red, args.account, a.p.Reset)
		return 1
	}
	confirmed := args.force
	if !confirmed {
		answer, readErr := a.readLine(ctx, fmt.Sprintf("Are you sure you want to remove '%s'? [y/N]: ", email))
		if readErr != nil {
			fmt.Fprintln(a.Out, "Cancelled.")
			return 1
		}
		yes, ok := parseYesNo(answer, false)
		confirmed = ok && yes
	}
	if confirmed {
		ref := getString(accounts.ByEmail[email], "secret_ref")
		accounts.Delete(email)
		if err := a.store.Save(accounts); err != nil {
			return a.storeError(err)
		}
		if ref != "" && a.vault != nil {
			_ = a.vault.Delete(context.Background(), ref)
		}
		fmt.Fprintf(a.Out, "%s✓ Removed account '%s'.%s\n", a.p.Green, email, a.p.Reset)
	}
	return 0
}

func (a *Application) cmdStatus(ctx context.Context) int {
	current := a.credentials.Current(ctx)
	if current == "" {
		fmt.Fprintf(a.Out, "%sStatus: Not logged in%s\n", a.p.Gray, a.p.Reset)
		return 0
	}
	accounts, err := a.loadOrSyncAccounts(true)
	if err != nil {
		return a.storeError(err)
	}
	email := a.activeEmail(ctx, accounts, current)
	if account, ok := accounts.Get(email); ok {
		fmt.Fprintf(a.Out, "Active Account: %s %s● %s%s %s<%s>%s\n", avatar(getString(account, "name"), email, a.color), a.p.Green, getString(account, "name"), a.p.Reset, a.p.Gray, email, a.p.Reset)
		fmt.Fprintf(a.Out, "Status: %s\n", accountStatus(account, a.p, time.Now()))
		if resolveAccountTier(account).UnifiedFallback {
			fmt.Fprintf(a.Out, "Note: %s%s%s\n", a.p.Yellow, unifiedTierUnverifiedNote, a.p.Reset)
		}
		return 0
	}
	if email == "" {
		email = "Unknown Session"
	}
	fmt.Fprintf(a.Out, "Active Account: %s● %s%s %s(Unsaved in agy-swap)%s\n", a.p.Yellow, email, a.p.Reset, a.p.Gray, a.p.Reset)
	return 0
}

func (a *Application) cmdLogout(ctx context.Context) int {
	current := a.credentials.Current(ctx)
	if !a.credentials.Clear(ctx) {
		fmt.Fprintf(a.Err, "%s✕ Could not clear every active credential store.%s\n", a.p.Red, a.p.Reset)
		return 1
	}
	if current != "" {
		fmt.Fprintf(a.Out, "%s✓ Logged out and removed active OAuth credentials.%s\n", a.p.Green, a.p.Reset)
	} else {
		fmt.Fprintf(a.Out, "%sAlready logged out; removed any stale credential files.%s\n", a.p.Gray, a.p.Reset)
	}
	return 0
}
