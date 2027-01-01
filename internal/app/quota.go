package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type quotaProgress func(index, total int, account Account, state string)

type QuotaService struct {
	http         *HTTPService
	store        *Store
	vault        AccountVault
	pollInterval time.Duration
	demo         bool
	// diagnostics, when set, receives one line per quota bucket explaining
	// whether it was kept. It never receives tokens or account identifiers.
	diagnostics io.Writer
	// now is the clock, for tests.
	now func() time.Time
	// maxConcurrency caps simultaneous account refreshes (default 4, clamped 1..8).
	maxConcurrency int
	// projectMemoTTL bounds disk and memory reuse of loadCodeAssist project/tier.
	projectMemoTTL time.Duration
	// jitterMin/jitterMax add human-paced spacing between sequential accounts on
	// non-loopback endpoints (skipped for httptest unless forceJitter is set).
	jitterMin   time.Duration
	jitterMax   time.Duration
	forceJitter bool
	// activeHint prioritizes the active account first during multi-account refresh.
	activeHint func() string
	// agyUsage reads the limits agy reports for a unified sign-in on Linux.
	agyUsage func(ctx context.Context, tokenData, email string) []any
	// localHubHome enables read-only local hub quota fast path (<20 ms, 0 Google calls)
	// for the active account when a matching local `agy --hub` process is running.
	localHubHome string

	mu sync.Mutex
	// projects remembers each account's Code Assist project and tier, so a
	// repeat read asks Google once instead of twice. Any failed read forgets
	// it, and it lasts projectMemoTTL (default 24h on disk), so eligibility is checked again.
	projects map[string]quotaProject
	// backoffs holds the accounts Google refused (429, 5xx) and until when.
	backoffs map[string]*quotaBackoffState
	// cacheFP & persistedBackoffs track cross-process backoff_until from quota-cache.json.
	cacheFP           FileFingerprint
	persistedBackoffs map[string]time.Time
}

const (
	quotaProjectMemo = 24 * time.Hour
	// quotaDueSlack lets a snapshot a few seconds short of quotaCache count as
	// due, so a timer that fires as it turns a minute old never skips it.
	quotaDueSlack = 5 * time.Second
)

type quotaProject struct {
	project    string
	tier       map[string]any
	tierSource string
	tierPaid   bool
	tierTrial  bool
	// unified marks an account on agy's unified plan (agy >= 1.5.31): Google
	// returns no Code Assist project for it. When AICode serves its license
	// and quota status (aicode == true), tiers and 5h/weekly windows come from
	// aicode.googleapis.com/v1alpha; otherwise quotas fall back to project-less
	// retrieveUserQuotaSummary / fetchAvailableModels calls.
	unified bool
	aicode  bool
	at      time.Time
}

type quotaBackoffState struct {
	backoff quotaBackoff
	until   time.Time
}

func (q *QuotaService) clock() time.Time {
	if q.now != nil {
		return q.now()
	}
	return time.Now()
}

func NewQuotaService(httpService *HTTPService, store *Store) *QuotaService {
	return &QuotaService{
		http:           httpService,
		store:          store,
		pollInterval:   500 * time.Millisecond,
		maxConcurrency: 4,
		projectMemoTTL: quotaProjectMemo,
		jitterMin:      50 * time.Millisecond,
		jitterMax:      150 * time.Millisecond,
	}
}

func (q *QuotaService) SetVault(vault AccountVault) { q.vault = vault }

func (q *QuotaService) SetDiagnostics(out io.Writer) { q.diagnostics = out }

// Fetch reads quota passively without silently calling onboardUser.
func (q *QuotaService) Fetch(ctx context.Context, account Account) (map[string]any, error) {
	return q.fetchWithOptions(ctx, account, false)
}

// FetchForAdd reads quota during explicit account onboarding (`agy-swap add`),
// allowing onboardUser when Google offers an allowed tier without a project.
func (q *QuotaService) FetchForAdd(ctx context.Context, account Account) (map[string]any, error) {
	return q.fetchWithOptions(ctx, account, true)
}

// ProbeForAdd probes an in-memory Account during `agy-swap add` with onboarding
// and a fresh model catalog enabled, without reading or writing accounts.json
// or quota-cache.json on disk. It populates quota_snapshot, cloud_project_cache,
// eligibility, and any rotated token_data in place, and clears stale
// token_status ("reauth_required") and backoff_until on success.
func (q *QuotaService) ProbeForAdd(ctx context.Context, acc *Account) error {
	if q == nil || q.demo || acc == nil || *acc == nil {
		return nil
	}
	target := *acc
	work := copyAccount(target)
	snap, _, fetchErr := q.fetchCloudOrHub(ctx, work, true, true)
	now := q.clock().UTC()

	if updated := getString(work, "token_data"); updated != "" && updated != getString(target, "token_data") {
		target["token_data"] = updated
		delete(target, "secret_ref")
		rememberTokenExpiry(target, updated)
	}
	if projCache := getMap(work["cloud_project_cache"]); projCache != nil {
		target["cloud_project_cache"] = deepCopyMap(projCache)
	} else if prevPC, had := target["cloud_project_cache"]; had && fetchErr != nil {
		prevAICode, _ := getMap(prevPC)["aicode"].(bool)
		if shouldForgetProjectFor(fetchErr, prevAICode) || getMap(work["cloud_project_cache"]) == nil {
			delete(target, "cloud_project_cache")
		}
	}

	var ineligible *eligibilityError
	isIneligible := errors.As(fetchErr, &ineligible)
	switch {
	case isIneligible:
		target["eligibility"] = ineligible.record(now)
	case shouldClearEligibility(target, fetchErr):
		delete(target, "eligibility")
	}

	if fetchErr != nil {
		if !isIneligible && authInvalidationError(fetchErr) {
			setAccountReauthRequired(target)
		}
		return fetchErr
	}

	clearAccountReauthRequiredOnAccount(target)
	delete(target, "backoff_until")
	if ga := strings.TrimSpace(getString(work, "gemini_absent_in_models")); ga != "" {
		target["gemini_absent_in_models"] = ga
	} else {
		delete(target, "gemini_absent_in_models")
	}
	if gf, _ := work["gemini_from_models"].(bool); gf {
		target["gemini_from_models"] = true
	} else {
		delete(target, "gemini_from_models")
	}
	target["quota_snapshot"] = snap
	reconcileSnapshotLogLimits(target)
	return nil
}

// canUseAICode allows consumer logins (including agy unified sign-ins minted
// with gcpOAuthClientID, whose authMethod remains "consumer") while blocking
// explicit auth_method="gcp" enterprise logins and WIF tokens.
func canUseAICode(authMethod, clientKind string) bool {
	return strings.EqualFold(strings.TrimSpace(authMethod), "consumer") && clientKind != "wif"
}

