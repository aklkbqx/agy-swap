package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type handoffEditRecord struct {
	seq    int
	path   string
	failed bool
}

type pendingHandoffCall struct {
	callID   string
	name     string
	kind     string // "cmd", "edit", "ask_question", "read", "other"
	keyArgs  string
	editSeq  int
	cmdSeq   int
	question string
}

// handoffTranscriptScan collects what a 2-tier clean handoff brief needs from
// one pass over a conversation transcript: turns, checkpoint, plan/steps,
// edited files, commands, ask_question Q&A, files read, in-flight tools, and
// non-shell tool summaries.
type handoffTranscriptScan struct {
	cleanCwd, resolvedCwd string

	latestCheckpoint    string
	latestPlan          string
	latestSteps         []handoffStep
	preCheckpointSteps  []handoffStep
	turns               []handoffTurn
	postCPTurnsStart    int
	allEdits            []handoffEditRecord
	postCPEdits         []handoffEditRecord
	allCmds             []handoffCmdOutcome
	postCPCmds          []handoffCmdOutcome
	allQAs              []handoffQAPair
	postCPQAs           []handoffQAPair
	allFilesRead        []handoffFileRead
	postCPFilesRead     []handoffFileRead
	allNonShellTools    []handoffToolAction
	postCPNonShellTools []handoffToolAction
	turnTools           []handoffToolAction
	pendingCalls        []pendingHandoffCall

	seenCheckpoint      bool
	lastTurnInterrupted bool
	planModeActive      bool
	planModeExplicit    bool
	nextEditSeq         int
	nextCmdSeq          int
}

func (s *handoffTranscriptScan) clone() *handoffTranscriptScan {
	if s == nil {
		return nil
	}
	cp := *s
	cp.latestSteps = append([]handoffStep(nil), s.latestSteps...)
	cp.preCheckpointSteps = append([]handoffStep(nil), s.preCheckpointSteps...)
	if len(s.turns) > 0 {
		cp.turns = make([]handoffTurn, len(s.turns))
		for i, t := range s.turns {
			t.uploads = append([]string(nil), t.uploads...)
			cp.turns[i] = t
		}
	}
	cp.allEdits = append([]handoffEditRecord(nil), s.allEdits...)
	cp.postCPEdits = append([]handoffEditRecord(nil), s.postCPEdits...)
	cp.allCmds = append([]handoffCmdOutcome(nil), s.allCmds...)
	cp.postCPCmds = append([]handoffCmdOutcome(nil), s.postCPCmds...)
	cp.allQAs = append([]handoffQAPair(nil), s.allQAs...)
	cp.postCPQAs = append([]handoffQAPair(nil), s.postCPQAs...)
	cp.allFilesRead = append([]handoffFileRead(nil), s.allFilesRead...)
	cp.postCPFilesRead = append([]handoffFileRead(nil), s.postCPFilesRead...)
	cp.allNonShellTools = append([]handoffToolAction(nil), s.allNonShellTools...)
	cp.postCPNonShellTools = append([]handoffToolAction(nil), s.postCPNonShellTools...)
	cp.turnTools = append([]handoffToolAction(nil), s.turnTools...)
	cp.pendingCalls = append([]pendingHandoffCall(nil), s.pendingCalls...)
	return &cp
}

func newHandoffTranscriptScan(cwd string) *handoffTranscriptScan {
	s := &handoffTranscriptScan{}
	if strings.TrimSpace(cwd) != "" {
		s.cleanCwd = filepath.Clean(cwd)
		if eval, err := filepath.EvalSymlinks(s.cleanCwd); err == nil {
			s.resolvedCwd = filepath.Clean(eval)
		}
	}
	return s
}

// readTranscript scans the conversation's transcript. A missing transcript
// leaves the scan empty.
func (s *handoffTranscriptScan) readTranscript(home, convID string) {
	if strings.TrimSpace(home) == "" || strings.TrimSpace(convID) == "" {
		return
	}
	f, err := os.Open(conversationTranscriptPath(home, convID))
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, readErr := readTranscriptLine(reader, maxTranscriptLineBytes)
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			var entry map[string]any
			if json.Unmarshal([]byte(trimmed), &entry) == nil && entry != nil {
				s.consumeEntry(entry)
			}
		}
		if readErr != nil {
			return
		}
	}
}

