package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aklkbqx/agy-swap/v3/internal/redact"
	"github.com/aklkbqx/agy-swap/v3/internal/store"
)

var (
	handoffSlugSanitizer  = regexp.MustCompile(`[^a-z0-9]+`)
	briefTildeFenceLineRE = regexp.MustCompile(`(?m)^([ \t]*)~~~`)
)

// briefTailMaxBytes caps the terminal context copied into a brief.
const briefTailMaxBytes = 4096

// RedactHandoffText scrubs credentials, tokens, private keys, JWTs, and emails
// before any handoff brief is persisted or passed across accounts/providers.
func RedactHandoffText(text string) string {
	return redact.ScrubText(text)
}

// sanitizeBriefControls strips ANSI CSI/OSC sequences, Bidi/zero-width overrides,
// CR, and ASCII/C1 control characters except tab/newline from terminal captures.
func sanitizeBriefControls(s string) string {
	return redact.StripControlSequences(s)
}

// redactBriefText strips terminal control sequences before looking for
// secrets, because a color code inside a token would hide it from the patterns.
func redactBriefText(s string) string {
	return redact.ScrubText(s)
}

func sanitizeBriefInline(s string) string {
	out := sanitizeBriefControls(s)
	out = strings.NewReplacer("\n", " ", "\t", " ", "`", "'").Replace(out)
	return strings.TrimSpace(out)
}

func sanitizeBriefFenceBody(s string) string {
	out := sanitizeBriefControls(s)
	out = strings.ReplaceAll(out, "```", "'''")
	return briefTildeFenceLineRE.ReplaceAllString(out, "${1}~-~")
}

// allowedHandoffRoots returns canonical directory roots permitted for pre-built handoff files.
func (h *HandoffEngine) allowedHandoffRoots() []string {
	var roots []string
	if strings.TrimSpace(h.agyConfigDir) != "" {
		roots = append(roots, filepath.Join(h.agyConfigDir, "handoffs"))
	}
	if strings.TrimSpace(h.homeDir) != "" {
		roots = append(roots,
			filepath.Join(h.homeDir, ".gemini", "handoffs"),
			filepath.Join(h.homeDir, ".claude", "claude-swap", "handoffs"),
			filepath.Join(h.homeDir, ".local", "state", "task-brain", "compact-anchors"),
		)
	}
	return roots
}

// ValidateHandoffFile ensures an external handoff_file path is a regular non-symlink
// file contained within one of the trusted handoff roots without control bytes.
func (h *HandoffEngine) ValidateHandoffFile(candidate string) (string, error) {
	path := strings.TrimSpace(candidate)
	if path == "" {
		return "", nil
	}
	for i := 0; i < len(path); i++ {
		if path[i] < 0x20 || path[i] == 0x7f {
			return "", fmt.Errorf("invalid handoff_file: control character disallowed")
		}
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("invalid handoff_file: absolute path required")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("invalid handoff_file: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", fmt.Errorf("invalid handoff_file: must be a regular non-symlink file")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("invalid handoff_file: %w", err)
	}
	for _, root := range h.allowedHandoffRoots() {
		resolvedRoot, rErr := filepath.EvalSymlinks(root)
		if rErr != nil {
			resolvedRoot = filepath.Clean(root)
		}
		rel, relErr := filepath.Rel(resolvedRoot, resolved)
		if relErr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("invalid handoff_file: outside trusted handoff directories")
}

// canonical `task-brain.handoff.v5`-compatible briefs for cross-provider swaps.
type HandoffEngine struct {
	homeDir      string
	agyConfigDir string
	now          func() time.Time
}

func NewHandoffEngine(homeDir, agyConfigDir string) *HandoffEngine {
	if agyConfigDir == "" && homeDir != "" {
		agyConfigDir = filepath.Join(homeDir, ".gemini", "agy-swap")
	}
	return &HandoffEngine{
		homeDir:      homeDir,
		agyConfigDir: agyConfigDir,
		now:          time.Now,
	}
}

func slugFromCWD(cwd string) string {
	base := strings.ToLower(strings.TrimSpace(filepath.Base(filepath.Clean(cwd))))
	slug := strings.Trim(handoffSlugSanitizer.ReplaceAllString(base, "-"), "-")
	if slug == "" {
		return "workspace"
	}
	return slug
}

// ListHandoffs scans agy-swap handoffs, claude-swap handoffs, and task-brain
// compact-anchors (non-secret metadata only), newest first.
func (h *HandoffEngine) ListHandoffs(limit int) []HandoffSummary {
	if limit <= 0 {
		limit = 20
	}
	dirs := []struct {
		dir    string
		source string
		ext    string
	}{
		{filepath.Join(h.agyConfigDir, "handoffs"), "agy-swap", ".md"},
		{filepath.Join(h.homeDir, ".claude", "claude-swap", "handoffs"), "claude-swap", ".md"},
		{filepath.Join(h.homeDir, ".local", "state", "task-brain", "compact-anchors"), "task-brain", ".json"},
	}

	var items []HandoffSummary
	for _, src := range dirs {
		entries, err := os.ReadDir(src.dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), src.ext) || strings.HasSuffix(ent.Name(), "-context.md") {
				continue
			}
			info, infoErr := ent.Info()
			if infoErr != nil {
				continue
			}
			fullPath := filepath.Join(src.dir, ent.Name())
			summary := HandoffSummary{
				ID:        strings.TrimSuffix(ent.Name(), src.ext),
				Source:    src.source,
				FileName:  ent.Name(),
				Path:      fullPath,
				RepoSlug:  extractSlugFromFilename(ent.Name()),
				SizeBytes: info.Size(),
				UpdatedAt: info.ModTime().UTC().Format(time.RFC3339),
			}
			items = append(items, summary)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].UpdatedAt > items[j].UpdatedAt
	})
	if len(items) > limit {
		items = items[:limit]
	}
	return items
}

