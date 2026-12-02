package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// buildHandoffContextMarkdown builds the Tier-2 Redacted Context Bundle
// (max 192 KB) containing untruncated redacted post-checkpoint turns, full
// redacted checkpoint, full failed traces, Q&A decisions, non-shell tool
// summaries, and scoped git diffs — with zero convID or thinking blocks.
func buildHandoffContextMarkdown(
	scan *handoffTranscriptScan,
	gitState compactGitState,
	convID string,
	redactEmails []string,
	maxBytes int,
) string {
	if scan == nil {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = defaultHandoffContextMaxBytes
	}

	var sections []string
	if turnsSec := renderContextTurnsSection(scan.seenCheckpoint, scan.postCheckpointTurns()); turnsSec != "" {
		sections = append(sections, turnsSec)
	}
	if cpSec := renderContextCheckpointSection(scan.latestCheckpoint); cpSec != "" {
		sections = append(sections, cpSec)
	}
	if failedSec := renderContextFailedCommandsSection(scan.recentCommands(), convID, redactEmails); failedSec != "" {
		sections = append(sections, failedSec)
	}
	if qaSec := renderContextQASection(scan.recentQAs()); qaSec != "" {
		sections = append(sections, qaSec)
	}
	if toolSec := renderContextNonShellSection(scan.recentNonShellTools()); toolSec != "" {
		sections = append(sections, toolSec)
	}
	if diffSec := renderContextScopedDiffSection(gitState.scopedDiff, convID, redactEmails); diffSec != "" {
		sections = append(sections, diffSec)
	}
	if len(sections) == 0 {
		return ""
	}

	const header = "# Redacted Handoff Context Bundle\n\nOn-demand reference bundle for verifying details summarized in the Tier-1 handoff brief.\n"
	full := header + strings.Join(sections, "")
	if len(full) <= maxBytes {
		return full
	}

	// Budget-fit sections cleanly so no single massive section crowds out others.
	avail := maxBytes - len(header) - 24
	if avail <= 64 {
		return truncateUTF8(full, maxBytes)
	}
	var out strings.Builder
	out.WriteString(header)
	perSecShare := avail / len(sections)
	remaining := avail
	for i, sec := range sections {
		if remaining <= 48 {
			break
		}
		secLeft := len(sections) - i
		fair := max(perSecShare, remaining/secLeft)
		if len(sec) <= fair {
			out.WriteString(sec)
			remaining -= len(sec)
			continue
		}
		if len(sec) <= remaining && i == len(sections)-1 {
			out.WriteString(sec)
			remaining -= len(sec)
			continue
		}
		trimmed := truncateUTF8(sec, fair-24) + "\n[...truncated]\n"
		out.WriteString(trimmed)
		remaining -= len(trimmed)
	}
	res := out.String()
	if len(res) > maxBytes {
		return truncateUTF8(res, maxBytes-16) + "\n[truncated]\n"
	}
	return res
}

func renderContextTurnsSection(seenCheckpoint bool, turns []handoffTurn) string {
	if len(turns) == 0 {
		return ""
	}
	var sb strings.Builder
	if seenCheckpoint {
		sb.WriteString("\n## Post-Checkpoint Conversation Turns\n")
	} else {
		sb.WriteString("\n## Conversation Turns\n")
	}
	for _, t := range turns {
		if strings.TrimSpace(t.text) == "" {
			continue
		}
		label := "User"
		if t.role == "assistant" {
			label = "Assistant"
		}
		sb.WriteString("\n### " + label + "\n" + t.text + "\n")
	}
	return sb.String()
}

func renderContextCheckpointSection(latestCheckpoint string) string {
	digest := compactCheckpointDigest(latestCheckpoint)
	if digest == "" {
		return ""
	}
	return "\n## Full Redacted Checkpoint\n" + digest + "\n"
}

