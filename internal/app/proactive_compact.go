package app

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"sync"
	"time"
)

// Proactive pre-compact: while the active account still has a little quota,
// the supervisor compacts the conversation at a turn boundary so the next
// account starts from a fresh checkpoint instead of the long raw context.
// Each account gets one submitted attempt per supervised run; user input that
// preempts before /compact is submitted does not permanently burn the attempt
// (up to a bounded preemption cap).

var (
	proactiveCompactPoll               = 2 * time.Second
	proactiveCompactCheckpointDeadline = 90 * time.Second
)

const (
	// proactiveCompactCommand is sent without arguments: arguments make agy run
	// an extra planner turn and break the prompt cache.
	proactiveCompactCommand        = "/compact"
	proactivePreCompactJitterMinMs = 500
	proactivePreCompactJitterMaxMs = 1500
	defaultProactiveMaxPreemptions = 2
)

func isProactiveCompactMode(mode string) bool {
	return strings.EqualFold(strings.TrimSpace(mode), "turn-boundary")
}

// proactivePreCompactJitter returns a short pre-/compact pacing pause
// (500ms-1500ms under default settings, bounded by any smaller configured
// range), preserving the full 3-8s A->B pacing jitter after /compact completes.
func proactivePreCompactJitter(cfg AutoSwapConfig) time.Duration {
	if cfg.PaceJitterMinMs <= 0 && cfg.PaceJitterMaxMs <= 0 {
		return 0
	}
	lo := min(max(0, cfg.PaceJitterMinMs), proactivePreCompactJitterMinMs)
	hi := min(max(lo, cfg.PaceJitterMaxMs), proactivePreCompactJitterMaxMs)
	if hi < lo {
		hi = lo
	}
	jitter := time.Duration(lo) * time.Millisecond
	if hi > lo {
		jitter += time.Duration(rand.IntN(hi-lo)) * time.Millisecond
	}
	return jitter
}

// compactCheckpointResult is the checkpoint a successful compact produced,
// handed to the relaunch that seeds the next account.
type compactCheckpointResult struct {
	Email      string
	ConvID     string
	Checkpoint transcriptCheckpoint
}

type compactPlan struct {
	email, convID, label, family string
}

type compactAttemptOutcome uint8

const (
	compactOutcomeSubmitted compactAttemptOutcome = iota
	compactOutcomePreempted
	compactOutcomeAborted
)

// proactiveQuotaPoller queries the local <20ms IDE/CLI hub quota RPC at most
// once per ActiveMinGapSeconds, falling back to stored disk quota snapshots
// whenever no matching hub is available.
type proactiveQuotaPoller struct {
	home        string
	minGap      time.Duration
	now         func() time.Time
	fetchHub    func(ctx context.Context, home, email string) (map[string]any, bool)
	fallbackPct func(email, family string) (float64, bool)

	mu         sync.Mutex
	lastEmail  string
	lastPollAt time.Time
	cachedSnap map[string]any
}

func newProactiveQuotaPoller(
	home string,
	minGap time.Duration,
	fetchHub func(ctx context.Context, home, email string) (map[string]any, bool),
	fallbackPct func(email, family string) (float64, bool),
) *proactiveQuotaPoller {
	if minGap <= 0 {
		minGap = 60 * time.Second
	}
	return &proactiveQuotaPoller{
		home:        home,
		minGap:      minGap,
		now:         time.Now,
		fetchHub:    fetchHub,
		fallbackPct: fallbackPct,
	}
}

func (q *proactiveQuotaPoller) remainingPct(ctx context.Context, email, family string) (float64, bool) {
	email = normalizeEmail(email)
	family = strings.ToLower(strings.TrimSpace(family))
	if q == nil || email == "" || family == "" {
		return 0, false
	}
	nowFn := q.now
	if nowFn == nil {
		nowFn = time.Now
	}

	var snap map[string]any
	needPoll := false

	q.mu.Lock()
	if !strings.EqualFold(q.lastEmail, email) {
		q.lastEmail = email
		q.lastPollAt = time.Time{}
		q.cachedSnap = nil
	}
	now := nowFn()
	if q.fetchHub != nil && (q.lastPollAt.IsZero() || now.Sub(q.lastPollAt) >= q.minGap) {
		needPoll = true
	} else {
		snap = q.cachedSnap
	}
	q.mu.Unlock()

	if needPoll {
		if ctx == nil {
			ctx = context.Background()
		}
		pollCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		liveSnap, ok := q.fetchHub(pollCtx, q.home, email)
		cancel()

		q.mu.Lock()
		q.lastEmail = email
		q.lastPollAt = nowFn()
		if ok && liveSnap != nil {
			q.cachedSnap = liveSnap
			snap = liveSnap
		} else {
			q.cachedSnap = nil
			snap = nil
		}
		q.mu.Unlock()
	}

	if snap != nil {
		if pct, known := accountFamilyRemainingPct(Account{"email": email, "quota_snapshot": snap}, family); known {
			return pct, true
		}
	}
	if q.fallbackPct != nil {
		return q.fallbackPct(email, family)
	}
	return 0, false
}

