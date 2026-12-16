package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const quotaCacheSchema = 1

var quotaCacheHotKeys = []string{
	"quota_snapshot",
	"cloud_project_cache",
	"gemini_absent_in_models",
	"gemini_from_models",
	"backoff_until",
}

// QuotaCache stores volatile per-account quota state separately from cold
// account identity in accounts.json so frequent refreshes require only 1 fsync.
type QuotaCache struct {
	Schema   int                        `json:"schema"`
	Accounts map[string]QuotaCacheEntry `json:"accounts"`
}

// QuotaCacheEntry holds volatile refresh state for a single normalized email.
type QuotaCacheEntry struct {
	QuotaSnapshot        map[string]any `json:"quota_snapshot,omitempty"`
	CloudProjectCache    map[string]any `json:"cloud_project_cache,omitempty"`
	GeminiAbsentInModels string         `json:"gemini_absent_in_models,omitempty"`
	GeminiFromModels     bool           `json:"gemini_from_models,omitempty"`
	BackoffUntil         string         `json:"backoff_until,omitempty"`
	UpdatedAt            string         `json:"updated_at,omitempty"`
}

// QuotaCacheUpdate describes a partial per-email update merged monotonically
// under .quota-cache.lock during SaveQuotaCache.
type QuotaCacheUpdate struct {
	Snapshot             map[string]any
	HasSnapshot          bool
	CloudProjectCache    map[string]any
	HasProjectCache      bool
	ClearProjectCache    bool
	GeminiAbsentInModels *string    // nil=keep, ""=clear, ts=set
	GeminiFromModels     *bool      // nil=keep
	BackoffUntil         *time.Time // nil=keep, IsZero()=clear, non-zero=set
}

func newEmptyQuotaCache() *QuotaCache {
	return &QuotaCache{
		Schema:   quotaCacheSchema,
		Accounts: map[string]QuotaCacheEntry{},
	}
}

func (s *Store) quotaCacheDir() string {
	if s == nil {
		return ""
	}
	if dir := strings.TrimSpace(s.paths.ConfigDir); dir != "" {
		return dir
	}
	if acc := strings.TrimSpace(s.paths.Accounts); acc != "" {
		return filepath.Dir(acc)
	}
	return ""
}

// QuotaCachePath returns the path to quota-cache.json, lazily derived when
// Paths.QuotaCache was omitted (e.g. in test fixtures).
func (s *Store) QuotaCachePath() string {
	if s == nil {
		return ""
	}
	if p := strings.TrimSpace(s.paths.QuotaCache); p != "" {
		return p
	}
	if dir := s.quotaCacheDir(); dir != "" {
		return filepath.Join(dir, "quota-cache.json")
	}
	return ""
}

func (s *Store) quotaCacheLockPath() string {
	if s == nil {
		return ""
	}
	if p := strings.TrimSpace(s.paths.QuotaCacheLock); p != "" {
		return p
	}
	if dir := s.quotaCacheDir(); dir != "" {
		return filepath.Join(dir, ".quota-cache.lock")
	}
	return ""
}

// LoadQuotaCache reads quota-cache.json fail-open. Missing, empty, or corrupt
// files return an empty cache and nil error so volatile cache issues never block
// account operations.
func (s *Store) LoadQuotaCache() (*QuotaCache, error) {
	return readQuotaCacheUnlocked(s.QuotaCachePath()), nil
}

type quotaCacheBackoffsOnly struct {
	Schema   int `json:"schema"`
	Accounts map[string]struct {
		BackoffUntil string `json:"backoff_until,omitempty"`
	} `json:"accounts"`
}

// LoadQuotaCacheBackoffs reads only normalized email -> backoff_until from
// quota-cache.json without normalizing or copying full quota snapshots.
func (s *Store) LoadQuotaCacheBackoffs() map[string]time.Time {
	out := make(map[string]time.Time)
	if s == nil {
		return out
	}
	path := s.QuotaCachePath()
	if strings.TrimSpace(path) == "" {
		return out
	}
	data, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return out
	}
	var raw quotaCacheBackoffsOnly
	if err := json.Unmarshal(data, &raw); err != nil {
		return out
	}
	if raw.Schema != 0 && raw.Schema != quotaCacheSchema {
		return out
	}
	for rawEmail, entry := range raw.Accounts {
		email := normalizeEmail(rawEmail)
		if email == "" {
			continue
		}
		if ts, err := parseUTC(strings.TrimSpace(entry.BackoffUntil)); err == nil {
			out[email] = ts
		}
	}
	return out
}

