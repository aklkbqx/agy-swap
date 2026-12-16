package hud

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

const (
	maxFleetCache            = 16
	maxSessionHist           = 32
	deltaShowSec             = 8
	fleetWriteHeartbeatSec   = 120
	sessionWriteHeartbeatSec = 120
	staleTempAge             = 60 * time.Second
)

var tempFileSeq atomic.Uint64

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:16]
}

// ResolveStateDir returns the private cache directory for ephemeral non-secret HUD state.
func ResolveStateDir(getenv func(string) string) string {
	if getenv != nil {
		if dir := strings.TrimSpace(getenv("AGY_STATUSLINE_STATE_DIR")); dir != "" {
			return dir
		}
	}
	if cacheBase, err := os.UserCacheDir(); err == nil && strings.TrimSpace(cacheBase) != "" {
		return filepath.Join(cacheBase, "agy-statusline")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("agy-statusline-%d", os.Getuid()))
}

func isTempArtifactName(name string) bool {
	return strings.HasPrefix(name, "tmp-") || strings.Contains(name, ".tmp.")
}

func sweepStaleTemps(dir string, wallNow time.Time, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !isTempArtifactName(name) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if wallNow.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// CountOrphanedTemps counts leftover temporary files in stateDir and its git/sessions subdirs.
func CountOrphanedTemps(stateDir string) int {
	total := 0
	for _, dir := range []string{stateDir, filepath.Join(stateDir, "git"), filepath.Join(stateDir, "sessions")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() && isTempArtifactName(entry.Name()) {
				total++
			}
		}
	}
	return total
}

func writeBytesAtomic(dir, path string, payload []byte, sweep bool) error {
	if fi, lerr := os.Lstat(path); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("refusing to overwrite symlinked HUD state file")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if sweep {
		sweepStaleTemps(dir, time.Now(), staleTempAge)
	}
	return nil
}

func writeJSONAtomic(dir, path string, value any) {
	writeJSONAtomicSweep(dir, path, value, false)
}

func writeJSONAtomicSweep(dir, path string, value any, sweep bool) {
	payload, err := json.Marshal(value)
	if err != nil {
		return
	}
	_ = writeBytesAtomic(dir, path, payload, sweep)
}

func loadAndUpdateFleetCache(stateDir string, data *StatusLineData, resolvedTier string, now time.Time) map[string]fleetCacheEntry {
	cachePath := filepath.Join(stateDir, "fleet.json")
	cache := readFleetCache(cachePath)

	email := strings.ToLower(strings.TrimSpace(data.Email))
	if email == "" || len(data.Quota) == 0 {
		return cache
	}

	prev, exists := cache[email]
	tier := strings.TrimSpace(resolvedTier)
	if tier == "" {
		tier = normalizeTierText(data.PlanTier)
	}
	if tier == "" && exists {
		tier = prev.Tier
	}

	if !fleetNeedsUpdate(prev, exists, tier, data.Quota, now) {
		return cache
	}

	cloned := make(map[string]QuotaBucket, len(data.Quota))
	for k, b := range data.Quota {
		if (b.ResetTime == nil || strings.TrimSpace(*b.ResetTime) == "") && b.ResetInSeconds != nil && *b.ResetInSeconds > 0 {
			ts := now.Add(time.Duration(*b.ResetInSeconds) * time.Second).UTC().Format(time.RFC3339)
			b.ResetTime = &ts
		}
		// Never persist a frozen ResetInSeconds alongside an absolute ResetTime.
		if b.ResetTime != nil && strings.TrimSpace(*b.ResetTime) != "" {
			b.ResetInSeconds = nil
		}
		cloned[k] = b
	}
	next := fleetCacheEntry{
		ObservedAt: now.UTC().Format(time.RFC3339),
		UpdatedAt:  now.Unix(),
		Tier:       tier,
		Quota:      cloned,
	}

	sweep := !exists || now.Unix()%60 == 0
	lockPath := filepath.Join(stateDir, "fleet.lock")
	locked := withFileLock(lockPath, func() {
		merged := readFleetCache(cachePath)
		if next.Tier == "" {
			if existing, ok := merged[email]; ok {
				next.Tier = existing.Tier
			}
		}
		merged[email] = next
		trimFleetCache(merged, maxFleetCache)
		writeJSONAtomicSweep(stateDir, cachePath, merged, sweep)
		cache = merged
	})
	if !locked {
		cache[email] = next
	}
	return cache
}