// proactiveCompactor watches PTY sessions for the pre-compact moment. One
// instance lives for the whole supervised run, so its ledger survives
// relaunches.
type proactiveCompactor struct {
	cfg                AutoSwapConfig
	poll               time.Duration
	checkpointDeadline time.Duration
	timing             injectTiming
	maxPreemptions     int

	quotaPct        func(email, family string) (float64, bool)
	quotaPoller     *proactiveQuotaPoller
	contextSize     func(convID string) (int, bool)
	swapPossible    func(email string, need autoSwapNeed) bool
	verifySwapReady func(ctx context.Context, email string, need autoSwapNeed) bool
	convID          func(sess *monitorSession) string
	convOwner       func(convID string) string
	checkpoints     func(convID string) ([]transcriptCheckpoint, error)
	paceSleep       func(context.Context, time.Duration)

	mu          sync.Mutex
	attempted   map[string]bool
	preemptions map[string]int
	last        *compactCheckpointResult
	screen      *screenTracker
}

// cachedStoreQuotaReader gates Store.Load(false) on a MultiFileWatch over
// accounts.json and quota-cache.json so 2s polling skips file locking and JSON
// decoding whenever neither file changed on disk.
type cachedStoreQuotaReader struct {
	mu       sync.Mutex
	store    *Store
	watch    *MultiFileWatch
	accounts *Accounts
	loaded   bool
	loads    int
}

func newCachedStoreQuotaReader(store *Store) *cachedStoreQuotaReader {
	var watch *MultiFileWatch
	if store != nil {
		watch = NewMultiFileWatch(store.paths.Accounts, store.QuotaCachePath())
	}
	return &cachedStoreQuotaReader{store: store, watch: watch}
}