func (s *handoffTranscriptScan) consumeEntry(entry map[string]any) {
	if !SanitizeTranscriptEntry(entry) {
		return
	}

	kind := strings.ToUpper(strings.TrimSpace(getString(entry, "type")))
	switch kind {
	case "CHECKPOINT":
		s.consumeCheckpoint(entry)
		return
	case "GENERIC":
		s.consumeGenericResult(entry)
		return
	case "USER_INPUT":
		s.consumeUserInput(entry)
		return
	}

	calls := collectEntryToolCalls(entry)
	substantiveCalls := 0
	for _, call := range calls {
		if s.consumeToolCall(call) {
			substantiveCalls++
		}
	}
	if kind == "PLANNER_RESPONSE" {
		s.consumePlannerResponse(entry, len(calls), substantiveCalls)
	}
}

// consumeToolCall records edits, steps, plans, reads, ask_question, commands,
// and non-shell tool invocations. It reports whether the call is substantive
// (non-bookkeeping, i.e., not a standalone update_steps call).
func (s *handoffTranscriptScan) consumeToolCall(call map[string]any) bool {
	name := strings.ToLower(strings.TrimSpace(firstNonEmptyText(call["name"], call["tool"], call["tool_name"])))
	if name == "" {
		return false
	}
	callID := extractToolCallID(call)
	args := parseToolCallArgs(call)
	if args == nil {
		args = map[string]any{}
	}

	switch {
	case name == "update_steps":
		if parsed := parseStepsSlice(args["steps"]); len(parsed) > 0 {
			s.latestSteps = parsed
		}
		return false
	case name == "enter_plan_mode":
		s.planModeActive = true
		s.planModeExplicit = true
		s.recordTurnTool(callID, name, "enter plan mode")
		return true
	case name == "exit_plan_mode":
		s.planModeActive = false
		s.planModeExplicit = true
		if p := firstRawText(args["plan"], args["reason"]); p != "" {
			s.latestPlan = p
		}
		s.recordTurnTool(callID, name, "exit plan mode")
		return true
	case name == "ask_question" || name == "ask_user_question":
		q := extractAskQuestionSummary(args)
		s.pushPendingCall(pendingHandoffCall{
			callID:   callID,
			name:     name,
			kind:     "ask_question",
			keyArgs:  q,
			question: q,
		})
		s.recordTurnTool(callID, name, q)
		return true
	case name == "read_file" || name == "view_file" || name == "read_notebook":
		key := s.recordFileReadCall(callID, name, args)
		s.recordTurnTool(callID, name, key)
		return true
	case strings.Contains(name, "edit") || strings.Contains(name, "write") || strings.Contains(name, "replace") || strings.Contains(name, "patch"):
		key := s.recordEditCall(callID, name, args)
		s.recordTurnTool(callID, name, key)
		return true
	case name == "run_command":
		cmdLine := strings.Join(strings.Fields(firstRawText(args["CommandLine"], args["command"], args["cmd"])), " ")
		if cmdLine == "" {
			return false
		}
		s.nextCmdSeq++
		seq := s.nextCmdSeq
		truncated := truncateRunes(cmdLine, 280)
		s.allCmds = appendHandoffCmd(s.allCmds, handoffCmdOutcome{Seq: seq, CallID: callID, Command: truncated})
		if s.seenCheckpoint {
			s.postCPCmds = appendHandoffCmd(s.postCPCmds, handoffCmdOutcome{Seq: seq, CallID: callID, Command: truncated})
		}
		s.pushPendingCall(pendingHandoffCall{
			callID:  callID,
			name:    name,
			kind:    "cmd",
			keyArgs: truncated,
			cmdSeq:  seq,
		})
		s.recordTurnTool(callID, name, truncated)
		return true
	default:
		key := summarizeGenericToolArgs(args)
		s.pushPendingCall(pendingHandoffCall{
			callID:  callID,
			name:    name,
			kind:    "other",
			keyArgs: key,
		})
		s.recordTurnTool(callID, name, key)
		return true
	}
}

