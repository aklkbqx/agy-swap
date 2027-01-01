package app

import (
	"context"
	"errors"
	"fmt"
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
	proactiveSwarmDrainPrompt      = "Context budget is nearly exhausted and this session is preparing to checkpoint. Do not spawn new workers; wait for or summarize in-flight worker tasks on the board, and do not kill workers whose branches or edits are not landed."
	proactivePreCompactJitterMinMs = 500
	proactivePreCompactJitterMaxMs = 1500
	defaultProactiveMaxPreemptions = 2
	proactiveVerifyBackoffFloor    = 2 * time.Minute
	proactiveVerifyBackoffMax      = 5 * time.Minute
)

// SwarmActivitySnapshot summarizes live swarm and subagent activity so
// proactive compaction can coordinate clean worker drains before swapping.
type SwarmActivitySnapshot struct {
	ActiveWorkers   int
	ActiveSubagents int
	PausedWorkers   int
	HasSwarm        bool
}

// proactiveVerifyBackoffDelay returns a randomized 2m–5m local backoff after a
// transient verifySwapReady == false so the compactor stays alive without
// hammering Google or burning the attempt.
func proactiveVerifyBackoffDelay() time.Duration {
	span := proactiveVerifyBackoffMax - proactiveVerifyBackoffFloor
	if span <= 0 {
		return proactiveVerifyBackoffFloor
	}
	return proactiveVerifyBackoffFloor + time.Duration(rand.IntN(int(span/time.Second)+1))*time.Second
}

func compactAttemptKey(email string, attemptIdx int) string {
	return fmt.Sprintf("%s#%d", normalizeEmail(email), max(0, attemptIdx))
}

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
	attemptIdx                   int
	swarmSnap                    SwarmActivitySnapshot
	skipCompact                  bool
	origSkipCompact              bool
	sameAccountPrompt            bool
}

type compactAttemptOutcome uint8

const (
	compactOutcomeSubmitted compactAttemptOutcome = iota
	compactOutcomePreempted
	compactOutcomeAborted
	compactOutcomeBackoff
)

type compactWaitStatus uint8

const (
	compactWaitTimedOut compactWaitStatus = iota
	compactWaitFound
	compactWaitQuotaError
	compactWaitAborted
)