func (r *cachedStoreQuotaReader) loadAccounts() (*Accounts, error) {
	if r == nil || r.store == nil {
		return nil, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.loaded {
		if r.watch != nil {
			r.watch.Changed()
		}
		accs, err := r.store.Load(false)
		if err != nil {
			return nil, err
		}
		r.accounts = accs
		r.loaded = true
		r.loads++
		return r.accounts, nil
	}
	if r.watch == nil || r.watch.Changed() {
		accs, err := r.store.Load(false)
		if err != nil {
			return nil, err
		}
		r.accounts = accs
		r.loads++
	}
	return r.accounts, nil
}

func (r *cachedStoreQuotaReader) familyRemainingPct(email, family string) (float64, bool) {
	accounts, err := r.loadAccounts()
	if err != nil || accounts == nil {
		return 0, false
	}
	acc, ok := accounts.Get(email)
	if !ok {
		return 0, false
	}
	return accountFamilyRemainingPct(acc, family)
}

func (a *Application) newProactiveCompactor(s *runNowSession) *proactiveCompactor {
	if s == nil || !isProactiveCompactMode(s.settings.AutoSwap.Mode) {
		return nil
	}
	home, cwd, cfg, profile := a.paths.Home, s.cwd, s.settings.AutoSwap, s.opts.Profile
	runArgs := append([]string(nil), s.opts.RunArgs...)
	minGap := time.Duration(s.settings.Quota.ActiveMinGapSeconds) * time.Second
	quotaReader := newCachedStoreQuotaReader(a.store)
	tokenReader := newTranscriptTokenReader()
	return &proactiveCompactor{
		cfg:                cfg,
		poll:               proactiveCompactPoll,
		checkpointDeadline: proactiveCompactCheckpointDeadline,
		timing:             defaultInjectTiming(cfg),
		maxPreemptions:     defaultProactiveMaxPreemptions,
		quotaPoller:        newProactiveQuotaPoller(home, minGap, fetchLocalHubQuota, quotaReader.familyRemainingPct),
		contextSize:        func(convID string) (int, bool) { return tokenReader.ReadForConversation(home, convID) },
		swapPossible: func(email string, need autoSwapNeed) bool {
			return a.proactiveSwapPossible(email, profile, need, autoSwapNow())
		},
		verifySwapReady: func(ctx context.Context, email string, need autoSwapNeed) bool {
			settings, err := a.loadSettings()
			if err != nil {
				return false
			}
			if profile != "" || need.Family != "" || need.Model != "" {
				return a.ensureProactiveSwapReadyFor(ctx, nil, settings, email, profile, need, autoSwapNow())
			}
			return a.ensureProactiveSwapReady(ctx, nil, settings, email, autoSwapNow())
		},
		convID: func(sess *monitorSession) string {
			args := runArgs
			if sess != nil && len(sess.args) > 0 {
				args = sess.args
			}
			logPath := ""
			if sess != nil {
				logPath = sess.logPath
			}
			return sessionConversationID(logPath, args, home, cwd)
		},
		convOwner:   a.conversationOwner,
		checkpoints: func(convID string) ([]transcriptCheckpoint, error) { return readTranscriptCheckpoints(home, convID) },
		paceSleep:   autoSwapPaceSleep,
		attempted:   map[string]bool{},
		preemptions: map[string]int{},
	}
}

// storedFamilyRemainingPct reads the account's last stored quota snapshot.
func (a *Application) storedFamilyRemainingPct(email, family string) (float64, bool) {
	accounts, err := a.store.Load(false)
	if err != nil || accounts == nil {
		return 0, false
	}
	acc, ok := accounts.Get(email)
	if !ok {
		return 0, false
	}
	return accountFamilyRemainingPct(acc, family)
}

func (p *proactiveCompactor) currentQuotaPct(ctx context.Context, email, family string) (float64, bool) {
	if p.quotaPct != nil {
		return p.quotaPct(email, family)
	}
	if p.quotaPoller != nil {
		return p.quotaPoller.remainingPct(ctx, email, family)
	}
	return 0, false
}

// monitor returns the Monitor hook for managedLaunch, or nil when there is no
// compactor.
func (p *proactiveCompactor) monitor() func(context.Context, <-chan struct{}, *monitorSession) {
	if p == nil {
		return nil
	}
	return p.run
}

// run polls until the session is eligible, makes its attempt, and returns once
// /compact has been submitted (or preemption cap / stop / ctx cancellation is
// reached). User preemptions before submit allow retrying on a later idle turn.
func (p *proactiveCompactor) run(ctx context.Context, stop <-chan struct{}, sess *monitorSession) {
	if sess == nil || sess.bridge == nil {
		return
	}
	p.setScreen(sess.bridge.screen)
	if !isProactiveCompactMode(p.cfg.Mode) {
		return
	}
	ticker := time.NewTicker(p.poll)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if plan, ok := p.eligibleWithContext(ctx, sess); ok {
			outcome := p.attemptOutcome(ctx, stop, sess, plan)
			if outcome == compactOutcomePreempted && !p.wasAttempted(plan.email) {
				continue
			}
			return
		}
	}
}

// eligible checks the cheap local conditions first and the store and
// transcript reads last.
func (p *proactiveCompactor) eligible(sess *monitorSession) (compactPlan, bool) {
	return p.eligibleWithContext(context.Background(), sess)
}

func (p *proactiveCompactor) eligibleWithContext(ctx context.Context, sess *monitorSession) (compactPlan, bool) {
	if !isProactiveCompactMode(p.cfg.Mode) {
		return compactPlan{}, false
	}
	email := strings.ToLower(strings.TrimSpace(sess.email))
	if email == "" || p.wasAttempted(email) || !sess.bridge.readyToType(p.timing.Idle) {
		return compactPlan{}, false
	}
	label, family := sess.model.get()
	if family == "" {
		return compactPlan{}, false
	}
	if pct, known := p.currentQuotaPct(ctx, email, family); !known || pct > float64(p.cfg.PreCompactPct) {
		return compactPlan{}, false
	}
	convID := p.convID(sess)
	if convID == "" {
		return compactPlan{}, false
	}
	if p.convOwner != nil {
		if owner := strings.TrimSpace(p.convOwner(convID)); owner != "" && !strings.EqualFold(owner, email) {
			return compactPlan{}, false
		}
	}
	if tokens, ok := p.contextSize(convID); !ok || tokens < p.cfg.PreCompactMinContextTokens {
		return compactPlan{}, false
	}
	if !p.swapPossible(email, autoSwapNeed{Family: family, Model: label}) {
		return compactPlan{}, false
	}
	return compactPlan{email: email, convID: convID, label: label, family: family}, true
}

