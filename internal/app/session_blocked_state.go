package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// supervisorPIDEnv tells processes started by agy (such as the statusline
// command) which agy-swap supervisor owns the session.
const supervisorPIDEnv = "AGY_SWAP_SUPERVISOR_PID"

// blockedStateFreshness bounds how long a published "blocked" state is shown.
// The live notifier republishes at least once per notice interval while a
// block persists, so an older record means the supervisor stopped updating it.
const blockedStateFreshness = 5 * time.Minute

func withSupervisorPIDEnv(env []string, pid int) []string {
	out := withoutEnvKey(append([]string(nil), env...), supervisorPIDEnv)
	if pid <= 0 {
		return out
	}
	return append(out, supervisorPIDEnv+"="+strconv.Itoa(pid))
}

// childEnvForLaunch returns the env for a managed child. A supervised child
// gets this process's PID; an unsupervised one must not inherit an outer
// supervisor's PID (its statusline would show that session's state). nil
// keeps exec's default (inherit the parent env).
func childEnvForLaunch(supervised bool, environ []string, goos string, pid int) []string {
	if supervised {
		return withSupervisorPIDEnv(buildSupervisedAgyEnv(environ, goos), pid)
	}
	for _, kv := range environ {
		if strings.HasPrefix(kv, supervisorPIDEnv+"=") {
			return withoutEnvKey(append([]string(nil), environ...), supervisorPIDEnv)
		}
	}
	return nil
}

// publishSessionBlockedState records why auto-swap is paused for the running
// child in the session state file, or clears it when status is empty. It never
// writes to the terminal, which belongs to the child.
func (a *Application) publishSessionBlockedState(s *runNowSession, pid int, account string, swapCount int, status, reason string) {
	if a == nil || s == nil || !s.sessionStateOwned || pid <= 0 {
		return
	}
	chainID := ""
	if s.chain != nil {
		chainID = s.chain.ChainID
	}
	rec := SessionStateRecord{
		PID:       pid,
		Account:   account,
		State:     "active",
		CWD:       s.cwd,
		ChainID:   chainID,
		SwapCount: swapCount,
		StartedAt: s.sessionStartedAt,
	}
	if status = strings.TrimSpace(status); status != "" {
		rec.State = "blocked"
		rec.WaitReason = status
		rec.BlockedReason = strings.TrimSpace(reason)
	}
	_ = WriteSessionStateFile(a.paths, rec)
}

func readSessionStateRecordForPID(paths Paths, pid int) (SessionStateRecord, bool) {
	dir := paths.SessionsDirPath()
	if dir == "" || pid <= 0 {
		return SessionStateRecord{}, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(pid)+".json"))
	if err != nil {
		return SessionStateRecord{}, false
	}
	var rec SessionStateRecord
	if json.Unmarshal(raw, &rec) != nil || rec.PID != pid {
		return SessionStateRecord{}, false
	}
	return rec, true
}

// supervisorBlockedSegment returns a short statusline segment when the
// supervising agy-swap process reports that auto-swap is paused.
func (a *Application) supervisorBlockedSegment(now time.Time) string {
	if a == nil {
		return ""
	}
	pid, err := strconv.Atoi(strings.TrimSpace(os.Getenv(supervisorPIDEnv)))
	if err != nil || pid <= 0 {
		return ""
	}
	rec, ok := readSessionStateRecordForPID(a.paths, pid)
	if !ok || rec.State != "blocked" || strings.TrimSpace(rec.WaitReason) == "" {
		return ""
	}
	updated, err := parseUTC(rec.UpdatedAt)
	if err != nil || now.Sub(updated) > blockedStateFreshness {
		return ""
	}
	return "auto-swap paused (" + rec.WaitReason + ")"
}
