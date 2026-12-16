package hudstudio

import (
	"strconv"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

func (m *Model) moveCursor(delta int) {
	if len(m.items) == 0 || delta == 0 {
		return
	}
	dir := 1
	steps := delta
	if delta < 0 {
		dir = -1
		steps = -delta
	}
	pos := m.cursors[m.activeTab]
	if pos < 0 || pos >= len(m.items) {
		pos = 0
	}
	for s := 0; s < steps; s++ {
		next := pos + dir
		for next >= 0 && next < len(m.items) && !m.items[next].selectable() {
			next += dir
		}
		if next < 0 || next >= len(m.items) {
			break
		}
		pos = next
	}
	if pos >= 0 && pos < len(m.items) && m.items[pos].selectable() {
		m.cursors[m.activeTab] = pos
	}
	m.ensureCursorVisible()
}

func (m *Model) moveToEdge(end bool) {
	if len(m.items) == 0 {
		return
	}
	if !end {
		for i := 0; i < len(m.items); i++ {
			if m.items[i].selectable() {
				m.cursors[m.activeTab] = i
				break
			}
		}
	} else {
		for i := len(m.items) - 1; i >= 0; i-- {
			if m.items[i].selectable() {
				m.cursors[m.activeTab] = i
				break
			}
		}
	}
	m.ensureCursorVisible()
}

func (m *Model) ensureSelectableCursor() {
	if len(m.items) == 0 {
		m.cursors[m.activeTab] = 0
		return
	}
	cur := m.cursors[m.activeTab]
	if cur >= 0 && cur < len(m.items) && m.items[cur].selectable() {
		return
	}
	for i := cur; i < len(m.items); i++ {
		if i >= 0 && m.items[i].selectable() {
			m.cursors[m.activeTab] = i
			return
		}
	}
	for i := minInt(cur, len(m.items)-1); i >= 0; i-- {
		if m.items[i].selectable() {
			m.cursors[m.activeTab] = i
			return
		}
	}
	m.cursors[m.activeTab] = 0
}

func (m *Model) ensureCursorVisible() {
	items := m.masterVisibleItems()
	bh := m.listViewportHeight()
	if len(items) <= bh {
		m.scrolls[m.activeTab] = 0
		return
	}
	cur := m.cursors[m.activeTab]
	curPos := 0
	for p, entry := range items {
		if entry.idx == cur {
			curPos = p
			break
		}
	}
	scroll := m.scrolls[m.activeTab]
	if curPos < scroll {
		scroll = curPos
		// Keep preceding section header in view when scrolling to top of a group.
		if scroll > 0 && items[scroll-1].item.kind == itemHeader {
			scroll--
		}
	} else if curPos >= scroll+bh {
		scroll = curPos - bh + 1
	}
	maxScroll := maxInt(0, len(items)-bh)
	if scroll > maxScroll {
		scroll = maxScroll
	}
	if scroll < 0 {
		scroll = 0
	}
	m.scrolls[m.activeTab] = scroll
}

func (m *Model) activateCurrent() bool {
	return m.applyItemDelta(1, true)
}

func (m *Model) adjustCurrent(delta int) bool {
	return m.applyItemDelta(delta, false)
}

func (m *Model) applyItemDelta(delta int, allowAction bool) bool {
	it := m.currentItem()
	if it == nil || !it.selectable() {
		return false
	}

	switch it.kind {
	case itemTheme:
		if !allowAction {
			return false
		}
		m.draft.Theme = it.value
		label := it.label
		if it.value == "" {
			label = "auto (settings.json)"
		}
		m.setStatus("Selected theme: "+label+" (press s to save)", false)
		return true

	case itemLayout:
		if !allowAction {
			return false
		}
		return m.selectLayout(hud.LayoutID(it.value), it.label)

	case itemComposeSlot:
		return m.moveComposeSlotZone(it, delta)

	case itemComposeAdd:
		if !allowAction {
			return false
		}
		return m.addComposeWidget(it.widgetID)

	case itemPreset:
		if !allowAction {
			return false
		}
		return m.applyPreset(it.value)

	case itemToggle:
		cur := it.getBool(&m.draft)
		next := !cur
		if !allowAction {
			if delta > 0 {
				next = true
			} else if delta < 0 {
				next = false
			}
		}
		it.setBool(&m.draft, next)
		m.draft = m.draft.Normalize()
		return true

	case itemCycle:
		return m.applyCycle(it, delta)

	case itemIntRange:
		return m.applyIntRange(it, delta, allowAction)

	case itemPreviewSource, itemPreviewState, itemPreviewWidth:
		return m.applyPreviewControl(it.kind, delta)

	case itemAction:
		if !allowAction {
			return false
		}
		return m.executeAction(it.id)
	}
	return false
}

func (m *Model) applyPreset(name string) bool {
	switch name {
	case "compact":
		m.draft = hud.PresetCompactConfig(m.draft)
		m.setStatus("Applied Compact preset (press s to save)", false)
	case "minimal":
		m.draft = hud.PresetMinimalConfig(m.draft)
		m.setStatus("Applied Minimal Single-Line preset (press s to save)", false)
	default:
		m.draft = hud.PresetFullConfig(m.draft)
		m.setStatus("Applied Full Cockpit preset (press s to save)", false)
	}
	return true
}

func (m *Model) applyCycle(it *tabItem, delta int) bool {
	if len(it.options) == 0 {
		return false
	}
	cur := it.getStr(&m.draft)
	idx := 0
	for i, opt := range it.options {
		if opt.ID == cur {
			idx = i
			break
		}
	}
	step := delta
	if step == 0 {
		step = 1
	}
	nextIdx := (idx + step) % len(it.options)
	if nextIdx < 0 {
		nextIdx += len(it.options)
	}
	it.setStr(&m.draft, it.options[nextIdx].ID)
	m.draft = m.draft.Normalize()
	return true
}

func (m *Model) applyIntRange(it *tabItem, delta int, wrap bool) bool {
	cur := it.getInt(&m.draft)
	step := it.step
	if step <= 0 {
		step = 1
	}
	next := cur + delta*step
	if wrap {
		if next > it.maxInt {
			next = it.minInt
		}
	} else {
		if next < it.minInt {
			next = it.minInt
		}
		if next > it.maxInt {
			next = it.maxInt
		}
	}
	it.setInt(&m.draft, next)
	m.draft = m.draft.Normalize()
	return true
}

func (m *Model) applyPreviewControl(kind itemKind, delta int) bool {
	switch kind {
	case itemPreviewSource:
		if m.previewSource == PreviewLive {
			m.previewSource = PreviewDemo
		} else {
			m.previewSource = PreviewLive
		}
		return true
	case itemPreviewState:
		states := []string{"idle", "thinking", "confirm"}
		idx := 0
		for i, s := range states {
			if s == m.previewState {
				idx = i
				break
			}
		}
		next := (idx + delta) % len(states)
		if next < 0 {
			next += len(states)
		}
		m.previewState = states[next]
		return true
	case itemPreviewWidth:
		widths := []int{0, 142, 96, 52}
		idx := 0
		for i, w := range widths {
			if w == m.previewWidth {
				idx = i
				break
			}
		}
		next := (idx + delta) % len(widths)
		if next < 0 {
			next += len(widths)
		}
		m.previewWidth = widths[next]
		return true
	}
	return false
}

func (m *Model) executeAction(id string) bool {
	switch id {
	case "install-stack", "install-replace":
		if m.opts.InstallSettings == nil {
			m.setStatus("Settings install callback unavailable", true)
			return true
		}
		stack := id == "install-stack"
		st, err := m.opts.InstallSettings(stack)
		if err != nil {
			m.setStatus("Install failed: "+err.Error(), true)
			return true
		}
		m.settings = st
		m.refreshDiagnostics()
		m.rebuildItems()
		m.setStatus("Updated statusLine in "+st.Path, false)
		return true

	case "uninstall":
		if m.opts.Uninstall == nil {
			m.setStatus("Settings uninstall callback unavailable", true)
			return true
		}
		st, err := m.opts.Uninstall()
		if err != nil {
			m.setStatus("Uninstall failed: "+err.Error(), true)
			return true
		}
		m.settings = st
		m.refreshDiagnostics()
		m.rebuildItems()
		m.setStatus("Reverted statusLine in "+st.Path, false)
		return true

	case "refresh-doctor":
		m.refreshDiagnostics()
		m.rebuildItems()
		m.setStatus("Refreshed doctor diagnostics", false)
		return true

	case "click-handler-toggle":
		return m.toggleClickHandlerAction()

	case "open-composer":
		m.enterComposerFromLayout(m.draft.EffectiveLayoutID())
		return true

	case "compose-swap-rows":
		return m.swapComposeRows()

	case "compose-reset":
		m.draft.Layout = ""
		m.draft.CustomRows = nil
		m.draft = m.draft.Normalize()
		m.rebuildItems()
		m.ensureSelectableCursor()
		m.ensureCursorVisible()
		m.setStatus("Reset custom rows to Classic Cockpit (press s to save)", false)
		return true
	}
	return false
}

func (m *Model) selectLayout(id hud.LayoutID, label string) bool {
	if id == hud.LayoutCustom {
		m.enterComposerFromLayout(hud.LayoutCustom)
		return true
	}
	m.draft.Layout = id
	m.draft.CustomRows = nil
	m.draft.SegmentStyle = hud.SegInherit
	m.draft.Alignment = hud.AlignInherit
	m.draft.Density = hud.DensityInherit
	m.draft.Divider = hud.DividerInherit
	m.draft.MeterFormat = hud.MeterInherit
	m.draft = m.draft.Normalize()
	m.rebuildItems()
	m.focusActiveLayout()
	m.ensureCursorVisible()
	m.setStatus("Selected layout: "+label+" (press e to customize, s to save)", false)
	return true
}

func (m *Model) toggleClickHandlerAction() bool {
	installed := false
	if m.opts.ClickHandlerStatus != nil {
		installed, _ = m.opts.ClickHandlerStatus()
	}
	if installed && m.opts.UninstallClickHandler != nil {
		msg, err := m.opts.UninstallClickHandler()
		if err != nil {
			m.setStatus("Click handler uninstall failed: "+err.Error(), true)
			return true
		}
		m.rebuildItems()
		if msg == "" {
			msg = "Removed native agy-swap:// click handler"
		}
		m.setStatus(msg, false)
		return true
	}
	if m.opts.InstallClickHandler == nil {
		m.setStatus("Click handler hook unavailable (run 'agy-swap click-handler install')", true)
		return true
	}
	msg, err := m.opts.InstallClickHandler()
	if err != nil {
		m.setStatus("Click handler install failed: "+err.Error(), true)
		return true
	}
	m.rebuildItems()
	if msg == "" {
		msg = "Registered native agy-swap:// click handler"
	}
	m.setStatus("Installed click handler: "+msg, false)
	return true
}

func itoa(v int) string {
	return strconv.Itoa(v)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