func isAICodeUnsupportedError(err error) bool {
	if err == nil {
		return false
	}
	var cloud *cloudError
	if errors.As(err, &cloud) {
		return cloud.Status == http.StatusNotFound
	}
	var httpErr *httpStatusError
	if errors.As(err, &httpErr) {
		return httpErr.Status == http.StatusNotFound
	}
	return strings.Contains(err.Error(), "AICode endpoint disabled")
}

func accountHasVerifiedAICode(account Account) bool {
	if account == nil {
		return false
	}
	if tier := getMap(getMap(account["quota_snapshot"])["tier"]); tier != nil {
		if aicode, _ := tier["aicode"].(bool); aicode {
			return true
		}
	}
	if pc := getMap(account["cloud_project_cache"]); pc != nil {
		if aicode, _ := pc["aicode"].(bool); aicode {
			return true
		}
	}
	return false
}

func (q *QuotaService) fetchProjectAndTier(ctx context.Context, access, authMethod, clientKind string, account Account, email string, allowOnboard, unified, clearProjectCache bool) (quotaProject, bool, error) {
	aicodeAllowed := canUseAICode(authMethod, clientKind)
	if !clearProjectCache {
		if memo, ok := q.rememberedProject(account, email); ok && memo.unified == unified && (!memo.aicode || aicodeAllowed) {
			return memo, true, nil
		}
	}
	info, loadErr := q.http.cloudPostFor(ctx, access, authMethod, "loadCodeAssist", map[string]any{"metadata": map[string]any{"ideType": "ANTIGRAVITY"}})
	if q.diagnostics != nil {
		q.describeLoadCodeAssist(info, loadErr)
	}
	if loadErr != nil {
		return quotaProject{}, false, ineligibleOr(loadErr)
	}
	if ineligible := eligibilityFromLoad(info); ineligible != nil {
		return quotaProject{}, false, ineligible
	}
	project := extractCloudProject(info["cloudaicompanionProject"])
	if project == "" && unified {
		// Probe AICode before falling back to project-less CCPA tiers so unified
		// accounts whose loadCodeAssist returns currentTier/paidTier without a
		// project still receive real 5h/weekly windows.
		if aicodeAllowed && q.http != nil && q.http.aicodeEndpoint() != "" {
			licResp, licErr := q.http.aicodeGet(ctx, access, "fetchLicenses")
			if q.diagnostics != nil {
				if licErr != nil {
					fmt.Fprintf(q.diagnostics, "quota: aicode fetchLicenses failed: %v\n", licErr)
				} else {
					fmt.Fprintf(q.diagnostics, "quota: aicode fetchLicenses licenses=%d\n", len(getSlice(licResp["licenses"])))
				}
			}
			if licErr == nil {
				if tier, source, paid, trial := aicodeTierFromLicenses(licResp); tier != nil {
					return quotaProject{tier: tier, tierSource: source, tierPaid: paid, tierTrial: trial, unified: true, aicode: true, at: q.clock().UTC()}, false, nil
				}
			} else if !isAICodeUnsupportedError(licErr) {
				// Propagate 401/403/429 (with Retry-After)/5xx/timeouts instead of
				// silently overwriting a verified memo with a 24h fallback.
				if shouldForgetProjectFor(licErr, true) {
					q.forgetProject(account, email)
				}
				return quotaProject{}, false, ineligibleOr(licErr)
			}
		}
		if tier, source, paid := resolveCodeAssistTier(info, nil); tier != nil {
			return quotaProject{tier: tier, tierSource: source, tierPaid: paid, tierTrial: tierMapIsTrial(tier), unified: true, at: q.clock().UTC()}, false, nil
		}
		return unifiedQuotaProject(info, q.clock()), false, nil
	}
	var onboardedTier map[string]any
	if project == "" && allowOnboard {
		var onboardErr error
		project, onboardedTier, onboardErr = q.onboardProjectFor(ctx, access, authMethod, info)
		if onboardErr != nil {
			return quotaProject{}, false, onboardErr
		}
	}
	if project == "" {
		return quotaProject{}, false, fmt.Errorf("Google returned no Code Assist project") //nolint:staticcheck // "Google" is a proper noun
	}
	tier, source, paid := resolveCodeAssistTier(info, onboardedTier)
	return quotaProject{project: project, tier: tier, tierSource: source, tierPaid: paid, tierTrial: tierMapIsTrial(tier)}, false, nil
}

func (q *QuotaService) resolveFetchAuth(ctx context.Context, account Account, forceRefresh bool) (access, authMethod string, unified bool, clientKind string, refreshedNow bool, err error) {
	tokenData, err := accountToken(ctx, account, q.vault)
	if err != nil {
		return "", "", false, "", false, err
	}
	access, refreshed, err := q.http.accessTokenDataWith(ctx, tokenData, forceRefresh)
	if err != nil {
		return "", "", false, "", false, err
	}
	stored := tokenData
	if refreshed != tokenData {
		stored = refreshed
	}
	if !tokenMatchesEmail(stored, getString(account, "email")) {
		return "", "", false, "", false, fmt.Errorf("refreshed token identity does not match the account")
	}
	if refreshed != tokenData {
		account["token_data"] = refreshed
		delete(account, "secret_ref")
		rememberTokenExpiry(account, refreshed)
	}
	decoded := decodeToken(stored)
	return access, oauthAuthMethod(decoded), isUnifiedPayload(decoded), oauthClientKind(oauthClientID(decoded)), refreshed != tokenData, nil
}

func (q *QuotaService) fetchWithOptions(ctx context.Context, account Account, allowOnboard bool) (map[string]any, error) {
	snap, _, err := q.fetchCloudOrHub(ctx, account, allowOnboard, false)
	return snap, err
}

func (q *QuotaService) fetchCloudOrHub(ctx context.Context, account Account, allowOnboard, forceModels bool) (map[string]any, bool, error) {
	email := getString(account, "email")
	// Bypass local hub on forceModels so forced model catalog refresh never
	// returns a stale or zeroed hub catalog; gate hub strictly to active email.
	if !allowOnboard && !forceModels && q.diagnostics == nil && strings.TrimSpace(q.localHubHome) != "" {
		activeEmail := ""
		if q.activeHint != nil {
			activeEmail = q.activeHint()
		}
		if hub, ok := fetchLocalHubQuotaForActive(ctx, q.localHubHome, email, activeEmail); ok {
			if snap, usable := checkedHubSnapshot(account, hub); usable {
				return withStoredModelCatalog(snap, account), true, nil
			}
		}
	}
	snap, err := q.fetchCloudWithOptions(ctx, account, email, allowOnboard, forceModels)
	return snap, false, err
}

func quotaProjectBody(project string) map[string]any {
	if project == "" {
		return map[string]any{}
	}
	return map[string]any{"project": project}
}

type quotaSummaryAndModels struct {
	summary      map[string]any
	summaryErr   error
	models       map[string]any
	modelsErr    error
	modelsLoaded bool
}

