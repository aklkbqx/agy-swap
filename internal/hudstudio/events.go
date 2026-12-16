package hudstudio

import (
	"strings"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

// HandleEvent processes a single keyboard or mouse input event and returns true if redraw is needed.
func (m *Model) HandleEvent(ev InputEvent) bool {
	if ev.Kind == KeyNone {
		return false
	}
	if ev.Kind == KeyCtrlC {
		m.shouldQuit = true
		return false
	}
	if ev.Kind == KeyCtrlL {
		m.needsFullClear = true
		return true
	}
	if handled, dirty := m.handleOverlayEvent(ev); handled {
		return dirty
	}
	if m.searching {
		return m.handleSearchEvent(ev)
	}
	return m.handleMainEvent(ev)
}

func (m *Model) handleOverlayEvent(ev InputEvent) (handled bool, dirty bool) {
	if m.showHelp {
		if ev.Kind == KeyEsc || ev.Kind == KeyEnter || (ev.Kind == KeyRune && (ev.Rune == '?' || ev.Rune == 'q')) {
			m.showHelp = false
			return true, true
		}
		return true, false
	}
	if !m.confirmQuit {
		return false, false
	}

	switch ev.Kind {
	case KeyRune:
		switch ev.Rune {
		case 's', 'S', 'y', 'Y':
			if m.saveConfig() {
				m.shouldQuit = true
			} else {
				m.confirmQuit = false
			}
			return true, true
		case 'q', 'Q', 'd', 'D':
			m.shouldQuit = true
			return true, false
		case 'n', 'N':
			m.confirmQuit = false
			return true, true
		}
	case KeyEnter:
		if m.saveConfig() {
			m.shouldQuit = true
		} else {
			m.confirmQuit = false
		}
		return true, true
	case KeyEsc:
		m.confirmQuit = false
		return true, true
	}
	return true, true
}

func (m *Model) handleMainEvent(ev InputEvent) bool {
	switch ev.Kind {
	case KeyCtrlD:
		m.requestQuit()
		return true
	case KeyCtrlS:
		m.saveConfig()
		return true
	case KeyCtrlR:
		m.resetDraft()
		return true
	case KeyTab:
		m.switchTab((m.activeTab + 1) % tabCount)
		return true
	case KeyBackTab:
		m.switchTab((m.activeTab - 1 + tabCount) % tabCount)
		return true
	case KeyUp, KeyDown, KeyPageUp, KeyPageDown, KeyHome, KeyEnd:
		return m.handleNavEvent(ev.Kind)
	case KeyLeft:
		if m.cardGridStep() > 1 {
			m.moveCursor(-1)
			return true
		}
		return m.adjustCurrent(-1)
	case KeyRight:
		if m.cardGridStep() > 1 {
			m.moveCursor(1)
			return true
		}
		return m.adjustCurrent(1)
	case KeyEnter:
		return m.activateCurrent()
	case KeyBackspace, KeyDelete:
		if m.activeTab == TabCompose {
			if cur := m.currentItem(); cur != nil && cur.kind == itemComposeSlot {
				return m.removeComposeSlot(cur)
			}
		}
		return false
	case KeyEsc:
		if m.activeTab == TabThemes && m.themeFilter != "" {
			m.themeFilter = ""
			m.rebuildItems()
			m.ensureSelectableCursor()
			m.ensureCursorVisible()
			return true
		}
		m.requestQuit()
		return true
	case KeyMouseWheelUp:
		m.moveCursor(-2)
		return true
	case KeyMouseWheelDown:
		m.moveCursor(2)
		return true
	case KeyMouseLeft:
		return m.handleMouseClick(ev.MouseX, ev.MouseY)
	case KeyRune:
		return m.handleRune(ev.Rune)
	}
	return false
}

func (m *Model) cardGridStep() int {
	if !m.isCardGridTab() {
		return 1
	}
	g := m.computeGeom()
	if g.contentW >= 58 && g.bodyH >= 6 {
		return maxInt(1, m.cardGridCols(g.contentW))
	}
	return 1
}

func (m *Model) handleNavEvent(kind KeyKind) bool {
	step := m.cardGridStep()
	switch kind {
	case KeyUp:
		m.moveCursor(-step)
	case KeyDown:
		m.moveCursor(step)
	case KeyPageUp:
		m.moveCursor(-maxInt(1, m.listViewportHeight()-2))
	case KeyPageDown:
		m.moveCursor(maxInt(1, m.listViewportHeight()-2))
	case KeyHome:
		m.moveToEdge(false)
	case KeyEnd:
		m.moveToEdge(true)
	}
	return true
}

func (m *Model) handleSearchEvent(ev InputEvent) bool {
	switch ev.Kind {
	case KeyEsc:
		if m.themeFilter != "" {
			m.themeFilter = ""
			m.rebuildItems()
			m.ensureSelectableCursor()
			m.ensureCursorVisible()
		}
		m.searching = false
		return true
	case KeyEnter:
		m.searching = false
		m.activateCurrent()
		return true
	case KeyUp:
		m.moveCursor(-1)
		return true
	case KeyDown:
		m.moveCursor(1)
		return true
	case KeyBackspace:
		if len(m.themeFilter) > 0 {
			runes := []rune(m.themeFilter)
			m.themeFilter = string(runes[:len(runes)-1])
			m.rebuildItems()
			m.ensureSelectableCursor()
			m.ensureCursorVisible()
		}
		return true
	case KeyCtrlU, KeyCtrlW:
		m.themeFilter = ""
		m.rebuildItems()
		m.ensureSelectableCursor()
		m.ensureCursorVisible()
		return true
	case KeyRune:
		m.themeFilter += string(ev.Rune)
		m.rebuildItems()
		m.ensureSelectableCursor()
		m.ensureCursorVisible()
		return true
	}
	return false
}

func (m *Model) handleRune(r rune) bool {
	switch r {
	case 'q', 'Q':
		m.requestQuit()
		return true
	case '?':
		m.showHelp = true
		return true
	case '1', '2', '3', '4', '5', '6':
		m.switchTab(TabID(r - '1'))
		return true
	case 'j':
		return m.handleNavEvent(KeyDown)
	case 'k':
		return m.handleNavEvent(KeyUp)
	case 'J', ']', 'K', '[', 'm', 'M', 'x', 'X', 'e', 'E':
		return m.handleLayoutComposerRune(r)
	case 'h':
		if m.cardGridStep() > 1 {
			m.moveCursor(-1)
			return true
		}
		return m.adjustCurrent(-1)
	case '-', '_':
		return m.adjustCurrent(-1)
	case 'l':
		if m.cardGridStep() > 1 {
			m.moveCursor(1)
			return true
		}
		return m.adjustCurrent(1)
	case '+', '=':
		return m.adjustCurrent(1)
	case 'v', 'V':
		m.cycleView()
		return true
	case 'g':
		m.moveToEdge(false)
		return true
	case 'G':
		m.moveToEdge(true)
		return true
	case ' ':
		return m.activateCurrent()
	case '/':
		if m.activeTab != TabThemes {
			m.switchTab(TabThemes)
		}
		m.searching = true
		return true
	case 's', 'S':
		m.saveConfig()
		return true
	case 'r', 'R':
		m.resetDraft()
		return true
	case 'u', 'U':
		m.revertDraft()
		return true
	case 'p', 'P', 'a', 'A', 'w', 'W':
		return m.handlePreviewHotkey(r)
	}
	return false
}

func (m *Model) handleLayoutComposerRune(r rune) bool {
	if r == 'e' || r == 'E' {
		if m.activeTab != TabLayouts {
			return false
		}
		target := m.draft.EffectiveLayoutID()
		if cur := m.currentItem(); cur != nil && cur.kind == itemLayout {
			target = hud.LayoutID(cur.value)
		}
		m.enterComposerFromLayout(target)
		return true
	}
	if m.activeTab != TabCompose {
		return false
	}
	cur := m.currentItem()
	if cur == nil || cur.kind != itemComposeSlot {
		return false
	}
	switch r {
	case 'J', ']':
		return m.reorderComposeSlot(cur, 1)
	case 'K', '[':
		return m.reorderComposeSlot(cur, -1)
	case 'm', 'M':
		return m.moveComposeSlotRow(cur)
	case 'x', 'X':
		return m.removeComposeSlot(cur)
	}
	return false
}

func (m *Model) handlePreviewHotkey(r rune) bool {
	switch r {
	case 'p', 'P':
		if m.previewSource == PreviewLive {
			m.previewSource = PreviewDemo
			m.setStatus("Preview source: Demo fixture", false)
		} else {
			m.previewSource = PreviewLive
			m.setStatus("Preview source: Live workspace + agy-swap", false)
		}
	case 'a', 'A':
		switch m.previewState {
		case "idle":
			m.previewState = "thinking"
		case "thinking":
			m.previewState = "confirm"
		default:
			m.previewState = "idle"
		}
		m.setStatus("Preview agent state: "+m.previewState, false)
	case 'w', 'W':
		switch m.previewWidth {
		case 0:
			m.previewWidth = 142
		case 142:
			m.previewWidth = 96
		case 96:
			m.previewWidth = 52
		default:
			m.previewWidth = 0
		}
		label := "Auto"
		if m.previewWidth > 0 {
			label = strings.TrimSpace(itoa(m.previewWidth)) + " cols"
		}
		m.setStatus("Preview width: "+label, false)
	}
	return true
}

func (m *Model) handleMouseClick(x, y int) bool {
	for _, tb := range m.tabHits {
		if x >= tb.startX && x <= tb.endX && y >= tb.startY && y <= tb.endY {
			m.switchTab(tb.tab)
			return true
		}
	}
	for _, ah := range m.actionHits {
		if x >= ah.x1 && x <= ah.x2 && y >= ah.y1 && y <= ah.y2 {
			switch ah.action {
			case "cycle-view":
				m.cycleView()
				return true
			case "preview-source":
				return m.handlePreviewHotkey('p')
			case "preview-state":
				return m.handlePreviewHotkey('a')
			case "preview-width":
				return m.handlePreviewHotkey('w')
			}
		}
	}
	for _, ih := range m.itemHits {
		if x >= ih.x1 && x <= ih.x2 && y >= ih.y1 && y <= ih.y2 {
			if ih.index >= 0 && ih.index < len(m.items) && m.items[ih.index].selectable() {
				m.cursors[m.activeTab] = ih.index
				m.activateCurrent()
				m.ensureCursorVisible()
				return true
			}
		}
	}
	return false
}
