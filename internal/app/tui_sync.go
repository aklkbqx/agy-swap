package app

import (
	"context"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// The TUI notices two things without reading any file: Antigravity writing to
// its logs (it is being used, so the active account's quota is moving), and
// another agy-swap process changing accounts.json. Both look only at file
// sizes and modification times.

const (
	tuiActivityPoll  = 2 * time.Second
	tuiActivityList  = time.Minute     // how often the log files are listed again
	tuiActivityQuiet = 3 * time.Second // the active account is read once writing pauses this long
	// tuiActivityGap is the shortest time between two reads that activity
	// asks for, so a busy Antigravity costs at most one call every 10 s.
	tuiActivityGap = 10 * time.Second
	// tuiActivityMaxDefer caps how long continuous log writes can postpone an
	// activity-driven refresh before forcing a read anyway.
	tuiActivityMaxDefer = 2 * time.Minute
	// tuiPassiveLimitRefreshGap rate-limits upstream quota verification after
	// passive log limit hits so stale snapshots still get refreshed.
	tuiPassiveLimitRefreshGap = time.Minute
	// tuiLocalHubRefreshGap bounds zero-cost loopback reads from a running local
	// `agy --hub` process while Antigravity is active.
	tuiLocalHubRefreshGap = 12 * time.Second
	// tuiSmartManualFreshWindow lets `r` (Smart Sync) reuse cross-process hot
	// snapshots written within the last 15 seconds while refreshing older rows.
	tuiSmartManualFreshWindow = 15 * time.Second
)

// fileStamp is what a file looked like: enough to see that it changed.
type fileStamp struct {
	mod  time.Time
	size int64
}

func stampOf(path string) (fileStamp, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, false
	}
	return fileStamp{info.ModTime(), info.Size()}, true
}

// fileWatch reports changes to one file.
type fileWatch struct {
	path string
	last fileStamp
	seen bool
}

// changed says the file differs from the last look, and remembers it.
func (w *fileWatch) changed() bool {
	stamp, ok := stampOf(w.path)
	if !ok {
		return false
	}
	before, seen := w.last, w.seen
	w.last, w.seen = stamp, true
	return seen && stamp != before
}

// newAccountsFileWatch watches both cold accounts.json and hot quota-cache.json
// so the TUI updates immediately when another process mutates either file.
func newAccountsFileWatch(store *Store, fallbackAccountsPath string) *MultiFileWatch {
	accountsPath := fallbackAccountsPath
	cachePath := ""
	if store != nil {
		if store.paths.Accounts != "" {
			accountsPath = store.paths.Accounts
		}
		cachePath = store.QuotaCachePath()
	}
	return NewMultiFileWatch(accountsPath, cachePath)
}

func hasActiveAgyProcess(home string) bool {
	if len(discoverRunningIDEHubs(home)) > 0 {
		return true
	}
	if runtime.GOOS == "windows" {
		return true
	}
	sessions, err := discoverLocalSessionsFunc("")
	if err != nil {
		return true
	}
	return len(sessions) > 0
}

// tuiActivity follows Antigravity's newest log files.
type tuiActivity struct {
	pollMu    sync.Mutex
	mu        sync.Mutex
	agyActive func() bool
	list      func() []string
	files     map[string]fileStamp
	listedAt  time.Time
	minGap    time.Duration
	maxDefer  time.Duration
	// at is when a log last grew; firstAt is when the current unread burst
	// started; read is when the active account was read because of it.
	at, firstAt, read time.Time
}

func newTUIActivity(scanner *LogScanner) *tuiActivity {
	var agyActive func() bool
	if scanner != nil {
		home := scanner.paths.Home
		agyActive = func() bool { return hasActiveAgyProcess(home) }
	}
	return &tuiActivity{
		minGap:    tuiActivityGap,
		agyActive: agyActive,
		list: func() []string {
			if scanner == nil {
				return nil
			}
			var paths []string
			for i, candidate := range scanner.selected() {
				if i == 5 {
					break // the newest few are where Antigravity writes now
				}
				paths = append(paths, candidate.path)
			}
			return paths
		},
	}
}

