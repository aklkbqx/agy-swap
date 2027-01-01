package app

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
)

const (
	geminiModelHintTTL     = 6 * time.Hour
	unifiedFallbackMemoTTL = 10 * time.Minute
)

func (q *QuotaService) memoTTL() time.Duration {
	if q == nil {
		return quotaProjectMemo
	}
	q.mu.Lock()
	ttl := q.projectMemoTTL
	q.mu.Unlock()
	if ttl > 0 {
		return ttl
	}
	return quotaProjectMemo
}

func (q *QuotaService) setProjectMemoTTL(ttl time.Duration) {
	if q == nil || ttl <= 0 {
		return
	}
	q.mu.Lock()
	q.projectMemoTTL = ttl
	q.mu.Unlock()
}

func (q *QuotaService) getConcurrency() int {
	if q == nil {
		return 4
	}
	q.mu.Lock()
	n := q.maxConcurrency
	q.mu.Unlock()
	if n <= 0 {
		return 4
	}
	if n > 8 {
		return 8
	}
	return n
}

func (q *QuotaService) setConcurrency(n int) {
	if q == nil || n < 1 {
		return
	}
	if n > 8 {
		n = 8
	}
	q.mu.Lock()
	q.maxConcurrency = n
	q.mu.Unlock()
}

func projectMemoKey(email string) string {
	if norm := normalizeEmail(email); norm != "" {
		return norm
	}
	return email
}

func (q *QuotaService) memoAllowed(memo quotaProject, age time.Duration, ttl time.Duration) bool {
	if age < 0 || age >= ttl || (memo.project == "" && !memo.unified) || memo.tier == nil || memo.tierSource == "" {
		return false
	}
	if memo.aicode && q.http != nil && q.http.aicodeEndpoint() == "" {
		return false
	}
	if memo.unified && !memo.aicode {
		// Re-probe legacy v3.2.1 unified caches and fallbacks on a shorter TTL
		// once AICode is enabled so accounts auto-heal without hitting AICode
		// on every single refresh.
		if oneOf(memo.tierSource, "current", "fallback") && age >= min(ttl, unifiedFallbackMemoTTL) {
			if memo.tierSource == "fallback" || (q.http != nil && q.http.aicodeEndpoint() != "") {
				return false
			}
		}
	}
	return true
}

func (q *QuotaService) rememberedProject(account Account, email string) (quotaProject, bool) {
	ttl := q.memoTTL()
	now := q.clock()
	key := projectMemoKey(email)
	cached := getMap(account["cloud_project_cache"])
	cachedAt, err := parseUTC(getString(cached, "cached_at"))
	q.mu.Lock()
	defer q.mu.Unlock()
	// A store-backed unified account without its memo may have been
	// invalidated by another process after an authorization failure.
	if memo, ok := q.projects[key]; ok && memo.aicode && q.store != nil && cached == nil {
		delete(q.projects, key)
		return quotaProject{}, false
	}
	// The account may have been reloaded after a different process forced a
	// license refresh. On equal timestamps the persisted choice wins.
	if memo, ok := q.projects[key]; ok && (err != nil || cachedAt.After(now) || memo.at.After(cachedAt)) && q.memoAllowed(memo, now.Sub(memo.at), ttl) {
		return memo, true
	}
	if err != nil || cachedAt.After(now) {
		return quotaProject{}, false
	}
	proj := strings.TrimSpace(getString(cached, "project_id"))
	unified, _ := cached["unified"].(bool)
	aicode, _ := cached["aicode"].(bool)
	tier := getMap(cached["tier"])
	tierSource := cleanText(getString(cached, "tier_source"))
	tierPaid, hasPaid := cached["paid"].(bool)
	tierTrial := tierMapIsTrial(tier) || tierMapIsTrial(cached)
	if tierTrial {
		tierPaid = false
	} else if !hasPaid && tier != nil {
		tierPaid = !isFreeTierID(getString(tier, "id")) && tierSource != "current" && tierSource != "fallback"
	}
	m := quotaProject{project: proj, tier: deepCopyMap(tier), tierSource: tierSource, tierPaid: tierPaid, tierTrial: tierTrial, unified: unified, aicode: aicode, at: cachedAt}
	if !q.memoAllowed(m, now.Sub(cachedAt), ttl) {
		delete(q.projects, key)
		return quotaProject{}, false
	}
	if q.projects == nil {
		q.projects = map[string]quotaProject{}
	}
	q.projects[key] = m
	return m, true
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyValue(v)
	}
	return out
}

