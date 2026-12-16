package hud

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const fleetStaleAfter = 15 * time.Minute

func mathFloat64Bits(f float64) uint64     { return math.Float64bits(f) }
func mathFloat64FromBits(b uint64) float64 { return math.Float64frombits(b) }

// ActiveFamily classifies the current model into "3p" (Claude/GPT) or "gemini".
func ActiveFamily(model *ModelInfo) string {
	if model == nil {
		return "gemini"
	}
	combined := strings.ToLower(model.ID + " " + model.DisplayName)
	for _, tok := range []string{"claude", "opus", "sonnet", "haiku", "gpt"} {
		if strings.Contains(combined, tok) {
			return "3p"
		}
	}
	for _, word := range hudModelWords(combined) {
		switch word {
		case "o1", "o3", "o4", "3p":
			return "3p"
		}
	}
	return "gemini"
}

func secondaryFamily(family string) (string, string) {
	if family == "3p" {
		return "gemini", "Gem"
	}
	return "3p", "3P"
}

// ResolveAgySwapDir locates the agy-swap configuration directory.
func ResolveAgySwapDir(getenv func(string) string) string {
	if getenv != nil {
		if override := strings.TrimSpace(getenv("AGY_SWAP_DIR")); override != "" {
			return override
		}
	}
	home := ""
	if getenv != nil {
		home = strings.TrimSpace(getenv("HOME"))
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "agy-swap")
}

// LoadAgySwapInfo reads non-secret agy-swap metadata (config.json and accounts.json).
// It never reads vault.json or OS keychains.
func LoadAgySwapInfo(
	data *StatusLineData,
	family string,
	fleetCache map[string]fleetCacheEntry,
	now time.Time,
	getenv func(string) string,
) AgySwapInfo {
	return loadAgySwapInfoWithStateDir(ResolveStateDir(getenv), data, family, fleetCache, now, getenv)
}

func loadAgySwapInfoWithStateDir(
	stateDir string,
	data *StatusLineData,
	family string,
	fleetCache map[string]fleetCacheEntry,
	now time.Time,
	getenv func(string) string,
) AgySwapInfo {
	var idx *compiledSwapIndex
	var ok bool
	if dir := ResolveAgySwapDir(getenv); dir != "" {
		idx, ok = loadCompiledSwapIndex(stateDir, dir)
	}
	return loadAgySwapInfoFromIndex(idx, ok, data, family, fleetCache, now)
}

func loadAgySwapInfoFromIndex(
	idx *compiledSwapIndex,
	ok bool,
	data *StatusLineData,
	family string,
	fleetCache map[string]fleetCacheEntry,
	now time.Time,
) AgySwapInfo {
	var email, planTier, activeModelID, activeModelName string
	var hasQuota bool
	if data != nil {
		email = strings.TrimSpace(data.Email)
		planTier = data.PlanTier
		hasQuota = len(data.Quota) > 0
		if data.Model != nil {
			activeModelID = strings.TrimSpace(data.Model.ID)
			activeModelName = strings.TrimSpace(data.Model.DisplayName)
		}
	}

	out := AgySwapInfo{
		ActiveTier: normalizeTierText(planTier),
	}
	if !ok || idx == nil {
		if email != "" {
			out.Alias = emailLocalFallback(email)
		}
		return out
	}

	out.TotalAccounts = len(idx.Accounts)
	emailLower := strings.ToLower(email)
	if email != "" {
		if a, found := idx.AliasByEmail[emailLower]; found {
			out.Alias = a
		}
	}

	if len(idx.Accounts) == 0 {
		if email != "" && out.Alias == "" {
			out.Alias = emailLocalFallback(email)
		}
		return out
	}

	nowNano := now.UnixNano()
	out.Fleet = make([]FleetAccountView, 0, len(idx.Accounts))

	for i := range idx.Accounts {
		acc := &idx.Accounts[i]
		if emailLower != "" && acc.EmailLower == emailLower {
			if out.Alias == "" {
				out.Alias = acc.Alias
			}
			if acc.Tier != "" {
				out.ActiveTier = acc.Tier
			}
			if !hasQuota && len(acc.Buckets) > 0 {
				out.FallbackQuota = evalCompiledBucketsMap(acc, nowNano)
			}
			continue
		}

		fv := buildCompiledFleetAccountView(acc, fleetCache, family, activeModelID, activeModelName, idx.MinRemainingPct, now, nowNano)
		if fv.Status == "ready" {
			out.ReadyReserves++
		}
		if fv.Stale {
			out.StaleFleetCount++
		}
		if fv.AgeSeconds > out.OldestFleetAgeSec {
			out.OldestFleetAgeSec = fv.AgeSeconds
		}
		out.Fleet = append(out.Fleet, fv)
	}

	if email != "" && out.Alias == "" {
		out.Alias = emailLocalFallback(email)
	}

	sortFleetAccounts(out.Fleet)
	return out
}