func renderContextFailedCommandsSection(cmds []handoffCmdOutcome, convID string, redactEmails []string) string {
	var sb strings.Builder
	count := 0
	for _, c := range cmds {
		if !c.Failed {
			continue
		}
		body := c.FullOutput
		if body == "" {
			body = c.Summary
		}
		if body == "" {
			continue
		}
		if count == 0 {
			sb.WriteString("\n## Failed Command Traces\n")
		}
		count++
		sb.WriteString("\n### `" + redactHandoffTextWithEmails(c.Command, convID, redactEmails) + "`\n")
		sb.WriteString("```text\n" + redactHandoffTextWithEmails(body, convID, redactEmails) + "\n```\n")
	}
	return sb.String()
}

func renderContextQASection(qas []handoffQAPair) string {
	if len(qas) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n## User Decisions (ask_question Q&A)\n")
	for _, qa := range qas {
		if qa.Question != "" {
			sb.WriteString("- **Question:** " + qa.Question + "\n")
		}
		if qa.Answer != "" {
			sb.WriteString("  - **Answer:** " + qa.Answer + "\n")
		}
	}
	return sb.String()
}

func renderContextNonShellSection(tools []handoffToolAction) string {
	if len(tools) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("\n## Non-Shell Tool Summaries\n")
	for _, t := range tools {
		status := ""
		if t.Failed {
			status = " [failed]"
		}
		sb.WriteString("\n### `" + t.Name + "`" + status)
		if t.KeyArgs != "" {
			sb.WriteString(" — " + t.KeyArgs)
		}
		sb.WriteString("\n")
		if t.Outcome != "" {
			sb.WriteString("```text\n" + t.Outcome + "\n```\n")
		}
	}
	return sb.String()
}

func renderContextScopedDiffSection(scopedDiff, convID string, redactEmails []string) string {
	if strings.TrimSpace(scopedDiff) == "" {
		return ""
	}
	redacted := redactHandoffTextWithEmails(scopedDiff, convID, redactEmails)
	if redacted == "" {
		return ""
	}
	return "\n## Scoped Git Diff\n```diff\n" + redacted + "\n```\n"
}

type contextTOCSection struct {
	title     string
	startLine int
	endLine   int
}

func parseContextBundleSections(contextMD string) []contextTOCSection {
	if strings.TrimSpace(contextMD) == "" {
		return nil
	}
	lines := strings.Split(contextMD, "\n")
	var secs []contextTOCSection
	inFence := false
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			inFence = !inFence
			continue
		}
		if !inFence && strings.HasPrefix(trim, "## ") {
			title := strings.TrimSpace(strings.TrimPrefix(trim, "## "))
			if title == "" {
				continue
			}
			secs = append(secs, contextTOCSection{title: title, startLine: i + 1})
		}
	}
	for i := range secs {
		end := len(lines)
		if i+1 < len(secs) {
			end = secs[i+1].startLine - 1
		}
		for end > secs[i].startLine && strings.TrimSpace(lines[end-1]) == "" {
			end--
		}
		secs[i].endLine = end
	}
	return secs
}

// buildContextBundleTOC renders a compact Table of Contents with exact file
// path and 1-based section line ranges for Tier-1 injection.
func buildContextBundleTOC(contextPath, contextMD string) string {
	if strings.TrimSpace(contextPath) == "" || strings.TrimSpace(contextMD) == "" {
		return ""
	}
	secs := parseContextBundleSections(contextMD)
	var sb strings.Builder
	sb.WriteString("\n## On-Demand Context Bundle\n")
	sb.WriteString("Full redacted details are saved at `" + contextPath + "` (use `read_file` with these line ranges to verify truncated details instead of guessing):\n")
	for _, s := range secs {
		fmt.Fprintf(&sb, "- `%s`: L%d-%d\n", s.title, s.startLine, s.endLine)
	}
	return sb.String()
}

