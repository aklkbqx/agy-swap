package app

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type runCardTone uint8

const (
	runToneInfo runCardTone = iota
	runToneSuccess
	runToneWarn
	runToneError
	runToneAccent
)

type runCardSpec struct {
	Title    string
	RightTag string
	Tone     runCardTone
	Rows     []string
	Footer   []keyHint
	Width    int
	Lang     string
}

type waitCardMeta struct {
	AccountEmail string
	AccountTier  string
	ResumeAt     time.Time
	Reason       string
}

func resolveRunTUISize(w io.Writer) (int, int) {
	if f, ok := w.(*os.File); ok && writerTerminal(f) {
		if cols, rows, err := termGetSize(f); err == nil && cols > 0 {
			return cols, rows
		}
	}
	if writerTerminal(os.Stderr) {
		if cols, rows, err := termGetSize(os.Stderr); err == nil && cols > 0 {
			return cols, rows
		}
	}
	return 0, 0
}

func resolveRunTUIWidthForCols(cols int) int {
	if cols <= 0 {
		return 80
	}
	if cols <= 2 {
		return cols
	}
	return minInt(96, cols-2)
}

func resolveRunTUIWidth(w io.Writer) int {
	cols, _ := resolveRunTUISize(w)
	return resolveRunTUIWidthForCols(cols)
}

func runCardRailGlyph(p palette) string {
	if p.Reset != "" {
		return "┃"
	}
	return "|"
}

func runToneColor(p palette, tone runCardTone) string {
	switch tone {
	case runToneSuccess:
		return p.Green
	case runToneWarn:
		return p.Yellow
	case runToneError:
		return p.Red
	case runToneAccent:
		return p.Orange
	default:
		return firstString(p.Blue, p.Cyan)
	}
}

func runToneGlyph(tone runCardTone) string {
	switch tone {
	case runToneSuccess:
		return "✓"
	case runToneWarn:
		return "⚠"
	case runToneError:
		return "✕"
	default:
		return "›"
	}
}

func paintSurfaceRow(p palette, bg, accentFg, rail, content string, width int) string {
	width = maxInt(6, width)
	innerW := maxInt(1, width-3)
	fitted := fitVisible(content, innerW, p)
	if bg == "" {
		return rail + " " + strings.TrimRight(fitted, " ")
	}
	body := strings.ReplaceAll(fitted, "\x1b[49m", bg)
	body = strings.ReplaceAll(body, p.Reset, p.Reset+bg)
	return bg + accentFg + p.Bold + rail + p.Reset + bg + " " + body + " " + p.Reset
}

func renderRunCard(p palette, spec runCardSpec, ascii bool) []string {
	width := spec.Width
	if width <= 0 {
		width = 80
	}
	width = maxInt(6, width)
	innerW := maxInt(1, width-3)
	accent := runToneColor(p, spec.Tone)
	rail := runCardRailGlyph(p)

	title := cleanText(spec.Title)
	rightTag := cleanText(spec.RightTag)
	var header string
	if p.Reset == "" {
		left := "agy/swap"
		if title != "" {
			left += " · " + title
		}
		right := ""
		if rightTag != "" {
			right = rightTag
		}
		header = renderRunCardHeaderContent(p, left, right, innerW)
	} else {
		left := tuiWordmark(p)
		if title != "" {
			left += p.muted() + " · " + p.Reset + p.Bold + p.White + title + p.Reset
		}
		right := ""
		if rightTag != "" {
			right = accent + p.Bold + rightTag + p.Reset
		}
		header = renderRunCardHeaderContent(p, left, right, innerW)
	}

	lines := make([]string, 0, len(spec.Rows)+2)
	lines = append(lines, paintSurfaceRow(p, p.BarBg, accent, rail, header, width))
	for _, row := range spec.Rows {
		lines = append(lines, paintSurfaceRow(p, p.PanelBg, accent, rail, row, width))
	}
	if len(spec.Footer) > 0 {
		footerBg := firstString(p.StatBg, p.BarBg)
		footerContent := fitKeycapsPalette(p, spec.Footer, innerW)
		lines = append(lines, paintSurfaceRow(p, footerBg, accent, rail, footerContent, width))
	}
	if ascii {
		return asciiLines(lines)
	}
	return lines
}

func renderRunCardHeaderContent(p palette, left, right string, innerW int) string {
	if right == "" {
		return fitVisible(left, innerW, p)
	}
	rw := visibleWidth(right)
	if rw >= innerW-4 {
		return fitVisible(left, innerW, p)
	}
	lw := visibleWidth(left)
	if lw+1+rw > innerW {
		left = truncateVisible(left, maxInt(4, innerW-rw-1), p)
	}
	return rowSpread(left, right, innerW, p)
}

