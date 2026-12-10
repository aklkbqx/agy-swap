package hudstudio

import (
	"strconv"
	"strings"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

type mastheadTabStrip struct {
	rendered string
	widths   []int
	totalW   int
	gap      string
}

func (m *Model) buildMastheadTabs(contentW int, st hud.ThemeStyles) mastheadTabStrip {
	shortTabs := contentW < 98
	gap := "   "
	if contentW < 112 {
		gap = "  "
	}
	if contentW < 84 {
		gap = " "
	}

	widths := make([]int, tabCount)
	totalW := 0
	parts := make([]string, 0, tabCount)
	for i := TabID(0); i < tabCount; i++ {
		lbl := tabTitles[i]
		if shortTabs {
			lbl = tabShortTitles[i]
		}
		w := hud.DisplayWidth(lbl)
		switch {
		case i == m.activeTab:
			if st.ColorEnabled {
				parts = append(parts, st.TextBold+lbl+st.Reset)
			} else {
				parts = append(parts, "["+lbl+"]")
				w += 2
			}
		case st.ColorEnabled:
			if sp := strings.IndexByte(lbl, ' '); sp > 0 {
				parts = append(parts, st.Dim+lbl[:sp]+st.Reset+st.Muted+lbl[sp:]+st.Reset)
			} else {
				parts = append(parts, st.Muted+lbl+st.Reset)
			}
		default:
			parts = append(parts, lbl)
		}
		widths[i] = w
		totalW += w
		if i > 0 {
			totalW += len(gap)
		}
	}
	return mastheadTabStrip{
		rendered: strings.Join(parts, gap),
		widths:   widths,
		totalW:   totalW,
		gap:      gap,
	}
}

// renderMasthead draws the 2-row Luxury TUI masthead with centered underline tabs and status/view pills.
func (m *Model) renderMasthead(g frameGeom, st hud.ThemeStyles) []string {
	if g.compact {
		return []string{m.renderCompactMasthead(g, st)}
	}

	brand := st.OrangeBold + "⬢ agy-statusline" + st.Reset
	if g.contentW >= 104 {
		brand += st.Muted + " studio" + st.Reset
	}
	if m.opts.Version != "" && g.contentW >= 114 {
		brand += st.Dim + " v" + m.opts.Version + st.Reset
	}

	statusPill := m.renderStatusPill(st)
	viewPill := m.renderViewPill(st)
	right0 := statusPill
	showViewPill := g.contentW >= 78
	if showViewPill {
		right0 = viewPill + " " + statusPill
		vpW := visibleWidthANSI(viewPill)
		spW := visibleWidthANSI(statusPill)
		vpStart := g.sidePad + g.contentW - spW - 1 - vpW + 1
		m.actionHits = append(m.actionHits, actionHit{
			action: "cycle-view", x1: vpStart, x2: vpStart + vpW - 1, y1: 1, y2: 1,
		})
	}

	tabs := m.buildMastheadTabs(g.contentW, st)
	leftW := visibleWidthANSI(brand)
	rightW := visibleWidthANSI(right0)

	var row0, row1 string
	if leftW+2+tabs.totalW+2+rightW <= g.contentW {
		tabStartX := maxInt(leftW+2, minInt(g.contentW-rightW-2-tabs.totalW, (g.contentW-tabs.totalW)/2))
		gapL := tabStartX - leftW
		gapR := g.contentW - tabStartX - tabs.totalW - rightW
		row0 = brand + strings.Repeat(" ", gapL) + tabs.rendered + strings.Repeat(" ", gapR) + right0
		activeX := m.recordMastheadTabHits(g.sidePad+tabStartX+1, 1, 2, tabs)
		row1 = m.renderMastheadRow2(g, activeX-g.sidePad-1, tabs.widths[m.activeTab], st)
	} else {
		row0 = padBetweenANSI(brand, right0, g.contentW, st)
		row1 = tabs.rendered
		m.recordMastheadTabHits(g.sidePad+1, 2, 2, tabs)
	}

	return []string{
		g.barRow(row0, st.BarBg, st),
		g.barRow(row1, st.BarBg, st),
		g.ruleRow(st),
	}
}

func (m *Model) recordMastheadTabHits(startCol, y1, y2 int, tabs mastheadTabStrip) int {
	curX := startCol
	activeCol := startCol
	for i := TabID(0); i < tabCount; i++ {
		if i == m.activeTab {
			activeCol = curX
		}
		m.tabHits = append(m.tabHits, tabBounds{
			tab:    i,
			startX: curX,
			endX:   curX + tabs.widths[i] - 1,
			startY: y1,
			endY:   y2,
		})
		curX += tabs.widths[i] + len(tabs.gap)
	}
	return activeCol
}

func (m *Model) renderMastheadRow2(g frameGeom, activeX, activeW int, st hud.ThemeStyles) string {
	themeLabel := m.draft.Theme
	if themeLabel == "" {
		themeLabel = "auto(" + hud.ResolveAutoThemeName(m.opts.Getenv) + ")"
	}
	layoutLabel := string(m.draft.EffectiveLayoutID())
	leftMeta := st.Dim + themeLabel + " · " + layoutLabel + st.Reset
	if previewTheme := m.EffectivePreviewTheme(); m.activeTab == TabThemes && previewTheme != m.draft.Theme && m.draft.Theme != "" {
		leftMeta = st.Dim + themeLabel + " → " + st.Reset + st.Cyan + previewTheme + st.Reset
	}

	rightMeta := st.Dim + "[v] " + m.activeView.Label() + " · [?] Help" + st.Reset
	underline := st.CyanBold + strings.Repeat("━", maxInt(1, activeW)) + st.Reset

	leftAvail := maxInt(0, activeX-1)
	leftFit := fitWidthANSI(leftMeta, leftAvail, st)
	if leftAvail < 8 {
		leftFit = strings.Repeat(" ", activeX)
	} else {
		leftFit += " "
	}

	afterX := activeX + activeW
	rightAvail := g.contentW - afterX - 1
	if rightAvail >= visibleWidthANSI(rightMeta) {
		gapR := g.contentW - afterX - visibleWidthANSI(rightMeta)
		return leftFit + underline + strings.Repeat(" ", gapR) + rightMeta
	}
	return leftFit + underline
}

func (m *Model) renderCompactMasthead(g frameGeom, st hud.ThemeStyles) string {
	left := st.OrangeBold + "⬢ studio" + st.Reset + " "
	curX := g.sidePad + visibleWidthANSI(left) + 1
	var tabs []string
	for i := TabID(0); i < tabCount; i++ {
		lbl := strconv.Itoa(int(i)+1) + " " + tabShortTitles[i]
		w := hud.DisplayWidth(lbl)
		m.tabHits = append(m.tabHits, tabBounds{
			tab: i, startX: curX, endX: curX + w - 1, startY: 1, endY: 1,
		})
		if i == m.activeTab {
			tabs = append(tabs, st.CyanBold+lbl+st.Reset)
		} else {
			tabs = append(tabs, st.Muted+lbl+st.Reset)
		}
		curX += w + 1
	}
	right := m.renderStatusPill(st)
	return g.barRow(padBetweenANSI(left+strings.Join(tabs, " "), right, g.contentW, st), st.BarBg, st)
}

func (m *Model) renderStatusPill(st hud.ThemeStyles) string {
	if m.IsDirty() {
		if st.ColorEnabled && st.AlertPillBg != "" {
			return st.AlertPillBg + st.AmberBold + " ● UNSAVED " + st.Reset
		}
		return st.AmberBold + "● UNSAVED" + st.Reset
	}
	if st.ColorEnabled && st.SwapPillBg != "" {
		return st.SwapPillBg + st.GreenBold + " ✓ SAVED " + st.Reset
	}
	return st.GreenBold + "✓ SAVED" + st.Reset
}

func (m *Model) renderViewPill(st hud.ThemeStyles) string {
	if st.ColorEnabled && st.KeyBg != "" {
		return st.KeyBg + st.Dim + " " + st.CyanBold + "v" + st.Reset + st.KeyBg + st.Muted + " " + m.activeView.Label() + " " + st.Reset
	}
	return st.Cyan + "[v:" + m.activeView.Label() + "]" + st.Reset
}

// renderStageCard draws the elevated Live HUD Preview card with clickable [p]/[a]/[w] control chips.
func (m *Model) renderStageCard(width int, startRow int, leftCol int, st hud.ThemeStyles) []string {
	innerW := maxInt(10, width-4)
	effWidth := m.previewWidth
	if effWidth <= 0 || effWidth > innerW {
		effWidth = innerW
	}

	cfg := m.EffectivePreviewConfig()
	now := m.now()
	var rendered string
	if m.previewSource == PreviewDemo {
		rendered = hud.RenderDemoWithConfig(effWidth, m.previewState, cfg, now, m.opts.Getenv)
	} else {
		rendered = hud.RenderLivePreviewWithConfig(effWidth, m.opts.CWD, m.previewState, cfg, now, m.opts.Getenv)
	}

	previewRows := strings.Split(rendered, "\n")
	innerRows := m.previewInnerRows()
	bp := hud.ResolveLayoutBlueprint(cfg)

	borderCol := st.Dim
	if st.Track != "" && !st.ANSI16 {
		borderCol = st.Track
	}

	topLine := m.renderStageTopBorder(width, startRow, leftCol, effWidth, string(bp.ID), borderCol, st)
	botLine := borderCol + "╰" + strings.Repeat("─", maxInt(0, width-2)) + "╯" + st.Reset

	out := make([]string, 0, innerRows+2)
	out = append(out, fitWidthANSI(topLine, width, st))
	for i := 0; i < innerRows; i++ {
		content := m.stageRowContent(previewRows, i, bp, cfg, st)
		inner := fitWidthANSI(content, innerW, st)
		paintedInner := paintSurface(" "+inner+" ", st.PanelBg, st)
		out = append(out, borderCol+"│"+st.Reset+paintedInner+borderCol+"│"+st.Reset)
	}
	out = append(out, fitWidthANSI(botLine, width, st))
	return out
}

func (m *Model) renderStageTopBorder(width, startRow, leftCol, effWidth int, layoutID, borderCol string, st hud.ThemeStyles) string {
	srcLabel, srcColor := "LIVE", st.GreenBold
	if m.previewSource == PreviewDemo {
		srcLabel, srcColor = "DEMO", st.PurpleBold
	}
	widthLabel := strconv.Itoa(effWidth) + "c"
	if m.previewWidth == 0 {
		widthLabel = "auto·" + strconv.Itoa(effWidth) + "c"
	}

	titleStr := " " + srcColor + "● " + srcLabel + " STAGE" + st.Reset + st.Dim + " · " + st.Reset + st.TextBold + layoutID + st.Reset + " "
	type chipSpec struct{ action, text string }
	var shownChips []chipSpec
	if width >= 88 {
		shownChips = []chipSpec{
			{"preview-source", m.stageChip("p", srcLabel, st)},
			{"preview-state", m.stageChip("a", m.previewState, st)},
			{"preview-width", m.stageChip("w", widthLabel, st)},
		}
	} else if width >= 62 {
		shownChips = []chipSpec{
			{"preview-source", m.stageChip("p", srcLabel, st)},
			{"preview-state", m.stageChip("a", m.previewState, st)},
		}
	}

	chipsStr := ""
	if len(shownChips) > 0 {
		parts := make([]string, len(shownChips))
		for i, cs := range shownChips {
			parts[i] = cs.text
		}
		chipsStr = " " + strings.Join(parts, " ") + " "
	}

	titleW := visibleWidthANSI(titleStr)
	chipsW := visibleWidthANSI(chipsStr)
	fill := width - 3 - titleW - chipsW
	if fill < 1 {
		chipsStr = ""
		shownChips = nil
		fill = maxInt(1, width-3-titleW)
	}

	if len(shownChips) > 0 {
		curX := leftCol + 2 + titleW + fill + 1
		for _, cs := range shownChips {
			cw := visibleWidthANSI(cs.text)
			m.actionHits = append(m.actionHits, actionHit{
				action: cs.action, x1: curX, x2: curX + cw - 1, y1: startRow, y2: startRow,
			})
			curX += cw + 1
		}
	}

	return borderCol + "╭─" + st.Reset + titleStr + borderCol + strings.Repeat("─", fill) + st.Reset + chipsStr + borderCol + "╮" + st.Reset
}

func (m *Model) stageRowContent(previewRows []string, i int, bp hud.LayoutBlueprint, cfg hud.UserConfig, st hud.ThemeStyles) string {
	if i < len(previewRows) {
		return previewRows[i]
	}
	if i == 1 && len(previewRows) == 1 {
		if bp.SingleLine {
			return st.Dim + "single-line blueprint · Row 2+ collapsed" + st.Reset
		}
		if cfg.HideAccount || cfg.HideFleet {
			return st.Dim + "Fleet row hidden by widget / privacy setting" + st.Reset
		}
		return st.Dim + "Row 2+ renders when agy-swap reserves exist (width >= 58)" + st.Reset
	}
	return ""
}

func (m *Model) stageChip(key, val string, st hud.ThemeStyles) string {
	if st.ColorEnabled && st.KeyBg != "" {
		return st.KeyBg + st.CyanBold + " " + key + " " + st.Reset + st.Dim + " " + val + st.Reset
	}
	return st.Cyan + "[" + key + "]" + st.Reset + st.Dim + " " + val + st.Reset
}
