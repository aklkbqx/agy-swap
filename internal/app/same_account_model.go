package app

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	maxSameAccountModelsPerFamily = 2
	maxSameAccountPromptOptions   = 4
)

type sameAccountModelOption struct {
	ModelID      string
	Family       string
	PoolID       string
	RemainingPct float64
	Known        bool
}

type sameAccountModelSummary struct {
	AccountEmail   string
	AccountTier    string
	FailingFamily  string
	FailingModel   string
	FailingPct     float64
	FailingKnown   bool
	FailingWindow  string
	FailingResetIn time.Duration
	Options        []sameAccountModelOption
	BackupReady    bool
	BackupHint     string
	BackupReason   string
}

type sameAccountModelChoice struct {
	Action  string // switch_model, swap_account, refresh, stop
	ModelID string
	Family  string
	// Defaulted is set when no explicit key was pressed (Enter, timeout,
	// EOF, stdin error).
	Defaulted bool
	// FallbackModelID/FallbackFamily name the top same-account model to use
	// when a defaulted swap finds no backup.
	FallbackModelID string
	FallbackFamily  string
}

func sameAccountPolicyAllowsCrossPool(cfg AutoSwapConfig, interactiveTTY, lockedFamily bool) bool {
	if lockedFamily {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(cfg.SameAccountModelPolicy)) {
	case "auto":
		return true
	case "ask", "":
		return interactiveTTY
	default:
		return false
	}
}

func sameAccountModelFloor(cfg AutoSwapConfig) float64 {
	if cfg.SwitchOutPct <= 0 {
		return 0
	}
	return float64(cfg.SwitchOutPct)
}

