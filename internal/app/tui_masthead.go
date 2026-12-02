package app

import (
	"fmt"
	"strings"
)

type tuiMastheadTab struct {
	id    string
	label string
}

type tuiMastheadParts struct {
	lang      string
	verStr    string
	updStr    string
	langChip  string
	tabs      []tuiMastheadTab
	activeIdx int
	startRow  int
}

func (a *Application) tuiHeaderLinesWithVersion(version string, state *tuiState, width int) []string {
	g := newTUIGeometry(width, 24)
	rows, _ := a.tuiMastheadLinesWithHits(version, state, g, false)
	return rows
}

func (a *Application) tuiMastheadLinesWithHits(version string, state *tuiState, g tuiGeometry, topPad bool) ([]string, []tuiHit) {
	lang := tuiStateLang(state)
	p := a.p
	muted := p.muted()
	var rows []string
	if topPad {
		rows = append(rows, a.barRow("", g))
	}
	startRow := len(rows)

	verStr := muted + "v" + tuiText(stateVersion(version)) + p.Reset
	updStr := ""
	if state != nil && state.availableUpdate != "" {
		updStr = "  " + p.Yellow + "v" + tuiText(state.availableUpdate) + " ↑" + p.Reset
	}

	// Build localized L:XX chip on right of masthead.
	langTag := strings.ToUpper(lang)
	langChip := "[" + "L:" + langTag + "]"
	if p.SelectBg != "" || p.KeyBg != "" {
		chipBg := firstString(p.SelectBg, p.KeyBg)
		langChip = chipBg + muted + " L:" + p.Reset + chipBg + p.Blue + p.Bold + langTag + " " + p.Reset
	}

	parts := tuiMastheadParts{
		lang:     lang,
		verStr:   verStr,
		updStr:   updStr,
		langChip: langChip,
		startRow: startRow,
	}

	// Ultra-narrow or short header (<48 cols or <16 rows): single content row.
	if g.frameWidth < 48 || g.frameHeight < 16 {
		return a.tuiUltraNarrowMasthead(state, g, parts, rows)
	}

	parts.tabs = []tuiMastheadTab{
		{"dashboard", tuiT(lang, "tab_accounts")},
		{"profiles", tuiT(lang, "tab_profiles")},
		{"history", tuiT(lang, "tab_history")},
		{"settings", tuiT(lang, "tab_settings")},
		{"doctor", tuiT(lang, "tab_doctor")},
	}
	if state != nil {
		parts.activeIdx = tuiActiveTabIndex(state.view)
	}

	// Compact two-row masthead (48..63 cols, e.g., 50x24 pane).
	if g.frameWidth < 64 {
		return a.tuiCompactMasthead(state, g, parts, rows)
	}
	return a.tuiDesktopMasthead(state, g, parts, rows)
}

func tuiMastheadChipHit(startRow, left, width int) tuiHit {
	return tuiHit{
		kind:   hitChip,
		key:    "L",
		top:    startRow,
		bottom: startRow + 1,
		left:   left,
		right:  left + width,
	}
}

func tuiMastheadTabHits(g tuiGeometry, startRow, tabStart, gapLen int, tabs []tuiMastheadTab, shownIdx, tabWidths []int) []tuiHit {
	var hits []tuiHit
	cursor := g.sidePad + tabStart
	if shownIdx == nil {
		for i, tab := range tabs {
			tw := tabWidths[i]
			hits = append(hits, tuiHit{
				kind: hitTab, key: tab.id, index: i,
				top: startRow, bottom: startRow + 2, left: cursor, right: cursor + tw,
			})
			cursor += tw + gapLen
		}
		return hits
	}
	for idx, ti := range shownIdx {
		tw := tabWidths[idx]
		hits = append(hits, tuiHit{
			kind: hitTab, key: tabs[ti].id, index: ti,
			top: startRow, bottom: startRow + 2, left: cursor, right: cursor + tw,
		})
		cursor += tw + gapLen
	}
	return hits
}

