package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	maxSubagentMetaBytes         = 256 * 1024
	maxChildTranscriptTailBytes  = 2 * 1024 * 1024
	maxHarvestedChildTranscripts = 8
	maxChildRecentCommands       = 3
	maxChildTier1SnippetRunes    = 600
	maxChildTier2SnippetBytes    = 2 * 1024
	maxUndeliveredMarkersPerConv = 64
	maxUndeliveredPayloadBytes   = 256 * 1024
	maxInterruptedTaskFiles      = 6
	maxInterruptedTaskTailBytes  = 2 * 1024
)

var swarmBoardPingRE = regexp.MustCompile(`(?i)^\[swarm\]\s+new board message\s+#\d+\b`)

// SubagentRecord holds metadata parsed from .system_generated/subagents/*.json
// for standalone subagents not already represented in swarm/members.json.
type SubagentRecord struct {
	ConversationID   string
	TypeName         string
	Role             string
	Name             string
	State            string
	SpawnStepIndex   int
	WorkspaceURIs    []string
	TranscriptDigest ChildTranscriptDigest
}

// ChildTranscriptDigest summarizes bounded tail activity from a child worker
// or subagent transcript after SanitizeTranscriptEntry and redaction.
type ChildTranscriptDigest struct {
	HasData               bool
	LatestSteps           []handoffStep
	RecentEdits           []string
	RecentCommands        []handoffCmdOutcome
	InterruptedTools      []handoffToolAction
	AssistantSnippetTier1 string
	AssistantSnippetTier2 string
}

// UndeliveredMessageRecord captures one scrubbed, non-ping undelivered message
// harvested from messages/undelivered/<msg-uuid> -> messages/<msg-uuid>.json.
type UndeliveredMessageRecord struct {
	Sender  string
	Content string
}

// InterruptedTaskRecord captures the scrubbed 2 KB tail of one recent
// tasks/task-*.log file.
type InterruptedTaskRecord struct {
	Label   string
	Tail    string
	ModTime time.Time
}

func isSubagentAlive(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "SUBAGENT_STATE_ALIVE", "ALIVE", "RUNNING", "ACTIVE":
		return true
	default:
		return false
	}
}

func parseSubagentJSON(raw []byte, filename string, set *HandoffRedactionSet) (SubagentRecord, bool) {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return SubagentRecord{}, false
	}
	collectJSONIDsIntoSet(obj, set)

	rec := SubagentRecord{
		ConversationID: firstNonEmptyText(obj["conversationId"], obj["conversation_id"], obj["id"]),
		State:          firstNonEmptyText(obj["state"], obj["status"]),
		SpawnStepIndex: extractPositiveIntArg(obj, "spawnStepIndex", "spawn_step_index"),
		Name:           firstNonEmptyText(obj["name"]),
	}
	if desc := getMap(obj["subagentDescriptor"]); desc != nil {
		rec.TypeName = firstNonEmptyText(desc["typeName"], desc["type_name"], desc["type"])
		rec.Role = firstNonEmptyText(desc["role"], desc["name"])
	}
	if desc := getMap(obj["subagent_descriptor"]); desc != nil {
		if rec.TypeName == "" {
			rec.TypeName = firstNonEmptyText(desc["type_name"], desc["typeName"], desc["type"])
		}
		if rec.Role == "" {
			rec.Role = firstNonEmptyText(desc["role"], desc["name"])
		}
	}
	if rec.TypeName == "" {
		rec.TypeName = firstNonEmptyText(obj["typeName"], obj["type_name"])
	}
	if rec.Role == "" {
		rec.Role = firstNonEmptyText(obj["role"])
	}
	if rec.Name == "" {
		rec.Name = firstNonEmptyText(rec.Role, rec.TypeName, strings.TrimSuffix(filename, filepath.Ext(filename)))
	}

	for _, key := range []string{"workspaceUris", "workspace_uris"} {
		for _, elem := range getSlice(obj[key]) {
			if s, ok := elem.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					rec.WorkspaceURIs = append(rec.WorkspaceURIs, trimmed)
					collectUUIDsIntoSet(trimmed, set)
					if decoded := decodeWorkspaceURI(trimmed); decoded != "" {
						collectUUIDsIntoSet(decoded, set)
					}
				}
			}
		}
	}
	if ws := firstNonEmptyText(obj["workspace"], obj["workspacePath"], obj["workspace_path"]); ws != "" {
		rec.WorkspaceURIs = appendUniqueString(rec.WorkspaceURIs, ws)
		collectUUIDsIntoSet(ws, set)
	}
	if rec.ConversationID != "" {
		addRedactionUUID(set, rec.ConversationID)
	}
	if rec.ConversationID == "" && rec.Name == "" {
		return SubagentRecord{}, false
	}
	return rec, true
}

