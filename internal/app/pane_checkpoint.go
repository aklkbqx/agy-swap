package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	paneCheckpointSchemaVersion = 1
	maxPaneCheckpointBytes      = 64 * 1024
	maxBeadIssuesScanBytes      = 512 * 1024
	sysHoldSyncTimeout          = 1500 * time.Millisecond
)

// PaneCheckpoint persists crash-safe per-pane metadata under
// ~/.gemini/agy-swap/pane-checkpoints/<pane_id>.json. Unlike sessions/<pid>.json,
// it survives PID pruning across crashes/reboots so recovery knows the exact
// pane, conversation ID, cwd, turn state, and subagent presence.
type PaneCheckpoint struct {
	SchemaVersion   int    `json:"schema_version"`
	PaneID          string `json:"pane_id"`
	InSysHold       bool   `json:"in_syshold,omitempty"`
	ConversationID  string `json:"conversation_id,omitempty"`
	CWD             string `json:"cwd,omitempty"`
	Project         string `json:"project,omitempty"`
	Account         string `json:"account,omitempty"`
	Model           string `json:"model,omitempty"`
	TurnState       string `json:"turn_state"` // working | waiting_user | idle
	WaitDetail      string `json:"wait_detail,omitempty"`
	HasSubagents    bool   `json:"has_subagents,omitempty"`
	ActiveWorkers   int    `json:"active_workers,omitempty"`
	ActiveSubagents int    `json:"active_subagents,omitempty"`
	TBTaskID        string `json:"tb_task_id,omitempty"`
	PID             int    `json:"pid,omitempty"`
	ChildPID        int    `json:"child_pid,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
	LastTurnAt      string `json:"last_turn_at,omitempty"`
	UpdatedAt       string `json:"updated_at"`
	CleanExit       bool   `json:"clean_exit,omitempty"`
	ParkedByRecover bool   `json:"parked_by_recover,omitempty"`
}

type sysHoldPaneSyncPayload struct {
	PaneID       string
	TurnState    string
	ConvID       string
	Project      string
	WaitDetail   string
	CleanExit    bool
	SessionStart bool
	Park         bool
	LaunchGen    uint64
}

func isSafeIdentifierToken(raw string) bool {
	id := strings.TrimSpace(raw)
	if id == "" || len(id) > 128 || id == "." || id == ".." || id[0] == '-' {
		return false
	}
	if strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isUpper && !isDigit && c != '_' && c != '-' && c != ':' && c != '.' {
			return false
		}
	}
	return true
}

func stripControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

func safePaneCheckpointFilename(paneID string) (string, bool) {
	id := strings.TrimSpace(paneID)
	if id == "" || len(id) > 128 || id == "." || id == ".." || id[0] == '-' {
		return "", false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isLower := c >= 'a' && c <= 'z'
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if !isLower && !isUpper && !isDigit && c != '_' && c != '-' && c != ':' {
			return "", false
		}
	}
	return id + ".json", true
}

func resolveCurrentPaneID(pid int) (string, bool) {
	if termID := strings.TrimSpace(os.Getenv("SYSHOLD_TERM_ID")); termID != "" {
		if _, ok := safePaneCheckpointFilename(termID); ok {
			return termID, true
		}
	}
	if pid <= 0 {
		pid = os.Getpid()
	}
	return "pid-" + strconv.Itoa(pid), false
}

func projectNameForCWD(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	clean := filepath.Clean(cwd)
	base := filepath.Base(clean)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return clean
	}
	return base
}

func normalizeTurnState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "working":
		return "working"
	case "waiting", "waiting_user", "waiting_approval", "blocked":
		return "waiting_user"
	case "idle", "done":
		return "idle"
	default:
		return "idle"
	}
}

func mapTurnStateToSysHoldStatus(turnState string, cleanExit bool) string {
	if cleanExit {
		return "idle"
	}
	switch normalizeTurnState(turnState) {
	case "working":
		return "working"
	case "waiting_user":
		return "waiting"
	default:
		return "idle"
	}
}

// WritePaneCheckpoint atomically writes rec to paths.PaneCheckpointsDir/<pane_id>.json.
func WritePaneCheckpoint(paths Paths, rec PaneCheckpoint) error {
	dir := paths.PaneCheckpointsDirPath()
	if dir == "" {
		return errors.New("pane checkpoints directory path is empty")
	}
	name, ok := safePaneCheckpointFilename(rec.PaneID)
	if !ok {
		return errors.New("invalid pane checkpoint id")
	}
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	rec.SchemaVersion = paneCheckpointSchemaVersion
	rec.TurnState = normalizeTurnState(rec.TurnState)
	if strings.TrimSpace(rec.Project) == "" && strings.TrimSpace(rec.CWD) != "" {
		rec.Project = projectNameForCWD(rec.CWD)
	}
	if strings.TrimSpace(rec.UpdatedAt) == "" {
		rec.UpdatedAt = isoTime(time.Now().UTC())
	}
	return atomicWriteJSON(filepath.Join(dir, name), rec)
}

// ReadPaneCheckpoint reads a single per-pane checkpoint record by paneID.
func ReadPaneCheckpoint(paths Paths, paneID string) (PaneCheckpoint, bool) {
	dir := paths.PaneCheckpointsDirPath()
	name, ok := safePaneCheckpointFilename(paneID)
	if dir == "" || !ok {
		return PaneCheckpoint{}, false
	}
	raw, err := readLimited(filepath.Join(dir, name), maxPaneCheckpointBytes)
	if err != nil || len(raw) == 0 {
		return PaneCheckpoint{}, false
	}
	var rec PaneCheckpoint
	if err := json.Unmarshal(raw, &rec); err != nil {
		return PaneCheckpoint{}, false
	}
	if strings.TrimSpace(rec.PaneID) == "" {
		rec.PaneID = paneID
	}
	if rec.PaneID != paneID {
		return PaneCheckpoint{}, false
	}
	rec.TurnState = normalizeTurnState(rec.TurnState)
	return rec, true
}

// ListPaneCheckpoints returns all valid per-pane checkpoints sorted newest-first.
func ListPaneCheckpoints(paths Paths) ([]PaneCheckpoint, error) {
	dir := paths.PaneCheckpointsDirPath()
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]PaneCheckpoint, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		paneID := strings.TrimSuffix(entry.Name(), ".json")
		if rec, ok := ReadPaneCheckpoint(paths, paneID); ok {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].PaneID < out[j].PaneID
	})
	return out, nil
}

// detectActiveTBTaskID inspects TB_TASK_ID, .task-brain/feature-list.json, or
// local .beads/issues.jsonl without spawning external subprocesses.
func detectActiveTBTaskID(cwd string) string {
	if envID := strings.TrimSpace(os.Getenv("TB_TASK_ID")); isSafeIdentifierToken(envID) {
		return envID
	}
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	cur := filepath.Clean(cwd)
	for i := 0; i < 4; i++ {
		if id := findInProgressTaskBrainFeatureID(filepath.Join(cur, ".task-brain", "feature-list.json")); isSafeIdentifierToken(id) {
			return id
		}
		for _, beadsPath := range []string{
			filepath.Join(cur, ".beads", "issues.jsonl"),
			filepath.Join(cur, ".task-brain", ".beads", "issues.jsonl"),
		} {
			if raw, err := readLimited(beadsPath, maxBeadIssuesScanBytes); err == nil && len(raw) > 0 {
				if id := findInProgressBeadID(raw); isSafeIdentifierToken(id) {
					return id
				}
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return ""
}

func findInProgressTaskBrainFeatureID(path string) string {
	raw, err := readLimited(path, maxBeadIssuesScanBytes)
	if err != nil || len(raw) == 0 {
		return ""
	}
	var doc struct {
		Features []struct {
			ID        string `json:"id"`
			Bead      string `json:"bead"`
			Status    string `json:"status"`
			UpdatedAt string `json:"updated_at"`
		} `json:"features"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ""
	}
	latestID := ""
	latestAt := ""
	for _, f := range doc.Features {
		if !strings.EqualFold(strings.TrimSpace(f.Status), "in_progress") {
			continue
		}
		cand := firstString(strings.TrimSpace(f.Bead), strings.TrimSpace(f.ID))
		if cand == "" {
			continue
		}
		if latestID == "" || strings.TrimSpace(f.UpdatedAt) >= latestAt {
			latestID = cand
			latestAt = strings.TrimSpace(f.UpdatedAt)
		}
	}
	return latestID
}

