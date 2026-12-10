package hudstudio

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

// renderWorkbenchCanvas renders the Left-Rail IDE Console view (Sidebar + Right Stage & Workspace).
func (m *Model) renderWorkbenchCanvas(g frameGeom, st hud.ThemeStyles) []string {
	totalH := g.stageH + g.stageAirH + g.bodyH
	rightW := g.contentW - workbenchSidebarW - 2

	// Build Left Sidebar (full height above footer).
	sideLines := m.renderWorkbenchSidebar(workbenchSidebarW, totalH, g.sidePad+1, 1, st)

	// Build Right Column: Stage Card + optional air row + Workspace Body.
	rightLeftCol := g.sidePad + workbenchSidebarW + 3 // 1-based X of right column
	stageLines := m.renderStageCard(rightW, 1, rightLeftCol, st)
	bodyTopY := 1 + len(stageLines) + g.stageAirH
	bodyLines := m.renderWorkspaceSplit(rightW, g.bodyH, rightLeftCol, bodyTopY, g.splitBody, st)

	rightCol := make([]string, 0, totalH)
	rightCol = append(rightCol, stageLines...)
	if g.stageAirH > 0 {
		rightCol = append(rightCol, "")
	}
	rightCol = append(rightCol, bodyLines...)

	joined := joinColumns(sideLines, workbenchSidebarW, rightCol, rightW, 2, st)
	out := make([]string, len(joined))
	for i, ln := range joined {
		out[i] = g.padRow(ln, st)
	}
	return out
}

func (m *Model) renderWorkbenchSidebar(width, height, leftCol, topRow int, st hud.ThemeStyles) []string {
	innerW := maxInt(8, width-4)
	var body []string

	// Brand mark inside sidebar
	body = append(body, st.OrangeBold+"⬢ agy-statusline"+st.Reset)
	ver := "studio"
	if m.opts.Version != "" {
		ver = "studio · v" + m.opts.Version
	}
	body = append(body, st.Dim+hud.ClipText(ver, innerW)+st.Reset)
	body = append(body, inspectorRule(innerW, st))
	body = append(body, st.Dim+"WORKSPACE"+st.Reset)

	// Navigation rows (1-6) with exact mouse hitboxes
	for i := TabID(0); i < tabCount; i++ {
		rowY := topRow + 1 + len(body) // +1 for card top border
		m.tabHits = append(m.tabHits, tabBounds{
			tab:    i,
			startX: leftCol + 1,
			endX:   leftCol + width - 2,
			startY: rowY,
			endY:   rowY,
		})
		title := tabTitles[i]
		if i == m.activeTab {
			row := st.CyanBold + "┃ " + st.TextBold + hud.ClipText(title, innerW-2) + st.Reset
			body = append(body, paintSurfaceRow(row, innerW, st.WorkPillBg, st))
		} else {
			body = append(body, "  "+st.Muted+hud.ClipText(title, innerW-2)+st.Reset)
		}
	}

	body = append(body, "", inspectorRule(innerW, st))
	body = append(body, st.Dim+"ACTIVE DRAFT"+st.Reset)
	themeName := m.draft.Theme
	if themeName == "" {
		themeName = "auto"
	}
	body = append(body,
		padBetweenANSI(st.Dim+"Theme"+st.Reset, st.Cyan+hud.ClipText(themeName, innerW-7)+st.Reset, innerW, st),
		padBetweenANSI(st.Dim+"Layout"+st.Reset, st.Purple+hud.ClipText(string(m.draft.EffectiveLayoutID()), innerW-8)+st.Reset, innerW, st),
		padBetweenANSI(st.Dim+"Status"+st.Reset, m.renderCompactStatusText(st), innerW, st),
	)

	// Clickable View Switcher button at bottom of sidebar if vertical room allows.
	if len(body)+3 <= height-2 {
		body = append(body, "", inspectorRule(innerW, st))
		viewRowY := topRow + 1 + len(body)
		m.actionHits = append(m.actionHits, actionHit{
			action: "cycle-view",
			x1:     leftCol + 1,
			x2:     leftCol + width - 2,
			y1:     viewRowY,
			y2:     viewRowY,
		})
		body = append(body, formatKeycap("v", "Workbench", true, st))
	}

	return renderCard("STUDIO", "", body, width, height, false, st)
}

func (m *Model) renderCompactStatusText(st hud.ThemeStyles) string {
	if m.IsDirty() {
		return st.AmberBold + "● Dirty" + st.Reset
	}
	return st.GreenBold + "✓ Saved" + st.Reset
}

// isCardGridTab reports whether the active tab renders as a 2D card gallery in ViewCards mode.
func (m *Model) isCardGridTab() bool {
	if m.activeView != ViewCards {
		return false
	}
	return m.activeTab == TabThemes || m.activeTab == TabLayouts || m.activeTab == TabWidgets
}

func (m *Model) cardGridCols(width int) int {
	if m.activeTab == TabWidgets {
		if width >= 76 {
			return 2
		}
		return 1
	}
	if width >= 114 {
		return 3
	}
	if width >= 66 {
		return 2
	}
	return 1
}