// poll looks at the log files and notes activity when one changed.
func (w *tuiActivity) poll(now time.Time) {
	w.pollMu.Lock()
	defer w.pollMu.Unlock()
	if w.files == nil || now.Sub(w.listedAt) >= tuiActivityList {
		if w.agyActive != nil && !w.agyActive() {
			w.listedAt = now
			if len(w.files) == 0 {
				return
			}
		} else {
			files := map[string]fileStamp{}
			atChanged := false
			for _, path := range w.list() {
				if stamp, ok := stampOf(path); ok {
					files[path] = stamp
					if old, known := w.files[path]; w.files != nil && (!known || old != stamp) {
						atChanged = true
					}
				}
			}
			w.files, w.listedAt = files, now
			if atChanged {
				w.recordActivity(now)
			}
			return
		}
	}
	atChanged := false
	for path, old := range w.files {
		if stamp, ok := stampOf(path); ok && stamp != old {
			w.files[path] = stamp
			atChanged = true
		}
	}
	if atChanged {
		w.recordActivity(now)
	}
}

func (w *tuiActivity) recordActivity(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.at = now
	if w.firstAt.IsZero() || !w.firstAt.After(w.read) {
		w.firstAt = now
	}
}

// due says the active account should be read: Antigravity wrote since the
// last such read, has paused for a moment (or exceeded maxDefer under
// continuous writes), and the last read is not too recent.
func (w *tuiActivity) due(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	gap := w.minGap
	if gap <= 0 {
		gap = tuiActivityGap
	}
	if !w.at.After(w.read) || now.Sub(w.read) < gap {
		return false
	}
	if now.Sub(w.at) >= tuiActivityQuiet {
		return true
	}
	maxDefer := w.maxDefer
	if maxDefer <= 0 {
		maxDefer = tuiActivityMaxDefer
	}
	if maxDefer < gap {
		maxDefer = gap
	}
	return !w.firstAt.IsZero() && w.firstAt.After(w.read) && now.Sub(w.firstAt) >= maxDefer
}

func (w *tuiActivity) markRead(now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.read = now
	w.firstAt = time.Time{}
}

func (w *tuiActivity) lastRead() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.read
}

func (w *tuiActivity) lastActivityAt() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at
}

func (a *Application) startTUIActivityPoll(workerCtx context.Context, activity *tuiActivity, activeEmail string, pollTime time.Time, events chan<- tuiEvent) {
	lastRead := activity.lastRead()
	go func() {
		activity.poll(pollTime)
		busy := activity.due(pollTime)
		ev := tuiActivityPollEvent{busy: busy, activeAt: activity.lastActivityAt(), now: pollTime}
		if busy && !a.demo {
			if fresh, vc, hit := a.checkPassiveActivityLogs(activeEmail, lastRead, pollTime); hit && fresh != nil {
				ev.passiveAccounts = fresh
				ev.passiveVault = vc
				ev.passiveLimitHit = true
			}
		}
		select {
		case events <- ev:
		case <-workerCtx.Done():
		}
	}()
}

// checkPassiveActivityLogs runs an incremental LogScanner scan before firing an
// activity-triggered upstream API refresh. If a brand-new rate-limit/exhaustion
// record for activeEmail is already in the logs, it reconciles locally and
// avoids an unnecessary upstream Google API call.
func (a *Application) checkPassiveActivityLogs(activeEmail string, since time.Time, now time.Time) (*Accounts, map[string]bool, bool) {
	email := normalizeEmail(activeEmail)
	if a == nil || a.store == nil || a.store.scanner == nil || email == "" {
		return nil, nil, false
	}
	_, evidence, err := a.store.scanner.Scan()
	if err != nil {
		return nil, nil, false
	}
	cutoff := since
	if cutoff.IsZero() {
		cutoff = now.Add(-2 * time.Minute)
	}
	hit := false
	for _, rec := range evidence[email] {
		if rec.State != "limited" || rec.Limit == nil {
			continue
		}
		obs, err1 := parseUTC(rec.ObservedAt)
		reset, err2 := parseUTC(rec.Limit.ResetAt)
		if err1 == nil && err2 == nil && obs.After(cutoff) && reset.After(now) {
			hit = true
			break
		}
	}
	if !hit {
		return nil, nil, false
	}
	fresh, loadErr := a.store.Load(true)
	if loadErr != nil || fresh == nil {
		return nil, nil, false
	}
	return fresh, a.warmVaultCache(context.Background(), fresh), true
}