func accountUsableSameAccountPools(acc Account, cfg AutoSwapConfig, failingFamily string, now time.Time) map[string]float64 {
	if acc == nil || accountIsSuspended(acc) || accountTokenReauthRequired(acc) {
		return nil
	}
	if _, ineligible := accountEligibility(acc); ineligible {
		return nil
	}
	failingFamily = strings.ToLower(strings.TrimSpace(failingFamily))
	if failingFamily == "" {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	floor := sameAccountModelFloor(cfg)
	candidates := []string{poolThirdParty, poolGemini}
	if hasQuotaGroup(quotaGroups(acc), poolArgon) {
		candidates = append(candidates, poolArgon)
	}
	usable := make(map[string]float64, len(candidates))
	for _, poolID := range candidates {
		if familiesOverlap(acc, failingFamily, poolID) {
			continue
		}
		if wait, hasWait := accountCooldown(acc, now, poolID); hasWait && wait > 0 {
			continue
		}
		pct, known := accountFamilyRemainingPctAt(acc, poolID, now)
		if !known || pct <= 0 || pct <= floor {
			continue
		}
		usable[poolID] = pct
	}
	if len(usable) == 0 {
		return nil
	}
	return usable
}

func isSecondaryModelVariant(id string) bool {
	words := modelWords(id)
	for _, tok := range []string{"lite", "mini", "nano", "image", "tts"} {
		if slices.Contains(words, tok) {
			return true
		}
	}
	return false
}

func rankSameAccountModelIDs(ids []string) {
	rankModelIDsByPreference(ids)
}

func resolveModelPoolForAccount(acc Account, family string) string {
	pools := familyPools(acc, family)
	if len(pools) == 0 {
		return ""
	}
	return pools[0]
}

// collectSameAccountModelOptions inspects acc's stored model catalog and active
// quota pools, returning ranked models from non-overlapping healthy pools when
// failingFamily runs low or hits a limit.
func collectSameAccountModelOptions(acc Account, cfg AutoSwapConfig, failingFamily string, now time.Time) ([]sameAccountModelOption, bool) {
	usablePools := accountUsableSameAccountPools(acc, cfg, failingFamily, now)
	if len(usablePools) == 0 {
		return nil, false
	}
	catalog, _, ok := storedModelCatalog(acc)
	if snap := getMap(acc["quota_snapshot"]); getMap(snap["tier"])["aicode"] == true {
		catalog, ok = normalizeModelCatalog(snap["quota_models"])
		observed, _ := parseUTC(getString(catalog, "observed_at"))
		ok = ok && !observed.After(now) && now.Sub(observed) < modelCatalogTTL
	}
	if !ok {
		return nil, true
	}

	byFamily := map[string][]sameAccountModelOption{}
	var familyOrder []string
	for _, item := range getSlice(catalog["available"]) {
		id, _ := item.(string)
		if !validCatalogModelID(id) {
			continue
		}
		fam := modelFamily(id)
		if fam == "" || familiesOverlap(acc, failingFamily, fam) {
			continue
		}
		poolID := resolveModelPoolForAccount(acc, fam)
		pct, poolOK := usablePools[poolID]
		if !poolOK {
			continue
		}
		if _, seen := byFamily[fam]; !seen {
			familyOrder = append(familyOrder, fam)
		}
		byFamily[fam] = append(byFamily[fam], sameAccountModelOption{
			ModelID:      id,
			Family:       fam,
			PoolID:       poolID,
			RemainingPct: pct,
			Known:        true,
		})
	}
	if len(byFamily) == 0 {
		return nil, true
	}
	return interleaveSameAccountModelOptions(byFamily, familyOrder), true
}

// interleaveSameAccountModelOptions orders families (Claude, GPT, Gemini,
// Argon, then others), ranks models within each family, and takes primary
// choices across families first so both Claude and GPT appear upfront before
// secondary models within a family.
func interleaveSameAccountModelOptions(byFamily map[string][]sameAccountModelOption, familyOrder []string) []sameAccountModelOption {
	familyOrderRank := map[string]int{"claude": 0, "gpt": 1, "gemini": 2, "argon": 3}
	sort.Slice(familyOrder, func(i, j int) bool {
		ri, okI := familyOrderRank[familyOrder[i]]
		rj, okJ := familyOrderRank[familyOrder[j]]
		if okI && okJ && ri != rj {
			return ri < rj
		}
		if okI != okJ {
			return okI
		}
		return familyOrder[i] < familyOrder[j]
	})

	for _, fam := range familyOrder {
		opts := byFamily[fam]
		ids := make([]string, len(opts))
		byID := make(map[string]sameAccountModelOption, len(opts))
		for i, o := range opts {
			ids[i] = o.ModelID
			byID[o.ModelID] = o
		}
		rankSameAccountModelIDs(ids)
		ranked := make([]sameAccountModelOption, 0, len(ids))
		for _, id := range ids {
			ranked = append(ranked, byID[id])
		}
		byFamily[fam] = ranked
	}

	var selected []sameAccountModelOption
	for slot := 0; slot < maxSameAccountModelsPerFamily && len(selected) < maxSameAccountPromptOptions; slot++ {
		for _, fam := range familyOrder {
			if len(selected) >= maxSameAccountPromptOptions {
				break
			}
			opts := byFamily[fam]
			if slot < len(opts) {
				selected = append(selected, opts[slot])
			}
		}
	}
	return selected
}

func overlayAccountSnapshot(acc Account, liveSnap map[string]any) Account {
	if acc == nil {
		return nil
	}
	if liveSnap == nil {
		return acc
	}
	// The account can change between polling the Hub and choosing a model.
	checked, usable := checkedHubSnapshot(acc, liveSnap)
	if !usable {
		return acc
	}
	copied := copyAccount(acc)
	snap := deepCopyMap(checked)
	if _, hasModels := normalizeModelCatalog(snap["models"]); !hasModels {
		snap = withStoredModelCatalog(snap, acc)
	}
	copied["quota_snapshot"] = snap
	reconcileSnapshotLogLimits(copied)
	return copied
}

func (a *Application) refreshSameAccountModelCatalog(ctx context.Context, accounts *Accounts, email string, forceModels bool) {
	if a == nil || a.quota == nil || a.store == nil || strings.TrimSpace(email) == "" {
		return
	}
	if lockPath := reactiveGuardRefreshLockPathForEmail(a.paths.ConfigDir, email); lockPath != "" {
		if ensurePrivateDir(filepath.Dir(lockPath)) == nil {
			if lock, err := acquireFileLock(lockPath); err == nil {
				defer func() { _ = lock.Close() }()
			}
		}
	}
	targetAccs := accounts
	if targetAccs == nil {
		var err error
		targetAccs, err = a.store.Load(false)
		if err != nil || targetAccs == nil {
			return
		}
	}
	if forceModels {
		_ = a.quota.RefreshEmailsForceModels(ctx, targetAccs, []string{email})
	} else {
		_ = a.quota.RefreshEmails(ctx, targetAccs, []string{email})
	}
	if accounts != nil && accounts != targetAccs {
		if refreshed, ok := targetAccs.Get(email); ok && refreshed != nil {
			accounts.Set(email, refreshed)
		}
	}
}

// sameAccountActiveModelAffected reports whether the failing family limits the
// model the session is using. A limit on another family (for example a Claude
// limit while the session runs Gemini) leaves the active model usable, so a
// same-account model switch has nothing to offer.
func sameAccountActiveModelAffected(acc Account, need autoSwapNeed, failingFamily string) bool {
	active := strings.ToLower(strings.TrimSpace(need.ActiveModelFamily))
	if active == "" || failingFamily == "" {
		return true
	}
	return familiesOverlap(acc, failingFamily, active)
}

func (a *Application) peekBackupAccountSummaryWithReasonForProfile(settings AppSettings, accounts *Accounts, sessionEmail, profileName string, need autoSwapNeed, now time.Time) (bool, string, string) {
	if accounts == nil {
		return false, "", "no backup accounts"
	}
	state := a.loadAutoSwapState()
	if state.CircuitOpen {
		return false, "", "circuit breaker open"
	}
	if gateOut, stopped, _ := autoSwapGateCheckWithOptions(settings.AutoSwap, accounts, state, sessionEmail, need.Family, true, false, now); stopped {
		reason := runWaitStatusHeadline("en", gateOut.Status)
		if gateOut.WaitSeconds > 0 {
			reason = fmt.Sprintf("%s (%s)", reason, formatWaitCountdown(time.Duration(gateOut.WaitSeconds)*time.Second))
		}
		return false, "", reason
	}
	pool := a.collectAutoSwapCandidatesWithState(settings.AutoSwap, accounts, settings, &state, sessionEmail, "", profileName, need, now)
	checkModel := need.checksModel(accounts)
	strictModel := checkModel && settings.AutoSwap.ModelPolicy != "allow-fallback"
	staleWindow := candidateStaleWindow(settings)
	for _, cand := range pool.candidates {
		acc := accounts.ByEmail[cand.email]
		if acc == nil || isAccountReauthRequired(acc) {
			continue
		}
		if strictModel && !cand.modelOK {
			if cand.modelMatch != modelMatchUnknown || modelCatalogFresh(acc, now) {
				continue
			}
		}
		if !cand.hasSnap || cand.age > staleWindow {
			return true, cand.email, ""
		}
		if cand.known && cand.pct >= float64(settings.AutoSwap.SwitchInPct) && accountHasDualFamilyHeadroom(acc, settings.AutoSwap, need, now) {
			tier := accountTierDisplayLabel(acc)
			if tier != "" {
				return true, fmt.Sprintf("%s (%s · %.0f%%)", cand.email, tier, cand.pct), ""
			}
			return true, fmt.Sprintf("%s (%.0f%%)", cand.email, cand.pct), ""
		}
	}
	if pool.shortestCooldown > 0 {
		return false, "", fmt.Sprintf("cooldown · next reset in %s", formatDuration(pool.shortestCooldown.Seconds()))
	}
	if pool.modelSkipped > 0 && len(pool.candidates) == 0 {
		return false, "", "no backup supports active model"
	}
	if len(pool.candidates) > 0 {
		return false, "", "all backup pools below switch-in threshold"
	}
	return false, "", "no eligible backup accounts"
}

func sameAccountFailingWindowMeta(acc Account, failingFamily string, now time.Time) (string, time.Duration) {
	if acc == nil || strings.TrimSpace(failingFamily) == "" {
		return "", 0
	}
	var best effectivePoolState
	found := false
	for _, st := range effectivePoolResetStates(acc, now) {
		if !poolInFamily(acc, st.ID, failingFamily) {
			continue
		}
		if !found || st.Limiting.fraction < best.Limiting.fraction {
			best = st
			found = true
		}
	}
	if !found {
		return "", 0
	}
	win := best.LimitingWindow
	if win == "weekly" {
		win = "7d"
	}
	var resetIn time.Duration
	if !best.Limiting.resetAt.IsZero() && best.Limiting.resetAt.After(now) {
		resetIn = best.Limiting.resetAt.Sub(now)
	}
	return win, resetIn
}

func (a *Application) prepareSameAccountCrossPoolSummary(
	ctx context.Context,
	accounts *Accounts,
	settings AppSettings,
	sessionEmail string,
	need autoSwapNeed,
	liveSnap map[string]any,
	now time.Time,
) (sameAccountModelSummary, bool) {
	return a.prepareSameAccountCrossPoolSummaryWithProfile(ctx, accounts, settings, sessionEmail, "", need, liveSnap, now)
}

func (a *Application) prepareSameAccountCrossPoolSummaryWithProfile(
	ctx context.Context,
	accounts *Accounts,
	settings AppSettings,
	sessionEmail string,
	profileName string,
	need autoSwapNeed,
	liveSnap map[string]any,
	now time.Time,
) (sameAccountModelSummary, bool) {
	if a == nil || strings.TrimSpace(sessionEmail) == "" || need.LockedFamily {
		return sameAccountModelSummary{}, false
	}
	if strings.EqualFold(strings.TrimSpace(settings.AutoSwap.SameAccountModelPolicy), "off") {
		return sameAccountModelSummary{}, false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if accounts == nil && a.store != nil {
		loaded, err := a.store.Load(true)
		if err != nil || loaded == nil {
			return sameAccountModelSummary{}, false
		}
		accounts = loaded
	}
	if accounts == nil {
		return sameAccountModelSummary{}, false
	}
	acc, ok := accounts.Get(sessionEmail)
	if !ok || acc == nil {
		return sameAccountModelSummary{}, false
	}
	effectiveAcc := overlayAccountSnapshot(acc, liveSnap)
	failingFamily := strings.ToLower(strings.TrimSpace(firstString(need.Family, need.ActiveModelFamily)))
	if failingFamily == "" || !sameAccountActiveModelAffected(effectiveAcc, need, failingFamily) {
		return sameAccountModelSummary{}, false
	}

	refresh := func() {
		a.applyQuotaSettings(settings)
		a.refreshSameAccountModelCatalog(ctx, accounts, sessionEmail, true)
		if refreshed, found := accounts.Get(sessionEmail); found && refreshed != nil {
			if after := a.quota.clock(); after.After(now) {
				now = after
			}
			effectiveAcc = overlayAccountSnapshot(refreshed, liveSnap)
		}
	}
	age, hasSnap := quotaAge(effectiveAcc, now)
	refreshed := liveSnap == nil && (!hasSnap || age > candidateStaleWindow(settings)) && a.quota != nil
	if refreshed {
		refresh()
	}
	opts, hasPool := collectSameAccountModelOptions(effectiveAcc, settings.AutoSwap, failingFamily, now)
	if !hasPool {
		return sameAccountModelSummary{}, false
	}
	if len(opts) == 0 && !refreshed && !modelCatalogFresh(effectiveAcc, now) && a.quota != nil {
		refresh()
		opts, hasPool = collectSameAccountModelOptions(effectiveAcc, settings.AutoSwap, failingFamily, now)
	}
	if !hasPool || len(opts) == 0 {
		return sameAccountModelSummary{}, false
	}

	failingPct, failingKnown := accountFamilyRemainingPctAt(effectiveAcc, failingFamily, now)
	failingWindow, failingResetIn := sameAccountFailingWindowMeta(effectiveAcc, failingFamily, now)
	backupReady, backupHint, backupReason := a.peekBackupAccountSummaryWithReasonForProfile(settings, accounts, sessionEmail, profileName, need, now)
	return sameAccountModelSummary{
		AccountEmail:   sessionEmail,
		AccountTier:    accountTierDisplayLabel(effectiveAcc),
		FailingFamily:  failingFamily,
		FailingModel:   firstString(need.Model, titleWord(failingFamily)),
		FailingPct:     failingPct,
		FailingKnown:   failingKnown,
		FailingWindow:  failingWindow,
		FailingResetIn: failingResetIn,
		Options:        opts,
		BackupReady:    backupReady,
		BackupHint:     backupHint,
		BackupReason:   backupReason,
	}, true
}

// sameAccountOwnsDisk reports whether sessionEmail still owns the credentials
// on disk. A same-account model switch relaunches agy without applying a token,
// so it is only safe while the disk holds the session account's token (or no
// token at all). Another saved account or an unsaved token on disk rules it out.
func (a *Application) sameAccountOwnsDisk(ctx context.Context, accounts *Accounts, sessionEmail string) bool {
	if a == nil || a.credentials == nil || accounts == nil {
		return true
	}
	diskToken := a.credentials.Current(ctx)
	if strings.TrimSpace(diskToken) == "" {
		return true
	}
	diskActive := a.activeEmail(ctx, accounts, diskToken)
	if diskActive == "" {
		return false
	}
	return strings.EqualFold(diskActive, sessionEmail)
}

func (a *Application) sameAccountDryRunPossible(
	ctx context.Context,
	settings AppSettings,
	sessionEmail string,
	need autoSwapNeed,
	interactiveTTY bool,
	liveSnap map[string]any,
	now time.Time,
) bool {
	if a == nil || a.store == nil || strings.TrimSpace(sessionEmail) == "" {
		return false
	}
	if !sameAccountPolicyAllowsCrossPool(settings.AutoSwap, interactiveTTY, need.LockedFamily) {
		return false
	}
	if a.loadAutoSwapState().CircuitOpen {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	accounts, err := a.store.Load(false)
	if err != nil || accounts == nil {
		return false
	}
	acc, ok := accounts.Get(sessionEmail)
	if !ok || acc == nil {
		return false
	}
	effectiveAcc := overlayAccountSnapshot(acc, liveSnap)
	failingFamily := strings.ToLower(strings.TrimSpace(firstString(need.Family, need.ActiveModelFamily)))
	if !sameAccountActiveModelAffected(effectiveAcc, need, failingFamily) {
		return false
	}
	if _, hasPool := collectSameAccountModelOptions(effectiveAcc, settings.AutoSwap, failingFamily, now); !hasPool {
		return false
	}
	return a.sameAccountOwnsDisk(ctx, accounts, sessionEmail)
}

func (a *Application) sameAccountCrossPoolFeasible(
	ctx context.Context,
	settings AppSettings,
	accounts *Accounts,
	sessionEmail string,
	need autoSwapNeed,
	interactiveTTY bool,
	liveSnap map[string]any,
	now time.Time,
) bool {
	if !sameAccountPolicyAllowsCrossPool(settings.AutoSwap, interactiveTTY, need.LockedFamily) {
		return false
	}
	_, ok := a.prepareSameAccountCrossPoolSummary(ctx, accounts, settings, sessionEmail, need, liveSnap, now)
	return ok
}
