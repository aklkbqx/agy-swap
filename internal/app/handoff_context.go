package app

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxTaskBrainFeatureFileBytes = 256 * 1024
	maxTaskBrainProgressBytes    = 512 * 1024
	maxTaskBrainProgressLines    = 40
	maxTaskBrainProgressOutBytes = 4 * 1024
)

// buildHandoffContextMarkdownWithSet builds the Tier-2 Redacted Context Bundle
// using the full dynamic HandoffRedactionSet and optional pre-rendered extra
// sections (such as redacted swarm board tails, subagent tails, or worktree
// diff previews).
func buildHandoffContextMarkdownWithSet(
	scan *handoffTranscriptScan,
	gitState compactGitState,
	set HandoffRedactionSet,
	extraSections []string,
	maxBytes int,
) string {
	if scan == nil && len(extraSections) == 0 {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = defaultHandoffContextMaxBytes
	}

	var sections []string
	if scan != nil {
		if turnsSec := renderContextTurnsSection(scan.seenCheckpoint, scan.postCheckpointTurns()); turnsSec != "" {
			sections = append(sections, turnsSec)
		}
		if cpSec := renderContextCheckpointSection(scan.latestCheckpoint); cpSec != "" {
			sections = append(sections, cpSec)
		}
		if failedSec := renderContextFailedCommandsSectionWithSet(scan.recentCommands(), set); failedSec != "" {
			sections = append(sections, failedSec)
		}
		if qaSec := renderContextQASection(scan.recentQAs()); qaSec != "" {
			sections = append(sections, qaSec)
		}
		if toolSec := renderContextNonShellSection(scan.recentNonShellTools()); toolSec != "" {
			sections = append(sections, toolSec)
		}
	}
	if diffSec := renderContextScopedDiffSectionWithSet(gitState.scopedDiff, set); diffSec != "" {
		sections = append(sections, diffSec)
	}
	for _, extra := range extraSections {
		if cleaned := redactHandoffExtraSection(extra, set); cleaned != "" {
			sections = append(sections, cleaned)
		}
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

func redactHandoffExtraSection(raw string, set HandoffRedactionSet) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	redacted := redactHandoffTextPreservingLayout(trimmed, set)
	clean, _ := CanaryScanRendered(redacted, set)
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return ""
	}
	return "\n" + clean + "\n"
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

func renderContextFailedCommandsSectionWithSet(cmds []handoffCmdOutcome, set HandoffRedactionSet) string {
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
		sb.WriteString("\n### `" + sanitizeMarkdownInline(RedactHandoffTextWithSet(c.Command, set)) + "`\n")
		sb.WriteString("```text\n" + sanitizeMarkdownFenceBody(RedactHandoffTextWithSet(body, set)) + "\n```\n")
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
			sb.WriteString("```text\n" + sanitizeMarkdownFenceBody(t.Outcome) + "\n```\n")
		}
	}
	return sb.String()
}

func renderContextScopedDiffSectionWithSet(scopedDiff string, set HandoffRedactionSet) string {
	if strings.TrimSpace(scopedDiff) == "" {
		return ""
	}
	redacted := RedactHandoffTextWithSet(scopedDiff, set)
	if redacted == "" {
		return ""
	}
	return "\n## Scoped Git Diff\n```diff\n" + sanitizeMarkdownFenceBody(redacted) + "\n```\n"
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
	// Insert right before the first content section after Workspace/Session Mode
	// so the agent sees the on-demand context pointer immediately near the top.
	for _, anchor := range []string{
		"\n## Canonical Goal Anchor\n",
		"\n## Ground-Truth Execution Ledger\n",
		"\n## Latest Request & Exchange\n",
		"\n## Live Progress & Active Plan\n",
		"\n## Checkpoint Digest\n",
	} {
		if idx := strings.Index(briefMD, anchor); idx >= 0 {
			return briefMD[:idx] + "\n" + strings.TrimPrefix(toc, "\n") + briefMD[idx:]
		}
	}
	return strings.TrimRight(briefMD, "\n") + "\n" + toc
}

