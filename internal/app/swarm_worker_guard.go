package app

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	swarmWorkerPauseTTL            = 10 * time.Second
	swarmDeadlockWindow            = 2 * time.Minute
	swarmDeadlockDistinctWorkers   = 2
	swarmDeadlockWorkerRepeatLimit = 2
	maxTrackedPausedWorkers        = 64
)

var (
	agyGlogLineWithGIDPattern    = regexp.MustCompile(`^([IWEF])\d{4} [0-9:.]+\s+(\d+)\s+([A-Za-z0-9_.\-]+\.go):\d+\]\s*(.*)$`)
	nativeSwarmQuotaPausePattern = regexp.MustCompile(`(?i)^native swarm:\s+(\S+)\s+ran out of quota\b`)
)

type swarmPausedGID struct {
	worker string
	at     time.Time
}

// swarmWorkerQuotaTracker correlates native swarm worker pause notices from
// quota_pause.go with the executor 429 lines logged milliseconds later on the
// same goroutine id, so a single worker's transient pause never terminates the
// coordinator or healthy sibling workers. When multiple distinct workers (or
// same-family monitor alongside any paused worker) pause within
// swarmDeadlockWindow, or a worker repeatedly pauses without coordinator turn
// progress, suppression disarms so a deadlocked swarm can trigger auto-swap.
//
// Family-aware rules when the coordinator's active model family is known:
//   - Account-wide "Individual quota reached" errors overlapping the
//     coordinator's active family are never suppressed.
//   - Cross-family monitor third-party 429s never count toward swarm deadlock
//     or kill a healthy coordinator running on another family (e.g. Gemini).
type swarmWorkerQuotaTracker struct {
	mu                sync.Mutex
	paused            map[string]swarmPausedGID
	pausedWorkers     map[string]struct{}
	recentPauses      map[string]time.Time
	repeatCounts      map[string]int
	workerFamilies    map[string]string
	coordinatorFamily string
	deadlocked        bool
}

func newSwarmWorkerQuotaTracker() *swarmWorkerQuotaTracker {
	return &swarmWorkerQuotaTracker{
		paused:         make(map[string]swarmPausedGID),
		pausedWorkers:  make(map[string]struct{}),
		recentPauses:   make(map[string]time.Time),
		repeatCounts:   make(map[string]int),
		workerFamilies: make(map[string]string),
	}
}

func isSwarmMonitorWorkerName(worker string) bool {
	return worker == "monitor" || strings.HasPrefix(worker, "monitor-")
}

func (t *swarmWorkerQuotaTracker) setCoordinatorFamily(family string) {
	if t == nil {
		return
	}
	fam := strings.ToLower(strings.TrimSpace(family))
	if fam == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.coordinatorFamily == fam {
		return
	}
	t.coordinatorFamily = fam
	t.recomputeDeadlockedLocked()
}

func (t *swarmWorkerQuotaTracker) isCrossFamilyMonitorLocked(worker string) bool {
	if !isSwarmMonitorWorkerName(worker) || t.coordinatorFamily == "" {
		return false
	}
	wf := t.workerFamilies[worker]
	if wf == "" {
		return false
	}
	return !familiesOverlap(nil, wf, t.coordinatorFamily)
}

func (t *swarmWorkerQuotaTracker) recomputeDeadlockedLocked() {
	activeCount := 0
	otherNonMonitor := 0
	monitorActive := false
	maxRepeat := 0
	for worker := range t.recentPauses {
		if t.isCrossFamilyMonitorLocked(worker) {
			continue
		}
		activeCount++
		if isSwarmMonitorWorkerName(worker) {
			monitorActive = true
		} else {
			otherNonMonitor++
		}
		if rc := t.repeatCounts[worker]; rc > maxRepeat {
			maxRepeat = rc
		}
	}
	monitorWithPausedWorker := monitorActive && otherNonMonitor >= 1
	t.deadlocked = monitorWithPausedWorker ||
		activeCount >= swarmDeadlockDistinctWorkers ||
		maxRepeat >= swarmDeadlockWorkerRepeatLimit
}

func (t *swarmWorkerQuotaTracker) pruneRecentLocked(now time.Time) {
	for worker, seenAt := range t.recentPauses {
		if now.Sub(seenAt) > swarmDeadlockWindow {
			delete(t.recentPauses, worker)
			delete(t.repeatCounts, worker)
		}
	}
	t.recomputeDeadlockedLocked()
}