// accountNeedsPostSwitchVerify reports whether a freshly switched-to account
// should trigger a non-blocking 1-account background verification (stale,
// missing snapshot, or any reset window passed) to surface cross-machine drain.
func accountNeedsPostSwitchVerify(account Account, now time.Time) bool {
	if account == nil {
		return false
	}
	if getString(account, "token_data") == "" && getString(account, "secret_ref") == "" {
		return false
	}
	if _, ineligible := accountEligibility(account); ineligible {
		return false
	}
	age, hasSnap := quotaAge(account, now)
	if !hasSnap || age >= quotaCache-quotaDueSlack {
		return true
	}
	for _, st := range effectivePoolResetStates(account, now) {
		if st.FiveHourResetPassed || st.WeeklyResetPassed || st.Stale {
			return true
		}
	}
	return false
}

func (s *tuiState) startupRefreshNeededForMode(email string, now time.Time, mode string, staleWindow time.Duration) bool {
	if s == nil || s.accounts == nil || email == "" {
		return false
	}
	account, ok := s.accounts.ByEmail[email]
	if !ok {
		return false
	}
	if getString(account, "token_data") == "" && getString(account, "secret_ref") == "" {
		return false
	}
	if _, ineligible := accountEligibility(account); ineligible || isAccountReauthRequired(account) {
		return false
	}
	if accountBackoffUntil(account).After(now) {
		return false
	}
	age, hasSnap := quotaAge(account, now)
	if !hasSnap {
		return strings.EqualFold(email, s.active) || mode == "smart"
	}
	if strings.EqualFold(email, s.active) {
		return age >= quotaCache-quotaDueSlack
	}
	if mode == "smart" {
		return !quotaDueAtSmartMode(account, false, time.Time{}, time.Time{}, staleWindow).After(now)
	}
	return !quotaDueAtForMode(account, false, time.Time{}, time.Time{}, "safe").After(now)
}

// startupRefreshEmails selects accounts due on TUI launch. Non-safe/non-smart
// modes return nil (full stale-cache pass); safe mode refreshes only the active
// account when stale/missing; smart mode refreshes active plus uncached,
// post-reset, or stale standby accounts without disturbing fresh healthy backups.
func (s *tuiState) startupRefreshEmails(now time.Time, mode string) []string {
	if mode != "safe" && mode != "smart" {
		return nil
	}
	due := make([]string, 0, 2)
	if s == nil || s.accounts == nil {
		return due
	}
	staleWindow := candidateStaleWindow(s.settings)
	for _, email := range s.accounts.Order {
		if s.startupRefreshNeededForMode(email, now, mode, staleWindow) {
			due = append(due, email)
		}
	}
	return due
}

// dueEmails are the accounts whose quota should be read now (live mode default
// for backward compatibility with direct unit tests).
func (s *tuiState) dueEmails(now time.Time, tried map[string]time.Time, backoff func(email string) time.Time, activity bool) []string {
	return s.dueEmailsForMode(now, tried, backoff, activity, "live")
}