func renderRunReceipt(p palette, tone runCardTone, headline string, details []string, width int, ascii bool) string {
	accent := runToneColor(p, tone)
	rail := runCardRailGlyph(p)
	glyph := runToneGlyph(tone)
	head := rail + " agy/swap  " + glyph + " " + headline
	detailPrefix := rail + " "
	detailSuffix := ""
	if p.Reset != "" {
		head = accent + p.Bold + rail + p.Reset + " " + tuiWordmark(p) + "  " + accent + p.Bold + glyph + p.Reset + " " + p.White + headline + p.Reset
		detailPrefix = firstString(p.Blue, p.muted()) + rail + p.Reset + " " + p.secondary()
		detailSuffix = p.Reset
	}

	lines := make([]string, 0, 1+len(details))
	lines = append(lines, head)
	detailMax := 0
	if width > 0 {
		detailMax = maxInt(20, width-3)
	}
	for _, d := range details {
		if strings.TrimSpace(d) == "" {
			continue
		}
		segs := []string{strings.TrimSpace(cleanText(d))}
		if detailMax > 0 {
			segs = wrapRunText(d, detailMax)
		}
		for _, seg := range segs {
			lines = append(lines, detailPrefix+seg+detailSuffix)
		}
	}
	if ascii {
		lines = asciiLines(lines)
	}
	return strings.Join(lines, "\n") + "\n"
}

func renderRunKVRow(p palette, label, value string, labelW, maxW int) string {
	labelW = maxInt(4, labelW)
	maxW = maxInt(labelW+6, maxW)
	lbl := fitVisible(p.muted()+cleanText(label)+p.Reset, labelW, p)
	valMax := maxInt(4, maxW-labelW-2)
	val := value
	if visibleWidth(val) > valMax {
		val = truncateVisible(val, valMax, p)
	}
	return lbl + "  " + val
}