func findInProgressBeadID(raw []byte) string {
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
	latestID := ""
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var doc struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(line), &doc); err != nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(doc.Status), "in_progress") && strings.TrimSpace(doc.ID) != "" {
			latestID = strings.TrimSpace(doc.ID)
		}
	}
	return latestID
}

func hasInitialPromptArg(args []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-i" || arg == "--interactive" || arg == "-p" || arg == "--prompt" {
			return true
		}
		if strings.HasPrefix(arg, "-i=") || strings.HasPrefix(arg, "-p=") || strings.HasPrefix(arg, "--prompt=") {
			return true
		}
	}
	return false
}

func resolveSysHoldBinary(home, override string) string {
	for _, cand := range []string{
		strings.TrimSpace(override),
		strings.TrimSpace(os.Getenv("AGY_SWAP_SYSHOLD_BIN")),
		strings.TrimSpace(os.Getenv("SYSHOLD_BIN")),
	} {
		if cand != "" {
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				return cand
			}
		}
	}
	if p, err := exec.LookPath("syshold"); err == nil && strings.TrimSpace(p) != "" {
		return p
	}
	if strings.TrimSpace(home) != "" {
		cand := filepath.Join(home, ".local", "bin", "syshold")
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return ""
}

func buildSysHoldPaneStatusArgs(p sysHoldPaneSyncPayload) []string {
	convID := strings.TrimSpace(p.ConvID)
	project := strings.TrimSpace(p.Project)
	if p.Park {
		args := []string{"pane", "status", "--park", "--agent", "agy"}
		if convID != "" {
			args = append(args, "--session", convID)
		}
		if project != "" {
			args = append(args, "--repo", project)
		}
		return append(args, "--", p.PaneID, "done")
	}
	status := mapTurnStateToSysHoldStatus(p.TurnState, p.CleanExit)
	args := []string{"pane", "status"}
	if p.SessionStart && convID != "" && (status == "idle" || status == "working") {
		args = append(args, "--session-start")
	}
	if strings.TrimSpace(p.WaitDetail) != "" && !p.CleanExit {
		args = append(args, "--detail", p.WaitDetail)
	}
	args = append(args, "--agent", "agy")
	if convID != "" {
		args = append(args, "--session", convID)
	}
	if project != "" {
		args = append(args, "--repo", project)
	}
	return append(args, "--", p.PaneID, status)
}

