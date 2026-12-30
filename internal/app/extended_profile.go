package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func (a *Application) cmdConfig(opts extendedOptions, positional []string) int {
	sub := "show"
	if len(positional) > 0 {
		sub = positional[0]
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("config", opts, err)
	}
	switch sub {
	case "show":
		if opts.JSON {
			return a.extendedResult("config show", opts, settings, nil)
		}
		data, _ := json.MarshalIndent(settings, "", "  ")
		fmt.Fprintln(a.Out, string(data))
		return 0
	case "path":
		if opts.JSON {
			return a.extendedResult("config path", opts, map[string]any{"path": a.paths.Settings}, nil)
		}
		fmt.Fprintln(a.Out, a.paths.Settings)
		return 0
	case "reset":
		if !opts.Force {
			return a.extendedError("config reset", opts, errors.New("rerun with --force to reset configuration"))
		}
		if err := a.store.SaveSettings(defaultSettings()); err != nil {
			return a.extendedError("config reset", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("config reset", opts, defaultSettings(), nil)
		}
		fmt.Fprintln(a.Out, "Configuration reset.")
		return 0
	case "set":
		if len(positional) < 3 {
			return a.extendedError("config set", opts, errors.New("usage: config set KEY VALUE"))
		}
		if err := setConfigValue(&settings, positional[1], positional[2]); err != nil {
			return a.extendedError("config set", opts, err)
		}
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("config set", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("config set", opts, settings, nil)
		}
		fmt.Fprintf(a.Out, "Set %s.\n", positional[1])
		return 0
	default:
		return a.extendedError("config", opts, fmt.Errorf("unknown subcommand %q", sub))
	}
}

func (a *Application) cmdAlias(opts extendedOptions, positional []string) int {
	sub := "list"
	if len(positional) > 0 {
		sub = positional[0]
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("alias", opts, err)
	}
	switch sub {
	case "list":
		if opts.JSON {
			return a.extendedResult("alias list", opts, settings.Aliases, nil)
		}
		keys := make([]string, 0, len(settings.Aliases))
		for key := range settings.Aliases {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(a.Out, "%s -> %s\n", key, settings.Aliases[key])
		}
		return 0
	case "set":
		if len(positional) < 3 {
			return a.extendedError("alias set", opts, errors.New("usage: alias set NAME ACCOUNT"))
		}
		if err := validateAliasName(positional[1]); err != nil {
			return a.extendedError("alias set", opts, err)
		}
		settings.Aliases[positional[1]] = positional[2]
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("alias set", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("alias set", opts, map[string]string{"name": positional[1], "target": positional[2]}, nil)
		}
		fmt.Fprintf(a.Out, "Alias %s -> %s\n", positional[1], positional[2])
		return 0
	case "remove", "rm":
		if len(positional) < 2 {
			return a.extendedError("alias remove", opts, errors.New("usage: alias remove NAME"))
		}
		delete(settings.Aliases, positional[1])
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("alias remove", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("alias remove", opts, map[string]any{"name": positional[1], "removed": true}, nil)
		}
		return 0
	default:
		return a.extendedError("alias", opts, fmt.Errorf("unknown subcommand %q", sub))
	}
}

func (a *Application) cmdTag(opts extendedOptions, positional []string) int {
	sub := "list"
	if len(positional) > 0 {
		sub = positional[0]
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("tag", opts, err)
	}
	accounts, err := a.store.Load(false)
	if err != nil {
		return a.extendedError("tag", opts, err)
	}
	switch sub {
	case "list":
		if opts.JSON {
			return a.extendedResult("tag list", opts, settings.Tags, nil)
		}
		keys := make([]string, 0, len(settings.Tags))
		for key := range settings.Tags {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(a.Out, "%s: %s\n", key, strings.Join(settings.Tags[key], ", "))
		}
		return 0
	case "set":
		if len(positional) < 3 {
			return a.extendedError("tag set", opts, errors.New("usage: tag set ACCOUNT TAG [TAG...]"))
		}
		email, resolveErr := resolveConfiguredTarget(positional[1], accounts, settings)
		if resolveErr != nil || email == "" {
			if resolveErr == nil {
				resolveErr = errors.New("account not found")
			}
			return a.extendedError("tag set", opts, resolveErr)
		}
		tags := uniqueClean(positional[2:])
		settings.Tags[email] = tags
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("tag set", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("tag set", opts, map[string]any{"email": email, "tags": tags}, nil)
		}
		fmt.Fprintf(a.Out, "%s: %s\n", email, strings.Join(tags, ", "))
		return 0
	case "remove", "rm":
		if len(positional) < 2 {
			return a.extendedError("tag remove", opts, errors.New("usage: tag remove ACCOUNT"))
		}
		email, resolveErr := resolveConfiguredTarget(positional[1], accounts, settings)
		if resolveErr != nil || email == "" {
			if resolveErr == nil {
				resolveErr = errors.New("account not found")
			}
			return a.extendedError("tag remove", opts, resolveErr)
		}
		delete(settings.Tags, email)
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("tag remove", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("tag remove", opts, map[string]any{"email": email, "removed": true}, nil)
		}
		return 0
	default:
		return a.extendedError("tag", opts, fmt.Errorf("unknown subcommand %q", sub))
	}
}

func uniqueClean(values []string) []string {
	seen := map[string]bool{}
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = cleanText(value)
		if value != "" && !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	sort.Strings(result)
	return result
}

func containsStringValue(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (a *Application) cmdProfile(opts extendedOptions, positional []string) int {
	sub := "list"
	if len(positional) > 0 {
		sub = positional[0]
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("profile", opts, err)
	}
	accounts, err := a.store.Load(false)
	if err != nil {
		return a.extendedError("profile", opts, err)
	}
	switch sub {
	case "list":
		if opts.JSON {
			return a.extendedResult("profile list", opts, settings.Profiles, nil)
		}
		keys := make([]string, 0, len(settings.Profiles))
		for key := range settings.Profiles {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			profile := settings.Profiles[key]
			fmt.Fprintf(a.Out, "%s -> %s", key, profile.Account)
			if profile.Family != "" {
				fmt.Fprintf(a.Out, " [%s]", profile.Family)
			}
			fmt.Fprintln(a.Out)
		}
		return 0
	case "show":
		if len(positional) < 2 {
			return a.extendedError("profile show", opts, errors.New("usage: profile show NAME"))
		}
		profile, ok := settings.Profiles[positional[1]]
		if !ok {
			return a.extendedError("profile show", opts, errors.New("profile not found"))
		}
		if opts.JSON {
			return a.extendedResult("profile show", opts, profile, nil)
		}
		data, _ := json.MarshalIndent(profile, "", "  ")
		fmt.Fprintln(a.Out, string(data))
		return 0
	case "set":
		if len(positional) < 3 {
			return a.extendedError("profile set", opts, errors.New("usage: profile set NAME ACCOUNT [--family FAMILY] [--policy sticky|balanced|round-robin] [--reserve ACCOUNT,...] [--threshold PERCENT]"))
		}
		name := cleanText(positional[1])
		if err := validateAliasName(name); err != nil {
			return a.extendedError("profile set", opts, err)
		}
		email, resolveErr := resolveConfiguredTarget(positional[2], accounts, settings)
		if resolveErr != nil || email == "" {
			if resolveErr == nil {
				resolveErr = errors.New("account not found")
			}
			return a.extendedError("profile set", opts, resolveErr)
		}
		profile := settings.Profiles[name]
		profile.Account = email
		if opts.Policy != "" {
			profile.Policy = opts.Policy
		}
		if opts.ReservesSet {
			profile.ReserveAccounts = nil
			for _, target := range opts.Reserves {
				reserve, err := resolveConfiguredTarget(target, accounts, settings)
				if err != nil || reserve == "" {
					return a.extendedError("profile set", opts, errors.New("reserve account not found"))
				}
				profile.ReserveAccounts = append(profile.ReserveAccounts, reserve)
			}
		}
		if opts.Family != "" {
			profile.Family = opts.Family
		}
		if profile.Policy == "" {
			profile.Policy = settings.Policy.Name
		}
		if opts.Threshold >= 0 {
			profile.NotifyThreshold = opts.Threshold
			profile.NotifyThresholdSet = true
		}
		settings.Profiles[name] = profile
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("profile set", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("profile set", opts, map[string]any{"name": name, "profile": profile}, nil)
		}
		fmt.Fprintf(a.Out, "%s -> %s\n", name, email)
		return 0
	case "remove", "rm":
		if len(positional) < 2 {
			return a.extendedError("profile remove", opts, errors.New("usage: profile remove NAME"))
		}
		name := positional[1]
		delete(settings.Profiles, name)
		pruned := settings.Bindings[:0]
		for _, binding := range settings.Bindings {
			if binding.Profile != name {
				pruned = append(pruned, binding)
			}
		}
		settings.Bindings = pruned
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("profile remove", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("profile remove", opts, map[string]any{"name": name, "removed": true}, nil)
		}
		return 0
	default:
		return a.extendedError("profile", opts, fmt.Errorf("unknown subcommand %q", sub))
	}
}

func evalSymlinksClosest(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	var tail []string
	cur := path
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(path)
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Clean(filepath.Join(parts...))
		}
	}
}

func cleanBindingPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if absolute, err := filepath.Abs(path); err == nil {
		return evalSymlinksClosest(filepath.Clean(absolute))
	}
	return evalSymlinksClosest(filepath.Clean(path))
}

func (a *Application) cmdBind(opts extendedOptions, positional []string) int {
	sub := "list"
	if len(positional) > 0 {
		sub = positional[0]
	}
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("bind", opts, err)
	}
	switch sub {
	case "list":
		if opts.JSON {
			return a.extendedResult("bind list", opts, settings.Bindings, nil)
		}
		for _, binding := range settings.Bindings {
			fmt.Fprintf(a.Out, "%s -> %s (%s)\n", binding.Path, binding.Profile, binding.Mode)
		}
		return 0
	case "set":
		if len(positional) < 3 {
			return a.extendedError("bind set", opts, errors.New("usage: bind set PATH PROFILE [--mode MODE]"))
		}
		path := cleanBindingPath(positional[1])
		if path == "" {
			return a.extendedError("bind set", opts, errors.New("path is required"))
		}
		if _, ok := settings.Profiles[positional[2]]; !ok {
			return a.extendedError("bind set", opts, errors.New("profile not found"))
		}
		mode := firstString(opts.Mode, "prompt")
		if !oneOf(mode, "prompt", "recommend", "auto", "disabled") {
			return a.extendedError("bind set", opts, errors.New("mode must be prompt, recommend, auto, or disabled"))
		}
		replaced := false
		for i := range settings.Bindings {
			if settings.Bindings[i].Path == path {
				settings.Bindings[i] = Binding{Path: path, Profile: positional[2], Mode: mode}
				replaced = true
			}
		}
		if !replaced {
			settings.Bindings = append(settings.Bindings, Binding{Path: path, Profile: positional[2], Mode: mode})
		}
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("bind set", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("bind set", opts, Binding{Path: path, Profile: positional[2], Mode: mode}, nil)
		}
		fmt.Fprintf(a.Out, "%s -> %s (%s)\n", path, positional[2], mode)
		return 0
	case "resolve":
		if len(positional) < 2 {
			return a.extendedError("bind resolve", opts, errors.New("usage: bind resolve PATH"))
		}
		path := cleanBindingPath(positional[1])
		best := resolveBinding(settings, path)
		if best.Path == "" {
			return a.extendedError("bind resolve", opts, errors.New("no binding matches path"))
		}
		if opts.JSON {
			return a.extendedResult("bind resolve", opts, best, nil)
		}
		fmt.Fprintf(a.Out, "%s -> %s (%s)\n", best.Path, best.Profile, best.Mode)
		return 0
	case "remove", "rm":
		if len(positional) < 2 {
			return a.extendedError("bind remove", opts, errors.New("usage: bind remove PATH"))
		}
		path := cleanBindingPath(positional[1])
		filtered := settings.Bindings[:0]
		for _, binding := range settings.Bindings {
			if binding.Path != path {
				filtered = append(filtered, binding)
			}
		}
		settings.Bindings = filtered
		if err := a.store.SaveSettings(settings); err != nil {
			return a.extendedError("bind remove", opts, err)
		}
		if opts.JSON {
			return a.extendedResult("bind remove", opts, map[string]any{"path": path, "removed": true}, nil)
		}
		return 0
	default:
		return a.extendedError("bind", opts, fmt.Errorf("unknown subcommand %q", sub))
	}
}