func wrapRunText(text string, maxW int) []string {
	maxW = maxInt(8, maxW)
	cleaned := strings.TrimSpace(cleanText(text))
	if cleaned == "" {
		return []string{""}
	}
	if visibleWidth(cleaned) <= maxW {
		return []string{cleaned}
	}
	// Prefer splitting at semicolon clause boundaries when wrapping long reasons
	// so key trailing actions (e.g. "; stopping auto-swap") stay intact.
	clauses := strings.Split(cleaned, "; ")
	var out []string
	for ci, clause := range clauses {
		clause = strings.TrimSpace(clause)
		if clause == "" {
			continue
		}
		if ci < len(clauses)-1 {
			clause += ";"
		}
		out = append(out, wrapSingleClause(clause, maxW)...)
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}

func wrapSingleClause(clause string, maxW int) []string {
	words := strings.Fields(clause)
	if len(words) == 0 {
		return nil
	}
	var lines []string
	cur := ""
	for _, w := range words {
		if visibleWidth(w) > maxW {
			if cur != "" {
				lines = append(lines, cur)
				cur = ""
			}
			lines = append(lines, splitLongToken(w, maxW)...)
			continue
		}
		if cur == "" {
			cur = w
			continue
		}
		if visibleWidth(cur)+1+visibleWidth(w) <= maxW {
			cur += " " + w
			continue
		}
		lines = append(lines, cur)
		cur = w
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

func splitLongToken(tok string, maxW int) []string {
	var chunks []string
	var b strings.Builder
	w := 0
	for _, r := range tok {
		rw := terminalRuneWidth(r)
		if rw > 0 && w+rw > maxW && b.Len() > 0 {
			chunks = append(chunks, b.String())
			b.Reset()
			w = 0
		}
		b.WriteRune(r)
		w += rw
	}
	if b.Len() > 0 {
		chunks = append(chunks, b.String())
	}
	return chunks
}

func renderRunKVWrappedRows(p palette, label, value, valueColor string, labelW, maxW int) []string {
	labelW = maxInt(4, labelW)
	maxW = maxInt(labelW+10, maxW)
	valMax := maxInt(8, maxW-labelW-2)
	wrapped := wrapRunText(value, valMax)
	rows := make([]string, 0, len(wrapped))
	indent := strings.Repeat(" ", labelW+2)
	for i, part := range wrapped {
		styled := valueColor + part + p.Reset
		if i == 0 {
			rows = append(rows, renderRunKVRow(p, label, styled, labelW, maxW))
		} else {
			rows = append(rows, indent+styled)
		}
	}
	return rows
}

func renderRunQuotaMeter(p palette, pct float64, known bool, barW int) string {
	barW = maxInt(4, barW)
	if !known {
		return p.Track + strings.Repeat("─", barW) + p.Reset + " " + p.muted() + "  --" + p.Reset
	}
	clamped := max(0, min(100, pct))
	frac := clamped / 100
	tone := poolColor(p, poolStateFor(frac))
	return renderMeter(tuiMeterStyle, frac, barW, tone, p.Track, p.Reset) + " " + tone + fmt.Sprintf("%3.0f%%", clamped) + p.Reset
}

func renderRunOptionRow(p palette, keyTag, primary, meta, right string, selected, disabled bool, width int) string {
	width = maxInt(14, width)
	lead := "  "
	if selected {
		lead = firstString(p.Blue, p.Orange) + p.Bold + tuiSelectionBar + p.Reset + " "
	}

	var keyStyled, primaryStyled string
	switch {
	case disabled:
		keyStyled = p.muted() + keyTag + p.Reset
		primaryStyled = p.muted() + cleanText(primary) + p.Reset
	case selected:
		keyStyled = firstString(p.Blue, p.Cyan) + p.Bold + keyTag + p.Reset
		primaryStyled = p.White + p.Bold + cleanText(primary) + p.Reset
	default:
		keyStyled = firstString(p.Blue, p.Cyan) + keyTag + p.Reset
		primaryStyled = p.secondary() + cleanText(primary) + p.Reset
	}

	left := lead + keyStyled + " " + primaryStyled
	if m := strings.TrimSpace(cleanText(meta)); m != "" {
		left += "  " + p.muted() + m + p.Reset
	}

	rightW := visibleWidth(right)
	row := ""
	switch {
	case rightW > 0 && width-rightW-2 >= 12:
		leftMax := width - rightW - 2
		if visibleWidth(left) > leftMax {
			left = truncateVisible(left, leftMax, p)
		}
		row = rowSpread(left, right, width, p)
	case rightW > 0 && width-rightW-1 >= 6:
		leftMax := width - rightW - 1
		if visibleWidth(left) > leftMax {
			left = truncateVisible(left, leftMax, p)
		}
		row = rowSpread(left, right, width, p)
	default:
		row = truncateVisible(left, width, p)
	}

	if selected && p.SelectBg != "" {
		fitted := fitVisible(row, width, p)
		barFg := firstString(p.Blue, p.Orange)
		fitted = barFg + p.Bold + tuiSelectionBar + p.Reset + p.SelectBg + visibleSpan(fitted, 1, width)
		body := strings.ReplaceAll(fitted, "\x1b[49m", p.SelectBg)
		body = strings.ReplaceAll(body, p.Reset, p.Reset+p.SelectBg)
		return p.SelectBg + body + p.Reset
	}
	return fitVisible(row, width, p)
}

func runWaitStatusHeadline(lang, status string) string {
	switch strings.TrimSpace(status) {
	case "all_exhausted_wait":
		return tuiT(lang, "run_wait_all_exhausted")
	case "dwell_wait":
		return tuiT(lang, "run_wait_dwell")
	case "hourly_budget_exceeded":
		return tuiT(lang, "run_wait_hourly_budget")
	case "daily_budget_exceeded":
		return tuiT(lang, "run_wait_daily_budget")
	case "boot_gate":
		return tuiT(lang, "run_wait_boot_gate")
	case "reset_probe_retry":
		return tuiT(lang, "run_wait_reset_probe")
	case "model_mismatch":
		return tuiT(lang, "run_wait_model_mismatch")
	default:
		return tuiT(lang, "run_wait_generic")
	}
}

func runSkippedHeadline(lang, status string) string {
	switch strings.TrimSpace(status) {
	case "circuit_open":
		return tuiT(lang, "run_skip_circuit_open")
	case "manual_switch_pause":
		return tuiT(lang, "run_skip_manual_pause")
	case "halted", "same_account_stopped":
		return tuiT(lang, "run_skip_halted")
	case "no_candidate":
		return tuiT(lang, "run_skip_no_candidate")
	default:
		if clean := strings.TrimSpace(cleanText(status)); clean != "" {
			return titleWord(strings.ReplaceAll(clean, "_", " "))
		}
		return tuiT(lang, "run_title_halted")
	}
}

func runSkippedRemediation(status string) string {
	switch strings.TrimSpace(status) {
	case "circuit_open":
		return "run 'agy-swap auto-swap reset' after reviewing accounts"
	case "manual_switch_pause":
		return "switch back or run 'agy-swap' to inspect accounts"
	case "halted":
		return "run 'agy-swap doctor' or 'agy-swap verify' to resolve account status"
	case "no_candidate":
		return "add or refresh accounts with 'agy-swap add' / 'agy-swap list --refresh'"
	default:
		return ""
	}
}