func (q *QuotaService) fetchSummaryAndMaybeModels(ctx context.Context, access, authMethod, project string, multiplex bool) quotaSummaryAndModels {
	var res quotaSummaryAndModels
	if !multiplex {
		res.summary, res.summaryErr = q.http.cloudPostFor(ctx, access, authMethod, "retrieveUserQuotaSummary", quotaProjectBody(project))
		return res
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		res.summary, res.summaryErr = q.http.cloudPostFor(ctx, access, authMethod, "retrieveUserQuotaSummary", quotaProjectBody(project))
	}()
	go func() {
		defer wg.Done()
		res.models, res.modelsErr = q.http.cloudPostFor(ctx, access, authMethod, "fetchAvailableModels", quotaProjectBody(project))
	}()
	wg.Wait()
	res.modelsLoaded = true
	return res
}

func (q *QuotaService) resolveGeminiGroup(account Account, groups []any, notes []string, now time.Time, forceModels, tierChanged, modelsLoaded bool, loadModels func() (map[string]any, error)) ([]any, []string) {
	if hasQuotaGroup(groups, "gemini") {
		delete(account, "gemini_absent_in_models")
		account["gemini_from_models"] = false
		if modelsLoaded || forceModels || !modelCatalogFresh(account, now) {
			if list, loadErr := loadModels(); loadErr == nil {
				if perModel := geminiGroupFromModels(list, now.Add(q.http.clockSkew())); perModel != nil {
					if mergeTighterGeminiModelBucket(groups, perModel) {
						notes = append(notes, "gemini: merged tighter per-model quota from the model list")
					}
				}
			}
		}
		return groups, notes
	}
	skipLookup := !forceModels && !tierChanged && !modelsLoaded && modelCatalogFresh(account, now) && geminiAbsentFresh(account, now)
	if skipLookup {
		return groups, notes
	}
	list, loadErr := loadModels()
	if loadErr != nil {
		return groups, notes
	}
	if gemini := geminiGroupFromModels(list, now.Add(q.http.clockSkew())); gemini != nil {
		groups = append([]any{gemini}, groups...)
		notes = append(notes, "gemini: read from the model list, the summary has no Gemini group")
		account["gemini_from_models"] = true
		delete(account, "gemini_absent_in_models")
		return groups, notes
	}
	account["gemini_absent_in_models"] = isoTime(now)
	account["gemini_from_models"] = false
	return groups, notes
}

func (q *QuotaService) fetchCloudWithOptions(ctx context.Context, account Account, email string, allowOnboard, forceModels bool) (map[string]any, error) {
	return q.fetchCloudWithOptionsClearProject(ctx, account, email, allowOnboard, forceModels, false)
}

func (q *QuotaService) fetchCloudWithOptionsClearProject(ctx context.Context, account Account, email string, allowOnboard, forceModels, clearProjectCache bool) (map[string]any, error) {
	ctx, closeISO := q.http.withIsolatedAccountFor(ctx, email)
	defer closeISO()
	snapshot, retry, err := q.fetchCloudOnce(ctx, account, email, allowOnboard, forceModels, clearProjectCache, false)
	if retry {
		// The saved token looked valid but Google rejected it: it was revoked,
		// or this machine's clock is behind. Refresh it and read once more.
		again, _, againErr := q.fetchCloudOnce(ctx, account, email, allowOnboard, forceModels, clearProjectCache, true)
		if againErr == nil || !authInvalidationError(againErr) {
			return again, againErr
		}
		// The refresh token was refused as well: report the first answer.
	}
	return snapshot, err
}

// fetchCloudOnce reads quota with one access token. retry reports that Google
// rejected a token that was not refreshed during this call and can be.
func (q *QuotaService) fetchCloudOnce(ctx context.Context, account Account, email string, allowOnboard, forceModels, clearProjectCache, forceRefresh bool) (snap map[string]any, retry bool, err error) {
	access, authMethod, unified, clientKind, refreshed, err := q.resolveFetchAuth(ctx, account, forceRefresh)
	if err != nil {
		return nil, false, err
	}
	snap, err = q.fetchCloudWithToken(ctx, account, email, access, authMethod, unified, clientKind, allowOnboard, forceModels, clearProjectCache)
	var cloud *cloudError
	retry = !refreshed && ctx.Err() == nil && errors.As(err, &cloud) && cloud.Status == http.StatusUnauthorized && q.canRefresh(ctx, account)
	return snap, retry, err
}

// canRefresh reports whether the account has a refresh token. Without one the
// original answer from Google says more than a failed refresh would.
func (q *QuotaService) canRefresh(ctx context.Context, account Account) bool {
	tokenData, err := accountToken(ctx, account, q.vault)
	return err == nil && getString(tokenObject(decodeToken(tokenData)), "refresh_token") != ""
}

func (q *QuotaService) fetchCloudWithToken(ctx context.Context, account Account, email, access, authMethod string, unified bool, clientKind string, allowOnboard, forceModels, clearProjectCache bool) (map[string]any, error) {
	if q.diagnostics != nil {
		q.describeRequestContext(authMethod, unified, clientKind)
	}
	hadAICode, _ := getMap(account["cloud_project_cache"])["aicode"].(bool)
	memo, remembered, err := q.fetchProjectAndTier(ctx, access, authMethod, clientKind, account, email, allowOnboard, unified, clearProjectCache)
	if err != nil {
		return nil, err
	}
	useAICode := memo.aicode && canUseAICode(authMethod, clientKind)
	if q.diagnostics != nil {
		fmt.Fprintf(q.diagnostics, "quota: summary request projectSent=%v remembered=%v aicode=%v\n", memo.project != "", remembered, useAICode)
	}
	now := q.clock().UTC()
	tierID := cleanText(getString(memo.tier, "id"))
	prevTierID := cleanText(getString(getMap(getMap(account["quota_snapshot"])["tier"]), "id"))
	tierChanged := prevTierID != "" && tierID != "" && prevTierID != tierID
	if tierChanged {
		delete(account, "gemini_absent_in_models")
		delete(account, "gemini_from_models")
	}
	var (
		summary      map[string]any
		models       map[string]any
		modelsErr    error
		modelsLoaded bool
	)
	if useAICode {
		var statusResp map[string]any
		statusResp, err = q.http.aicodeGet(ctx, access, "fetchQuotaStatus")
		if err == nil {
			summary = aicodeQuotaSummary(statusResp)
		}
	} else {
		preProvenModels := forceModels || !modelCatalogFresh(account, now) || q.diagnostics != nil || (!tierChanged && cachedGeminiFromModelsValid(account, now))
		fetched := q.fetchSummaryAndMaybeModels(ctx, access, authMethod, memo.project, remembered && preProvenModels)
		summary, err = fetched.summary, fetched.summaryErr
		models, modelsErr, modelsLoaded = fetched.models, fetched.modelsErr, fetched.modelsLoaded
	}
	if err != nil {
		if shouldForgetProjectFor(err, useAICode || hadAICode) {
			q.forgetProject(account, email)
		}
		return nil, markEligibilityPassed(ineligibleOr(err))
	}
	loadModels := func() (map[string]any, error) {
		if !modelsLoaded {
			models, modelsErr = q.http.cloudPostFor(ctx, access, authMethod, "fetchAvailableModels", quotaProjectBody(memo.project))
			modelsLoaded = true
		}
		return models, modelsErr
	}
	if q.diagnostics != nil && !useAICode {
		q.describeModelList(loadModels())
	}
	if tierID == "" {
		q.forgetProject(account, email)
		return nil, markEligibilityPassed(fmt.Errorf("Google returned no account tier")) //nolint:staticcheck // "Google" is a proper noun
	}
	snapshot, err := q.buildCloudQuotaSnapshot(account, email, memo, summary, tierID, q.clock().UTC(), useAICode, remembered, forceModels, tierChanged, modelsLoaded, loadModels)
	if err != nil {
		return nil, markEligibilityPassed(err)
	}
	if !remembered || clearProjectCache {
		q.rememberProject(account, email, memo)
	}
	return snapshot, nil
}

