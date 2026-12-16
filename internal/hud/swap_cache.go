package hud

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	swapCacheMagic                 = "AGYS"
	swapCacheVersion               = uint16(5)
	maxSwapCacheStr                = 1 << 20
	maxSwapCacheModels             = 512
	hudAuto429SnapshotSupersedeAge = 15 * time.Minute
	hudAuto429SnapshotSupersedePct = 25.0
	hudLogSnapshotSupersedeMinPct  = 5.0
)

type fileStatSig struct {
	Exists  bool
	ModNano int64
	Size    int64
}

type compiledCooldown struct {
	Family        string
	ResetUnixNano int64
}

type compiledBucket struct {
	ID                string
	RemainingFraction float64
	HasReset          bool
	ResetUnixNano     int64
}

type compiledSwapAccount struct {
	Email            string
	EmailLower       string
	Alias            string
	Tier             string
	HasSecret        bool
	Ineligible       bool
	HasObserved      bool
	ObservedUnixNano int64
	Cooldowns        []compiledCooldown
	Buckets          []compiledBucket
	AvailableModels  []string
	DisabledModels   []string
}

type compiledSwapIndex struct {
	SwapDir         string
	CfgSig          fileStatSig
	AccSig          fileStatSig
	QuotaCacheSig   fileStatSig
	MinRemainingPct int
	AliasByEmail    map[string]string
	Accounts        []compiledSwapAccount
}

func statSig(path string) fileStatSig {
	st, err := os.Stat(path)
	if err != nil {
		return fileStatSig{}
	}
	return fileStatSig{
		Exists:  true,
		ModNano: st.ModTime().UnixNano(),
		Size:    st.Size(),
	}
}

func loadCompiledSwapIndex(stateDir, swapDir string) (*compiledSwapIndex, bool) {
	cfgPath := filepath.Join(swapDir, "config.json")
	accPath := filepath.Join(swapDir, "accounts.json")
	quotaCachePath := filepath.Join(swapDir, "quota-cache.json")
	cfgSig := statSig(cfgPath)
	accSig := statSig(accPath)
	qcSig := statSig(quotaCachePath)
	if !cfgSig.Exists && !accSig.Exists && !qcSig.Exists {
		return nil, false
	}

	cachePath := ""
	if stateDir != "" {
		cachePath = filepath.Join(stateDir, "swap-cache.bin")
		if idx, ok := readCachedSwapIndex(cachePath, swapDir, cfgSig, accSig, qcSig); ok {
			return idx, true
		}
	}

	idx, cacheable := buildCompiledSwapIndex(swapDir, cfgPath, accPath, quotaCachePath, cfgSig, accSig, qcSig)
	if cachePath != "" && cacheable {
		_ = writeBytesAtomic(stateDir, cachePath, encodeCompiledSwapIndex(idx), false)
	}
	return idx, true
}

func readCachedSwapIndex(cachePath, swapDir string, cfgSig, accSig, qcSig fileStatSig) (*compiledSwapIndex, bool) {
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		return nil, false
	}
	idx, ok := decodeCompiledSwapIndex(raw)
	if !ok || idx.SwapDir != swapDir || idx.CfgSig != cfgSig || idx.AccSig != accSig || idx.QuotaCacheSig != qcSig {
		return nil, false
	}
	return idx, true
}