func (a *Application) cmdUnbind(opts extendedOptions, positional []string) int {
	positional = append([]string{"remove"}, positional...)
	return a.cmdBind(opts, positional)
}

type recommendation struct {
	Email           string   `json:"email"`
	Name            string   `json:"name"`
	Score           int      `json:"score"`
	Ready           bool     `json:"ready"`
	Remaining       float64  `json:"remaining_pct"`
	UsableRemaining *float64 `json:"usable_remaining_pct,omitempty"`
	Paid            bool     `json:"paid"`
	Trial           bool     `json:"trial,omitempty"`
	Restricted      bool     `json:"restricted,omitempty"`
	ModelSummary    string   `json:"model_summary,omitempty"`
	Wait            string   `json:"wait,omitempty"`
	Family          string   `json:"family,omitempty"`
	Reasons         []string `json:"reasons"`
}

func accountRemaining(account Account, family string) (float64, bool, string) {
	return accountRemainingAt(account, family, time.Time{})
}

func accountRemainingAt(account Account, family string, now time.Time) (float64, bool, string) {
	groups := quotaGroupHealthsAt(account, now)
	var limiting *quotaGroupHealth
	for i := range groups {
		group := &groups[i]
		if !poolInFamily(account, group.id, family) {
			continue
		}
		if limiting == nil || group.fraction < limiting.fraction {
			limiting = group
		}
	}
	if limiting != nil {
		return limiting.fraction * 100, true, limiting.id
	}
	return 0, false, ""
}