func (s *handoffTranscriptScan) recordEditCall(callID, name string, args map[string]any) string {
	var paths []string
	for _, k := range []string{"Path", "path", "TargetFile", "target_file", "file_path", "file"} {
		if v := strings.TrimSpace(getString(args, k)); v != "" {
			if isBrainSessionPath(unquoteJSONStringIfNeeded(v)) {
				continue
			}
			if cleaned, ok := toCleanWorkspacePath(v, s.cleanCwd, s.resolvedCwd); ok {
				s.nextEditSeq++
				seq := s.nextEditSeq
				rec := handoffEditRecord{seq: seq, path: cleaned}
				s.allEdits = append(s.allEdits, rec)
				if s.seenCheckpoint {
					s.postCPEdits = append(s.postCPEdits, rec)
				}
				s.pushPendingCall(pendingHandoffCall{
					callID:  callID,
					name:    name,
					kind:    "edit",
					keyArgs: cleaned,
					editSeq: seq,
				})
				paths = append(paths, cleaned)
			}
		}
	}
	return strings.Join(paths, ", ")
}

func (s *handoffTranscriptScan) recordFileReadCall(callID, name string, args map[string]any) string {
	rawPath := firstRawText(args["Path"], args["path"], args["AbsolutePath"], args["file_path"], args["file"])
	cleaned, ok := toCleanWorkspacePath(rawPath, s.cleanCwd, s.resolvedCwd)
	startLine := extractPositiveIntArg(args, "StartLine", "start_line")
	endLine := extractPositiveIntArg(args, "EndLine", "end_line")
	key := cleaned
	if key != "" && startLine > 0 {
		if endLine >= startLine {
			key = fmt.Sprintf("%s (L%d-L%d)", cleaned, startLine, endLine)
		} else {
			key = fmt.Sprintf("%s (L%d+)", cleaned, startLine)
		}
	}
	if ok && !isBrainSessionPath(rawPath) {
		fr := handoffFileRead{Path: cleaned, StartLine: startLine, EndLine: endLine}
		s.allFilesRead = append(s.allFilesRead, fr)
		if s.seenCheckpoint {
			s.postCPFilesRead = append(s.postCPFilesRead, fr)
		}
	}
	s.pushPendingCall(pendingHandoffCall{
		callID:  callID,
		name:    name,
		kind:    "read",
		keyArgs: key,
	})
	return key
}

func (s *handoffTranscriptScan) recordTurnTool(callID, name, keyArgs string) {
	s.turnTools = append(s.turnTools, handoffToolAction{
		CallID:  callID,
		Name:    name,
		KeyArgs: truncateRunes(strings.TrimSpace(keyArgs), 200),
	})
	if len(s.turnTools) > maxHandoffInFlightTools {
		s.turnTools = s.turnTools[len(s.turnTools)-maxHandoffInFlightTools:]
	}
}

func (s *handoffTranscriptScan) pushPendingCall(p pendingHandoffCall) {
	s.pendingCalls = append(s.pendingCalls, p)
	if len(s.pendingCalls) > 64 {
		s.pendingCalls = s.pendingCalls[len(s.pendingCalls)-64:]
	}
}

func (s *handoffTranscriptScan) resetForCheckpoint(text string) {
	if len(s.latestSteps) > 0 {
		s.preCheckpointSteps = append([]handoffStep(nil), s.latestSteps...)
	}
	s.latestCheckpoint = text
	s.seenCheckpoint = true
	s.latestSteps = nil
	s.latestPlan = ""
	s.postCPEdits = nil
	s.postCPCmds = nil
	s.postCPQAs = nil
	s.postCPFilesRead = nil
	s.postCPNonShellTools = nil
	s.pendingCalls = nil
	s.turnTools = nil
	s.lastTurnInterrupted = false
	s.postCPTurnsStart = len(s.turns)
	// Sticky mode/language state (such as planModeActive) must never be wiped
	// across a compaction checkpoint.
}

func (s *handoffTranscriptScan) hasIncompletePreCheckpointSteps() bool {
	for _, st := range s.preCheckpointSteps {
		switch strings.ToLower(strings.TrimSpace(st.Status)) {
		case "in_progress", "pending":
			return true
		}
	}
	return false
}

// consumeCheckpoint keeps the newest summary; it replaces older steps, plans,
// interrupted state, and post-checkpoint deltas.
func (s *handoffTranscriptScan) consumeCheckpoint(entry map[string]any) {
	text := extractTranscriptText(entry, "content", "summary", "text", "checkpoint")
	if text == "" {
		return
	}
	s.resetForCheckpoint(text)
}

