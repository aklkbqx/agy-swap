package app

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const maxGitCommandOutputBytes = 2 << 20 // 2 MiB hard stdout cap per git call

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.max <= 0 {
		return len(p), nil
	}
	rem := l.max - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

func runGitBounded(ctx context.Context, gitBin, dir string, maxBytes int, args ...string) (string, error) {
	fullArgs := make([]string, 0, len(args)+5)
	fullArgs = append(fullArgs, "-c", "core.fsmonitor=false", "--no-optional-locks", "-C", dir)
	fullArgs = append(fullArgs, args...)
	cmd := exec.CommandContext(ctx, gitBin, fullArgs...)
	out := limitedBuffer{max: maxBytes}
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return out.buf.String(), nil
}

func isCheckpointTopHeading(trimmed string) bool {
	return strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "## ")
}

type checkpointSection struct {
	heading  string
	body     []string
	priority int // 1=low (trim first), 2=medium, 3=high (protected tail/core)
}

func compactCheckpointDigest(raw string) string {
	return compactCheckpointDigestToBudget(raw, 0)
}

func compactCheckpointDigestToBudget(raw string, maxBytes int) string {
	raw = stripCheckpointNoteToSelf(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	sections, hasHeading := parseCheckpointSections(strings.Split(strings.TrimSpace(raw), "\n"))
	if !hasHeading {
		trimmed := strings.TrimSpace(raw)
		if maxBytes > 0 && len(trimmed) > maxBytes {
			return truncateUTF8(trimmed, maxBytes)
		}
		return trimmed
	}
	kept := make([]checkpointSection, 0, len(sections))
	for _, sec := range sections {
		if !shouldKeepCheckpointSection(sec.heading) {
			continue
		}
		bodyStr := strings.TrimSpace(strings.Join(sec.body, "\n"))
		if bodyStr == "" {
			continue
		}
		kept = append(kept, checkpointSection{
			heading:  sec.heading,
			body:     []string{bodyStr},
			priority: checkpointSectionPriority(sec.heading),
		})
	}
	if len(kept) == 0 {
		trimmed := strings.TrimSpace(raw)
		if maxBytes > 0 && len(trimmed) > maxBytes {
			return truncateUTF8(trimmed, maxBytes)
		}
		return trimmed
	}
	return fitCheckpointSectionsToBudget(kept, maxBytes)
}

func stripCheckpointNoteToSelf(raw string) string {
	if raw == "" {
		return ""
	}
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines))
	skippingNote := false
	inFence := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
		}
		if !inFence && isCheckpointTopHeading(trimmed) {
			skippingNote = false
		}
		if !inFence && strings.HasPrefix(trimmed, "Note to self:") {
			skippingNote = true
			continue
		}
		if !skippingNote {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func checkpointSectionPriority(heading string) int {
	lower := strings.ToLower(heading)
	for _, low := range []string{"code map", "files already read"} {
		if strings.Contains(lower, low) {
			return 1
		}
	}
	for _, high := range []string{
		"next steps",
		"active context",
		"commitments",
		"constraints",
		"user requests",
		"task overview",
		"errors & fixes",
		"errors and fixes",
		"root cause",
		"decisions",
	} {
		if strings.Contains(lower, high) {
			return 3
		}
	}
	return 2
}

func renderCheckpointSectionSlice(sections []checkpointSection) string {
	parts := make([]string, 0, len(sections))
	for _, sec := range sections {
		body := ""
		if len(sec.body) > 0 {
			body = strings.TrimSpace(sec.body[0])
		}
		if body == "" {
			continue
		}
		parts = append(parts, sec.heading+"\n"+body)
	}
	return strings.Join(parts, "\n\n")
}

func fitCheckpointSectionsToBudget(sections []checkpointSection, maxBytes int) string {
	rendered := renderCheckpointSectionSlice(sections)
	if maxBytes <= 0 || len(rendered) <= maxBytes {
		return rendered
	}
	work := make([]checkpointSection, len(sections))
	for i, s := range sections {
		work[i] = checkpointSection{
			heading:  s.heading,
			body:     []string{s.body[0]},
			priority: s.priority,
		}
	}
	// Shrink lowest-priority sections first (Code Map / Files Already Read),
	// then medium-priority sections, and only touch high-priority tail/core
	// sections as a last resort so Next Steps / Active Context / Commitments
	// are never chopped off from the tail.
	for _, targetPrio := range []int{1, 2, 3} {
		rendered = renderCheckpointSectionSlice(work)
		if len(rendered) <= maxBytes {
			return rendered
		}
		shrinkPriorityTier(work, targetPrio, len(rendered)-maxBytes)
	}
	rendered = renderCheckpointSectionSlice(work)
	if len(rendered) > maxBytes {
		return truncateUTF8(rendered, maxBytes)
	}
	return rendered
}

func shrinkPriorityTier(work []checkpointSection, prio, excess int) {
	const note = "\n[...truncated; see context bundle]"
	minKeep := 0
	if prio == 3 {
		minKeep = 120
	}
	for excess > 0 {
		totalTrim := 0
		var idxs []int
		for i := range work {
			if work[i].priority != prio || len(work[i].body) == 0 {
				continue
			}
			bodyLen := len(work[i].body[0])
			if bodyLen > minKeep {
				totalTrim += bodyLen - minKeep
				idxs = append(idxs, i)
			}
		}
		if len(idxs) == 0 || totalTrim == 0 {
			return
		}
		reduced := 0
		for _, i := range idxs {
			body := work[i].body[0]
			avail := len(body) - minKeep
			if avail <= 0 {
				continue
			}
			cut := (excess * avail) / totalTrim
			if cut == 0 {
				cut = min(avail, excess)
			}
			newLen := len(body) - cut
			if prio == 1 && newLen < 96 {
				work[i].body[0] = ""
				reduced += len(body) + len(work[i].heading) + 3
				continue
			}
			if newLen <= len(note)+16 {
				if prio < 3 {
					work[i].body[0] = ""
					reduced += len(body) + len(work[i].heading) + 3
				} else {
					work[i].body[0] = truncateUTF8(body, max(minKeep, 48))
					reduced += len(body) - len(work[i].body[0])
				}
				continue
			}
			trimmed := truncateUTF8(body, newLen-len(note)) + note
			if len(trimmed) >= len(body) {
				trimmed = truncateUTF8(body, max(newLen, 0))
			}
			reduced += len(body) - len(trimmed)
			work[i].body[0] = trimmed
		}
		if reduced <= 0 {
			return
		}
		excess -= reduced
	}
}

func parseCheckpointSections(lines []string) ([]checkpointSection, bool) {
	var sections []checkpointSection
	var cur *checkpointSection
	inFence := false
	hasHeading := false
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
			hasHeading = true
			sections = append(sections, checkpointSection{heading: trimmed})
			cur = &sections[len(sections)-1]
			continue
		}
		if cur != nil {
			cur.body = append(cur.body, line)
		}
	}
	return sections, hasHeading
}