func readFleetCache(cachePath string) map[string]fleetCacheEntry {
	cache := make(map[string]fleetCacheEntry)
	if raw, err := os.ReadFile(cachePath); err == nil {
		_ = json.Unmarshal(raw, &cache)
	}
	return cache
}

func fleetNeedsUpdate(prev fleetCacheEntry, exists bool, tier string, quota map[string]QuotaBucket, now time.Time) bool {
	if !exists {
		return true
	}
	if prev.Tier != tier {
		return true
	}
	age := now.Unix() - prev.UpdatedAt
	if age < 0 || age >= fleetWriteHeartbeatSec {
		return true
	}
	return quotaMapsDifferNow(prev.Quota, quota, now)
}

func quotaMapsDifferNow(prev, cur map[string]QuotaBucket, now time.Time) bool {
	if len(prev) != len(cur) {
		return true
	}
	for k, va := range prev {
		vb, ok := cur[k]
		if !ok {
			return true
		}
		if va.Disabled != vb.Disabled {
			return true
		}
		if (va.RemainingFraction == nil) != (vb.RemainingFraction == nil) {
			return true
		}
		if va.RemainingFraction != nil && math.Abs(*va.RemainingFraction-*vb.RemainingFraction) > 1e-4 {
			return true
		}
		if bucketResetDiffers(va, vb, now) {
			return true
		}
	}
	return false
}

func bucketResetDiffers(prevB, nextB QuotaBucket, now time.Time) bool {
	prevStr := ""
	if prevB.ResetTime != nil {
		prevStr = strings.TrimSpace(*prevB.ResetTime)
	}
	nextStr := ""
	if nextB.ResetTime != nil {
		nextStr = strings.TrimSpace(*nextB.ResetTime)
	}
	if prevStr != "" && nextStr != "" {
		if prevStr == nextStr {
			return false
		}
		ta, oka := parseTimestamp(prevStr)
		tb, okb := parseTimestamp(nextStr)
		if !oka || !okb {
			return true
		}
		diff := ta.Sub(tb)
		if diff < 0 {
			diff = -diff
		}
		return diff > 5*time.Second
	}
	if prevStr != "" && nextStr == "" && nextB.ResetInSeconds != nil && *nextB.ResetInSeconds > 0 {
		ta, oka := parseTimestamp(prevStr)
		if !oka {
			return true
		}
		tb := now.Add(time.Duration(*nextB.ResetInSeconds) * time.Second)
		diff := ta.Sub(tb)
		if diff < 0 {
			diff = -diff
		}
		// Ignore <=5s jitter from ResetInSeconds rounding across consecutive polls.
		return diff > 5*time.Second
	}
	if prevStr == "" && nextStr == "" {
		if (prevB.ResetInSeconds == nil) != (nextB.ResetInSeconds == nil) {
			return true
		}
		if prevB.ResetInSeconds != nil && *prevB.ResetInSeconds != *nextB.ResetInSeconds {
			return true
		}
		return false
	}
	return true
}

func trimFleetCache(cache map[string]fleetCacheEntry, maxEntries int) {
	if len(cache) <= maxEntries {
		return
	}
	type pair struct {
		k  string
		ts int64
	}
	items := make([]pair, 0, len(cache))
	for k, v := range cache {
		items = append(items, pair{k, v.UpdatedAt})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ts < items[j].ts })
	for len(items) > maxEntries {
		delete(cache, items[0].k)
		items = items[1:]
	}
}

