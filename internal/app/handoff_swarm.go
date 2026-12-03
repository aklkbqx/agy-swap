package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	maxSwarmMetaBytes       = 1 * 1024 * 1024
	maxSwarmBoardReadBytes  = 4 * 1024 * 1024
	maxSwarmBoardTier2Posts = 40
	maxSwarmBoardPostBytes  = 4 * 1024
	maxSwarmBoardTotalBytes = 48 * 1024
)

var (
	handoffUUIDRE = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
)

// SessionOrchestrationHints carries lightweight orchestration state harvested
// from .system_generated/{swarm,subagents,tasks,messages} and isolated
// worktrees so same-account --resume revive and cross-account handoff briefs
// know exactly what was in flight.
type SessionOrchestrationHints struct {
	SwarmActive           bool
	CoordLastReadSeq      int
	MonitorName           string
	UnfinishedWorkers     []string
	AliveSubagents        int
	InterruptedTasks      int
	DirtyWorktreeBranches []string
	UndeliveredCount      int
}

// SessionOrchestrationResult is the composite output of
// HarvestSessionOrchestration ready to wire into Tier-1 handoff briefs and
// Tier-2 redacted context bundles.
type SessionOrchestrationResult struct {
	Hints         SessionOrchestrationHints
	Tier1Markdown string
	Tier2Markdown string
	StagedPatches []string
	Active        bool
}

// SwarmMemberRecord represents one member parsed from swarm/members.json,
// optionally enriched with workspace URIs and child transcript progress.
type SwarmMemberRecord struct {
	Name              string
	Role              string
	ConversationID    string
	Status            string
	WakeMode          string
	LastReadSeq       int
	Workspace         string
	WorkspaceMode     string
	WorkspaceURIs     []string
	Model             string
	Brief             string
	Killed            bool
	LastAssignedSeq   int
	LastDoneSeq       int
	DoneSummary       string
	LastPost          string
	Unfinished        bool
	UnfinishedReasons []string
	TranscriptDigest  ChildTranscriptDigest
}

// SwarmBoardPost represents one line parsed from swarm/board.jsonl.
type SwarmBoardPost struct {
	Seq            int
	Agent          string
	Text           string
	Time           string
	Kind           string
	RequestID      string
	SwarmID        string
	ConversationID string
}

// SwarmCompletedItem captures a finished [done] post from board.jsonl so
// Account B never repeats already-completed work.
type SwarmCompletedItem struct {
	Seq     int
	Agent   string
	Summary string
}

// SwarmHarvestState holds the parsed and analyzed state of
// .system_generated/swarm/{swarm.json,plan.json,members.json,board.jsonl}.
type SwarmHarvestState struct {
	SwarmJSONExists   bool
	SwarmID           string
	Title             string
	Goal              string
	HeadSeq           int
	CoordLastReadSeq  int
	MonitorName       string
	SwarmActive       bool
	Members           []SwarmMemberRecord
	Posts             []SwarmBoardPost
	CompletedItems    []SwarmCompletedItem
	UnfinishedWorkers []string
}

