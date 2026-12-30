package app

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Store struct {
	paths   Paths
	scanner *LogScanner
}

func NewStore(paths Paths) *Store {
	store := &Store{paths: paths}
	store.scanner = NewLogScanner(paths)
	return store
}

func (s *Store) readAccountsUnlocked() (*Accounts, error) {
	data, err := os.ReadFile(s.paths.Accounts)
	if errors.Is(err, os.ErrNotExist) {
		return NewAccounts(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", s.paths.Accounts, err)
	}
	accounts, err := decodeOrderedAccounts(data)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", s.paths.Accounts, err)
	}
	accounts.revisionHash = contentRevision(data)
	if stat, statErr := os.Stat(s.paths.Accounts); statErr == nil {
		accounts.Revision = stat.ModTime().UnixNano()
	}
	return accounts, nil
}

func (s *Store) Load(syncLogs bool) (*Accounts, error) {
	if err := s.recoverRestore(); err != nil {
		return nil, err
	}
	lock, err := acquireFileLock(s.paths.AccountsLock)
	if err != nil {
		return nil, err
	}
	accounts, err := s.readAccountsUnlocked()
	_ = lock.Close()
	if err != nil {
		return nil, err
	}
	hydratedClearedLogs := s.hydrateQuotaCache(accounts)
	if syncLogs && accounts.Len() > 0 {
		changed := migrateAndExpire(accounts, time.Now().UTC())
		if hydratedClearedLogs {
			changed = true
		}
		limits, evidence, scanErr := s.scanner.Scan()
		for _, email := range accounts.Order {
			account := accounts.ByEmail[email]
			if scanErr == nil {
				if reconcileLogLimits(account, limits[email], evidence[email]) {
					changed = true
				}
			} else if reconcileSnapshotLogLimits(account) {
				changed = true
			}
		}
		if changed {
			if saveErr := s.Save(accounts); saveErr != nil {
				if errors.Is(saveErr, errStoreConflict) {
					return s.Load(false)
				}
				return nil, saveErr
			}
		}
	}
	return accounts, nil
}

func (s *Store) Save(accounts *Accounts) error {
	if err := s.recoverRestore(); err != nil {
		return err
	}
	lock, err := acquireFileLock(s.paths.AccountsLock)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	return s.saveUnlocked(accounts)
}