func readQuotaCacheUnlocked(path string) *QuotaCache {
	if strings.TrimSpace(path) == "" {
		return newEmptyQuotaCache()
	}
	data, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return newEmptyQuotaCache()
	}
	var raw QuotaCache
	if err := json.Unmarshal(data, &raw); err != nil {
		return newEmptyQuotaCache()
	}
	if raw.Schema != 0 && raw.Schema != quotaCacheSchema {
		return newEmptyQuotaCache()
	}
	out := newEmptyQuotaCache()
	for rawEmail, entry := range raw.Accounts {
		email := normalizeEmail(rawEmail)
		if email == "" {
			continue
		}
		out.Accounts[email] = sanitizeQuotaCacheEntry(entry, email)
	}
	return out
}

func sanitizeQuotaCacheEntry(entry QuotaCacheEntry, email string) QuotaCacheEntry {
	clean := QuotaCacheEntry{GeminiFromModels: entry.GeminiFromModels}
	if entry.QuotaSnapshot != nil {
		if norm, err := normalizeQuotaSnapshot(entry.QuotaSnapshot, email); err == nil {
			clean.QuotaSnapshot = norm
		}
	}
	if entry.CloudProjectCache != nil {
		clean.CloudProjectCache = deepCopyMap(entry.CloudProjectCache)
	}
	if ts, err := parseUTC(strings.TrimSpace(entry.GeminiAbsentInModels)); err == nil {
		clean.GeminiAbsentInModels = isoTime(ts)
	}
	if ts, err := parseUTC(strings.TrimSpace(entry.BackoffUntil)); err == nil {
		clean.BackoffUntil = isoTime(ts)
	}
	if ts, err := parseUTC(strings.TrimSpace(entry.UpdatedAt)); err == nil {
		clean.UpdatedAt = isoTime(ts)
	}
	return clean
}

// SaveQuotaCache performs a short-locked read-merge-write on quota-cache.json,
// merging updates per-email monotonically and replacing atomically with 1 fsync
// (no .bak, never touching accounts.json).
func (s *Store) SaveQuotaCache(updates map[string]QuotaCacheUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	cachePath := s.QuotaCachePath()
	lockPath := s.quotaCacheLockPath()
	if cachePath == "" || lockPath == "" {
		return errors.New("quota cache path is unavailable")
	}
	lock, err := acquireFileLock(lockPath)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	cache := readQuotaCacheUnlocked(cachePath)
	now := time.Now().UTC()
	changed := false
	for rawEmail, upd := range updates {
		email := normalizeEmail(rawEmail)
		if email == "" {
			continue
		}
		cache.Accounts[email] = mergeQuotaCacheEntry(cache.Accounts[email], email, upd, now)
		changed = true
	}
	if !changed {
		return nil
	}
	data, err := json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return atomicWriteFileSyncOnly(cachePath, data, 0o600)
}

func mergeQuotaCacheEntry(existing QuotaCacheEntry, email string, upd QuotaCacheUpdate, now time.Time) QuotaCacheEntry {
	entry := existing
	if upd.HasSnapshot && upd.Snapshot != nil {
		entry.QuotaSnapshot = mergeQuotaSnapshot(entry.QuotaSnapshot, upd.Snapshot, email)
	}
	if upd.ClearProjectCache {
		entry.CloudProjectCache = nil
	} else if upd.HasProjectCache && upd.CloudProjectCache != nil {
		entry.CloudProjectCache = mergeCloudProjectCache(entry.CloudProjectCache, upd.CloudProjectCache)
	}
	if upd.GeminiAbsentInModels != nil {
		trimmed := strings.TrimSpace(*upd.GeminiAbsentInModels)
		if trimmed == "" {
			entry.GeminiAbsentInModels = ""
		} else {
			entry.GeminiAbsentInModels = mergeTimestampMonotonic(entry.GeminiAbsentInModels, trimmed)
		}
	}
	if upd.GeminiFromModels != nil {
		entry.GeminiFromModels = *upd.GeminiFromModels
	}
	if upd.BackoffUntil != nil {
		if upd.BackoffUntil.IsZero() {
			entry.BackoffUntil = ""
		} else {
			entry.BackoffUntil = mergeTimestampMonotonic(entry.BackoffUntil, isoTime(upd.BackoffUntil.UTC()))
		}
	}
	entry.UpdatedAt = isoTime(now)
	return entry
}