// proactiveQuotaPoller queries the local <20ms IDE/CLI hub quota RPC at most
// once per ActiveMinGapSeconds, falling back to stored disk quota snapshots
// whenever no matching hub is available.
type proactiveQuotaPoller struct {
	home         string
	minGap       time.Duration
	now          func() time.Time
	fetchHub     func(ctx context.Context, home, email string) (map[string]any, bool)
	storeAccount func(email string) (Account, bool)
	fallbackPct  func(email, family string) (float64, bool)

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

func (q *proactiveQuotaPoller) fetchSnapshot(ctx context.Context, email string) (map[string]any, bool) {
	email = normalizeEmail(email)
	if q == nil || email == "" {
		return nil, false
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
	return snap, snap != nil
}

func (q *proactiveQuotaPoller) snapshot(ctx context.Context, email string) (map[string]any, bool) {
	snap, ok := q.fetchSnapshot(ctx, email)
	if ok && q.storeAccount != nil {
		if acc, found := q.storeAccount(email); found {
			return checkedHubSnapshot(acc, snap)
		}
	}
	return snap, ok
}

func (q *proactiveQuotaPoller) remainingPct(ctx context.Context, email, family string) (float64, bool) {
	email = normalizeEmail(email)
	family = strings.ToLower(strings.TrimSpace(family))
	if q == nil || email == "" || family == "" {
		return 0, false
	}
	if snap, ok := q.snapshot(ctx, email); ok {
		nowFn := q.now
		if nowFn == nil {
			nowFn = autoSwapNow
		}
		if pct, known := snapshotFamilyRemainingPctAt(Account{"email": email, "quota_snapshot": snap}, family, nowFn()); known {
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

	// Swarm drain interface ready for Wave 2/3 three-stage drain wiring.
	SwarmActivityFunc  func() SwarmActivitySnapshot
	SwarmDrainDeadline time.Duration
	swarmProbe         *swarmActivityProbe
	onSwarmDrain       func(email, stage string, snap SwarmActivitySnapshot)
	onCompactDone      func(email string)

	quotaPct              func(email, family string) (float64, bool)
	quotaPoller           *proactiveQuotaPoller
	contextSize           func(convID string) (int, bool)
	swapPossible          func(email string, need autoSwapNeed) bool
	sameAccountPossible   func(ctx context.Context, email string, need autoSwapNeed) bool
	verifySameAccount     func(ctx context.Context, email string, need autoSwapNeed) bool
	verifySwapReady       func(ctx context.Context, email string, need autoSwapNeed) bool
	reverifyBeforeSwap    func(ctx context.Context, email string, need autoSwapNeed) bool
	poolWatch             *MultiFileWatch
	manualCompactCooldown time.Duration
	convID                func(sess *monitorSession) string
	convOwner             func(convID string) string
	checkpoints           func(convID string) ([]transcriptCheckpoint, error)
	paceSleep             func(context.Context, time.Duration)
	now                   func() time.Time
	verifyBackoffFn       func() time.Duration

	mu                sync.Mutex
	currentAttempt    int
	attempted         map[string]bool
	swarmDrained      map[string]bool
	preemptions       map[string]int
	lastAttemptAt     map[string]time.Time
	turnsSinceAttempt map[string]int
	verifyBackoff     map[string]time.Time
	// compactDeferred marks an attempt that skipped /compact only to ask
	// about a same-account model switch first.
	compactDeferred map[string]bool
	// compactBeforeSwap marks an account whose user chose to swap at that
	// prompt: the next attempt compacts without asking again.
	compactBeforeSwap      map[string]bool
	injectingCompact       bool
	manualCompactInFlight  bool
	manualCompactStartedAt time.Time
	lastManualCompactAt    time.Time
	manualCompactBaseline  int
	manualCompactConvID    string
	manualLogPath          string
	manualLogOffset        int64
	manualLogPartial       string
	lastInputCompactAt     int64
	last                   *compactCheckpointResult
	screen                 *screenTracker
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
	return snapshotFamilyRemainingPctAt(acc, family, autoSwapNow())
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
	drainSec := cfg.SwarmDrainDeadlineSeconds
	if drainSec <= 0 {
		drainSec = defaultSwarmDrainDeadline
	}
	var tracker *swarmWorkerQuotaTracker
	if s.swarmTracker != nil {
		tracker = s.swarmTracker
	}
	probe := newSwarmActivityProbe(home, tracker)
	verifyFn := func(ctx context.Context, email string, need autoSwapNeed) bool {
		settings, err := a.loadSettings()
		if err != nil {
			return false
		}
		if profile != "" || need.Family != "" || need.ActiveModelFamily != "" || need.Model != "" {
			return a.ensureProactiveSwapReadyFor(ctx, nil, settings, email, profile, need, autoSwapNow())
		}
		return a.ensureProactiveSwapReady(ctx, nil, settings, email, autoSwapNow())
	}
	var watchPaths []string
	// The quota cache and accounts files are left out: every status line render
	// and quota refresh rewrites them, which would cancel the backoff at once.
	// Changes that make an account usable again touch the pool wake file.
	for _, pth := range []string{a.paths.Settings, a.paths.PoolWakePath()} {
		if strings.TrimSpace(pth) != "" {
			watchPaths = append(watchPaths, pth)
		}
	}
	var poolWatch *MultiFileWatch
	if len(watchPaths) > 0 {
		poolWatch = NewMultiFileWatch(watchPaths...)
		poolWatch.Changed() // prime baseline fingerprints
	}
	quotaPoller := newProactiveQuotaPoller(home, minGap, fetchLocalHubQuota, quotaReader.familyRemainingPct)
	quotaPoller.storeAccount = func(email string) (Account, bool) {
		accs, err := quotaReader.loadAccounts()
		if err != nil || accs == nil {
			return nil, false
		}
		return accs.Get(email)
	}
	lockedFamily := strings.TrimSpace(s.opts.Family) != ""
	interactiveTTY := s.interactiveTTY
	return &proactiveCompactor{
		cfg:                cfg,
		poll:               proactiveCompactPoll,
		checkpointDeadline: proactiveCompactCheckpointDeadline,
		timing:             defaultInjectTiming(cfg),
		maxPreemptions:     defaultProactiveMaxPreemptions,
		SwarmDrainDeadline: time.Duration(drainSec) * time.Second,
		swarmProbe:         probe,
		onSwarmDrain: func(email, stage string, snap SwarmActivitySnapshot) {
			a.traceJournal("proactive", "swarm_drain", email, "", stage, 0, 0, map[string]any{
				"active_workers":   snap.ActiveWorkers,
				"active_subagents": snap.ActiveSubagents,
				"paused_workers":   snap.PausedWorkers,
				"has_swarm":        snap.HasSwarm,
			})
			_ = a.AppendEnduranceEvent(EnduranceEventSwarmDrain, email, map[string]any{
				"stage":            stage,
				"active_workers":   snap.ActiveWorkers,
				"active_subagents": snap.ActiveSubagents,
				"paused_workers":   snap.PausedWorkers,
				"has_swarm":        snap.HasSwarm,
			})
		},
		onCompactDone: func(email string) {
			a.traceJournal("proactive", "compact_done", email, "", cfg.Mode, 0, 0, nil)
			_ = a.AppendEnduranceEvent(EnduranceEventProactiveCompact, email, map[string]any{
				"mode": cfg.Mode,
			})
		},
		quotaPoller: quotaPoller,
		contextSize: func(convID string) (int, bool) { return tokenReader.ReadForConversation(home, convID) },
		swapPossible: func(email string, need autoSwapNeed) bool {
			return a.proactiveSwapPossible(email, profile, need, autoSwapNow())
		},
		sameAccountPossible: func(ctx context.Context, email string, need autoSwapNeed) bool {
			settings, err := a.loadSettings()
			if err != nil {
				return false
			}
			need.LockedFamily = lockedFamily
			liveSnap, _ := quotaPoller.snapshot(ctx, email)
			return a.sameAccountDryRunPossible(ctx, settings, email, need, interactiveTTY, liveSnap, autoSwapNow())
		},
		verifySameAccount: func(ctx context.Context, email string, need autoSwapNeed) bool {
			settings, err := a.loadSettings()
			if err != nil {
				return false
			}
			need.LockedFamily = lockedFamily
			liveSnap, _ := quotaPoller.snapshot(ctx, email)
			if !a.sameAccountCrossPoolFeasible(ctx, settings, nil, email, need, interactiveTTY, liveSnap, autoSwapNow()) {
				return false
			}
			accs, err := a.store.Load(false)
			return err == nil && a.sameAccountOwnsDisk(ctx, accs, email)
		},
		verifySwapReady:    verifyFn,
		reverifyBeforeSwap: verifyFn,
		poolWatch:          poolWatch,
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
		convOwner:         a.conversationOwner,
		checkpoints:       func(convID string) ([]transcriptCheckpoint, error) { return readTranscriptCheckpoints(home, convID) },
		paceSleep:         autoSwapPaceSleep,
		attempted:         map[string]bool{},
		swarmDrained:      map[string]bool{},
		preemptions:       map[string]int{},
		lastAttemptAt:     map[string]time.Time{},
		turnsSinceAttempt: map[string]int{},
		verifyBackoff:     map[string]time.Time{},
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
	return snapshotFamilyRemainingPctAt(acc, family, autoSwapNow())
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
	if !isProactiveCompactMode(p.currentConfig().Mode) {
		return
	}
	p.primeManualLogCursor(sess.logPath)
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
		p.refreshPoolWatch()
		p.observeManualCompact(sess)
		if plan, ok := p.eligibleWithContext(ctx, sess); ok {
			outcome := p.attemptOutcome(ctx, stop, sess, plan)
			if outcome == compactOutcomePreempted && !p.wasAttemptedFor(plan.email, plan.attemptIdx) {
				continue
			}
			if outcome == compactOutcomeBackoff {
				continue
			}
			if !p.wasAttemptedFor(plan.email, plan.attemptIdx) && p.inVerifyBackoff(plan.email, p.nowUTC()) {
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
	cfg := p.currentConfig()
	if !isProactiveCompactMode(cfg.Mode) || cfg.SwitchOutPct <= 0 {
		return compactPlan{}, false
	}
	p.refreshPoolWatch()
	p.observeManualCompact(sess)
	email := normalizeEmail(sess.email)
	now := p.nowUTC()
	attemptIdx := p.currentAttemptIdx()
	if email == "" || p.isBlockedForAttempt(email, attemptIdx, now) || p.inVerifyBackoff(email, now) || !sess.bridge.readyToType(p.timing.Idle) {
		return compactPlan{}, false
	}
	label, family := sess.model.get()
	if family == "" {
		return compactPlan{}, false
	}
	pct, known := p.currentQuotaPct(ctx, email, family)
	if !known {
		return compactPlan{}, false
	}
	maxPossibleThreshold := max(cfg.PreCompactPct, max(maxSwarmDrainThresholdPct, cfg.SwitchOutPct))
	if pct > float64(maxPossibleThreshold) {
		return compactPlan{}, false
	}
	need := autoSwapNeed{Family: family, ActiveModelFamily: family, Model: label, Class: string(agyErrClassProactive)}
	sameAccountReady := !p.compactBeforeSwapArmed(email) && p.sameAccountPossible != nil && p.sameAccountPossible(ctx, email, need)
	convID := p.convID(sess)
	if convID == "" && !(sameAccountReady && ((cfg.SwitchOutPct > 0 && pct <= float64(cfg.SwitchOutPct)) || pct <= 0)) {
		return compactPlan{}, false
	}
	if convID != "" && p.isManualCompactBlocking(convID, now) {
		return compactPlan{}, false
	}
	var snap SwarmActivitySnapshot
	if convID != "" {
		snap = p.swarmActivityFor(convID)
	}
	threshold := max(computeSwarmDrainThresholdPct(cfg.PreCompactPct, snap), cfg.SwitchOutPct)
	if pct > float64(threshold) {
		return compactPlan{}, false
	}
	if convID != "" && p.convOwner != nil {
		if owner := strings.TrimSpace(p.convOwner(convID)); owner != "" && !strings.EqualFold(owner, email) {
			return compactPlan{}, false
		}
	}
	swarmInFlight := hasSwarmDrainWork(snap)
	switchOutReached := cfg.SwitchOutPct > 0 && pct <= float64(cfg.SwitchOutPct)
	skipCompact := false
	switch {
	case switchOutReached && pct <= 0:
		skipCompact = true
	case !swarmInFlight:
		if tokens, ok := p.contextSize(convID); !ok || tokens < cfg.PreCompactMinContextTokens {
			if !switchOutReached {
				return compactPlan{}, false
			}
			skipCompact = true
		} else if pct <= 0 {
			skipCompact = true
		}
	case pct <= 0:
		skipCompact = true
	}
	backupReady := p.swapPossible != nil && p.swapPossible(email, need)
	if !backupReady && !sameAccountReady {
		return compactPlan{}, false
	}
	origSkipCompact := skipCompact
	if sameAccountReady {
		skipCompact = true
	}
	return compactPlan{
		email:             email,
		convID:            convID,
		label:             label,
		family:            family,
		attemptIdx:        attemptIdx,
		swarmSnap:         snap,
		skipCompact:       skipCompact,
		origSkipCompact:   origSkipCompact,
		sameAccountPrompt: sameAccountReady,
	}, true
}

// attemptOutcome sends /compact once, confirms agy received it, waits for a
// new checkpoint, and asks for the swap. Preemptions before /compact is
// submitted do not burn the account's attempt until the preemption retry cap;
// transient verifySwapReady == false applies a 2m–5m local backoff instead of
// burning the attempt or terminating the monitor.
func (p *proactiveCompactor) attemptOutcome(ctx context.Context, stop <-chan struct{}, sess *monitorSession, plan compactPlan) compactAttemptOutcome {
	p.observeManualCompact(sess)
	if p.isManualCompactBlocking(plan.convID, p.nowUTC()) {
		return compactOutcomePreempted
	}
	need := autoSwapNeed{Family: plan.family, ActiveModelFamily: plan.family, Model: plan.label, Class: string(agyErrClassProactive)}
	sameReady := plan.sameAccountPrompt && p.verifySameAccount != nil && p.verifySameAccount(ctx, plan.email, need)
	if !sameReady {
		if p.verifySwapReady != nil && !p.verifySwapReady(ctx, plan.email, need) {
			p.setVerifyBackoff(plan.email, p.nowUTC())
			return compactOutcomeBackoff
		}
		if plan.sameAccountPrompt {
			plan.skipCompact = plan.origSkipCompact
		}
	}
	p.clearVerifyBackoff(plan.email)
	sleepPace := p.paceSleep
	if sleepPace == nil {
		sleepPace = autoSwapPaceSleep
	}
	sleepStart := time.Now().UnixNano()
	sleepPace(ctx, proactivePreCompactJitter(p.currentConfig()))
	if ctx.Err() != nil {
		return compactOutcomeAborted
	}
	select {
	case <-stop:
		return compactOutcomeAborted
	default:
	}
	p.observeManualCompact(sess)
	if p.isManualCompactBlocking(plan.convID, p.nowUTC()) {
		return compactOutcomePreempted
	}
	if sess.bridge.input.touchedSince(sleepStart) || !sess.bridge.readyToType(p.timing.Idle) {
		p.recordPreemptionFor(plan.email, plan.attemptIdx)
		return compactOutcomePreempted
	}
	if plan.skipCompact {
		if !p.canStillSwapBeforeDrain(ctx, plan) {
			p.setVerifyBackoff(plan.email, p.nowUTC())
			return compactOutcomeBackoff
		}
		info := agyErrorInfo{Class: agyErrClassProactive, Action: agyErrorActions[agyErrClassProactive], Family: plan.family, ActiveModelFamily: plan.family}
		p.setCompactDeferred(plan.email, plan.sameAccountPrompt && !plan.origSkipCompact)
		if !sess.requestSwap(info, plan.label, plan.family) {
			p.setCompactDeferred(plan.email, false)
			p.setVerifyBackoff(plan.email, p.nowUTC())
			return compactOutcomeBackoff
		}
		p.markAttemptedFor(plan.email, plan.attemptIdx)
		return compactOutcomeSubmitted
	}
	// Stage 1 & Stage 2: when swarm workers or subagents are active or paused,
	// send a drain prompt and await quiescence (up to SwarmDrainDeadline) once
	// per (email, attemptIdx) before injecting /compact in Stage 3.
	if hasSwarmDrainWork(plan.swarmSnap) &&
		!p.wasSwarmDrainedFor(plan.email, plan.attemptIdx) {
		if outcome, ok := p.runSwarmDrainStages(ctx, stop, sess, plan); !ok {
			return outcome
		}
	}
	p.observeManualCompact(sess)
	if p.isManualCompactBlocking(plan.convID, p.nowUTC()) {
		return compactOutcomePreempted
	}
	p.setCompactDeferred(plan.email, false)
	baseline := 0
	if cps, err := p.checkpoints(plan.convID); err == nil {
		baseline = len(cps)
	}
	offset := logFileSize(sess.logPath)
	sentAt := time.Now()
	sentAtNano := sentAt.UnixNano()
	p.setInjectingCompact(true)
	err := sess.bridge.inject(ctx, proactiveCompactCommand, p.timing)
	if err != nil {
		p.setInjectingCompact(false)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return compactOutcomeAborted
		}
		if errors.Is(err, errInjectInterrupted) || errors.Is(err, errInjectRaced) || errors.Is(err, errInjectNotReady) {
			p.observeManualCompact(sess)
			p.recordPreemptionFor(plan.email, plan.attemptIdx)
			return compactOutcomePreempted
		}
		p.markAttemptedFor(plan.email, plan.attemptIdx)
		return compactOutcomeSubmitted
	}
	if sess.bridge.input.manualCompactSince(sentAtNano) {
		p.setInjectingCompact(false)
		p.NoteManualCompact(plan.convID, p.nowUTC())
		return compactOutcomePreempted
	}

	if sess.logPath != "" {
		confirmErr := confirmInjectedCommandInLog(ctx, sess.logPath, offset, proactiveCompactCommand, p.timing.Deadline)
		p.advanceManualLogOffset(sess.logPath, logFileSize(sess.logPath))
		p.setInjectingCompact(false)
		if confirmErr != nil {
			if errors.Is(confirmErr, context.Canceled) || errors.Is(confirmErr, context.DeadlineExceeded) {
				return compactOutcomeAborted
			}
			// /compact was not confirmed in the session log; back off locally
			// without permanently burning this account's compact attempt.
			p.setVerifyBackoff(plan.email, p.nowUTC())
			return compactOutcomeBackoff
		}
		if sess.bridge.input.manualCompactSince(sentAtNano) {
			p.NoteManualCompact(plan.convID, p.nowUTC())
			return compactOutcomePreempted
		}
	} else {
		p.setInjectingCompact(false)
	}
	cp, waitStatus := p.awaitCheckpointWithLog(ctx, stop, plan.convID, baseline, sentAt, sess.logPath, offset)
	switch waitStatus {
	case compactWaitFound:
		// Checkpoint produced; re-verify swap feasibility before draining child.
	case compactWaitQuotaError:
		// /compact itself failed with 429/quota exhaustion; back off without
		// permanently burning the attempt so reactive/later recovery paths stay open.
		p.setVerifyBackoff(plan.email, p.nowUTC())
		return compactOutcomeBackoff
	case compactWaitAborted:
		return compactOutcomeAborted
	default:
		// Timed out without a 429; mark this attempt slot tried so we do not
		// spam /compact in a tight loop on the same child launch.
		p.markAttemptedFor(plan.email, plan.attemptIdx)
		return compactOutcomeSubmitted
	}
	if !p.canStillSwapBeforeDrain(ctx, plan) {
		p.setVerifyBackoff(plan.email, p.nowUTC())
		return compactOutcomeBackoff
	}
	p.recordCheckpoint(compactCheckpointResult{Email: plan.email, ConvID: plan.convID, Checkpoint: cp})
	info := agyErrorInfo{Class: agyErrClassProactive, Action: agyErrorActions[agyErrClassProactive], Family: plan.family, ActiveModelFamily: plan.family}
	if !sess.requestSwap(info, plan.label, plan.family) {
		_, _ = p.takeCheckpoint(plan.email)
		p.setVerifyBackoff(plan.email, p.nowUTC())
		return compactOutcomeBackoff
	}
	p.markAttemptedFor(plan.email, plan.attemptIdx)
	if p.onCompactDone != nil {
		p.onCompactDone(plan.email)
	}
	return compactOutcomeSubmitted
}

func (p *proactiveCompactor) runSwarmDrainStages(ctx context.Context, stop <-chan struct{}, sess *monitorSession, plan compactPlan) (compactAttemptOutcome, bool) {
	if err := sess.bridge.inject(ctx, proactiveSwarmDrainPrompt, p.timing); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return compactOutcomeAborted, false
		}
		if errors.Is(err, errInjectInterrupted) || errors.Is(err, errInjectRaced) || errors.Is(err, errInjectNotReady) {
			p.recordPreemptionFor(plan.email, plan.attemptIdx)
			return compactOutcomePreempted, false
		}
		// Echo/write failure on the drain prompt must not silently fall through
		// to Stage 3 /compact + swap without draining; record and back off.
		p.emitSwarmDrain(plan.email, "inject_failed", plan.swarmSnap)
		p.setVerifyBackoff(plan.email, p.nowUTC())
		return compactOutcomeBackoff, false
	}
	p.markSwarmDrainedFor(plan.email, plan.attemptIdx)
	p.emitSwarmDrain(plan.email, "drain_prompt", plan.swarmSnap)

	deadlineDur := p.SwarmDrainDeadline
	if deadlineDur <= 0 {
		deadlineDur = time.Duration(defaultSwarmDrainDeadline) * time.Second
	}
	pollDur := min(p.poll, 2*time.Second)
	if pollDur <= 0 {
		pollDur = 2 * time.Second
	}
	deadline := time.NewTimer(deadlineDur)
	defer deadline.Stop()
	ticker := time.NewTicker(pollDur)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return compactOutcomeAborted, false
		case <-ctx.Done():
			return compactOutcomeAborted, false
		case <-deadline.C:
			p.emitSwarmDrain(plan.email, "deadline_elapsed", p.swarmActivityFor(plan.convID))
			return compactOutcomeSubmitted, true
		case <-ticker.C:
			cur := p.swarmActivityFor(plan.convID)
			if cur.ActiveWorkers == 0 && cur.ActiveSubagents == 0 && sess.bridge.readyToType(p.timing.Idle) {
				p.emitSwarmDrain(plan.email, "quiesced", cur)
				return compactOutcomeSubmitted, true
			}
		}
	}
}

func (p *proactiveCompactor) wasSwarmDrainedFor(email string, attemptIdx int) bool {
	email = normalizeEmail(email)
	if p == nil || email == "" {
		return false
	}
	key := compactAttemptKey(email, attemptIdx)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.swarmDrained[key]
}

func (p *proactiveCompactor) markSwarmDrainedFor(email string, attemptIdx int) {
	email = normalizeEmail(email)
	if p == nil || email == "" {
		return
	}
	key := compactAttemptKey(email, attemptIdx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.swarmDrained == nil {
		p.swarmDrained = map[string]bool{}
	}
	p.swarmDrained[key] = true
}

func (p *proactiveCompactor) emitSwarmDrain(email, stage string, snap SwarmActivitySnapshot) {
	if p != nil && p.onSwarmDrain != nil {
		p.onSwarmDrain(email, stage, snap)
	}
}

func (p *proactiveCompactor) swarmActivityFor(convID string) SwarmActivitySnapshot {
	if p == nil {
		return SwarmActivitySnapshot{}
	}
	if p.SwarmActivityFunc != nil {
		return p.SwarmActivityFunc()
	}
	if p.swarmProbe != nil && strings.TrimSpace(convID) != "" {
		return p.swarmProbe.Snapshot(convID)
	}
	return SwarmActivitySnapshot{}
}

func (p *proactiveCompactor) awaitCheckpointWithLog(ctx context.Context, stop <-chan struct{}, convID string, baseline int, sentAt time.Time, logPath string, logOffset int64) (transcriptCheckpoint, compactWaitStatus) {
	deadline := time.NewTimer(p.checkpointDeadline)
	defer deadline.Stop()
	ticker := time.NewTicker(min(p.poll, 500*time.Millisecond))
	defer ticker.Stop()
	pos := logOffset
	var partial string
	var tracker *swarmWorkerQuotaTracker
	if p.swarmProbe != nil && p.swarmProbe.tracker != nil {
		tracker = p.swarmProbe.tracker
	} else {
		tracker = newSwarmWorkerQuotaTracker()
	}
	checkLogQuotaErr := func() bool {
		if strings.TrimSpace(logPath) == "" {
			return false
		}
		chunk, next := readLogChunkFrom(logPath, pos, 512*1024)
		if next < pos {
			pos = next
			partial = ""
		}
		if len(chunk) == 0 {
			return false
		}
		pos = next
		text := partial + string(chunk)
		lines := strings.Split(text, "\n")
		if chunk[len(chunk)-1] != '\n' {
			partial = lines[len(lines)-1]
			lines = lines[:len(lines)-1]
		} else {
			partial = ""
		}
		now := p.nowUTC()
		for _, line := range lines {
			tracker.observe(line, now)
			if !isRealAgyLogErrorLine(line) {
				continue
			}
			cls := classifyAgyErrorLine(line).Class
			if cls == agyErrClassQuota || cls == agyErrClassRateLimit {
				if tracker.suppresses(line, cls, now) {
					continue
				}
				return true
			}
		}
		return false
	}
	for {
		if cps, err := p.checkpoints(convID); err == nil {
			if cp, ok := newCheckpointSince(cps, baseline, sentAt); ok {
				return cp, compactWaitFound
			}
		}
		if checkLogQuotaErr() {
			return transcriptCheckpoint{}, compactWaitQuotaError
		}
		select {
		case <-stop:
			return transcriptCheckpoint{}, compactWaitAborted
		case <-ctx.Done():
			return transcriptCheckpoint{}, compactWaitAborted
		case <-deadline.C:
			return transcriptCheckpoint{}, compactWaitTimedOut
		case <-ticker.C:
		}
	}
}

func (p *proactiveCompactor) nowUTC() time.Time {
	if p != nil && p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

func (p *proactiveCompactor) swarmActivity() SwarmActivitySnapshot {
	return p.swarmActivityFor("")
}

// UpdateConfig updates the active AutoSwapConfig safely under p.mu so
// hot-reloaded settings on relaunch take effect without data races.
func (p *proactiveCompactor) UpdateConfig(cfg AutoSwapConfig) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.cfg = cfg
	p.mu.Unlock()
}

func (p *proactiveCompactor) currentConfig() AutoSwapConfig {
	if p == nil {
		return AutoSwapConfig{}
	}
	p.mu.Lock()
	cfg := p.cfg
	p.mu.Unlock()
	return cfg
}

// SetAttempt advances the supervisor's relaunch attempt index so revisited
// accounts can re-arm across multi-hour rotations once dwell and turn gates pass.
func (p *proactiveCompactor) SetAttempt(attemptIdx int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.currentAttempt = max(0, attemptIdx)
}

// RecordCompletedTurn notes a healthy completed turn on email so a revisited
// account satisfies the >= 1 completed-turn re-arm gate.
func (p *proactiveCompactor) RecordCompletedTurn(email string) {
	email = normalizeEmail(email)
	if p == nil || email == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.turnsSinceAttempt == nil {
		p.turnsSinceAttempt = map[string]int{}
	}
	p.turnsSinceAttempt[email]++
}

func (p *proactiveCompactor) currentAttemptIdx() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.currentAttempt
}

func (p *proactiveCompactor) isBlockedForAttempt(email string, attemptIdx int, now time.Time) bool {
	email = normalizeEmail(email)
	if email == "" {
		return true
	}
	key := compactAttemptKey(email, attemptIdx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.attempted[key] || p.attempted[email] {
		return true
	}
	if lastAt, ok := p.lastAttemptAt[email]; ok && !lastAt.IsZero() {
		minDwell := time.Duration(max(p.cfg.MinDwellSeconds, minAutoSwapDwellSeconds)) * time.Second
		if p.turnsSinceAttempt[email] < 1 || now.Sub(lastAt) < minDwell {
			return true
		}
	}
	return false
}

func (p *proactiveCompactor) inVerifyBackoff(email string, now time.Time) bool {
	email = normalizeEmail(email)
	if email == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	until, ok := p.verifyBackoff[email]
	return ok && now.Before(until)
}

func (p *proactiveCompactor) setVerifyBackoff(email string, now time.Time) {
	email = normalizeEmail(email)
	if email == "" {
		return
	}
	delay := proactiveVerifyBackoffDelay()
	if p.verifyBackoffFn != nil {
		delay = p.verifyBackoffFn()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.verifyBackoff == nil {
		p.verifyBackoff = map[string]time.Time{}
	}
	p.verifyBackoff[email] = now.Add(delay)
}

func (p *proactiveCompactor) clearVerifyBackoff(email string) {
	email = normalizeEmail(email)
	if email == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.verifyBackoff, email)
}

func (p *proactiveCompactor) clearAllVerifyBackoff() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.verifyBackoff)
}

func (p *proactiveCompactor) refreshPoolWatch() {
	if p == nil || p.poolWatch == nil {
		return
	}
	if p.poolWatch.Changed() {
		p.clearAllVerifyBackoff()
	}
}

func (p *proactiveCompactor) canStillSwapBeforeDrain(ctx context.Context, plan compactPlan) bool {
	need := autoSwapNeed{Family: plan.family, ActiveModelFamily: plan.family, Model: plan.label, Class: string(agyErrClassProactive)}
	if plan.sameAccountPrompt && p.verifySameAccount != nil && p.verifySameAccount(ctx, plan.email, need) {
		return true
	}
	if p.reverifyBeforeSwap != nil {
		return p.reverifyBeforeSwap(ctx, plan.email, need)
	}
	if p.swapPossible != nil {
		return p.swapPossible(plan.email, need)
	}
	return true
}

func isCompactSlashCommand(text string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(text))
	return trimmed == proactiveCompactCommand || strings.HasPrefix(trimmed, proactiveCompactCommand+" ")
}