func (a *Application) tuiUltraNarrowMasthead(state *tuiState, g tuiGeometry, parts tuiMastheadParts, rows []string) ([]string, []tuiHit) {
	p := a.p
	left := tuiCompactArch(p) + " " + tuiWordmark(p)
	if g.contentWidth >= visibleWidth(left)+visibleWidth(parts.verStr)+1 {
		left += " " + parts.verStr
	}
	if parts.updStr != "" && g.contentWidth >= visibleWidth(left)+visibleWidth(parts.updStr)+1 {
		left += parts.updStr
	}
	right := ""
	if state != nil && state.refreshing {
		right = p.Blue + p.Bold + "◇" + p.Reset
		if g.contentWidth >= visibleWidth(left)+visibleWidth(right)+8 {
			right = p.Blue + p.Bold + "◇ " + tuiT(parts.lang, "syncing") + p.Reset
		}
	} else if g.contentWidth >= visibleWidth(left)+visibleWidth(parts.langChip)+2 {
		right = parts.langChip
	}
	line := left
	if right != "" {
		line = rowSpread(left, right, g.contentWidth, p)
	}
	rows = append(rows, a.barRow(line, g))
	var hits []tuiHit
	if right == parts.langChip && parts.langChip != "" {
		chipW := visibleWidth(parts.langChip)
		hits = append(hits, tuiMastheadChipHit(parts.startRow, g.sidePad+g.contentWidth-chipW, chipW))
	}
	return rows, hits
}

func (a *Application) tuiCompactMasthead(state *tuiState, g tuiGeometry, parts tuiMastheadParts, rows []string) ([]string, []tuiHit) {
	p := a.p
	row0, shownTabs, tabWidths, tabStartInRow0, rightChip := tuiCompactMastheadRow0(p, state, g, parts)
	rows = append(rows, a.barRow(row0, g))

	var hits []tuiHit
	if tabStartInRow0 >= 0 {
		hits = append(hits, tuiMastheadTabHits(g, parts.startRow, tabStartInRow0, 2, parts.tabs, shownTabs, tabWidths)...)
	}
	if rightChip == parts.langChip {
		rightW := visibleWidth(rightChip)
		hits = append(hits, tuiMastheadChipHit(parts.startRow, g.sidePad+g.contentWidth-rightW, rightW))
	}

	row1 := tuiCompactMastheadRow1(p, state, g, parts, shownTabs, tabWidths, tabStartInRow0)
	rows = append(rows, a.barRow(row1, g))
	return rows, hits
}

func tuiCompactMastheadRow0(p palette, state *tuiState, g tuiGeometry, parts tuiMastheadParts) (string, []int, []int, int, string) {
	leftBrand := tuiCompactArch(p) + " " + tuiWordmark(p)
	shownTabs := []int{0, 1, 4} // Accounts, Profiles, Doctor
	if parts.activeIdx == 2 || parts.activeIdx == 3 {
		shownTabs = []int{0, parts.activeIdx, 4}
	}
	const tabGap = "  "
	tabParts := make([]string, 0, len(shownTabs))
	tabWidths := make([]int, len(shownTabs))
	totalTabW := 0
	for idx, ti := range shownTabs {
		tw := visibleWidth(parts.tabs[ti].label)
		tabWidths[idx] = tw
		totalTabW += tw
		if idx > 0 {
			totalTabW += len(tabGap)
		}
		colFg := p.Gray
		if ti == parts.activeIdx {
			colFg = p.White + p.Bold
		}
		tabParts = append(tabParts, colFg+parts.tabs[ti].label+p.Reset)
	}
	tabsStr := strings.Join(tabParts, tabGap)
	rightChip := parts.langChip
	if state != nil && state.refreshing {
		rightChip = p.Blue + p.Bold + "◇ " + tuiT(parts.lang, "syncing") + p.Reset
	}
	leftW := visibleWidth(leftBrand)
	rightW := visibleWidth(rightChip)
	tabStartInRow0 := -1
	if leftW+2+totalTabW+2+rightW <= g.contentWidth {
		leftPad := maxInt(1, (g.contentWidth-rightW-totalTabW-leftW)/2)
		rightPad := maxInt(1, g.contentWidth-leftW-leftPad-totalTabW-rightW)
		row0 := leftBrand + strings.Repeat(" ", leftPad) + tabsStr + strings.Repeat(" ", rightPad) + rightChip
		tabStartInRow0 = leftW + leftPad
		return row0, shownTabs, tabWidths, tabStartInRow0, rightChip
	}
	if leftW+1+totalTabW <= g.contentWidth {
		gap := maxInt(1, g.contentWidth-leftW-totalTabW)
		row0 := leftBrand + strings.Repeat(" ", gap) + tabsStr
		tabStartInRow0 = leftW + gap
		return row0, shownTabs, tabWidths, tabStartInRow0, rightChip
	}
	return rowSpread(leftBrand, rightChip, g.contentWidth, p), shownTabs, tabWidths, tabStartInRow0, rightChip
}