func defaultSysHoldPaneSync(home string) func(context.Context, sysHoldPaneSyncPayload) error {
	return func(ctx context.Context, p sysHoldPaneSyncPayload) error {
		bin := resolveSysHoldBinary(home, "")
		if bin == "" || strings.TrimSpace(p.PaneID) == "" {
			return nil
		}
		args := buildSysHoldPaneStatusArgs(p)
		cmd := exec.CommandContext(ctx, bin, args...)
		out, err := cmd.CombinedOutput()
		if err != nil && p.SessionStart && strings.Contains(string(out), "session-start") {
			fallback := p
			fallback.SessionStart = false
			retryCmd := exec.CommandContext(ctx, bin, buildSysHoldPaneStatusArgs(fallback)...)
			return retryCmd.Run()
		}
		return err
	}
}

type paneCheckpointTracker struct {
	mu               sync.Mutex
	paths            Paths
	pid              int
	mirrorSessionRec bool
	rec              PaneCheckpoint
	launchGen        uint64
	swarm            *swarmActivityProbe
	syncFn           func(context.Context, sysHoldPaneSyncPayload) error
	syncCh           chan sysHoldPaneSyncPayload
	doneCh           chan struct{}
	closeOnce        sync.Once
	closed           bool
	now              func() time.Time
}

func (a *Application) newPaneCheckpointTracker(cwd string, mirrorSessionRec bool) *paneCheckpointTracker {
	pid := os.Getpid()
	paneID, inSysHold := resolveCurrentPaneID(pid)
	var home string
	var paths Paths
	if a != nil {
		paths = a.paths
		home = a.paths.Home
	}
	return newPaneCheckpointTrackerWithDeps(paths, home, pid, paneID, inSysHold, cwd, mirrorSessionRec, defaultSysHoldPaneSync(home), time.Now)
}

