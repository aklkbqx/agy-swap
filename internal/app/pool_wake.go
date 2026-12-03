package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	loginInProgressMaxAge = 5 * time.Minute
	maxPoolSentinelBytes  = 4 * 1024
)

type poolWakeStamp struct {
	Event string `json:"event"`
	TsNs  int64  `json:"ts_ns"`
}

type loginInProgressRecord struct {
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
}

func atomicWriteEphemeralJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return atomicWriteFileSyncOnly(path, data, 0o600)
}

// touchPoolWake atomically writes a lightweight, non-secret wake stamp to
// paths.PoolWakePath() so waiting/blocked supervisors detect newly added or
// unblocked accounts within <=1s without polling Google.
func touchPoolWake(paths Paths, event string) {
	wakePath := paths.PoolWakePath()
	if wakePath == "" {
		return
	}
	if err := ensurePrivateDir(filepath.Dir(wakePath)); err != nil {
		return
	}
	cleanEvent := strings.TrimSpace(event)
	if cleanEvent == "" {
		cleanEvent = "pool_changed"
	}
	stamp := poolWakeStamp{
		Event: cleanEvent,
		TsNs:  time.Now().UTC().UnixNano(),
	}
	_ = atomicWriteEphemeralJSON(wakePath, stamp)
}

// writeLoginInProgress records a PID-stamped sentinel while interactive `agy`
// browser login is mutating disk OAuth session files, and returns an idempotent
// cleanup function that removes the sentinel if still owned by this PID.
func writeLoginInProgress(paths Paths) func() {
	sentinelPath := paths.LoginInProgressPath()
	if sentinelPath == "" {
		return func() {}
	}
	if err := ensurePrivateDir(filepath.Dir(sentinelPath)); err != nil {
		return func() {}
	}
	pid := os.Getpid()
	rec := loginInProgressRecord{
		PID:       pid,
		StartedAt: isoTime(time.Now().UTC()),
	}
	if err := atomicWriteEphemeralJSON(sentinelPath, rec); err != nil {
		return func() {}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			raw, err := readLimited(sentinelPath, maxPoolSentinelBytes)
			if err != nil || len(raw) == 0 {
				return
			}
			var cur loginInProgressRecord
			if json.Unmarshal(raw, &cur) == nil && cur.PID == pid {
				_ = os.Remove(sentinelPath)
			}
		})
	}
}

// hasLiveLoginInProgress reports whether an interactive login sentinel exists
// for a currently live process within loginInProgressMaxAge.
func hasLiveLoginInProgress(paths Paths) bool {
	sentinelPath := paths.LoginInProgressPath()
	if sentinelPath == "" {
		return false
	}
	raw, err := readLimited(sentinelPath, maxPoolSentinelBytes)
	if err != nil || len(raw) == 0 {
		return false
	}
	var rec loginInProgressRecord
	if json.Unmarshal(raw, &rec) != nil || rec.PID <= 0 {
		return false
	}
	if !sessionProcessAliveFunc(rec.PID) {
		return false
	}
	if startedAt, parseErr := parseUTC(strings.TrimSpace(rec.StartedAt)); parseErr == nil {
		if age := time.Now().UTC().Sub(startedAt); age > loginInProgressMaxAge {
			return false
		}
	}
	return true
}

// hasLiveSupervisedSession reports whether at least one live auto-swap
// supervisor has registered a session state file under paths.SessionsDir.
func (a *Application) hasLiveSupervisedSession() bool {
	if a == nil {
		return false
	}
	states, err := ReadLiveSessionStates(a.paths)
	return err == nil && len(states) > 0
}