// collectTaskTrackerPointer detects active .task-brain or .beads trackers in
// cwd and returns a compact pointer summary without failing on missing files.
func collectTaskTrackerPointer(cwd string) string {
	return collectTaskTrackerSummary(cwd, false)
}

// collectDeepTaskTrackerSummary reads deep state from .task-brain (feature
// counts, active acceptance criteria, and the trailing 40 lines of progress.md)
// and .beads/issues.jsonl (in_progress issues plus top 5 ready issues).
func collectDeepTaskTrackerSummary(cwd string) string {
	return collectTaskTrackerSummary(cwd, true)
}

var taskBrainHomeDirFunc = os.UserHomeDir

func collectTaskTrackerSummary(cwd string, deep bool) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	var lines []string
	tbDir := filepath.Join(cwd, ".task-brain")
	hasLocalTB := false
	if info, err := os.Stat(tbDir); err == nil && info.IsDir() {
		hasLocalTB = true
		lines = append(lines, collectTaskBrainSummary(tbDir, deep)...)
	}
	beadsDir := filepath.Join(cwd, ".beads")
	hasLocalBeads := false
	if info, err := os.Stat(beadsDir); err == nil && info.IsDir() {
		hasLocalBeads = true
		lines = append(lines, collectBeadsSummary(".beads", beadsDir)...)
	} else if tbBeadsInfo, tbBeadsErr := os.Stat(filepath.Join(tbDir, ".beads")); tbBeadsErr == nil && tbBeadsInfo.IsDir() {
		hasLocalBeads = true
		lines = append(lines, collectBeadsSummary(".task-brain/.beads", filepath.Join(tbDir, ".beads"))...)
	}
	if !hasLocalTB || !hasLocalBeads {
		if centralDir, repoName, ok := resolveCentralTaskBrainProjectDir(cwd); ok {
			labelPrefix := "~/.agents/task-brain/projects/" + repoName
			if !hasLocalTB {
				lines = append(lines, collectTaskBrainSummaryWithLabel(centralDir, labelPrefix, deep)...)
			}
			if !hasLocalBeads {
				centralBeads := filepath.Join(centralDir, ".beads")
				if bInfo, bErr := os.Lstat(centralBeads); bErr == nil && bInfo.Mode()&os.ModeSymlink == 0 && bInfo.IsDir() {
					lines = append(lines, collectBeadsSummary(labelPrefix+"/.beads", centralBeads)...)
				}
			}
		}
	}
	return strings.Join(lines, "\n")
}

func resolveCentralTaskBrainProjectDir(cwd string) (dir, repoName string, ok bool) {
	home, err := taskBrainHomeDirFunc()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", "", false
	}
	projectsRoot := filepath.Clean(filepath.Join(strings.TrimSpace(home), ".agents", "task-brain", "projects"))
	rootInfo, rootErr := os.Lstat(projectsRoot)
	if rootErr != nil || !rootInfo.IsDir() {
		return "", "", false
	}
	resolvedRoot, err := filepath.EvalSymlinks(projectsRoot)
	if err != nil {
		resolvedRoot = projectsRoot
	}
	resolvedRoot = filepath.Clean(resolvedRoot)

	cleanCwd := filepath.Clean(cwd)
	candidates := []string{filepath.Base(cleanCwd)}
	if evalCwd, evalErr := filepath.EvalSymlinks(cleanCwd); evalErr == nil {
		if b := filepath.Base(filepath.Clean(evalCwd)); b != "" && b != candidates[0] {
			candidates = append(candidates, b)
		}
	}
	for _, name := range candidates {
		if !isSafeConversationIDSegment(name) {
			continue
		}
		cand := filepath.Join(projectsRoot, name)
		if filepath.Dir(cand) != projectsRoot {
			continue
		}
		info, lerr := os.Lstat(cand)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			continue
		}
		resolvedCand, evalErr := filepath.EvalSymlinks(cand)
		if evalErr != nil || !isPathWithinRoot(resolvedRoot, resolvedCand) {
			continue
		}
		return cand, name, true
	}
	return "", "", false
}