func contentRevision(data []byte) string {
	if data == nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (s *Store) saveUnlocked(accounts *Accounts) error {
	if err := validateAccounts(accounts); err != nil {
		return err
	}
	payload, err := encodeOrderedAccounts(stripHotFieldsForColdStore(accounts))
	if err != nil {
		return err
	}
	currentRevision := int64(0)
	if stat, statErr := os.Stat(s.paths.Accounts); statErr == nil {
		currentRevision = stat.ModTime().UnixNano()
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	if accounts.Revision != currentRevision {
		return errStoreConflict
	}
	if currentRevision != 0 {
		previous, readErr := os.ReadFile(s.paths.Accounts)
		if readErr != nil {
			return readErr
		}
		if accounts.revisionHash != "" && accounts.revisionHash != contentRevision(previous) {
			return errStoreConflict
		}
		if backupErr := atomicWrite(s.paths.AccountsBackup, previous, 0o600); backupErr != nil {
			return backupErr
		}
	}
	if writeErr := atomicWrite(s.paths.Accounts, payload, 0o600); writeErr != nil {
		return writeErr
	}
	stat, err := os.Stat(s.paths.Accounts)
	if err != nil {
		return err
	}
	accounts.Revision = stat.ModTime().UnixNano()
	accounts.revisionHash = contentRevision(payload)
	return s.syncQuotaCacheFromSave(accounts)
}

func validateAccounts(accounts *Accounts) error {
	if accounts == nil {
		return errors.New("accounts are unavailable")
	}
	seen := make(map[string]struct{}, accounts.Len())
	for _, key := range accounts.Order {
		account, ok := accounts.ByEmail[key]
		if !ok || account == nil {
			return fmt.Errorf("accounts.json contains an invalid account entry")
		}
		email := normalizeEmail(firstString(account["email"], key))
		if email == "" {
			return fmt.Errorf("invalid account email: %q", key)
		}
		if _, exists := seen[email]; exists {
			return fmt.Errorf("duplicate account email: %s", email)
		}
		seen[email] = struct{}{}
		account["email"] = email
		account["name"] = firstString(account["name"], "Google User")
		if token, ok := account["token_data"].(string); ok {
			if decodeToken(token) == nil {
				return fmt.Errorf("invalid saved token for %s", email)
			}
			if claimed := extractEmailHint(token); claimed != "" && claimed != email {
				return fmt.Errorf("saved token email does not match %s", email)
			}
		}
		if err := normalizeQuotaLimits(account, email); err != nil {
			return err
		}
		if raw, ok := account["quota_snapshot"]; ok {
			norm, err := normalizeQuotaSnapshot(raw, email)
			if err != nil {
				return err
			}
			account["quota_snapshot"] = norm
		}
	}
	return nil
}

func normalizeQuotaLimits(account Account, email string) error {
	raw, exists := account["quota_limits"]
	if !exists || raw == nil {
		return nil
	}
	limits, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("invalid quota limits for %s", email)
	}
	normalized := make(map[string]any)
	for key, rawLimit := range limits {
		limit, ok := rawLimit.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid quota limit for %s", email)
		}
		model := cleanText(getString(limit, "model"))
		family := getString(limit, "family")
		source := getString(limit, "source")
		if model == "" || !isQuotaFamily(family) || !oneOf(source, "log", "manual", cooldown429Source) {
			return fmt.Errorf("invalid quota metadata for %s", email)
		}
		resetAt, err1 := parseUTC(getString(limit, "reset_at"))
		observedAt, err2 := parseUTC(getString(limit, "observed_at"))
		if err1 != nil || err2 != nil {
			return fmt.Errorf("invalid quota timestamp for %s", email)
		}
		norm := map[string]any{
			"model": model, "family": family, "reset_at": isoTime(resetAt),
			"observed_at": isoTime(observedAt), "source": source,
		}
		if sourceFile := filepath.Base(strings.ReplaceAll(cleanText(getString(limit, "source_file")), "\\", "/")); sourceFile != "." && sourceFile != "" {
			norm["source_file"] = sourceFile
		}
		normalized[key] = norm
	}
	if len(normalized) == 0 {
		delete(account, "quota_limits")
	} else {
		account["quota_limits"] = normalized
	}
	return nil
}

func normalizeSnapshotTier(tier map[string]any) (map[string]any, bool) {
	tierID, tierName := cleanText(getString(tier, "id")), cleanText(getString(tier, "name"))
	if tierID == "" || tierName == "" {
		return nil, false
	}
	out := map[string]any{"id": tierID, "name": tierName}
	if paid, hasPaid := tier["paid"].(bool); hasPaid {
		out["paid"] = paid
	}
	if trial, hasTrial := tier["trial"].(bool); hasTrial && trial {
		out["trial"] = true
	}
	if unified, hasUnified := tier["unified"].(bool); hasUnified && unified {
		out["unified"] = true
	}
	if aicode, hasAICode := tier["aicode"].(bool); hasAICode && aicode {
		out["aicode"] = true
	}
	if tier["hub"] == true {
		out["hub"] = true
	}
	if source := cleanText(getString(tier, "source")); oneOf(source, "paid", "current", "hub", "fallback") {
		out["source"] = source
	}
	return out, true
}