// dueEmailsForMode returns the accounts due for background refresh under the
// configured poll mode ("smart", "safe", "balanced", or "live"). VERIFY and
// SUSPENDED accounts are always excluded from background polling.
func (s *tuiState) dueEmailsForMode(now time.Time, tried map[string]time.Time, backoff func(email string) time.Time, activity bool, mode string) []string {
	if s.accounts == nil {
		return nil
	}
	var due []string
	for _, email := range s.accounts.Order {
		account := s.accounts.ByEmail[email]
		if getString(account, "token_data") == "" && getString(account, "secret_ref") == "" {
			continue // nothing to read with
		}
		if _, ineligible := accountEligibility(account); ineligible || isAccountReauthRequired(account) {
			continue // never poll VERIFY, SUSPENDED, or reauth_required accounts automatically
		}
		active := strings.EqualFold(email, s.active)
		if active && activity && !backoff(email).After(now) && !accountBackoffUntil(account).After(now) {
			due = append(due, email)
			continue
		}
		staleWindow := candidateStaleWindow(s.settings)
		if !quotaDueAtForModeWithStale(account, active, tried[email], backoff(email), mode, staleWindow).After(now) {
			due = append(due, email)
		}
	}
	preWarmTried := tried
	if preWarmTried == nil {
		if s.preWarmTried == nil {
			s.preWarmTried = map[string]time.Time{}
		}
		preWarmTried = s.preWarmTried
	}
	for _, email := range tier2StandbyPreWarmEmails(s.accounts, s.settings, s.active, now, backoff, preWarmTried) {
		if !containsEmailFold(due, email) {
			due = append(due, email)
		}
	}
	return due
}

// passiveLimitRefreshEmails returns the active account when a passive log
// limit hit should still schedule a rate-limited upstream quota refresh so
// stale snapshots do not remain frozen indefinitely behind repeated log hits.
func (s *tuiState) passiveLimitRefreshEmails(now time.Time, tried map[string]time.Time, backoff func(email string) time.Time, minGap time.Duration) []string {
	if s == nil || s.accounts == nil || s.active == "" {
		return nil
	}
	if minGap <= 0 {
		minGap = tuiPassiveLimitRefreshGap
	}
	for _, email := range s.accounts.Order {
		if !strings.EqualFold(email, s.active) {
			continue
		}
		account := s.accounts.ByEmail[email]
		if account == nil || (getString(account, "token_data") == "" && getString(account, "secret_ref") == "") {
			return nil
		}
		if _, ineligible := accountEligibility(account); ineligible || isAccountReauthRequired(account) {
			return nil
		}
		if backoff != nil && backoff(email).After(now) {
			return nil
		}
		if tried != nil && !tried[email].IsZero() && now.Sub(tried[email]) < minGap {
			return nil
		}
		if age, ok := quotaAge(account, now); ok && age < minGap {
			return nil
		}
		return []string{email}
	}
	return nil
}

func containsEmailFold(list []string, target string) bool {
	for _, item := range list {
		if strings.EqualFold(item, target) {
			return true
		}
	}
	return false
}

type tuiAccountProgressEvent struct {
	revision     uint64
	email        string
	account      Account
	vaultPresent *bool
	index        int
	total        int
}

func (tuiAccountProgressEvent) tuiEvent() {}

type tuiRefreshCoordinator struct {
	app             *Application
	state           *tuiState
	workerCtx       context.Context
	events          chan<- tuiEvent
	render          func()
	accountsChanged func()

	refreshing    bool
	refreshQuiet  bool
	refreshForced bool
	revision      uint64
	cancelFn      context.CancelFunc
	wg            sync.WaitGroup
}

func newTUIRefreshCoordinator(workerCtx context.Context, a *Application, state *tuiState, events chan<- tuiEvent, render, accountsChanged func()) *tuiRefreshCoordinator {
	return &tuiRefreshCoordinator{
		app:             a,
		state:           state,
		workerCtx:       workerCtx,
		events:          events,
		render:          render,
		accountsChanged: accountsChanged,
	}
}

func (r *tuiRefreshCoordinator) setWorkerContext(ctx context.Context) {
	r.workerCtx = ctx
}

func (r *tuiRefreshCoordinator) busy() bool {
	return r.refreshing
}

func (r *tuiRefreshCoordinator) wait() {
	r.wg.Wait()
}

func (r *tuiRefreshCoordinator) cancelCurrent() {
	if r.cancelFn != nil {
		r.cancelFn()
		r.cancelFn = nil
	}
}