func (q *QuotaService) rememberProject(account Account, email string, memo quotaProject) {
	now := q.clock().UTC()
	memo.at = now
	key := projectMemoKey(email)
	q.mu.Lock()
	if q.projects == nil {
		q.projects = map[string]quotaProject{}
	}
	q.projects[key] = memo
	q.mu.Unlock()
	if account != nil && (memo.project != "" || memo.unified) && memo.tier != nil {
		account["cloud_project_cache"] = map[string]any{
			"project_id":  memo.project,
			"unified":     memo.unified,
			"aicode":      memo.aicode,
			"tier":        deepCopyMap(memo.tier),
			"tier_source": memo.tierSource,
			"paid":        memo.tierPaid,
			"trial":       memo.tierTrial,
			"cached_at":   isoTime(now),
		}
	}
}

func (q *QuotaService) forgetProject(account Account, email string) {
	key := projectMemoKey(email)
	q.mu.Lock()
	delete(q.projects, key)
	q.mu.Unlock()
	if account != nil {
		delete(account, "cloud_project_cache")
	}
}

// BackoffUntil is when an account Google refused may be read again; zero
// when it is not backing off. Honors both in-memory state and persisted
// quota-cache.json backoff_until (including Retry-After).
func (q *QuotaService) BackoffUntil(email string) time.Time {
	norm := normalizeEmail(email)
	q.mu.Lock()
	var until time.Time
	if state, ok := q.backoffs[email]; ok && state.until.After(until) {
		until = state.until
	}
	if norm != "" && norm != email {
		if state, ok := q.backoffs[norm]; ok && state.until.After(until) {
			until = state.until
		}
	}
	q.mu.Unlock()
	if persisted := q.persistedBackoffUntil(email); persisted.After(until) {
		until = persisted
	}
	return until
}

func (q *QuotaService) noteRead(email string, err error) (time.Time, bool) {
	norm := normalizeEmail(email)
	q.mu.Lock()
	if err == nil {
		had := false
		if _, ok := q.backoffs[email]; ok {
			delete(q.backoffs, email)
			had = true
		}
		if norm != "" {
			if _, ok := q.backoffs[norm]; ok {
				delete(q.backoffs, norm)
				had = true
			}
			if _, ok := q.persistedBackoffs[norm]; ok {
				delete(q.persistedBackoffs, norm)
				had = true
			}
		}
		q.mu.Unlock()
		return time.Time{}, had
	}
	ra, hasRA := retryAfterDuration(err)
	if !backsOff(err) && (!hasRA || ra <= 0) {
		q.mu.Unlock()
		return time.Time{}, false
	}
	if q.backoffs == nil {
		q.backoffs = map[string]*quotaBackoffState{}
	}
	key := norm
	if key == "" {
		key = email
	}
	state, ok := q.backoffs[key]
	if !ok {
		state = &quotaBackoffState{}
		q.backoffs[key] = state
	}
	state.until = state.backoff.failWithRetryAfter(q.clock(), ra, rand.Float64)
	until := state.until
	if q.persistedBackoffs != nil && norm != "" {
		if until.After(q.persistedBackoffs[norm]) {
			q.persistedBackoffs[norm] = until
		}
	}
	var paths Paths
	if q.store != nil {
		paths = q.store.paths
	}
	q.mu.Unlock()
	_ = AppendSupervisorJournal(paths, journalEvent{
		Schema:  journalSchema,
		At:      isoTime(q.clock().UTC()),
		Stage:   "quota",
		Event:   "backoff",
		Account: email,
		Outcome: err.Error(),
		Data: map[string]any{
			"until":       isoTime(until),
			"retry_after": ra.String(),
		},
	})
	return until, true
}

func accountBackoffUntil(account Account) time.Time {
	if account == nil {
		return time.Time{}
	}
	ts, err := parseUTC(strings.TrimSpace(getString(account, "backoff_until")))
	if err != nil {
		return time.Time{}
	}
	return ts
}

// shouldForgetProjectFor reports whether err indicates a permanent
// project-invalid, 403 eligibility, or (for AICode memos) 404 response.
// Transient 429/5xx/network errors retain the cached memo.
func shouldForgetProjectFor(err error, isAICode bool) bool {
	var ineligible *eligibilityError
	if errors.As(err, &ineligible) {
		return true
	}
	var cloud *cloudError
	if errors.As(err, &cloud) {
		return cloud.Status == http.StatusBadRequest || cloud.Status == http.StatusForbidden || (isAICode && cloud.Status == http.StatusNotFound)
	}
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) {
		return httpErr.Status == http.StatusBadRequest || httpErr.Status == http.StatusForbidden || (isAICode && httpErr.Status == http.StatusNotFound)
	}
	return false
}