func injectContextBundleTOC(briefMD, toc string) string {
	if strings.TrimSpace(toc) == "" {
		return briefMD
	}
	// Insert right before the first content section after Workspace so the
	// agent sees the on-demand context pointer immediately near the top.
	for _, anchor := range []string{"\n## Latest Request & Exchange\n", "\n## Live Progress & Active Plan\n", "\n## Checkpoint Digest\n"} {
		if idx := strings.Index(briefMD, anchor); idx >= 0 {
			return briefMD[:idx] + "\n" + strings.TrimPrefix(toc, "\n") + briefMD[idx:]
		}
	}
	return strings.TrimRight(briefMD, "\n") + "\n" + toc
}

// collectTaskTrackerPointer detects active .task-brain or .beads trackers in
// cwd and returns a compact pointer summary without failing on missing files.
func collectTaskTrackerPointer(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	var lines []string
	tbDir := filepath.Join(cwd, ".task-brain")
	if info, err := os.Stat(tbDir); err == nil && info.IsDir() {
		lines = append(lines, collectTaskBrainSummary(tbDir)...)
	}
	beadsDir := filepath.Join(cwd, ".beads")
	if info, err := os.Stat(beadsDir); err == nil && info.IsDir() {
		lines = append(lines, collectBeadsSummary(".beads", beadsDir)...)
	} else if info, err := os.Stat(filepath.Join(tbDir, ".beads")); err == nil && info.IsDir() {
		lines = append(lines, collectBeadsSummary(".task-brain/.beads", filepath.Join(tbDir, ".beads"))...)
	}
	return strings.Join(lines, "\n")
}

func collectTaskBrainSummary(tbDir string) []string {
	var lines []string
	featurePath := filepath.Join(tbDir, "feature-list.json")
	raw, err := os.ReadFile(featurePath)
	if err != nil || len(raw) == 0 || len(raw) > 128*1024 {
		lines = append(lines, "- `.task-brain/` present")
		return lines
	}
	var doc struct {
		Features []struct {
			ID     string `json:"id"`
			Title  string `json:"title"`
			Status string `json:"status"`
		} `json:"features"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		lines = append(lines, "- `.task-brain/feature-list.json` present")
		return lines
	}
	lines = append(lines, "- `.task-brain/feature-list.json`:")
	shown := 0
	for _, f := range doc.Features {
		status := strings.ToLower(strings.TrimSpace(f.Status))
		if status != "in_progress" && status != "pending" && status != "blocked" {
			continue
		}
		lines = append(lines, fmt.Sprintf("  - `%s` [%s] %s", strings.TrimSpace(f.ID), status, truncateRunes(strings.TrimSpace(f.Title), 140)))
		shown++
		if shown >= 5 {
			break
		}
	}
	if shown == 0 {
		lines = []string{"- `.task-brain/feature-list.json` (no active features)"}
	}
	if _, statErr := os.Stat(filepath.Join(tbDir, "progress.md")); statErr == nil {
		lines = append(lines, "- `.task-brain/progress.md` available")
	}
	return lines
}

func collectBeadsSummary(label, beadsDir string) []string {
	issuesPath := filepath.Join(beadsDir, "issues.jsonl")
	f, err := os.Open(issuesPath)
	if err != nil {
		return []string{"- `" + label + "/` present"}
	}
	defer func() { _ = f.Close() }()
	var active []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
	for scanner.Scan() {
		var item struct {
			ID     string `json:"id"`
			Title  string `json:"title"`
			Status string `json:"status"`
		}
		if json.Unmarshal(scanner.Bytes(), &item) != nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(item.Status), "in_progress") {
			active = append(active, fmt.Sprintf("  - `%s` [in_progress] %s", strings.TrimSpace(item.ID), truncateRunes(strings.TrimSpace(item.Title), 140)))
			if len(active) >= 5 {
				break
			}
		}
	}
	if len(active) == 0 {
		return []string{"- `" + label + "/` present"}
	}
	return append([]string{"- `" + label + "/`:"}, active...)
}