func (a *Application) buildRecommendations(ctx context.Context, accounts *Accounts, settings AppSettings, profileName, family, tag string) []recommendation {
	active := ""
	if a.credentials != nil {
		active = a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
	}
	return rankAccounts(accounts, settings, active, profileName, family, tag)
}

func candidateStaleWindow(settings AppSettings) time.Duration {
	if settings.Quota.CandidateStaleSeconds >= 60 {
		return time.Duration(settings.Quota.CandidateStaleSeconds) * time.Second
	}
	return 10 * time.Minute
}

// A named profile is an allowlist, even when its reserve list is empty.
func inRecommendationScope(settings AppSettings, profileName, tag, email string) bool {
	if tag != "" && !containsStringValue(settings.Tags[email], tag) {
		return false
	}
	if profileName == "" {
		return true
	}
	profile, ok := settings.Profiles[profileName]
	return ok && (strings.EqualFold(email, profile.Account) || containsStringValue(profile.ReserveAccounts, email))
}

// scopedEligibleEmails returns only accounts matching profile/tag that are not
// already known to be suspended or awaiting Google verification.
func scopedEligibleEmails(accounts *Accounts, settings AppSettings, profileName, tag string) []string {
	if accounts == nil {
		return nil
	}
	var out []string
	for _, email := range accounts.Order {
		if !inRecommendationScope(settings, profileName, tag, email) {
			continue
		}
		account := accounts.ByEmail[email]
		if _, ineligible := accountEligibility(account); ineligible {
			continue
		}
		out = append(out, email)
	}
	return out
}