func loadAndUpdateSessionState(stateDir string, data *StatusLineData, usedTokens int, now time.Time) SessionView {
	key := firstNonEmpty(strings.TrimSpace(data.ConversationID), strings.TrimSpace(data.SessionID), "default")
	sessDir := filepath.Join(stateDir, "sessions")
	sessPath := filepath.Join(sessDir, shortHash(key)+".json")

	var entry sessionStateEntry
	exists := false
	if raw, err := os.ReadFile(sessPath); err == nil {
		if err := json.Unmarshal(raw, &entry); err == nil && entry.StartedAt > 0 {
			exists = true
		}
	}
	if !exists {
		// One-time migration fallback from legacy monolithic session.json.
		if legacyRaw, err := os.ReadFile(filepath.Join(stateDir, "session.json")); err == nil {
			var legacy map[string]sessionStateEntry
			if err := json.Unmarshal(legacyRaw, &legacy); err == nil {
				if prev, ok := legacy[key]; ok && prev.StartedAt > 0 {
					entry = prev
				}
			}
		}
	}

	nowSec := now.Unix()
	dirty := !exists
	if entry.StartedAt <= 0 {
		entry.StartedAt = nowSec
		entry.LastSeen = nowSec
		entry.LastTokens = usedTokens
		entry.DeltaBase = usedTokens
		dirty = true
	}

	if applySessionTokenDelta(&entry, usedTokens, nowSec) {
		dirty = true
	}

	if entry.LastSeen <= 0 || nowSec-entry.LastSeen >= sessionWriteHeartbeatSec || nowSec < entry.LastSeen {
		entry.LastSeen = nowSec
		if usedTokens > 0 && nowSec > entry.DeltaUntil {
			entry.LastTokens = usedTokens
			entry.DeltaBase = usedTokens
		}
		dirty = true
	}

	if dirty {
		writeJSONAtomicSweep(sessDir, sessPath, entry, !exists || nowSec%60 == 0)
		if !exists {
			pruneSessionFiles(sessDir, maxSessionHist)
		}
	}

	view := SessionView{
		ElapsedSec: maxInt64(0, nowSec-entry.StartedAt),
	}
	if nowSec <= entry.DeltaUntil && entry.DeltaTokens >= 500 {
		view.ActiveDeltaTokens = entry.DeltaTokens
	}
	return view
}

func applySessionTokenDelta(entry *sessionStateEntry, usedTokens int, nowSec int64) bool {
	if usedTokens <= 0 {
		return false
	}
	if entry.LastTokens <= 0 {
		entry.LastTokens = usedTokens
		entry.DeltaBase = usedTokens
		return true
	}
	if usedTokens < entry.LastTokens {
		// Context compaction or reset: reset baseline cleanly.
		entry.LastTokens = usedTokens
		entry.DeltaBase = usedTokens
		entry.DeltaTokens = 0
		entry.DeltaUntil = 0
		return true
	}
	if usedTokens <= entry.LastTokens {
		return false
	}

	base := entry.DeltaBase
	if nowSec > entry.DeltaUntil {
		if base <= 0 || base >= entry.LastTokens || entry.LastTokens-base >= 500 {
			base = entry.LastTokens
		}
	} else if base <= 0 {
		base = entry.LastTokens
	}
	jump := usedTokens - base
	if jump >= 500 && (nowSec > entry.DeltaUntil || usedTokens-entry.LastTokens >= 500) {
		entry.DeltaBase = base
		entry.DeltaTokens = jump
		entry.DeltaUntil = nowSec + deltaShowSec
		entry.LastTokens = usedTokens
		return true
	}
	return false
}

func pruneSessionFiles(sessDir string, maxFiles int) {
	entries, err := os.ReadDir(sessDir)
	if err != nil || len(entries) <= maxFiles {
		return
	}
	type fileAge struct {
		name string
		mod  time.Time
	}
	files := make([]fileAge, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		files = append(files, fileAge{name: entry.Name(), mod: info.ModTime()})
	}
	if len(files) <= maxFiles {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for i := 0; i < len(files)-maxFiles; i++ {
		_ = os.Remove(filepath.Join(sessDir, files[i].name))
	}
}