func newPaneCheckpointTrackerWithDeps(
	paths Paths,
	home string,
	pid int,
	paneID string,
	inSysHold bool,
	cwd string,
	mirrorSessionRec bool,
	syncFn func(context.Context, sysHoldPaneSyncPayload) error,
	now func() time.Time,
) *paneCheckpointTracker {
	if now == nil {
		now = time.Now
	}
	if pid <= 0 {
		pid = os.Getpid()
	}
	if strings.TrimSpace(paneID) == "" {
		paneID = "pid-" + strconv.Itoa(pid)
	}
	ts := isoTime(now().UTC())
	t := &paneCheckpointTracker{
		paths:            paths,
		pid:              pid,
		mirrorSessionRec: mirrorSessionRec,
		rec: PaneCheckpoint{
			SchemaVersion: paneCheckpointSchemaVersion,
			PaneID:        paneID,
			InSysHold:     inSysHold,
			CWD:           cwd,
			Project:       projectNameForCWD(cwd),
			TBTaskID:      detectActiveTBTaskID(cwd),
			TurnState:     "idle",
			PID:           pid,
			StartedAt:     ts,
			UpdatedAt:     ts,
		},
		swarm:  newSwarmActivityProbe(home, nil),
		syncFn: syncFn,
		now:    now,
	}
	if inSysHold && syncFn != nil {
		t.syncCh = make(chan sysHoldPaneSyncPayload, 1)
		t.doneCh = make(chan struct{})
		go t.runSyncLoop()
	}
	return t
}

func (t *paneCheckpointTracker) runSyncLoop() {
	defer close(t.doneCh)
	var boundConvID string
	var boundLaunchGen uint64
	for payload := range t.syncCh {
		ctx, cancel := context.WithTimeout(context.Background(), sysHoldSyncTimeout)
		if payload.Park {
			_ = t.syncFn(ctx, payload)
			boundConvID = ""
			boundLaunchGen = 0
			cancel()
			continue
		}
		convID := strings.TrimSpace(payload.ConvID)
		needStart := convID != "" && (convID != boundConvID || payload.LaunchGen != boundLaunchGen)
		status := mapTurnStateToSysHoldStatus(payload.TurnState, payload.CleanExit)
		if needStart && status == "waiting" {
			bind := sysHoldPaneSyncPayload{
				PaneID:       payload.PaneID,
				TurnState:    "working",
				ConvID:       payload.ConvID,
				Project:      payload.Project,
				SessionStart: true,
				LaunchGen:    payload.LaunchGen,
			}
			if err := t.syncFn(ctx, bind); err == nil {
				boundConvID = convID
				boundLaunchGen = payload.LaunchGen
			}
			payload.SessionStart = false
			_ = t.syncFn(ctx, payload)
		} else {
			payload.SessionStart = needStart
			if err := t.syncFn(ctx, payload); err == nil && convID != "" {
				boundConvID = convID
				boundLaunchGen = payload.LaunchGen
			}
		}
		cancel()
	}
}

func (t *paneCheckpointTracker) Close() {
	if t == nil {
		return
	}
	t.closeOnce.Do(func() {
		t.mu.Lock()
		t.closed = true
		ch := t.syncCh
		done := t.doneCh
		t.mu.Unlock()
		if ch != nil {
			close(ch)
		}
		if done != nil {
			select {
			case <-done:
			case <-time.After(sysHoldSyncTimeout + 500*time.Millisecond):
			}
		}
	})
}

func (t *paneCheckpointTracker) enqueueSyncLocked(park bool) {
	if t.closed || !t.rec.InSysHold || t.syncCh == nil {
		return
	}
	payload := sysHoldPaneSyncPayload{
		PaneID:     t.rec.PaneID,
		TurnState:  t.rec.TurnState,
		ConvID:     t.rec.ConversationID,
		Project:    t.rec.Project,
		WaitDetail: t.rec.WaitDetail,
		CleanExit:  t.rec.CleanExit,
		Park:       park,
		LaunchGen:  t.launchGen,
	}
	select {
	case t.syncCh <- payload:
	default:
		select {
		case <-t.syncCh:
		default:
		}
		select {
		case t.syncCh <- payload:
		default:
		}
	}
}

