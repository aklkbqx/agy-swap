package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultHandoffMaxBytes = 16 * 1024
	maxRetainedHandoffs    = 20
	handoffMediaDirName    = "media"
	maxHandoffEditedFiles  = 15
	maxHandoffCommands     = 5
	maxTranscriptLineBytes = 16 * 1024 * 1024
	maxStagedMediaBytes    = 10 * 1024 * 1024
	maxStagedArtifactBytes = 256 * 1024
)

var (
	handoffEmailRE          = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	handoffSlugRE           = regexp.MustCompile(`[^a-z0-9]+`)
	handoffBrainUUIDRE      = regexp.MustCompile(`(brain[/\\])[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	handoffConvJSONUUIDRE   = regexp.MustCompile(`("?(?:conversationId|conversation_id|session_id)"?\s*:\s*")[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}(")`)
	handoffLogConvIDRE      = regexp.MustCompile(`(?:Sending user message to conversation|Forwarding user message to conversation|Stream goroutine exited for|Stream completed for)\s+([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)
	handoffUserRequestRE    = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	handoffAdditionalMetaRE = regexp.MustCompile(`(?s)<ADDITIONAL_METADATA>(.*?)</ADDITIONAL_METADATA>`)
	handoffUploadedPathRE   = regexp.MustCompile(`[^\s"'` + "`" + `<>]+\.user_uploaded[/\\][^\s"'` + "`" + `<>]+`)
)

type handoffStep struct {
	Title  string
	Status string
}

type handoffCmdOutcome struct {
	Command string
	Summary string
}

type handoffBriefResult struct {
	Markdown        string
	ActiveWork      bool
	StepCount       int
	ActiveStepCount int
	EditedFileCount int
	StagedFiles     []string
}

type handoffTurn struct {
	role    string // "user" or "assistant"
	text    string
	uploads []string
}

// extractConversationIDFromLog reads up to the trailing 4 MiB of a per-process
// agy log file and returns the most recent conversation UUID associated with
// that specific process.
func extractConversationIDFromLog(logPath string) string {
	logPath = strings.TrimSpace(logPath)
	if logPath == "" {
		return ""
	}
	f, err := os.Open(logPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err == nil && info.Size() > 4*1024*1024 {
		_, _ = f.Seek(info.Size()-4*1024*1024, io.SeekStart)
	}
	raw, err := io.ReadAll(io.LimitReader(f, 4*1024*1024))
	if err != nil || len(raw) == 0 {
		return ""
	}
	matches := handoffLogConvIDRE.FindAllStringSubmatch(string(raw), -1)
	if len(matches) == 0 {
		return ""
	}
	return strings.TrimSpace(matches[len(matches)-1][1])
}

// findLatestConversationID locates the latest Antigravity CLI conversation ID
// for cwd using pure-Go JSON lookups (zero SQLite dependency):
//  1. ~/.gemini/antigravity-cli/cache/last_conversations.json
//  2. fallback: ~/.gemini/antigravity-cli/history.jsonl
func findLatestConversationID(home, cwd string) string {
	home = strings.TrimSpace(home)
	if home == "" {
		return ""
	}
	cleanCwd := ""
	if strings.TrimSpace(cwd) != "" {
		cleanCwd = filepath.Clean(cwd)
	}
	resolvedCwd := ""
	if cleanCwd != "" {
		if eval, err := filepath.EvalSymlinks(cleanCwd); err == nil {
			resolvedCwd = filepath.Clean(eval)
		}
	}

	lastPath := filepath.Join(home, ".gemini", "antigravity-cli", "cache", "last_conversations.json")
	if raw, err := os.ReadFile(lastPath); err == nil && len(raw) > 0 {
		var mapping map[string]string
		if json.Unmarshal(raw, &mapping) == nil && len(mapping) > 0 {
			for _, candidate := range []string{cleanCwd, resolvedCwd} {
				if candidate == "" {
					continue
				}
				if id := strings.TrimSpace(mapping[candidate]); id != "" {
					return id
				}
			}
			for key, id := range mapping {
				cleanedKey := filepath.Clean(key)
				if (cleanCwd != "" && cleanedKey == cleanCwd) || (resolvedCwd != "" && cleanedKey == resolvedCwd) {
					if trimmed := strings.TrimSpace(id); trimmed != "" {
						return trimmed
					}
				}
			}
		}
	}

	historyPath := filepath.Join(home, ".gemini", "antigravity-cli", "history.jsonl")
	f, err := os.Open(historyPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	latestMatched := ""
	latestAny := ""
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry == nil {
			continue
		}
		id := strings.TrimSpace(firstNonEmptyText(
			entry["conversation_id"],
			entry["conversationId"],
			entry["session_id"],
			entry["id"],
		))
		if id == "" {
			continue
		}
		latestAny = id
		ws := strings.TrimSpace(firstNonEmptyText(entry["cwd"], entry["workspace"], entry["project_dir"], entry["dir"]))
		if ws != "" {
			cleanedWS := filepath.Clean(ws)
			if (cleanCwd != "" && cleanedWS == cleanCwd) || (resolvedCwd != "" && cleanedWS == resolvedCwd) {
				latestMatched = id
			}
		}
	}
	if latestMatched != "" {
		return latestMatched
	}
	return latestAny
}

func redactHandoffText(text, convID string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if convID != "" {
		text = strings.ReplaceAll(text, convID, "[redacted-session]")
	}
	text = handoffBrainUUIDRE.ReplaceAllString(text, "${1}[redacted-session]")
	text = handoffConvJSONUUIDRE.ReplaceAllString(text, "${1}[redacted-session]${2}")
	text = handoffEmailRE.ReplaceAllString(text, "[redacted-email]")
	return text
}

func unquoteJSONStringIfNeeded(s string) string {
	s = strings.TrimSpace(s)
	for range 2 {
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			unquoted, err := strconv.Unquote(s)
			if err != nil {
				break
			}
			s = strings.TrimSpace(unquoted)
		} else {
			break
		}
	}
	return s
}

func isScratchArtifactPath(p string) bool {
	slash := filepath.ToSlash(p)
	return strings.Contains(slash, "/.gemini/antigravity-cli/brain/") && strings.Contains(slash, "/scratch/")
}

func toCleanWorkspacePath(raw, cwd, resolvedCwd string) (string, bool) {
	p := unquoteJSONStringIfNeeded(raw)
	if p == "" {
		return "", false
	}
	if isScratchArtifactPath(p) {
		return "", false
	}
	cleaned := filepath.Clean(p)
	for _, base := range []string{cwd, resolvedCwd} {
		if base == "" {
			continue
		}
		if rel, err := filepath.Rel(base, cleaned); err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel), true
		}
	}
	return filepath.ToSlash(cleaned), true
}

