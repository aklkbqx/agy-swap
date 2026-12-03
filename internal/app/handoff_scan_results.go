package app

import (
	"fmt"
	"strings"
)

func (s *handoffTranscriptScan) consumeGenericResult(entry map[string]any) {
	callID := extractToolCallID(entry)
	toolName := strings.ToLower(strings.TrimSpace(firstNonEmptyText(entry["tool_name"], entry["name"], entry["tool"])))
	text := extractTranscriptText(entry, "content", "text", "output", "response", "result", "error")
	if text == "" && entry["answers"] == nil {
		return
	}
	// Capture plan mode transitions BEFORE matchPendingCall / isIgnorableGenericNoise
	// drops "Plan mode is on." / "Plan mode is off." lines.
	s.observePlanModeGeneric(text)

	idx := s.matchPendingCall(callID, toolName, entry, text)
	if idx < 0 {
		return
	}
	matched := s.pendingCalls[idx]
	s.pendingCalls = append(s.pendingCalls[:idx], s.pendingCalls[idx+1:]...)

	switch matched.kind {
	case "cmd":
		s.applyCmdResult(matched.cmdSeq, text)
	case "edit":
		if isToolErrorGeneric(entry, text) {
			s.markEditFailed(matched.editSeq)
			s.recordNonShellTool(handoffToolAction{
				CallID:  matched.callID,
				Name:    matched.name,
				KeyArgs: matched.keyArgs,
				Outcome: truncateRunes(cleanCommandOutputBody(text, 400), 300),
				Failed:  true,
			})
		}
	case "ask_question":
		ans := extractAskQuestionAnswer(entry, text)
		if ans != "" || matched.question != "" {
			qa := handoffQAPair{CallID: matched.callID, Question: matched.question, Answer: ans}
			s.allQAs = append(s.allQAs, qa)
			if s.seenCheckpoint {
				s.postCPQAs = append(s.postCPQAs, qa)
			}
		}
	case "read":
		if isToolErrorGeneric(entry, text) {
			s.recordNonShellTool(handoffToolAction{
				CallID:  matched.callID,
				Name:    matched.name,
				KeyArgs: matched.keyArgs,
				Outcome: truncateRunes(cleanCommandOutputBody(text, 400), 300),
				Failed:  true,
			})
		}
	default:
		if !isIgnorableGenericNoise(text) {
			s.recordNonShellTool(handoffToolAction{
				CallID:  matched.callID,
				Name:    matched.name,
				KeyArgs: matched.keyArgs,
				Outcome: truncateRunes(cleanCommandOutputBody(text, 1200), 800),
				Failed:  isToolErrorGeneric(entry, text),
			})
		}
	}
}

func (s *handoffTranscriptScan) matchPendingCall(callID, toolName string, entry map[string]any, text string) int {
	if callID != "" {
		for i, p := range s.pendingCalls {
			if p.callID != "" && p.callID == callID {
				return i
			}
		}
	}
	if toolName == "run_command" || isCommandResultGeneric(text) {
		return s.findPendingByKind("cmd")
	}
	if toolName == "ask_question" || toolName == "ask_user_question" || entry["answers"] != nil {
		return s.findPendingByKind("ask_question")
	}
	if toolName == "read_file" || toolName == "view_file" || isReadFileGeneric(text) {
		return s.findPendingByKind("read")
	}
	if isEditSuccessGeneric(text) || strings.Contains(toolName, "edit") || strings.Contains(toolName, "write") || strings.Contains(toolName, "replace") || strings.Contains(toolName, "patch") {
		return s.findPendingByKind("edit")
	}
	if isToolErrorGeneric(entry, text) {
		if idx := s.findPendingByKind("edit"); idx >= 0 {
			return idx
		}
	}
	if !isIgnorableGenericNoise(text) {
		if idx := s.findPendingByKind("ask_question"); idx >= 0 {
			return idx
		}
		if idx := s.findPendingByKind("other"); idx >= 0 {
			return idx
		}
	}
	return -1
}

func (s *handoffTranscriptScan) findPendingByKind(kind string) int {
	for i, p := range s.pendingCalls {
		if p.kind == kind {
			return i
		}
	}
	return -1
}