func (q *QuotaService) buildCloudQuotaSnapshot(account Account, email string, memo quotaProject, summary map[string]any, tierID string, now time.Time, useAICode, remembered, forceModels, tierChanged, modelsLoaded bool, loadModels func() (map[string]any, error)) (map[string]any, error) {
	rawName := cleanText(getString(memo.tier, "name"))
	tierName := firstNonEmptyText(rawName, tierNames[tierID], tierID)
	if memo.tierTrial && !tierTextLooksTrial(tierName) {
		tierName += " · Trial"
	}
	groups, notes := parseQuotaGroups(summary, now, useAICode)
	if memo.unified && !useAICode {
		// Legacy unified fallback returns one bucket per model (only
		// remainingFraction), not per-pool windows; fold them into pool groups.
		groups, notes = unifiedQuotaGroupsFromSummary(summary)
	}
	if !useAICode {
		groups, notes = q.resolveGeminiGroup(account, groups, notes, now, forceModels, tierChanged, modelsLoaded, loadModels)
		groups, notes = q.resolveThirdPartyGroup(account, groups, notes, now, forceModels, modelsLoaded, loadModels)
	}
	if q.diagnostics != nil && len(notes) > 0 {
		fmt.Fprint(q.diagnostics, "quota: summary\n  "+strings.Join(notes, "\n  ")+"\n")
	}
	if len(groups) == 0 {
		if remembered && useAICode {
			q.forgetProject(account, email)
		}
		return nil, fmt.Errorf("Google returned no quota groups") //nolint:staticcheck // "Google" is a proper noun
	}
	shiftQuotaResets(groups, -q.http.clockSkew())
	tierSnap := map[string]any{"id": tierID, "name": tierName, "paid": memo.tierPaid, "source": memo.tierSource}
	if memo.tierTrial {
		tierSnap["trial"] = true
	}
	if memo.unified {
		tierSnap["unified"] = true
	}
	if useAICode {
		tierSnap["aicode"] = true
	}
	rawSnapshot := map[string]any{"observed_at": isoTime(now), "tier": tierSnap, "groups": groups}
	// Skip CCPA fetchAvailableModels on AICode accounts because CCPA's
	// experimentIds=[91] fallback catalog contradicts the real AICode tier.
	if useAICode {
		rawSnapshot["quota_models"] = map[string]any{"observed_at": isoTime(now), "available": summary["quota_models"]}
	} else {
		if catalog := q.modelCatalog(account, forceModels, loadModels); catalog != nil {
			rawSnapshot["models"] = catalog
		}
	}
	snapshot, err := normalizeQuotaSnapshot(rawSnapshot, email)
	if err != nil {
		q.forgetProject(account, email)
		return nil, err
	}
	return snapshot, nil
}

// modelCatalog returns the account's model catalog for the new snapshot: the
// stored one while it is fresh (unless forceModels), else one read from the
// model list. When the model list fails the stored catalog is kept, however old.
func (q *QuotaService) modelCatalog(account Account, forceModels bool, loadModels func() (map[string]any, error)) map[string]any {
	stored, _, _ := storedModelCatalog(account)
	now := q.clock().UTC()
	if !forceModels && modelCatalogFresh(account, now) {
		return stored
	}
	if list, err := loadModels(); err == nil {
		if catalog := modelCatalogFromModels(list, now); catalog != nil {
			return catalog
		}
	}
	return stored
}

func extractCloudProject(raw any) string {
	if s, ok := raw.(string); ok {
		return strings.TrimSpace(s)
	}
	if m := getMap(raw); m != nil {
		return strings.TrimSpace(getString(m, "id"))
	}
	return ""
}

func (q *QuotaService) onboardProjectFor(ctx context.Context, access, authMethod string, info map[string]any) (string, map[string]any, error) {
	tierID := allowedTierID(info)
	if tierID == "" {
		return "", nil, nil
	}
	op, err := q.http.cloudPostFor(ctx, access, authMethod, "onboardUser", map[string]any{"tierId": tierID, "metadata": map[string]any{"ideType": "ANTIGRAVITY"}})
	if err != nil {
		return "", nil, ineligibleOr(err)
	}
	delay := q.pollInterval
	if delay <= 0 {
		delay = 500 * time.Millisecond
	}
	for range 5 {
		if done, _ := op["done"].(bool); done {
			break
		}
		name := getString(op, "name")
		if name == "" {
			break
		}
		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-time.After(delay):
		}
		op, err = q.http.cloudGetFor(ctx, access, authMethod, name)
		if err != nil {
			return "", nil, ineligibleOr(err)
		}
	}
	if opErr := getMap(op["error"]); opErr != nil {
		if ineligible := eligibilityFromOperationError(opErr); ineligible != nil {
			return "", nil, ineligible
		}
		if msg := cleanText(getString(opErr, "message")); msg != "" {
			return "", nil, fmt.Errorf("onboardUser failed: %s", msg)
		}
		return "", nil, fmt.Errorf("onboardUser failed")
	}
	project := extractCloudProject(getMap(op["response"])["cloudaicompanionProject"])
	return project, map[string]any{"id": tierID}, nil
}

func unusedBucketDefaultReset(window string, now time.Time) string {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	switch strings.ToLower(strings.TrimSpace(window)) {
	case "5h":
		return isoTime(now.UTC().Add(5 * time.Hour))
	case "weekly":
		return isoTime(now.UTC().Add(7 * 24 * time.Hour))
	default:
		return isoTime(now.UTC().Add(24 * time.Hour))
	}
}