func parseToolCallArgs(call map[string]any) map[string]any {
	if call == nil {
		return nil
	}
	for _, k := range []string{"arguments", "args"} {
		raw, ok := call[k]
		if !ok || raw == nil {
			continue
		}
		if m := getMap(raw); m != nil {
			return m
		}
		if s, ok := raw.(string); ok {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			var decoded map[string]any
			if json.Unmarshal([]byte(s), &decoded) == nil && decoded != nil {
				return decoded
			}
		}
	}
	return call
}

func collectEntryToolCalls(entry map[string]any) []map[string]any {
	var calls []map[string]any
	if name := strings.TrimSpace(firstNonEmptyText(entry["name"], entry["tool"], entry["tool_name"])); name != "" {
		calls = append(calls, entry)
	}
	for _, key := range []string{"tool_calls", "toolCalls", "calls"} {
		for _, item := range getSlice(entry[key]) {
			if m := getMap(item); m != nil {
				calls = append(calls, m)
			}
		}
	}
	return calls
}

func parseStepsSlice(raw any) []handoffStep {
	if raw == nil {
		return nil
	}
	var items []any
	switch typed := raw.(type) {
	case []any:
		items = typed
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return nil
		}
		_ = json.Unmarshal([]byte(trimmed), &items)
	}
	steps := make([]handoffStep, 0, len(items))
	for _, item := range items {
		m := getMap(item)
		if m == nil {
			continue
		}
		title := strings.TrimSpace(getString(m, "title"))
		if title == "" {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(getString(m, "status")))
		if status == "" {
			status = "pending"
		}
		steps = append(steps, handoffStep{Title: title, Status: status})
	}
	return steps
}