func buildCompiledSwapIndex(swapDir, cfgPath, accPath, quotaCachePath string, cfgSig, accSig, qcSig fileStatSig) (*compiledSwapIndex, bool) {
	cacheable := true
	var cfg agySwapConfig
	if cfgSig.Exists {
		if rawCfg, err := os.ReadFile(cfgPath); err != nil {
			cacheable = false
		} else if err := json.Unmarshal(rawCfg, &cfg); err != nil {
			cacheable = false
		}
	}
	minPct := cfg.Policy.MinRemainingPct
	if minPct <= 0 {
		minPct = 10
	}

	var accounts map[string]agySwapAccount
	if accSig.Exists {
		if rawAcc, err := os.ReadFile(accPath); err != nil {
			cacheable = false
		} else if err := json.Unmarshal(rawAcc, &accounts); err != nil {
			cacheable = false
		}
	}

	var quotaCache agySwapQuotaCache
	if qcSig.Exists {
		if rawQC, err := os.ReadFile(quotaCachePath); err != nil {
			cacheable = false
		} else if err := json.Unmarshal(rawQC, &quotaCache); err != nil {
			cacheable = false
		}
	}
	qcByEmail := make(map[string]agySwapQuotaCacheEntry, len(quotaCache.Accounts))
	for k, entry := range quotaCache.Accounts {
		norm := strings.ToLower(strings.TrimSpace(k))
		if norm != "" {
			qcByEmail[norm] = entry
		}
	}

	aliasByEmail := buildConfigAliasMap(cfg.Aliases)
	idx := &compiledSwapIndex{
		SwapDir:         swapDir,
		CfgSig:          cfgSig,
		AccSig:          accSig,
		QuotaCacheSig:   qcSig,
		MinRemainingPct: minPct,
		AliasByEmail:    aliasByEmail,
		Accounts:        make([]compiledSwapAccount, 0, len(accounts)),
	}
	if len(accounts) == 0 {
		return idx, cacheable
	}

	accKeys := make([]string, 0, len(accounts))
	for k := range accounts {
		accKeys = append(accKeys, k)
	}
	sort.Strings(accKeys)
	for _, key := range accKeys {
		rawAcc := accounts[key]
		accEmail := strings.TrimSpace(rawAcc.Email)
		if accEmail == "" {
			accEmail = key
		}
		var qcPtr *agySwapQuotaCacheEntry
		if entry, hasQC := qcByEmail[strings.ToLower(accEmail)]; hasQC {
			qcPtr = &entry
		}
		ca := compileSwapAccountWithCache(key, rawAcc, qcPtr, aliasByEmail)
		if len(rawAcc.QuotaLimits) > 0 {
			ca.Cooldowns = append(ca.Cooldowns, compileAccountCooldowns(&ca, rawAcc.QuotaLimits)...)
		}
		idx.Accounts = append(idx.Accounts, ca)
	}
	return idx, cacheable
}

func resolvedActiveTierFromIndex(idx *compiledSwapIndex, email string) string {
	if idx == nil {
		return ""
	}
	emailLower := strings.ToLower(strings.TrimSpace(email))
	if emailLower == "" {
		return ""
	}
	for i := range idx.Accounts {
		if idx.Accounts[i].EmailLower == emailLower {
			return idx.Accounts[i].Tier
		}
	}
	return ""
}

func pickNewerHUDModelCatalog(base, incoming *agySwapModelCatalog) *agySwapModelCatalog {
	hasCat := func(c *agySwapModelCatalog) bool {
		return c != nil && (len(c.Available) > 0 || len(c.Disabled) > 0)
	}
	baseOKCat := hasCat(base)
	inOKCat := hasCat(incoming)
	switch {
	case !baseOKCat && !inOKCat:
		return nil
	case !baseOKCat:
		return incoming
	case !inOKCat:
		return base
	}
	baseObs, baseOK := parseTimestamp(base.ObservedAt)
	inObs, inOK := parseTimestamp(incoming.ObservedAt)
	if baseOK && !inOK {
		return base
	}
	if !baseOK && inOK {
		return incoming
	}
	if baseOK && inOK && baseObs.After(inObs) {
		return base
	}
	return incoming
}

func mergeHUDQuotaSnapshot(base, incoming *agySwapQuotaSnapshot) *agySwapQuotaSnapshot {
	if base == nil && incoming == nil {
		return nil
	}
	if base == nil {
		out := *incoming
		return &out
	}
	if incoming == nil {
		out := *base
		return &out
	}
	baseObs, baseOK := parseTimestamp(base.ObservedAt)
	inObs, inOK := parseTimestamp(incoming.ObservedAt)
	inWins := !baseOK || (inOK && !inObs.Before(baseObs))
	winner, loser := base, incoming
	if inWins {
		winner, loser = incoming, base
	}
	out := *winner
	if hudRawTierIsPlaceholder(out.Tier) && !hudRawTierIsPlaceholder(loser.Tier) {
		out.Tier = loser.Tier
	}
	if len(out.Groups) == 0 && len(loser.Groups) > 0 {
		out.Groups = loser.Groups
	}
	out.Models = pickNewerHUDModelCatalog(base.Models, incoming.Models)
	return &out
}

func mergeHUDCloudProjectCache(base, incoming map[string]any) map[string]any {
	if incoming == nil {
		return base
	}
	if base == nil {
		return incoming
	}
	inAt, inOK := parseTimestamp(hudMapString(incoming, "cached_at"))
	exAt, exOK := parseTimestamp(hudMapString(base, "cached_at"))
	if !exOK || (inOK && !inAt.Before(exAt)) {
		return incoming
	}
	return base
}