func harvestSubagentMetadata(
	home, convID string,
	members []SwarmMemberRecord,
	set *HandoffRedactionSet,
) ([]SwarmMemberRecord, []SubagentRecord) {
	enriched := append([]SwarmMemberRecord(nil), members...)
	sysDir := swarmSystemGeneratedDir(home, convID)
	if sysDir == "" {
		return enriched, nil
	}
	subDir := filepath.Join(sysDir, "subagents")
	entries, err := os.ReadDir(subDir)
	if err != nil {
		return enriched, nil
	}

	memberByConv := make(map[string]int, len(enriched))
	for i, m := range enriched {
		if cid := lowerASCII(strings.TrimSpace(m.ConversationID)); cid != "" {
			memberByConv[cid] = i
		}
	}

	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(lowerASCII(e.Name()), ".json") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)

	seenSub := map[string]bool{}
	var standalone []SubagentRecord
	for _, name := range names {
		raw, readErr := readBoundedRegularFile(filepath.Join(subDir, name), maxSubagentMetaBytes)
		if readErr != nil {
			continue
		}
		rec, ok := parseSubagentJSON(raw, name, set)
		if !ok {
			continue
		}
		cidKey := lowerASCII(strings.TrimSpace(rec.ConversationID))
		if cidKey != "" {
			if idx, exists := memberByConv[cidKey]; exists {
				for _, uri := range rec.WorkspaceURIs {
					enriched[idx].WorkspaceURIs = appendUniqueString(enriched[idx].WorkspaceURIs, uri)
				}
				if enriched[idx].Role == "" && rec.Role != "" {
					enriched[idx].Role = rec.Role
				}
				continue
			}
			if seenSub[cidKey] {
				continue
			}
			seenSub[cidKey] = true
		}
		standalone = append(standalone, rec)
	}
	return enriched, standalone
}

func enrichChildTranscriptDigests(
	home, cwd string,
	state *SwarmHarvestState,
	subagents []SubagentRecord,
	set HandoffRedactionSet,
) {
	budget := maxHarvestedChildTranscripts
	if state != nil {
		for i := range state.Members {
			if budget <= 0 {
				return
			}
			m := &state.Members[i]
			if !m.Unfinished || strings.TrimSpace(m.ConversationID) == "" {
				continue
			}
			ws := cwd
			if d := decodeWorkspaceURI(m.Workspace); d != "" {
				if resolved, ok := canonicalExistingDir(d); ok {
					ws = resolved
				}
			} else if len(m.WorkspaceURIs) > 0 {
				if d := decodeWorkspaceURI(m.WorkspaceURIs[0]); d != "" {
					if resolved, ok := canonicalExistingDir(d); ok {
						ws = resolved
					}
				}
			}
			m.TranscriptDigest = scanChildTranscriptTail(home, m.ConversationID, ws, set)
			budget--
		}
	}
	for i := range subagents {
		if budget <= 0 {
			return
		}
		sub := &subagents[i]
		if !isSubagentAlive(sub.State) || strings.TrimSpace(sub.ConversationID) == "" {
			continue
		}
		ws := cwd
		if len(sub.WorkspaceURIs) > 0 {
			if d := decodeWorkspaceURI(sub.WorkspaceURIs[0]); d != "" {
				if resolved, ok := canonicalExistingDir(d); ok {
					ws = resolved
				}
			}
		}
		sub.TranscriptDigest = scanChildTranscriptTail(home, sub.ConversationID, ws, set)
		budget--
	}
}

