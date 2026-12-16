package hud

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	hudANSICSIRE = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	hudANSIOSCRE = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
)

func sanitizeSpanText(s string) string {
	if s == "" {
		return ""
	}
	hasSpecial := false
	for i := 0; i < len(s); i++ {
		if b := s[i]; b < 0x20 || b >= 0x7f {
			hasSpecial = true
			break
		}
	}
	if !hasSpecial {
		return s
	}
	out := hudANSIOSCRE.ReplaceAllString(s, "")
	out = hudANSICSIRE.ReplaceAllString(out, "")
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return -1
		}
		if r == '\u200e' || r == '\u200f' || r == '\u061c' || (r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069') {
			return -1
		}
		return r
	}, out)
}

// ── Bucket / Color / Workspace Helpers ─────────────────────────────────────

var (
	gem5hKeys = []string{"gemini-5h", "gemini_5h"}
	gem7dKeys = []string{"gemini-weekly", "gemini_weekly"}
	p3_5hKeys = []string{"3p-5h", "3p_5h", "third_party-5h", "third_party_5h", "claude-5h"}
	p3_7dKeys = []string{"3p-weekly", "3p_weekly", "third_party-weekly", "third_party_weekly", "claude-weekly"}
)

func bucketCandidateKeys(family, window string) []string {
	switch family {
	case "gemini":
		if window == "5h" {
			return gem5hKeys
		}
		if window == "weekly" {
			return gem7dKeys
		}
	case "3p":
		if window == "5h" {
			return p3_5hKeys
		}
		if window == "weekly" {
			return p3_7dKeys
		}
	}
	return []string{family + "-" + window, family + "_" + window}
}

func lookupBucket(quota map[string]QuotaBucket, family, window string) (QuotaBucket, bool) {
	if len(quota) == 0 {
		return QuotaBucket{}, false
	}
	for _, key := range bucketCandidateKeys(family, window) {
		if b, ok := quota[key]; ok {
			if b.Disabled || b.RemainingFraction == nil {
				return QuotaBucket{}, false
			}
			return b, true
		}
	}
	for k, b := range quota {
		lk := strings.ToLower(k)
		if (strings.Contains(lk, family) || (family == "3p" && strings.Contains(lk, "claude"))) &&
			(strings.Contains(lk, window) || (window == "weekly" && strings.Contains(lk, "7d"))) {
			if b.Disabled || b.RemainingFraction == nil {
				return QuotaBucket{}, false
			}
			return b, true
		}
	}
	return QuotaBucket{}, false
}

func poolMinRemainingPct(b5h QuotaBucket, has5h bool, b7d QuotaBucket, has7d bool) (float64, bool) {
	if !has5h && !has7d {
		return 0, false
	}
	if has5h && !has7d {
		return bucketRemainingPct(b5h), true
	}
	if !has5h && has7d {
		return bucketRemainingPct(b7d), true
	}
	p5 := bucketRemainingPct(b5h)
	p7 := bucketRemainingPct(b7d)
	if p5 <= p7 {
		return p5, true
	}
	return p7, true
}

func bucketRemainingPct(b QuotaBucket) float64 {
	if b.RemainingFraction == nil {
		return 0
	}
	return clamp(*b.RemainingFraction*100.0, 0, 100)
}

func bucketResetSeconds(b QuotaBucket, now time.Time) (int64, bool) {
	if b.ResetTime != nil && strings.TrimSpace(*b.ResetTime) != "" {
		if ts, ok := parseTimestamp(*b.ResetTime); ok {
			sec := int64(ts.Sub(now).Seconds())
			if sec < 0 {
				sec = 0
			}
			return sec, true
		}
	}
	if b.ResetInSeconds != nil {
		return *b.ResetInSeconds, true
	}
	return 0, false
}