// selectableCardIndices returns the slice of m.items indices that are selectable cards.
func (m *Model) selectableCardIndices() []int {
	out := make([]int, 0, len(m.items))
	for i, it := range m.items {
		if it.selectable() {
			out = append(out, i)
		}
	}
	return out
}

// renderCardsBody renders the Visual Card Gallery view for Themes, Layouts, and Widgets
// (and falls back to clean 2-column Atelier panels for Compose, Style, and Setup).
func (m *Model) renderCardsBody(width, height, leftCol, topRow int, st hud.ThemeStyles) []string {
	if !m.isCardGridTab() || height < 6 || width < 58 {
		split := width >= 86 && height >= 7
		return m.renderWorkspaceSplit(width, height, leftCol, topRow, split, st)
	}

	cols := m.cardGridCols(width)
	tileH := 4 // ╭─╮ + 2 inner lines + ╰─╯
	if m.activeTab == TabWidgets {
		tileH = 3 // ╭─╮ + 1 inner line + ╰─╯
	}
	indices := m.selectableCardIndices()
	if len(indices) == 0 {
		return renderCard(strings.ToUpper(tabShortTitles[m.activeTab]), "", []string{st.Muted + "No matching items." + st.Reset}, width, height, false, st)
	}

	// Find focused card ordinal to center/scroll visible tile rows cleanly.
	curItem := m.cursors[m.activeTab]
	focusPos := 0
	for i, idx := range indices {
		if idx == curItem {
			focusPos = i
			break
		}
	}
	totalRows := (len(indices) + cols - 1) / cols
	headerH := 1
	availH := maxInt(tileH, height-headerH)
	visTileRows := maxInt(1, availH/tileH)

	focusRow := focusPos / cols
	startRow := 0
	if focusRow >= visTileRows {
		startRow = focusRow - visTileRows + 1
	}
	if startRow+visTileRows > totalRows {
		startRow = maxInt(0, totalRows-visTileRows)
	}

	// Header strip with count + pagination indicator.
	secTitle := st.CyanBold + strings.ToUpper(tabShortTitles[m.activeTab]) + " GALLERY" + st.Reset +
		st.Dim + fmt.Sprintf("  (%d items · %d-col grid · ←→↑↓ navigate)", len(indices), cols) + st.Reset
	pageInfo := st.Dim + fmt.Sprintf("Row %d/%d", focusRow+1, totalRows) + st.Reset
	out := make([]string, 0, height)
	out = append(out, padBetweenANSI(secTitle, pageInfo, width, st))

	gap := 2
	tileW := (width - gap*(cols-1)) / cols
	for r := startRow; r < totalRows && len(out)+tileH <= height; r++ {
		out = append(out, m.renderCardGridRow(indices, r, cols, curItem, width, tileW, tileH, gap, leftCol, topRow+len(out), st)...)
	}

	for len(out) < height {
		out = append(out, "")
	}
	return out[:height]
}

func (m *Model) renderCardGridRow(indices []int, rowIdx, cols, curItem, width, tileW, tileH, gap, leftCol, rowY int, st hud.ThemeStyles) []string {
	rowTiles := make([][]string, 0, cols)
	for c := 0; c < cols; c++ {
		pos := rowIdx*cols + c
		if pos >= len(indices) {
			rowTiles = append(rowTiles, make([]string, tileH))
			continue
		}
		itemIdx := indices[pos]
		tile := m.renderGalleryTile(m.items[itemIdx], itemIdx == curItem, tileW, tileH, st)
		rowTiles = append(rowTiles, tile)

		tileX := leftCol + c*(tileW+gap)
		m.itemHits = append(m.itemHits, itemHit{
			index: itemIdx, x1: tileX, x2: tileX + tileW - 1, y1: rowY, y2: rowY + tileH - 1,
		})
	}

	rows := make([]string, 0, tileH)
	for lineIdx := 0; lineIdx < tileH; lineIdx++ {
		var line strings.Builder
		for c := 0; c < cols; c++ {
			if c > 0 {
				line.WriteString(strings.Repeat(" ", gap))
			}
			line.WriteString(fitWidthANSI(rowTiles[c][lineIdx], tileW, st))
		}
		rows = append(rows, fitWidthANSI(line.String(), width, st))
	}
	return rows
}

func (m *Model) renderGalleryTile(it tabItem, selected bool, w, h int, st hud.ThemeStyles) []string {
	innerW := maxInt(8, w-4)
	switch it.kind {
	case itemTheme:
		return m.renderThemeTile(it, selected, w, h, innerW, st)
	case itemLayout:
		return m.renderLayoutTile(it, selected, w, h, innerW, st)
	case itemToggle:
		return m.renderWidgetTile(it, selected, w, h, innerW, st)
	default:
		body := []string{st.CyanBold + hud.ClipText(it.label, innerW) + st.Reset, st.Muted + hud.ClipText(it.badge, innerW) + st.Reset}
		return renderCard("", "", body, w, h, selected, st)
	}
}