func summarizeGenericToolArgs(args map[string]any) string {
	for _, k := range []string{"query", "Query", "url", "URL", "Path", "path", "name", "title", "Action", "action"} {
		if v := firstRawText(args[k]); v != "" {
			return k + "=" + truncateRunes(v, 140)
		}
	}
	return ""
}

func (s *handoffTranscriptScan) consumeUserInput(entry map[string]any) {
	s.turnTools = nil
	source := strings.ToUpper(strings.TrimSpace(firstNonEmptyText(entry["source"], entry["input_source"])))
	if source != "" && source != "USER_EXPLICIT" && source != "USER" {
		return
	}
	if rawText := extractTranscriptText(entry, "content", "text", "user_input", "message"); rawText != "" {
		cleaned, uploads := parseUserInputWithUploads(rawText)
		if isSyntheticAutoSwapPrompt(cleaned) {
			s.lastTurnInterrupted = true
			return
		}
		s.observePlanModeUserInput(cleaned)
		s.turns = append(s.turns, handoffTurn{role: "user", text: cleaned, uploads: uploads})
		s.lastTurnInterrupted = true
	}
}

func (s *handoffTranscriptScan) observePlanModeUserInput(text string) {
	for _, tok := range detectSlashCommandToken(text) {
		switch tok {
		case "/plan", "/planning":
			s.planModeActive = true
			s.planModeExplicit = true
		case "/fast":
			s.planModeActive = false
			s.planModeExplicit = true
		}
	}
}

// isSyntheticAutoSwapPrompt reports whether text is agy-swap's generated
// relaunch boilerplate so chained swaps #2..#15 never mistake continuation
// scaffolding for the user's real goal.
func isSyntheticAutoSwapPrompt(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if strings.HasPrefix(trimmed, "/") {
		if spaceIdx := strings.IndexAny(trimmed, " \t\r\n"); spaceIdx > 1 {
			switch lowerASCII(trimmed[:spaceIdx]) {
			case "/swarm", "/teamwork", "/boost", "/goal", "/plan", "/fast":
				trimmed = strings.TrimSpace(trimmed[spaceIdx+1:])
			}
		}
	}
	lower := lowerASCII(trimmed)
	for _, prefix := range []string{
		"continuing the task cleanly",
		"context budget is nearly exhausted and this session is preparing to checkpoint.",
		"session restarted after an ",
		"session auto-swapped",
		"session moved to another account",
		"session adopted the active account",
		"session swapped to a user-approved fallback account",
		"session restarted on the same account",
		"session restarted after refreshing",
		"resumed session failed",
		"resumed cross-account session failed",
		"previous relaunch with slash-mode prefix failed",
		"account quota is nearly exhausted and agy-swap is preparing to switch accounts.",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if strings.HasPrefix(lower, "session restarted.") || strings.HasPrefix(lower, "session resumed after ") {
		if strings.Contains(lower, "continue the in-progress task") ||
			strings.Contains(lower, "read ") ||
			strings.Contains(lower, "quota reset") ||
			strings.Contains(lower, "load context") {
			return true
		}
	}
	normalized := strings.ReplaceAll(lower, "\\", "/")
	return strings.HasPrefix(normalized, "read ") &&
		strings.Contains(normalized, "handoffs/handoff-") &&
		strings.HasSuffix(normalized, " and continue.")
}

func (s *handoffTranscriptScan) consumePlannerResponse(entry map[string]any, totalCalls, substantiveCalls int) {
	text := extractTranscriptText(entry, "content", "response", "text", "message", "parts")
	if text != "" {
		s.turns = append(s.turns, handoffTurn{role: "assistant", text: text})
		if substantiveCalls > 0 {
			s.lastTurnInterrupted = true
		} else {
			s.lastTurnInterrupted = false
			s.turnTools = nil
		}
		return
	}
	if substantiveCalls > 0 {
		s.lastTurnInterrupted = true
		return
	}
	if totalCalls > 0 && s.activeStepCount() == 0 && len(s.turns) > 0 && s.turns[len(s.turns)-1].role == "assistant" {
		s.lastTurnInterrupted = false
		s.turnTools = nil
	}
}