func (q *QuotaService) resolveThirdPartyGroup(account Account, groups []any, notes []string, now time.Time, forceModels, modelsLoaded bool, loadModels func() (map[string]any, error)) ([]any, []string) {
	if hasQuotaGroup(groups, poolThirdParty) {
		return groups, notes
	}
	if modelsLoaded || forceModels || !modelCatalogFresh(account, now) {
		if list, loadErr := loadModels(); loadErr == nil && list != nil {
			if tp, synthesized := thirdPartyGroupFromModels(list, now.Add(q.http.clockSkew()), now); tp != nil {
				groups = append(groups, tp)
				if synthesized {
					notes = append(notes, "third_party: synthesized 100% unused window from available Claude/GPT models")
				} else {
					notes = append(notes, "third_party: read from the model list, the summary has no Claude/GPT group")
				}
			}
		}
		return groups, notes
	}
	if catalog, _, ok := storedModelCatalog(account); ok && poolCooldownRemaining(account, poolThirdParty, now) <= 0 {
		if catalogHasThirdPartyAvailable(catalog) {
			groups = append(groups, unusedThirdPartyGroup(now))
			notes = append(notes, "third_party: synthesized 100% unused window from fresh model catalog")
		}
	}
	return groups, notes
}

func catalogHasThirdPartyAvailable(catalog map[string]any) bool {
	for _, item := range getSlice(catalog["available"]) {
		id, _ := item.(string)
		fam := modelFamily(id)
		if fam == "claude" || fam == "gpt" {
			return true
		}
	}
	return false
}

// thirdPartyGroupFromModels reads Claude/GPT quota from fetchAvailableModels
// when retrieveUserQuotaSummary omits third_party (e.g., brand-new accounts
// whose 3P window has never been used yet). If any entitled 3P model reports
// explicit quotaInfo with resetTime, the tightest real quota is used. Otherwise,
// if entitled 3P models are available and none report partial (< 0.99) quota, a
// 100% unused weekly bucket is synthesized.
func thirdPartyGroupFromModels(models map[string]any, skewedNow, now time.Time) (group map[string]any, synthesized bool) {
	var (
		foundDated      bool
		fraction        float64
		resetAt         time.Time
		resetRaw        string
		hasEntitled     bool
		hasPartialNoRst bool
	)
	for id, entry := range getMap(models["models"]) {
		lowerID := strings.ToLower(strings.TrimSpace(id))
		if strings.HasSuffix(lowerID, disabledModelSuffix) {
			continue
		}
		fam := modelFamily(lowerID)
		if fam != "claude" && fam != "gpt" {
			continue
		}
		hasEntitled = true
		info := getMap(getMap(entry)["quotaInfo"])
		if info == nil {
			continue
		}
		rawReset := getString(info, "resetTime")
		if at, err := parseUTC(rawReset); err == nil {
			value, ok := getFloat(info["remainingFraction"])
			if !ok {
				value = 0
			}
			value = max(0, min(1, value))
			if !foundDated || value < fraction || (value == fraction && at.Before(resetAt)) {
				foundDated, fraction, resetAt, resetRaw = true, value, at, rawReset
			}
			continue
		}
		if value, ok := getFloat(info["remainingFraction"]); ok && value < 0.99 {
			hasPartialNoRst = true
		}
	}
	if foundDated {
		window, name := "weekly", "Weekly"
		if resetAt.Sub(skewedNow) <= 5*time.Hour+10*time.Minute {
			window, name = "5h", "5-Hour"
		}
		return map[string]any{
			"id":   poolThirdParty,
			"name": "Claude and GPT models",
			"buckets": []any{
				map[string]any{"id": "3p-" + window, "name": name, "window": window, "remaining_fraction": fraction, "reset_at": resetRaw},
			},
		}, false
	}
	if !hasEntitled || hasPartialNoRst {
		return nil, false
	}
	return unusedThirdPartyGroup(now), true
}

func unusedThirdPartyGroup(now time.Time) map[string]any {
	return map[string]any{
		"id":   poolThirdParty,
		"name": "Claude and GPT models",
		"buckets": []any{map[string]any{
			"id": "3p-weekly", "name": "Weekly", "window": "weekly",
			"remaining_fraction": 1.0, "reset_at": unusedBucketDefaultReset("weekly", now), "reset_estimated": true,
		}},
	}
}

// quotaGroupsFromSummary turns Google's quota summary into saved groups. Each
// group is named by its bucket ids (see quotaPoolForBucket), groups that share
// a name are merged, and buckets without a well-formed window, a remaining
// fraction or a reset time are skipped (except unused 100% buckets when a
// group has no dated buckets at all). The notes say what happened to every
// bucket so a missing model group can be explained.
func quotaGroupsFromSummary(summary map[string]any) ([]any, []string) {
	return quotaGroupsFromSummaryAt(summary, time.Now().UTC())
}

func quotaGroupsFromSummaryAt(summary map[string]any, now time.Time) ([]any, []string) {
	return parseQuotaGroups(summary, now, false)
}

func parseQuotaGroups(summary map[string]any, now time.Time, useAICode bool) ([]any, []string) {
	groups := make([]any, 0)
	byID := make(map[string]map[string]any)
	notes := []string{"response fields: " + sortedKeys(summary)}
	for _, rawGroup := range getSlice(summary["groups"]) {
		group := getMap(rawGroup)
		notes = append(notes, describeQuotaGroup(group))
		if group["disabled"] == true {
			continue
		}
		groupID := ""
		buckets := make([]any, 0)
		type verdict struct{ id, window, reason string }
		type unusedCandidate struct {
			bucket     map[string]any
			verdictIdx int
		}
		var verdicts []verdict
		var unusedFallbacks []unusedCandidate
		for _, rawBucket := range getSlice(group["buckets"]) {
			bucket := getMap(rawBucket)
			id := cleanText(getString(bucket, "bucketId"))
			window := getString(bucket, "window")
			if groupID == "" {
				groupID = quotaPoolForBucket(id, window)
			}
			fraction, ok := getFloat(bucket["remainingFraction"])
			reset := getString(bucket, "resetTime")
			switch {
			case !validQuotaWindow(window):
				verdicts = append(verdicts, verdict{id, window, "skipped, window is not a plain name"})
				continue
			case bucket["disabled"] == true:
				// Google marks a limit that does not apply right now, for example
				// the 5-hour limit while the weekly limit is used up.
				verdicts = append(verdicts, verdict{id, window, "skipped, disabled"})
				continue
			case reset == "" && useAICode && ok && fraction >= 0 && fraction < .99:
				// aicodeQuotaSummary verified that this pool is active. Keep
				// the explicit limit, leaving the reset time unknown.
			case reset == "":
				verdicts = append(verdicts, verdict{id, window, "skipped, no reset time"})
				if ok && fraction >= 0.99 {
					unusedFallbacks = append(unusedFallbacks, unusedCandidate{
						bucket: map[string]any{
							"id":                 id,
							"name":               cleanText(firstString(bucket["displayName"], window)),
							"window":             window,
							"remaining_fraction": max(0, min(1, fraction)),
							"reset_at":           unusedBucketDefaultReset(window, now),
							"reset_estimated":    true,
						},
						verdictIdx: len(verdicts) - 1,
					})
				}
				continue
			case !ok:
				// Protobuf3 JSON omits zero-valued remainingFraction on exhausted buckets.
				// When an enabled bucket has a resetTime and no remainingFraction field,
				// treat it as 0.0 (consistent with geminiGroupFromModels).
				if _, exists := bucket["remainingFraction"]; exists {
					verdicts = append(verdicts, verdict{id, window, "skipped, no remaining fraction"})
					continue
				}
				fraction = 0
			}
			fraction = max(0, min(1, fraction))
			buckets = append(buckets, map[string]any{"id": id, "name": cleanText(firstString(bucket["displayName"], window)), "window": window, "remaining_fraction": fraction, "reset_at": reset})
			verdicts = append(verdicts, verdict{id, window, ""})
		}
		// aicodeQuotaSummary already checked entitlement for undated
		// buckets. A full 5h window still applies alongside a dated weekly one.
		if len(buckets) == 0 || useAICode {
			for _, cand := range unusedFallbacks {
				buckets = append(buckets, cand.bucket)
				verdicts[cand.verdictIdx].reason = ""
			}
		}
		keep := groupID != "" && len(buckets) > 0
		if keep {
			if existing := byID[groupID]; existing != nil {
				existing["buckets"] = append(getSlice(existing["buckets"]), buckets...)
			} else {
				saved := map[string]any{"id": groupID, "name": cleanText(firstString(group["displayName"], "Model group")), "buckets": buckets}
				byID[groupID] = saved
				groups = append(groups, saved)
			}
		}
		for _, v := range verdicts {
			reason := v.reason
			switch {
			case reason != "":
			case keep:
				reason = "kept as " + groupID
			case groupID == "":
				reason = "group dropped, bucket id gives no pool name"
			default:
				reason = "group dropped, no usable buckets"
			}
			notes = append(notes, fmt.Sprintf("bucket %q window %q: %s", v.id, v.window, reason))
		}
	}
	return groups, notes
}

