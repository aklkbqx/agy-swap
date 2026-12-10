package app

import (
	"fmt"
	"strings"
)

type tuiTabLabelMode uint8

const (
	tabLabelFull tuiTabLabelMode = iota
	tabLabelShort
	tabLabelIcon
)

type tuiMastheadTab struct {
	id         string
	icon       string
	labelKey   string
	shortKey   string
	label      string
	shortLabel string
	shortcut   string
}

var tuiMastheadTabSpecs = []tuiMastheadTab{
	{id: "dashboard", icon: "◉", labelKey: "tab_accounts", shortKey: "tab_short_accounts", shortcut: "g"},
	{id: "profiles", icon: "◫", labelKey: "tab_profiles", shortKey: "tab_short_profiles", shortcut: "p"},
	{id: "history", icon: "◷", labelKey: "tab_history", shortKey: "tab_short_history", shortcut: "h"},
	{id: "settings", icon: "❖", labelKey: "tab_settings", shortKey: "tab_short_settings", shortcut: "s"},
	{id: "doctor", icon: "✚", labelKey: "tab_doctor", shortKey: "tab_short_doctor", shortcut: "o"},
	{id: "backup", icon: "▣", labelKey: "tab_backup", shortKey: "tab_short_backup", shortcut: "b"},
}

func tuiViewTabMeta(id string) (icon, labelKey, shortcut string) {
	for _, spec := range tuiMastheadTabSpecs {
		if spec.id == id {
			return spec.icon, spec.labelKey, spec.shortcut
		}
	}
	return tuiMastheadTabSpecs[0].icon, tuiMastheadTabSpecs[0].labelKey, tuiMastheadTabSpecs[0].shortcut
}