func (m *Model) renderThemeTile(it tabItem, selected bool, w, h, innerW int, st hud.ThemeStyles) []string {
	previewName := it.value
	if previewName == "" {
		previewName = hud.ResolveAutoThemeName(m.opts.Getenv)
	}
	pst := hud.ResolveThemeStyles(previewName, m.colorEnabled())

	mark := " "
	if m.draft.Theme == it.value {
		mark = st.GreenBold + "●" + st.Reset
	} else if m.saved.Theme == it.value {
		mark = st.Amber + "*" + st.Reset
	}
	nameCol := st.Text
	if selected {
		nameCol = st.CyanBold
	}
	title := mark + " " + nameCol + hud.ClipText(it.label, maxInt(8, innerW-10)) + st.Reset
	cat := st.Dim + string(pst.Category) + st.Reset

	// Live 6-color palette dots rendered in that theme's actual palette!
	var swatches string
	if st.ColorEnabled {
		swatches = pst.Orange + "●" + pst.Cyan + "●" + pst.Blue + "●" + pst.Green + "●" + pst.Amber + "●" + pst.Purple + "●" + st.Reset
	} else {
		swatches = "[palette]"
	}
	gauge := hud.SamplePreviewStyled(previewName, m.draft.EffectiveGaugeStyle(), m.draft.EffectivePillStyle(), m.colorEnabled())
	row1 := padBetweenANSI(title, cat, innerW, st)
	row2 := fitWidthANSI(swatches+" "+gauge, innerW, st)
	return renderCard("", "", []string{row1, row2}, w, h, selected, st)
}

func (m *Model) renderLayoutTile(it tabItem, selected bool, w, h, innerW int, st hud.ThemeStyles) []string {
	isDraft := string(m.draft.EffectiveLayoutID()) == it.value
	mark := " "
	if isDraft {
		mark = st.GreenBold + "●" + st.Reset
	}
	nameCol := st.TextBold
	if selected {
		nameCol = st.CyanBold
	}
	// Strip parenthetical ID from label for cleaner tile header.
	shortLabel := it.label
	if idx := strings.Index(shortLabel, " ("); idx > 0 {
		shortLabel = shortLabel[:idx]
	}
	row1 := padBetweenANSI(mark+" "+nameCol+hud.ClipText(shortLabel, maxInt(8, innerW-12))+st.Reset, st.Cyan+hud.ClipText(it.badge, 12)+st.Reset, innerW, st)

	// Mini wireframe summary of Row 1 & Row 2 zones.
	cfg := m.draft.Clone()
	cfg.Layout = hud.LayoutID(it.value)
	if cfg.Layout != hud.LayoutCustom {
		cfg.CustomRows = nil
	}
	bp := hud.ResolveLayoutBlueprint(cfg)
	wire := miniBlueprintWireframe(bp, innerW, st)
	return renderCard("", "", []string{row1, wire}, w, h, selected, st)
}

func miniBlueprintWireframe(bp hud.LayoutBlueprint, maxW int, st hud.ThemeStyles) string {
	if len(bp.Rows) == 0 {
		return st.Dim + "(empty)" + st.Reset
	}
	parts := make([]string, 0, len(bp.Rows))
	for i, r := range bp.Rows {
		if i >= 2 {
			parts = append(parts, st.Dim+"+"+strconv.Itoa(len(bp.Rows)-2)+"R"+st.Reset)
			break
		}
		cnt := len(r.Left) + len(r.Center) + len(r.Right)
		if cnt == 0 {
			continue
		}
		var zones []string
		if len(r.Left) > 0 {
			zones = append(zones, st.Cyan+"L"+strconv.Itoa(len(r.Left))+st.Reset)
		}
		if len(r.Center) > 0 {
			zones = append(zones, st.Purple+"C"+strconv.Itoa(len(r.Center))+st.Reset)
		}
		if len(r.Right) > 0 {
			zones = append(zones, st.Orange+"R"+strconv.Itoa(len(r.Right))+st.Reset)
		}
		parts = append(parts, st.Dim+"R"+strconv.Itoa(i+1)+":"+st.Reset+strings.Join(zones, "/"))
	}
	return fitWidthANSI(strings.Join(parts, st.Dim+" · "+st.Reset), maxW, st)
}

func (m *Model) renderWidgetTile(it tabItem, selected bool, w, h, innerW int, st hud.ThemeStyles) []string {
	on := it.getBool != nil && it.getBool(&m.draft)
	pill := renderTogglePill(on, st)
	labelCol := st.Muted
	if on {
		labelCol = st.Text
	}
	if selected {
		labelCol = st.TextBold
	}
	prefix := "  "
	if selected {
		prefix = st.CyanBold + "┃ " + st.Reset
	}
	row := padBetweenANSI(prefix+labelCol+hud.ClipText(it.label, maxInt(8, innerW-10))+st.Reset, pill, innerW, st)
	return renderCard("", "", []string{row}, w, h, selected, st)
}