func extractTranscriptText(entry map[string]any, fields ...string) string {
	for _, field := range fields {
		raw, ok := entry[field]
		if !ok || raw == nil {
			continue
		}
		switch typed := raw.(type) {
		case string:
			if trimmed := strings.TrimSpace(typed); trimmed != "" {
				return trimmed
			}
		case map[string]any:
			if s := extractTranscriptText(typed, "text", "content", "summary", "message", "response", "user_response"); s != "" {
				return s
			}
		case []any:
			var parts []string
			for _, elem := range typed {
				switch e := elem.(type) {
				case string:
					if s := strings.TrimSpace(e); s != "" {
						parts = append(parts, s)
					}
				case map[string]any:
					// Explicitly skip thinking/thought blocks so internal scratchpads never leak.
					partType := strings.ToLower(strings.TrimSpace(getString(e, "type")))
					if partType == "thinking" || partType == "thought" {
						continue
					}
					if s := extractTranscriptText(e, "text", "content"); s != "" {
						parts = append(parts, s)
					}
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
	}
	return ""
}

func readTranscriptLine(r *bufio.Reader, maxLen int) (string, error) {
	var b strings.Builder
	tooLong := false
	for {
		frag, err := r.ReadSlice('\n')
		if !tooLong {
			if b.Len()+len(frag) > maxLen {
				tooLong = true
				b.Reset()
			} else {
				b.Write(frag)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err == nil {
			if tooLong {
				return "", nil
			}
			return b.String(), nil
		}
		if errors.Is(err, io.EOF) {
			if tooLong {
				return "", io.EOF
			}
			return b.String(), io.EOF
		}
		return "", err
	}
}

func parseUserInputWithUploads(raw string) (string, []string) {
	var uploads []string
	seen := map[string]bool{}
	for _, m := range handoffAdditionalMetaRE.FindAllStringSubmatch(raw, -1) {
		for _, pathMatch := range handoffUploadedPathRE.FindAllString(m[1], -1) {
			cleaned := filepath.Clean(strings.TrimSpace(pathMatch))
			if cleaned != "" && !seen[cleaned] {
				seen[cleaned] = true
				uploads = append(uploads, cleaned)
			}
		}
	}
	if len(uploads) == 0 {
		for _, pathMatch := range handoffUploadedPathRE.FindAllString(raw, -1) {
			cleaned := filepath.Clean(strings.TrimSpace(pathMatch))
			if cleaned != "" && !seen[cleaned] {
				seen[cleaned] = true
				uploads = append(uploads, cleaned)
			}
		}
	}

	cleaned := raw
	if reqMatch := handoffUserRequestRE.FindStringSubmatch(raw); len(reqMatch) == 2 {
		cleaned = strings.TrimSpace(reqMatch[1])
	} else {
		cleaned = handoffAdditionalMetaRE.ReplaceAllString(cleaned, "")
		cleaned = strings.TrimSpace(cleaned)
	}
	if cleaned == "" {
		cleaned = strings.TrimSpace(raw)
	}
	return cleaned, uploads
}

func isCommandMetadataLine(lower string) bool {
	return strings.HasPrefix(lower, "created at:") || strings.HasPrefix(lower, "completed at:")
}

func isCommandResultGeneric(text string) bool {
	var bodyLines []string
	for _, rawLine := range strings.Split(text, "\n") {
		trim := strings.TrimSpace(rawLine)
		if trim == "" {
			continue
		}
		if isCommandMetadataLine(strings.ToLower(trim)) {
			continue
		}
		bodyLines = append(bodyLines, trim)
	}
	if len(bodyLines) == 0 {
		return false
	}
	first := bodyLines[0]
	if strings.HasPrefix(first, "Showing lines ") ||
		(strings.HasPrefix(first, "Made ") && strings.Contains(first, " replacement")) ||
		first == "OK" ||
		first == "Created file." ||
		first == "Plan mode is on." ||
		first == "Plan mode is off." ||
		strings.HasPrefix(first, "Task: ") {
		return false
	}
	for _, line := range bodyLines {
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "command exited with code") ||
			strings.HasPrefix(lower, "command output:") ||
			strings.HasPrefix(lower, "tool is running as a background task") ||
			strings.HasPrefix(lower, "command timed out") ||
			strings.HasPrefix(lower, "exit status ") {
			return true
		}
	}
	return false
}

func firstRawText(values ...any) string {
	for _, v := range values {
		if s, ok := v.(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func summarizeCommandOutcome(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var bodyLines []string
	for _, line := range strings.Split(raw, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		lower := strings.ToLower(trim)
		if strings.HasPrefix(lower, "task description:") {
			break
		}
		if isCommandMetadataLine(lower) ||
			strings.HasPrefix(lower, "the tool's output was truncated") ||
			strings.HasPrefix(lower, "here is a preview") ||
			lower == "command output:" {
			continue
		}
		bodyLines = append(bodyLines, trim)
	}
	if len(bodyLines) == 0 {
		return ""
	}
	var picked []string
	for _, trim := range bodyLines {
		lower := strings.ToLower(trim)
		if strings.HasPrefix(lower, "tool is running as a background task") {
			picked = append(picked, trim)
			break
		}
		if strings.HasPrefix(lower, "command exited with code") ||
			strings.HasPrefix(lower, "command timed out") ||
			strings.HasPrefix(lower, "exit status ") ||
			strings.HasPrefix(trim, "FAIL") ||
			strings.HasPrefix(trim, "PASS") ||
			strings.Contains(lower, "error:") {
			picked = append(picked, trim)
			if len(picked) >= 2 {
				break
			}
		}
	}
	if len(picked) == 0 {
		picked = append(picked, bodyLines[0])
	}
	return truncateUTF8(strings.Join(picked, " · "), 180)
}

func stageHandoffAssets(home, convID, cwd string, turns []handoffTurn) (map[string]string, []string, []string, []string) {
	replacements := map[string]string{}
	var stagedMedia, stagedArtifacts, allStaged []string
	if strings.TrimSpace(home) == "" || strings.TrimSpace(convID) == "" {
		return replacements, nil, nil, nil
	}

	// Collect uploaded files referenced by the latest 2 user turns.
	var uploadCandidates []string
	seenUpload := map[string]bool{}
	userCount := 0
	for i := len(turns) - 1; i >= 0 && userCount < 2; i-- {
		if turns[i].role != "user" {
			continue
		}
		userCount++
		for _, p := range turns[i].uploads {
			if seenUpload[p] {
				continue
			}
			info, err := os.Stat(p)
			if err != nil || info.IsDir() || info.Size() > maxStagedMediaBytes {
				continue
			}
			seenUpload[p] = true
			uploadCandidates = append(uploadCandidates, p)
			if len(uploadCandidates) >= 4 {
				break
			}
		}
	}

	// Collect primary top-level markdown artifacts in brain/<convID>/.
	brainDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID)
	var artifactCandidates []string
	for _, name := range []string{"implementation_plan.md", "task.md", "walkthrough.md"} {
		cand := filepath.Join(brainDir, name)
		info, err := os.Stat(cand)
		if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > maxStagedArtifactBytes {
			continue
		}
		artifactCandidates = append(artifactCandidates, cand)
		if len(artifactCandidates) >= 3 {
			break
		}
	}

	if len(uploadCandidates) == 0 && len(artifactCandidates) == 0 {
		return replacements, nil, nil, nil
	}

	stagingID := fmt.Sprintf("%s-%d", handoffSlug(cwd), time.Now().UTC().UnixNano())
	stagingDir := filepath.Join(home, ".gemini", "agy-swap", "handoffs", handoffMediaDirName, stagingID)
	if err := ensurePrivateDir(stagingDir); err != nil {
		return replacements, nil, nil, nil
	}

	usedNames := map[string]int{}
	uniqueDst := func(base string) string {
		if base == "" {
			base = "asset"
		}
		count := usedNames[base]
		usedNames[base] = count + 1
		if count == 0 {
			return filepath.Join(stagingDir, base)
		}
		ext := filepath.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		return filepath.Join(stagingDir, fmt.Sprintf("%s-%d%s", stem, count, ext))
	}

	for _, src := range uploadCandidates {
		data, err := os.ReadFile(src)
		if err != nil {
			continue
		}
		dst := uniqueDst(filepath.Base(src))
		if atomicWrite(dst, data, 0o600) == nil {
			replacements[src] = dst
			stagedMedia = append(stagedMedia, dst)
			allStaged = append(allStaged, dst)
		}
	}
	for _, src := range artifactCandidates {
		data, err := os.ReadFile(src)
		if err != nil {
			continue
		}
		redacted := redactHandoffText(string(data), convID)
		dst := uniqueDst(filepath.Base(src))
		if atomicWrite(dst, []byte(redacted), 0o600) == nil {
			replacements[src] = dst
			stagedArtifacts = append(stagedArtifacts, dst)
			allStaged = append(allStaged, dst)
		}
	}
	return replacements, stagedMedia, stagedArtifacts, allStaged
}

func applyPathReplacements(text string, replacements map[string]string) string {
	for orig, dst := range replacements {
		if orig != "" && dst != "" {
			text = strings.ReplaceAll(text, orig, dst)
		}
	}
	return text
}

func isCheckpointTopHeading(trimmed string) bool {
	return strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "## ")
}

func compactCheckpointDigest(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Trim trailing Subagents / Conversation Logs / Note to self dumps.
	for _, marker := range []string{"\n# Subagents", "\n# Conversation Logs", "\nNote to self:"} {
		if idx := strings.Index(raw, marker); idx >= 0 {
			raw = raw[:idx]
		}
	}
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	inFence := false
	hasHeading := false
	for _, l := range lines {
		trim := strings.TrimSpace(l)
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			inFence = !inFence
			continue
		}
		if !inFence && isCheckpointTopHeading(trim) {
			hasHeading = true
			break
		}
	}
	if !hasHeading {
		return strings.TrimSpace(raw)
	}

	type section struct {
		heading string
		body    []string
	}
	var sections []section
	var cur *section
	inFence = false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			if cur != nil {
				cur.body = append(cur.body, line)
			}
			continue
		}
		if !inFence && isCheckpointTopHeading(trimmed) {
			sections = append(sections, section{heading: trimmed})
			cur = &sections[len(sections)-1]
			continue
		}
		if cur != nil {
			cur.body = append(cur.body, line)
		}
	}

	keepSection := func(heading string) bool {
		lower := strings.ToLower(heading)
		for _, drop := range []string{"resuming from a compaction", "code map", "files already read", "subagents", "conversation logs"} {
			if strings.Contains(lower, drop) {
				return false
			}
		}
		for _, want := range []string{"user requests", "task overview", "progress", "completed", "not yet", "key findings", "errors & fixes", "active context", "next steps", "commitments & constraints"} {
			if strings.Contains(lower, want) {
				return true
			}
		}
		return false
	}

	var kept []string
	for _, sec := range sections {
		if !keepSection(sec.heading) {
			continue
		}
		bodyStr := strings.TrimSpace(strings.Join(sec.body, "\n"))
		if bodyStr == "" {
			continue
		}
		if strings.Contains(strings.ToLower(sec.heading), "user requests") {
			// Keep at most the last 3 numbered lines.
			reqLines := strings.Split(bodyStr, "\n")
			if len(reqLines) > 3 {
				reqLines = reqLines[len(reqLines)-3:]
			}
			bodyStr = strings.Join(reqLines, "\n")
		}
		kept = append(kept, sec.heading+"\n"+bodyStr)
	}
	if len(kept) > 0 {
		return strings.Join(kept, "\n\n")
	}
	return strings.TrimSpace(raw)
}

type compactGitState struct {
	branch string
	body   string
}

func collectCompactGitState(cwd string) compactGitState {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return compactGitState{}
	}
	gitBin, err := exec.LookPath("git")
	if err != nil || gitBin == "" {
		return compactGitState{}
	}
	runGit := func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, cmdErr := exec.CommandContext(ctx, gitBin, append([]string{"-C", cwd}, args...)...).Output()
		if cmdErr != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}

	branch := runGit("branch", "--show-current")
	diffStat := runGit("diff", "--stat")
	statusShort := runGit("status", "--short")

	var parts []string
	if diffStat != "" {
		lines := strings.Split(diffStat, "\n")
		if len(lines) > 20 {
			summary := lines[len(lines)-1]
			lines = append(lines[:18], fmt.Sprintf("... (%d more files)", len(lines)-19), summary)
		}
		parts = append(parts, "Diff stat:\n```text\n"+strings.Join(lines, "\n")+"\n```")
	}
	if statusShort != "" {
		lines := strings.Split(statusShort, "\n")
		if len(lines) > 20 {
			lines = append(lines[:20], fmt.Sprintf("... (%d more)", len(lines)-20))
		}
		parts = append(parts, "Status (`git status --short`):\n```text\n"+strings.Join(lines, "\n")+"\n```")
	}
	return compactGitState{branch: branch, body: strings.Join(parts, "\n\n")}
}