func (t *swarmWorkerQuotaTracker) observe(line string, now time.Time) {
	if t == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	trimmed := strings.TrimSpace(line)
	m := agyGlogLineWithGIDPattern.FindStringSubmatch(trimmed)
	if len(m) < 5 || m[3] != "errorreport.go" {
		if containsASCIIFold(trimmed, "label") && strings.Contains(trimmed, "=") && !containsASCIIFold(trimmed, "native swarm:") {
			if mc, ok := detectModel(labelPattern, trimmed); ok {
				t.setCoordinatorFamily(mc.Family)
				return
			}
		}
		if containsASCIIFold(trimmed, "resolving model") {
			if mc, ok := detectModel(resolvedPattern, trimmed); ok {
				t.setCoordinatorFamily(mc.Family)
				return
			}
		}
	}
	if len(m) < 5 || m[3] != "quota_pause.go" {
		return
	}
	wm := nativeSwarmQuotaPausePattern.FindStringSubmatch(strings.TrimSpace(m[4]))
	if len(wm) < 2 {
		return
	}
	worker := strings.ToLower(strings.TrimSpace(wm[1]))
	if worker == "" || worker == "coordinator" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.paused == nil {
		t.paused = make(map[string]swarmPausedGID)
	}
	if t.pausedWorkers == nil {
		t.pausedWorkers = make(map[string]struct{})
	}
	if t.recentPauses == nil {
		t.recentPauses = make(map[string]time.Time)
	}
	if t.repeatCounts == nil {
		t.repeatCounts = make(map[string]int)
	}
	if t.workerFamilies == nil {
		t.workerFamilies = make(map[string]string)
	}
	for gid, entry := range t.paused {
		if now.Sub(entry.at) > swarmWorkerPauseTTL {
			delete(t.paused, gid)
		}
	}
	t.pruneRecentLocked(now)

	t.paused[m[2]] = swarmPausedGID{worker: worker, at: now}
	if _, exists := t.pausedWorkers[worker]; exists || len(t.pausedWorkers) < maxTrackedPausedWorkers {
		t.pausedWorkers[worker] = struct{}{}
	}
	if t.isCrossFamilyMonitorLocked(worker) {
		delete(t.recentPauses, worker)
		delete(t.repeatCounts, worker)
		t.recomputeDeadlockedLocked()
		return
	}
	t.recentPauses[worker] = now
	t.repeatCounts[worker]++
	t.recomputeDeadlockedLocked()
}

func (t *swarmWorkerQuotaTracker) suppresses(line string, class agyErrorClass, now time.Time) bool {
	if t == nil {
		return false
	}
	if class != agyErrClassQuota && class != agyErrClassRateLimit {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	m := agyGlogLineWithGIDPattern.FindStringSubmatch(strings.TrimSpace(line))
	if len(m) < 5 {
		return false
	}
	gid := m[2]
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneRecentLocked(now)
	if len(t.paused) == 0 {
		return false
	}
	entry, ok := t.paused[gid]
	if !ok {
		return false
	}
	if now.Sub(entry.at) > swarmWorkerPauseTTL {
		delete(t.paused, gid)
		return false
	}
	errFam := inferExhaustedFamilyFromLine(line)
	if errFam != "" {
		if t.workerFamilies == nil {
			t.workerFamilies = make(map[string]string)
		}
		t.workerFamilies[entry.worker] = errFam
	}
	if class == agyErrClassQuota && containsASCIIFold(line, "individual quota reached") &&
		t.coordinatorFamily != "" && errFam != "" && familiesOverlap(nil, errFam, t.coordinatorFamily) {
		return false
	}
	if t.isCrossFamilyMonitorLocked(entry.worker) {
		delete(t.recentPauses, entry.worker)
		delete(t.repeatCounts, entry.worker)
		t.recomputeDeadlockedLocked()
		return true
	}
	if t.deadlocked {
		return false
	}
	return true
}

// noteCoordinatorProgress resets the sliding deadlock window when a new
// user/coordinator turn starts so older transient worker pauses do not combine
// with unrelated future turns.
func (t *swarmWorkerQuotaTracker) noteCoordinatorProgress() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.recentPauses)
	clear(t.repeatCounts)
	t.deadlocked = false
}

// PausedWorkers returns the number of distinct non-coordinator swarm workers
// observed hitting quota pause in this session.
func (t *swarmWorkerQuotaTracker) PausedWorkers() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pausedWorkers)
}

// Clear resets tracked paused goroutines and workers (for example on relaunch).
func (t *swarmWorkerQuotaTracker) Clear() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	clear(t.paused)
	clear(t.pausedWorkers)
	clear(t.recentPauses)
	clear(t.repeatCounts)
	clear(t.workerFamilies)
	t.coordinatorFamily = ""
	t.deadlocked = false
}