func tuiCompactMastheadRow1(p palette, state *tuiState, g tuiGeometry, parts tuiMastheadParts, shownTabs, tabWidths []int, tabStartInRow0 int) string {
	muted := p.muted()
	leftMeta := parts.verStr
	if parts.updStr != "" {
		leftMeta = parts.verStr + parts.updStr
	}
	rightMeta := muted + tuiT(parts.lang, "local") + p.Reset
	if state != nil && state.refreshing {
		rightMeta = p.Blue + p.Bold + "◇ " + tuiT(parts.lang, "syncing") + p.Reset
	} else if state != nil && state.active != "" {
		rightMeta = p.Blue + "● " + p.Reset + p.secondary() + tuiText(state.active) + p.Reset
	}
	var underStr string
	underX := -1
	if tabStartInRow0 >= 0 {
		cursor := tabStartInRow0
		for idx, ti := range shownTabs {
			if ti == parts.activeIdx {
				underX = cursor
				underStr = p.Blue + strings.Repeat("━", tabWidths[idx]) + p.Reset
				break
			}
			cursor += tabWidths[idx] + 2
		}
	}
	row1 := rowSpread(leftMeta, rightMeta, g.contentWidth, p)
	if underX < 0 {
		return row1
	}
	underW := visibleWidth(underStr)
	if visibleWidth(leftMeta) >= underX || underX+underW >= g.contentWidth {
		return row1
	}
	availRight := maxInt(0, g.contentWidth-underX-underW-1)
	trimmedRight := rightMeta
	if visibleWidth(trimmedRight) > availRight {
		if availRight >= 6 {
			trimmedRight = truncateVisible(trimmedRight, availRight, p)
		} else {
			trimmedRight = ""
		}
	}
	row1 = fitVisible(leftMeta, underX, p) + underStr
	if trimmedRight != "" {
		pad := maxInt(1, g.contentWidth-underX-underW-visibleWidth(trimmedRight))
		row1 += strings.Repeat(" ", pad) + trimmedRight
	}
	return row1
}

func tuiBuildMastheadTabs(p palette, tabs []tuiMastheadTab, activeIdx int, gap string) (string, []int, int) {
	tabWidths := make([]int, len(tabs))
	totalTabW := 0
	tabParts := make([]string, 0, len(tabs))
	for i, tab := range tabs {
		tw := visibleWidth(tab.label)
		tabWidths[i] = tw
		totalTabW += tw
		if i > 0 {
			totalTabW += len(gap)
		}
		fg := p.Gray
		if i == activeIdx {
			fg = p.White + p.Bold
		}
		tabParts = append(tabParts, fg+tab.label+p.Reset)
	}
	return strings.Join(tabParts, gap), tabWidths, totalTabW
}

func tuiDesktopMastheadRight0(p palette, state *tuiState, g tuiGeometry, parts tuiMastheadParts) (string, int) {
	muted := p.muted()
	if state != nil && state.refreshing {
		var right0 string
		if state.refreshTotal > 1 && state.refreshDone > 0 {
			right0 = p.Blue + p.Bold + fmt.Sprintf("◇ %s %d/%d", tuiT(parts.lang, "syncing"), state.refreshDone, state.refreshTotal) + p.Reset
		} else {
			right0 = p.Blue + p.Bold + "◇ " + tuiT(parts.lang, "syncing") + p.Reset
		}
		if g.contentWidth >= 92 {
			right0 += "  " + parts.langChip
			return right0, visibleWidth(right0) - visibleWidth(parts.langChip)
		}
		return right0, -1
	}
	emailPart := muted + tuiT(parts.lang, "local") + p.Reset
	if state != nil && state.active != "" {
		emailMax := 22
		if g.contentWidth < 92 {
			emailMax = 14
		}
		emailStr := truncateVisible(tuiText(state.active), emailMax, p)
		emailPart = p.Blue + "●" + p.Reset + " " + p.secondary() + emailStr + p.Reset
	}
	right0 := emailPart + "  " + parts.langChip
	return right0, visibleWidth(right0) - visibleWidth(parts.langChip)
}

type desktopMastheadLayout struct {
	left0, left1, right0 string
	tabGap, tabsStr      string
	tabWidths            []int
	totalTabW            int
	langStartOffset      int
	verMovedToRow1       bool
}