func hasQuotaGroup(groups []any, id string) bool {
	for _, raw := range groups {
		if getString(getMap(raw), "id") == id {
			return true
		}
	}
	return false
}

func mergeTighterGeminiModelBucket(groups []any, perModel map[string]any) bool {
	modelBuckets := getSlice(perModel["buckets"])
	if len(modelBuckets) == 0 {
		return false
	}
	cand := getMap(modelBuckets[0])
	candWin := getString(cand, "window")
	candFrac, ok := getFloat(cand["remaining_fraction"])
	if candWin == "" || !ok {
		return false
	}
	for _, raw := range groups {
		group := getMap(raw)
		if getString(group, "id") != poolGemini {
			continue
		}
		existing := getSlice(group["buckets"])
		if len(existing) >= 8 {
			return false
		}
		hasWindow := false
		tightest := 1.0
		for _, rb := range existing {
			b := getMap(rb)
			if getString(b, "window") != candWin {
				continue
			}
			if f, fOK := getFloat(b["remaining_fraction"]); fOK {
				if !hasWindow || f < tightest {
					hasWindow = true
					tightest = f
				}
			}
		}
		if hasWindow && candFrac >= tightest {
			return false
		}
		if !hasWindow && candFrac > 0 {
			return false
		}
		group["buckets"] = append(existing, cand)
		return true
	}
	return false
}

// geminiGroupFromModels builds the Gemini group from the model list. Every
// Gemini model of an account reports the same quota, so the tightest model
// stands for the group. A model with a reset time but no fraction is empty
// (the protocol omits zero). The list does not name the window, so a reset
// within five hours is read as the 5-hour limit and anything later as weekly.
func geminiGroupFromModels(models map[string]any, now time.Time) map[string]any {
	var (
		found    bool
		fraction float64
		resetAt  time.Time
		resetRaw string
	)
	for id, entry := range getMap(models["models"]) {
		lowerID := strings.ToLower(strings.TrimSpace(id))
		if !strings.HasPrefix(lowerID, "gemini-") || strings.Contains(lowerID, "-argon") || strings.HasSuffix(lowerID, disabledModelSuffix) {
			// Argon models carry the Argon pool, and disabled models are not entitled.
			continue
		}
		info := getMap(getMap(entry)["quotaInfo"])
		rawReset := getString(info, "resetTime")
		at, err := parseUTC(rawReset)
		if err != nil {
			continue
		}
		value, ok := getFloat(info["remainingFraction"])
		if !ok {
			value = 0
		}
		value = max(0, min(1, value))
		if !found || value < fraction || (value == fraction && at.Before(resetAt)) {
			found, fraction, resetAt, resetRaw = true, value, at, rawReset
		}
	}
	if !found {
		return nil
	}
	window, name := "weekly", "Weekly"
	if resetAt.Sub(now) <= 5*time.Hour+10*time.Minute {
		window, name = "5h", "5-Hour"
	}
	return map[string]any{"id": "gemini", "name": "Gemini models", "buckets": []any{
		map[string]any{"id": "gemini-" + window, "name": name, "window": window, "remaining_fraction": fraction, "reset_at": resetRaw},
	}}
}

// ineligibleOr turns a Google error that says the account must be verified
// into an *eligibilityError and returns any other error unchanged.
func ineligibleOr(err error) error {
	var cloud *cloudError
	if errors.As(err, &cloud) {
		if ineligible := eligibilityFromErrorBody(cloud.Status, cloud.Body); ineligible != nil {
			return ineligible
		}
	}
	return err
}

// Allow brief differences between host clocks and the start of a refresh
// batch. A much later timestamp must not pin a snapshot in the cache.
const quotaFutureTolerance = 2 * time.Minute

func quotaAge(account Account, now time.Time) (time.Duration, bool) {
	snapshot := getMap(account["quota_snapshot"])
	observed, err := parseUTC(getString(snapshot, "observed_at"))
	if err != nil {
		return 0, false
	}
	age := now.Sub(observed)
	if age < -quotaFutureTolerance {
		return 0, false
	}
	if age < 0 {
		age = 0
	}
	return age, true
}

func (q *QuotaService) Refresh(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress) map[string]string {
	return q.refreshWhere(ctx, accounts, force, progress, func(string) bool { return true })
}

// RefreshForceProject bypasses each account's cached loadCodeAssist/AICode
// project/tier memo for this refresh pass so plan changes on Google One are
// re-checked immediately without wiping verified caches on transient errors.
func (q *QuotaService) RefreshForceProject(ctx context.Context, accounts *Accounts, progress quotaProgress) map[string]string {
	if q == nil || q.demo || accounts == nil {
		return nil
	}
	return q.refreshWhereFullWindowClearProject(ctx, accounts, true, progress, func(string) bool { return true }, false, false, true, 0, false, true)
}

func (q *QuotaService) refreshSelected(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress, selected string) map[string]string {
	return q.refreshWhere(ctx, accounts, force, progress, func(email string) bool { return selected == "" || selected == email })
}

// refreshSingleForVerify checks a single user-specified account during
// `agy-swap verify <account>`, including appealed SUSPENDED accounts without
// silently calling onboardUser.
func (q *QuotaService) refreshSingleForVerify(ctx context.Context, accounts *Accounts, email string) map[string]string {
	return q.refreshWhereFull(ctx, accounts, true, nil, func(e string) bool { return strings.EqualFold(e, email) }, false, true, false)
}