// rankAccounts orders accounts for a policy relative to the active account:
// ready accounts first, then profile primaries before reserves, then score.
func rankAccounts(accounts *Accounts, settings AppSettings, active, profileName, family, tag string) []recommendation {
	policy := settings.Policy.Name
	profile, hasProfile := settings.Profiles[profileName]
	if hasProfile {
		if family == "" {
			family = profile.Family
		}
		if profile.Policy != "" {
			policy = profile.Policy
		}
	}
	if family == "" {
		family = settings.Policy.PreferFamily
	}
	staleWindow := candidateStaleWindow(settings)
	result := make([]recommendation, 0, accounts.Len())
	now := time.Now().UTC()
	activeIndex := -1
	for i, email := range accounts.Order {
		if strings.EqualFold(email, active) {
			activeIndex = i
		}
	}
	for index, email := range accounts.Order {
		if !inRecommendationScope(settings, profileName, tag, email) {
			continue
		}
		account := accounts.ByEmail[email]
		if settings.AutoSwap.ExcludeFreeTier && accountIsFreeTier(account) {
			continue
		}
		tierInfo := resolveAccountTier(account)
		restricted := catalogLooksRestricted(account) || accountExcludesThirdParty(account)
		usablePct, usableKnown := bestUsableSharedPoolRemainingPctAt(account, now)
		remaining, known, group := accountRemainingAt(account, family, now)
		wait, waitKnown := accountCooldown(account, now, family)
		age, ageKnown := candidateQuotaAge(account, now)
		elig, ineligible := accountEligibility(account)
		isSuspended := ineligible && elig.Suspended
		isProtected := accountIsProtected(account)
		item := recommendation{
			Email:        email,
			Name:         getString(account, "name"),
			Remaining:    remaining,
			Paid:         tierInfo.Paid,
			Trial:        tierInfo.Trial,
			Restricted:   restricted,
			ModelSummary: accountPositiveModelSummary(account),
			Family:       group,
			Reasons:      []string{},
		}
		if usableKnown {
			u := usablePct
			item.UsableRemaining = &u
		}
		if accountTokenReauthRequired(account) {
			item.Reasons = append(item.Reasons, "sign in required")
		}
		item.Ready = !ineligible && !accountTokenReauthRequired(account) && (!isProtected || strings.EqualFold(email, active)) && known && ageKnown && age <= staleWindow && (!waitKnown || wait <= 0) && remaining > 0 && remaining >= float64(settings.Policy.MinRemainingPct)
		if isSuspended {
			item.Reasons = append(item.Reasons, "account suspended (TOS)")
		} else if ineligible {
			item.Reasons = append(item.Reasons, "needs Google verification")
		}
		if isProtected {
			item.Reasons = append(item.Reasons, "protected account")
		}
		if oneOf(strings.ToLower(strings.TrimSpace(family)), "claude", "gpt", "third_party", "3p") && accountExcludesThirdParty(account) {
			item.Reasons = append(item.Reasons, "Claude/GPT not included in plan")
		}
		if known {
			item.Reasons = append(item.Reasons, fmt.Sprintf("%s has %.1f%% remaining", group, remaining))
		} else {
			item.Reasons = append(item.Reasons, "quota unknown")
		}
		if !ageKnown || age > staleWindow {
			item.Reasons = append(item.Reasons, "quota needs refresh")
		}
		if remaining < float64(settings.Policy.MinRemainingPct) {
			item.Reasons = append(item.Reasons, "below policy reserve")
		}
		if waitKnown && wait > 0 {
			item.Wait = formatDuration(wait.Seconds())
			item.Reasons = append(item.Reasons, "cooldown for "+item.Wait)
		}
		item.Score = int(remaining)
		if isSuspended {
			item.Score -= 2000
		} else if ineligible {
			item.Score -= 1000
		}
		switch policy {
		case "sticky":
			preferred := active
			if hasProfile {
				preferred = profile.Account
			}
			if strings.EqualFold(email, preferred) {
				item.Score += 200
				item.Reasons = append(item.Reasons, "sticky account preference")
			}
		case "round-robin":
			item.Score = accounts.Len() - (index-activeIndex-1+accounts.Len())%accounts.Len()
			item.Reasons = append(item.Reasons, "next in account rotation")
		}
		if hasProfile && containsStringValue(profile.ReserveAccounts, email) {
			item.Reasons = append(item.Reasons, "reserve account")
		}
		result = append(result, item)
	}
	wantFam := strings.TrimSpace(family)
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].Ready != result[j].Ready {
			return result[i].Ready
		}
		if hasProfile {
			ir, jr := containsStringValue(profile.ReserveAccounts, result[i].Email), containsStringValue(profile.ReserveAccounts, result[j].Email)
			if ir != jr {
				return !ir
			}
		}
		if result[i].Ready {
			if wantFam == "" && result[i].Restricted != result[j].Restricted {
				return !result[i].Restricted
			}
			if result[i].Paid != result[j].Paid {
				return result[i].Paid
			}
			if result[i].Trial != result[j].Trial {
				return !result[i].Trial
			}
		} else {
			// Keep eligible !Ready candidates ahead of verify (-1000) / suspended (-2000),
			// then rank by best usable pool percentage before aggregate Score.
			if (result[i].Score >= -500) != (result[j].Score >= -500) {
				return result[i].Score >= -500
			}
			ui, uj := result[i].Remaining, result[j].Remaining
			if result[i].UsableRemaining != nil {
				ui = *result[i].UsableRemaining
			}
			if result[j].UsableRemaining != nil {
				uj = *result[j].UsableRemaining
			}
			if ui != uj {
				return ui > uj
			}
		}
		return result[i].Score > result[j].Score
	})
	return result
}