type taskBrainFeatureDoc struct {
	Features []taskBrainFeatureItem `json:"features"`
}

type taskBrainFeatureItem struct {
	ID                 string   `json:"id"`
	Title              string   `json:"title"`
	Description        string   `json:"description"`
	Status             string   `json:"status"`
	AcceptanceCriteria []string `json:"acceptance_criteria"`
	Criteria           []string `json:"criteria"`
	Steps              []string `json:"steps"`
}

func (f taskBrainFeatureItem) displayTitle() string {
	if t := strings.TrimSpace(f.Title); t != "" {
		return t
	}
	return strings.TrimSpace(f.Description)
}

func (f taskBrainFeatureItem) activeCriteria() []string {
	if len(f.AcceptanceCriteria) > 0 {
		return f.AcceptanceCriteria
	}
	if len(f.Criteria) > 0 {
		return f.Criteria
	}
	return f.Steps
}

func collectTaskBrainSummary(tbDir string, deep bool) []string {
	return collectTaskBrainSummaryWithLabel(tbDir, ".task-brain", deep)
}

func collectTaskBrainSummaryWithLabel(tbDir, labelPrefix string, deep bool) []string {
	var lines []string
	featurePath := filepath.Join(tbDir, "feature-list.json")
	raw, err := readBoundedRegularFile(featurePath, maxTaskBrainFeatureFileBytes)
	if err != nil || len(raw) == 0 {
		lines = append(lines, "- `"+labelPrefix+"/` present")
	} else {
		var doc taskBrainFeatureDoc
		if json.Unmarshal(raw, &doc) != nil {
			lines = append(lines, "- `"+labelPrefix+"/feature-list.json` present")
		} else {
			lines = append(lines, formatTaskBrainFeatureLinesWithLabel(labelPrefix, doc.Features, deep)...)
		}
	}

	progressPath := filepath.Join(tbDir, "progress.md")
	if info, statErr := os.Lstat(progressPath); statErr == nil && info.Mode()&os.ModeSymlink == 0 && !info.IsDir() {
		if deep {
			if tailLines := readTailLines(progressPath, maxTaskBrainProgressLines, maxTaskBrainProgressOutBytes); len(tailLines) > 0 {
				lines = append(lines, fmt.Sprintf("- `%s/progress.md` (tail %d lines):\n```text\n%s\n```", labelPrefix, len(tailLines), sanitizeMarkdownFenceBody(strings.Join(tailLines, "\n"))))
			} else {
				lines = append(lines, "- `"+labelPrefix+"/progress.md` available")
			}
		} else {
			lines = append(lines, "- `"+labelPrefix+"/progress.md` available")
		}
	}
	return lines
}

func formatTaskBrainFeatureLinesWithLabel(labelPrefix string, features []taskBrainFeatureItem, deep bool) []string {
	var verified, inProgress, pending, blocked int
	var active []taskBrainFeatureItem
	for _, f := range features {
		status := strings.ToLower(strings.TrimSpace(f.Status))
		switch status {
		case "verified", "done", "completed":
			verified++
		case "in_progress":
			inProgress++
			active = append(active, f)
		case "blocked":
			blocked++
			active = append(active, f)
		case "pending", "todo", "open", "":
			pending++
			active = append(active, f)
		}
	}

	header := fmt.Sprintf("- `%s/feature-list.json` (verified=%d, in_progress=%d, pending=%d", labelPrefix, verified, inProgress, pending)
	if blocked > 0 {
		header += fmt.Sprintf(", blocked=%d", blocked)
	}
	header += fmt.Sprintf(", total=%d):", len(features))
	if len(active) == 0 {
		return []string{strings.TrimSuffix(header, ":") + " — no active features"}
	}

	lines := []string{header}
	limit := 5
	if deep {
		limit = 6
	}
	shown := 0
	for _, f := range active {
		if shown >= limit {
			break
		}
		status := strings.ToLower(strings.TrimSpace(f.Status))
		if status == "" {
			status = "pending"
		}
		lines = append(lines, fmt.Sprintf("  - `%s` [%s] %s", strings.TrimSpace(f.ID), status, truncateRunes(f.displayTitle(), 140)))
		shown++
		if deep && (status == "in_progress" || (inProgress == 0 && shown == 1)) {
			criteria := f.activeCriteria()
			critCap := 5
			if status != "in_progress" {
				critCap = 3
			}
			emitted := 0
			for _, crit := range criteria {
				trimmed := strings.TrimSpace(crit)
				if trimmed == "" {
					continue
				}
				lines = append(lines, "    - AC: "+truncateRunes(trimmed, 160))
				emitted++
				if emitted >= critCap {
					break
				}
			}
		}
	}
	return lines
}