func scanChildTranscriptTail(home, childConvID, cwd string, set HandoffRedactionSet) ChildTranscriptDigest {
	var digest ChildTranscriptDigest
	if strings.TrimSpace(home) == "" || !isSafeConversationIDSegment(childConvID) {
		return digest
	}
	path := conversationTranscriptPath(home, childConvID)
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return digest
	}
	f, err := os.Open(path)
	if err != nil {
		return digest
	}
	defer func() { _ = f.Close() }()

	var reader *bufio.Reader
	if info.Size() > maxChildTranscriptTailBytes {
		if _, seekErr := f.Seek(info.Size()-maxChildTranscriptTailBytes, io.SeekStart); seekErr == nil {
			reader = bufio.NewReaderSize(f, 64*1024)
			_, _ = reader.ReadBytes('\n')
		}
	}
	if reader == nil {
		reader = bufio.NewReaderSize(f, 64*1024)
	}

	scan := newHandoffTranscriptScan(cwd)
	for {
		line, readErr := readTranscriptLine(reader, maxTranscriptLineBytes)
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			var entry map[string]any
			if json.Unmarshal([]byte(trimmed), &entry) == nil && entry != nil {
				if SanitizeTranscriptEntry(entry) {
					scan.consumeEntry(entry)
				}
			}
		}
		if readErr != nil {
			break
		}
	}

	scan.rewriteForHandoffWithSet(nil, set)

	if len(scan.latestSteps) > 0 {
		digest.LatestSteps = make([]handoffStep, 0, len(scan.latestSteps))
		for _, st := range scan.latestSteps {
			title := RedactHandoffTextWithSet(st.Title, set)
			if title == "" {
				continue
			}
			digest.LatestSteps = append(digest.LatestSteps, handoffStep{
				Title:  title,
				Status: st.Status,
			})
		}
	}
	if edits, _ := scan.recentEdits(); len(edits) > 0 {
		for _, e := range edits {
			if cleaned := RedactHandoffTextWithSet(e, set); cleaned != "" {
				digest.RecentEdits = append(digest.RecentEdits, cleaned)
			}
		}
	}
	if cmds := scan.recentCommands(); len(cmds) > 0 {
		start := 0
		if len(cmds) > maxChildRecentCommands {
			start = len(cmds) - maxChildRecentCommands
		}
		digest.RecentCommands = append([]handoffCmdOutcome(nil), cmds[start:]...)
	}
	digest.InterruptedTools = scan.interruptedTools()

	for i := len(scan.turns) - 1; i >= 0; i-- {
		if scan.turns[i].role != "assistant" {
			continue
		}
		txt := RedactHandoffTextWithSet(scan.turns[i].text, set)
		if txt == "" {
			continue
		}
		t1, _ := CanaryScanRendered(truncateRunes(txt, maxChildTier1SnippetRunes), set)
		t2, _ := CanaryScanRendered(truncateUTF8(txt, maxChildTier2SnippetBytes), set)
		digest.AssistantSnippetTier1 = t1
		digest.AssistantSnippetTier2 = t2
		break
	}

	digest.HasData = len(digest.LatestSteps) > 0 ||
		len(digest.RecentEdits) > 0 ||
		len(digest.RecentCommands) > 0 ||
		len(digest.InterruptedTools) > 0 ||
		digest.AssistantSnippetTier1 != ""
	return digest
}

func harvestUndeliveredMessages(home, convID string, childConvIDs []string, set HandoffRedactionSet) []UndeliveredMessageRecord {
	localSet := set.Merge(HandoffRedactionSet{})
	return harvestUndeliveredMessagesWithSet(home, convID, childConvIDs, &localSet)
}

