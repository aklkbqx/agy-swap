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

	"github.com/aklkbqx/agy-swap/v3/internal/store"
)

var (
	redactionPatterns = []struct {
		re          *regexp.Regexp
		replacement string
	}{
		{regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`), "[redacted-private-key]"},
		{regexp.MustCompile(`\bya29\.[A-Za-z0-9._\-]{12,}`), "[redacted-secret]"},
		{regexp.MustCompile(`((?:^|[\s"'` + "`" + `:=(\[,{]))(1//[A-Za-z0-9._\-]{12,})`), "${1}[redacted-secret]"},
		{regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{20,}\b`), "[redacted-secret]"},
		{regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\b`), "[redacted-secret]"},
		{regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})\b`), "[redacted-secret]"},
		{regexp.MustCompile(`((?:^|[\s"'` + "`" + `:=(\[,{]))(sk-(?:ant-|proj-)?[A-Za-z0-9_\-]{16,})\b`), "${1}[redacted-secret]"},
		{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), "[redacted-secret]"},
		{regexp.MustCompile(`(?i)((?:authorization|proxy-authorization)\s*[:=]\s*["']?(?:Bearer|Basic)\s+)([A-Za-z0-9._\-+/=]{8,})`), "${1}[redacted-secret]"},
		{regexp.MustCompile(`go-keyring-base64:[A-Za-z0-9+/=_\-]{8,}`), "[redacted-secret]"},
		{regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`), "[redacted-email]"},
	}
	handoffSlugSanitizer = regexp.MustCompile(`[^a-z0-9]+`)
)

// RedactHandoffText scrubs credentials, tokens, private keys, JWTs, and emails
// before any handoff brief is persisted or passed across accounts/providers.
func RedactHandoffText(text string) string {
	out := text
	for _, pat := range redactionPatterns {
		out = pat.re.ReplaceAllString(out, pat.replacement)
	}
	return out
}

// HandoffEngine discovers existing redacted handoff briefs & chains and writes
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
			CWD:        doc.CWD,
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
	slug := slugFromCWD(cwd)
	fileName := fmt.Sprintf("handoff-%s-%d.md", slug, now.UnixNano())
	fullPath := filepath.Join(handoffDir, fileName)

	var b strings.Builder
	b.WriteString("# Session Handoff (task-brain.handoff.v5)\n\n")
	fmt.Fprintf(&b, "- **Workspace:** `%s`\n", RedactHandoffText(cwd))
	fmt.Fprintf(&b, "- **From Provider:** `%s`\n", RedactHandoffText(sourceProvider))
	fmt.Fprintf(&b, "- **To Provider:** `%s`\n", RedactHandoffText(targetProvider))
	fmt.Fprintf(&b, "- **Generated At:** `%s`\n\n", now.Format(time.RFC3339))

	b.WriteString("## Goal\n\n")
	if strings.TrimSpace(goal) != "" {
		b.WriteString(RedactHandoffText(strings.TrimSpace(goal)))
		b.WriteString("\n\n")
	} else {
		b.WriteString("Continue the active engineering task in this workspace from current git and task-brain state without repeating completed work.\n\n")
	}

	if tail := strings.TrimSpace(terminalTail); tail != "" {
		tail = truncateTailUTF8(tail, 4096)
		b.WriteString("## Recent Terminal Context (Redacted)\n\n```text\n")
		b.WriteString(RedactHandoffText(tail))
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