func mergeQuotaSnapshot(existing, incoming map[string]any, email string) map[string]any {
	normIn, err := normalizeQuotaSnapshot(incoming, email)
	if err != nil {
		return existing
	}
	if existing == nil {
		return deepCopyMap(normIn)
	}
	normEx, exErr := normalizeQuotaSnapshot(existing, email)
	if exErr != nil {
		return deepCopyMap(normIn)
	}
	inObs, _ := parseUTC(getString(normIn, "observed_at"))
	exObs, _ := parseUTC(getString(normEx, "observed_at"))
	if !inObs.Before(exObs) {
		out := deepCopyMap(normIn)
		if cat, ok := pickNewerModelCatalog(normEx["models"], out["models"]); ok {
			out["models"] = cat
		}
		return out
	}
	out := deepCopyMap(normEx)
	if cat, ok := pickNewerModelCatalog(out["models"], normIn["models"]); ok {
		out["models"] = cat
	}
	return out
}

func pickNewerModelCatalog(existingRaw, incomingRaw any) (map[string]any, bool) {
	exCat, exOK := normalizeModelCatalog(existingRaw)
	inCat, inOK := normalizeModelCatalog(incomingRaw)
	switch {
	case !exOK && !inOK:
		return nil, false
	case !exOK:
		return deepCopyMap(inCat), true
	case !inOK:
		return deepCopyMap(exCat), true
	}
	exObs, _ := parseUTC(getString(exCat, "observed_at"))
	inObs, _ := parseUTC(getString(inCat, "observed_at"))
	if exObs.After(inObs) {
		return deepCopyMap(exCat), true
	}
	return deepCopyMap(inCat), true
}

func mergeCloudProjectCache(existing, incoming map[string]any) map[string]any {
	if incoming == nil {
		return existing
	}
	if existing == nil {
		return deepCopyMap(incoming)
	}
	inAt, inErr := parseUTC(getString(incoming, "cached_at"))
	exAt, exErr := parseUTC(getString(existing, "cached_at"))
	if exErr != nil || (inErr == nil && !inAt.Before(exAt)) {
		return deepCopyMap(incoming)
	}
	return existing
}

func mergeTimestampMonotonic(existing, incoming string) string {
	if incoming == "" {
		return ""
	}
	inTs, err := parseUTC(incoming)
	if err != nil {
		return existing
	}
	exTs, exErr := parseUTC(existing)
	if existing == "" || exErr != nil || !inTs.Before(exTs) {
		return isoTime(inTs)
	}
	return existing
}

// hydrateQuotaCache overlays volatile fields from quota-cache.json onto loaded
// accounts, preferring newer observed_at / cached_at timestamps so upgrades from
// legacy inline accounts.json remain seamless. Returns true if any hydrated
// snapshot superseded a stale log limit.
func (s *Store) hydrateQuotaCache(accounts *Accounts) bool {
	if s == nil || accounts == nil || accounts.Len() == 0 {
		return false
	}
	cache, _ := s.LoadQuotaCache()
	if cache == nil || len(cache.Accounts) == 0 {
		return false
	}
	clearedLogLimits := false
	hydrated := make(map[string]hydratedHotFields, accounts.Len())
	for _, email := range accounts.Order {
		norm := normalizeEmail(email)
		entry, ok := cache.Accounts[norm]
		if !ok {
			entry, ok = cache.Accounts[email]
		}
		if !ok {
			continue
		}
		acc := accounts.ByEmail[email]
		if acc == nil {
			continue
		}
		var h hydratedHotFields
		if entry.QuotaSnapshot != nil {
			if merged := mergeQuotaSnapshot(getMap(acc["quota_snapshot"]), entry.QuotaSnapshot, email); merged != nil {
				acc["quota_snapshot"] = merged
				h.obs = getString(merged, "observed_at")
				if reconcileSnapshotLogLimits(acc) {
					clearedLogLimits = true
				}
			}
		}
		if entry.CloudProjectCache != nil {
			h.hasProjectCache = true
			h.projectCacheAt = getString(entry.CloudProjectCache, "cached_at")
			if merged := mergeCloudProjectCache(getMap(acc["cloud_project_cache"]), entry.CloudProjectCache); merged != nil {
				acc["cloud_project_cache"] = merged
			}
		}
		if entry.GeminiAbsentInModels != "" {
			h.geminiAbsent = entry.GeminiAbsentInModels
			acc["gemini_absent_in_models"] = mergeTimestampMonotonic(getString(acc, "gemini_absent_in_models"), entry.GeminiAbsentInModels)
		}
		if entry.GeminiFromModels {
			h.geminiFromModels = true
			acc["gemini_from_models"] = true
		}
		if entry.BackoffUntil != "" {
			h.backoffUntil = entry.BackoffUntil
			acc["backoff_until"] = mergeTimestampMonotonic(getString(acc, "backoff_until"), entry.BackoffUntil)
		}
		if norm != "" {
			hydrated[norm] = h
		}
	}
	accounts.hydratedHot = hydrated
	return clearedLogLimits
}

