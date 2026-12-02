package app

import (
	"regexp"
	"strings"
	"time"
)

const swarmWorkerPauseTTL = 10 * time.Second

var (
	agyGlogLineWithGIDPattern    = regexp.MustCompile(`^([IWEF])\d{4} [0-9:.]+\s+(\d+)\s+([A-Za-z0-9_.\-]+\.go):\d+\]\s*(.*)$`)
	nativeSwarmQuotaPausePattern = regexp.MustCompile(`(?i)^native swarm:\s+(\S+)\s+ran out of quota\b`)
)

// swarmWorkerQuotaTracker correlates native swarm worker pause notices from
// quota_pause.go with the executor 429 lines logged milliseconds later on the
// same goroutine id, so pausing an individual worker never terminates the
// coordinator or healthy sibling workers.
type swarmWorkerQuotaTracker struct {
	paused map[string]time.Time
}

func newSwarmWorkerQuotaTracker() *swarmWorkerQuotaTracker {
	return &swarmWorkerQuotaTracker{paused: make(map[string]time.Time)}
}

func (t *swarmWorkerQuotaTracker) observe(line string, now time.Time) {
	if t == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	m := agyGlogLineWithGIDPattern.FindStringSubmatch(strings.TrimSpace(line))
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
	for gid, seenAt := range t.paused {
		if now.Sub(seenAt) > swarmWorkerPauseTTL {
			delete(t.paused, gid)
		}
	}
	t.paused[m[2]] = now
}

func (t *swarmWorkerQuotaTracker) suppresses(line string, class agyErrorClass, now time.Time) bool {
	if t == nil || len(t.paused) == 0 {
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
	seenAt, ok := t.paused[gid]
	if !ok {
		return false
	}
	if now.Sub(seenAt) > swarmWorkerPauseTTL {
		delete(t.paused, gid)
		return false
	}
	return true
}
