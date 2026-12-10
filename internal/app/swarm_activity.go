package app

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	maxSwarmDrainThresholdPct = 35
	swarmDrainBaseBoostPct    = 8
	swarmDrainPerWorkerPct    = 3
)

// swarmActivityProbe is a cheap, mtime/fingerprint-gated reader of a
// conversation's .system_generated/swarm/members.json and
// .system_generated/subagents/*.json files combined with the live
// swarmWorkerQuotaTracker pause counter.
type swarmActivityProbe struct {
	mu      sync.Mutex
	home    string
	tracker *swarmWorkerQuotaTracker

	lastConvID      string
	primed          bool
	swarmJSONFP     FileFingerprint
	membersFP       FileFingerprint
	subagentsDirFP  FileFingerprint
	subagentFilesFP map[string]FileFingerprint
	cachedHasSwarm  bool
	cachedWorkers   int
	cachedSubagents int
	diskReloadCount int
}

func newSwarmActivityProbe(home string, tracker *swarmWorkerQuotaTracker) *swarmActivityProbe {
	return &swarmActivityProbe{
		home:            strings.TrimSpace(home),
		tracker:         tracker,
		subagentFilesFP: make(map[string]FileFingerprint),
	}
}

// Snapshot returns the current SwarmActivitySnapshot for convID, skipping JSON
// reads whenever swarm.json, members.json, and subagents/*.json fingerprints
// are unchanged since the previous call.
func (p *swarmActivityProbe) Snapshot(convID string) SwarmActivitySnapshot {
	if p == nil {
		return SwarmActivitySnapshot{}
	}
	paused := p.pausedCount()
	convID = strings.TrimSpace(convID)
	if p.home == "" || !isSafeConversationIDSegment(convID) {
		return SwarmActivitySnapshot{PausedWorkers: paused}
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.lastConvID != convID {
		p.lastConvID = convID
		p.primed = false
		p.swarmJSONFP = FileFingerprint{}
		p.membersFP = FileFingerprint{}
		p.subagentsDirFP = FileFingerprint{}
		p.subagentFilesFP = make(map[string]FileFingerprint)
		p.cachedHasSwarm = false
		p.cachedWorkers = 0
		p.cachedSubagents = 0
	}

	sysDir := swarmSystemGeneratedDir(p.home, convID)
	swarmJSONPath := filepath.Join(sysDir, "swarm", "swarm.json")
	membersPath := filepath.Join(sysDir, "swarm", "members.json")
	subagentsDir := filepath.Join(sysDir, "subagents")

	swarmFP := StatFingerprint(swarmJSONPath)
	membersFP := StatFingerprint(membersPath)
	subDirFP := StatFingerprint(subagentsDir)

	changed := !p.primed ||
		!swarmFP.Equal(p.swarmJSONFP) ||
		!membersFP.Equal(p.membersFP) ||
		!subDirFP.Equal(p.subagentsDirFP)

	if !changed && subDirFP.Exists {
		for path, prevFP := range p.subagentFilesFP {
			if !StatFingerprint(path).Equal(prevFP) {
				changed = true
				break
			}
		}
	}

	if changed {
		p.reloadLocked(swarmFP, membersFP, subDirFP, membersPath, subagentsDir)
	}

	return SwarmActivitySnapshot{
		ActiveWorkers:   p.cachedWorkers,
		ActiveSubagents: p.cachedSubagents,
		PausedWorkers:   paused,
		HasSwarm:        p.cachedHasSwarm,
	}
}

func (p *swarmActivityProbe) reloadLocked(
	swarmFP, membersFP, subDirFP FileFingerprint,
	membersPath, subagentsDir string,
) {
	p.diskReloadCount++
	p.primed = true
	p.swarmJSONFP = swarmFP
	p.membersFP = membersFP
	p.subagentsDirFP = subDirFP

	memberConvIDs := map[string]bool{}
	activeWorkers := 0
	memberCount := 0
	if membersFP.Exists {
		if raw, err := readBoundedRegularFile(membersPath, maxSwarmMetaBytes); err == nil {
			members := parseSwarmMembersJSON(raw, nil)
			memberCount = len(members)
			for _, m := range members {
				if id := lowerASCII(strings.TrimSpace(m.ConversationID)); id != "" {
					memberConvIDs[id] = true
				}
				if isSwarmCoordinatorMember(m) || isSwarmAuxMember(m) || isSwarmKilledMember(m) {
					continue
				}
				if isSwarmWorkingMember(m) {
					activeWorkers++
				}
			}
		}
	}

	nextSubFPs := make(map[string]FileFingerprint)
	activeSubagents := 0
	if subDirFP.Exists {
		if entries, err := os.ReadDir(subagentsDir); err == nil {
			seenSubConv := map[string]bool{}
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() || !strings.HasSuffix(lowerASCII(name), ".json") {
					continue
				}
				fullPath := filepath.Join(subagentsDir, name)
				nextSubFPs[fullPath] = StatFingerprint(fullPath)
				raw, readErr := readBoundedRegularFile(fullPath, maxSubagentMetaBytes)
				if readErr != nil {
					continue
				}
				rec, ok := parseSubagentJSON(raw, name, nil)
				if !ok {
					continue
				}
				cid := lowerASCII(strings.TrimSpace(rec.ConversationID))
				if cid != "" {
					if memberConvIDs[cid] || seenSubConv[cid] {
						continue
					}
					seenSubConv[cid] = true
				}
				if isSubagentAlive(rec.State) {
					activeSubagents++
				}
			}
		}
	}

	p.subagentFilesFP = nextSubFPs
	p.cachedHasSwarm = swarmFP.Exists || (membersFP.Exists && memberCount > 0)
	p.cachedWorkers = activeWorkers
	p.cachedSubagents = activeSubagents
}