// RefreshEmailsGuarded refreshes the requested emails while respecting
// eligibility, reauth_required, and BackoffUntil cooldowns.
func (q *QuotaService) RefreshEmailsGuarded(ctx context.Context, accounts *Accounts, emails []string) map[string]string {
	want := make(map[string]bool, len(emails))
	for _, email := range emails {
		want[email] = true
	}
	return q.refreshWhere(ctx, accounts, false, nil, func(email string) bool { return want[email] })
}

// RefreshEmails reads the quota of these accounts now, however fresh it is.
func (q *QuotaService) RefreshEmails(ctx context.Context, accounts *Accounts, emails []string) map[string]string {
	return q.RefreshEmailsWithProgress(ctx, accounts, emails, nil)
}

// RefreshEmailsForceModels refreshes quota and bypasses the cached model catalog
// TTL so fresh fetchAvailableModels data is fetched for each requested email.
func (q *QuotaService) RefreshEmailsForceModels(ctx context.Context, accounts *Accounts, emails []string) map[string]string {
	if q == nil || q.demo || accounts == nil {
		return nil
	}
	want := make(map[string]bool, len(emails))
	for _, email := range emails {
		want[email] = true
	}
	return q.refreshWhereWithOptions(ctx, accounts, true, nil, func(email string) bool { return want[email] }, false, true)
}

// RefreshSmart refreshes accounts missing, stale beyond freshWindow, or past a
// reset boundary, bypassing artificial worker pacing while still honoring
// eligibility, reauth_required, and BackoffUntil cooldowns.
func (q *QuotaService) RefreshSmart(ctx context.Context, accounts *Accounts, freshWindow time.Duration, progress quotaProgress) map[string]string {
	return q.refreshWhereFullWindow(ctx, accounts, false, progress, func(string) bool { return true }, false, false, false, freshWindow, false)
}

// RefreshActiveFromLocalHub updates the active account strictly from a matching
// local `agy --hub` process (<20ms, 0 Google Cloud calls) and returns the
// refreshed account copy on success.
func (q *QuotaService) RefreshActiveFromLocalHub(ctx context.Context, accounts *Accounts, email string) (Account, bool) {
	if q == nil || q.demo || accounts == nil || strings.TrimSpace(q.localHubHome) == "" {
		return nil, false
	}
	target := normalizeEmail(email)
	if target == "" {
		return nil, false
	}
	canonicalEmail := ""
	var original Account
	for _, em := range accounts.Order {
		if strings.EqualFold(em, target) {
			canonicalEmail = em
			original = accounts.ByEmail[em]
			break
		}
	}
	if canonicalEmail == "" || original == nil {
		return nil, false
	}
	snap, ok := fetchLocalHubQuotaForActive(ctx, q.localHubHome, canonicalEmail, canonicalEmail)
	if !ok {
		return nil, false
	}
	snap, ok = checkedHubSnapshot(original, snap)
	if !ok {
		return nil, false
	}
	work := copyAccount(original)
	full := withStoredModelCatalog(snap, work)
	q.noteRead(canonicalEmail, nil)
	delete(work, "backoff_until")
	now := q.clock().UTC()
	if q.store != nil && ctx.Err() == nil {
		q.flushSingleHotEntry(canonicalEmail, work, full, false, time.Time{}, true, false)
	}
	q.applyQuotaRefreshResult(accounts, quotaRefreshItem{email: canonicalEmail, account: work}, full, nil, now, false)
	return copyAccount(accounts.ByEmail[canonicalEmail]), true
}

// RefreshEmailsWithProgress reads the quota of these accounts now and reports
// each account to progress as soon as its HTTP exchange finishes.
func (q *QuotaService) RefreshEmailsWithProgress(ctx context.Context, accounts *Accounts, emails []string, progress quotaProgress) map[string]string {
	want := make(map[string]bool, len(emails))
	for _, email := range emails {
		want[email] = true
	}
	return q.refreshWhere(ctx, accounts, true, progress, func(email string) bool { return want[email] })
}