func (s *handoffTranscriptScan) applyCmdResult(cmdSeq int, text string) {
	summary := summarizeCommandOutcome(text)
	fullOut := cleanCommandOutputBody(text, maxHandoffFailedCmdFullBytes)
	failed := isFailedCommandOutput(text)
	attachHandoffCmdOutcome(s.allCmds, cmdSeq, summary, fullOut, failed)
	if s.seenCheckpoint {
		attachHandoffCmdOutcome(s.postCPCmds, cmdSeq, summary, fullOut, failed)
	}
}

func (s *handoffTranscriptScan) markEditFailed(editSeq int) {
	for i := range s.allEdits {
		if s.allEdits[i].seq == editSeq {
			s.allEdits[i].failed = true
		}
	}
	for i := range s.postCPEdits {
		if s.postCPEdits[i].seq == editSeq {
			s.postCPEdits[i].failed = true
		}
	}
}

func (s *handoffTranscriptScan) recordNonShellTool(act handoffToolAction) {
	s.allNonShellTools = appendNonShellTool(s.allNonShellTools, act)
	if s.seenCheckpoint {
		s.postCPNonShellTools = appendNonShellTool(s.postCPNonShellTools, act)
	}
}

func appendNonShellTool(list []handoffToolAction, act handoffToolAction) []handoffToolAction {
	list = append(list, act)
	if len(list) > maxHandoffNonShellTools {
		list = list[len(list)-maxHandoffNonShellTools:]
	}
	return list
}

func (s *handoffTranscriptScan) observePlanModeGeneric(text string) {
	lines := extractGenericBodyLines(text)
	if len(lines) == 0 {
		return
	}
	switch lines[0] {
	case "Plan mode is on.":
		s.planModeActive = true
	case "Plan mode is off.":
		s.planModeActive = false
	}
}

func isIgnorableGenericNoise(text string) bool {
	lines := extractGenericBodyLines(text)
	if len(lines) == 0 {
		return true
	}
	first := lines[0]
	return first == "OK" || first == "Plan mode is on." || first == "Plan mode is off." || strings.HasPrefix(first, "Task: ")
}

func (s *handoffTranscriptScan) hasUserTurn() bool {
	for _, t := range s.turns {
		if t.role == "user" {
			return true
		}
	}
	return false
}

func (s *handoffTranscriptScan) activeStepCount() int {
	n := 0
	for _, st := range s.latestSteps {
		if st.Status == "in_progress" {
			n++
		}
	}
	return n
}

// recentEdits lists distinct successfully edited files, newest first,
// preferring edits made after the checkpoint. total counts them before the cap.
func (s *handoffTranscriptScan) recentEdits() (recent []string, total int) {
	chosen := s.postCPEdits
	if len(chosen) == 0 && !s.seenCheckpoint {
		chosen = s.allEdits
	}
	seen := map[string]bool{}
	for i := len(chosen) - 1; i >= 0; i-- {
		if chosen[i].failed {
			continue
		}
		if p := chosen[i].path; p != "" && !seen[p] {
			seen[p] = true
			recent = append(recent, p)
		}
	}
	total = len(recent)
	if len(recent) > maxHandoffEditedFiles {
		recent = recent[:maxHandoffEditedFiles]
	}
	return recent, total
}

func (s *handoffTranscriptScan) recentCommands() []handoffCmdOutcome {
	if s.seenCheckpoint {
		return s.postCPCmds
	}
	return s.allCmds
}

func (s *handoffTranscriptScan) recentQAs() []handoffQAPair {
	if len(s.postCPQAs) > 0 {
		return s.postCPQAs
	}
	if s.seenCheckpoint {
		return nil
	}
	return s.allQAs
}

