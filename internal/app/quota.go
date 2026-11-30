package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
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
	// maxConcurrency caps simultaneous account refreshes (default 1: serialized).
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
	at         time.Time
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

func (q *QuotaService) memoTTL() time.Duration {
	if q != nil && q.projectMemoTTL > 0 {
		return q.projectMemoTTL
	}
	return quotaProjectMemo
}

func (q *QuotaService) rememberedProject(account Account, email string) (quotaProject, bool) {
	ttl := q.memoTTL()
	now := q.clock()
	q.mu.Lock()
	memo, ok := q.projects[email]
	q.mu.Unlock()
	if ok && now.Sub(memo.at) < ttl && memo.project != "" && memo.tier != nil && memo.tierSource != "" {
		return memo, true
	}
	if cached := getMap(account["cloud_project_cache"]); cached != nil {
		proj := strings.TrimSpace(getString(cached, "project_id"))
		tier := getMap(cached["tier"])
		tierSource := cleanText(getString(cached, "tier_source"))
		tierPaid, hasPaid := cached["paid"].(bool)
		if !hasPaid && tier != nil {
			tierPaid = !isFreeTierID(getString(tier, "id")) && tierSource != "current"
		}
		if cachedAt, err := parseUTC(getString(cached, "cached_at")); err == nil && now.Sub(cachedAt) < ttl && proj != "" && tier != nil && tierSource != "" {
			m := quotaProject{project: proj, tier: deepCopyMap(tier), tierSource: tierSource, tierPaid: tierPaid, at: cachedAt}
			q.mu.Lock()
			if q.projects == nil {
				q.projects = map[string]quotaProject{}
			}
			q.projects[email] = m
			q.mu.Unlock()
			return m, true
		}
	}
	return quotaProject{}, false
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
	q.mu.Lock()
	if q.projects == nil {
		q.projects = map[string]quotaProject{}
	}
	q.projects[email] = memo
	q.mu.Unlock()
	if account != nil && memo.project != "" && memo.tier != nil {
		account["cloud_project_cache"] = map[string]any{
			"project_id":  memo.project,
			"tier":        deepCopyMap(memo.tier),
			"tier_source": memo.tierSource,
			"paid":        memo.tierPaid,
			"cached_at":   isoTime(now),
		}
	}
}

func (q *QuotaService) forgetProject(account Account, email string) {
	q.mu.Lock()
	delete(q.projects, email)
	q.mu.Unlock()
	if account != nil {
		delete(account, "cloud_project_cache")
	}
}

// BackoffUntil is when an account Google refused may be read again; zero
// when it is not backing off.
func (q *QuotaService) BackoffUntil(email string) time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	if state, ok := q.backoffs[email]; ok {
		return state.until
	}
	return time.Time{}
}

func (q *QuotaService) noteRead(email string, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch {
	case err == nil:
		delete(q.backoffs, email)
	case backsOff(err):
		if q.backoffs == nil {
			q.backoffs = map[string]*quotaBackoffState{}
		}
		state, ok := q.backoffs[email]
		if !ok {
			state = &quotaBackoffState{}
			q.backoffs[email] = state
		}
		state.until = state.backoff.fail(q.clock(), rand.Float64)
	}
}