func renderExchangeSection(turns []handoffTurn, stagedMedia []string, budget int) string {
	if len(turns) == 0 && len(stagedMedia) == 0 {
		return ""
	}
	start := 0
	if len(turns) > 6 {
		start = len(turns) - 6
	}
	recent := turns[start:]

	var mediaBlock string
	if len(stagedMedia) > 0 {
		var mb strings.Builder
		mb.WriteString("\n- Uploaded Media:\n")
		for _, p := range stagedMedia {
			mb.WriteString("  - `" + p + "`\n")
		}
		mediaBlock = mb.String()
	}

	const header = "\n## Latest Request & Exchange\n"
	rem := budget - len(header) - len(mediaBlock)
	if rem < 80 {
		mediaBlock = ""
		rem = budget - len(header)
	}
	if rem <= 32 {
		return ""
	}

	selected := make([]string, 0, len(recent))
	for idx := len(recent) - 1; idx >= 0; idx-- {
		turn := recent[idx]
		label := "User"
		if turn.role == "assistant" {
			label = "Assistant"
		}
		entry := fmt.Sprintf("\n### %s\n%s\n", label, truncateUTF8(turn.text, 1600))
		if len(entry) > rem {
			if len(selected) == 0 && rem > 48 {
				avail := rem - len(fmt.Sprintf("\n### %s\n\n", label))
				if avail > 24 {
					entry = fmt.Sprintf("\n### %s\n%s\n", label, truncateUTF8(turn.text, avail))
					selected = append(selected, entry)
				}
			}
			break
		}
		selected = append(selected, entry)
		rem -= len(entry)
	}
	if len(selected) == 0 && mediaBlock == "" {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(header)
	for i := len(selected) - 1; i >= 0; i-- {
		sb.WriteString(selected[i])
	}
	if mediaBlock != "" && sb.Len()+len(mediaBlock) <= budget {
		sb.WriteString(mediaBlock)
	}
	return sb.String()
}

func allocateSectionBudgets(avail int, rawLens [5]int) [5]int {
	weights := [5]int{25, 25, 20, 20, 10}
	var out [5]int
	if avail <= 0 {
		return out
	}
	used := 0
	for i := range out {
		if rawLens[i] <= 0 {
			continue
		}
		share := avail * weights[i] / 100
		if rawLens[i] <= share {
			out[i] = rawLens[i]
		} else {
			out[i] = share
		}
		used += out[i]
	}
	leftover := avail - used
	for _, i := range []int{0, 1, 2, 3, 4} {
		if leftover <= 0 {
			break
		}
		need := rawLens[i] - out[i]
		if need <= 0 {
			continue
		}
		add := min(need, leftover)
		out[i] += add
		leftover -= add
	}
	return out
}

// buildCleanHandoffBrief builds a structured, bounded, redacted Markdown brief
// from transcript_full.jsonl (falling back to transcript.jsonl) along with any
// privately staged media or primary plan artifacts.
func buildCleanHandoffBrief(home, convID, cwd string, maxBytes int) (handoffBriefResult, error) {
	if maxBytes <= 0 {
		maxBytes = defaultHandoffMaxBytes
	}
	cleanCwd := ""
	resolvedCwd := ""
	if strings.TrimSpace(cwd) != "" {
		cleanCwd = filepath.Clean(cwd)
		if eval, err := filepath.EvalSymlinks(cleanCwd); err == nil {
			resolvedCwd = filepath.Clean(eval)
		}
	}

	var latestCheckpoint string
	var latestPlan string
	var latestSteps []handoffStep
	var turns []handoffTurn
	var allEditedOrder []string
	var postCPEditedOrder []string
	var allCmds []handoffCmdOutcome
	var postCPCmds []handoffCmdOutcome
	seenCheckpoint := false
	pendingCmdResults := 0
	lastTurnInterrupted := false

	recordEdit := func(raw string) {
		cleaned, ok := toCleanWorkspacePath(raw, cleanCwd, resolvedCwd)
		if !ok {
			return
		}
		allEditedOrder = append(allEditedOrder, cleaned)
		if seenCheckpoint {
			postCPEditedOrder = append(postCPEditedOrder, cleaned)
		}
	}
	appendCmd := func(list []handoffCmdOutcome, cmdLine string) []handoffCmdOutcome {
		list = append(list, handoffCmdOutcome{Command: truncateUTF8(cmdLine, 140)})
		if len(list) > maxHandoffCommands {
			list = list[len(list)-maxHandoffCommands:]
		}
		return list
	}
	attachCmdSummary := func(list []handoffCmdOutcome, pending int, summary string) {
		idx := len(list) - pending
		if idx >= 0 && idx < len(list) && list[idx].Summary == "" {
			list[idx].Summary = summary
		}
	}

	if strings.TrimSpace(home) != "" && strings.TrimSpace(convID) != "" {
		logsDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convID, ".system_generated", "logs")
		transcriptPath := filepath.Join(logsDir, "transcript_full.jsonl")
		if _, err := os.Stat(transcriptPath); err != nil {
			transcriptPath = filepath.Join(logsDir, "transcript.jsonl")
		}
		if f, err := os.Open(transcriptPath); err == nil {
			defer func() { _ = f.Close() }()
			reader := bufio.NewReaderSize(f, 64*1024)
			for {
				line, readErr := readTranscriptLine(reader, maxTranscriptLineBytes)
				trimmed := strings.TrimSpace(line)
				if trimmed != "" {
					var entry map[string]any
					if json.Unmarshal([]byte(trimmed), &entry) == nil && entry != nil {
						delete(entry, "step_index")
						delete(entry, "thinking")
						delete(entry, "thought")

						kind := strings.ToUpper(strings.TrimSpace(getString(entry, "type")))
						calls := collectEntryToolCalls(entry)
						runCmdsInEntry := 0
						for _, call := range calls {
							name := strings.ToLower(strings.TrimSpace(firstNonEmptyText(call["name"], call["tool"], call["tool_name"])))
							args := parseToolCallArgs(call)
							switch {
							case strings.Contains(name, "edit") || strings.Contains(name, "write") || strings.Contains(name, "replace") || strings.Contains(name, "patch"):
								if args != nil {
									for _, k := range []string{"Path", "path", "TargetFile", "target_file", "file_path", "file"} {
										if v := strings.TrimSpace(getString(args, k)); v != "" {
											recordEdit(v)
										}
									}
								}
							case name == "update_steps":
								if args != nil {
									if parsed := parseStepsSlice(args["steps"]); len(parsed) > 0 {
										latestSteps = parsed
									}
								}
							case name == "exit_plan_mode":
								if args != nil {
									if p := firstRawText(args["plan"], args["reason"]); p != "" {
										latestPlan = p
									}
								}
							case name == "run_command":
								if args != nil {
									cmdLine := strings.Join(strings.Fields(firstRawText(args["CommandLine"], args["command"], args["cmd"])), " ")
									if cmdLine != "" {
										allCmds = appendCmd(allCmds, cmdLine)
										if seenCheckpoint {
											postCPCmds = appendCmd(postCPCmds, cmdLine)
										}
										runCmdsInEntry++
									}
								}
							}
						}

						switch kind {
						case "SYSTEM_MESSAGE", "ERROR_MESSAGE":
						case "CHECKPOINT":
							if text := extractTranscriptText(entry, "content", "summary", "text", "checkpoint"); text != "" {
								latestCheckpoint = text
								seenCheckpoint = true
								postCPEditedOrder = nil
								postCPCmds = nil
								pendingCmdResults = 0
							}
						case "GENERIC":
							if pendingCmdResults > 0 {
								if text := extractTranscriptText(entry, "content", "text", "output"); text != "" && isCommandResultGeneric(text) {
									summary := summarizeCommandOutcome(text)
									attachCmdSummary(allCmds, pendingCmdResults, summary)
									if seenCheckpoint {
										attachCmdSummary(postCPCmds, pendingCmdResults, summary)
									}
									pendingCmdResults--
								}
							}
						case "USER_INPUT":
							pendingCmdResults = 0
							source := strings.ToUpper(strings.TrimSpace(firstNonEmptyText(entry["source"], entry["input_source"])))
							if source == "" || source == "USER_EXPLICIT" || source == "USER" {
								if rawText := extractTranscriptText(entry, "content", "text", "user_input", "message"); rawText != "" {
									cleaned, uploads := parseUserInputWithUploads(rawText)
									turns = append(turns, handoffTurn{role: "user", text: cleaned, uploads: uploads})
									lastTurnInterrupted = true
								}
							}
						case "PLANNER_RESPONSE":
							pendingCmdResults = runCmdsInEntry
							text := extractTranscriptText(entry, "content", "response", "text", "message")
							if text != "" {
								turns = append(turns, handoffTurn{role: "assistant", text: text})
								lastTurnInterrupted = len(calls) > 0
							} else if len(calls) > 0 {
								lastTurnInterrupted = true
							}
						}
					}
				}
				if readErr != nil {
					break
				}
			}
		}
	}

	activeSteps := 0
	for _, s := range latestSteps {
		if s.Status == "in_progress" {
			activeSteps++
		}
	}
	activeWork := activeSteps > 0 || lastTurnInterrupted

	chosenEdits := postCPEditedOrder
	if len(chosenEdits) == 0 {
		chosenEdits = allEditedOrder
	}
	var recentEdits []string
	seenEdit := map[string]bool{}
	for i := len(chosenEdits) - 1; i >= 0; i-- {
		p := chosenEdits[i]
		if !seenEdit[p] {
			seenEdit[p] = true
			recentEdits = append(recentEdits, p)
		}
	}
	totalEdited := len(recentEdits)
	if len(recentEdits) > maxHandoffEditedFiles {
		recentEdits = recentEdits[:maxHandoffEditedFiles]
	}

	replacements, stagedMedia, stagedArtifacts, allStaged := stageHandoffAssets(home, convID, cwd, turns)
	for i := range turns {
		turns[i].text = redactHandoffText(applyPathReplacements(turns[i].text, replacements), convID)
	}
	latestPlan = redactHandoffText(applyPathReplacements(latestPlan, replacements), convID)
	latestCheckpoint = redactHandoffText(applyPathReplacements(latestCheckpoint, replacements), convID)

	gitState := collectCompactGitState(cwd)

	var header strings.Builder
	header.WriteString("# Clean Session Handoff\n\n")
	if activeWork {
		header.WriteString("Continue the active in-progress task cleanly without re-asking or repeating completed steps.\n")
	} else {
		header.WriteString("Continue the current task cleanly in this fresh session. Previous account and trajectory metadata have been omitted.\n")
	}
	if cleanCwd != "" {
		header.WriteString("\n## Workspace\n")
		header.WriteString("- Path: `" + cleanCwd + "`\n")
		if gitState.branch != "" {
			header.WriteString("- Branch: `" + redactHandoffText(gitState.branch, convID) + "`\n")
		}
	}

	// Prepare raw full content for Sections 1..4 (Section 0 Exchange renders dynamically to its assigned budget).
	var planSB strings.Builder
	if len(latestSteps) > 0 || latestPlan != "" || len(stagedArtifacts) > 0 {
		planSB.WriteString("\n## Live Progress & Active Plan\n")
		for _, s := range latestSteps {
			mark := "[ ]"
			switch s.Status {
			case "done":
				mark = "[x]"
			case "in_progress":
				mark = "[>]"
			case "skipped":
				mark = "[-]"
			case "failed":
				mark = "[!]"
			}
			planSB.WriteString("- " + mark + " " + redactHandoffText(s.Title, convID) + "\n")
		}
		if len(stagedArtifacts) > 0 {
			planSB.WriteString("\n### Staged Artifacts\n")
			for _, aPath := range stagedArtifacts {
				planSB.WriteString("- `" + aPath + "`\n")
			}
		}
		if latestPlan != "" {
			planSB.WriteString("\n### Plan Summary\n" + latestPlan + "\n")
		}
	}

	chosenCmds := postCPCmds
	if len(chosenCmds) == 0 {
		chosenCmds = allCmds
	}

	var deltaSB strings.Builder
	if len(recentEdits) > 0 || len(chosenCmds) > 0 {
		if seenCheckpoint {
			deltaSB.WriteString("\n## Post-Checkpoint Changes & Recently Modified Files\n")
		} else {
			deltaSB.WriteString("\n## Recent Changes & Commands\n")
		}
		for _, p := range recentEdits {
			deltaSB.WriteString("- `" + redactHandoffText(p, convID) + "`\n")
		}
		if len(chosenCmds) > 0 {
			deltaSB.WriteString("\n### Recent Commands\n")
			for _, c := range chosenCmds {
				line := "- `" + redactHandoffText(c.Command, convID) + "`"
				if c.Summary != "" {
					line += " -> " + redactHandoffText(c.Summary, convID)
				}
				deltaSB.WriteString(line + "\n")
			}
		}
	}

	var cpSB strings.Builder
	if digest := compactCheckpointDigest(latestCheckpoint); digest != "" {
		cpSB.WriteString("\n## Checkpoint Digest\n")
		cpSB.WriteString(digest + "\n")
	}

	var gitSB strings.Builder
	if gitState.body != "" {
		gitSB.WriteString("\n## Workspace Git State\n")
		gitSB.WriteString(redactHandoffText(gitState.body, convID) + "\n")
	}

	avail := maxBytes - header.Len() - 32
	fullExchange := renderExchangeSection(turns, stagedMedia, max(avail, 256))
	rawSecs := [5]string{fullExchange, planSB.String(), deltaSB.String(), cpSB.String(), gitSB.String()}
	var rawLens [5]int
	for i := range rawSecs {
		rawLens[i] = len(rawSecs[i])
	}
	budgets := allocateSectionBudgets(avail, rawLens)

	var out strings.Builder
	out.WriteString(header.String())
	if budgets[0] > 0 {
		out.WriteString(renderExchangeSection(turns, stagedMedia, budgets[0]))
	}
	for _, idx := range []int{1, 2, 3, 4} {
		if budgets[idx] <= 0 || rawSecs[idx] == "" {
			continue
		}
		if len(rawSecs[idx]) <= budgets[idx] {
			out.WriteString(rawSecs[idx])
		} else if budgets[idx] > 48 {
			out.WriteString(truncateUTF8(rawSecs[idx], budgets[idx]-2) + "\n")
		}
	}

	result := out.String()
	if len(result) > maxBytes {
		result = truncateUTF8(result, maxBytes-16) + "\n[truncated]\n"
	}

	return handoffBriefResult{
		Markdown:        result,
		ActiveWork:      activeWork,
		StepCount:       len(latestSteps),
		ActiveStepCount: activeSteps,
		EditedFileCount: totalEdited,
		StagedFiles:     allStaged,
	}, nil
}