func (s *handoffTranscriptScan) recentFilesRead() []handoffFileRead {
	src := s.postCPFilesRead
	if len(src) == 0 && !s.seenCheckpoint {
		src = s.allFilesRead
	}
	seen := map[string]bool{}
	out := make([]handoffFileRead, 0, min(len(src), maxHandoffFilesRead))
	for i := len(src) - 1; i >= 0; i-- {
		key := fmt.Sprintf("%s:%d:%d", src[i].Path, src[i].StartLine, src[i].EndLine)
		if src[i].Path == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, src[i])
		if len(out) >= maxHandoffFilesRead {
			break
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func (s *handoffTranscriptScan) recentNonShellTools() []handoffToolAction {
	if s.seenCheckpoint {
		return s.postCPNonShellTools
	}
	return s.allNonShellTools
}

func (s *handoffTranscriptScan) interruptedTools() []handoffToolAction {
	if !s.lastTurnInterrupted || len(s.turnTools) == 0 {
		return nil
	}
	return append([]handoffToolAction(nil), s.turnTools...)
}

func (s *handoffTranscriptScan) postCheckpointTurns() []handoffTurn {
	if s.postCPTurnsStart > 0 && s.postCPTurnsStart <= len(s.turns) {
		return s.turns[s.postCPTurnsStart:]
	}
	return s.turns
}

func (s *handoffTranscriptScan) referencedTexts() []string {
	texts := make([]string, 0, len(s.turns)+2)
	for _, t := range s.turns {
		if t.text != "" {
			texts = append(texts, t.text)
		}
	}
	if s.latestPlan != "" {
		texts = append(texts, s.latestPlan)
	}
	if s.latestCheckpoint != "" {
		texts = append(texts, s.latestCheckpoint)
	}
	return texts
}

func (s *handoffTranscriptScan) rewriteForHandoffWithSet(replacements map[string]string, set HandoffRedactionSet) {
	rw := func(in string) string {
		return RewriteAndRedactHandoffTextWithSet(in, replacements, set)
	}
	for i := range s.turns {
		s.turns[i].text = rw(s.turns[i].text)
	}
	s.latestPlan = rw(s.latestPlan)
	s.latestCheckpoint = rw(s.latestCheckpoint)
	for i := range s.allCmds {
		s.allCmds[i].Command = rw(s.allCmds[i].Command)
		s.allCmds[i].Summary = rw(s.allCmds[i].Summary)
		s.allCmds[i].FullOutput = rw(s.allCmds[i].FullOutput)
	}
	for i := range s.postCPCmds {
		s.postCPCmds[i].Command = rw(s.postCPCmds[i].Command)
		s.postCPCmds[i].Summary = rw(s.postCPCmds[i].Summary)
		s.postCPCmds[i].FullOutput = rw(s.postCPCmds[i].FullOutput)
	}
	for i := range s.allQAs {
		s.allQAs[i].Question = rw(s.allQAs[i].Question)
		s.allQAs[i].Answer = rw(s.allQAs[i].Answer)
	}
	for i := range s.postCPQAs {
		s.postCPQAs[i].Question = rw(s.postCPQAs[i].Question)
		s.postCPQAs[i].Answer = rw(s.postCPQAs[i].Answer)
	}
	for i := range s.turnTools {
		s.turnTools[i].KeyArgs = rw(s.turnTools[i].KeyArgs)
	}
	for i := range s.allNonShellTools {
		s.allNonShellTools[i].KeyArgs = rw(s.allNonShellTools[i].KeyArgs)
		s.allNonShellTools[i].Outcome = rw(s.allNonShellTools[i].Outcome)
	}
	for i := range s.postCPNonShellTools {
		s.postCPNonShellTools[i].KeyArgs = rw(s.postCPNonShellTools[i].KeyArgs)
		s.postCPNonShellTools[i].Outcome = rw(s.postCPNonShellTools[i].Outcome)
	}
}

func appendHandoffCmd(list []handoffCmdOutcome, cmd handoffCmdOutcome) []handoffCmdOutcome {
	list = append(list, cmd)
	if len(list) > maxHandoffCommands {
		list = list[len(list)-maxHandoffCommands:]
	}
	return list
}

func attachHandoffCmdOutcome(list []handoffCmdOutcome, cmdSeq int, summary, fullOut string, failed bool) {
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Seq == cmdSeq {
			list[i].Summary = summary
			list[i].FullOutput = fullOut
			list[i].Failed = failed
			return
		}
	}
}
