package hudstudio

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

// Render draws the full-screen synchronized TUI frame and returns the ANSI byte string.
func (m *Model) Render() string {
	g := m.computeGeom()
	st := hud.ResolveThemeStyles(m.EffectivePreviewTheme(), m.colorEnabled())

	m.tabHits = m.tabHits[:0]
	m.actionHits = m.actionHits[:0]
	m.itemHits = m.itemHits[:0]

	lines := make([]string, 0, g.rows)
	if g.workbench {
		lines = append(lines, m.renderWorkbenchCanvas(g, st)...)
	} else {
		lines = append(lines, m.renderMasthead(g, st)...)
		stageTopY := len(lines) + 1
		stage := m.renderStageCard(g.contentW, stageTopY, g.sidePad+1, st)
		for _, sl := range stage {
			lines = append(lines, g.padRow(sl, st))
		}
		if g.stageAirH > 0 {
			lines = append(lines, "")
		}
		bodyTopY := len(lines) + 1
		var body []string
		if m.activeView == ViewCards {
			body = m.renderCardsBody(g.contentW, g.bodyH, g.sidePad+1, bodyTopY, st)
		} else {
			body = m.renderWorkspaceSplit(g.contentW, g.bodyH, g.sidePad+1, bodyTopY, g.splitBody, st)
		}
		for _, bl := range body {
			lines = append(lines, g.padRow(bl, st))
		}
	}

	lines = append(lines, m.renderFooter(g, st)...)
	if len(lines) > g.rows {
		lines = lines[:g.rows]
	}

	if m.showHelp {
		lines = m.overlayHelpModal(lines, g.cols, st)
	} else if m.confirmQuit && g.rows >= 14 {
		lines = m.overlayQuitModal(lines, g.cols, st)
	}

	var b strings.Builder
	b.Grow(g.cols * g.rows * 2)
	b.WriteString("\x1b[?2026h") // Synchronized output begin
	if m.needsFullClear {
		b.WriteString("\x1b[2J")
		m.needsFullClear = false
	}
	b.WriteString("\x1b[H")
	for i, line := range lines {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(hud.HardTruncateANSI(line, g.cols, st.ColorEnabled))
		b.WriteString("\x1b[K")
	}
	b.WriteString("\x1b[?2026l") // Synchronized output end
	return b.String()
}

// renderWorkspaceSplit renders either a 2-column (Master Card + Live Inspector) or single framed Master Card.
func (m *Model) renderWorkspaceSplit(width, height, leftCol, topRow int, split bool, st hud.ThemeStyles) []string {
	if height <= 2 {
		return m.renderRawListLines(width, height, leftCol, topRow, st)
	}
	if !split {
		return m.renderMasterCard(width, height, leftCol, topRow, st)
	}

	gap := 2
	leftW := (width - gap) * 57 / 100
	if leftW < 46 {
		leftW = 46
	}
	rightW := width - gap - leftW
	if rightW < 34 {
		return m.renderMasterCard(width, height, leftCol, topRow, st)
	}

	leftPanel := m.renderMasterCard(leftW, height, leftCol, topRow, st)
	rightPanel := m.renderInspectorPanel(rightW, height, st)
	return joinColumns(leftPanel, leftW, rightPanel, rightW, gap, st)
}

func (m *Model) renderMasterCard(width, height, leftCol, topRow int, st hud.ThemeStyles) []string {
	innerW := maxInt(10, width-4)
	innerH := maxInt(1, height-2)

	// Filter out read-only doctor info items from Setup list when the right Inspector already displays Doctor.
	items := m.masterVisibleItems()
	selectableCount := 0
	for _, entry := range items {
		if entry.item.selectable() {
			selectableCount++
		}
	}
	body := m.renderListViewport(items, innerW, innerH, leftCol+2, topRow+1, st)

	title, badge := m.masterCardTitle(selectableCount, st)
	return renderCard(title, badge, body, width, height, false, st)
}