// buildCleanHandoffMarkdown creates a bounded, redacted Markdown context brief.
func buildCleanHandoffMarkdown(home, convID, cwd string, maxBytes int) (string, error) {
	res, err := buildCleanHandoffBrief(home, convID, cwd, maxBytes)
	if err != nil {
		return "", err
	}
	return res.Markdown, nil
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	out := s[:maxBytes]
	for len(out) > 0 && (out[len(out)-1]&0xC0) == 0x80 {
		out = out[:len(out)-1]
	}
	return strings.TrimRight(out, "\n ")
}

func handoffSlug(cwd string) string {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(filepath.Clean(cwd))))
	slug := strings.Trim(handoffSlugRE.ReplaceAllString(base, "-"), "-")
	if slug == "" {
		return "workspace"
	}
	if len(slug) > 32 {
		slug = strings.TrimRight(slug[:32], "-")
	}
	return slug
}

// writeHandoffBrief persists a clean handoff brief to
// ~/.gemini/agy-swap/handoffs/handoff-<slug>-<ts>.md with mode 0600 and prunes
// stale handoff files and old staged media directories.
func writeHandoffBrief(home, cwd, content string) (string, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		return "", fmt.Errorf("home directory is empty")
	}
	dir := filepath.Join(home, ".gemini", "agy-swap", "handoffs")
	if err := ensurePrivateDir(dir); err != nil {
		return "", err
	}
	name := fmt.Sprintf("handoff-%s-%d.md", handoffSlug(cwd), time.Now().UTC().UnixNano())
	target := filepath.Join(dir, name)
	if err := atomicWrite(target, []byte(content), 0o600); err != nil {
		return "", err
	}
	pruneOldHandoffs(dir, maxRetainedHandoffs)
	return target, nil
}