func harvestUndeliveredMessagesWithSet(home, convID string, childConvIDs []string, set *HandoffRedactionSet) []UndeliveredMessageRecord {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	if set == nil {
		set = &HandoffRedactionSet{}
	}
	convIDs := uniqueValidConvIDs(convID, childConvIDs)
	if len(convIDs) == 0 {
		return nil
	}

	type rawUndelivered struct {
		sender  string
		content string
	}
	var rawRecords []rawUndelivered
	for _, cid := range convIDs {
		addRedactionUUID(set, cid)
		msgDir := filepath.Join(swarmSystemGeneratedDir(home, cid), "messages")
		undelivDir := filepath.Join(msgDir, "undelivered")
		entries, err := os.ReadDir(undelivDir)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			names = append(names, e.Name())
		}
		sort.Strings(names)
		if len(names) > maxUndeliveredMarkersPerConv {
			names = names[:maxUndeliveredMarkersPerConv]
		}
		for _, markerName := range names {
			baseID := strings.TrimSuffix(markerName, ".json")
			if !isSafeConversationIDSegment(baseID) {
				continue
			}
			collectUUIDsIntoSet(baseID, set)
			payloadPath := filepath.Join(msgDir, baseID+".json")
			raw, readErr := readBoundedRegularFile(payloadPath, maxUndeliveredPayloadBytes)
			if readErr != nil {
				continue
			}
			var obj map[string]any
			if json.Unmarshal(raw, &obj) != nil || obj == nil {
				continue
			}
			collectJSONIDsIntoSet(obj, set)
			if isHiddenMessage(obj) {
				continue
			}
			content := extractUndeliveredMessageText(obj)
			if content == "" || isSwarmBoardPing(content) {
				continue
			}
			sender := firstNonEmptyText(obj["sender_name"], obj["senderName"], obj["sender"], obj["from"])
			rawRecords = append(rawRecords, rawUndelivered{
				sender:  sender,
				content: content,
			})
		}
	}

	if len(rawRecords) == 0 {
		return nil
	}
	mergedSet := set.Merge(HandoffRedactionSet{})
	*set = mergedSet

	out := make([]UndeliveredMessageRecord, 0, len(rawRecords))
	for _, r := range rawRecords {
		content, _ := ScrubHandoffSecrets(r.content)
		content = RedactHandoffTextWithSet(content, mergedSet)
		content, _ = CanaryScanRendered(content, mergedSet)
		if content == "" {
			continue
		}
		sender := scrubUndeliveredSender(r.sender, mergedSet)
		out = append(out, UndeliveredMessageRecord{
			Sender:  sender,
			Content: content,
		})
	}
	return out
}

func countUndeliveredMessages(home, convID string, childConvIDs []string) int {
	return len(harvestUndeliveredMessages(home, convID, childConvIDs, HandoffRedactionSet{}))
}

func isHiddenMessage(obj map[string]any) bool {
	for _, k := range []string{"hideFromUser", "hide_from_user"} {
		if b, ok := obj[k].(bool); ok && b {
			return true
		}
	}
	return false
}

func extractUndeliveredMessageText(obj map[string]any) string {
	sanitizeTranscriptMap(obj)
	text := extractTranscriptText(obj, "content", "text", "body", "message", "payload")
	return strings.TrimSpace(text)
}

func isSwarmBoardPing(content string) bool {
	return swarmBoardPingRE.MatchString(strings.TrimSpace(content))
}

func scrubUndeliveredSender(sender string, set HandoffRedactionSet) string {
	sender = strings.TrimSpace(sender)
	if sender == "" || handoffUUIDRE.MatchString(sender) {
		return ""
	}
	scrubbed, hit := ScrubHandoffSecrets(sender)
	if hit {
		return ""
	}
	scrubbed = RedactHandoffTextWithSet(scrubbed, set)
	if strings.Contains(scrubbed, "[redacted-") {
		return ""
	}
	return truncateRunes(singleLineSummary(scrubbed), 64)
}