// verifyTopCandidatesLazy lazily refreshes stale/unverified candidates in
// ranked order and stops as soon as a verified ready candidate is confirmed,
// hoisting persistence to 1 hot-cache write instead of force-sweeping all accounts.
func (a *Application) verifyTopCandidatesLazy(
	ctx context.Context,
	accounts *Accounts,
	settings AppSettings,
	active, profileName, family, tag string,
	preferNonActive, forceTop, clearOnFailure bool,
) map[string]string {
	failures := make(map[string]string)
	if a == nil || a.quota == nil || accounts == nil || accounts.Len() == 0 {
		return failures
	}
	a.applyQuotaSettings(settings)
	ranked := rankAccounts(accounts, settings, active, profileName, family, tag)
	ordered := orderLazyCandidateEmails(accounts, ranked, active, preferNonActive)
	if len(ordered) == 0 {
		return failures
	}
	effFamily := effectiveRecommendationFamily(settings, profileName, family)
	staleWindow := candidateStaleWindow(settings)
	now := time.Now().UTC()
	batch := a.quota.newRefreshBatch(accounts)
	forced := false
	for _, email := range ordered {
		if ctx.Err() != nil {
			break
		}
		acc := accounts.ByEmail[email]
		if acc == nil {
			continue
		}
		age, hasSnap := candidateQuotaAge(acc, now)
		needRefresh := !hasSnap || age > staleWindow || (forceTop && !forced)
		if needRefresh {
			forced = true
			if err := batch.refreshOne(ctx, email, false, false); err != nil {
				failures[email] = err.Error()
				if clearOnFailure {
					delete(accounts.ByEmail[email], "quota_snapshot")
				}
				continue
			}
			now = time.Now().UTC()
		}
		if candidateAccountReady(accounts.ByEmail[email], settings, effFamily, staleWindow, now) {
			if !preferNonActive || !strings.EqualFold(email, active) {
				break
			}
		}
	}
	if flushErrs := batch.flush(ctx); flushErrs["store"] != "" {
		failures["store"] = flushErrs["store"]
	}
	return failures
}

func effectiveRecommendationFamily(settings AppSettings, profileName, family string) string {
	if family == "" {
		if profile, ok := settings.Profiles[profileName]; ok && profile.Family != "" {
			family = profile.Family
		}
	}
	if family == "" {
		family = settings.Policy.PreferFamily
	}
	return family
}

func orderLazyCandidateEmails(accounts *Accounts, ranked []recommendation, active string, preferNonActive bool) []string {
	var primary, deferred []string
	for _, item := range ranked {
		acc := accounts.ByEmail[item.Email]
		if acc == nil {
			continue
		}
		if _, ineligible := accountEligibility(acc); ineligible {
			continue
		}
		isActive := strings.EqualFold(item.Email, active)
		if accountTokenReauthRequired(acc) || (accountIsProtected(acc) && !isActive) {
			continue
		}
		if preferNonActive && isActive {
			deferred = append(deferred, item.Email)
			continue
		}
		primary = append(primary, item.Email)
	}
	return append(primary, deferred...)
}