func geminiAbsentFresh(account Account, now time.Time) bool {
	ts, err := parseUTC(strings.TrimSpace(getString(account, "gemini_absent_in_models")))
	if err != nil {
		return false
	}
	age := now.Sub(ts)
	return age >= 0 && age < geminiModelHintTTL
}

func cachedGeminiFromModelsValid(account Account, now time.Time) bool {
	if account == nil {
		return false
	}
	if fromModels, _ := account["gemini_from_models"].(bool); !fromModels {
		return false
	}
	return modelCatalogFresh(account, now)
}

func (q *QuotaService) refreshLockDir() string {
	if q == nil || q.store == nil {
		return ""
	}
	return q.store.quotaCacheDir()
}

func (q *QuotaService) persistedBackoffUntil(email string) time.Time {
	if q == nil || q.store == nil {
		return time.Time{}
	}
	norm := normalizeEmail(email)
	if norm == "" {
		return time.Time{}
	}
	cachePath := q.store.QuotaCachePath()
	if cachePath == "" {
		return time.Time{}
	}
	fp := StatFingerprint(cachePath)
	q.mu.Lock()
	same := q.persistedBackoffs != nil && q.cacheFP.Equal(fp)
	var cached time.Time
	if same {
		cached = q.persistedBackoffs[norm]
	}
	q.mu.Unlock()
	if same {
		return cached
	}
	next := q.store.LoadQuotaCacheBackoffs()
	q.mu.Lock()
	q.cacheFP = fp
	q.persistedBackoffs = next
	until := next[norm]
	q.mu.Unlock()
	return until
}

func (q *QuotaService) reloadedFreshSnapshot(account Account, email string) (map[string]any, bool) {
	if q == nil || q.store == nil {
		return nil, false
	}
	cache, _ := q.store.LoadQuotaCache()
	if cache == nil {
		return nil, false
	}
	entry, ok := cache.Accounts[normalizeEmail(email)]
	if !ok || entry.QuotaSnapshot == nil {
		return nil, false
	}
	obs, err := parseUTC(getString(entry.QuotaSnapshot, "observed_at"))
	if err != nil {
		return nil, false
	}
	if age := q.clock().UTC().Sub(obs); age < 0 || age >= quotaCache {
		return nil, false
	}
	if entry.CloudProjectCache != nil {
		account["cloud_project_cache"] = deepCopyMap(entry.CloudProjectCache)
	}
	if entry.GeminiAbsentInModels != "" {
		account["gemini_absent_in_models"] = entry.GeminiAbsentInModels
	}
	if entry.GeminiFromModels {
		account["gemini_from_models"] = true
	}
	if entry.BackoffUntil != "" {
		account["backoff_until"] = entry.BackoffUntil
	} else {
		delete(account, "backoff_until")
	}
	return deepCopyMap(entry.QuotaSnapshot), true
}

func (q *QuotaService) fetchEmailSingleflight(ctx context.Context, account Account, email string, allowOnboard, forceModels bool) (snapshot map[string]any, hitHub, skippedHTTP bool, err error) {
	return q.fetchEmailSingleflightOptions(ctx, account, email, allowOnboard, forceModels, false)
}