func buildCompiledFleetAccountView(
	acc *compiledSwapAccount,
	fleetCache map[string]fleetCacheEntry,
	family string,
	activeModelID string,
	activeModelName string,
	minPct int,
	now time.Time,
	nowNano int64,
) FleetAccountView {
	tier := acc.Tier
	hasEffectiveObs := acc.HasObserved
	effectiveObsNano := acc.ObservedUnixNano

	var cachedBuckets map[string]QuotaBucket
	useCached := false
	if len(fleetCache) > 0 {
		if cached, ok := fleetCache[acc.EmailLower]; ok && len(cached.Quota) > 0 {
			cacheObs, hasCacheObs := parseTimestamp(cached.ObservedAt)
			if !acc.HasObserved || (hasCacheObs && cacheObs.UnixNano() > acc.ObservedUnixNano) {
				cachedBuckets = normalizeCachedBuckets(cached.Quota, cacheObs, hasCacheObs, now)
				useCached = true
				hasEffectiveObs = hasCacheObs
				if hasCacheObs {
					effectiveObsNano = cacheObs.UnixNano()
				}
				if tier == "" && cached.Tier != "" {
					tier = normalizeTierText(cached.Tier)
				}
			}
		}
	}

	view := FleetAccountView{
		Email: acc.Email,
		Alias: acc.Alias,
		Tier:  tier,
	}
	if hasEffectiveObs && nowNano > effectiveObsNano {
		age := time.Duration(nowNano - effectiveObsNano)
		view.AgeSeconds = int64(age.Seconds())
		view.Stale = age >= fleetStaleAfter
	}

	if !acc.HasSecret || acc.Ineligible {
		view.Status = "unavailable"
		return view
	}

	secFam, _ := secondaryFamily(family)
	priCooldown := maxCompiledCooldown(acc.Cooldowns, family, nowNano)
	secCooldown := maxCompiledCooldown(acc.Cooldowns, secFam, nowNano)

	var priMin, secMin float64
	var hasPri, hasSec bool
	var priExhaustWait int64

	if useCached {
		pri5h, hasPri5h := lookupBucket(cachedBuckets, family, "5h")
		pri7d, hasPri7d := lookupBucket(cachedBuckets, family, "weekly")
		priMin, hasPri = poolMinRemainingPct(pri5h, hasPri5h, pri7d, hasPri7d)
		priExhaustWait = minPoolResetWait(pri5h, hasPri5h, pri7d, hasPri7d, minPct, now)

		sec5h, hasSec5h := lookupBucket(cachedBuckets, secFam, "5h")
		sec7d, hasSec7d := lookupBucket(cachedBuckets, secFam, "weekly")
		secMin, hasSec = poolMinRemainingPct(sec5h, hasSec5h, sec7d, hasSec7d)
	} else {
		priMin, hasPri, priExhaustWait = evalCompiledPool(acc, family, minPct, nowNano)
		secMin, hasSec, _ = evalCompiledPool(acc, secFam, minPct, nowNano)
	}

	view.PrimaryPct = priMin
	view.SecondaryPct = secMin
	view.HasSecondary = hasSec
	view.LowQuotaBlocked = hasPri && priMin < float64(minPct)

	compatOK := hudCatalogSupportsModel(acc.AvailableModels, acc.DisabledModels, activeModelID, activeModelName)
	if priCooldown == 0 && hasPri && priMin >= float64(minPct) {
		if compatOK {
			view.Status = "ready"
		} else {
			view.Status = "partial"
		}
		return view
	}

	wait := priCooldown
	if priExhaustWait > wait {
		wait = priExhaustWait
	}
	view.WaitSeconds = wait

	if !hasPri && priCooldown == 0 {
		if secCooldown == 0 && hasSec && secMin >= float64(minPct) {
			view.Status = "partial"
			return view
		}
		view.Status = "unavailable"
		return view
	}

	if secCooldown == 0 && hasSec && secMin >= float64(minPct) {
		view.Status = "partial"
		return view
	}

	view.Status = "cooldown"
	return view
}

func hudModelWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
}

func hudCatalogSupportsModel(available, disabled []string, modelID, displayName string) bool {
	if len(available) == 0 && len(disabled) == 0 {
		return true
	}
	idClean := strings.ToLower(strings.TrimSpace(modelID))
	nameClean := strings.ToLower(strings.TrimSpace(displayName))
	if idClean == "" && nameClean == "" {
		return true
	}
	if idClean != "" {
		for _, avail := range available {
			if avail == idClean {
				return true
			}
		}
		for _, dis := range disabled {
			if dis == idClean {
				return false
			}
		}
	}
	combined := strings.TrimSpace(idClean + " " + nameClean)
	words := hudModelWords(combined)
	if len(words) == 0 {
		return true
	}
	generic := map[string]bool{
		"gemini": true, "claude": true, "gpt": true, "orchestrator": true,
		"model": true, "high": true, "low": true, "medium": true,
		"xhigh": true, "thinking": true, "preview": true,
	}
	wantsOrch := false
	var tokens []string
	seenTok := make(map[string]bool, len(words))
	for _, w := range words {
		if w == "orchestrator" {
			wantsOrch = true
		}
		if generic[w] || strings.Trim(w, "0123456789") == "" || seenTok[w] {
			continue
		}
		seenTok[w] = true
		tokens = append(tokens, w)
	}
	if !wantsOrch && len(tokens) == 0 {
		return true
	}
	hasWord := func(list []string, tok string) bool {
		for _, item := range list {
			if item == tok {
				return true
			}
		}
		return false
	}
	isCarbonOrch := wantsOrch && len(tokens) == 1 && tokens[0] == "carbon"
	matchesWords := func(cWords []string) bool {
		if wantsOrch && !hasWord(cWords, "orchestrator") {
			return false
		}
		for _, tok := range tokens {
			if !hasWord(cWords, tok) {
				if isCarbonOrch && hasWord(cWords, "pro") && hasWord(cWords, "orchestrator") && len(cWords) <= 3 {
					return true
				}
				return false
			}
		}
		return true
	}
	for _, avail := range available {
		if matchesWords(hudModelWords(avail)) {
			return true
		}
	}
	for _, dis := range disabled {
		if matchesWords(hudModelWords(dis)) {
			return false
		}
	}
	return len(available) == 0
}

func evalCompiledPool(acc *compiledSwapAccount, family string, minPct int, nowNano int64) (minPctOut float64, hasAny bool, maxWait int64) {
	b5, has5 := lookupCompiledBucket(acc.Buckets, family, "5h")
	b7, has7 := lookupCompiledBucket(acc.Buckets, family, "weekly")
	if !has5 && !has7 {
		return 0, false, 0
	}
	var p5, p7 float64
	if has5 {
		var rst int64
		var hasRst bool
		p5, rst, hasRst = evalCompiledBucket(b5, acc.HasObserved, acc.ObservedUnixNano, nowNano)
		if p5 < float64(minPct) && hasRst && rst > maxWait {
			maxWait = rst
		}
	}
	if has7 {
		var rst int64
		var hasRst bool
		p7, rst, hasRst = evalCompiledBucket(b7, acc.HasObserved, acc.ObservedUnixNano, nowNano)
		if p7 < float64(minPct) && hasRst && rst > maxWait {
			maxWait = rst
		}
	}
	switch {
	case has5 && !has7:
		return p5, true, maxWait
	case !has5 && has7:
		return p7, true, maxWait
	case p5 <= p7:
		return p5, true, maxWait
	default:
		return p7, true, maxWait
	}
}