func (r *tuiRefreshCoordinator) start(force, quiet bool) {
	_ = r.startWithOptions(nil, force, false, quiet, false)
}

func (r *tuiRefreshCoordinator) startSmart() {
	_ = r.startWithOptions(nil, false, true, false, false)
}

func (r *tuiRefreshCoordinator) startFor(emails []string, force, quiet, syncLogs bool) {
	_ = r.startWithOptions(emails, force, false, quiet, syncLogs)
}

func (r *tuiRefreshCoordinator) startWithOptions(emails []string, force, smart, quiet, syncLogs bool) bool {
	if r.refreshing {
		// A background refresh never interrupts an active run, and pressing r
		// twice (or r while force R is running) keeps the first run. Manual
		// Force Refresh (R) preempts an in-flight non-forced manual Smart Sync,
		// and any manual refresh preempts a quiet background read.
		if quiet {
			return false
		}
		if !r.refreshQuiet && (!force || r.refreshForced) {
			return false
		}
		r.cancelCurrent()
	}
	r.revision++
	revision := r.revision
	reqCtx, cancel := context.WithCancel(r.workerCtx)
	r.cancelFn = cancel
	r.refreshing = true
	r.refreshQuiet = quiet
	r.refreshForced = force && !quiet
	r.state.refreshDone, r.state.refreshTotal = 0, 0
	if !quiet {
		if force {
			r.state.message, r.state.messageType = "Refreshing quota…", "info"
		} else {
			r.state.message, r.state.messageType = "Syncing quota…", "info"
		}
		r.state.refreshing = true
		r.state.refreshStartedAt = time.Now()
		r.state.beginAnimation("refresh", 0)
		if r.render != nil {
			r.render()
		}
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer cancel()
		r.runRefreshWorker(reqCtx, revision, emails, force, smart, syncLogs)
	}()
	return true
}

func (r *tuiRefreshCoordinator) makeProgressHandler(reqCtx context.Context, revision uint64, vaultSeen map[string]bool, vaultMu *sync.Mutex) quotaProgress {
	return func(index, total int, account Account, status string) {
		if reqCtx.Err() != nil {
			return
		}
		email := normalizeEmail(getString(account, "email"))
		if email == "" {
			return
		}
		var vp *bool
		if ref := getString(account, "secret_ref"); ref != "" && getString(account, "token_data") == "" && r.app.vault != nil {
			vaultMu.Lock()
			present, known := vaultSeen[ref]
			vaultMu.Unlock()
			if !known {
				present = vaultHas(reqCtx, r.app.vault, ref)
				vaultMu.Lock()
				vaultSeen[ref] = present
				vaultMu.Unlock()
			}
			vp = &present
		}
		select {
		case r.events <- tuiAccountProgressEvent{
			revision:     revision,
			email:        email,
			account:      account,
			vaultPresent: vp,
			index:        index,
			total:        total,
		}:
		case <-reqCtx.Done():
		}
	}
}

func (r *tuiRefreshCoordinator) runRefreshWorker(reqCtx context.Context, revision uint64, emails []string, force, smart, syncLogs bool) {
	if revision == 1 && !r.app.demo {
		r.app.reconcileActiveSession(reqCtx)
	}
	if reqCtx.Err() != nil {
		return
	}
	fresh, loadErr := r.app.store.Load(!r.app.demo && syncLogs)
	errs := map[string]string{}
	probedVault := map[string]bool{}
	var probedMu sync.Mutex
	if loadErr == nil && fresh != nil && fresh.Len() > 0 && !r.app.demo && r.app.quota != nil {
		onProgress := r.makeProgressHandler(reqCtx, revision, probedVault, &probedMu)
		switch {
		case smart:
			errs = r.app.quota.RefreshSmart(reqCtx, fresh, tuiSmartManualFreshWindow, onProgress)
		case emails == nil:
			errs = r.app.quota.Refresh(reqCtx, fresh, force, onProgress)
		case len(emails) > 0:
			errs = r.app.quota.RefreshEmailsWithProgress(reqCtx, fresh, emails, onProgress)
		}
	}
	if reqCtx.Err() != nil {
		return
	}
	if loadErr != nil {
		errs["store"] = loadErr.Error()
	}
	var vaultCache map[string]bool
	if loadErr == nil && fresh != nil {
		vaultCache = r.app.warmVaultCacheWithSeed(reqCtx, fresh, probedVault)
	}
	if reqCtx.Err() != nil {
		return
	}
	select {
	case r.events <- tuiAccountsEvent{accounts: fresh, vaultCache: vaultCache, quotaErrors: errs, revision: revision}:
	case <-reqCtx.Done():
	}
}

