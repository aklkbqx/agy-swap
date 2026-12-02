package app

import (
	"fmt"
	"sort"
	"strings"
)

func isCommandMetadataLine(lower string) bool {
	return strings.HasPrefix(lower, "created at:") || strings.HasPrefix(lower, "completed at:")
}

func extractGenericBodyLines(text string) []string {
	var bodyLines []string
	for _, rawLine := range strings.Split(text, "\n") {
		trim := strings.TrimSpace(rawLine)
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
	return bodyLines
}

func isReadFileGeneric(text string) bool {
	lines := extractGenericBodyLines(text)
	return len(lines) > 0 && strings.HasPrefix(lines[0], "Showing lines ")
}

func isEditSuccessGeneric(text string) bool {
	lines := extractGenericBodyLines(text)
	if len(lines) == 0 {
		return false
	}
	first := lines[0]
	return (strings.HasPrefix(first, "Made ") && strings.Contains(first, " replacement")) ||
		first == "Created file." ||
		first == "Appended to file." ||
		first == "Overwrote file."
}

func isToolErrorGeneric(entry map[string]any, text string) bool {
	if strings.TrimSpace(extractTranscriptText(entry, "error")) != "" {
		return true
	}
	lines := extractGenericBodyLines(text)
	if len(lines) == 0 {
		return false
	}
	first := lines[0]
	if strings.HasPrefix(first, "Showing lines ") {
		return false
	}
	lower := strings.ToLower(first)
	for _, marker := range []string{
		"encountered error in tool execution",
		"error:",
		"failed to ",
		"target not found",
		"target text not found",
		"no match found",
		"could not find",
		"file already exists",
		"file does not exist",
		"permission denied",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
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

func isFailedCommandOutput(raw string) bool {
	lines := extractGenericBodyLines(raw)
	for _, line := range lines {
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "command exited with code 0") || strings.HasPrefix(lower, "exit status 0") {
			continue
		}
		if strings.HasPrefix(lower, "command exited with code ") ||
			strings.HasPrefix(lower, "command timed out") ||
			strings.HasPrefix(lower, "exit status ") {
			return true
		}
		if isCommandErrorSignalLine(line, lower) {
			return true
		}
	}
	return false
}

func isCommandErrorSignalLine(trim, lower string) bool {
	return strings.HasPrefix(trim, "--- FAIL:") ||
		strings.HasPrefix(trim, "FAIL ") ||
		strings.HasPrefix(trim, "FAIL\t") ||
		strings.HasPrefix(trim, "panic:") ||
		strings.Contains(trim, "error TS") ||
		strings.HasPrefix(trim, "Traceback (most recent call last):") ||
		strings.Contains(lower, "assertionerror") ||
		strings.Contains(lower, "valueerror:") ||
		strings.Contains(lower, "typeerror:") ||
		strings.Contains(lower, "syntaxerror:") ||
		strings.Contains(lower, "referenceerror:") ||
		strings.Contains(lower, "modulenotfounderror:") ||
		strings.Contains(lower, "fatal error:") ||
		strings.Contains(lower, "compilation failed") ||
		strings.Contains(lower, "build failed") ||
		strings.Contains(lower, "error:")
}

func isCommandDetailLine(trim, lower string) bool {
	return isCommandErrorSignalLine(trim, lower) ||
		strings.HasPrefix(lower, "command exited with code") ||
		strings.HasPrefix(lower, "command timed out") ||
		strings.HasPrefix(lower, "exit status ") ||
		strings.Contains(trim, "_test.go:") ||
		strings.Contains(trim, ".go:") ||
		strings.Contains(trim, ".ts(") ||
		strings.Contains(trim, ".tsx(") ||
		strings.HasPrefix(trim, "File \"") ||
		strings.Contains(lower, "got ") && strings.Contains(lower, "want ") ||
		strings.Contains(lower, "expected ") ||
		strings.HasPrefix(trim, "FAIL") ||
		strings.HasPrefix(trim, "PASS")
}

func cleanCommandOutputBody(raw string, maxBytes int) string {
	lines := extractGenericBodyLines(raw)
	if len(lines) == 0 {
		return ""
	}
	return truncateUTF8(strings.Join(lines, "\n"), maxBytes)
}

func extractAskQuestionSummary(args map[string]any) string {
	if args == nil {
		return ""
	}
	if q := firstRawText(args["question"], args["prompt"]); q != "" {
		return truncateRunes(q, 240)
	}
	var qs []string
	for _, item := range getSlice(args["questions"]) {
		if m := getMap(item); m != nil {
			if q := strings.TrimSpace(getString(m, "question")); q != "" {
				qs = append(qs, q)
			}
		}
	}
	return truncateRunes(strings.Join(qs, " | "), 320)
}

func extractAskQuestionAnswer(entry map[string]any, fallbackText string) string {
	if rawAnswers, ok := entry["answers"]; ok && rawAnswers != nil {
		switch typed := rawAnswers.(type) {
		case map[string]any:
			keys := make([]string, 0, len(typed))
			for q := range typed {
				keys = append(keys, q)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, q := range keys {
				parts = append(parts, fmt.Sprintf("%s -> %v", q, typed[q]))
			}
			if len(parts) > 0 {
				return truncateRunes(strings.Join(parts, "; "), 600)
			}
		case []any:
			var parts []string
			for _, item := range typed {
				if m := getMap(item); m != nil {
					q := strings.TrimSpace(getString(m, "question"))
					a := firstRawText(m["answer"], m["selected"], m["value"])
					if q != "" && a != "" {
						parts = append(parts, q+" -> "+a)
					} else if a != "" {
						parts = append(parts, a)
					}
				} else if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
					parts = append(parts, strings.TrimSpace(s))
				}
			}
			if len(parts) > 0 {
				return truncateRunes(strings.Join(parts, "; "), 600)
			}
		}
	}
	lines := extractGenericBodyLines(fallbackText)
	if len(lines) == 0 {
		return ""
	}
	var cleaned []string
	for _, line := range lines {
		if strings.EqualFold(line, "user answered:") {
			continue
		}
		cleaned = append(cleaned, line)
	}
	if len(cleaned) == 0 {
		cleaned = lines
	}
	return truncateRunes(strings.Join(cleaned, " | "), 600)
}

func summarizeCommandOutcome(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	bodyLines := extractGenericBodyLines(raw)
	if len(bodyLines) == 0 {
		return ""
	}
	if isFailedCommandOutput(raw) {
		var picked []string
		for _, trim := range bodyLines {
			lower := strings.ToLower(trim)
			if isCommandDetailLine(trim, lower) {
				picked = append(picked, trim)
			}
		}
		if len(picked) == 0 {
			picked = bodyLines
		}
		return truncateUTF8(strings.Join(picked, "\n"), maxHandoffFailedCmdBytes)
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
	return truncateUTF8(strings.Join(picked, " · "), 240)
}