// attemptOutcome sends /compact once, confirms agy received it, waits for a
// new checkpoint, and asks for the swap. Preemptions before /compact is
// submitted do not burn the account's attempt until the preemption retry cap.
func (p *proactiveCompactor) attemptOutcome(ctx context.Context, stop <-chan struct{}, sess *monitorSession, plan compactPlan) compactAttemptOutcome {
	if p.verifySwapReady != nil && !p.verifySwapReady(ctx, plan.email, autoSwapNeed{Family: plan.family, Model: plan.label}) {
		p.markAttempted(plan.email)
		return compactOutcomeSubmitted
	}
	sleepPace := p.paceSleep
	if sleepPace == nil {
		sleepPace = autoSwapPaceSleep
	}
	sleepStart := time.Now().UnixNano()
	sleepPace(ctx, proactivePreCompactJitter(p.cfg))
	if ctx.Err() != nil {
		return compactOutcomeAborted
	}
	select {
	case <-stop:
		return compactOutcomeAborted
	default:
	}
	if sess.bridge.input.touchedSince(sleepStart) || !sess.bridge.readyToType(p.timing.Idle) {
		p.recordPreemption(plan.email)
		return compactOutcomePreempted
	}
	baseline := 0
	if cps, err := p.checkpoints(plan.convID); err == nil {
		baseline = len(cps)
	}
	offset := logFileSize(sess.logPath)
	sentAt := time.Now()
	if err := sess.bridge.inject(ctx, proactiveCompactCommand, p.timing); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return compactOutcomeAborted
		}
		if errors.Is(err, errInjectInterrupted) || errors.Is(err, errInjectRaced) || errors.Is(err, errInjectNotReady) {
			p.recordPreemption(plan.email)
			return compactOutcomePreempted
		}
		p.markAttempted(plan.email)
		return compactOutcomeSubmitted
	}

	// /compact has been submitted; mark attempted now so this account is never
	// compacted more than once per supervised run.
	p.markAttempted(plan.email)

	if sess.logPath != "" {
		if err := confirmInjectedCommandInLog(ctx, sess.logPath, offset, proactiveCompactCommand, p.timing.Deadline); err != nil {
			return compactOutcomeSubmitted
		}
	}
	cp, ok := p.awaitCheckpoint(ctx, stop, plan.convID, baseline, sentAt)
	if !ok {
		return compactOutcomeSubmitted
	}
	p.recordCheckpoint(compactCheckpointResult{Email: plan.email, ConvID: plan.convID, Checkpoint: cp})
	info := agyErrorInfo{Class: agyErrClassProactive, Action: agyErrorActions[agyErrClassProactive], Family: plan.family}
	_ = sess.requestSwap(info, plan.label, plan.family)
	return compactOutcomeSubmitted
}

func (p *proactiveCompactor) awaitCheckpoint(ctx context.Context, stop <-chan struct{}, convID string, baseline int, sentAt time.Time) (transcriptCheckpoint, bool) {
	deadline := time.NewTimer(p.checkpointDeadline)
	defer deadline.Stop()
	ticker := time.NewTicker(min(p.poll, 500*time.Millisecond))
	defer ticker.Stop()
	for {
		if cps, err := p.checkpoints(convID); err == nil {
			if cp, ok := newCheckpointSince(cps, baseline, sentAt); ok {
				return cp, true
			}
		}
		select {
		case <-stop:
			return transcriptCheckpoint{}, false
		case <-ctx.Done():
			return transcriptCheckpoint{}, false
		case <-deadline.C:
			return transcriptCheckpoint{}, false
		case <-ticker.C:
		}
	}
}

func (p *proactiveCompactor) wasAttempted(email string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempted[email]
}

func (p *proactiveCompactor) markAttempted(email string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.attempted == nil {
		p.attempted = map[string]bool{}
	}
	p.attempted[email] = true
}

func (p *proactiveCompactor) recordPreemption(email string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.preemptions == nil {
		p.preemptions = map[string]int{}
	}
	p.preemptions[email]++
	limit := p.maxPreemptions
	if limit <= 0 {
		limit = defaultProactiveMaxPreemptions
	}
	if p.preemptions[email] > limit {
		if p.attempted == nil {
			p.attempted = map[string]bool{}
		}
		p.attempted[email] = true
	}
}

func (p *proactiveCompactor) recordCheckpoint(res compactCheckpointResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last = &res
}

func (p *proactiveCompactor) setScreen(s *screenTracker) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.screen = s
}

func (p *proactiveCompactor) lastScreenResetIn() time.Duration {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	s := p.screen
	p.mu.Unlock()
	return s.lastResetIn()
}

// takeCheckpoint hands over the checkpoint the last compact on email
// produced. It returns it once.
func (p *proactiveCompactor) takeCheckpoint(email string) (compactCheckpointResult, bool) {
	if p == nil {
		return compactCheckpointResult{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last == nil || !strings.EqualFold(p.last.Email, strings.TrimSpace(email)) {
		return compactCheckpointResult{}, false
	}
	res := *p.last
	p.last = nil
	return res, true
}