func (p *swarmActivityProbe) pausedCount() int {
	if p == nil || p.tracker == nil {
		return 0
	}
	return p.tracker.PausedWorkers()
}

// hasSwarmDrainWork reports whether the session has active or paused swarm work
// that warrants running Stage 1/2 drain before compacting or swapping. Standalone
// subagents outside a swarm do not qualify.
func hasSwarmDrainWork(snap SwarmActivitySnapshot) bool {
	return snap.ActiveWorkers > 0 || (snap.HasSwarm && snap.ActiveSubagents > 0) || snap.PausedWorkers > 0
}

// computeSwarmDrainThresholdPct raises the proactive pre-compact quota
// threshold when active swarm workers or swarm subagents are in flight so the
// coordinator has enough remaining headroom to drain cleanly before swapping.
func computeSwarmDrainThresholdPct(basePreCompactPct int, snap SwarmActivitySnapshot) int {
	if !snap.HasSwarm && snap.ActiveWorkers <= 0 {
		return basePreCompactPct
	}
	active := max(0, snap.ActiveWorkers) + max(0, snap.ActiveSubagents)
	if active == 0 {
		return basePreCompactPct
	}
	if basePreCompactPct >= maxSwarmDrainThresholdPct {
		return basePreCompactPct
	}
	boosted := max(basePreCompactPct+swarmDrainBaseBoostPct, basePreCompactPct+swarmDrainPerWorkerPct*active)
	return min(maxSwarmDrainThresholdPct, boosted)
}

