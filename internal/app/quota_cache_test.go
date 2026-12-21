package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeTestQuotaSnapshot(observed time.Time, fraction float64, models map[string]any) map[string]any {
	snap := map[string]any{
		"observed_at": isoTime(observed),
		"tier":        map[string]any{"id": "g1-pro-tier", "name": "Google AI Pro", "paid": true, "source": "paid"},
		"groups": []any{
			map[string]any{
				"id":   "gemini",
				"name": "Gemini models",
				"buckets": []any{
					map[string]any{
						"id":                 "g-5h",
						"name":               "5h",
						"window":             "5h",
						"remaining_fraction": fraction,
						"reset_at":           isoTime(observed.Add(3 * time.Hour)),
					},
				},
			},
		},
	}
	if models != nil {
		snap["models"] = models
	}
	return snap
}

func makeTestModelCatalog(observed time.Time, available ...string) map[string]any {
	avail := make([]any, len(available))
	for i, id := range available {
		avail[i] = id
	}
	return map[string]any{
		"observed_at": isoTime(observed),
		"available":   avail,
		"disabled":    []any{},
	}
}

func TestQuotaCachePathLazyDerivation(t *testing.T) {
	dir := t.TempDir()

	s1 := NewStore(Paths{ConfigDir: dir})
	if got, want := s1.QuotaCachePath(), filepath.Join(dir, "quota-cache.json"); got != want {
		t.Fatalf("ConfigDir fallback path = %q, want %q", got, want)
	}

	s2 := NewStore(Paths{Accounts: filepath.Join(dir, "accounts.json")})
	if got, want := s2.QuotaCachePath(), filepath.Join(dir, "quota-cache.json"); got != want {
		t.Fatalf("Accounts dir fallback path = %q, want %q", got, want)
	}

	custom := filepath.Join(dir, "custom-cache.json")
	s3 := NewStore(Paths{ConfigDir: dir, QuotaCache: custom})
	if got := s3.QuotaCachePath(); got != custom {
		t.Fatalf("explicit path = %q, want %q", got, custom)
	}
}