func isLoopbackEndpoint(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func (q *QuotaService) sleepInterAccountJitter(ctx context.Context) {
	if q == nil || q.jitterMax <= 0 {
		return
	}
	if !q.forceJitter && q.http != nil && isLoopbackEndpoint(q.http.cloudAPI) {
		return
	}
	delay := q.jitterMin
	if q.jitterMax > q.jitterMin {
		delay += time.Duration(rand.Int64N(int64(q.jitterMax - q.jitterMin)))
	}
	if delay <= 0 {
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// RefreshEmailsForAdd refreshes newly added accounts with onboarding enabled.
func (q *QuotaService) RefreshEmailsForAdd(ctx context.Context, accounts *Accounts, emails []string) map[string]string {
	want := make(map[string]bool, len(emails))
	for _, email := range emails {
		want[email] = true
	}
	return q.refreshWhereWithOptions(ctx, accounts, true, nil, func(email string) bool { return want[email] }, true, false)
}

func (q *QuotaService) refreshWhere(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress, pick func(email string) bool) map[string]string {
	return q.refreshWhereWithOptions(ctx, accounts, force, progress, pick, false, false)
}

func (q *QuotaService) sleepWorkerStagger(ctx context.Context, slot int) {
	if q == nil || slot <= 0 {
		return
	}
	if !q.forceJitter && q.http != nil && isLoopbackEndpoint(q.http.cloudAPI) {
		return
	}
	delay := time.Duration(slot) * (40*time.Millisecond + time.Duration(rand.Int64N(int64(40*time.Millisecond))))
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

type quotaRefreshItem struct {
	email   string
	account Account
}

type quotaRefreshResult struct {
	item        quotaRefreshItem
	snapshot    map[string]any
	err         error
	hitHub      bool
	skippedHTTP bool
}

func (q *QuotaService) selectQuotaRefreshItems(accounts *Accounts, now time.Time, force, allowOnboard bool, progress quotaProgress, pick func(string) bool) ([]quotaRefreshItem, int) {
	return q.selectQuotaRefreshItemsWindow(accounts, now, force, allowOnboard, 0, progress, pick)
}

func (q *QuotaService) selectQuotaRefreshItemsWindow(accounts *Accounts, now time.Time, force, allowOnboard bool, freshWindow time.Duration, progress quotaProgress, pick func(string) bool) ([]quotaRefreshItem, int) {
	var fetch []quotaRefreshItem
	done := 0
	for _, email := range accounts.Order {
		if !pick(email) {
			continue
		}
		account := accounts.ByEmail[email]
		if !allowOnboard && (accountIsSuspended(account) || isAccountReauthRequired(account)) {
			done++
			if progress != nil {
				progress(done, accounts.Len(), copyAccount(account), "skipped")
			}
			continue
		}
		if !force {
			if _, ineligible := accountEligibility(account); ineligible {
				done++
				if progress != nil {
					progress(done, accounts.Len(), copyAccount(account), "skipped")
				}
				continue
			}
			bo := q.BackoffUntil(email)
			if accBO := accountBackoffUntil(account); accBO.After(bo) {
				bo = accBO
			}
			if bo.After(now) {
				done++
				if progress != nil {
					progress(done, accounts.Len(), copyAccount(account), "skipped")
				}
				continue
			}
			minAge := quotaCache - quotaDueSlack
			if freshWindow > 0 {
				minAge = freshWindow
			}
			if age, ok := quotaAge(account, now); ok && age < minAge && (freshWindow <= 0 || !accountHasUnverifiedPassedReset(account, now)) {
				done++
				if progress != nil {
					progress(done, accounts.Len(), copyAccount(account), "cached")
				}
				continue
			}
		}
		fetch = append(fetch, quotaRefreshItem{email: email, account: copyAccount(account)})
	}
	if q.activeHint != nil {
		if active := normalizeEmail(q.activeHint()); active != "" {
			for i := 1; i < len(fetch); i++ {
				if strings.EqualFold(fetch[i].email, active) {
					fetch[0], fetch[i] = fetch[i], fetch[0]
					break
				}
			}
		}
	}
	return fetch, done
}

func (q *QuotaService) runQuotaFetchWorkersClearProject(ctx context.Context, fetch []quotaRefreshItem, allowOnboard, forceModels, pace, clearProjectCache bool) <-chan quotaRefreshResult {
	workers := minInt(q.getConcurrency(), len(fetch))
	jobs := make(chan quotaRefreshItem)
	results := make(chan quotaRefreshResult, len(fetch))
	var wg sync.WaitGroup
	for slot := range workers {
		wg.Add(1)
		go func(workerSlot int) {
			defer wg.Done()
			if pace && workerSlot > 0 {
				q.sleepWorkerStagger(ctx, workerSlot)
			}
			lastWasCloud := false
			for it := range jobs {
				if ctx.Err() != nil {
					continue
				}
				if pace && lastWasCloud {
					q.sleepInterAccountJitter(ctx)
					if ctx.Err() != nil {
						continue
					}
				}
				snapshot, hitHub, skippedHTTP, err := q.fetchEmailSingleflightOptions(ctx, it.account, it.email, allowOnboard, forceModels, clearProjectCache)
				lastWasCloud = !hitHub && !skippedHTTP
				results <- quotaRefreshResult{item: it, snapshot: snapshot, err: err, hitHub: hitHub, skippedHTTP: skippedHTTP}
			}
		}(slot)
	}
	go func() {
		for _, it := range fetch {
			jobs <- it
		}
		close(jobs)
		wg.Wait()
		close(results)
	}()
	return results
}

func (q *QuotaService) refreshWhereWithOptions(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress, pick func(email string) bool, allowOnboard, forceModels bool) map[string]string {
	return q.refreshWhereFull(ctx, accounts, force, progress, pick, allowOnboard, allowOnboard, forceModels)
}

func (q *QuotaService) refreshWhereFull(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress, pick func(email string) bool, allowOnboard, allowSuspended, forceModels bool) map[string]string {
	return q.refreshWhereFullWindow(ctx, accounts, force, progress, pick, allowOnboard, allowSuspended, forceModels, 0, !force)
}

func (q *QuotaService) refreshWhereFullWindow(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress, pick func(email string) bool, allowOnboard, allowSuspended, forceModels bool, freshWindow time.Duration, pace bool) map[string]string {
	return q.refreshWhereFullWindowClearProject(ctx, accounts, force, progress, pick, allowOnboard, allowSuspended, forceModels, freshWindow, pace, false)
}

func (q *QuotaService) refreshWhereFullWindowClearProject(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress, pick func(email string) bool, allowOnboard, allowSuspended, forceModels bool, freshWindow time.Duration, pace, clearProjectCache bool) map[string]string {
	if q == nil || q.demo {
		return nil
	}
	now := q.clock().UTC()
	fetch, done := q.selectQuotaRefreshItemsWindow(accounts, now, force, allowSuspended, freshWindow, progress, pick)
	errorsByEmail := make(map[string]string)
	if len(fetch) == 0 {
		return errorsByEmail
	}
	results := q.runQuotaFetchWorkersClearProject(ctx, fetch, allowOnboard, forceModels, pace, clearProjectCache)
	patches := make(map[string]quotaRefreshPatch, len(fetch))
	changed := false
	for res := range results {
		done++
		patch, state, itemChanged := q.applyQuotaRefreshResult(accounts, res.item, res.snapshot, res.err, now, !res.hitHub && !res.skippedHTTP)
		if res.err != nil {
			errorsByEmail[res.item.email] = res.err.Error()
		}
		changed = changed || itemChanged
		if itemChanged {
			patches[res.item.email] = patch
		}
		if progress != nil && ctx.Err() == nil {
			progress(done, accounts.Len(), copyAccount(accounts.ByEmail[res.item.email]), state)
		}
	}
	if changed && ctx.Err() == nil {
		q.persistQuotaRefresh(ctx, accounts, patches, errorsByEmail, true)
	}
	return errorsByEmail
}

func tokenResetInfo(tokenData string) (string, bool) {
	inner := tokenObject(decodeToken(tokenData))
	if inner == nil {
		return "", false
	}
	expiry, ok := tokenExpiry(inner)
	if !ok {
		return "", false
	}
	return formatTokenReset(expiry, getString(inner, "refresh_token") != "")
}

func tokenResetFromExpiry(value string) (string, bool) {
	expiry, err := parseUTC(strings.TrimSpace(value))
	if err != nil || expiry.IsZero() {
		return "", false
	}
	return formatTokenReset(expiry, false)
}

func formatTokenReset(expiry time.Time, refreshAvailable bool) (string, bool) {
	if expiry.IsZero() {
		return "", false
	}
	diff := time.Until(expiry)
	if diff > 0 {
		mins := int(diff.Minutes())
		if mins >= 60 {
			return fmt.Sprintf("%dh %dm", mins/60, mins%60), true
		}
		return fmt.Sprintf("%dm %ds", mins, int(diff.Seconds())%60), true
	}
	if refreshAvailable {
		return "Access expired · refresh token available", true
	}
	return fmt.Sprintf("Expired %dm ago", int((-diff).Minutes())), true
}

// shiftQuotaResets moves every bucket's reset time by shift.
func shiftQuotaResets(groups []any, shift time.Duration) {
	if shift == 0 {
		return
	}
	for _, group := range groups {
		for _, raw := range getSlice(getMap(group)["buckets"]) {
			bucket := getMap(raw)
			if bucket["reset_estimated"] == true {
				continue
			}
			if reset, err := parseUTC(getString(bucket, "reset_at")); err == nil {
				bucket["reset_at"] = isoTime(reset.Add(shift))
			}
		}
	}
}