func normalizeQuotaSnapshot(raw any, email string) (map[string]any, error) {
	snapshot, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("invalid quota snapshot for %s", email)
	}
	observed, err := parseUTC(getString(snapshot, "observed_at"))
	if err != nil {
		return nil, fmt.Errorf("invalid quota snapshot timestamp for %s", email)
	}
	tier, ok := normalizeSnapshotTier(getMap(snapshot["tier"]))
	if !ok {
		return nil, fmt.Errorf("invalid quota tier for %s", email)
	}
	rawGroups := getSlice(snapshot["groups"])
	if len(rawGroups) == 0 {
		return nil, fmt.Errorf("invalid quota groups for %s", email)
	}
	groups := make([]any, 0, minInt(len(rawGroups), 8))
	for _, rawGroup := range rawGroups[:minInt(len(rawGroups), 8)] {
		group := getMap(rawGroup)
		groupID, name := getString(group, "id"), cleanText(getString(group, "name"))
		bucketsRaw := getSlice(group["buckets"])
		if !validQuotaID(groupID) || name == "" || len(bucketsRaw) == 0 {
			return nil, fmt.Errorf("invalid quota group for %s", email)
		}
		buckets := make([]any, 0, minInt(len(bucketsRaw), 8))
		for _, rawBucket := range bucketsRaw[:minInt(len(bucketsRaw), 8)] {
			bucket := getMap(rawBucket)
			window := getString(bucket, "window")
			id, bucketName := cleanText(getString(bucket, "id")), cleanText(getString(bucket, "name"))
			fraction, validFraction := getFloat(bucket["remaining_fraction"])
			resetRaw := getString(bucket, "reset_at")
			reset := time.Time{}
			if resetRaw != "" || (window != "plan" && tier["aicode"] != true) {
				var resetErr error
				reset, resetErr = parseUTC(resetRaw)
				if resetErr != nil {
					return nil, fmt.Errorf("invalid quota bucket for %s", email)
				}
			}
			if !validQuotaWindow(window) || id == "" || bucketName == "" || !validFraction || fraction < 0 || fraction > 1 {
				return nil, fmt.Errorf("invalid quota bucket for %s", email)
			}
			// A bucket may carry no reset time when the API exposes none (unified
			// plans); an empty reset_at keeps reset-aware displays silent.
			resetText := ""
			if !reset.IsZero() {
				resetText = isoTime(reset)
			}
			normBucket := map[string]any{"id": id, "name": bucketName, "window": window, "remaining_fraction": fraction, "reset_at": resetText}
			if est, hasEst := bucket["reset_estimated"].(bool); hasEst && est {
				normBucket["reset_estimated"] = true
			}
			buckets = append(buckets, normBucket)
		}
		groups = append(groups, map[string]any{"id": groupID, "name": name, "buckets": buckets})
	}
	out := map[string]any{"observed_at": isoTime(observed), "tier": tier, "groups": groups}
	if tier["aicode"] == true {
		if candidates, ok := normalizeModelCatalog(snapshot["quota_models"]); ok {
			out["quota_models"] = candidates
		}
	}
	if catalog, ok := normalizeModelCatalog(snapshot["models"]); ok {
		out["models"] = catalog
	}
	return out, nil
}

func migrateAndExpire(accounts *Accounts, now time.Time) bool {
	changed := false
	legacyKeys := []string{"limit_reset", "limit_reset_claude", "limit_reset_gemini", "claude_pct", "gemini_pct"}
	for _, email := range accounts.Order {
		account := accounts.ByEmail[email]
		schema, _ := numberInt(account["quota_schema"])
		if schema != quotaSchema {
			legacy := getMap(account["legacy_quota"])
			if legacy == nil {
				legacy = make(map[string]any)
			}
			for _, key := range legacyKeys {
				if value, ok := account[key]; ok {
					legacy[key] = value
					delete(account, key)
				}
			}
			if len(legacy) > 0 {
				account["legacy_quota"] = legacy
			}
			account["quota_schema"] = quotaSchema
			changed = true
		}
		limits := getMap(account["quota_limits"])
		for key, raw := range limits {
			limit := getMap(raw)
			reset, err := parseUTC(getString(limit, "reset_at"))
			if err != nil || !reset.After(now) || reset.Sub(now) > maxLimitDuration {
				delete(limits, key)
				changed = true
			}
		}
		if len(limits) == 0 {
			delete(account, "quota_limits")
		}
	}
	return changed
}