func compileSwapAccountWithCache(key string, acc agySwapAccount, qc *agySwapQuotaCacheEntry, aliasByEmail map[string]string) compiledSwapAccount {
	accEmail := strings.TrimSpace(acc.Email)
	if accEmail == "" {
		accEmail = key
	}
	emailLower := strings.ToLower(accEmail)

	alias := aliasByEmail[emailLower]
	if alias == "" {
		alias = strings.TrimSpace(acc.Name)
	}
	if alias == "" {
		alias = emailLocalFallback(accEmail)
	}

	var qcSnap *agySwapQuotaSnapshot
	var qcProj map[string]any
	if qc != nil {
		qcSnap = qc.QuotaSnapshot
		qcProj = qc.CloudProjectCache
	}
	effSnap := mergeHUDQuotaSnapshot(acc.QuotaSnapshot, qcSnap)
	effProj := mergeHUDCloudProjectCache(acc.CloudProjectCache, qcProj)

	ca := compiledSwapAccount{
		Email:      accEmail,
		EmailLower: emailLower,
		Alias:      alias,
		Tier:       resolveHUDAccountTier(acc, effSnap, effProj),
		HasSecret:  strings.TrimSpace(acc.SecretRef) != "",
		Ineligible: hudAccountIsIneligible(acc),
	}
	if effSnap != nil {
		if obs, ok := parseTimestamp(effSnap.ObservedAt); ok {
			ca.HasObserved = true
			ca.ObservedUnixNano = obs.UnixNano()
		}
		ca.Buckets = compileAccountBuckets(effSnap.Groups)
		if effSnap.Models != nil {
			ca.AvailableModels = copyCleanModelList(effSnap.Models.Available)
			ca.DisabledModels = copyCleanModelList(effSnap.Models.Disabled)
		}
	}
	if qc != nil && strings.TrimSpace(qc.BackoffUntil) != "" {
		if ts, ok := parseTimestamp(qc.BackoffUntil); ok {
			nano := ts.UnixNano()
			ca.Cooldowns = append(ca.Cooldowns,
				compiledCooldown{Family: "gemini", ResetUnixNano: nano},
				compiledCooldown{Family: "3p", ResetUnixNano: nano},
			)
		}
	}
	return ca
}