func pruneOldHandoffs(dir string, keep int) {
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > keep {
		type item struct {
			path    string
			modTime time.Time
		}
		var files []item
		for _, e := range entries {
			if e.IsDir() || !strings.HasPrefix(e.Name(), "handoff-") || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			if info, infoErr := e.Info(); infoErr == nil {
				files = append(files, item{path: filepath.Join(dir, e.Name()), modTime: info.ModTime()})
			}
		}
		if len(files) > keep {
			sort.Slice(files, func(i, j int) bool { return files[i].modTime.After(files[j].modTime) })
			for _, old := range files[keep:] {
				_ = os.Remove(old.path)
			}
		}
	}

	mediaDir := filepath.Join(dir, handoffMediaDirName)
	if mediaEntries, err := os.ReadDir(mediaDir); err == nil && len(mediaEntries) > keep {
		type dirItem struct {
			path    string
			modTime time.Time
		}
		var dirs []dirItem
		for _, e := range mediaEntries {
			if !e.IsDir() {
				continue
			}
			if info, infoErr := e.Info(); infoErr == nil {
				dirs = append(dirs, dirItem{path: filepath.Join(mediaDir, e.Name()), modTime: info.ModTime()})
			}
		}
		if len(dirs) > keep {
			sort.Slice(dirs, func(i, j int) bool { return dirs[i].modTime.After(dirs[j].modTime) })
			for _, old := range dirs[keep:] {
				_ = os.RemoveAll(old.path)
			}
		}
	}
}