func swarmSystemGeneratedDir(home, convID string) string {
	home = strings.TrimSpace(home)
	convID = strings.TrimSpace(convID)
	if home == "" || !isSafeConversationIDSegment(convID) {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated")
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return nil, fmt.Errorf("not a regular non-symlink file: %s", filepath.Base(path))
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, fmt.Errorf("file exceeds size limit (%d > %d)", info.Size(), maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if maxBytes > 0 {
		return io.ReadAll(io.LimitReader(f, maxBytes))
	}
	return io.ReadAll(f)
}

func parseSwarmMembersJSON(raw []byte, set *HandoffRedactionSet) []SwarmMemberRecord {
	var decoded any
	if json.Unmarshal(raw, &decoded) != nil || decoded == nil {
		return nil
	}
	collectJSONIDsIntoSet(decoded, set)

	var entries []map[string]any
	switch typed := decoded.(type) {
	case []any:
		for _, elem := range typed {
			if m := getMap(elem); m != nil {
				entries = append(entries, m)
			}
		}
	case map[string]any:
		foundList := false
		sawWrapperKey := false
		for _, k := range []string{"members", "roster", "agents", "workers"} {
			if _, exists := typed[k]; exists {
				sawWrapperKey = true
			}
			if list := getSlice(typed[k]); len(list) > 0 {
				foundList = true
				for _, elem := range list {
					if m := getMap(elem); m != nil {
						entries = append(entries, m)
					}
				}
				break
			}
			if nested := getMap(typed[k]); len(nested) > 0 {
				foundList = true
				entries = appendNamedMemberMapEntries(entries, nested)
				break
			}
		}
		if !foundList && !sawWrapperKey {
			entries = appendNamedMemberMapEntries(entries, typed)
		}
	}

	members := make([]SwarmMemberRecord, 0, len(entries))
	for _, m := range entries {
		rec := decodeSwarmMemberMap(m, set)
		if rec.Name == "" && rec.ConversationID == "" {
			continue
		}
		members = append(members, rec)
	}
	sort.Slice(members, func(i, j int) bool {
		ci, cj := isSwarmCoordinatorMember(members[i]), isSwarmCoordinatorMember(members[j])
		if ci != cj {
			return ci
		}
		li, lj := lowerASCII(members[i].Name), lowerASCII(members[j].Name)
		if li != lj {
			return li < lj
		}
		return members[i].ConversationID < members[j].ConversationID
	})
	return members
}

func appendNamedMemberMapEntries(entries []map[string]any, raw map[string]any) []map[string]any {
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		m := getMap(raw[k])
		if m == nil {
			continue
		}
		if firstNonEmptyText(m["name"], m["member_name"], m["memberName"], m["id"]) == "" {
			cloned := make(map[string]any, len(m)+1)
			for mk, mv := range m {
				cloned[mk] = mv
			}
			cloned["name"] = k
			entries = append(entries, cloned)
			continue
		}
		entries = append(entries, m)
	}
	return entries
}

func decodeSwarmMemberMap(m map[string]any, set *HandoffRedactionSet) SwarmMemberRecord {
	rec := SwarmMemberRecord{
		Name:           firstNonEmptyText(m["name"], m["member_name"], m["memberName"], m["id"]),
		Role:           firstNonEmptyText(m["role"], m["type"]),
		ConversationID: firstNonEmptyText(m["conversation_id"], m["conversationId"], m["conv_id"]),
		Status:         firstNonEmptyText(m["status"], m["state"]),
		WakeMode:       firstNonEmptyText(m["wake_mode"], m["wakeMode"]),
		LastReadSeq:    extractPositiveIntArg(m, "last_read_seq", "lastReadSeq", "read_seq", "readSeq"),
		WorkspaceMode:  firstNonEmptyText(m["workspace_mode"], m["workspaceMode"]),
		Model:          firstNonEmptyText(m["model"]),
		Brief:          firstNonEmptyText(m["brief"], m["assignment"], m["scope"]),
	}
	if b, ok := m["killed"].(bool); ok && b {
		rec.Killed = true
	}

	switch ws := m["workspace"].(type) {
	case string:
		trimmed := strings.TrimSpace(ws)
		if trimmed != "" {
			switch lowerASCII(trimmed) {
			case "inherit", "share", "branch":
				if rec.WorkspaceMode == "" {
					rec.WorkspaceMode = lowerASCII(trimmed)
				}
			default:
				rec.Workspace = trimmed
			}
		}
	case map[string]any:
		rec.Workspace = firstNonEmptyText(ws["path"], ws["dir"], ws["root"], ws["uri"])
		if rec.WorkspaceMode == "" {
			rec.WorkspaceMode = firstNonEmptyText(ws["mode"], ws["type"])
		}
	}
	if rec.Workspace == "" {
		rec.Workspace = firstNonEmptyText(m["workspace_dir"], m["workspaceDir"], m["workspace_path"], m["workspacePath"], m["worktree"], m["worktree_path"], m["worktreePath"])
	}
	for _, key := range []string{"workspace_uris", "workspaceUris"} {
		for _, elem := range getSlice(m[key]) {
			if s, ok := elem.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					rec.WorkspaceURIs = append(rec.WorkspaceURIs, trimmed)
					collectUUIDsIntoSet(trimmed, set)
				}
			}
		}
	}

	if rec.ConversationID != "" {
		addRedactionUUID(set, rec.ConversationID)
	}
	if rec.Workspace != "" {
		collectUUIDsIntoSet(rec.Workspace, set)
	}
	if rec.Role == "" && isSwarmCoordinatorMember(rec) {
		rec.Role = "coordinator"
	}
	return rec
}

func isSwarmCoordinatorMember(m SwarmMemberRecord) bool {
	name := lowerASCII(strings.TrimSpace(m.Name))
	role := lowerASCII(strings.TrimSpace(m.Role))
	return name == "coordinator" || strings.HasPrefix(name, "coordinator-") || role == "coordinator"
}

func isSwarmMonitorMember(m SwarmMemberRecord) bool {
	name := lowerASCII(strings.TrimSpace(m.Name))
	role := lowerASCII(strings.TrimSpace(m.Role))
	return name == "monitor" || strings.HasPrefix(name, "monitor-") || role == "monitor"
}

func isSwarmAuxMember(m SwarmMemberRecord) bool {
	if isSwarmMonitorMember(m) {
		return true
	}
	name := lowerASCII(strings.TrimSpace(m.Name))
	role := lowerASCII(strings.TrimSpace(m.Role))
	return name == "narrator" || strings.HasPrefix(name, "narrator-") || role == "narrator"
}

func isSwarmKilledMember(m SwarmMemberRecord) bool {
	if m.Killed {
		return true
	}
	return lowerASCII(strings.TrimSpace(m.Status)) == "killed" || lowerASCII(strings.TrimSpace(m.WakeMode)) == "killed"
}

func isSwarmWorkingMember(m SwarmMemberRecord) bool {
	wm := lowerASCII(strings.TrimSpace(m.WakeMode))
	st := lowerASCII(strings.TrimSpace(m.Status))
	return wm == "working" || st == "working" || st == "running" || st == "active"
}

func isSwarmDoneStatus(status string) bool {
	switch lowerASCII(strings.TrimSpace(status)) {
	case "done", "completed", "finished":
		return true
	default:
		return false
	}
}
