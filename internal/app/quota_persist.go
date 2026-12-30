package app

import (
	"context"
	"errors"
	"strings"
	"time"
)

type quotaRefreshPatch struct {
	rotatedToken     string
	oldSecretRef     string
	tokenFields      map[string]any
	hasTokenUpdate   bool
	eligibility      map[string]any
	clearElig        bool
	clearSuspended   bool
	tokenStatus      string
	clearTokenStatus bool
	snapshot         map[string]any
	hasSnapshot      bool
	projectCache     map[string]any
	clearProjCache   bool
	geminiAbsent     *string
	geminiFromModels *bool
	backoffUntil     *time.Time
	coldChanged      bool
	hotChanged       bool
}

func (q *QuotaService) applyQuotaRefreshResult(accounts *Accounts, item quotaRefreshItem, snapshot map[string]any, fetchErr error, now time.Time, updateModelHints bool) (quotaRefreshPatch, string, bool) {
	original := accounts.ByEmail[item.email]
	patch := quotaRefreshPatch{}
	if updated := getString(item.account, "token_data"); updated != "" && updated != getString(original, "token_data") {
		patch.rotatedToken = updated
		patch.oldSecretRef = getString(original, "secret_ref")
		patch.hasTokenUpdate = true
		patch.coldChanged = true
	}
	if projCache := getMap(item.account["cloud_project_cache"]); projCache != nil {
		original["cloud_project_cache"] = deepCopyMap(projCache)
		patch.projectCache = deepCopyMap(projCache)
		patch.hotChanged = true
	} else if prevPC, had := original["cloud_project_cache"]; had && fetchErr != nil {
		prevAICode, _ := getMap(prevPC)["aicode"].(bool)
		if shouldForgetProjectFor(fetchErr, prevAICode) || getMap(item.account["cloud_project_cache"]) == nil {
			delete(original, "cloud_project_cache")
			patch.clearProjCache = true
			patch.hotChanged = true
		}
	}
	if bu := accountBackoffUntil(item.account); !bu.IsZero() {
		original["backoff_until"] = isoTime(bu)
		patch.backoffUntil = &bu
		patch.hotChanged = true
	} else if fetchErr == nil && getString(original, "backoff_until") != "" {
		delete(original, "backoff_until")
		zero := time.Time{}
		patch.backoffUntil = &zero
		patch.hotChanged = true
	}
	var ineligible *eligibilityError
	isIneligible := errors.As(fetchErr, &ineligible)
	switch {
	case isIneligible:
		rec := ineligible.record(now)
		original["eligibility"] = rec
		patch.eligibility = rec
		patch.coldChanged = true
	case shouldClearEligibility(original, fetchErr):
		if _, ok := original["eligibility"]; ok {
			delete(original, "eligibility")
			patch.coldChanged = true
		}
		patch.clearElig = true
		patch.clearSuspended = eligibilityPositivelyCleared(fetchErr)
	}
	if fetchErr != nil {
		if !isIneligible && authInvalidationError(fetchErr) {
			if setAccountReauthRequired(original) {
				patch.tokenStatus = tokenStatusReauthRequired
				patch.coldChanged = true
			}
		}
		return patch, "failed", patch.coldChanged || patch.hotChanged
	}
	if clearAccountReauthRequiredOnAccount(original) {
		patch.clearTokenStatus = true
		patch.coldChanged = true
	}
	if updateModelHints {
		ga := strings.TrimSpace(getString(item.account, "gemini_absent_in_models"))
		if ga != "" {
			original["gemini_absent_in_models"] = ga
		} else {
			delete(original, "gemini_absent_in_models")
		}
		patch.geminiAbsent = &ga
		gf, _ := item.account["gemini_from_models"].(bool)
		if gf {
			original["gemini_from_models"] = true
		} else {
			delete(original, "gemini_from_models")
		}
		patch.geminiFromModels = &gf
	}
	original["quota_snapshot"] = snapshot
	if reconcileSnapshotLogLimits(original) {
		patch.coldChanged = true
	}
	patch.snapshot = snapshot
	patch.hasSnapshot = true
	patch.hotChanged = true
	return patch, "synced", true
}

func (q *QuotaService) commitRotatedTokensBatch(ctx context.Context, accounts *Accounts, patches map[string]quotaRefreshPatch) []string {
	entries := make(map[string]string)
	refByEmail := make(map[string]string)
	for email, patch := range patches {
		if !patch.hasTokenUpdate || patch.rotatedToken == "" {
			continue
		}
		if q.vault != nil {
			ref := accountSecretRef(email)
			entries[ref] = patch.rotatedToken
			refByEmail[email] = ref
		}
	}
	var saved map[string]bool
	if len(entries) > 0 && q.vault != nil {
		saved = vaultSetMany(ctx, q.vault, entries)
	}
	var replaced []string
	for email, patch := range patches {
		if !patch.hasTokenUpdate || patch.rotatedToken == "" {
			continue
		}
		acc := accounts.ByEmail[email]
		if acc == nil {
			continue
		}
		tok := strings.TrimSpace(patch.rotatedToken)
		refHash := hashToken(tokenRefreshToken(tok))
		if ref := refByEmail[email]; ref != "" && saved[ref] {
			acc["secret_ref"] = ref
			acc["token_hash"] = hashToken(tok)
			if refHash != "" {
				acc["refresh_hash"] = refHash
			}
			rememberTokenExpiry(acc, tok)
			delete(acc, "token_data")
			if patch.oldSecretRef != "" && patch.oldSecretRef != ref {
				replaced = append(replaced, patch.oldSecretRef)
			}
		} else {
			acc["token_data"] = tok
			acc["token_hash"] = hashToken(tok)
			if refHash != "" {
				acc["refresh_hash"] = refHash
			}
			rememberTokenExpiry(acc, tok)
			delete(acc, "secret_ref")
		}
		patch.tokenFields = captureSecretFields(acc)
		patches[email] = patch
	}
	return replaced
}