func addRedactionUUID(set *HandoffRedactionSet, id string) {
	if set == nil {
		return
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	set.UUIDs = append(set.UUIDs, id)
}

func collectUUIDsIntoSet(text string, set *HandoffRedactionSet) {
	if set == nil || text == "" {
		return
	}
	for _, match := range handoffUUIDRE.FindAllString(text, -1) {
		addRedactionUUID(set, match)
	}
}

func collectJSONIDsIntoSet(v any, set *HandoffRedactionSet) {
	if set == nil || v == nil {
		return
	}
	switch typed := v.(type) {
	case map[string]any:
		for k, val := range typed {
			key := lowerASCII(strings.TrimSpace(k))
			if s, ok := val.(string); ok {
				s = strings.TrimSpace(s)
				if s == "" {
					continue
				}
				switch key {
				case "swarm_id", "swarmid",
					"conversation_id", "conversationid",
					"coordinator_conversation_id", "coordinatorconversationid",
					"root_conversation_id", "rootconversationid",
					"parent_conversation_id", "parentconversationid",
					"request_id", "requestid",
					"worktree_id", "worktreeid",
					"message_id", "messageid":
					if len(s) >= minRedactionLiteralLen {
						addRedactionUUID(set, s)
					}
					collectUUIDsIntoSet(s, set)
				case "id", "sender", "recipient", "member_id", "memberid", "agent_id", "agentid", "workspace", "workspace_dir", "workspacedir", "workspace_path", "workspacepath":
					collectUUIDsIntoSet(s, set)
				}
				continue
			}
			collectJSONIDsIntoSet(val, set)
		}
	case []any:
		for _, elem := range typed {
			if s, ok := elem.(string); ok {
				collectUUIDsIntoSet(s, set)
				continue
			}
			collectJSONIDsIntoSet(elem, set)
		}
	}
}

func harvestSwarmState(home, convID string, set *HandoffRedactionSet) SwarmHarvestState {
	var state SwarmHarvestState
	sysDir := swarmSystemGeneratedDir(home, convID)
	if sysDir == "" {
		return state
	}
	addRedactionUUID(set, convID)

	swarmDir := filepath.Join(sysDir, "swarm")
	swarmJSONPath := filepath.Join(swarmDir, "swarm.json")
	if raw, err := readBoundedRegularFile(swarmJSONPath, maxSwarmMetaBytes); err == nil {
		state.SwarmJSONExists = true
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil && obj != nil {
			collectJSONIDsIntoSet(obj, set)
			state.SwarmID = firstNonEmptyText(obj["swarm_id"], obj["swarmId"], obj["id"])
			state.Title = firstNonEmptyText(obj["title"], obj["name"])
			state.HeadSeq = max(state.HeadSeq, extractPositiveIntArg(obj, "head", "head_seq", "headSeq", "last_seq", "lastSeq"))
			if goal := firstNonEmptyText(obj["goal"], obj["summary"]); goal != "" {
				state.Goal = goal
			}
		}
	}

	planPath := filepath.Join(swarmDir, "plan.json")
	if raw, err := readBoundedRegularFile(planPath, maxSwarmMetaBytes); err == nil {
		if goal := parseSwarmPlanJSON(raw, set); goal != "" {
			state.Goal = goal
		}
	}

	membersPath := filepath.Join(swarmDir, "members.json")
	if raw, err := readBoundedRegularFile(membersPath, maxSwarmMetaBytes); err == nil {
		state.Members = parseSwarmMembersJSON(raw, set)
	}

	boardPath := filepath.Join(swarmDir, "board.jsonl")
	posts, maxSeq := parseSwarmBoardJSONL(boardPath, set)
	state.Posts = posts
	if maxSeq > state.HeadSeq {
		state.HeadSeq = maxSeq
	}

	analyzeSwarmState(&state)
	return state
}

func parseSwarmPlanJSON(raw []byte, set *HandoffRedactionSet) string {
	var decoded any
	if json.Unmarshal(raw, &decoded) != nil {
		return ""
	}
	collectJSONIDsIntoSet(decoded, set)
	switch typed := decoded.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		var parts []string
		if title := firstNonEmptyText(typed["title"], typed["goal"], typed["summary"], typed["objective"], typed["description"], typed["plan"]); title != "" {
			parts = append(parts, title)
		}
		if summary := firstNonEmptyText(typed["summary"], typed["description"]); summary != "" && (len(parts) == 0 || summary != parts[0]) {
			parts = append(parts, summary)
		}
		for _, listKey := range []string{"items", "tasks", "milestones", "steps"} {
			items := getSlice(typed[listKey])
			if len(items) == 0 {
				continue
			}
			var bullets []string
			for _, item := range items {
				if s, ok := item.(string); ok {
					if trimmed := strings.TrimSpace(s); trimmed != "" {
						bullets = append(bullets, "- "+trimmed)
					}
					continue
				}
				if m := getMap(item); m != nil {
					txt := firstNonEmptyText(m["title"], m["name"], m["goal"], m["description"], m["summary"])
					if txt == "" {
						continue
					}
					if st := strings.TrimSpace(firstNonEmptyText(m["status"], m["state"])); st != "" {
						bullets = append(bullets, fmt.Sprintf("- [%s] %s", st, txt))
					} else {
						bullets = append(bullets, "- "+txt)
					}
				}
				if len(bullets) >= 8 {
					break
				}
			}
			if len(bullets) > 0 {
				parts = append(parts, strings.Join(bullets, "\n"))
				break
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func parseSwarmBoardJSONL(path string, set *HandoffRedactionSet) ([]SwarmBoardPost, int) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return nil, 0
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0
	}
	defer func() { _ = f.Close() }()

	if info.Size() > maxSwarmBoardReadBytes {
		if _, seekErr := f.Seek(info.Size()-maxSwarmBoardReadBytes, io.SeekStart); seekErr == nil {
			skipReader := bufio.NewReaderSize(f, 64*1024)
			_, _ = skipReader.ReadBytes('\n')
			return scanSwarmBoardReader(skipReader, set)
		}
	}
	return scanSwarmBoardReader(bufio.NewReaderSize(f, 64*1024), set)
}

func scanSwarmBoardReader(reader *bufio.Reader, set *HandoffRedactionSet) ([]SwarmBoardPost, int) {
	var posts []SwarmBoardPost
	maxSeq := 0
	for {
		line, readErr := readTranscriptLine(reader, maxTranscriptLineBytes)
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			var obj map[string]any
			if json.Unmarshal([]byte(trimmed), &obj) == nil && obj != nil {
				collectJSONIDsIntoSet(obj, set)
				post := SwarmBoardPost{
					Seq:            extractPositiveIntArg(obj, "seq", "sequence", "id"),
					Agent:          firstNonEmptyText(obj["agent"], obj["sender"], obj["author"], obj["from"]),
					Text:           firstNonEmptyText(obj["text"], obj["body"], obj["message"], obj["content"]),
					Time:           firstNonEmptyText(obj["time"], obj["timestamp"], obj["created_at"], obj["createdAt"]),
					Kind:           firstNonEmptyText(obj["kind"], obj["type"]),
					RequestID:      firstNonEmptyText(obj["request_id"], obj["requestId"]),
					SwarmID:        firstNonEmptyText(obj["swarm_id"], obj["swarmId"]),
					ConversationID: firstNonEmptyText(obj["conversation_id"], obj["conversationId"]),
				}
				if post.RequestID != "" {
					addRedactionUUID(set, post.RequestID)
				}
				if post.SwarmID != "" {
					addRedactionUUID(set, post.SwarmID)
				}
				if post.ConversationID != "" {
					addRedactionUUID(set, post.ConversationID)
				}
				if post.Seq > maxSeq {
					maxSeq = post.Seq
				}
				if post.Agent != "" || post.Text != "" {
					posts = append(posts, post)
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	return posts, maxSeq
}

func analyzeSwarmState(state *SwarmHarvestState) {
	if state == nil {
		return
	}
	memberIdxByName := make(map[string]int, len(state.Members))
	for i := range state.Members {
		m := &state.Members[i]
		nameKey := lowerASCII(strings.TrimSpace(m.Name))
		if nameKey != "" {
			memberIdxByName[nameKey] = i
		}
		if isSwarmCoordinatorMember(*m) && m.LastReadSeq > state.CoordLastReadSeq {
			state.CoordLastReadSeq = m.LastReadSeq
		}
		if state.MonitorName == "" && !isSwarmKilledMember(*m) && isSwarmMonitorMember(*m) {
			state.MonitorName = strings.TrimSpace(m.Name)
		}
	}

	for _, post := range state.Posts {
		agentKey := lowerASCII(strings.TrimSpace(post.Agent))
		if idx, ok := memberIdxByName[agentKey]; ok {
			state.Members[idx].LastPost = post.Text
		}
		if boardPostIsDone(post.Text) {
			summary := extractDoneSummary(post.Text)
			state.CompletedItems = append(state.CompletedItems, SwarmCompletedItem{
				Seq:     post.Seq,
				Agent:   post.Agent,
				Summary: summary,
			})
			if idx, ok := memberIdxByName[agentKey]; ok && post.Seq >= state.Members[idx].LastDoneSeq {
				state.Members[idx].LastDoneSeq = post.Seq
				state.Members[idx].DoneSummary = summary
			}
		}
		for i := range state.Members {
			m := &state.Members[i]
			if isSwarmCoordinatorMember(*m) || isSwarmAuxMember(*m) {
				continue
			}
			mKey := lowerASCII(strings.TrimSpace(m.Name))
			if mKey == "" || mKey == agentKey {
				continue
			}
			if boardPostAssignsWorker(post, m.Name) {
				if post.Seq >= m.LastAssignedSeq {
					m.LastAssignedSeq = post.Seq
				}
				if m.Brief == "" && (strings.EqualFold(post.Kind, "brief") || post.Seq == m.LastAssignedSeq) {
					m.Brief = post.Text
				}
			}
		}
	}

	var unfinished []string
	for i := range state.Members {
		m := &state.Members[i]
		if isSwarmCoordinatorMember(*m) || isSwarmAuxMember(*m) || isSwarmKilledMember(*m) {
			continue
		}
		var reasons []string
		if isSwarmWorkingMember(*m) {
			reasons = append(reasons, "working")
		}
		noDone := false
		if m.LastAssignedSeq > 0 {
			noDone = m.LastDoneSeq < m.LastAssignedSeq
		} else {
			noDone = m.LastDoneSeq == 0 && !isSwarmDoneStatus(m.Status)
		}
		// Workers parked after posting [done] (mentions_only:true) legitimately
		// have LastReadSeq < HeadSeq as sibling workers finish later; only flag
		// unread messages when the worker is still unfinished or has an unread
		// assignment addressed to it.
		if state.HeadSeq > 0 && m.LastReadSeq < state.HeadSeq && (noDone || m.LastAssignedSeq > m.LastReadSeq) {
			reasons = append(reasons, fmt.Sprintf("unread #%d<#%d", m.LastReadSeq, state.HeadSeq))
		}
		if noDone {
			reasons = append(reasons, "no [done] since brief")
		}
		if len(reasons) > 0 {
			m.Unfinished = true
			m.UnfinishedReasons = reasons
			if strings.TrimSpace(m.Name) != "" {
				unfinished = append(unfinished, strings.TrimSpace(m.Name))
			}
		}
	}

	state.UnfinishedWorkers = unfinished
	state.SwarmActive = state.SwarmJSONExists && len(unfinished) > 0
}

func boardPostAssignsWorker(post SwarmBoardPost, memberName string) bool {
	if strings.EqualFold(strings.TrimSpace(post.Kind), "brief") {
		return boardPostMentionsAgent(post.Text, memberName)
	}
	if boardPostIsDone(post.Text) {
		return false
	}
	if lowerASCII(strings.TrimSpace(post.Agent)) == "coordinator" {
		return boardPostMentionsAgent(post.Text, memberName) || boardPostMentionsAgent(post.Text, "all")
	}
	return boardPostAddressesAgent(post.Text, memberName)
}

// boardPostAddressesAgent reports whether post text directly addresses @name
// at the beginning of the message (or a leading @mention cluster), rather than
// referencing @name casually mid-sentence in a peer summary.
func boardPostAddressesAgent(text, name string) bool {
	needle := "@" + lowerASCII(strings.TrimSpace(name))
	if len(needle) <= 1 {
		return false
	}
	rest := lowerASCII(strings.TrimSpace(text))
	for rest != "" {
		if !strings.HasPrefix(rest, "@") {
			return false
		}
		end := 1
		for end < len(rest) && isMentionIdentChar(rest[end]) {
			end++
		}
		tok := rest[:end]
		if tok == needle {
			return true
		}
		rest = strings.TrimLeft(rest[end:], " \t,:")
	}
	return false
}

func boardPostIsDone(text string) bool {
	return strings.Contains(lowerASCII(text), "[done]")
}

func extractDoneSummary(text string) string {
	lower := lowerASCII(text)
	idx := strings.Index(lower, "[done]")
	if idx < 0 {
		return strings.TrimSpace(text)
	}
	rest := strings.TrimSpace(text[idx+len("[done]"):])
	if rest == "" {
		return strings.TrimSpace(text)
	}
	return rest
}

func boardPostMentionsAgent(text, name string) bool {
	needle := "@" + lowerASCII(strings.TrimSpace(name))
	if len(needle) <= 1 || text == "" {
		return false
	}
	hay := lowerASCII(text)
	pos := 0
	for {
		idx := strings.Index(hay[pos:], needle)
		if idx < 0 {
			return false
		}
		abs := pos + idx
		beforeOK := abs == 0 || !isMentionIdentChar(hay[abs-1])
		end := abs + len(needle)
		afterOK := end >= len(hay) || !isMentionIdentChar(hay[end])
		if beforeOK && afterOK {
			return true
		}
		pos = abs + len(needle)
	}
}

func isMentionIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

// RenderSwarmTier1Blueprint renders the compact Tier-1 Swarm Rehydration
// Blueprint (Goal, Roster table, Completed [done] items, and Unfinished
// workers to re-add) scrubbed with set and verified via CanaryScanRendered.
func RenderSwarmTier1Blueprint(state SwarmHarvestState, set HandoffRedactionSet) string {
	if !state.SwarmJSONExists && len(state.Members) == 0 && len(state.CompletedItems) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n## Swarm Rehydration Blueprint\n")

	if title := RedactHandoffTextWithSet(state.Title, set); title != "" {
		sb.WriteString("- **Swarm:** " + truncateRunes(singleLineSummary(title), 180) + "\n")
	}
	if goal := RedactHandoffTextWithSet(state.Goal, set); goal != "" {
		sb.WriteString("\n### Goal\n" + truncateRunes(goal, 1200) + "\n")
	}

	if len(state.Members) > 0 {
		sb.WriteString("\n### Roster\n")
		sb.WriteString("| Member | Role | Status | Workspace |\n")
		sb.WriteString("| --- | --- | --- | --- |\n")
		for _, m := range state.Members {
			name := sanitizeTableCell(RedactHandoffTextWithSet(m.Name, set))
			if name == "" {
				name = "member"
			}
			role := sanitizeTableCell(RedactHandoffTextWithSet(m.Role, set))
			if role == "" {
				role = "worker"
			}
			status := formatMemberTableStatus(m)
			wsMode := formatMemberWorkspaceMode(m)
			fmt.Fprintf(&sb, "| `%s` | %s | %s | %s |\n", name, role, status, wsMode)
		}
	}

	if len(state.CompletedItems) > 0 {
		sb.WriteString("\n### Completed `[done]` Items (Do Not Redo)\n")
		start := 0
		if len(state.CompletedItems) > 12 {
			start = len(state.CompletedItems) - 12
		}
		for _, item := range state.CompletedItems[start:] {
			agent := RedactHandoffTextWithSet(item.Agent, set)
			if agent == "" {
				agent = "worker"
			}
			summary := singleLineSummary(RedactHandoffTextWithSet(item.Summary, set))
			summary = truncateRunes(summary, 300)
			if item.Seq > 0 {
				fmt.Fprintf(&sb, "- **%s** (#%d): %s\n", agent, item.Seq, summary)
			} else {
				fmt.Fprintf(&sb, "- **%s**: %s\n", agent, summary)
			}
		}
	}

	var unfinishedMembers []SwarmMemberRecord
	for _, m := range state.Members {
		if m.Unfinished {
			unfinishedMembers = append(unfinishedMembers, m)
		}
	}
	if len(unfinishedMembers) > 0 {
		sb.WriteString("\n### Unfinished Workers to Re-`add`\n")
		for _, m := range unfinishedMembers {
			name := RedactHandoffTextWithSet(m.Name, set)
			wsMode := formatMemberWorkspaceMode(m)
			reasons := strings.Join(m.UnfinishedReasons, ", ")
			fmt.Fprintf(&sb, "- **`%s`** (workspace: `%s`, state: %s)\n", name, wsMode, reasons)
			if brief := singleLineSummary(RedactHandoffTextWithSet(m.Brief, set)); brief != "" {
				sb.WriteString("  - Scope: " + truncateRunes(brief, 400) + "\n")
			}
			if lastPost := singleLineSummary(RedactHandoffTextWithSet(m.LastPost, set)); lastPost != "" && !boardPostIsDone(m.LastPost) {
				sb.WriteString("  - Latest board note: " + truncateRunes(lastPost, 300) + "\n")
			}
			appendDigestTier1Bullets(&sb, m.TranscriptDigest, set)
		}
	}

	clean, _ := CanaryScanRendered(sb.String(), set)
	return clean
}

func formatMemberTableStatus(m SwarmMemberRecord) string {
	switch {
	case isSwarmKilledMember(m):
		return "killed"
	case isSwarmWorkingMember(m):
		return "working"
	case m.LastDoneSeq > 0 && !m.Unfinished:
		return "done"
	case strings.TrimSpace(m.Status) != "":
		return sanitizeTableCell(lowerASCII(strings.TrimSpace(m.Status)))
	case strings.TrimSpace(m.WakeMode) != "":
		return sanitizeTableCell(lowerASCII(strings.TrimSpace(m.WakeMode)))
	default:
		return "waiting"
	}
}

func formatMemberWorkspaceMode(m SwarmMemberRecord) string {
	mode := lowerASCII(strings.TrimSpace(m.WorkspaceMode))
	switch mode {
	case "inherit", "share", "branch":
		return mode
	}
	if strings.TrimSpace(m.Workspace) != "" || len(m.WorkspaceURIs) > 0 {
		return "isolated"
	}
	return "inherit"
}

func sanitizeTableCell(s string) string {
	s = singleLineSummary(s)
	s = strings.ReplaceAll(s, "|", "/")
	return strings.TrimSpace(s)
}

func singleLineSummary(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// RenderSwarmTier2Board renders the newest 40 redacted board posts (each
// capped at 4 KB, total capped at 48 KB) with zero swarm_id, request_id, or
// session/worker UUIDs.
func RenderSwarmTier2Board(posts []SwarmBoardPost, set HandoffRedactionSet) string {
	if len(posts) == 0 {
		return ""
	}
	start := 0
	if len(posts) > maxSwarmBoardTier2Posts {
		start = len(posts) - maxSwarmBoardTier2Posts
	}
	tail := posts[start:]

	rendered := make([]string, 0, len(tail))
	for _, post := range tail {
		agent := RedactHandoffTextWithSet(post.Agent, set)
		if agent == "" {
			agent = "member"
		}
		body := RedactHandoffTextWithSet(post.Text, set)
		if body == "" {
			continue
		}
		if len(body) > maxSwarmBoardPostBytes {
			body = truncateUTF8(body, maxSwarmBoardPostBytes-16) + "\n[...truncated]"
		}
		var pb strings.Builder
		if post.Seq > 0 {
			fmt.Fprintf(&pb, "\n### #%d — %s", post.Seq, agent)
		} else {
			fmt.Fprintf(&pb, "\n### %s", agent)
		}
		if kind := lowerASCII(strings.TrimSpace(post.Kind)); kind != "" && kind != "message" {
			fmt.Fprintf(&pb, " [%s]", kind)
		}
		pb.WriteString("\n" + body + "\n")
		entry := pb.String()
		if len(entry) > maxSwarmBoardPostBytes+128 {
			entry = truncateUTF8(entry, maxSwarmBoardPostBytes+112) + "\n[...truncated]\n"
		}
		rendered = append(rendered, entry)
	}
	if len(rendered) == 0 {
		return ""
	}

	const header = "\n## Swarm Board Tail\n"
	budget := maxSwarmBoardTotalBytes - len(header)
	if budget <= 0 {
		return ""
	}
	// Keep newest posts first when enforcing the 48 KB total cap.
	kept := make([]string, 0, len(rendered))
	used := 0
	for i := len(rendered) - 1; i >= 0; i-- {
		if used+len(rendered[i]) > budget {
			if len(kept) == 0 && budget > 64 {
				kept = append(kept, truncateUTF8(rendered[i], budget-18)+"\n[...truncated]\n")
			}
			break
		}
		kept = append(kept, rendered[i])
		used += len(rendered[i])
	}
	var sb strings.Builder
	sb.WriteString(header)
	for i := len(kept) - 1; i >= 0; i-- {
		sb.WriteString(kept[i])
	}
	clean, _ := CanaryScanRendered(sb.String(), set)
	if len(clean) > maxSwarmBoardTotalBytes {
		clean = truncateUTF8(clean, maxSwarmBoardTotalBytes)
	}
	return clean
}

// DetectSessionOrchestrationHints performs a lightweight stat/JSON inspection
// of .system_generated/{swarm,subagents,tasks,messages} and isolated worktrees
// for same-account --resume revive prompts without scanning child transcripts
// or staging patches.
func DetectSessionOrchestrationHints(home, convID, cwd string) SessionOrchestrationHints {
	var hints SessionOrchestrationHints
	if strings.TrimSpace(home) == "" || !isSafeConversationIDSegment(convID) {
		return hints
	}

	swarmState := harvestSwarmState(home, convID, nil)
	members, subagents := harvestSubagentMetadata(home, convID, swarmState.Members, nil)
	swarmState.Members = members

	hints.SwarmActive = swarmState.SwarmActive
	hints.CoordLastReadSeq = swarmState.CoordLastReadSeq
	hints.MonitorName = swarmState.MonitorName
	hints.UnfinishedWorkers = append([]string(nil), swarmState.UnfinishedWorkers...)

	childConvIDs := collectChildConversationIDs(members, subagents)
	for _, sub := range subagents {
		if isSubagentAlive(sub.State) {
			hints.AliveSubagents++
		}
	}
	hints.InterruptedTasks = countInterruptedTasks(home, convID)
	hints.UndeliveredCount = countUndeliveredMessages(home, convID, childConvIDs)
	hints.DirtyWorktreeBranches = detectDirtyWorktreeBranches(home, convID, cwd, members, subagents)
	return hints
}

// HarvestSessionOrchestration runs the complete Phase 3 orchestration harvest:
// populates *set with all discovered swarm/subagent/worktree/message UUIDs
// BEFORE rendering any text, scans bounded child transcripts, harvests
// undelivered messages and interrupted task logs, rescues orphaned worktrees
// into 0600 staged patches, and renders fail-closed Tier-1 & Tier-2 Markdown.
func HarvestSessionOrchestration(
	home, convID, cwd, stagingDir string,
	set *HandoffRedactionSet,
) SessionOrchestrationResult {
	var res SessionOrchestrationResult
	if strings.TrimSpace(home) == "" || !isSafeConversationIDSegment(convID) {
		return res
	}
	if set == nil {
		set = &HandoffRedactionSet{}
	}
	addRedactionUUID(set, convID)

	// Stage 1: Discover metadata and populate *set BEFORE rendering any text.
	swarmState := harvestSwarmState(home, convID, set)
	members, subagents := harvestSubagentMetadata(home, convID, swarmState.Members, set)
	swarmState.Members = members
	childConvIDs := collectChildConversationIDs(members, subagents)

	// Pre-discover worktree paths so all worktree UUIDs enter *set early.
	worktreeCandidates := discoverIsolatedWorkspaces(home, convID, cwd, members, subagents, set)

	// Harvest undelivered messages early so sender/recipient/request_id UUIDs enter *set too.
	undelivered := harvestUndeliveredMessagesWithSet(home, convID, childConvIDs, set)

	// Deduplicate *set before rendering or scanning child transcripts.
	*set = set.Merge(HandoffRedactionSet{})

	// Stage 2: Deep harvests using the fully populated *set.
	enrichChildTranscriptDigests(home, cwd, &swarmState, subagents, *set)
	interruptedTasks := harvestInterruptedTasks(home, convID, *set)
	rescuedWorktrees, stagedPatches := rescueWorktreeCandidates(home, cwd, stagingDir, worktreeCandidates, *set)

	// Stage 3: Build hints.
	hints := SessionOrchestrationHints{
		SwarmActive:       swarmState.SwarmActive,
		CoordLastReadSeq:  swarmState.CoordLastReadSeq,
		MonitorName:       swarmState.MonitorName,
		UnfinishedWorkers: append([]string(nil), swarmState.UnfinishedWorkers...),
		InterruptedTasks:  len(interruptedTasks),
		UndeliveredCount:  len(undelivered),
	}
	for _, sub := range subagents {
		if isSubagentAlive(sub.State) {
			hints.AliveSubagents++
		}
	}
	seenBranch := map[string]bool{}
	for _, wt := range rescuedWorktrees {
		if wt.Dirty && wt.Branch != "" && !seenBranch[wt.Branch] {
			seenBranch[wt.Branch] = true
			hints.DirtyWorktreeBranches = append(hints.DirtyWorktreeBranches, wt.Branch)
		}
	}

	// Stage 4: Render Tier-1 and Tier-2 sections and apply final CanaryScanRendered gate.
	var tier1Parts []string
	if bp := RenderSwarmTier1Blueprint(swarmState, *set); bp != "" {
		tier1Parts = append(tier1Parts, bp)
	}
	if subT1 := renderSubagentsTier1(subagents, *set); subT1 != "" {
		tier1Parts = append(tier1Parts, subT1)
	}
	if undelT1 := renderUndeliveredTier1(undelivered, *set); undelT1 != "" {
		tier1Parts = append(tier1Parts, undelT1)
	}
	if taskT1 := renderInterruptedTasksTier1(interruptedTasks, *set); taskT1 != "" {
		tier1Parts = append(tier1Parts, taskT1)
	}
	if wtT1 := renderWorktreesTier1(rescuedWorktrees, *set); wtT1 != "" {
		tier1Parts = append(tier1Parts, wtT1)
	}

	var tier2Parts []string
	if boardT2 := RenderSwarmTier2Board(swarmState.Posts, *set); boardT2 != "" {
		tier2Parts = append(tier2Parts, boardT2)
	}
	if subT2 := renderSubagentsTier2(swarmState.Members, subagents, *set); subT2 != "" {
		tier2Parts = append(tier2Parts, subT2)
	}
	if undelT2 := renderUndeliveredTier2(undelivered, *set); undelT2 != "" {
		tier2Parts = append(tier2Parts, undelT2)
	}
	if taskT2 := renderInterruptedTasksTier2(interruptedTasks, *set); taskT2 != "" {
		tier2Parts = append(tier2Parts, taskT2)
	}
	if wtT2 := renderWorktreesTier2(rescuedWorktrees, *set); wtT2 != "" {
		tier2Parts = append(tier2Parts, wtT2)
	}

	tier1, _ := CanaryScanRendered(strings.Join(tier1Parts, ""), *set)
	tier2, _ := CanaryScanRendered(strings.Join(tier2Parts, ""), *set)

	res.Hints = hints
	res.Tier1Markdown = tier1
	res.Tier2Markdown = tier2
	res.StagedPatches = stagedPatches
	res.Active = hints.SwarmActive ||
		hints.AliveSubagents > 0 ||
		hints.InterruptedTasks > 0 ||
		hints.UndeliveredCount > 0 ||
		len(hints.DirtyWorktreeBranches) > 0
	return res
}

func collectChildConversationIDs(members []SwarmMemberRecord, subagents []SubagentRecord) []string {
	seen := map[string]bool{}
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if !isSafeConversationIDSegment(id) {
			return
		}
		key := lowerASCII(id)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, id)
	}
	for _, m := range members {
		add(m.ConversationID)
	}
	for _, s := range subagents {
		add(s.ConversationID)
	}
	return out
}