func candidateAccountReady(account Account, settings AppSettings, family string, staleWindow time.Duration, now time.Time) bool {
	if account == nil || accountTokenReauthRequired(account) || accountIsProtected(account) || (settings.AutoSwap.ExcludeFreeTier && accountIsFreeTier(account)) {
		return false
	}
	if _, ineligible := accountEligibility(account); ineligible {
		return false
	}
	remaining, known, _ := accountRemainingAt(account, family, now)
	wait, waitKnown := accountCooldown(account, now, family)
	age, ageKnown := candidateQuotaAge(account, now)
	return known && ageKnown && age <= staleWindow && (!waitKnown || wait <= 0) && remaining > 0 && remaining >= float64(settings.Policy.MinRemainingPct)
}

func (a *Application) cmdRecommend(ctx context.Context, opts extendedOptions, positional []string) int {
	settings, err := a.loadSettings()
	if err != nil {
		return a.extendedError("recommend", opts, err)
	}
	a.applyQuotaSettings(settings)
	accounts, err := a.store.Load(true)
	if err != nil {
		return a.extendedError("recommend", opts, err)
	}
	if accounts.Len() == 0 {
		return a.extendedError("recommend", opts, errors.New("no accounts found"))
	}
	profile := opts.Profile
	if profile == "" && len(positional) > 0 {
		profile = positional[0]
	}
	if profile != "" {
		if _, ok := settings.Profiles[profile]; !ok {
			return a.extendedError("recommend", opts, errors.New("profile not found"))
		}
	}
	if opts.Refresh || opts.Apply {
		active := ""
		if a.credentials != nil {
			active = a.activeEmail(ctx, accounts, a.credentials.Current(ctx))
		}
		failures := a.verifyTopCandidatesLazy(ctx, accounts, settings, active, profile, opts.Family, opts.Tag, false, opts.Refresh, true)
		if failure := failures["store"]; failure != "" {
			return a.extendedError("recommend", opts, errors.New(failure))
		}
	}
	recommendations := a.buildRecommendations(ctx, accounts, settings, profile, opts.Family, opts.Tag)
	if len(recommendations) == 0 {
		return a.extendedError("recommend", opts, errors.New("no recommendation available"))
	}
	if opts.Apply {
		if !settings.Policy.AllowApply {
			return a.extendedError("recommend", opts, errors.New("policy.allow_apply is false; set it explicitly before applying a recommendation"))
		}
		if !recommendations[0].Ready {
			return a.extendedError("recommend", opts, errors.New("no eligible account with fresh quota above the policy reserve"))
		}
		chosen, err := a.recheckRecommendation(ctx, recommendations[0].Email, profile, opts.Family, opts.Tag, true)
		if err != nil {
			return a.extendedError("recommend", opts, err)
		}
		token, tokenErr := a.accountToken(ctx, chosen)
		if tokenErr != nil || !a.applyAccount(ctx, token, recommendations[0].Email) {
			if tokenErr == nil {
				tokenErr = errors.New("credential apply failed")
			}
			return a.extendedError("recommend", opts, tokenErr)
		}
	}
	if opts.JSON {
		return a.extendedResult("recommend", opts, map[string]any{"profile": profile, "selected": recommendations[0], "candidates": recommendations, "applied": opts.Apply}, nil)
	}
	for i, item := range recommendations {
		marker := " "
		if i == 0 {
			marker = "*"
		}
		fmt.Fprintf(a.Out, "%s %s  %-30s  %3.0f%%  %s\n", marker, item.Email, item.Name, item.Remaining, strings.Join(item.Reasons, "; "))
	}
	return 0
}

// Prompts and network refreshes may outlive the settings and account snapshot
// used for ranking. Check the chosen identity against current state before use.
func (a *Application) recheckRecommendation(ctx context.Context, email, profile, family, tag string, requireApply bool) (Account, error) {
	settings, err := a.loadSettings()
	if err != nil {
		return nil, err
	}
	if requireApply && !settings.Policy.AllowApply {
		return nil, errors.New("policy.allow_apply is false")
	}
	accounts, err := a.store.Load(true)
	if err != nil {
		return nil, err
	}
	for _, item := range a.buildRecommendations(ctx, accounts, settings, profile, family, tag) {
		if item.Email == email && item.Ready {
			return accounts.ByEmail[email], nil
		}
	}
	return nil, errors.New("selected account is no longer eligible")
}