func tuiFitDesktopMasthead(p palette, state *tuiState, g tuiGeometry, parts tuiMastheadParts, arch [2]string, wordmark string, layout desktopMastheadLayout) desktopMastheadLayout {
	left0W := visibleWidth(layout.left0)
	right0W := visibleWidth(layout.right0)
	if left0W+layout.totalTabW+right0W+4 <= g.contentWidth {
		return layout
	}
	if state == nil || !state.refreshing {
		layout.right0 = parts.langChip
		right0W = visibleWidth(layout.right0)
		layout.langStartOffset = 0
	}
	if left0W+layout.totalTabW+right0W+4 > g.contentWidth && layout.tabGap != " " {
		layout.tabGap = " "
		layout.tabsStr, layout.tabWidths, layout.totalTabW = tuiBuildMastheadTabs(p, parts.tabs, parts.activeIdx, layout.tabGap)
	}
	if left0W+layout.totalTabW+right0W+4 > g.contentWidth {
		layout.left0 = arch[0] + " " + wordmark + " " + parts.verStr + parts.updStr
		left0W = visibleWidth(layout.left0)
	}
	if left0W+layout.totalTabW+right0W+4 > g.contentWidth {
		layout.left0 = tuiCompactArch(p) + " " + wordmark + " " + parts.verStr + parts.updStr
		left0W = visibleWidth(layout.left0)
	}
	if left0W+layout.totalTabW+right0W+4 > g.contentWidth {
		layout.left0 = tuiCompactArch(p) + " " + wordmark + parts.updStr
		layout.left1 = parts.verStr
		layout.verMovedToRow1 = true
	}
	return layout
}

func (a *Application) tuiDesktopMasthead(state *tuiState, g tuiGeometry, parts tuiMastheadParts, rows []string) ([]string, []tuiHit) {
	p := a.p
	muted := p.muted()
	arch := tuiArchLogo(p)
	wordmark := tuiWordmark(p)
	right0, langStartOffset := tuiDesktopMastheadRight0(p, state, g, parts)

	tabGap := "   "
	if g.contentWidth < 92 {
		tabGap = "  "
	}
	if g.contentWidth < 76 {
		tabGap = " "
	}
	tabsStr, tabWidths, totalTabW := tuiBuildMastheadTabs(p, parts.tabs, parts.activeIdx, tabGap)
	fit := tuiFitDesktopMasthead(p, state, g, parts, arch, wordmark, desktopMastheadLayout{
		left0:           arch[0] + "  " + wordmark + "  " + parts.verStr + parts.updStr,
		left1:           arch[1] + "  " + muted + tuiT(parts.lang, "subtitle") + p.Reset,
		right0:          right0,
		tabGap:          tabGap,
		tabsStr:         tabsStr,
		tabWidths:       tabWidths,
		totalTabW:       totalTabW,
		langStartOffset: langStartOffset,
	})

	left0W := visibleWidth(fit.left0)
	right0W := visibleWidth(fit.right0)
	tabX := maxInt(left0W+2, minInt(g.contentWidth-right0W-2-fit.totalTabW, (g.contentWidth-fit.totalTabW)/2))

	var row0, row1 string
	var hits []tuiHit
	if tabX+fit.totalTabW+2 <= g.contentWidth-right0W && tabX >= left0W+2 {
		gapLeft := tabX - left0W
		gapRight := g.contentWidth - tabX - fit.totalTabW - right0W
		row0 = fit.left0 + strings.Repeat(" ", gapLeft) + fit.tabsStr + strings.Repeat(" ", gapRight) + fit.right0

		actX := tabX
		for i := 0; i < parts.activeIdx; i++ {
			actX += fit.tabWidths[i] + len(fit.tabGap)
		}
		row1 = mastheadUnderlineRow(p, parts.lang, state, mastheadRow1{
			left: fit.left1, brandOnly: arch[1], verOnRow1: fit.verMovedToRow1,
			actX: actX, actW: fit.tabWidths[parts.activeIdx], width: g.contentWidth,
		})
		hits = append(hits, tuiMastheadTabHits(g, parts.startRow, tabX, len(fit.tabGap), parts.tabs, nil, fit.tabWidths)...)
	} else {
		// Tight fallback (<68 cols): keep brand + version left, right chip intact.
		fit.langStartOffset = visibleWidth(fit.right0) - visibleWidth(parts.langChip)
		if left0W+1+right0W > g.contentWidth {
			fit.right0 = truncateVisible(fit.right0, maxInt(1, g.contentWidth-left0W-1), p)
		}
		row0 = rowSpread(fit.left0, fit.right0, g.contentWidth, p)
		row1 = fitVisible(fit.left1, g.contentWidth, p)
	}

	if fit.langStartOffset >= 0 {
		rightStart := g.sidePad + g.contentWidth - visibleWidth(fit.right0) + fit.langStartOffset
		chipW := visibleWidth(parts.langChip)
		if rightStart >= 0 && rightStart+chipW <= g.frameWidth {
			hits = append(hits, tuiMastheadChipHit(parts.startRow, rightStart, chipW))
		}
	}
	rows = append(rows, a.barRow(row0, g), a.barRow(row1, g))
	return rows, hits
}