func quotaColorRGB(remPct float64, b QuotaBucket, windowSec int64, now time.Time, th theme) (rgb, bool) {
	paceWarn := false
	if remSec, ok := bucketResetSeconds(b, now); ok && windowSec > 0 && remSec > 0 && remSec <= windowSec {
		elapsedPct := (1.0 - float64(remSec)/float64(windowSec)) * 100.0
		usedPct := 100.0 - remPct
		if usedPct-elapsedPct >= 15.0 {
			paceWarn = true
		}
	}
	if remPct <= 20.0 {
		return th.p.Red, paceWarn
	}
	if remPct <= 45.0 {
		return th.p.Amber, paceWarn
	}
	if paceWarn {
		return th.p.Amber, true
	}
	return th.p.Green, false
}

func ctxColorRGB(pct float64, th theme) rgb {
	if pct >= 80.0 {
		return th.p.Red
	}
	if pct >= 55.0 {
		return th.p.Amber
	}
	return th.p.Blue
}

func renderPie(pct float64) string {
	switch {
	case pct >= 88:
		return "●"
	case pct >= 63:
		return "◕"
	case pct >= 38:
		return "◑"
	case pct >= 13:
		return "◔"
	default:
		return "○"
	}
}

func workspaceLabel(data *StatusLineData, level int, getenv func(string) string) string {
	curDir := ""
	projDir := ""
	if data.Workspace != nil {
		curDir = strings.TrimSpace(data.Workspace.CurrentDir)
		projDir = strings.TrimSpace(data.Workspace.ProjectDir)
	}
	if curDir == "" {
		curDir = strings.TrimSpace(data.CWD)
	}
	if curDir == "" && projDir == "" {
		return ""
	}
	home := ""
	if getenv != nil {
		home = strings.TrimSpace(getenv("HOME"))
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" && curDir != "" && filepath.Clean(curDir) == filepath.Clean(home) {
		return "~"
	}

	baseProj := filepath.Base(filepath.Clean(firstNonEmpty(projDir, curDir)))
	if baseProj == "." || baseProj == "/" {
		baseProj = ""
	}
	if level >= 4 && projDir != "" && curDir != "" && filepath.Clean(curDir) != filepath.Clean(projDir) {
		if rel, err := filepath.Rel(filepath.Clean(projDir), filepath.Clean(curDir)); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			candidate := baseProj + "/" + filepath.ToSlash(rel)
			if DisplayWidth(candidate) <= 24 {
				return candidate
			}
		}
		return clip(baseProj, 24)
	}
	maxLen := 18
	if level >= 4 {
		maxLen = 24
	}
	return clip(baseProj, maxLen)
}

func countActiveSubagents(subs []SubagentInfo) int {
	n := 0
	for _, s := range subs {
		st := strings.ToLower(strings.TrimSpace(s.Status))
		switch st {
		case "done", "completed", "killed", "cancelled", "canceled", "failed", "error":
			continue
		default:
			n++
		}
	}
	return n
}

func spansWidth(g group) int {
	w := 0
	for _, sp := range g {
		if sp.raw != "" {
			continue
		}
		w += DisplayWidth(sanitizeSpanText(sp.text))
	}
	return w
}

func groupsWidth(groups []group) int {
	w := 0
	for i, g := range groups {
		if i > 0 {
			w += 2
		}
		w += spansWidth(g)
	}
	return w
}

func renderSpansInto(b *strings.Builder, g group, th theme) int {
	plainW := 0
	rst := th.reset()
	for _, sp := range g {
		if sp.raw != "" {
			b.WriteString(sp.raw)
			continue
		}
		clean := sanitizeSpanText(sp.text)
		plainW += DisplayWidth(clean)
		if sp.style != "" && th.enabled {
			b.WriteString(sp.style)
			b.WriteString(clean)
			b.WriteString(rst)
		} else {
			b.WriteString(clean)
		}
	}
	return plainW
}

func renderSpans(g group, th theme) (int, string) {
	var b strings.Builder
	b.Grow(64)
	w := renderSpansInto(&b, g, th)
	return w, b.String()
}

func renderGroupsInto(b *strings.Builder, groups []group, th theme) int {
	plainWidth := 0
	for i, g := range groups {
		if i > 0 {
			b.WriteString("  ")
			plainWidth += 2
		}
		plainWidth += renderSpansInto(b, g, th)
	}
	return plainWidth
}