func (m *Model) renderRawListLines(width, height, leftCol, topRow int, st hud.ThemeStyles) []string {
	items := m.masterVisibleItems()
	return m.renderListViewport(items, width, height, leftCol, topRow, st)
}

type indexedItem struct {
	idx  int
	item tabItem
}

func (m *Model) masterVisibleItems() []indexedItem {
	g := m.computeGeom()
	hideDoctorInline := m.activeTab == TabSetup && g.splitBody
	out := make([]indexedItem, 0, len(m.items))
	skipDoctor := false
	for i, it := range m.items {
		if hideDoctorInline && it.kind == itemHeader && it.label == "Doctor Diagnostics" {
			skipDoctor = true
			continue
		}
		if skipDoctor && it.kind == itemInfo {
			continue
		}
		out = append(out, indexedItem{idx: i, item: it})
	}
	return out
}

func (m *Model) masterCardTitle(count int, st hud.ThemeStyles) (string, string) {
	switch m.activeTab {
	case TabThemes:
		if m.themeFilter != "" {
			return "THEMES", st.Cyan + fmt.Sprintf("filter:%q", m.themeFilter) + st.Reset
		}
		return "THEMES", st.Dim + fmt.Sprintf("%d palettes", count) + st.Reset
	case TabLayouts:
		return "LAYOUT GALLERY", st.Dim + "8 presets + custom" + st.Reset
	case TabCompose:
		return "WIDGET SLOTS", st.Dim + "Row 1–3 · L/C/R" + st.Reset
	case TabStyle:
		return "STYLE & CHROME", st.Dim + "←→ cycle · Space toggle" + st.Reset
	case TabWidgets:
		return "TELEMETRY WIDGETS", st.Dim + "Space toggle" + st.Reset
	default:
		return "SETUP & REALTIME", st.Dim + "Enter run · ←→ tune" + st.Reset
	}
}

func (m *Model) renderListViewport(items []indexedItem, width, height, leftCol, topRow int, st hud.ThemeStyles) []string {
	cur := m.cursors[m.activeTab]
	curPos := 0
	for p, it := range items {
		if it.idx == cur {
			curPos = p
			break
		}
	}

	scroll := m.scrolls[m.activeTab]
	if scroll > maxInt(0, len(items)-height) {
		scroll = maxInt(0, len(items)-height)
	}
	if curPos < scroll {
		scroll = curPos
		if scroll > 0 && items[scroll-1].item.kind == itemHeader {
			scroll--
		}
	} else if curPos >= scroll+height {
		scroll = curPos - height + 1
	}
	m.scrolls[m.activeTab] = scroll

	showScroll := len(items) > height && width >= 28
	rowW := width
	if showScroll {
		rowW = width - 2
	}

	out := make([]string, height)
	for r := 0; r < height; r++ {
		pos := scroll + r
		if pos < 0 || pos >= len(items) {
			out[r] = ""
			continue
		}
		entry := items[pos]
		if entry.item.selectable() {
			m.itemHits = append(m.itemHits, itemHit{
				index: entry.idx,
				x1:    leftCol,
				x2:    leftCol + rowW - 1,
				y1:    topRow + r,
				y2:    topRow + r,
			})
		}
		line := m.renderItemLine(entry.item, entry.idx == cur, rowW, st)
		if showScroll {
			sb := m.scrollbarChar(r, height, scroll, len(items))
			sbCol := st.Track
			if sb == "┃" {
				sbCol = st.Cyan
			}
			line = fitWidthANSI(line, rowW, st) + " " + sbCol + sb + st.Reset
		}
		out[r] = line
	}
	return out
}

func (m *Model) scrollbarChar(row, height, scroll, total int) string {
	if total <= height || height <= 0 {
		return " "
	}
	thumbSize := maxInt(1, (height*height)/total)
	maxScroll := total - height
	thumbTop := (scroll * (height - thumbSize)) / maxInt(1, maxScroll)
	if row >= thumbTop && row < thumbTop+thumbSize {
		return "┃"
	}
	return "│"
}