func harvestInterruptedTasks(home, convID string, set HandoffRedactionSet) []InterruptedTaskRecord {
	sysDir := swarmSystemGeneratedDir(home, convID)
	if sysDir == "" {
		return nil
	}
	tasksDir := filepath.Join(sysDir, "tasks")
	entries, err := os.ReadDir(tasksDir)
	if err != nil {
		return nil
	}

	type taskCandidate struct {
		name    string
		path    string
		modTime time.Time
	}
	var cands []taskCandidate
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "task-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		fullPath := filepath.Join(tasksDir, name)
		info, lerr := os.Lstat(fullPath)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() || info.Size() == 0 {
			continue
		}
		cands = append(cands, taskCandidate{
			name:    name,
			path:    fullPath,
			modTime: info.ModTime(),
		})
	}
	if len(cands) == 0 {
		return nil
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].modTime.Equal(cands[j].modTime) {
			return cands[i].name > cands[j].name
		}
		return cands[i].modTime.After(cands[j].modTime)
	})
	if len(cands) > maxInterruptedTaskFiles {
		cands = cands[:maxInterruptedTaskFiles]
	}

	out := make([]InterruptedTaskRecord, 0, len(cands))
	for i, c := range cands {
		raw, readErr := readFileTailBounded(c.path, maxInterruptedTaskTailBytes)
		if readErr != nil || len(raw) == 0 {
			continue
		}
		localSet := set.Merge(HandoffRedactionSet{})
		collectUUIDsIntoSet(c.name, &localSet)
		localSet = localSet.Merge(HandoffRedactionSet{})

		label := sanitizeTaskLogLabel(c.name, i+1, localSet)
		var tail string
		if isLikelyBinaryData(raw) {
			tail = "[omitted binary task log output]"
		} else {
			scrubbed, _ := ScrubHandoffSecrets(string(raw))
			scrubbed = RedactHandoffTextWithSet(scrubbed, localSet)
			tail, _ = CanaryScanRendered(scrubbed, localSet)
		}
		if tail == "" {
			continue
		}
		out = append(out, InterruptedTaskRecord{
			Label:   label,
			Tail:    tail,
			ModTime: c.modTime,
		})
	}
	return out
}

func countInterruptedTasks(home, convID string) int {
	sysDir := swarmSystemGeneratedDir(home, convID)
	if sysDir == "" {
		return 0
	}
	tasksDir := filepath.Join(sysDir, "tasks")
	entries, err := os.ReadDir(tasksDir)
	if err != nil {
		return 0
	}
	count := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "task-") || !strings.HasSuffix(name, ".log") {
			continue
		}
		info, lerr := os.Lstat(filepath.Join(tasksDir, name))
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() || info.Size() == 0 {
			continue
		}
		count++
	}
	return count
}

func readFileTailBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		if _, seekErr := f.Seek(info.Size()-maxBytes, io.SeekStart); seekErr != nil {
			return nil, seekErr
		}
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, err
	}
	// Advance past any leading UTF-8 continuation bytes when seeking mid-rune.
	for len(raw) > 0 && raw[0]&0xC0 == 0x80 {
		raw = raw[1:]
	}
	return raw, nil
}

func sanitizeTaskLogLabel(name string, idx int, set HandoffRedactionSet) string {
	cleaned := handoffUUIDRE.ReplaceAllString(name, fmt.Sprintf("id-%d", idx))
	cleaned = RedactHandoffTextWithSet(cleaned, set)
	if cleaned == "" || strings.Contains(cleaned, "[redacted-") {
		return fmt.Sprintf("task-%d.log", idx)
	}
	return cleaned
}

func uniqueValidConvIDs(parent string, children []string) []string {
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
	add(parent)
	for _, c := range children {
		add(c)
	}
	return out
}

func appendUniqueString(list []string, val string) []string {
	val = strings.TrimSpace(val)
	if val == "" {
		return list
	}
	for _, existing := range list {
		if existing == val {
			return list
		}
	}
	return append(list, val)
}

