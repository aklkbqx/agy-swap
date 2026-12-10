package hudstudio

import (
	"fmt"
	"strings"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

const (
	studioMaxContentW = 138
	workbenchSidebarW = 22
)

// frameGeom computes centered, breathing margins and vertical budgets for any terminal size.
type frameGeom struct {
	cols      int
	rows      int
	sidePad   int
	contentW  int
	compact   bool // ultra-short terminal (< 14 rows)
	airy      bool // tall terminal (>= 26 rows) gets breathing spacer row
	splitBody bool // Atelier 2-column split (list + inspector)
	workbench bool // Workbench left-rail active
	mastheadH int
	stageH    int
	stageAirH int
	footerH   int
	bodyH     int
}

func (m *Model) computeGeom() frameGeom {
	cols := maxInt(24, m.cols)
	rows := maxInt(9, m.rows)

	sidePad := 0
	if cols >= 64 {
		sidePad = 2
	} else if cols >= 44 {
		sidePad = 1
	}
	contentW := cols - sidePad*2
	if contentW > studioMaxContentW {
		contentW = studioMaxContentW
		sidePad = (cols - contentW) / 2
	}

	compact := rows < 14
	airy := rows >= 26
	stageH := m.previewInnerRows() + 2
	workbench := m.activeView == ViewWorkbench && contentW >= 92 && rows >= 18

	mastheadH := 3
	footerH := 3
	if compact {
		mastheadH = 1
		footerH = 1
	}
	if workbench {
		mastheadH = 0
	}

	stageAirH := 0
	if airy && !compact {
		stageAirH = 1
	}

	fixed := mastheadH + stageH + stageAirH + footerH
	bodyH := rows - fixed
	if bodyH < 2 {
		stageAirH = 0
		fixed = mastheadH + stageH + footerH
		bodyH = maxInt(1, rows-fixed)
	}

	splitBody := false
	if workbench {
		rightW := contentW - workbenchSidebarW - 2
		splitBody = rightW >= 94 && bodyH >= 8
	} else if m.activeView == ViewAtelier {
		splitBody = contentW >= 86 && bodyH >= 7
	}

	return frameGeom{
		cols:      cols,
		rows:      rows,
		sidePad:   sidePad,
		contentW:  contentW,
		compact:   compact,
		airy:      airy,
		splitBody: splitBody,
		workbench: workbench,
		mastheadH: mastheadH,
		stageH:    stageH,
		stageAirH: stageAirH,
		footerH:   footerH,
		bodyH:     bodyH,
	}
}

func (g frameGeom) padRow(content string, st hud.ThemeStyles) string {
	pad := strings.Repeat(" ", g.sidePad)
	return pad + fitWidthANSI(content, g.contentW, st)
}

func (g frameGeom) barRow(content string, bg string, st hud.ThemeStyles) string {
	pad := strings.Repeat(" ", g.sidePad)
	line := pad + fitWidthANSI(content, g.contentW, st) + strings.Repeat(" ", maxInt(0, g.cols-g.sidePad-g.contentW))
	return paintSurface(line, bg, st)
}

func (g frameGeom) ruleRow(st hud.ThemeStyles) string {
	col := st.Dim
	if st.Track != "" && !st.ANSI16 {
		col = st.Track
	}
	return g.padRow(col+strings.Repeat("─", g.contentW)+st.Reset, st)
}

// renderCard draws a rounded tonal container panel of exact width x height cells.
func renderCard(title, badge string, body []string, width, height int, accent bool, st hud.ThemeStyles) []string {
	if width < 6 || height < 2 {
		out := make([]string, maxInt(0, height))
		for i := range out {
			out[i] = strings.Repeat(" ", maxInt(0, width))
		}
		return out
	}

	borderCol := st.Dim
	if st.Track != "" && !st.ANSI16 {
		borderCol = st.Track
	}
	if accent && st.ColorEnabled {
		borderCol = st.Cyan
	}

	titlePart := ""
	if title != "" {
		titlePart = " " + st.TextBold + title + st.Reset + " "
	}
	badgePart := ""
	if badge != "" && width >= visibleWidthANSI(titlePart)+visibleWidthANSI(badge)+8 {
		badgePart = " " + badge + " "
	}

	fill := width - 3 - visibleWidthANSI(titlePart) - visibleWidthANSI(badgePart)
	if fill < 1 {
		badgePart = ""
		fill = maxInt(1, width-3-visibleWidthANSI(titlePart))
	}

	top := borderCol + "╭─" + st.Reset + titlePart + borderCol + strings.Repeat("─", fill) + st.Reset + badgePart + borderCol + "╮" + st.Reset
	bot := borderCol + "╰" + strings.Repeat("─", maxInt(0, width-2)) + "╯" + st.Reset

	innerW := width - 4
	innerH := height - 2
	out := make([]string, 0, height)
	out = append(out, fitWidthANSI(top, width, st))
	for i := 0; i < innerH; i++ {
		line := ""
		if i < len(body) {
			line = body[i]
		}
		fitted := fitWidthANSI(line, innerW, st)
		cell := paintSurface(" "+fitted+" ", st.PanelBg, st)
		out = append(out, borderCol+"│"+st.Reset+cell+borderCol+"│"+st.Reset)
	}
	out = append(out, fitWidthANSI(bot, width, st))
	return out
}

// joinColumns merges a left block and right block horizontally with gap spaces.
func joinColumns(left []string, leftW int, right []string, rightW int, gap int, st hud.ThemeStyles) []string {
	rows := maxInt(len(left), len(right))
	sep := strings.Repeat(" ", maxInt(1, gap))
	out := make([]string, rows)
	for i := 0; i < rows; i++ {
		l := ""
		if i < len(left) {
			l = left[i]
		}
		r := ""
		if i < len(right) {
			r = right[i]
		}
		out[i] = fitWidthANSI(l, leftW, st) + sep + fitWidthANSI(r, rightW, st)
	}
	return out
}

// renderFooter draws hairline + contextual statusline + sculpted keycap footer bar.
func (m *Model) renderFooter(g frameGeom, st hud.ThemeStyles) []string {
	statusLine := m.renderStatusBarContent(g.contentW, st)
	keycaps := m.renderKeycapBar(g.contentW, st)
	if g.compact {
		if m.confirmQuit || m.searching || (m.statusMsg != "" && m.now().Before(m.statusExpires)) {
			return []string{g.barRow(statusLine, st.BarBg, st)}
		}
		return []string{g.barRow(keycaps, st.BarBg, st)}
	}
	return []string{
		g.ruleRow(st),
		g.barRow(statusLine, st.BarBg, st),
		g.barRow(keycaps, st.PanelBg, st),
	}
}

func (m *Model) renderStatusBarContent(width int, st hud.ThemeStyles) string {
	if m.confirmQuit {
		return st.AmberBold + "⚠ Unsaved changes!" + st.Reset + "  " +
			formatKeycap("s", "Save & Quit", true, st) + "  " +
			formatKeycap("q", "Discard", false, st) + "  " +
			formatKeycap("Esc", "Cancel", false, st)
	}
	if m.searching {
		return st.CyanBold + "⌕ Filter themes: " + st.Reset + st.TextBold + m.themeFilter + "▌" + st.Reset +
			st.Dim + "   Enter select · Backspace edit · Esc clear" + st.Reset
	}
	if m.statusMsg != "" && m.now().Before(m.statusExpires) {
		icon, col := "✓ ", st.GreenBold
		if m.statusIsErr {
			icon, col = "✕ ", st.RedBold
		}
		return col + icon + hud.ClipText(m.statusMsg, maxInt(10, width-4)) + st.Reset
	}
	if m.activeTab == TabThemes && m.themeFilter != "" {
		return st.Cyan + "● Filter: " + st.TextBold + fmt.Sprintf("%q", m.themeFilter) + st.Reset +
			st.Dim + "  (/ edit · Esc clear)" + st.Reset
	}

	desc := "Customize agy-statusline and press s to save to ~/.config/agy-statusline/config.json"
	if cur := m.currentItem(); cur != nil && cur.description != "" {
		desc = cur.description
	}
	left := st.Cyan + "● " + st.Reset + st.Muted + desc + st.Reset
	right := st.Dim + fmt.Sprintf("View: %s · %dx%d", m.activeView.Label(), m.cols, m.rows) + st.Reset
	if width >= 92 {
		return padBetweenANSI(left, right, width, st)
	}
	return left
}

type keyCapHint struct {
	key     string
	label   string
	primary bool
}

func formatKeycap(key, label string, primary bool, st hud.ThemeStyles) string {
	if !st.ColorEnabled {
		return "[" + key + "] " + label
	}
	fg := st.TextBold
	if primary {
		fg = st.CyanBold
	}
	if st.ANSI16 || st.KeyBg == "" {
		return fg + "[" + key + "]" + st.Reset + " " + st.Muted + label + st.Reset
	}
	return st.KeyBg + fg + " " + key + " " + st.Reset + " " + st.Muted + label + st.Reset
}

func (m *Model) renderKeycapBar(width int, st hud.ThemeStyles) string {
	hints := m.footerHintsForTab()
	var b strings.Builder
	used := 0
	for _, h := range hints {
		chip := formatKeycap(h.key, h.label, h.primary, st)
		cw := visibleWidthANSI(chip)
		sep := 2
		if used == 0 {
			sep = 0
		}
		if used+sep+cw > width {
			break
		}
		if sep > 0 {
			b.WriteString("  ")
		}
		b.WriteString(chip)
		used += sep + cw
	}
	return b.String()
}

func (m *Model) footerHintsForTab() []keyCapHint {
	switch m.activeTab {
	case TabThemes:
		return []keyCapHint{
			{"↑↓", "Move", false}, {"Enter", "Select", true}, {"/", "Search", false},
			{"v", "View", true}, {"s", "Save", true}, {"r", "Reset", false},
			{"u", "Undo", false}, {"?", "Help", false}, {"q", "Quit", false},
		}
	case TabLayouts:
		return []keyCapHint{
			{"↑↓", "Preview", false}, {"Enter", "Apply", true}, {"e", "Compose", true},
			{"v", "View", false}, {"s", "Save", true}, {"r", "Reset", false},
			{"?", "Help", false}, {"q", "Quit", false},
		}
	case TabCompose:
		return []keyCapHint{
			{"↑↓", "Slot", false}, {"←→", "Zone", true}, {"[]", "Order", false},
			{"m", "Row", true}, {"⌫", "Remove", false}, {"v", "View", false},
			{"s", "Save", true}, {"q", "Quit", false},
		}
	case TabStyle, TabWidgets:
		return []keyCapHint{
			{"↑↓", "Move", false}, {"Space", "Toggle", true}, {"←→", "Adjust", true},
			{"v", "View", false}, {"s", "Save", true}, {"r", "Reset", false},
			{"u", "Undo", false}, {"q", "Quit", false},
		}
	default:
		return []keyCapHint{
			{"↑↓", "Move", false}, {"Enter", "Run", true}, {"←→", "Adjust", true},
			{"v", "View", false}, {"s", "Save", true}, {"?", "Help", false}, {"q", "Quit", false},
		}
	}
}
