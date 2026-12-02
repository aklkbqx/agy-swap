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
	nextEditSeq         int
	nextCmdSeq          int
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
	delete(entry, "step_index")
	delete(entry, "thinking")
	delete(entry, "thought")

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
	case "SYSTEM_MESSAGE", "ERROR_MESSAGE":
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
	case name == "exit_plan_mode":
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
		s.turns = append(s.turns, handoffTurn{role: "user", text: cleaned, uploads: uploads})
		s.lastTurnInterrupted = true
	}
}

func (s *handoffTranscriptScan) consumePlannerResponse(entry map[string]any, totalCalls, substantiveCalls int) {
	text := extractTranscriptText(entry, "content", "response", "text", "message")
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