func tuiViewID(view tuiView) string {
	idx := tuiActiveTabIndex(view)
	if idx >= 0 && idx < len(tuiMastheadTabSpecs) {
		return tuiMastheadTabSpecs[idx].id
	}
	return tuiMastheadTabSpecs[0].id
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

	parts.tabs = make([]tuiMastheadTab, len(tuiMastheadTabSpecs))
	for i, spec := range tuiMastheadTabSpecs {
		spec.label = tuiT(lang, spec.labelKey)
		if spec.shortKey != "" {
			spec.shortLabel = tuiT(lang, spec.shortKey)
		}
		if spec.shortLabel == "" || spec.shortLabel == spec.shortKey {
			spec.shortLabel = spec.label
		}
		parts.tabs[i] = spec
	}
	if state != nil {
		parts.activeIdx = tuiActiveTabIndex(state.view)
	}

	// Compact two-row masthead (48..67 cols, e.g., 50x24 pane).
	if g.frameWidth < 68 {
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
	row0, shownTabs, tabWidths, tabGapLen, tabStartInRow0, rightChip := tuiCompactMastheadRow0(p, state, g, parts)
	rows = append(rows, a.barRow(row0, g))

	var hits []tuiHit
	if tabStartInRow0 >= 0 {
		hits = append(hits, tuiMastheadTabHits(g, parts.startRow, tabStartInRow0, tabGapLen, parts.tabs, shownTabs, tabWidths)...)
	}
	if rightChip == parts.langChip {
		rightW := visibleWidth(rightChip)
		hits = append(hits, tuiMastheadChipHit(parts.startRow, g.sidePad+g.contentWidth-rightW, rightW))
	}

	row1 := tuiCompactMastheadRow1(p, state, g, parts, shownTabs, tabWidths, tabGapLen, tabStartInRow0, rightChip)
	rows = append(rows, a.barRow(row1, g))
	return rows, hits
}

func tuiCompactMastheadRow0(p palette, state *tuiState, g tuiGeometry, parts tuiMastheadParts) (string, []int, []int, int, int, string) {
	leftBrand := tuiCompactArch(p) + " " + tuiWordmark(p)
	shownTabs := []int{0, 1, 2, 3, 4, 5}
	rightChip := parts.langChip
	if state != nil && state.refreshing {
		rightChip = p.Blue + p.Bold + "◇ " + tuiT(parts.lang, "syncing") + p.Reset
	}
	leftW := visibleWidth(leftBrand)
	rightW := visibleWidth(rightChip)

	tabGap := " "
	tabsStr, tabWidths, totalTabW := tuiBuildMastheadTabSelection(p, state, parts.tabs, shownTabs, parts.activeIdx, tabLabelIcon, tabGap)
	if leftW+2+totalTabW+2+rightW > g.contentWidth {
		tabGap = ""
		tabsStr, tabWidths, totalTabW = tuiBuildMastheadTabSelection(p, state, parts.tabs, shownTabs, parts.activeIdx, tabLabelIcon, tabGap)
	}
	tabStartInRow0 := -1
	if leftW+2+totalTabW+2+rightW <= g.contentWidth {
		centerPad := (g.contentWidth-totalTabW)/2 - leftW
		maxPad := g.contentWidth - leftW - totalTabW - rightW - 1
		midPad := (g.contentWidth - rightW - totalTabW - leftW) / 2
		leftPad := maxInt(1, minInt(maxPad, centerPad))
		if leftPad > maxPad || leftPad < 1 {
			leftPad = maxInt(1, midPad)
		}
		rightPad := maxInt(1, g.contentWidth-leftW-leftPad-totalTabW-rightW)
		row0 := leftBrand + strings.Repeat(" ", leftPad) + tabsStr + strings.Repeat(" ", rightPad) + rightChip
		tabStartInRow0 = leftW + leftPad
		return row0, shownTabs, tabWidths, len(tabGap), tabStartInRow0, rightChip
	}
	if leftW+1+totalTabW <= g.contentWidth {
		gap := maxInt(1, g.contentWidth-leftW-totalTabW)
		row0 := leftBrand + strings.Repeat(" ", gap) + tabsStr
		tabStartInRow0 = leftW + gap
		return row0, shownTabs, tabWidths, len(tabGap), tabStartInRow0, ""
	}
	return rowSpread(leftBrand, rightChip, g.contentWidth, p), shownTabs, tabWidths, len(tabGap), tabStartInRow0, rightChip
}

func tuiCompactMastheadRow1(p palette, state *tuiState, g tuiGeometry, parts tuiMastheadParts, shownTabs, tabWidths []int, tabGapLen, tabStartInRow0 int, row0RightChip string) string {
	muted := p.muted()
	leftMeta := parts.verStr
	if parts.updStr != "" {
		leftMeta = parts.verStr + parts.updStr
	}
	rightMeta := muted + tuiT(parts.lang, "local") + p.Reset
	switch {
	case state != nil && state.refreshing && row0RightChip == "":
		rightMeta = p.Blue + p.Bold + "◇ " + tuiT(parts.lang, "syncing") + p.Reset
	case state != nil && state.active != "":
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
			cursor += tabWidths[idx] + tabGapLen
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

func tuiRenderTabPill(p palette, state *tuiState, tab tuiMastheadTab, active bool, mode tuiTabLabelMode) (string, int) {
	glyph := tab.icon
	text := ""
	switch mode {
	case tabLabelFull:
		text = tab.label
	case tabLabelShort:
		text = firstString(tab.shortLabel, tab.label)
	}
	content := glyph
	switch {
	case content == "":
		content = firstString(text, tab.label)
	case text != "":
		content += " " + text
	}
	pill := " " + content + " "
	w := visibleWidth(pill)
	hovered := state != nil && state.hovering(hitTab, tab.id)
	switch {
	case active:
		bg := firstString(p.SelectBg, p.WellBg)
		return bg + p.White + p.Bold + pill + p.Reset, w
	case hovered:
		bg := firstString(p.WellBg, tuiAsBackground(p.Backdrop))
		fg := firstString(p.Blue, p.Cyan)
		return bg + fg + p.Bold + pill + p.Reset, w
	default:
		return p.Gray + pill + p.Reset, w
	}
}

func tuiBuildMastheadTabSelection(p palette, state *tuiState, tabs []tuiMastheadTab, shown []int, activeIdx int, mode tuiTabLabelMode, gap string) (string, []int, int) {
	tabWidths := make([]int, len(shown))
	totalTabW := 0
	tabParts := make([]string, 0, len(shown))
	for idx, ti := range shown {
		rendered, tw := tuiRenderTabPill(p, state, tabs[ti], ti == activeIdx, mode)
		tabWidths[idx] = tw
		totalTabW += tw
		if idx > 0 {
			totalTabW += len(gap)
		}
		tabParts = append(tabParts, rendered)
	}
	return strings.Join(tabParts, gap), tabWidths, totalTabW
}

func tuiBuildMastheadTabs(p palette, state *tuiState, tabs []tuiMastheadTab, activeIdx int, mode tuiTabLabelMode, gap string) (string, []int, int) {
	all := make([]int, len(tabs))
	for i := range tabs {
		all[i] = i
	}
	return tuiBuildMastheadTabSelection(p, state, tabs, all, activeIdx, mode, gap)
}

func tuiDesktopMastheadEmailRight0(p palette, parts tuiMastheadParts, emailText string) (string, int) {
	if emailText == "" {
		return parts.langChip, 0
	}
	emailPart := p.Blue + "●" + p.Reset + " " + p.secondary() + emailText + p.Reset
	right0 := emailPart + " " + parts.langChip
	return right0, visibleWidth(right0) - visibleWidth(parts.langChip)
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
			right0 += " " + parts.langChip
			return right0, visibleWidth(right0) - visibleWidth(parts.langChip)
		}
		return right0, -1
	}
	if state != nil && state.active != "" {
		return tuiDesktopMastheadEmailRight0(p, parts, tuiText(state.active))
	}
	emailPart := muted + tuiT(parts.lang, "local") + p.Reset
	right0 := emailPart + " " + parts.langChip
	return right0, visibleWidth(right0) - visibleWidth(parts.langChip)
}

type desktopMastheadLayout struct {
	left0, left1, brandOnly, right0 string
	tabGap, tabsStr                 string
	tabWidths                       []int
	totalTabW                       int
	labelMode                       tuiTabLabelMode
	langStartOffset                 int
	minGap                          int
	compactArch                     bool
	verMovedToRow1                  bool
}

func tuiDesktopBrandSpan(l desktopMastheadLayout) int {
	span := visibleWidth(l.left0)
	if w1 := visibleWidth(l.left1); !l.verMovedToRow1 && w1 > span {
		span = w1
	}
	return span
}

func tuiDesktopMastheadFits(g tuiGeometry, l desktopMastheadLayout) bool {
	return tuiDesktopBrandSpan(l)+l.minGap+l.totalTabW+2+visibleWidth(l.right0) <= g.contentWidth
}

func tuiFitDesktopMasthead(p palette, state *tuiState, g tuiGeometry, parts tuiMastheadParts, arch [2]string, wordmark string, layout desktopMastheadLayout) desktopMastheadLayout {
	origLeft0, origLeft1, origBrandOnly := layout.left0, layout.left1, layout.brandOnly
	origRight0, origLangOffset := layout.right0, layout.langStartOffset

	setTabVariant := func(l *desktopMastheadLayout, mode tuiTabLabelMode, gap string) {
		if l.labelMode == mode && l.tabGap == gap && l.tabsStr != "" {
			return
		}
		l.labelMode = mode
		l.tabGap = gap
		l.tabsStr, l.tabWidths, l.totalTabW = tuiBuildMastheadTabs(p, state, parts.tabs, parts.activeIdx, mode, gap)
	}
	fitTabVariants := func(l *desktopMastheadLayout, modes []tuiTabLabelMode, gaps ...string) bool {
		for _, mode := range modes {
			for _, gap := range gaps {
				setTabVariant(l, mode, gap)
				if tuiDesktopMastheadFits(g, *l) {
					return true
				}
			}
		}
		return false
	}
	defaultGaps := []string{" ", ""}
	if g.contentWidth < 76 {
		defaultGaps = []string{""}
	}

	// Prefer full labels, then short labels (first at normal brand spacing, then tightened brand
	// spacing) before trimming email down to local-part.
	muted := p.muted()
	subtitle := muted + tuiT(parts.lang, "subtitle") + p.Reset
	tightLeft0 := arch[0] + " " + wordmark + " " + parts.verStr + parts.updStr
	tightLeft1 := arch[1] + " " + subtitle
	for _, mode := range []tuiTabLabelMode{tabLabelFull, tabLabelShort} {
		layout.left0, layout.left1, layout.minGap = origLeft0, origLeft1, 2
		if fitTabVariants(&layout, []tuiTabLabelMode{mode}, defaultGaps...) {
			return layout
		}
		layout.left0, layout.left1, layout.minGap = tightLeft0, tightLeft1, 1
		if fitTabVariants(&layout, []tuiTabLabelMode{mode}, "") {
			return layout
		}
	}

	// Stage C: Try email local-part before '@' cleanly (zero ellipsis) with full/short tab labels.
	refreshing := state != nil && state.refreshing
	localRight0, localOffset := "", -1
	hasLocal := false
	if !refreshing && state != nil && state.active != "" {
		if local, _, hasAt := strings.Cut(tuiText(state.active), "@"); hasAt && local != "" && local != tuiText(state.active) {
			localRight0, localOffset = tuiDesktopMastheadEmailRight0(p, parts, local)
			hasLocal = true
			layout.left0, layout.left1, layout.minGap = origLeft0, origLeft1, 2
			layout.right0, layout.langStartOffset = localRight0, localOffset
			if fitTabVariants(&layout, []tuiTabLabelMode{tabLabelFull, tabLabelShort}, defaultGaps...) {
				return layout
			}
		}
	}

	// Stage D: Tight terminals fall back to icon-only tabs, preserving brand + email via progressive degradation.
	layout.left0, layout.left1, layout.brandOnly = origLeft0, origLeft1, origBrandOnly
	layout.right0, layout.langStartOffset = origRight0, origLangOffset
	layout.minGap = 2
	if fitTabVariants(&layout, []tuiTabLabelMode{tabLabelIcon}, defaultGaps...) {
		return layout
	}
	if hasLocal {
		layout.right0, layout.langStartOffset = localRight0, localOffset
		if fitTabVariants(&layout, []tuiTabLabelMode{tabLabelIcon}, defaultGaps...) {
			return layout
		}
	}

	// Simplify right session slot (drop email/LOCAL, or shorten syncing indicator).
	if refreshing {
		for _, r0 := range []string{
			p.Blue + p.Bold + "◇ " + tuiT(parts.lang, "syncing") + p.Reset,
			p.Blue + p.Bold + "◇" + p.Reset,
		} {
			layout.right0 = r0
			layout.langStartOffset = -1
			if fitTabVariants(&layout, []tuiTabLabelMode{tabLabelIcon}, defaultGaps...) {
				return layout
			}
		}
	} else {
		layout.right0 = parts.langChip
		layout.langStartOffset = 0
		if fitTabVariants(&layout, []tuiTabLabelMode{tabLabelIcon}, defaultGaps...) {
			return layout
		}
	}

	return tuiFitDesktopMastheadNarrowBrand(p, state, g, parts, arch, wordmark, layout)
}

func tuiFitDesktopMastheadNarrowBrand(p palette, state *tuiState, g tuiGeometry, parts tuiMastheadParts, arch [2]string, wordmark string, layout desktopMastheadLayout) desktopMastheadLayout {
	// Step 4: Tighten brand internal gaps and minGap (2 -> 1), keeping left subtitle down to 80 cols.
	muted := p.muted()
	subtitle := muted + tuiT(parts.lang, "subtitle") + p.Reset
	layout.left0 = arch[0] + " " + wordmark + " " + parts.verStr + parts.updStr
	layout.left1 = arch[1] + " " + subtitle
	layout.minGap = 1
	layout.labelMode = tabLabelIcon
	if layout.tabGap != "" {
		layout.tabGap = ""
		layout.tabsStr, layout.tabWidths, layout.totalTabW = tuiBuildMastheadTabs(p, state, parts.tabs, parts.activeIdx, layout.labelMode, layout.tabGap)
	}
	if tuiDesktopMastheadFits(g, layout) {
		return layout
	}

	// Step 5: Drop update badge from row 0 before breaking the two-row Switchtrack logo.
	if parts.updStr != "" {
		layout.left0 = arch[0] + " " + wordmark + " " + parts.verStr
		if tuiDesktopMastheadFits(g, layout) {
			return layout
		}
	}

	// Step 6: Drop subtitle cleanly while keeping full 2-row Switchtrack logo.
	layout.left1 = arch[1]
	if tuiDesktopMastheadFits(g, layout) {
		return layout
	}

	// Step 7: Switch to single-row compact Switchtrack mark (clear left1/brandOnly -> zero double logo).
	layout.compactArch = true
	layout.left0 = tuiCompactArch(p) + " " + wordmark + " " + parts.verStr
	layout.left1 = ""
	layout.brandOnly = ""
	if tuiDesktopMastheadFits(g, layout) {
		return layout
	}

	// Step 8: Move version onto row 1 at the narrowest desktop widths (68..73 cols).
	layout.left0 = tuiCompactArch(p) + " " + wordmark
	layout.left1 = parts.verStr
	layout.verMovedToRow1 = true
	return layout
}

func (a *Application) tuiDesktopMasthead(state *tuiState, g tuiGeometry, parts tuiMastheadParts, rows []string) ([]string, []tuiHit) {
	p := a.p
	muted := p.muted()
	arch := tuiArchLogo(p)
	wordmark := tuiWordmark(p)
	right0, langStartOffset := tuiDesktopMastheadRight0(p, state, g, parts)

	tabGap := " "
	if g.contentWidth < 76 {
		tabGap = ""
	}
	tabsStr, tabWidths, totalTabW := tuiBuildMastheadTabs(p, state, parts.tabs, parts.activeIdx, tabLabelFull, tabGap)
	fit := tuiFitDesktopMasthead(p, state, g, parts, arch, wordmark, desktopMastheadLayout{
		left0:           arch[0] + "  " + wordmark + "  " + parts.verStr + parts.updStr,
		left1:           arch[1] + "  " + muted + tuiT(parts.lang, "subtitle") + p.Reset,
		brandOnly:       arch[1],
		right0:          right0,
		tabGap:          tabGap,
		tabsStr:         tabsStr,
		tabWidths:       tabWidths,
		totalTabW:       totalTabW,
		labelMode:       tabLabelFull,
		langStartOffset: langStartOffset,
		minGap:          2,
	})

	left0W := visibleWidth(fit.left0)
	brandSpan := tuiDesktopBrandSpan(fit)
	right0W := visibleWidth(fit.right0)
	centerX := (g.contentWidth - fit.totalTabW) / 2
	minLeft := maxInt(left0W, brandSpan) + fit.minGap
	maxRight := g.contentWidth - right0W - 2 - fit.totalTabW
	tabX := maxInt(minLeft, minInt(maxRight, centerX))

	var row0, row1 string
	var hits []tuiHit
	if tabX+fit.totalTabW+2 <= g.contentWidth-right0W && tabX >= left0W+fit.minGap {
		gapLeft := tabX - left0W
		gapRight := g.contentWidth - tabX - fit.totalTabW - right0W
		row0 = fit.left0 + strings.Repeat(" ", gapLeft) + fit.tabsStr + strings.Repeat(" ", gapRight) + fit.right0

		actX := tabX
		for i := 0; i < parts.activeIdx; i++ {
			actX += fit.tabWidths[i] + len(fit.tabGap)
		}
		row1 = mastheadUnderlineRow(p, parts.lang, state, mastheadRow1{
			left: fit.left1, brandOnly: fit.brandOnly, verOnRow1: fit.verMovedToRow1,
			tabX: tabX, minGap: fit.minGap,
			actX: actX, actW: fit.tabWidths[parts.activeIdx], width: g.contentWidth,
			now: a.renderTime(),
		})
		hits = append(hits, tuiMastheadTabHits(g, parts.startRow, tabX, len(fit.tabGap), parts.tabs, nil, fit.tabWidths)...)
	} else {
		// Tight fallback (<68 cols): keep brand + version left, right chip intact.
		if left0W+1+right0W > g.contentWidth {
			fit.right0 = truncateVisible(fit.right0, maxInt(1, g.contentWidth-left0W-1), p)
		}
		if plainChip := stripEscapes(parts.langChip); plainChip != "" && strings.Contains(stripEscapes(fit.right0), plainChip) {
			fit.langStartOffset = visibleWidth(fit.right0) - visibleWidth(parts.langChip)
		} else {
			fit.langStartOffset = -1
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