func lookupCompiledBucket(buckets []compiledBucket, family, window string) (compiledBucket, bool) {
	if len(buckets) == 0 {
		return compiledBucket{}, false
	}
	keys := bucketCandidateKeys(family, window)
	for _, key := range keys {
		for _, b := range buckets {
			if b.ID == key {
				return b, true
			}
		}
	}
	for _, b := range buckets {
		lk := strings.ToLower(b.ID)
		if (strings.Contains(lk, family) || (family == "3p" && strings.Contains(lk, "claude"))) &&
			(strings.Contains(lk, window) || (window == "weekly" && strings.Contains(lk, "7d"))) {
			return b, true
		}
	}
	return compiledBucket{}, false
}

func maxCompiledCooldown(cooldowns []compiledCooldown, family string, nowNano int64) int64 {
	var maxSec int64
	for _, cd := range cooldowns {
		if cd.ResetUnixNano <= nowNano {
			continue
		}
		if limitMatchesFamily(cd.Family, family) {
			sec := ceilSecondsRemaining(cd.ResetUnixNano - nowNano)
			if sec > maxSec {
				maxSec = sec
			}
		}
	}
	return maxSec
}

func normalizeCachedBuckets(raw map[string]QuotaBucket, observedAt time.Time, hasObserved bool, now time.Time) map[string]QuotaBucket {
	out := make(map[string]QuotaBucket, len(raw))
	for k, b := range raw {
		if b.Disabled || b.RemainingFraction == nil {
			out[k] = b
			continue
		}
		if b.ResetTime != nil {
			if ts, ok := parseTimestamp(*b.ResetTime); ok {
				if !ts.After(now) {
					if !hasObserved || ts.After(observedAt) {
						one := 1.0
						b.RemainingFraction = &one
					}
					zero := int64(0)
					b.ResetInSeconds = &zero
				} else {
					sec := int64(ts.Sub(now).Seconds())
					b.ResetInSeconds = &sec
				}
			}
		}
		out[k] = b
	}
	return out
}

func minPoolResetWait(b5h QuotaBucket, has5h bool, b7d QuotaBucket, has7d bool, minPct int, now time.Time) int64 {
	var maxWait int64
	if has5h && bucketRemainingPct(b5h) < float64(minPct) {
		if sec, ok := bucketResetSeconds(b5h, now); ok && sec > maxWait {
			maxWait = sec
		}
	}
	if has7d && bucketRemainingPct(b7d) < float64(minPct) {
		if sec, ok := bucketResetSeconds(b7d, now); ok && sec > maxWait {
			maxWait = sec
		}
	}
	return maxWait
}

func sortFleetAccounts(fleet []FleetAccountView) {
	statusRank := func(s string) int {
		switch s {
		case "ready":
			return 0
		case "partial":
			return 1
		case "cooldown":
			return 2
		default:
			return 3
		}
	}
	sort.Slice(fleet, func(i, j int) bool {
		a, b := fleet[i], fleet[j]
		ra, rb := statusRank(a.Status), statusRank(b.Status)
		if ra != rb {
			return ra < rb
		}
		switch a.Status {
		case "ready":
			paPaid, pbPaid := hudIsPaidTier(a.Tier), hudIsPaidTier(b.Tier)
			if paPaid != pbPaid {
				return paPaid
			}
			pa, pb := int(math.Round(a.PrimaryPct)), int(math.Round(b.PrimaryPct))
			if pa != pb {
				return pa > pb
			}
			ta, tb := hudTierRank(a.Tier), hudTierRank(b.Tier)
			if ta != tb {
				return ta < tb
			}
		case "partial", "cooldown":
			if a.WaitSeconds != b.WaitSeconds {
				if a.WaitSeconds == 0 {
					return false
				}
				if b.WaitSeconds == 0 {
					return true
				}
				return a.WaitSeconds < b.WaitSeconds
			}
		}
		return strings.ToLower(a.Alias) < strings.ToLower(b.Alias)
	})
}

func emailLocalFallback(email string) string {
	local := strings.TrimSpace(email)
	if at := strings.IndexByte(local, '@'); at > 0 {
		local = local[:at]
	}
	return clip(local, 10)
}

func limitMatchesFamily(limitFamily, activeFam string) bool {
	f := strings.ToLower(strings.TrimSpace(limitFamily))
	if f == "" {
		return true
	}
	if activeFam == "3p" {
		return strings.Contains(f, "3p") || strings.Contains(f, "claude") || strings.Contains(f, "third_party") || strings.Contains(f, "gpt")
	}
	return strings.Contains(f, "gemini")
}