func (r *tuiRefreshCoordinator) invalidate() {
	r.cancelCurrent()
	r.revision++
	r.refreshing = false
	r.refreshQuiet = false
	r.refreshForced = false
	r.state.refreshing = false
	r.state.refreshDone, r.state.refreshTotal = 0, 0
}

func (r *tuiRefreshCoordinator) applyProgress(ev tuiAccountProgressEvent) bool {
	if ev.revision != r.revision || !r.refreshing {
		return false
	}
	r.state.refreshDone, r.state.refreshTotal = ev.index, ev.total
	if r.state.accounts != nil && ev.email != "" && ev.account != nil {
		r.state.accounts.Set(ev.email, ev.account)
		if ev.vaultPresent != nil {
			if ref := getString(ev.account, "secret_ref"); ref != "" {
				if r.state.vaultCache == nil {
					r.state.vaultCache = map[string]bool{}
				}
				r.state.vaultCache[ref] = *ev.vaultPresent
			}
		}
	}
	return true
}

func (r *tuiRefreshCoordinator) applyDone(ev tuiAccountsEvent) bool {
	if ev.revision != r.revision {
		return false
	}
	r.cancelCurrent()
	r.refreshing = false
	r.refreshForced = false
	r.state.refreshing = false
	r.state.refreshDone, r.state.refreshTotal = 0, 0
	if r.accountsChanged != nil {
		r.accountsChanged()
	}
	r.state.setAccountsWithVaultCache(ev.accounts, ev.vaultCache)
	r.state.quotaErrors = ev.quotaErrors
	if message, kind, animate := refreshNotice(r.refreshQuiet, ev.quotaErrors); message != "" {
		r.state.message, r.state.messageType = message, kind
		if animate {
			r.state.beginAnimation(map[string]string{"success": "success", "warning": "error"}[kind], 360*time.Millisecond)
		}
	}
	r.refreshQuiet = false
	return true
}

// applyLocalHubEvent merges an async local-hub quota snapshot onto the live
// account entry without resurrecting deleted accounts, creating case-variant
// duplicates, overwriting newer snapshots, or clobbering concurrent metadata.
func applyLocalHubEvent(accounts *Accounts, email string, incoming Account) bool {
	if accounts == nil || incoming == nil || strings.TrimSpace(email) == "" {
		return false
	}
	canonical := ""
	var live Account
	for _, em := range accounts.Order {
		if strings.EqualFold(em, email) {
			canonical = em
			live = accounts.ByEmail[em]
			break
		}
	}
	if canonical == "" || live == nil {
		return false
	}
	inSnap := getMap(incoming["quota_snapshot"])
	if inSnap == nil {
		return false
	}
	inObs, inErr := parseUTC(getString(inSnap, "observed_at"))
	if curSnap := getMap(live["quota_snapshot"]); curSnap != nil {
		curObs, curErr := parseUTC(getString(curSnap, "observed_at"))
		if curErr == nil && (inErr != nil || inObs.Before(curObs)) {
			return false
		}
	}
	merged := copyAccount(live)
	merged["quota_snapshot"] = deepCopyMap(inSnap)
	delete(merged, "backoff_until")
	reconcileSnapshotLogLimits(merged)
	if shouldClearEligibility(merged, nil) {
		delete(merged, "eligibility")
	}
	clearAccountReauthRequiredOnAccount(merged)
	accounts.Set(canonical, merged)
	return true
}