func (m *Model) renderItemLine(it tabItem, selected bool, width int, st hud.ThemeStyles) string {
	if it.kind == itemHeader {
		title := strings.ToUpper(it.label)
		if idx := strings.Index(title, " ("); idx > 0 && hud.DisplayWidth(title) > width-6 {
			title = title[:idx]
		}
		label := st.CyanBold + title + st.Reset
		rem := width - visibleWidthANSI(label) - 1
		if rem > 2 {
			col := st.Dim
			if st.Track != "" && !st.ANSI16 {
				col = st.Track
			}
			return label + " " + col + strings.Repeat("─", rem) + st.Reset
		}
		return label
	}

	if it.kind == itemInfo {
		return "  " + st.Muted + hud.ClipText(it.label, maxInt(8, width-2)) + st.Reset
	}

	rail := "  "
	if selected {
		rail = st.CyanBold + "┃ " + st.Reset
	}

	var row string
	switch it.kind {
	case itemTheme:
		row = m.renderThemeRow(it, selected, width, rail, st)
	case itemLayout:
		row = m.renderLayoutRow(it, selected, width, rail, st)
	case itemComposeSlot:
		row = m.renderComposeSlotRow(it, selected, width, rail, st)
	case itemComposeAdd:
		left := rail + st.GreenBold + "+ " + st.Reset + st.Text + it.label + st.Reset
		row = padBetweenANSI(left, st.Dim+"Enter add"+st.Reset, width, st)
	default:
		row = m.renderControlRow(it, selected, width, rail, st)
	}

	return m.applySelectionStyle(row, selected, width, st)
}

func (m *Model) renderControlRow(it tabItem, selected bool, width int, rail string, st hud.ThemeStyles) string {
	labelStyle := st.Text
	if selected {
		labelStyle = st.TextBold
	}
	switch it.kind {
	case itemToggle:
		on := it.getBool(&m.draft)
		if !on && !selected {
			labelStyle = st.Muted
		}
		return padBetweenANSI(rail+labelStyle+it.label+st.Reset, renderTogglePill(on, st), width, st)
	case itemCycle:
		val := it.getStr(&m.draft)
		label, sample := findCycleOption(it.options, val)
		stepper := st.OrangeBold + "◂ " + label + " ▸" + st.Reset
		if sample != "" && width >= 54 {
			stepper = st.Cyan + sample + st.Reset + "  " + stepper
		}
		return padBetweenANSI(rail+labelStyle+it.label+st.Reset, stepper, width, st)
	case itemIntRange:
		val := it.getInt(&m.draft)
		return padBetweenANSI(rail+labelStyle+it.label+st.Reset, st.OrangeBold+"◂ "+strconv.Itoa(val)+"% ▸"+st.Reset, width, st)
	case itemPreset:
		return rail + st.PurpleBold + "◆ " + st.Reset + labelStyle + it.label + st.Reset
	case itemAction:
		left := rail + st.CyanBold + "▸ " + st.Reset + labelStyle + it.label + st.Reset
		if it.badge != "" && visibleWidthANSI(left)+hud.DisplayWidth(it.badge)+3 <= width {
			return padBetweenANSI(left, st.Dim+it.badge+st.Reset, width, st)
		}
		return left
	case itemPreviewSource:
		val := "Live (CWD + swap)"
		if m.previewSource == PreviewDemo {
			val = "Demo Fixture"
		}
		return padBetweenANSI(rail+labelStyle+it.label+st.Reset, st.Cyan+"◂ "+val+" ▸"+st.Reset, width, st)
	case itemPreviewState:
		return padBetweenANSI(rail+labelStyle+it.label+st.Reset, st.Cyan+"◂ "+m.previewState+" ▸"+st.Reset, width, st)
	case itemPreviewWidth:
		wLabel := "Auto"
		if m.previewWidth > 0 {
			wLabel = strconv.Itoa(m.previewWidth) + " cols"
		}
		return padBetweenANSI(rail+labelStyle+it.label+st.Reset, st.Cyan+"◂ "+wLabel+" ▸"+st.Reset, width, st)
	}
	return rail + labelStyle + it.label + st.Reset
}