func (q *QuotaService) persistQuotaRefresh(ctx context.Context, accounts *Accounts, patches map[string]quotaRefreshPatch, errorsByEmail map[string]string, hotAlreadyFlushed bool) {
	if q == nil || q.store == nil || len(patches) == 0 {
		return
	}
	replaced := q.commitRotatedTokensBatch(ctx, accounts, patches)
	anyCold := false
	hotUpdates := make(map[string]QuotaCacheUpdate)
	for email, patch := range patches {
		if patch.coldChanged {
			anyCold = true
		}
		if hotAlreadyFlushed || !patch.hotChanged {
			continue
		}
		upd := QuotaCacheUpdate{
			Snapshot:             patch.snapshot,
			HasSnapshot:          patch.hasSnapshot,
			CloudProjectCache:    patch.projectCache,
			HasProjectCache:      patch.projectCache != nil,
			ClearProjectCache:    patch.clearProjCache,
			GeminiAbsentInModels: patch.geminiAbsent,
			GeminiFromModels:     patch.geminiFromModels,
			BackoffUntil:         patch.backoffUntil,
		}
		if upd.hasAny() {
			hotUpdates[email] = upd
		}
	}
	if len(hotUpdates) > 0 {
		if err := q.store.SaveQuotaCache(hotUpdates); err != nil {
			errorsByEmail["store"] = err.Error()
		}
	}
	if !anyCold {
		return
	}
	saveErr := q.store.Save(accounts)
	if errors.Is(saveErr, errStoreConflict) && accounts.Revision != 0 {
		saveErr = q.retrySaveAfterConflict(accounts, patches)
	}
	if saveErr != nil {
		errorsByEmail["store"] = saveErr.Error()
	} else if q.vault != nil && len(replaced) > 0 {
		deleteReplacedSecretsWithVault(ctx, q.vault, replaced)
	}
}

func (q *QuotaService) retrySaveAfterConflict(accounts *Accounts, patches map[string]quotaRefreshPatch) error {
	fresh, loadErr := q.store.Load(false)
	if loadErr != nil {
		return loadErr
	}
	for email, patch := range patches {
		acc, ok := fresh.Get(email)
		if !ok {
			continue
		}
		if patch.hasTokenUpdate {
			restoreSecretFields(acc, patch.tokenFields)
		}
		if patch.projectCache != nil {
			acc["cloud_project_cache"] = patch.projectCache
		} else if patch.clearProjCache {
			delete(acc, "cloud_project_cache")
		}
		if patch.eligibility != nil {
			acc["eligibility"] = patch.eligibility
		} else if patch.clearElig && (patch.clearSuspended || !accountIsSuspended(acc)) {
			delete(acc, "eligibility")
		}
		if patch.tokenStatus != "" {
			acc["token_status"] = patch.tokenStatus
		} else if patch.clearTokenStatus {
			delete(acc, "token_status")
		}
		if patch.hasSnapshot {
			acc["quota_snapshot"] = patch.snapshot
			reconcileSnapshotLogLimits(acc)
		}
	}
	if saveErr := q.store.Save(fresh); saveErr != nil {
		return saveErr
	}
	*accounts = *fresh
	return nil
}

// quotaRefreshBatch hoists cold-store and rotated-vault persistence out of
// candidate verification loops while still flushing per-email hot cache under
// AcquireRefreshLock so concurrent processes deduplicate upstream HTTP calls.
type quotaRefreshBatch struct {
	q        *QuotaService
	accounts *Accounts
	patches  map[string]quotaRefreshPatch
}

func (q *QuotaService) newRefreshBatch(accounts *Accounts) *quotaRefreshBatch {
	return &quotaRefreshBatch{
		q:        q,
		accounts: accounts,
		patches:  make(map[string]quotaRefreshPatch),
	}
}

func (b *quotaRefreshBatch) refreshOne(ctx context.Context, email string, allowOnboard, forceModels bool) error {
	if b == nil || b.q == nil || b.q.demo || b.accounts == nil {
		return nil
	}
	acc, ok := b.accounts.Get(email)
	if !ok || acc == nil {
		return nil
	}
	if !allowOnboard && accountIsSuspended(acc) {
		return nil
	}
	item := quotaRefreshItem{email: email, account: copyAccount(acc)}
	snap, hitHub, skippedHTTP, fetchErr := b.q.fetchEmailSingleflight(ctx, item.account, email, allowOnboard, forceModels)
	now := b.q.clock().UTC()
	patch, _, changed := b.q.applyQuotaRefreshResult(b.accounts, item, snap, fetchErr, now, !hitHub && !skippedHTTP)
	if changed {
		b.patches[email] = patch
	}
	return fetchErr
}

func (b *quotaRefreshBatch) flush(ctx context.Context) map[string]string {
	errs := make(map[string]string)
	if b == nil || b.q == nil || b.q.demo || len(b.patches) == 0 || ctx.Err() != nil {
		return errs
	}
	b.q.persistQuotaRefresh(ctx, b.accounts, b.patches, errs, true)
	b.patches = make(map[string]quotaRefreshPatch)
	return errs
}