func NewQuotaService(httpService *HTTPService, store *Store) *QuotaService {
	return &QuotaService{
		http:           httpService,
		store:          store,
		pollInterval:   500 * time.Millisecond,
		maxConcurrency: 1,
		projectMemoTTL: quotaProjectMemo,
		jitterMin:      200 * time.Millisecond,
		jitterMax:      500 * time.Millisecond,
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

func (q *QuotaService) fetchProjectAndTier(ctx context.Context, access, authMethod string, account Account, email string, allowOnboard bool) (quotaProject, bool, error) {
	if memo, ok := q.rememberedProject(account, email); ok {
		return memo, true, nil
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
	return quotaProject{project: project, tier: tier, tierSource: source, tierPaid: paid}, false, nil
}

func (q *QuotaService) resolveFetchAuth(ctx context.Context, account Account) (access, authMethod string, err error) {
	tokenData, err := accountToken(ctx, account, q.vault)
	if err != nil {
		return "", "", err
	}
	access, refreshed, err := q.http.accessTokenData(ctx, tokenData)
	if err != nil {
		return "", "", err
	}
	stored := tokenData
	if refreshed != tokenData {
		stored = refreshed
	}
	if !tokenMatchesEmail(stored, getString(account, "email")) {
		return "", "", fmt.Errorf("refreshed token identity does not match the account")
	}
	if refreshed != tokenData {
		account["token_data"] = refreshed
		delete(account, "secret_ref")
		rememberTokenExpiry(account, refreshed)
	}
	return access, oauthAuthMethod(decodeToken(stored)), nil
}

func (q *QuotaService) fetchWithOptions(ctx context.Context, account Account, allowOnboard bool) (map[string]any, error) {
	// The local hub has no model list; the snapshot keeps the stored catalog,
	// which the cloud path refreshes when this account is not the hub's.
	if !allowOnboard && q.diagnostics == nil && strings.TrimSpace(q.localHubHome) != "" {
		if snap, ok := fetchLocalHubQuota(ctx, q.localHubHome, getString(account, "email")); ok {
			return withStoredModelCatalog(snap, account), nil
		}
	}
	ctx, closeISO := q.http.withIsolatedAccount(ctx)
	defer closeISO()
	access, authMethod, err := q.resolveFetchAuth(ctx, account)
	if err != nil {
		return nil, err
	}
	email := getString(account, "email")
	memo, remembered, err := q.fetchProjectAndTier(ctx, access, authMethod, account, email, allowOnboard)
	if err != nil {
		return nil, err
	}
	summary, err := q.http.cloudPostFor(ctx, access, authMethod, "retrieveUserQuotaSummary", map[string]any{"project": memo.project})
	if err != nil {
		q.forgetProject(account, email)
		return nil, markEligibilityPassed(ineligibleOr(err))
	}
	var models map[string]any
	var modelsErr error
	modelsLoaded := false
	loadModels := func() (map[string]any, error) {
		if !modelsLoaded {
			models, modelsErr = q.http.cloudPostFor(ctx, access, authMethod, "fetchAvailableModels", map[string]any{"project": memo.project})
			modelsLoaded = true
		}
		return models, modelsErr
	}
	if q.diagnostics != nil {
		q.describeModelList(loadModels())
	}
	tierID := cleanText(getString(memo.tier, "id"))
	if tierID == "" {
		q.forgetProject(account, email)
		return nil, markEligibilityPassed(fmt.Errorf("Google returned no account tier")) //nolint:staticcheck // "Google" is a proper noun
	}
	if !remembered {
		q.rememberProject(account, email, memo)
	}
	tierName := firstString(tierNames[tierID], cleanText(firstString(memo.tier["name"], tierID)))
	groups, notes := quotaGroupsFromSummary(summary)
	if !hasQuotaGroup(groups, "gemini") {
		// Google's summary can leave Gemini out. The model list still carries
		// the Gemini quota, one value for every Gemini model of the account.
		if list, loadErr := loadModels(); loadErr == nil {
			if gemini := geminiGroupFromModels(list, time.Now().Add(q.http.clockSkew())); gemini != nil {
				groups = append([]any{gemini}, groups...)
				notes = append(notes, "gemini: read from the model list, the summary has no Gemini group")
			}
		}
	}
	if q.diagnostics != nil && len(notes) > 0 {
		// One write per account, so concurrent refreshes do not interleave lines.
		fmt.Fprint(q.diagnostics, "quota: summary\n  "+strings.Join(notes, "\n  ")+"\n")
	}
	if len(groups) == 0 {
		return nil, markEligibilityPassed(fmt.Errorf("Google returned no quota groups")) //nolint:staticcheck // "Google" is a proper noun
	}
	// Reset times are Google's; on a machine whose clock is off they are moved
	// onto this clock, so countdowns and schedules agree with what Google means.
	shiftQuotaResets(groups, -q.http.clockSkew())
	tierSnap := map[string]any{"id": tierID, "name": tierName, "paid": memo.tierPaid, "source": memo.tierSource}
	rawSnapshot := map[string]any{"observed_at": isoTime(time.Now()), "tier": tierSnap, "groups": groups}
	if catalog := q.modelCatalog(account, loadModels); catalog != nil {
		rawSnapshot["models"] = catalog
	}
	snapshot, err := normalizeQuotaSnapshot(rawSnapshot, email)
	if err != nil {
		q.forgetProject(account, email)
		return nil, markEligibilityPassed(err)
	}
	return snapshot, nil
}

// modelCatalog returns the account's model catalog for the new snapshot: the
// stored one while it is fresh, else one read from the model list. When the
// model list fails the stored catalog is kept, however old.
func (q *QuotaService) modelCatalog(account Account, loadModels func() (map[string]any, error)) map[string]any {
	stored, _, _ := storedModelCatalog(account)
	if modelCatalogFresh(account, time.Now()) {
		return stored
	}
	if list, err := loadModels(); err == nil {
		if catalog := modelCatalogFromModels(list, time.Now()); catalog != nil {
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

// quotaGroupsFromSummary turns Google's quota summary into saved groups. Each
// group is named by its bucket ids (see quotaPoolForBucket), groups that share
// a name are merged, and buckets without a well-formed window, a remaining
// fraction or a reset time are skipped. The notes say what happened to every
// bucket so a missing model group can be explained.
func quotaGroupsFromSummary(summary map[string]any) ([]any, []string) {
	groups := make([]any, 0)
	byID := make(map[string]map[string]any)
	notes := []string{"response fields: " + sortedKeys(summary)}
	for _, rawGroup := range getSlice(summary["groups"]) {
		group := getMap(rawGroup)
		notes = append(notes, describeQuotaGroup(group))
		groupID := ""
		buckets := make([]any, 0)
		type verdict struct{ id, window, reason string }
		var verdicts []verdict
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
			case !ok:
				verdicts = append(verdicts, verdict{id, window, "skipped, no remaining fraction"})
				continue
			case reset == "":
				verdicts = append(verdicts, verdict{id, window, "skipped, no reset time"})
				continue
			}
			fraction = max(0, min(1, fraction))
			buckets = append(buckets, map[string]any{"id": id, "name": cleanText(firstString(bucket["displayName"], window)), "window": window, "remaining_fraction": fraction, "reset_at": reset})
			verdicts = append(verdicts, verdict{id, window, ""})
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
		if !strings.HasPrefix(id, "gemini-") || strings.Contains(id, "-argon") {
			// Argon models carry the Argon pool, not the Gemini one.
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

func quotaAge(account Account, now time.Time) (time.Duration, bool) {
	snapshot := getMap(account["quota_snapshot"])
	observed, err := parseUTC(getString(snapshot, "observed_at"))
	if err != nil {
		return 0, false
	}
	age := now.Sub(observed)
	if age < 0 {
		age = 0
	}
	return age, true
}

func (q *QuotaService) Refresh(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress) map[string]string {
	return q.refreshWhere(ctx, accounts, force, progress, func(string) bool { return true })
}

func (q *QuotaService) refreshSelected(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress, selected string) map[string]string {
	return q.refreshWhere(ctx, accounts, force, progress, func(email string) bool { return selected == "" || selected == email })
}

// RefreshEmails reads the quota of these accounts now, however fresh it is.
func (q *QuotaService) RefreshEmails(ctx context.Context, accounts *Accounts, emails []string) map[string]string {
	return q.RefreshEmailsWithProgress(ctx, accounts, emails, nil)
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
	return q.refreshWhereWithOptions(ctx, accounts, true, nil, func(email string) bool { return want[email] }, true)
}

func (q *QuotaService) refreshWhere(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress, pick func(email string) bool) map[string]string {
	return q.refreshWhereWithOptions(ctx, accounts, force, progress, pick, false)
}

type quotaRefreshItem struct {
	email   string
	account Account
}

type quotaRefreshResult struct {
	item     quotaRefreshItem
	snapshot map[string]any
	err      error
}

type quotaRefreshPatch struct {
	tokenFields    map[string]any
	hasTokenUpdate bool
	eligibility    map[string]any
	clearElig      bool
	snapshot       map[string]any
	hasSnapshot    bool
	projectCache   map[string]any
	clearProjCache bool
}

func (q *QuotaService) selectQuotaRefreshItems(accounts *Accounts, now time.Time, force bool, progress quotaProgress, pick func(string) bool) ([]quotaRefreshItem, int) {
	var fetch []quotaRefreshItem
	done := 0
	for _, email := range accounts.Order {
		if !pick(email) {
			continue
		}
		account := accounts.ByEmail[email]
		if age, ok := quotaAge(account, now); !force && ok && age < quotaCache-quotaDueSlack {
			done++
			if progress != nil {
				progress(done, accounts.Len(), copyAccount(account), "cached")
			}
			continue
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

func (q *QuotaService) runQuotaFetchWorkers(ctx context.Context, fetch []quotaRefreshItem, allowOnboard bool) <-chan quotaRefreshResult {
	workers := q.maxConcurrency
	if workers <= 0 {
		workers = 1
	}
	workers = minInt(workers, len(fetch))
	jobs := make(chan quotaRefreshItem)
	results := make(chan quotaRefreshResult, len(fetch))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fetched := 0
			for it := range jobs {
				if ctx.Err() != nil {
					continue
				}
				if fetched > 0 {
					q.sleepInterAccountJitter(ctx)
					if ctx.Err() != nil {
						continue
					}
				}
				snapshot, err := q.fetchWithOptions(ctx, it.account, allowOnboard)
				fetched++
				results <- quotaRefreshResult{item: it, snapshot: snapshot, err: err}
			}
		}()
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

func (q *QuotaService) applyQuotaRefreshResult(ctx context.Context, accounts *Accounts, item quotaRefreshItem, snapshot map[string]any, fetchErr error, now time.Time) (quotaRefreshPatch, []string, string, bool) {
	original := accounts.ByEmail[item.email]
	patch := quotaRefreshPatch{}
	var replaced []string
	changed := false
	if updated := getString(item.account, "token_data"); updated != "" && updated != getString(original, "token_data") {
		if q.vault != nil {
			if old, ok := saveAccountSecretWithVault(ctx, q.vault, item.account, updated); ok && old != "" {
				replaced = append(replaced, old)
			}
		} else {
			item.account["token_hash"] = hashToken(updated)
			if rh := hashToken(tokenRefreshToken(updated)); rh != "" {
				item.account["refresh_hash"] = rh
			}
			rememberTokenExpiry(item.account, updated)
		}
		patch.tokenFields = captureSecretFields(item.account)
		patch.hasTokenUpdate = true
		restoreSecretFields(original, patch.tokenFields)
		changed = true
	}
	if projCache := getMap(item.account["cloud_project_cache"]); projCache != nil {
		original["cloud_project_cache"] = deepCopyMap(projCache)
		patch.projectCache = deepCopyMap(projCache)
		changed = true
	} else if _, had := original["cloud_project_cache"]; had && fetchErr != nil {
		delete(original, "cloud_project_cache")
		patch.clearProjCache = true
		changed = true
	}
	var ineligible *eligibilityError
	switch {
	case errors.As(fetchErr, &ineligible):
		rec := ineligible.record(now)
		original["eligibility"] = rec
		patch.eligibility = rec
		changed = true
	case shouldClearEligibility(fetchErr):
		if _, ok := original["eligibility"]; ok {
			delete(original, "eligibility")
			changed = true
		}
		patch.clearElig = true
	}
	q.noteRead(item.email, fetchErr)
	if fetchErr != nil {
		return patch, replaced, "failed", changed
	}
	original["quota_snapshot"] = snapshot
	reconcileSnapshotLogLimits(original)
	patch.snapshot = snapshot
	patch.hasSnapshot = true
	return patch, replaced, "synced", true
}

func (q *QuotaService) persistQuotaRefresh(ctx context.Context, accounts *Accounts, patches map[string]quotaRefreshPatch, replaced []string, errorsByEmail map[string]string) {
	saveErr := q.store.Save(accounts)
	if errors.Is(saveErr, errStoreConflict) && accounts.Revision != 0 {
		if fresh, loadErr := q.store.Load(false); loadErr == nil {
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
				} else if patch.clearElig {
					delete(acc, "eligibility")
				}
				if patch.hasSnapshot {
					acc["quota_snapshot"] = patch.snapshot
					reconcileSnapshotLogLimits(acc)
				}
			}
			saveErr = q.store.Save(fresh)
			if saveErr == nil {
				*accounts = *fresh
			}
		}
	}
	if saveErr != nil {
		errorsByEmail["store"] = saveErr.Error()
	} else if q.vault != nil {
		deleteReplacedSecretsWithVault(ctx, q.vault, replaced)
	}
}

func (q *QuotaService) refreshWhereWithOptions(ctx context.Context, accounts *Accounts, force bool, progress quotaProgress, pick func(email string) bool, allowOnboard bool) map[string]string {
	if q == nil || q.demo {
		return nil
	}
	now := time.Now().UTC()
	fetch, done := q.selectQuotaRefreshItems(accounts, now, force, progress, pick)
	errorsByEmail := make(map[string]string)
	if len(fetch) == 0 {
		return errorsByEmail
	}
	results := q.runQuotaFetchWorkers(ctx, fetch, allowOnboard)
	patches := make(map[string]quotaRefreshPatch, len(fetch))
	changed := false
	var replaced []string
	for res := range results {
		done++
		patch, rep, state, itemChanged := q.applyQuotaRefreshResult(ctx, accounts, res.item, res.snapshot, res.err, now)
		if res.err != nil {
			errorsByEmail[res.item.email] = res.err.Error()
		}
		replaced = append(replaced, rep...)
		changed = changed || itemChanged
		if patch.hasTokenUpdate || patch.eligibility != nil || patch.clearElig || patch.hasSnapshot || patch.projectCache != nil || patch.clearProjCache {
			patches[res.item.email] = patch
		}
		if progress != nil && ctx.Err() == nil {
			progress(done, accounts.Len(), copyAccount(accounts.ByEmail[res.item.email]), state)
		}
	}
	if changed && ctx.Err() == nil {
		q.persistQuotaRefresh(ctx, accounts, patches, replaced, errorsByEmail)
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
			if reset, err := parseUTC(getString(bucket, "reset_at")); err == nil {
				bucket["reset_at"] = isoTime(reset.Add(shift))
			}
		}
	}
}