// unwrapManagedAgyBinary resolves an agy-swap session-guard shell wrapper back
// to the underlying real `agy` executable so supervised runs execute `agy`
// directly without wrapper re-entry or silent `--dangerously-skip-permissions`.
func unwrapManagedAgyBinary(home, candidate string) string {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return ""
	}
	header, err := readHeaderBytes(candidate, 8192)
	if err != nil || len(header) == 0 {
		return candidate
	}
	text := string(header)
	if !strings.HasPrefix(text, "#!") || !strings.Contains(text, "Managed by agy-swap session guard") {
		return candidate
	}
	realPath := extractWrapperRealCommand(text)
	if realPath == "" && strings.TrimSpace(home) != "" {
		realPath = filepath.Join(home, ".local", "libexec", "agy")
	}
	if realPath != "" {
		if info, statErr := os.Stat(realPath); statErr == nil && !info.IsDir() {
			return realPath
		}
	}
	return candidate
}

// buildSupervisedAgyEnv constructs a clean child environment for direct `agy`
// execution: forces file token storage via the official agy 1.5.18 variable,
// marks the process as supervised to prevent wrapper re-entry, disables nested
// wrapper sync, and removes inherited WSL_INTEROP on macOS.
func buildSupervisedAgyEnv(base []string, goos string) []string {
	env := append([]string(nil), base...)
	if goos == "darwin" {
		env = withoutEnvKey(env, "WSL_INTEROP")
	}
	env = withoutEnvKey(env, "AGY_SWAP_SKIP_SYNC")
	env = withoutEnvKey(env, "AGY_SWAP_SUPERVISED")
	env = withoutEnvKey(env, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE")
	env = append(env, "AGY_SWAP_SKIP_SYNC=1", "AGY_SWAP_SUPERVISED=1", "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1")
	return env
}

// extractConversationArg returns an explicit conversation ID passed via
// agy 1.5.18 flags (--conversation, --resume, or -r), if any.
func extractConversationArg(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--conversation" || arg == "--resume" || arg == "-r":
			if i+1 < len(args) {
				if v := strings.TrimSpace(args[i+1]); v != "" && !strings.HasPrefix(v, "-") {
					return v
				}
			}
		case strings.HasPrefix(arg, "--conversation="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "--conversation=")); v != "" {
				return v
			}
		case strings.HasPrefix(arg, "--resume="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "--resume=")); v != "" {
				return v
			}
		case strings.HasPrefix(arg, "-r="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "-r=")); v != "" {
				return v
			}
		}
	}
	return ""
}