func TestLoadQuotaCacheFailOpenOnMissingEmptyAndCorrupt(t *testing.T) {
	paths := testPaths(t)
	s := NewStore(paths)
	cachePath := s.QuotaCachePath()

	// Missing file -> empty cache, nil error.
	cache, err := s.LoadQuotaCache()
	if err != nil || cache == nil || len(cache.Accounts) != 0 {
		t.Fatalf("missing file: cache=%+v err=%v", cache, err)
	}

	if mkErr := os.MkdirAll(filepath.Dir(cachePath), 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	for name, content := range map[string]string{
		"0-byte":       "",
		"whitespace":   "   \n\t ",
		"corrupt-json": "{truncated",
		"wrong-schema": `{"schema":999,"accounts":{"a@example.com":{}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if writeErr := os.WriteFile(cachePath, []byte(content), 0o600); writeErr != nil {
				t.Fatal(writeErr)
			}
			got, loadErr := s.LoadQuotaCache()
			if loadErr != nil || got == nil || len(got.Accounts) != 0 {
				t.Fatalf("%s should fail open with empty cache, got cache=%+v err=%v", name, got, loadErr)
			}
		})
	}

	// Corrupt single entry snapshot drops only that snapshot while preserving sibling account.
	now := time.Now().UTC().Truncate(time.Second)
	partial := map[string]any{
		"schema": 1,
		"accounts": map[string]any{
			"good@example.com": map[string]any{
				"quota_snapshot": makeTestQuotaSnapshot(now, 0.75, nil),
			},
			"bad@example.com": map[string]any{
				"quota_snapshot": map[string]any{"observed_at": "not-a-time"},
				"backoff_until":  isoTime(now.Add(5 * time.Minute)),
			},
		},
	}
	raw, _ := json.Marshal(partial)
	if writeErr := os.WriteFile(cachePath, raw, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	got, err := s.LoadQuotaCache()
	if err != nil {
		t.Fatalf("partial corrupt load errored: %v", err)
	}
	if got.Accounts["good@example.com"].QuotaSnapshot == nil {
		t.Fatal("valid sibling snapshot was lost")
	}
	if got.Accounts["bad@example.com"].QuotaSnapshot != nil {
		t.Fatal("invalid snapshot should have been dropped")
	}
	if got.Accounts["bad@example.com"].BackoffUntil == "" {
		t.Fatal("valid backoff_until on bad snapshot entry was lost")
	}
}

func TestSaveQuotaCacheMonotonicMergePreservesModelsAndNeverTouchesAccounts(t *testing.T) {
	paths := testPaths(t)
	s := NewStore(paths)
	t1 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute)
	t3 := t1.Add(20 * time.Minute)

	cat1 := makeTestModelCatalog(t1, "gemini-3-pro", "claude-4-sonnet")
	snap1 := makeTestQuotaSnapshot(t1, 0.80, cat1)
	pc1 := map[string]any{"project_id": "proj-1", "tier": map[string]any{"id": "g1-pro-tier", "name": "Pro"}, "tier_source": "paid", "cached_at": isoTime(t1)}
	absent1 := isoTime(t1.Add(6 * time.Hour))
	fromModelsTrue := true
	backoff1 := t1.Add(5 * time.Minute)

	if err := s.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"User@Example.COM": {
			Snapshot:             snap1,
			HasSnapshot:          true,
			CloudProjectCache:    pc1,
			HasProjectCache:      true,
			GeminiAbsentInModels: &absent1,
			GeminiFromModels:     &fromModelsTrue,
			BackoffUntil:         &backoff1,
		},
	}); err != nil {
		t.Fatalf("first SaveQuotaCache failed: %v", err)
	}

	// accounts.json and .bak must NOT be created by SaveQuotaCache.
	if _, err := os.Stat(paths.Accounts); !os.IsNotExist(err) {
		t.Fatalf("SaveQuotaCache unexpectedly created accounts.json: %v", err)
	}
	if _, err := os.Stat(s.QuotaCachePath() + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("SaveQuotaCache unexpectedly created .bak file: %v", err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(s.QuotaCachePath())
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("quota-cache.json perm = %v err=%v, want 0600", info, err)
		}
	}

	// Newer snapshot WITHOUT models (e.g. local hub/statusline) MUST preserve cat1!
	snap2NoModels := makeTestQuotaSnapshot(t2, 0.65, nil)
	earlierBackoff := t1.Add(2 * time.Minute)
	if err := s.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"user@example.com": {
			Snapshot:     snap2NoModels,
			HasSnapshot:  true,
			BackoffUntil: &earlierBackoff, // earlier than backoff1 -> must NOT shorten backoff1!
		},
	}); err != nil {
		t.Fatalf("second SaveQuotaCache failed: %v", err)
	}

	// Stale snapshot (t1 < t2) MUST NOT clobber snap2, and older project cache MUST NOT clobber pc1.
	olderPC := map[string]any{"project_id": "proj-old", "cached_at": isoTime(t1.Add(-time.Hour))}
	if err := s.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"user@example.com": {
			Snapshot:          makeTestQuotaSnapshot(t1, 0.99, nil),
			HasSnapshot:       true,
			CloudProjectCache: olderPC,
			HasProjectCache:   true,
		},
	}); err != nil {
		t.Fatalf("stale SaveQuotaCache failed: %v", err)
	}

	cache, err := s.LoadQuotaCache()
	if err != nil {
		t.Fatal(err)
	}
	entry := cache.Accounts["user@example.com"]
	if gotObs := getString(entry.QuotaSnapshot, "observed_at"); gotObs != isoTime(t2) {
		t.Fatalf("observed_at = %q, want %q (stale write clobbered newer)", gotObs, isoTime(t2))
	}
	if entry.QuotaSnapshot["models"] == nil {
		t.Fatal("existing models catalog was lost when newer hub/statusline snapshot omitted models")
	}
	if getString(entry.CloudProjectCache, "project_id") != "proj-1" {
		t.Fatalf("older cloud_project_cache overwrote newer: %#v", entry.CloudProjectCache)
	}
	if entry.BackoffUntil != isoTime(backoff1) {
		t.Fatalf("earlier backoff shortened existing backoff: got %q want %q", entry.BackoffUntil, isoTime(backoff1))
	}
	if !entry.GeminiFromModels || entry.GeminiAbsentInModels != absent1 {
		t.Fatalf("gemini flags mutated unexpectedly: fromModels=%v absent=%q", entry.GeminiFromModels, entry.GeminiAbsentInModels)
	}

	// Explicit clears (ClearProjectCache, "" GeminiAbsentInModels, zero BackoffUntil, false GeminiFromModels).
	clearAbsent := ""
	fromModelsFalse := false
	clearBackoff := time.Time{}
	if err := s.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"user@example.com": {
			Snapshot:             makeTestQuotaSnapshot(t3, 0.50, makeTestModelCatalog(t3, "gemini-3-pro")),
			HasSnapshot:          true,
			ClearProjectCache:    true,
			GeminiAbsentInModels: &clearAbsent,
			GeminiFromModels:     &fromModelsFalse,
			BackoffUntil:         &clearBackoff,
		},
	}); err != nil {
		t.Fatalf("clear SaveQuotaCache failed: %v", err)
	}
	cache2, _ := s.LoadQuotaCache()
	entry2 := cache2.Accounts["user@example.com"]
	if entry2.CloudProjectCache != nil || entry2.GeminiAbsentInModels != "" || entry2.GeminiFromModels || entry2.BackoffUntil != "" {
		t.Fatalf("explicit clears did not take effect: %+v", entry2)
	}
	if getString(entry2.QuotaSnapshot, "observed_at") != isoTime(t3) {
		t.Fatalf("expected t3 snapshot, got %q", getString(entry2.QuotaSnapshot, "observed_at"))
	}
}

func TestSaveQuotaCacheConcurrentWritersNeverLoseUpdates(t *testing.T) {
	paths := testPaths(t)
	s := NewStore(paths)
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	const workers = 16
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			email := fmt.Sprintf("acct%d@example.com", i)
			snap := makeTestQuotaSnapshot(base.Add(time.Duration(i)*time.Minute), float64(i+1)/float64(workers+1), nil)
			if err := s.SaveQuotaCache(map[string]QuotaCacheUpdate{
				email: {Snapshot: snap, HasSnapshot: true},
			}); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent SaveQuotaCache error: %v", err)
	}

	cache, err := s.LoadQuotaCache()
	if err != nil {
		t.Fatal(err)
	}
	if len(cache.Accounts) != workers {
		t.Fatalf("expected %d accounts in cache after concurrent writes, got %d", workers, len(cache.Accounts))
	}
}

func TestStoreSaveSplitsColdAndHotAndLoadHydratesTransparently(t *testing.T) {
	paths := testPaths(t)
	s := NewStore(paths)
	t1 := time.Date(2026, 5, 10, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(30 * time.Minute)

	accounts := NewAccounts()
	snap1 := makeTestQuotaSnapshot(t1, 0.70, makeTestModelCatalog(t1, "gemini-3-pro"))
	pc1 := map[string]any{"project_id": "proj-alpha", "tier": map[string]any{"id": "g1-pro-tier", "name": "Pro"}, "tier_source": "paid", "cached_at": isoTime(t1)}
	accounts.Set("alpha@example.com", Account{
		"email":                   "alpha@example.com",
		"name":                    "Alpha",
		"quota_snapshot":          snap1,
		"cloud_project_cache":     pc1,
		"gemini_absent_in_models": isoTime(t1.Add(6 * time.Hour)),
		"gemini_from_models":      true,
		"backoff_until":           isoTime(t1.Add(10 * time.Minute)),
		"quota_limits": map[string]any{
			"log:gemini": map[string]any{
				"model":       "gemini-3-pro",
				"family":      "gemini",
				"source":      "log",
				"observed_at": isoTime(t1.Add(5 * time.Minute)),
				"reset_at":    isoTime(t2.Add(2 * time.Hour)),
			},
		},
	})

	if err := s.Save(accounts); err != nil {
		t.Fatalf("Store.Save failed: %v", err)
	}

	// Caller's in-memory accounts must retain hot fields after Save.
	if getMap(accounts.ByEmail["alpha@example.com"]["quota_snapshot"]) == nil {
		t.Fatal("Store.Save stripped hot fields from caller's in-memory Account")
	}

	// Cold accounts.json on disk must NOT contain hot volatile fields.
	rawAccounts, err := os.ReadFile(paths.Accounts)
	if err != nil {
		t.Fatal(err)
	}
	for _, hotKey := range quotaCacheHotKeys {
		if strings.Contains(string(rawAccounts), `"`+hotKey+`"`) {
			t.Fatalf("cold accounts.json should not contain volatile key %q", hotKey)
		}
	}

	// Store.Load(false) must transparently hydrate all 5 hot fields.
	loaded, err := s.Load(false)
	if err != nil {
		t.Fatalf("Store.Load failed: %v", err)
	}
	acc := loaded.ByEmail["alpha@example.com"]
	if getString(getMap(acc["quota_snapshot"]), "observed_at") != isoTime(t1) {
		t.Fatalf("hydrated quota_snapshot observed_at mismatch: %#v", acc["quota_snapshot"])
	}
	if getString(getMap(acc["cloud_project_cache"]), "project_id") != "proj-alpha" {
		t.Fatalf("hydrated cloud_project_cache mismatch: %#v", acc["cloud_project_cache"])
	}
	if getString(acc, "gemini_absent_in_models") == "" || acc["gemini_from_models"] != true || getString(acc, "backoff_until") == "" {
		t.Fatalf("missing hydrated volatile fields: %#v", acc)
	}
	// At t1 (< log observed_at t1+5m), stale log limit is still present.
	if getMap(acc["quota_limits"]) == nil {
		t.Fatal("log limit newer than t1 snapshot should still be present")
	}

	// Write a newer snapshot (t2 > log observed_at) ONLY to quota-cache.json.
	// Store.Load(false) must hydrate t2 AND clear superseded source="log" limit!
	if saveErr := s.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"alpha@example.com": {
			Snapshot:    makeTestQuotaSnapshot(t2, 0.85, nil),
			HasSnapshot: true,
		},
	}); saveErr != nil {
		t.Fatalf("SaveQuotaCache t2 failed: %v", saveErr)
	}

	loaded2, err := s.Load(false)
	if err != nil {
		t.Fatalf("second Store.Load failed: %v", err)
	}
	acc2 := loaded2.ByEmail["alpha@example.com"]
	if getString(getMap(acc2["quota_snapshot"]), "observed_at") != isoTime(t2) {
		t.Fatalf("expected hydrated t2 snapshot, got %#v", acc2["quota_snapshot"])
	}
	if getMap(acc2["quota_snapshot"])["models"] == nil {
		t.Fatal("models catalog from t1 should be preserved when t2 omitted models")
	}
	if getMap(acc2["quota_limits"]) != nil {
		t.Fatalf("expected hydrated t2 snapshot to supersede stale log limit, got %#v", acc2["quota_limits"])
	}
}

func TestStoreLoadPrefersNewerBetweenLegacyInlineAccountsAndQuotaCache(t *testing.T) {
	paths := testPaths(t)
	s := NewStore(paths)
	tOld := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	tNew := tOld.Add(time.Hour)

	// Simulate legacy accounts.json containing inline quota_snapshot at tNew.
	if err := os.MkdirAll(paths.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	legacyDoc := map[string]any{
		"legacy@example.com": map[string]any{
			"email":          "legacy@example.com",
			"name":           "Legacy",
			"quota_snapshot": makeTestQuotaSnapshot(tNew, 0.90, nil),
		},
	}
	raw, _ := json.Marshal(legacyDoc)
	if err := os.WriteFile(paths.Accounts, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// Write an OLDER snapshot at tOld in quota-cache.json.
	if err := s.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"legacy@example.com": {
			Snapshot:    makeTestQuotaSnapshot(tOld, 0.10, nil),
			HasSnapshot: true,
		},
	}); err != nil {
		t.Fatal(err)
	}

	loaded, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	snap := getMap(loaded.ByEmail["legacy@example.com"]["quota_snapshot"])
	if got := getString(snap, "observed_at"); got != isoTime(tNew) {
		t.Fatalf("older quota-cache.json clobbered newer legacy inline snapshot: got %q want %q", got, isoTime(tNew))
	}
}

func TestStoreSaveHonorsIntentionalRewindWithoutClobberingConcurrentPeer(t *testing.T) {
	paths := testPaths(t)
	s := NewStore(paths)
	t1 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	t3 := t2.Add(time.Hour)

	accounts := NewAccounts()
	accounts.Set("a@example.com", Account{"email": "a@example.com", "name": "A", "quota_snapshot": makeTestQuotaSnapshot(t2, 0.50, nil)})
	if err := s.Save(accounts); err != nil {
		t.Fatal(err)
	}

	// Case 1: Caller loads t2, explicitly replaces snapshot with older t1 while no peer moved disk -> Save honors t1.
	loaded, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	loaded.ByEmail["a@example.com"]["quota_snapshot"] = makeTestQuotaSnapshot(t1, 0.10, nil)
	if saveErr := s.Save(loaded); saveErr != nil {
		t.Fatal(saveErr)
	}
	reloaded, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if got := getString(getMap(reloaded.ByEmail["a@example.com"]["quota_snapshot"]), "observed_at"); got != isoTime(t1) {
		t.Fatalf("intentional rewind via Store.Save did not persist: got %q want %q", got, isoTime(t1))
	}

	// Case 2: Concurrent peer writes newer t3 via SaveQuotaCache while cold caller only renames account -> t3 MUST survive.
	if saveErr := s.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"a@example.com": {Snapshot: makeTestQuotaSnapshot(t3, 0.90, nil), HasSnapshot: true},
	}); saveErr != nil {
		t.Fatal(saveErr)
	}
	reloaded.ByEmail["a@example.com"]["name"] = "A Renamed"
	if saveErr := s.Save(reloaded); saveErr != nil {
		t.Fatal(saveErr)
	}
	final, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if got := getString(getMap(final.ByEmail["a@example.com"]["quota_snapshot"]), "observed_at"); got != isoTime(t3) {
		t.Fatalf("cold Store.Save clobbered concurrent peer t3 snapshot: got %q want %q", got, isoTime(t3))
	}
	if got := getString(final.ByEmail["a@example.com"], "name"); got != "A Renamed" {
		t.Fatalf("cold rename lost: got %q", got)
	}
}

func TestStoreSavePrunesDeletedAccountsFromQuotaCache(t *testing.T) {
	paths := testPaths(t)
	s := NewStore(paths)
	t1 := time.Date(2026, 5, 10, 10, 0, 0, 0, time.UTC)

	// Saving an empty store when quota-cache.json does not exist must not create one.
	accounts := NewAccounts()
	if saveErr := s.Save(accounts); saveErr != nil {
		t.Fatalf("empty Store.Save failed: %v", saveErr)
	}
	if _, statErr := os.Stat(s.QuotaCachePath()); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected no quota-cache.json for empty store, stat err=%v", statErr)
	}

	accounts.Set("keep@example.com", Account{
		"email":          "keep@example.com",
		"name":           "Keep",
		"quota_snapshot": makeTestQuotaSnapshot(t1, 0.80, nil),
	})
	accounts.Set("drop@example.com", Account{
		"email":          "drop@example.com",
		"name":           "Drop",
		"quota_snapshot": makeTestQuotaSnapshot(t1, 0.10, nil),
		"backoff_until":  isoTime(t1.Add(30 * time.Minute)),
	})
	if saveErr := s.Save(accounts); saveErr != nil {
		t.Fatal(saveErr)
	}

	// Delete drop@example.com and save -> quota-cache.json must prune drop@example.com.
	loaded, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	loaded.Delete("drop@example.com")
	if saveErr := s.Save(loaded); saveErr != nil {
		t.Fatal(saveErr)
	}
	cache, err := s.LoadQuotaCache()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := cache.Accounts["drop@example.com"]; exists {
		t.Fatalf("deleted account still present in quota-cache.json: %+v", cache.Accounts["drop@example.com"])
	}
	if _, exists := cache.Accounts["keep@example.com"]; !exists {
		t.Fatal("remaining account unexpectedly removed from quota-cache.json")
	}

	// Re-adding drop@example.com without hot fields must NOT resurrect stale snapshot/backoff.
	loaded2, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	loaded2.Set("drop@example.com", Account{"email": "drop@example.com", "name": "Drop Fresh"})
	if saveErr := s.Save(loaded2); saveErr != nil {
		t.Fatal(saveErr)
	}
	reloaded, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	dropAcc := reloaded.ByEmail["drop@example.com"]
	if getMap(dropAcc["quota_snapshot"]) != nil || getString(dropAcc, "backoff_until") != "" {
		t.Fatalf("re-added account resurrected stale cache state: %#v", dropAcc)
	}

	// Deleting all remaining accounts empties quota-cache.json.
	reloaded.Delete("keep@example.com")
	reloaded.Delete("drop@example.com")
	if saveErr := s.Save(reloaded); saveErr != nil {
		t.Fatal(saveErr)
	}
	emptyCache, err := s.LoadQuotaCache()
	if err != nil {
		t.Fatal(err)
	}
	if len(emptyCache.Accounts) != 0 {
		t.Fatalf("expected empty quota-cache.json after deleting all accounts, got %+v", emptyCache.Accounts)
	}
}

func TestStoreSaveForwardModelLessSnapshotPreservesCachedModels(t *testing.T) {
	s := NewStore(testPaths(t))
	t1 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute)
	snap1 := makeTestQuotaSnapshot(t1, 0.80, map[string]any{
		"observed_at": isoTime(t1),
		"available":   []any{"gemini-4-neon"},
	})
	accs := NewAccounts()
	accs.Set("m@example.com", Account{"email": "m@example.com", "quota_snapshot": snap1})
	if err := s.Save(accs); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	loaded.ByEmail["m@example.com"]["quota_snapshot"] = makeTestQuotaSnapshot(t2, 0.65, nil)
	if saveErr := s.Save(loaded); saveErr != nil {
		t.Fatal(saveErr)
	}
	reloaded, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	snap2 := getMap(reloaded.ByEmail["m@example.com"]["quota_snapshot"])
	if getMap(snap2["models"]) == nil {
		t.Fatalf("forward model-less Store.Save wiped cached models catalog: %#v", snap2)
	}
	if getString(snap2, "observed_at") != isoTime(t2) {
		t.Fatalf("observed_at = %q, want %q", getString(snap2, "observed_at"), isoTime(t2))
	}
}

func TestStoreSaveWithInterleavedLoadDoesNotClobberNewerPeerSnapshot(t *testing.T) {
	s := NewStore(testPaths(t))
	t1 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute)
	accs := NewAccounts()
	accs.Set("peer@example.com", Account{"email": "peer@example.com", "name": "Old", "quota_snapshot": makeTestQuotaSnapshot(t1, 0.80, nil)})
	if err := s.Save(accs); err != nil {
		t.Fatal(err)
	}
	callerA, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if cacheErr := s.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"peer@example.com": {
			Snapshot:    makeTestQuotaSnapshot(t2, 0.30, nil),
			HasSnapshot: true,
		},
	}); cacheErr != nil {
		t.Fatal(cacheErr)
	}
	// Interleaved load by Caller B must NOT trick Caller A's Save into rewinding t2 -> t1.
	if _, loadErr := s.Load(false); loadErr != nil {
		t.Fatal(loadErr)
	}
	callerA.ByEmail["peer@example.com"]["name"] = "Renamed"
	if saveErr := s.Save(callerA); saveErr != nil {
		t.Fatal(saveErr)
	}
	cache, err := s.LoadQuotaCache()
	if err != nil {
		t.Fatal(err)
	}
	if got := getString(cache.Accounts["peer@example.com"].QuotaSnapshot, "observed_at"); got != isoTime(t2) {
		t.Fatalf("interleaved load caused stale Save to overwrite peer observed_at: got %q, want %q", got, isoTime(t2))
	}
}

func TestStoreSavePropagatesDeletedHotFieldsWithoutClobberingPeer(t *testing.T) {
	s := NewStore(testPaths(t))
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	accs := NewAccounts()
	accs.Set("del@example.com", Account{"email": "del@example.com", "name": "Del"})
	if err := s.Save(accs); err != nil {
		t.Fatal(err)
	}
	absentAt := isoTime(now)
	fromModels := true
	boAt := now.Add(time.Hour)
	if err := s.SaveQuotaCache(map[string]QuotaCacheUpdate{
		"del@example.com": {
			CloudProjectCache:    map[string]any{"project_id": "p1", "cached_at": absentAt, "tier": map[string]any{"id": "g1-pro-tier"}, "tier_source": "paid"},
			HasProjectCache:      true,
			GeminiAbsentInModels: &absentAt,
			GeminiFromModels:     &fromModels,
			BackoffUntil:         &boAt,
		},
	}); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	acc := loaded.ByEmail["del@example.com"]
	delete(acc, "cloud_project_cache")
	delete(acc, "gemini_absent_in_models")
	delete(acc, "gemini_from_models")
	delete(acc, "backoff_until")
	if saveErr := s.Save(loaded); saveErr != nil {
		t.Fatal(saveErr)
	}
	reloaded, err := s.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	rAcc := reloaded.ByEmail["del@example.com"]
	for _, k := range []string{"cloud_project_cache", "gemini_absent_in_models", "gemini_from_models", "backoff_until"} {
		if _, exists := rAcc[k]; exists {
			t.Fatalf("deleted hot field %q resurrected on Load: %#v", k, rAcc)
		}
	}
}