func copyCleanModelList(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(raw), maxSwapCacheModels))
	for _, id := range raw {
		clean := strings.ToLower(strings.TrimSpace(id))
		if clean == "" {
			continue
		}
		out = append(out, clean)
		if len(out) >= maxSwapCacheModels {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func hudFamilyFromLimit(limitFamily string) string {
	has3p := limitMatchesFamily(limitFamily, "3p")
	hasGem := limitMatchesFamily(limitFamily, "gemini")
	switch {
	case has3p && !hasGem:
		return "3p"
	case hasGem && !has3p:
		return "gemini"
	default:
		return ""
	}
}

func isHUDLimitSupersededBySnapshot(ca *compiledSwapAccount, lim agySwapQuotaLimit) bool {
	if ca == nil || !ca.HasObserved || len(ca.Buckets) == 0 {
		return false
	}
	src := strings.ToLower(strings.TrimSpace(lim.Source))
	if src != "log" && src != "auto_429" {
		return false
	}
	limObs, ok := parseTimestamp(lim.ObservedAt)
	if !ok {
		return false
	}
	limObsNano := limObs.UnixNano()
	minPct := hudLogSnapshotSupersedeMinPct
	if src == "auto_429" {
		if ca.ObservedUnixNano-limObsNano < int64(hudAuto429SnapshotSupersedeAge) {
			return false
		}
		minPct = hudAuto429SnapshotSupersedePct
	} else if ca.ObservedUnixNano <= limObsNano {
		return false
	}
	fam := hudFamilyFromLimit(lim.Family)
	if fam == "" {
		return false
	}
	pct, hasAny, wait := evalCompiledPool(ca, fam, 1, ca.ObservedUnixNano)
	return hasAny && wait == 0 && pct >= minPct
}

func compileAccountCooldowns(ca *compiledSwapAccount, limits map[string]agySwapQuotaLimit) []compiledCooldown {
	if len(limits) == 0 {
		return nil
	}
	limKeys := make([]string, 0, len(limits))
	for lk := range limits {
		limKeys = append(limKeys, lk)
	}
	sort.Strings(limKeys)

	out := make([]compiledCooldown, 0, len(limKeys))
	for _, lk := range limKeys {
		lim := limits[lk]
		if isHUDLimitSupersededBySnapshot(ca, lim) {
			continue
		}
		if ts, ok := parseTimestamp(lim.ResetAt); ok {
			out = append(out, compiledCooldown{
				Family:        lim.Family,
				ResetUnixNano: ts.UnixNano(),
			})
		}
	}
	return out
}

func compileAccountBuckets(groups []agySwapQuotaGroup) []compiledBucket {
	if len(groups) == 0 {
		return nil
	}
	out := make([]compiledBucket, 0, 4)
	for _, grp := range groups {
		for _, b := range grp.Buckets {
			id := strings.TrimSpace(b.ID)
			if id == "" {
				continue
			}
			cb := compiledBucket{
				ID:                id,
				RemainingFraction: clamp(b.RemainingFraction, 0, 1),
			}
			if ts, ok := parseTimestamp(b.ResetAt); ok {
				cb.HasReset = true
				cb.ResetUnixNano = ts.UnixNano()
			}
			out = append(out, cb)
		}
	}
	return out
}

func buildConfigAliasMap(aliases map[string]string) map[string]string {
	if len(aliases) == 0 {
		return nil
	}
	keys := make([]string, 0, len(aliases))
	for k := range aliases {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make(map[string]string, len(aliases))
	// Preserve resolveAlias priority: value==email (alias->email) takes precedence over key==email.
	for _, k := range keys {
		alias := strings.TrimSpace(k)
		email := strings.TrimSpace(aliases[k])
		if alias == "" || email == "" {
			continue
		}
		lowEmail := strings.ToLower(email)
		if _, exists := out[lowEmail]; !exists {
			out[lowEmail] = alias
		}
	}
	for _, k := range keys {
		email := strings.TrimSpace(k)
		alias := strings.TrimSpace(aliases[k])
		if email == "" || alias == "" {
			continue
		}
		lowEmail := strings.ToLower(email)
		if _, exists := out[lowEmail]; !exists {
			out[lowEmail] = alias
		}
	}
	return out
}

func evalCompiledBucket(b compiledBucket, hasObs bool, obsNano, nowNano int64) (pct float64, resetSec int64, hasReset bool) {
	frac := clamp(b.RemainingFraction, 0, 1)
	if b.HasReset {
		hasReset = true
		if b.ResetUnixNano <= nowNano {
			if !hasObs || b.ResetUnixNano > obsNano {
				frac = 1.0
			}
			resetSec = 0
		} else {
			resetSec = ceilSecondsRemaining(b.ResetUnixNano - nowNano)
		}
	}
	return clamp(frac*100.0, 0, 100), resetSec, hasReset
}

func ceilSecondsRemaining(diffNano int64) int64 {
	if diffNano <= 0 {
		return 0
	}
	const sec = int64(time.Second)
	if diffNano > math.MaxInt64-(sec-1) {
		return diffNano / sec
	}
	return (diffNano + sec - 1) / sec
}

func evalCompiledBucketsMap(acc *compiledSwapAccount, nowNano int64) map[string]QuotaBucket {
	if acc == nil || len(acc.Buckets) == 0 {
		return nil
	}
	out := make(map[string]QuotaBucket, len(acc.Buckets))
	for _, b := range acc.Buckets {
		frac := clamp(b.RemainingFraction, 0, 1)
		var resetInPtr *int64
		var resetTimePtr *string
		if b.HasReset {
			iso := time.Unix(0, b.ResetUnixNano).UTC().Format(time.RFC3339)
			resetTimePtr = &iso
			if b.ResetUnixNano <= nowNano {
				if !acc.HasObserved || b.ResetUnixNano > acc.ObservedUnixNano {
					frac = 1.0
				}
				zero := int64(0)
				resetInPtr = &zero
			} else {
				sec := ceilSecondsRemaining(b.ResetUnixNano - nowNano)
				resetInPtr = &sec
			}
		}
		f := clamp(frac, 0, 1)
		out[b.ID] = QuotaBucket{
			RemainingFraction: &f,
			ResetTime:         resetTimePtr,
			ResetInSeconds:    resetInPtr,
		}
	}
	return out
}