func (q *QuotaService) fetchEmailSingleflightOptions(ctx context.Context, account Account, email string, allowOnboard, forceModels, clearProjectCache bool) (snapshot map[string]any, hitHub, skippedHTTP bool, err error) {
	if !allowOnboard && !forceModels && !clearProjectCache && q.diagnostics == nil && strings.TrimSpace(q.localHubHome) != "" {
		activeEmail := ""
		if q.activeHint != nil {
			activeEmail = q.activeHint()
		}
		if hub, ok := fetchLocalHubQuotaForActive(ctx, q.localHubHome, email, activeEmail); ok {
			if snap, usable := checkedHubSnapshot(account, hub); usable {
				full := withStoredModelCatalog(snap, account)
				q.noteRead(email, nil)
				delete(account, "backoff_until")
				if q.store != nil && ctx.Err() == nil {
					q.flushSingleHotEntry(email, account, full, false, time.Time{}, true, false)
				}
				return full, true, false, nil
			}
		}
	}
	if configDir := q.refreshLockDir(); configDir != "" && email != "" {
		rl, waited, lockErr := AcquireRefreshLock(ctx, configDir, email)
		if lockErr != nil {
			if errors.Is(lockErr, context.Canceled) || errors.Is(lockErr, context.DeadlineExceeded) {
				return nil, false, false, lockErr
			}
		} else {
			defer func() { _ = rl.Close() }()
			if waited && !forceModels && !allowOnboard && q.diagnostics == nil {
				if snap, ok := q.reloadedFreshSnapshot(account, email); ok {
					if accountBackoffUntil(account).IsZero() {
						q.noteRead(email, nil)
					}
					return snap, false, true, nil
				}
				if bo := q.persistedBackoffUntil(email); bo.After(q.clock()) {
					account["backoff_until"] = isoTime(bo.UTC())
					return nil, false, true, fmt.Errorf("quota backoff active until %s", isoTime(bo.UTC()))
				}
			}
		}
	}
	prevPC := getMap(account["cloud_project_cache"])
	hadProj := prevPC != nil
	hadAICode, _ := prevPC["aicode"].(bool)
	hadBackoff := getString(account, "backoff_until") != "" || !q.persistedBackoffUntil(email).IsZero()
	usedFallback := false
	snap, fetchErr := q.fetchCloudWithOptionsClearProject(ctx, account, email, allowOnboard, forceModels, clearProjectCache)
	if fetchErr == nil {
		snap, usedFallback, fetchErr = q.withRealLimits(ctx, account, email, snap)
	}
	var backoffUntil time.Time
	var hasBackoff bool
	if !usedFallback {
		backoffUntil, hasBackoff = q.noteRead(email, fetchErr)
		if fetchErr == nil && hadBackoff {
			delete(account, "backoff_until")
			backoffUntil = time.Time{}
			hasBackoff = true
		} else if hasBackoff {
			if backoffUntil.IsZero() {
				delete(account, "backoff_until")
			} else {
				account["backoff_until"] = isoTime(backoffUntil.UTC())
			}
		}
	}
	if q.store != nil && ctx.Err() == nil {
		nextPC := getMap(account["cloud_project_cache"])
		downgradedAICode := fetchErr == nil && !usedFallback && hadAICode && nextPC != nil && nextPC["aicode"] != true
		clearProj := (fetchErr != nil && (shouldForgetProjectFor(fetchErr, hadAICode) || (hadProj && nextPC == nil))) || downgradedAICode
		q.flushSingleHotEntry(email, account, snap, clearProj, backoffUntil, hasBackoff, fetchErr == nil && !usedFallback)
	}
	return snap, false, false, fetchErr
}

func (q *QuotaService) flushSingleHotEntry(email string, account Account, snapshot map[string]any, clearProj bool, backoffUntil time.Time, hasBackoff, updateModelHints bool) {
	if q == nil || q.store == nil || normalizeEmail(email) == "" {
		return
	}
	upd := buildHotCacheUpdateFromAccount(account, snapshot, clearProj, backoffUntil, hasBackoff, updateModelHints)
	if !upd.hasAny() {
		return
	}
	_ = q.store.SaveQuotaCache(map[string]QuotaCacheUpdate{email: upd})
}

func (u QuotaCacheUpdate) hasAny() bool {
	return (u.HasSnapshot && u.Snapshot != nil) ||
		u.ClearProjectCache ||
		(u.HasProjectCache && u.CloudProjectCache != nil) ||
		u.GeminiAbsentInModels != nil ||
		u.GeminiFromModels != nil ||
		u.BackoffUntil != nil
}

func buildHotCacheUpdateFromAccount(account Account, snapshot map[string]any, clearProj bool, backoffUntil time.Time, hasBackoff, updateModelHints bool) QuotaCacheUpdate {
	var upd QuotaCacheUpdate
	if snapshot != nil {
		upd.Snapshot = snapshot
		upd.HasSnapshot = true
	}
	if clearProj {
		upd.ClearProjectCache = true
	}
	if !clearProj || snapshot != nil {
		if pc := getMap(account["cloud_project_cache"]); pc != nil {
			upd.CloudProjectCache = deepCopyMap(pc)
			upd.HasProjectCache = true
		}
	}
	if snapshot != nil && updateModelHints {
		ga := strings.TrimSpace(getString(account, "gemini_absent_in_models"))
		upd.GeminiAbsentInModels = &ga
		gf, _ := account["gemini_from_models"].(bool)
		upd.GeminiFromModels = &gf
	}
	if hasBackoff {
		ts := backoffUntil
		upd.BackoffUntil = &ts
	}
	return upd
}