// ListChains returns active and recent persisted HandoffChain ledgers.
func (h *HandoffEngine) ListChains(limit int) []HandoffChainSummary {
	if limit <= 0 {
		limit = 20
	}
	dir := filepath.Join(h.agyConfigDir, "handoffs", "chains")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []HandoffChainSummary{}
	}
	out := make([]HandoffChainSummary, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			continue
		}
		var doc struct {
			ChainID    string `json:"chain_id"`
			Status     string `json:"status"`
			Generation int    `json:"generation"`
			CWD        string `json:"cwd"`
			UpdatedAt  string `json:"updated_at"`
		}
		if json.Unmarshal(raw, &doc) != nil || doc.ChainID == "" {
			continue
		}
		out = append(out, HandoffChainSummary{
			ChainID:    doc.ChainID,
			Status:     doc.Status,
			Generation: doc.Generation,
			CWD:        redactBriefText(doc.CWD),
			UpdatedAt:  doc.UpdatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// WriteBrief creates a redacted 0600 handoff brief compatible with both
// agy-swap handoff naming (`handoff-<slug>-<ts>.md`) and task-brain's
// `bd_resume.py` SessionStart `[Compact Anchor]` detector.
func (h *HandoffEngine) WriteBrief(cwd, sourceProvider, targetProvider, goal, terminalTail string) (string, error) {
	handoffDir := filepath.Join(h.agyConfigDir, "handoffs")
	if err := store.EnsurePrivateDir(handoffDir); err != nil {
		return "", err
	}
	now := h.now().UTC()
	slug := slugFromCWD(redactBriefText(cwd))
	fileName := fmt.Sprintf("handoff-%s-%d.md", slug, now.UnixNano())
	fullPath := filepath.Join(handoffDir, fileName)

	var b strings.Builder
	b.WriteString("# Session Handoff (task-brain.handoff.v5)\n\n")
	fmt.Fprintf(&b, "- **Workspace:** `%s`\n", sanitizeBriefInline(redactBriefText(cwd)))
	fmt.Fprintf(&b, "- **From Provider:** `%s`\n", sanitizeBriefInline(redactBriefText(sourceProvider)))
	fmt.Fprintf(&b, "- **To Provider:** `%s`\n", sanitizeBriefInline(redactBriefText(targetProvider)))
	fmt.Fprintf(&b, "- **Generated At:** `%s`\n\n", now.Format(time.RFC3339))

	b.WriteString("## Goal\n\n")
	if strings.TrimSpace(goal) != "" {
		b.WriteString(sanitizeBriefFenceBody(redactBriefText(strings.TrimSpace(goal))))
		b.WriteString("\n\n")
	} else {
		b.WriteString("Continue the active engineering task in this workspace from current git and task-brain state without repeating completed work.\n\n")
	}

	if tail := strings.TrimSpace(terminalTail); tail != "" {
		// Redact the whole capture before cutting it. A token cut in half no
		// longer matches its pattern, and the visible half would be kept.
		tail = sanitizeBriefFenceBody(redactBriefText(tail))
		tail = truncateTailUTF8(tail, briefTailMaxBytes)
		b.WriteString("## Recent Terminal Context (Redacted)\n\n```text\n")
		b.WriteString(tail)
		b.WriteString("\n```\n\n")
	}

	b.WriteString("## Next Steps\n\n")
	b.WriteString("1. Inspect `git status --short` and recent modified files in the workspace.\n")
	b.WriteString("2. Resume the active task cleanly from where the previous provider stopped.\n")

	rendered := RedactHandoffText(b.String())
	if err := store.AtomicWrite(fullPath, []byte(rendered), 0o600); err != nil {
		return "", err
	}
	return fullPath, nil
}

func extractSlugFromFilename(name string) string {
	trimmed := strings.TrimSuffix(strings.TrimSuffix(name, ".md"), ".json")
	trimmed = strings.TrimPrefix(trimmed, "handoff-")
	parts := strings.Split(trimmed, "-")
	if len(parts) >= 2 {
		// Strip trailing numeric timestamp segment when present.
		last := parts[len(parts)-1]
		allDigits := len(last) >= 8
		for i := 0; i < len(last); i++ {
			if last[i] < '0' || last[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return strings.Join(parts[:len(parts)-1], "-")
		}
	}
	return trimmed
}

func truncateTailUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}