func readTailLines(path string, maxLines, maxBytes int) []string {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() || info.Size() <= 0 || info.Size() > maxTaskBrainProgressBytes {
		return nil
	}
	raw, readErr := os.ReadFile(path)
	if readErr != nil || len(raw) == 0 || isLikelyBinaryData(raw) {
		return nil
	}
	rawLines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	for len(rawLines) > 0 && strings.TrimSpace(rawLines[len(rawLines)-1]) == "" {
		rawLines = rawLines[:len(rawLines)-1]
	}
	if len(rawLines) == 0 {
		return nil
	}
	if maxLines > 0 && len(rawLines) > maxLines {
		rawLines = rawLines[len(rawLines)-maxLines:]
	}
	if maxBytes > 0 {
		var kept []string
		used := 0
		for i := len(rawLines) - 1; i >= 0; i-- {
			line := rawLines[i]
			cost := len(line) + 1
			if used+cost > maxBytes && len(kept) > 0 {
				break
			}
			kept = append(kept, line)
			used += cost
		}
		for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
			kept[i], kept[j] = kept[j], kept[i]
		}
		rawLines = kept
	}
	return rawLines
}

func collectBeadsSummary(label, beadsDir string) []string {
	issuesPath := filepath.Join(beadsDir, "issues.jsonl")
	f, err := os.Open(issuesPath)
	if err != nil {
		return []string{"- `" + label + "/` present"}
	}
	defer func() { _ = f.Close() }()
	var inProgress []string
	var ready []string
	var openFallback []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)
	for scanner.Scan() {
		var item struct {
			ID           string   `json:"id"`
			Title        string   `json:"title"`
			Status       string   `json:"status"`
			BlockedBy    []string `json:"blocked_by"`
			Dependencies []any    `json:"dependencies"`
		}
		if json.Unmarshal(scanner.Bytes(), &item) != nil {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(item.Status))
		entry := fmt.Sprintf("  - `%s` [%s] %s", strings.TrimSpace(item.ID), status, truncateRunes(strings.TrimSpace(item.Title), 140))
		switch status {
		case "in_progress":
			if len(inProgress) < 8 {
				inProgress = append(inProgress, entry)
			}
		case "ready":
			if len(ready) < 5 {
				ready = append(ready, entry)
			}
		case "open":
			if len(item.BlockedBy) == 0 && len(item.Dependencies) == 0 && len(openFallback) < 5 {
				openFallback = append(openFallback, fmt.Sprintf("  - `%s` [ready] %s", strings.TrimSpace(item.ID), truncateRunes(strings.TrimSpace(item.Title), 140)))
			}
		}
	}
	if len(ready) < 5 && len(openFallback) > 0 {
		need := 5 - len(ready)
		if need > len(openFallback) {
			need = len(openFallback)
		}
		ready = append(ready, openFallback[:need]...)
	}
	if len(inProgress) == 0 && len(ready) == 0 {
		return []string{"- `" + label + "/` present"}
	}
	out := make([]string, 0, 1+len(inProgress)+len(ready))
	out = append(out, "- `"+label+"/`:")
	out = append(out, inProgress...)
	out = append(out, ready...)
	return out
}