const (
	auto429SnapshotSupersedeMinAge = 15 * time.Minute
	auto429SnapshotSupersedeMinPct = 25.0
)

// canProbeStaleAuto429Cooldown reports whether account has an active auto_429
// limit whose observed_at is at least auto429SnapshotSupersedeMinAge in the
// past while the stored quota_snapshot predates limitObs +
// auto429SnapshotSupersedeMinAge, so a fresh snapshot probe may supersede it.
func canProbeStaleAuto429Cooldown(account Account, family string, now time.Time) bool {
	if account == nil || now.IsZero() {
		return false
	}
	limits := getMap(account["quota_limits"])
	if len(limits) == 0 {
		return false
	}
	var snapObs time.Time
	if snap := getMap(account["quota_snapshot"]); snap != nil {
		snapObs, _ = parseUTC(getString(snap, "observed_at"))
	}
	family = strings.ToLower(strings.TrimSpace(family))
	hasProbableAuto429 := false
	for _, raw := range limits {
		limit := getMap(raw)
		if limit == nil {
			continue
		}
		limitFam := strings.ToLower(strings.TrimSpace(getString(limit, "family")))
		if family != "" && limitFam != "" && !familiesOverlap(account, limitFam, family) {
			continue
		}
		resetAt, resetErr := parseUTC(getString(limit, "reset_at"))
		if resetErr != nil || !resetAt.After(now) {
			continue
		}
		if getString(limit, "source") != cooldown429Source {
			// A non-auto_429 cooldown (manual or active log) would still block.
			if !isStaleLogLimitSupersededBySnapshotAt(account, limit, now) {
				return false
			}
			continue
		}
		limitObs, obsErr := parseUTC(getString(limit, "observed_at"))
		if obsErr != nil || now.Sub(limitObs) < auto429SnapshotSupersedeMinAge {
			return false
		}
		if !snapObs.IsZero() && snapObs.Sub(limitObs) >= auto429SnapshotSupersedeMinAge {
			// Snapshot already met the age floor and still didn't supersede it.
			continue
		}
		hasProbableAuto429 = true
	}
	return hasProbableAuto429
}

// isStaleLogLimitSupersededBySnapshotAt reports whether a log-derived or
// auto_429 cooldown is older than a healthy live quota_snapshot for the same
// model family at now. Log superseding reads raw snapshot capacity so a newer
// manual cooldown on the same family never blocks pruning an obsolete log limit.
// Fresh auto_429 cooldowns (<15m) remain enforced against lagging remote snapshots.
func isStaleLogLimitSupersededBySnapshotAt(account Account, limit map[string]any, now time.Time) bool {
	if account == nil || limit == nil {
		return false
	}
	src := getString(limit, "source")
	if src != "log" && src != cooldown429Source {
		return false
	}
	snapshot := getMap(account["quota_snapshot"])
	if snapshot == nil {
		return false
	}
	snapObs, err1 := parseUTC(getString(snapshot, "observed_at"))
	limitObs, err2 := parseUTC(getString(limit, "observed_at"))
	if err1 != nil || err2 != nil || unverifiedPlanQuota(account) || (!now.IsZero() && snapObs.After(now.Add(quotaFutureTolerance))) {
		return false
	}
	minPct := 5.0
	if src == cooldown429Source {
		if snapObs.Sub(limitObs) < auto429SnapshotSupersedeMinAge {
			return false
		}
		minPct = auto429SnapshotSupersedeMinPct
	} else if !snapObs.After(limitObs) {
		return false
	}
	limitFamily := getString(limit, "family")
	wait, matched := quotaWait(account, snapObs, limitFamily)
	if !matched || wait > 0 {
		return false
	}
	pct, known := rawAccountFamilyRemainingPct(account, limitFamily)
	return known && pct >= minPct
}