func renderTogglePill(on bool, st hud.ThemeStyles) string {
	if !st.ColorEnabled {
		if on {
			return "[ ON]"
		}
		return "[OFF]"
	}
	if on {
		if st.SwapPillBg != "" && !st.ANSI16 {
			return st.SwapPillBg + st.GreenBold + " ● ON  " + st.Reset
		}
		return st.GreenBold + "● ON " + st.Reset
	}
	if st.BarBg != "" && !st.ANSI16 {
		return st.BarBg + st.Dim + " ○ OFF " + st.Reset
	}
	return st.Dim + "○ OFF" + st.Reset
}

func (m *Model) renderThemeRow(it tabItem, selected bool, width int, rail string, st hud.ThemeStyles) string {
	isDraft := m.draft.Theme == it.value
	isSaved := m.saved.Theme == it.value

	mark := st.Dim + "·" + st.Reset
	if isDraft {
		mark = st.GreenBold + "●" + st.Reset
	} else if isSaved {
		mark = st.Amber + "*" + st.Reset
	}

	nameW := 18
	if width < 38 {
		nameW = 14
	}
	nameText := hud.ClipText(it.label, nameW)
	padName := strings.Repeat(" ", maxInt(1, nameW-hud.DisplayWidth(nameText)))
	nameStyle := st.Text
	if selected {
		nameStyle = st.TextBold
	}

	var left strings.Builder
	left.WriteString(rail)
	left.WriteString(mark + " ")
	left.WriteString(nameStyle + nameText + st.Reset + padName)

	// Show live 4-dot palette swatch directly in the row; show full gauge sample only on wide single-pane rows.
	previewTheme := it.value
	if previewTheme == "" {
		previewTheme = hud.ResolveAutoThemeName(m.opts.Getenv)
	}
	if st.ColorEnabled && width >= 34 {
		pst := hud.ResolveThemeStyles(previewTheme, true)
		left.WriteString(pst.Orange + "●" + pst.Cyan + "●" + pst.Green + "●" + pst.Purple + "●" + st.Reset)
	}
	if width >= 82 {
		left.WriteString("  " + hud.SamplePreviewStyled(previewTheme, m.draft.EffectiveGaugeStyle(), m.draft.EffectivePillStyle(), m.colorEnabled()))
	}

	if it.badge != "" && width >= 46 {
		return padBetweenANSI(left.String(), st.Dim+it.badge+st.Reset, width, st)
	}
	return left.String()
}

func (m *Model) renderLayoutRow(it tabItem, selected bool, width int, rail string, st hud.ThemeStyles) string {
	isDraft := string(m.draft.EffectiveLayoutID()) == it.value
	isSaved := string(m.saved.EffectiveLayoutID()) == it.value

	mark := st.Dim + "·" + st.Reset
	if isDraft {
		mark = st.GreenBold + "●" + st.Reset
	} else if isSaved {
		mark = st.Amber + "*" + st.Reset
	}

	labelStyle := st.Text
	if selected {
		labelStyle = st.TextBold
	}
	left := rail + mark + " " + labelStyle + it.label + st.Reset
	if it.badge != "" && width >= 44 {
		return padBetweenANSI(left, st.Cyan+it.badge+st.Reset, width, st)
	}
	return left
}