func buildHandoffRelaunchArgsWithPrompt(origArgs []string, handoffMode, handoffFile, convID, customPrompt string) []string {
	var preserved []string
	hadNonInteractivePrompt := false
	for i := 0; i < len(origArgs); i++ {
		arg := origArgs[i]
		switch {
		case arg == "-p" || arg == "--prompt" || arg == "--print":
			hadNonInteractivePrompt = true
			if i+1 < len(origArgs) && !strings.HasPrefix(origArgs[i+1], "-") {
				i++
			}
		case strings.HasPrefix(arg, "--prompt=") || strings.HasPrefix(arg, "--print=") || strings.HasPrefix(arg, "-p="):
			hadNonInteractivePrompt = true
		case arg == "-c" || arg == "--continue":
			// Strip continue-last-conversation flag so clean-summary does not
			// accidentally resume the previous account's trajectory.
		case arg == "-i" || arg == "--prompt-interactive" || arg == "--resume" || arg == "--conversation" || arg == "-r":
			if i+1 < len(origArgs) {
				i++
			}
		case strings.HasPrefix(arg, "--prompt-interactive=") || strings.HasPrefix(arg, "-i=") ||
			strings.HasPrefix(arg, "--resume=") || strings.HasPrefix(arg, "--conversation=") || strings.HasPrefix(arg, "-r="):
		default:
			preserved = append(preserved, arg)
		}
	}

	if handoffMode == "resume" && strings.TrimSpace(convID) != "" {
		return append(preserved, "--resume", convID)
	}
	if strings.TrimSpace(handoffFile) != "" {
		prompt := customPrompt
		if prompt == "" {
			prompt = fmt.Sprintf("Read %s and continue.", handoffFile)
		}
		if hadNonInteractivePrompt {
			return append(preserved, "-p", prompt)
		}
		return append(preserved, "-i", prompt)
	}
	return preserved
}

// buildHandoffRelaunchArgs builds the argument vector for relaunching `agy`
// after an account swap while preserving user model/output flags and never
// silently injecting `--dangerously-skip-permissions`.
func buildHandoffRelaunchArgs(origArgs []string, handoffMode, handoffFile, convID string) []string {
	return buildHandoffRelaunchArgsWithPrompt(origArgs, handoffMode, handoffFile, convID, "")
}

// buildHandoffRelaunchArgsForState builds the relaunch arguments with an explicit
// continuation or readiness directive based on whether activeWork was interrupted.
func buildHandoffRelaunchArgsForState(origArgs []string, handoffMode, handoffFile, convID string, activeWork bool) []string {
	prompt := ""
	if strings.TrimSpace(handoffFile) != "" {
		if activeWork {
			prompt = fmt.Sprintf("Session auto-swapped due to quota. Read %s immediately and continue the in-progress task without re-asking or redoing completed steps.", handoffFile)
		} else {
			prompt = fmt.Sprintf("Session auto-swapped due to quota. Read %s to load context; if a user request is unanswered, answer it, otherwise confirm readiness in one line and wait.", handoffFile)
		}
	}
	return buildHandoffRelaunchArgsWithPrompt(origArgs, handoffMode, handoffFile, convID, prompt)
}

func isTransientUpstreamLine(lower string) bool {
	for _, transient := range []string{"500 internal", "502 bad gateway", "503 service", "504 gateway", "no such host", "connection reset", "i/o timeout", "tls handshake"} {
		if strings.Contains(lower, transient) {
			return true
		}
	}
	return false
}

// isQuotaExhaustedOutputLine detects real quota exhaustion signals in `agy`
// stdout/stderr/stream-json output while ignoring transient 5xx or DNS errors.
func isQuotaExhaustedOutputLine(line string) bool {
	lower := strings.ToLower(strings.TrimSpace(line))
	if lower == "" || isTransientUpstreamLine(lower) {
		return false
	}
	for _, marker := range []string{
		"resource_exhausted",
		"resourceexhausted, http 429",
		"resourceexhausted",
		"model_capacity_exhausted",
		"quota_exhausted",
		"individual quota reached",
		"third-party quota reached",
		"quota exceeded",
		"rate limit exceeded",
		"exhausted your capacity",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isAuthExpiredOutputLine detects permanent auth/token failure signals in `agy`
// output/logs while ignoring transient upstream or network errors.
func isAuthExpiredOutputLine(line string) bool {
	lower := strings.ToLower(strings.TrimSpace(line))
	if lower == "" || isTransientUpstreamLine(lower) {
		return false
	}
	for _, marker := range []string{
		"http 401",
		"unauthenticated",
		"invalid_grant",
		"token expired",
		"expired=true",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// isRealAgyLogErrorLine filters out informational monitor/runner lines and
// harmless startup polling noise so only genuine error log entries trigger auto-swap.
func isRealAgyLogErrorLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return false
	}
	if strings.Contains(trimmed, "llm_monitor.go") ||
		strings.Contains(trimmed, "runner.go") ||
		strings.Contains(trimmed, "Failed to poll ListExperiments") ||
		strings.Contains(trimmed, "Singleflight refresh failed") {
		return false
	}
	return strings.HasPrefix(trimmed, "E") ||
		strings.Contains(trimmed, "errorreport.go") ||
		strings.Contains(trimmed, "agent executor error:") ||
		strings.Contains(trimmed, "transport error (")
}

// inferExhaustedFamilyFromLine infers the affected quota family from an
// exhaustion line ("claude" for third-party, "gemini" for individual/Gemini).
func inferExhaustedFamilyFromLine(line string) string {
	lower := strings.ToLower(line)
	if strings.Contains(lower, "third-party quota") || strings.Contains(lower, "3p quota") ||
		strings.Contains(lower, "claude") || strings.Contains(lower, "anthropic") ||
		strings.Contains(lower, "gpt") || strings.Contains(lower, "openai") {
		return "claude"
	}
	if strings.Contains(lower, "individual quota") || strings.Contains(lower, "gemini") {
		return "gemini"
	}
	return ""
}

func hasLogFileFlag(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--log-file" && i+1 < len(args) {
			return strings.TrimSpace(args[i+1]), true
		}
		if strings.HasPrefix(arg, "--log-file=") {
			return strings.TrimSpace(strings.TrimPrefix(arg, "--log-file=")), true
		}
	}
	return "", false
}