func pruneOrphanQuotaCacheEntries(cache *QuotaCache, keep map[string]struct{}) []string {
	var pruned []string
	for email := range cache.Accounts {
		if _, ok := keep[email]; !ok {
			delete(cache.Accounts, email)
			pruned = append(pruned, email)
		}
	}
	return pruned
}

// syncQuotaCacheFromSave persists hot fields present on accounts during Store.Save
// and prunes entries for removed accounts so deleted accounts never resurrect stale
// snapshots or backoffs if re-added later.
func (s *Store) syncQuotaCacheFromSave(accounts *Accounts) error {
	rawUpdates := extractQuotaCacheUpdates(accounts)
	updatesByNorm := make(map[string]QuotaCacheUpdate, len(rawUpdates))
	for rawEmail, upd := range rawUpdates {
		if norm := normalizeEmail(rawEmail); norm != "" {
			updatesByNorm[norm] = upd
		}
	}
	hasHydratedHot := accounts != nil && len(accounts.hydratedHot) > 0
	cachePath := s.QuotaCachePath()
	lockPath := s.quotaCacheLockPath()
	if len(updatesByNorm) == 0 && !hasHydratedHot {
		if cachePath == "" {
			return nil
		}
		if _, err := os.Stat(cachePath); errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	if cachePath == "" || lockPath == "" {
		return errors.New("quota cache path is unavailable")
	}
	keep := make(map[string]struct{}, accounts.Len())
	accByNorm := make(map[string]Account, accounts.Len())
	for _, rawEmail := range accounts.Order {
		if email := normalizeEmail(rawEmail); email != "" {
			keep[email] = struct{}{}
			accByNorm[email] = accounts.ByEmail[rawEmail]
		}
	}

	lock, err := acquireFileLock(lockPath)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()

	cache := readQuotaCacheUnlocked(cachePath)
	pruned := pruneOrphanQuotaCacheEntries(cache, keep)
	resolved := make(map[string]QuotaCacheUpdate, len(updatesByNorm))
	for email, acc := range accByNorm {
		upd := updatesByNorm[email]
		_, hasUpd := updatesByNorm[email]
		existing := cache.Accounts[email]
		if h, hadH := accounts.hydratedHot[email]; hadH && acc != nil {
			if getMap(acc["cloud_project_cache"]) == nil && h.hasProjectCache &&
				existing.CloudProjectCache != nil && getString(existing.CloudProjectCache, "cached_at") == h.projectCacheAt {
				upd.ClearProjectCache = true
				hasUpd = true
			}
			if strings.TrimSpace(getString(acc, "gemini_absent_in_models")) == "" && h.geminiAbsent != "" &&
				existing.GeminiAbsentInModels == h.geminiAbsent {
				empty := ""
				upd.GeminiAbsentInModels = &empty
				hasUpd = true
			}
			if _, present := acc["gemini_from_models"]; !present && h.geminiFromModels && existing.GeminiFromModels {
				f := false
				upd.GeminiFromModels = &f
				hasUpd = true
			}
			if strings.TrimSpace(getString(acc, "backoff_until")) == "" && h.backoffUntil != "" &&
				existing.BackoffUntil == h.backoffUntil {
				zero := time.Time{}
				upd.BackoffUntil = &zero
				hasUpd = true
			}
		}
		if hasUpd {
			resolved[email] = upd
		}
	}
	if len(resolved) == 0 && len(pruned) == 0 {
		return nil
	}
	now := time.Now().UTC()
	nextHydrated := make(map[string]hydratedHotFields, len(accByNorm))
	if accounts.hydratedHot != nil {
		for k, v := range accounts.hydratedHot {
			if _, alive := keep[k]; alive {
				nextHydrated[k] = v
			}
		}
	}
	for email, upd := range resolved {
		existing := cache.Accounts[email]
		if upd.HasSnapshot && upd.Snapshot != nil {
			if normIn, normErr := normalizeQuotaSnapshot(upd.Snapshot, email); normErr == nil {
				inObs := getString(normIn, "observed_at")
				diskObs := getString(existing.QuotaSnapshot, "observed_at")
				prevObs := nextHydrated[email].obs
				inTs, inErr := parseUTC(inObs)
				exTs, exErr := parseUTC(diskObs)
				if prevObs != "" && diskObs == prevObs && inObs != prevObs && inErr == nil && exErr == nil && inTs.Before(exTs) {
					existing.QuotaSnapshot = deepCopyMap(normIn)
					upd.HasSnapshot = false
				}
			}
		}
		merged := mergeQuotaCacheEntry(existing, email, upd, now)
		cache.Accounts[email] = merged
		nextHydrated[email] = hydratedHotFields{
			obs:              getString(merged.QuotaSnapshot, "observed_at"),
			hasProjectCache:  merged.CloudProjectCache != nil,
			projectCacheAt:   getString(merged.CloudProjectCache, "cached_at"),
			geminiAbsent:     merged.GeminiAbsentInModels,
			geminiFromModels: merged.GeminiFromModels,
			backoffUntil:     merged.BackoffUntil,
		}
	}
	data, err := json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := atomicWriteFileSyncOnly(cachePath, data, 0o600); err != nil {
		return err
	}
	accounts.hydratedHot = nextHydrated
	return nil
}

func stripHotFieldsForColdStore(accounts *Accounts) *Accounts {
	cold := &Accounts{
		Order:   append([]string(nil), accounts.Order...),
		ByEmail: make(map[string]Account, len(accounts.ByEmail)),
	}
	for email, acc := range accounts.ByEmail {
		copied := make(Account, len(acc))
		for k, v := range acc {
			if isQuotaCacheHotKey(k) {
				continue
			}
			copied[k] = v
		}
		cold.ByEmail[email] = copied
	}
	return cold
}

func isQuotaCacheHotKey(key string) bool {
	for _, hot := range quotaCacheHotKeys {
		if key == hot {
			return true
		}
	}
	return false
}

func extractQuotaCacheUpdates(accounts *Accounts) map[string]QuotaCacheUpdate {
	if accounts == nil || accounts.Len() == 0 {
		return nil
	}
	updates := make(map[string]QuotaCacheUpdate)
	for _, email := range accounts.Order {
		acc := accounts.ByEmail[email]
		if acc == nil {
			continue
		}
		var upd QuotaCacheUpdate
		hasAny := false
		if snap := getMap(acc["quota_snapshot"]); snap != nil {
			upd.Snapshot = snap
			upd.HasSnapshot = true
			hasAny = true
		}
		if pc := getMap(acc["cloud_project_cache"]); pc != nil {
			upd.CloudProjectCache = pc
			upd.HasProjectCache = true
			hasAny = true
		}
		if ga := strings.TrimSpace(getString(acc, "gemini_absent_in_models")); ga != "" {
			upd.GeminiAbsentInModels = &ga
			hasAny = true
		}
		if gf, ok := acc["gemini_from_models"].(bool); ok {
			upd.GeminiFromModels = &gf
			hasAny = true
		}
		if bu := strings.TrimSpace(getString(acc, "backoff_until")); bu != "" {
			if ts, err := parseUTC(bu); err == nil {
				upd.BackoffUntil = &ts
				hasAny = true
			}
		}
		if hasAny {
			updates[email] = upd
		}
	}
	return updates
}