// shouldKeepCheckpointSection uses a blocklist so Code Map, Files Already Read,
// and custom headings (Architecture, Decisions, Root Cause, Verification, etc.)
// are preserved while boilerplate compaction headers and log dumps are dropped.
func shouldKeepCheckpointSection(heading string) bool {
	lower := strings.ToLower(heading)
	for _, drop := range []string{"resuming from a compaction", "subagents", "conversation logs"} {
		if strings.Contains(lower, drop) {
			return false
		}
	}
	return true
}

type compactGitState struct {
	branch     string
	body       string
	scopedDiff string
}

func collectCompactGitStateForFiles(cwd string, editedFiles []string) compactGitState {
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
		out, cmdErr := runGitBounded(ctx, gitBin, cwd, maxGitCommandOutputBytes, args...)
		if cmdErr != nil {
			return ""
		}
		return strings.TrimSpace(out)
	}

	branch := runGit("branch", "--show-current")
	recentLog := runGit("log", "-n", "3", "--oneline", "--no-ext-diff", "--no-textconv")
	stagedStat := runGit("diff", "--cached", "--stat", "--no-ext-diff", "--no-textconv")
	diffStat := runGit("diff", "--stat", "--no-ext-diff", "--no-textconv")
	statusShort := runGit("status", "--short")

	var parts []string
	if recentLog != "" {
		parts = append(parts, "Recent commits (`git log -n 3 --oneline`):\n```text\n"+sanitizeMarkdownFenceBody(recentLog)+"\n```")
	}
	if stagedStat != "" {
		parts = append(parts, formatCappedGitBlock("Staged diff stat (`git diff --cached --stat`):", stagedStat, 20, true))
	}
	if diffStat != "" {
		parts = append(parts, formatCappedGitBlock("Diff stat:", diffStat, 20, true))
	}
	if statusShort != "" {
		parts = append(parts, formatCappedGitBlock("Status (`git status --short`):", statusShort, 20, false))
	}

	var scopedDiff string
	if safePaths := filterRepoRelativeGitPaths(cwd, editedFiles); len(safePaths) > 0 {
		diffArgs := append([]string{"diff", "--no-ext-diff", "--no-textconv", "-U2", "--"}, safePaths...)
		if rawDiff := runGit(diffArgs...); rawDiff != "" {
			scopedDiff = truncateUTF8(rawDiff, maxHandoffContextDiffBytes)
			preview := truncateUTF8(rawDiff, maxHandoffDiffBytes)
			parts = append(parts, "Scoped diff (`git diff -U2 -- <edited-files>`):\n```diff\n"+sanitizeMarkdownFenceBody(preview)+"\n```")
		}
	}
	return compactGitState{branch: branch, body: strings.Join(parts, "\n\n"), scopedDiff: scopedDiff}
}

func formatCappedGitBlock(title, content string, maxLines int, keepLastSummary bool) string {
	lines := strings.Split(sanitizeMarkdownFenceBody(content), "\n")
	if len(lines) > maxLines {
		if keepLastSummary {
			summary := lines[len(lines)-1]
			lines = append(lines[:maxLines-2], fmt.Sprintf("... (%d more files)", len(lines)-(maxLines-1)), summary)
		} else {
			lines = append(lines[:maxLines], fmt.Sprintf("... (%d more)", len(lines)-maxLines))
		}
	}
	return title + "\n```text\n" + strings.Join(lines, "\n") + "\n```"
}

func filterRepoRelativeGitPaths(cwd string, editedFiles []string) []string {
	if len(editedFiles) == 0 {
		return nil
	}
	cleanCwd := filepath.Clean(cwd)
	seen := map[string]bool{}
	var out []string
	for _, p := range editedFiles {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if filepath.IsAbs(p) {
			rel, err := filepath.Rel(cleanCwd, filepath.Clean(p))
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			p = filepath.ToSlash(rel)
		} else {
			p = filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
		}
		if p == "." || p == ".." || strings.HasPrefix(p, "-") || strings.HasPrefix(p, "../") {
			continue
		}
		if isDeniedWorktreePath(p) {
			continue
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}