func isStaleLogLimitSupersededBySnapshot(account Account, limit map[string]any) bool {
	return isStaleLogLimitSupersededBySnapshotAt(account, limit, autoSwapNow())
}

// reconcileSnapshotLogLimitsAt removes stale source="log" limits (and aged
// auto_429 limits meeting supersede rules) at now.
func reconcileSnapshotLogLimitsAt(account Account, now time.Time) bool {
	if account == nil {
		return false
	}
	limits := getMap(account["quota_limits"])
	if len(limits) == 0 {
		return false
	}
	changed := false
	for key, raw := range limits {
		if isStaleLogLimitSupersededBySnapshotAt(account, getMap(raw), now) {
			delete(limits, key)
			changed = true
		}
	}
	if len(limits) == 0 {
		delete(account, "quota_limits")
	} else if changed {
		account["quota_limits"] = limits
	}
	return changed
}

// reconcileSnapshotLogLimits removes stale source="log" limits once a newer
// live quota_snapshot confirms the family has healthy remaining quota.
func reconcileSnapshotLogLimits(account Account) bool {
	return reconcileSnapshotLogLimitsAt(account, autoSwapNow())
}

func limitMapsEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok {
			return false
		}
		ma, okA := va.(map[string]any)
		mb, okB := vb.(map[string]any)
		if !okA || !okB || len(ma) != len(mb) {
			return false
		}
		for fk, fva := range ma {
			if fvb, exists := mb[fk]; !exists || fmt.Sprint(fva) != fmt.Sprint(fvb) {
				return false
			}
		}
	}
	return true
}

func cloneLimitMaps(limits map[string]any) map[string]any {
	if len(limits) == 0 {
		return nil
	}
	out := make(map[string]any, len(limits))
	for k, raw := range limits {
		if m := getMap(raw); m != nil {
			cp := make(map[string]any, len(m))
			for mk, mv := range m {
				cp[mk] = mv
			}
			out[k] = cp
		}
	}
	return out
}

func reconcileLogLimits(account Account, detected map[string]LimitRecord, evidence map[string]EvidenceRecord) bool {
	if account == nil {
		return false
	}
	origLimits := cloneLimitMaps(getMap(account["quota_limits"]))
	limits := cloneLimitMaps(origLimits)
	if limits == nil {
		limits = make(map[string]any)
	}
	for key, raw := range limits {
		limit := getMap(raw)
		if getString(limit, "source") != "log" {
			continue
		}
		event, ok := evidence[modelIdentity(getString(limit, "model"))]
		if !ok || event.State != "available" {
			continue
		}
		eventTime, _ := parseUTC(event.ObservedAt)
		limitTime, _ := parseUTC(getString(limit, "observed_at"))
		if !eventTime.Before(limitTime) {
			delete(limits, key)
		}
	}
	for key, record := range detected {
		existing := getMap(limits[key])
		if getString(existing, "source") == "manual" {
			continue
		}
		recMap := record.Map()
		if isStaleLogLimitSupersededBySnapshot(account, recMap) {
			continue
		}
		newTime, _ := parseUTC(record.ObservedAt)
		oldTime, oldErr := parseUTC(getString(existing, "observed_at"))
		if existing == nil || oldErr != nil || newTime.After(oldTime) {
			limits[key] = recMap
		}
	}
	if len(limits) == 0 {
		delete(account, "quota_limits")
	} else {
		account["quota_limits"] = limits
		_ = reconcileSnapshotLogLimits(account)
	}
	finalLimits := getMap(account["quota_limits"])
	return !limitMapsEqual(origLimits, finalLimits)
}

func oneOf(value string, options ...string) bool {
	for _, option := range options {
		if value == option {
			return true
		}
	}
	return false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