func (t *paneCheckpointTracker) persistLocked(syncSysHold, park bool) {
	nowStr := isoTime(t.now().UTC())
	t.rec.UpdatedAt = nowStr
	recCopy := t.rec
	paths := t.paths
	pid := t.pid
	mirror := t.mirrorSessionRec
	if syncSysHold {
		t.enqueueSyncLocked(park)
	}
	_ = WritePaneCheckpoint(paths, recCopy)
	if mirror && pid > 0 {
		_ = UpdateSessionStateFields(paths, pid, func(sr *SessionStateRecord) {
			sr.PaneID = recCopy.PaneID
			if recCopy.ChildPID > 0 {
				sr.ChildPID = recCopy.ChildPID
			}
			if recCopy.ConversationID != "" {
				sr.ConversationID = recCopy.ConversationID
			}
			sr.TurnState = recCopy.TurnState
			sr.HasSubagents = recCopy.HasSubagents
		})
	}
}

func (t *paneCheckpointTracker) RecordChildPID(childPID int) {
	if t == nil || childPID <= 0 {
		return
	}
	t.mu.Lock()
	t.rec.ChildPID = childPID
	t.persistLocked(false, false)
	t.mu.Unlock()
}

func (t *paneCheckpointTracker) RecordLaunch(account, cwd, convID, model string, initialWorking bool) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.launchGen++
	if strings.TrimSpace(account) != "" {
		t.rec.Account = strings.TrimSpace(account)
	}
	if strings.TrimSpace(cwd) != "" {
		t.rec.CWD = cwd
		t.rec.Project = projectNameForCWD(cwd)
		if t.rec.TBTaskID == "" {
			t.rec.TBTaskID = detectActiveTBTaskID(cwd)
		}
	}
	if strings.TrimSpace(convID) != "" {
		t.rec.ConversationID = strings.TrimSpace(convID)
	}
	if strings.TrimSpace(model) != "" {
		t.rec.Model = strings.TrimSpace(model)
	}
	t.rec.CleanExit = false
	t.rec.ParkedByRecover = false
	if initialWorking {
		t.rec.TurnState = "working"
		t.rec.WaitDetail = ""
		t.rec.LastTurnAt = isoTime(t.now().UTC())
	} else {
		t.rec.TurnState = "idle"
	}
	t.refreshSubagentsLocked()
	t.persistLocked(true, false)
	t.mu.Unlock()
}

func (t *paneCheckpointTracker) RecordTurnState(convID, turnState, detail, model string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	normState := normalizeTurnState(turnState)
	convID = strings.TrimSpace(convID)
	detail = strings.TrimSpace(detail)
	model = strings.TrimSpace(model)
	prevState := t.rec.TurnState
	prevConv := t.rec.ConversationID
	prevDetail := t.rec.WaitDetail

	if convID != "" {
		t.rec.ConversationID = convID
	}
	if model != "" {
		t.rec.Model = model
	}
	t.rec.TurnState = normState
	if normState == "waiting_user" {
		t.rec.WaitDetail = detail
	} else {
		t.rec.WaitDetail = ""
	}
	if normState != prevState || (normState == "working" && t.rec.LastTurnAt == "") {
		t.rec.LastTurnAt = isoTime(t.now().UTC())
	}
	t.refreshSubagentsLocked()
	changed := normState != prevState || t.rec.ConversationID != prevConv || t.rec.WaitDetail != prevDetail
	t.persistLocked(changed, false)
	t.mu.Unlock()
}

func (t *paneCheckpointTracker) MarkCleanExit() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.rec.CleanExit = true
	t.rec.TurnState = "idle"
	t.rec.WaitDetail = ""
	t.refreshSubagentsLocked()
	t.persistLocked(true, true)
	t.mu.Unlock()
	t.Close()
}

func (t *paneCheckpointTracker) MarkAbortedExit() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.rec.CleanExit = false
	t.rec.TurnState = "idle"
	t.rec.WaitDetail = ""
	t.refreshSubagentsLocked()
	t.persistLocked(true, true)
	t.mu.Unlock()
	t.Close()
}

func (t *paneCheckpointTracker) refreshSubagentsLocked() {
	if t.swarm == nil || strings.TrimSpace(t.rec.ConversationID) == "" {
		return
	}
	snap := t.swarm.Snapshot(t.rec.ConversationID)
	t.rec.ActiveWorkers = snap.ActiveWorkers
	t.rec.ActiveSubagents = snap.ActiveSubagents
	t.rec.HasSubagents = snap.HasSwarm || snap.ActiveWorkers > 0 || snap.ActiveSubagents > 0 || snap.PausedWorkers > 0
}