func (m *Model) renderComposeSlotRow(it tabItem, selected bool, width int, rail string, st hud.ThemeStyles) string {
	zoneCol := st.CyanBold
	zoneText := "LEFT  "
	switch it.zone {
	case zoneCenterIdx:
		zoneCol = st.PurpleBold
		zoneText = "CENTER"
	case zoneRightIdx:
		zoneCol = st.OrangeBold
		zoneText = "RIGHT "
	}
	zoneBadge := zoneCol + "[" + zoneText + "]" + st.Reset
	if st.ColorEnabled && st.KeyBg != "" && !st.ANSI16 {
		zoneBadge = st.KeyBg + zoneCol + " " + zoneText + " " + st.Reset
	}

	labelStyle := st.Text
	if selected {
		labelStyle = st.TextBold
	}
	left := rail + zoneBadge + " " + labelStyle + it.label + st.Reset
	if selected && width >= 56 {
		return padBetweenANSI(left, st.Dim+"←→ zone · [] · m"+st.Reset, width, st)
	}
	return left
}

func (m *Model) applySelectionStyle(row string, selected bool, width int, st hud.ThemeStyles) string {
	if !selected || !st.ColorEnabled {
		return row
	}
	fitted := fitWidthANSI(row, width, st)
	if st.ANSI16 {
		return "\x1b[7m" + strings.ReplaceAll(fitted, st.Reset, st.Reset+"\x1b[7m") + st.Reset
	}
	if st.WorkPillBg == "" {
		return fitted
	}
	return paintSurface(fitted, st.WorkPillBg, st)
}

func (m *Model) overlayHelpModal(base []string, cols int, st hud.ThemeStyles) []string {
	rows := []string{
		st.CyanBold + "NAVIGATION" + st.Reset,
		"  " + formatKeycap("Tab / 1-6", "Switch tab", true, st) + "       " + formatKeycap("v", "Cycle view (3 layouts)", true, st),
		"  " + formatKeycap("↑↓ / jk", "Move cursor", false, st) + "        " + formatKeycap("←→ / hl", "Cycle / zone / grid", false, st),
		"  " + formatKeycap("Enter / Space", "Select / toggle", false, st) + "  " + formatKeycap("/", "Search themes", false, st),
		"",
		st.CyanBold + "LIVE PREVIEW & COMPOSER" + st.Reset,
		"  " + formatKeycap("p / a / w", "Source · State · Width", false, st) + "  " + formatKeycap("e", "Edit in Compose", true, st),
		"  " + formatKeycap("[] / m / ⌫", "Reorder · Next Row · Remove widget", false, st),
		"",
		st.CyanBold + "CONFIG" + st.Reset,
		"  " + formatKeycap("s / ^S", "Save config", true, st) + "   " + formatKeycap("r", "Reset", false, st) + "   " + formatKeycap("u", "Undo", false, st) + "   " + formatKeycap("q", "Quit", false, st),
	}

	boxW := minInt(74, maxInt(18, cols-4))
	if boxW > cols {
		boxW = cols
	}
	boxH := len(rows) + 4
	if boxH > len(base) {
		boxH = len(base)
	}
	body := make([]string, 0, len(rows)+2)
	body = append(body, rows...)
	body = append(body, "", st.Dim+"Press Esc, Enter, or ? to close"+st.Reset)
	dialog := renderCard("KEYBOARD SHORTCUTS", st.OrangeBold+"STUDIO HELP"+st.Reset, body, boxW, boxH, true, st)
	return overlayCenteredDialog(base, dialog, cols, st)
}

func (m *Model) overlayQuitModal(base []string, cols int, st hud.ThemeStyles) []string {
	body := []string{
		st.AmberBold + "You have unsaved Studio changes." + st.Reset,
		st.Muted + "Save them to ~/.config/agy-statusline/config.json before exiting?" + st.Reset,
		"",
		formatKeycap("s", "Save & Quit", true, st) + "   " + formatKeycap("q", "Discard & Quit", false, st) + "   " + formatKeycap("Esc", "Stay", false, st),
	}
	boxW := minInt(66, maxInt(18, cols-4))
	if boxW > cols {
		boxW = cols
	}
	dialog := renderCard("UNSAVED CHANGES", st.AmberBold+"CONFIRM"+st.Reset, body, boxW, len(body)+2, true, st)
	return overlayCenteredDialog(base, dialog, cols, st)
}