func appendDigestTier1Bullets(sb *strings.Builder, d ChildTranscriptDigest, set HandoffRedactionSet) {
	if !d.HasData {
		return
	}
	if len(d.LatestSteps) > 0 {
		var stepParts []string
		for _, st := range d.LatestSteps {
			stepParts = append(stepParts, fmt.Sprintf("[%s] %s", st.Status, truncateRunes(st.Title, 80)))
			if len(stepParts) >= 4 {
				break
			}
		}
		sb.WriteString("  - Steps: " + strings.Join(stepParts, "; ") + "\n")
	}
	if len(d.RecentEdits) > 0 {
		limit := min(len(d.RecentEdits), 5)
		sb.WriteString("  - Recent edits: `" + strings.Join(d.RecentEdits[:limit], "`, `") + "`\n")
	}
	if len(d.RecentCommands) > 0 {
		var cmdParts []string
		for _, c := range d.RecentCommands {
			status := "ok"
			if c.Failed {
				status = "failed"
			}
			cmdParts = append(cmdParts, fmt.Sprintf("`%s` (%s)", truncateRunes(c.Command, 90), status))
		}
		sb.WriteString("  - Recent commands: " + strings.Join(cmdParts, "; ") + "\n")
	}
	if len(d.InterruptedTools) > 0 {
		var toolParts []string
		for _, tc := range d.InterruptedTools {
			toolParts = append(toolParts, "`"+tc.Name+"`")
		}
		sb.WriteString("  - Interrupted tools: " + strings.Join(toolParts, ", ") + "\n")
	}
	if d.AssistantSnippetTier1 != "" {
		snippet := singleLineSummary(RedactHandoffTextWithSet(d.AssistantSnippetTier1, set))
		sb.WriteString("  - Last update: " + truncateRunes(snippet, maxChildTier1SnippetRunes) + "\n")
	}
}

func renderSubagentsTier1(subagents []SubagentRecord, set HandoffRedactionSet) string {
	var alive []SubagentRecord
	for _, sub := range subagents {
		if isSubagentAlive(sub.State) {
			alive = append(alive, sub)
		}
	}
	if len(alive) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n## Active Subagents\n")
	for _, sub := range alive {
		label := RedactHandoffTextWithSet(firstNonEmptyText(sub.Role, sub.TypeName, sub.Name), set)
		if label == "" {
			label = "subagent"
		}
		fmt.Fprintf(&sb, "- **%s** (`%s`)\n", label, strings.TrimSpace(sub.State))
		appendDigestTier1Bullets(&sb, sub.TranscriptDigest, set)
	}
	clean, _ := CanaryScanRendered(sb.String(), set)
	return clean
}