func (p *proactiveCompactor) setInjectingCompact(active bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.injectingCompact = active
	p.mu.Unlock()
}

func (p *proactiveCompactor) manualCompactCooldownDuration() time.Duration {
	if p != nil && p.manualCompactCooldown > 0 {
		return p.manualCompactCooldown
	}
	sec := max(p.currentConfig().MinDwellSeconds, 60)
	if sec > 300 {
		sec = 300
	}
	return time.Duration(sec) * time.Second
}

func (p *proactiveCompactor) primeManualLogCursor(logPath string) {
	if p == nil || strings.TrimSpace(logPath) == "" {
		return
	}
	size := logFileSize(logPath)
	p.mu.Lock()
	if p.manualLogPath != logPath {
		p.manualLogPath = logPath
		p.manualLogOffset = size
		p.manualLogPartial = ""
	}
	p.mu.Unlock()
}

func (p *proactiveCompactor) advanceManualLogOffset(logPath string, newOffset int64) {
	if p == nil || strings.TrimSpace(logPath) == "" {
		return
	}
	p.mu.Lock()
	if p.manualLogPath == "" || p.manualLogPath == logPath {
		p.manualLogPath = logPath
		if newOffset > p.manualLogOffset {
			p.manualLogOffset = newOffset
			p.manualLogPartial = ""
		}
	}
	p.mu.Unlock()
}

