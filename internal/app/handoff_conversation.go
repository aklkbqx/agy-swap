package app

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// extractConversationIDFromLog reads up to the trailing 4 MiB of a per-process
// agy log file and returns the most recent coordinator conversation UUID
// associated with that specific process. User-message dispatch lines
// ("Forwarding/Sending user message to conversation") take strict priority over
// stream-exit lines so subagent or swarm-worker stream completions never hijack
// the coordinator's conversation ID.
func extractConversationIDFromLog(logPath string) string {
	id, _ := extractConversationIDFromLogWithSource(logPath)
	return id
}

func extractConversationIDFromLogWithSource(logPath string) (convID string, fromUserMsg bool) {
	logPath = strings.TrimSpace(logPath)
	if logPath == "" {
		return "", false
	}
	f, err := os.Open(logPath)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err == nil && info.Size() > 4*1024*1024 {
		_, _ = f.Seek(info.Size()-4*1024*1024, io.SeekStart)
	}
	raw, err := io.ReadAll(io.LimitReader(f, 4*1024*1024))
	if err != nil || len(raw) == 0 {
		return "", false
	}
	text := string(raw)
	if userMatches := handoffLogUserMsgConvIDRE.FindAllStringSubmatch(text, -1); len(userMatches) > 0 {
		return strings.TrimSpace(userMatches[len(userMatches)-1][1]), true
	}
	matches := handoffLogConvIDRE.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return "", false
	}
	return strings.TrimSpace(matches[len(matches)-1][1]), false
}

// isChildConversationOf reports whether childID is recorded as a subagent or
// swarm worker under parentID's .system_generated metadata directory.
func isChildConversationOf(home, parentID, childID string) bool {
	home = strings.TrimSpace(home)
	parentID = strings.TrimSpace(parentID)
	childID = strings.TrimSpace(childID)
	if home == "" || !isSafeConversationIDSegment(parentID) || !isSafeConversationIDSegment(childID) || strings.EqualFold(parentID, childID) {
		return false
	}
	quotedChild := `"` + childID + `"`
	for _, surface := range []string{"antigravity-cli", "antigravity"} {
		sysDir := filepath.Join(home, ".gemini", surface, "brain", parentID, ".system_generated")
		subDir := filepath.Join(sysDir, "subagents")
		if _, err := os.Stat(filepath.Join(subDir, childID+".json")); err == nil {
			return true
		}
		if entries, err := os.ReadDir(subDir); err == nil {
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(lowerASCII(entry.Name()), ".json") {
					continue
				}
				if raw, readErr := readBoundedRegularFile(filepath.Join(subDir, entry.Name()), maxSubagentMetaFileBytes); readErr == nil && strings.Contains(string(raw), quotedChild) {
					return true
				}
			}
		}
		membersPath := filepath.Join(sysDir, "swarm", "members.json")
		if raw, readErr := readBoundedRegularFile(membersPath, maxSwarmMetaBytes); readErr == nil && strings.Contains(string(raw), quotedChild) {
			return true
		}
	}
	return false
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
	cleanCwd, resolvedCwd := normalizedConversationCwds(cwd)
	if id := lookupLastConversationCache(home, cleanCwd, resolvedCwd); id != "" {
		return id
	}
	return scanHistoryConversationID(home, cleanCwd, resolvedCwd)
}

func normalizedConversationCwds(cwd string) (cleanCwd, resolvedCwd string) {
	if strings.TrimSpace(cwd) == "" {
		return "", ""
	}
	cleanCwd = filepath.Clean(cwd)
	if eval, err := filepath.EvalSymlinks(cleanCwd); err == nil {
		resolvedCwd = filepath.Clean(eval)
	}
	return cleanCwd, resolvedCwd
}

func lookupLastConversationCache(home, cleanCwd, resolvedCwd string) string {
	lastPath := filepath.Join(home, ".gemini", "antigravity-cli", "cache", "last_conversations.json")
	raw, err := os.ReadFile(lastPath)
	if err != nil || len(raw) == 0 {
		return ""
	}
	var mapping map[string]string
	if json.Unmarshal(raw, &mapping) != nil || len(mapping) == 0 {
		return ""
	}
	for _, candidate := range []string{cleanCwd, resolvedCwd} {
		if candidate != "" {
			if id := strings.TrimSpace(mapping[candidate]); id != "" {
				return id
			}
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
	return ""
}

func scanHistoryConversationID(home, cleanCwd, resolvedCwd string) string {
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
	if cleanCwd != "" || resolvedCwd != "" {
		return ""
	}
	return latestAny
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