func renderSubagentsTier2(members []SwarmMemberRecord, subagents []SubagentRecord, set HandoffRedactionSet) string {
	var sb strings.Builder
	wrote := false
	writeDigest := func(title string, d ChildTranscriptDigest) {
		if !d.HasData {
			return
		}
		if !wrote {
			sb.WriteString("\n## Worker & Subagent Transcript Tails\n")
			wrote = true
		}
		sb.WriteString("\n### " + title + "\n")
		if len(d.LatestSteps) > 0 {
			sb.WriteString("- Steps:\n")
			for _, st := range d.LatestSteps {
				fmt.Fprintf(&sb, "  - [%s] %s\n", st.Status, st.Title)
			}
		}
		if len(d.RecentEdits) > 0 {
			sb.WriteString("- Recent edits: `" + strings.Join(d.RecentEdits, "`, `") + "`\n")
		}
		if len(d.RecentCommands) > 0 {
			sb.WriteString("- Last commands:\n")
			for _, c := range d.RecentCommands {
				tag := "ok"
				if c.Failed {
					tag = "failed"
				}
				line := fmt.Sprintf("  - `%s` [%s]", c.Command, tag)
				if c.Summary != "" {
					line += ": " + truncateRunes(singleLineSummary(c.Summary), 200)
				}
				sb.WriteString(line + "\n")
			}
		}
		if len(d.InterruptedTools) > 0 {
			sb.WriteString("- Interrupted tools:\n")
			for _, tc := range d.InterruptedTools {
				if tc.KeyArgs != "" {
					fmt.Fprintf(&sb, "  - `%s` (%s)\n", tc.Name, tc.KeyArgs)
				} else {
					fmt.Fprintf(&sb, "  - `%s`\n", tc.Name)
				}
			}
		}
		if d.AssistantSnippetTier2 != "" {
			sb.WriteString("\n" + d.AssistantSnippetTier2 + "\n")
		}
	}

	for _, m := range members {
		if !m.Unfinished || !m.TranscriptDigest.HasData {
			continue
		}
		title := RedactHandoffTextWithSet(m.Name, set)
		if title == "" {
			title = "worker"
		}
		writeDigest(title, m.TranscriptDigest)
	}
	for _, sub := range subagents {
		if !isSubagentAlive(sub.State) || !sub.TranscriptDigest.HasData {
			continue
		}
		title := RedactHandoffTextWithSet(firstNonEmptyText(sub.Role, sub.TypeName, sub.Name), set)
		if title == "" {
			title = "subagent"
		}
		writeDigest(title, sub.TranscriptDigest)
	}
	if !wrote {
		return ""
	}
	clean, _ := CanaryScanRendered(sb.String(), set)
	return clean
}

func renderUndeliveredTier1(msgs []UndeliveredMessageRecord, set HandoffRedactionSet) string {
	if len(msgs) == 0 {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "\n## Undelivered Messages (%d)\n", len(msgs))
	limit := min(len(msgs), 8)
	for _, m := range msgs[:limit] {
		body := truncateRunes(singleLineSummary(m.Content), 280)
		if m.Sender != "" {
			fmt.Fprintf(&sb, "- **%s**: %s\n", m.Sender, body)
		} else {
			fmt.Fprintf(&sb, "- %s\n", body)
		}
	}
	if len(msgs) > limit {
		fmt.Fprintf(&sb, "- ... (%d more in context bundle)\n", len(msgs)-limit)
	}
	clean, _ := CanaryScanRendered(sb.String(), set)
	return clean
}

func renderUndeliveredTier2(msgs []UndeliveredMessageRecord, set HandoffRedactionSet) string {
	if len(msgs) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n## Undelivered Messages\n")
	for i, m := range msgs {
		if m.Sender != "" {
			fmt.Fprintf(&sb, "\n### Message %d (%s)\n%s\n", i+1, m.Sender, truncateUTF8(m.Content, 2048))
		} else {
			fmt.Fprintf(&sb, "\n### Message %d\n%s\n", i+1, truncateUTF8(m.Content, 2048))
		}
	}
	clean, _ := CanaryScanRendered(sb.String(), set)
	return clean
}

func renderInterruptedTasksTier1(tasks []InterruptedTaskRecord, set HandoffRedactionSet) string {
	if len(tasks) == 0 {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "\n## Interrupted Background Tasks (%d)\n", len(tasks))
	for _, task := range tasks {
		excerpt := truncateRunes(singleLineSummary(task.Tail), 240)
		fmt.Fprintf(&sb, "- `%s`: %s\n", sanitizeMarkdownInline(task.Label), excerpt)
	}
	clean, _ := CanaryScanRendered(sb.String(), set)
	return clean
}

func renderInterruptedTasksTier2(tasks []InterruptedTaskRecord, set HandoffRedactionSet) string {
	if len(tasks) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n## Interrupted Background Task Logs\n")
	for _, task := range tasks {
		fmt.Fprintf(&sb, "\n### `%s`\n```text\n%s\n```\n", sanitizeMarkdownInline(task.Label), sanitizeMarkdownFenceBody(task.Tail))
	}
	clean, _ := CanaryScanRendered(sb.String(), set)
	return clean
}