// NoteManualCompact records a user-initiated /compact so proactiveCompactor
// neither hijacks its checkpoint nor duplicates /compact right afterward.
func (p *proactiveCompactor) NoteManualCompact(convID string, at time.Time) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.injectingCompact {
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()

	if at.IsZero() {
		at = p.nowUTC()
	}
	baseline := 0
	if p.checkpoints != nil && strings.TrimSpace(convID) != "" {
		if cps, err := p.checkpoints(convID); err == nil {
			baseline = len(cps)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.injectingCompact {
		return
	}
	p.manualCompactInFlight = true
	p.manualCompactStartedAt = at
	p.lastManualCompactAt = at
	p.manualCompactBaseline = baseline
	p.manualCompactConvID = convID
}

func (p *proactiveCompactor) observeManualCompact(sess *monitorSession) {
	if p == nil || sess == nil {
		return
	}
	p.mu.Lock()
	if p.injectingCompact {
		p.mu.Unlock()
		return
	}
	lastInputSeen := p.lastInputCompactAt
	p.mu.Unlock()

	detected := false
	if sess.bridge != nil && sess.bridge.input != nil {
		if ts := sess.bridge.input.lastManualCompactAt(); ts > lastInputSeen {
			p.mu.Lock()
			if ts > p.lastInputCompactAt {
				p.lastInputCompactAt = ts
				detected = true
			}
			p.mu.Unlock()
		}
	}
	if strings.TrimSpace(sess.logPath) != "" {
		p.mu.Lock()
		if p.manualLogPath != sess.logPath {
			p.manualLogPath = sess.logPath
			p.manualLogOffset = 0
			p.manualLogPartial = ""
		}
		off := p.manualLogOffset
		partial := p.manualLogPartial
		p.mu.Unlock()

		chunk, nextOff := readLogChunkFrom(sess.logPath, off, 512*1024)
		if nextOff < off {
			partial = ""
		}
		if len(chunk) > 0 {
			text := partial + string(chunk)
			lines := strings.Split(text, "\n")
			if chunk[len(chunk)-1] != '\n' {
				partial = lines[len(lines)-1]
				lines = lines[:len(lines)-1]
			} else {
				partial = ""
			}
			for _, line := range lines {
				if cmd, ok := extractHandleUserInputText(line); ok && isCompactSlashCommand(cmd) {
					detected = true
				}
			}
			p.mu.Lock()
			if p.manualLogPath == sess.logPath && nextOff >= p.manualLogOffset {
				p.manualLogOffset = nextOff
				p.manualLogPartial = partial
			}
			p.mu.Unlock()
		}
	}
	if detected {
		convID := ""
		if p.convID != nil {
			convID = p.convID(sess)
		}
		p.NoteManualCompact(convID, p.nowUTC())
	}
}

func (p *proactiveCompactor) isManualCompactBlocking(convID string, now time.Time) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	inFlight := p.manualCompactInFlight
	startedAt := p.manualCompactStartedAt
	lastAt := p.lastManualCompactAt
	baseline := p.manualCompactBaseline
	trackedConv := firstString(convID, p.manualCompactConvID)
	deadline := p.checkpointDeadline
	p.mu.Unlock()

	if deadline <= 0 {
		deadline = proactiveCompactCheckpointDeadline
	}
	if inFlight {
		done := false
		if now.Sub(startedAt) >= deadline {
			done = true
		} else if p.checkpoints != nil && trackedConv != "" {
			if cps, err := p.checkpoints(trackedConv); err == nil {
				if _, ok := newCheckpointSince(cps, baseline, startedAt); ok {
					done = true
				}
			}
		}
		if !done {
			return true
		}
		p.mu.Lock()
		p.manualCompactInFlight = false
		p.lastManualCompactAt = now
		lastAt = now
		p.mu.Unlock()
	}
	if !lastAt.IsZero() && now.Sub(lastAt) < p.manualCompactCooldownDuration() {
		return true
	}
	return false
}

func (p *proactiveCompactor) wasAttempted(email string) bool {
	return p.wasAttemptedFor(email, p.currentAttemptIdx())
}

func (p *proactiveCompactor) wasAttemptedFor(email string, attemptIdx int) bool {
	email = normalizeEmail(email)
	if email == "" {
		return false
	}
	key := compactAttemptKey(email, attemptIdx)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.attempted[key] || p.attempted[email]
}

func (p *proactiveCompactor) markAttempted(email string) {
	p.markAttemptedFor(email, p.currentAttemptIdx())
}

func (p *proactiveCompactor) markAttemptedForNextAttempt(email string) {
	if p == nil {
		return
	}
	nextIdx := p.currentAttemptIdx() + 1
	p.markAttemptedFor(email, nextIdx)
}

func (p *proactiveCompactor) markAttemptedFor(email string, attemptIdx int) {
	email = normalizeEmail(email)
	if email == "" {
		return
	}
	now := p.nowUTC()
	key := compactAttemptKey(email, attemptIdx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.attempted == nil {
		p.attempted = map[string]bool{}
	}
	if p.lastAttemptAt == nil {
		p.lastAttemptAt = map[string]time.Time{}
	}
	if p.turnsSinceAttempt == nil {
		p.turnsSinceAttempt = map[string]int{}
	}
	p.attempted[key] = true
	p.lastAttemptAt[email] = now
	p.turnsSinceAttempt[email] = 0
	delete(p.verifyBackoff, email)
}

func (p *proactiveCompactor) recordPreemptionFor(email string, attemptIdx int) {
	email = normalizeEmail(email)
	if email == "" {
		return
	}
	now := p.nowUTC()
	key := compactAttemptKey(email, attemptIdx)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.preemptions == nil {
		p.preemptions = map[string]int{}
	}
	p.preemptions[key]++
	limit := p.maxPreemptions
	if limit <= 0 {
		limit = defaultProactiveMaxPreemptions
	}
	if p.preemptions[key] > limit {
		if p.attempted == nil {
			p.attempted = map[string]bool{}
		}
		if p.lastAttemptAt == nil {
			p.lastAttemptAt = map[string]time.Time{}
		}
		if p.turnsSinceAttempt == nil {
			p.turnsSinceAttempt = map[string]int{}
		}
		p.attempted[key] = true
		p.lastAttemptAt[email] = now
		p.turnsSinceAttempt[email] = 0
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

func (p *proactiveCompactor) setCompactDeferred(email string, deferred bool) {
	email = normalizeEmail(email)
	if p == nil || email == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !deferred {
		delete(p.compactDeferred, email)
		return
	}
	if p.compactDeferred == nil {
		p.compactDeferred = map[string]bool{}
	}
	p.compactDeferred[email] = true
}

// takeCompactDeferred reports, once, whether the last swap request for email
// skipped a /compact that would otherwise have run.
func (p *proactiveCompactor) takeCompactDeferred(email string) bool {
	email = normalizeEmail(email)
	if p == nil || email == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	deferred := p.compactDeferred[email]
	delete(p.compactDeferred, email)
	return deferred
}

// armCompactBeforeSwap lets the next attempt on email run /compact and then
// swap without the same-account prompt, which the user already answered.
func (p *proactiveCompactor) armCompactBeforeSwap(email string) {
	email = normalizeEmail(email)
	if p == nil || email == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.compactBeforeSwap == nil {
		p.compactBeforeSwap = map[string]bool{}
	}
	p.compactBeforeSwap[email] = true
	key := compactAttemptKey(email, p.currentAttempt)
	delete(p.attempted, key)
	delete(p.attempted, email)
	delete(p.preemptions, key)
	delete(p.lastAttemptAt, email)
	delete(p.turnsSinceAttempt, email)
	delete(p.verifyBackoff, email)
}

func (p *proactiveCompactor) compactBeforeSwapArmed(email string) bool {
	email = normalizeEmail(email)
	if p == nil || email == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.compactBeforeSwap[email]
}

// takeCompactBeforeSwap reports, once, whether email was armed by
// armCompactBeforeSwap.
func (p *proactiveCompactor) takeCompactBeforeSwap(email string) bool {
	email = normalizeEmail(email)
	if p == nil || email == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	armed := p.compactBeforeSwap[email]
	delete(p.compactBeforeSwap, email)
	return armed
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
