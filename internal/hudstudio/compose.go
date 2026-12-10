package hudstudio

import (
	"fmt"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

type composeZone uint8

const (
	zoneLeftIdx composeZone = iota
	zoneCenterIdx
	zoneRightIdx
)

func zoneLabel(z composeZone) string {
	switch z {
	case zoneCenterIdx:
		return "CENTER"
	case zoneRightIdx:
		return "RIGHT "
	default:
		return "LEFT  "
	}
}

func (m *Model) ensureEditableCustomRows() []hud.RowLayoutSpec {
	if len(m.draft.CustomRows) > 0 {
		return m.draft.CustomRows
	}
	bp := hud.ResolveLayoutBlueprint(m.draft)
	rows := make([]hud.RowLayoutSpec, len(bp.Rows))
	for i, r := range bp.Rows {
		rows[i] = hud.RowLayoutSpec{
			Left:   append([]hud.WidgetID(nil), r.Left...),
			Center: append([]hud.WidgetID(nil), r.Center...),
			Right:  append([]hud.WidgetID(nil), r.Right...),
		}
	}
	return rows
}

func (m *Model) commitCustomRows(rows []hud.RowLayoutSpec, focusWidget hud.WidgetID, status string) {
	m.draft.CustomRows = rows
	m.draft.Layout = hud.LayoutCustom
	m.draft = m.draft.Normalize()
	m.rebuildItems()
	if focusWidget != "" {
		for i, it := range m.items {
			if it.kind == itemComposeSlot && it.widgetID == focusWidget {
				m.cursors[TabCompose] = i
				break
			}
		}
	}
	m.ensureSelectableCursor()
	m.ensureCursorVisible()
	if status != "" {
		m.setStatus(status, false)
	}
}

func (m *Model) enterComposerFromLayout(layoutID hud.LayoutID) {
	if layoutID != "" && layoutID != hud.LayoutCustom {
		bp := hud.LookupLayoutBlueprint(layoutID)
		m.draft.CustomRows = bp.Rows
		m.draft.Layout = hud.LayoutCustom
		if m.draft.SegmentStyle == hud.SegInherit && bp.SegmentStyle != hud.SegPlain {
			m.draft.SegmentStyle = bp.SegmentStyle
		}
		if m.draft.Alignment == hud.AlignInherit && bp.Alignment != hud.AlignSplit {
			m.draft.Alignment = bp.Alignment
		}
		if m.draft.Density == hud.DensityInherit && bp.Density != hud.DensityBalanced {
			m.draft.Density = bp.Density
		}
		if m.draft.Divider == hud.DividerInherit && bp.Divider != hud.DividerNone {
			m.draft.Divider = bp.Divider
		}
		if m.draft.MeterFormat == hud.MeterInherit && bp.MeterFormat != hud.MeterBarPct {
			m.draft.MeterFormat = bp.MeterFormat
		}
		m.draft = m.draft.Normalize()
	}
	m.switchTab(TabCompose)
	m.setStatus("Editing custom layout — ←→ zone · [] order · m row · Backspace remove", false)
}

func (m *Model) buildComposeItems() []tabItem {
	rows := m.ensureEditableCustomRows()
	for len(rows) < 3 {
		rows = append(rows, hud.RowLayoutSpec{})
	}
	placed := make(map[hud.WidgetID]bool, 12)

	items := make([]tabItem, 0, 28)
	items = append(items,
		tabItem{kind: itemHeader, label: "Layout Composer Actions"},
		tabItem{
			kind:        itemAction,
			id:          "compose-swap-rows",
			label:       "Swap Row 1 ↔ Row 2",
			description: "Flip Row 1 and Row 2 widget assignments cleanly",
		},
		tabItem{
			kind:        itemAction,
			id:          "compose-reset",
			label:       "Reset Custom Rows to Classic Cockpit",
			description: "Clear custom_rows and revert to default Classic Cockpit blueprint",
		},
	)

	rowNames := [3]string{
		"Row 1 · Primary",
		"Row 2 · Secondary",
		"Row 3 · Extra / Fleet",
	}
	for rIdx := 0; rIdx < 3; rIdx++ {
		items = append(items, tabItem{kind: itemHeader, label: rowNames[rIdx]})
		r := rows[rIdx]
		zoneSlices := [3][]hud.WidgetID{r.Left, r.Center, r.Right}
		rowEmpty := true
		for z := composeZone(0); z <= zoneRightIdx; z++ {
			for sIdx, wid := range zoneSlices[z] {
				rowEmpty = false
				placed[wid] = true
				items = append(items, tabItem{
					kind:        itemComposeSlot,
					id:          fmt.Sprintf("slot-%d-%d-%s", rIdx, z, wid),
					label:       hud.WidgetLabel(wid),
					badge:       "[" + zoneLabel(z) + "]",
					rowIdx:      rIdx,
					zone:        z,
					slotIdx:     sIdx,
					widgetID:    wid,
					description: "←/→ move Left·Center·Right · [/] reorder · m next row · Backspace remove",
				})
			}
		}
		if rowEmpty {
			items = append(items, tabItem{
				kind:        itemInfo,
				label:       "(empty row — press 'm' on any widget to move it here)",
				description: "Empty rows are omitted automatically during rendering",
			})
		}
	}

	var unplaced []hud.WidgetMeta
	for _, wm := range hud.AllWidgets() {
		if !placed[wm.ID] {
			unplaced = append(unplaced, wm)
		}
	}
	if len(unplaced) > 0 {
		items = append(items, tabItem{kind: itemHeader, label: "Available Widgets (Enter / Space to Add)"})
		for _, wm := range unplaced {
			items = append(items, tabItem{
				kind:        itemComposeAdd,
				id:          "add-" + string(wm.ID),
				label:       wm.Label,
				widgetID:    wm.ID,
				badge:       "+ Add",
				description: wm.Description + " (press Enter to add to layout)",
			})
		}
	}
	return items
}

func (m *Model) moveComposeSlotZone(it *tabItem, delta int) bool {
	rows := cloneComposeRows3(m.ensureEditableCustomRows())
	listPtr := zoneSlicePtr(&rows[it.rowIdx], it.zone)
	if it.slotIdx < 0 || it.slotIdx >= len(*listPtr) {
		return false
	}
	nextZone := int(it.zone) + delta
	if nextZone < 0 {
		nextZone = int(zoneRightIdx)
	} else if nextZone > int(zoneRightIdx) {
		nextZone = 0
	}
	wid := (*listPtr)[it.slotIdx]
	*listPtr = append((*listPtr)[:it.slotIdx], (*listPtr)[it.slotIdx+1:]...)
	dstPtr := zoneSlicePtr(&rows[it.rowIdx], composeZone(nextZone))
	*dstPtr = append(*dstPtr, wid)
	m.commitCustomRows(rows, wid, fmt.Sprintf("Moved %s -> Row %d %s", hud.WidgetLabel(wid), it.rowIdx+1, zoneLabel(composeZone(nextZone))))
	return true
}

func (m *Model) reorderComposeSlot(it *tabItem, delta int) bool {
	rows := cloneComposeRows3(m.ensureEditableCustomRows())
	listPtr := zoneSlicePtr(&rows[it.rowIdx], it.zone)
	n := len(*listPtr)
	if it.slotIdx < 0 || it.slotIdx >= n {
		return false
	}
	target := it.slotIdx + delta
	if target < 0 || target >= n {
		return false
	}
	(*listPtr)[it.slotIdx], (*listPtr)[target] = (*listPtr)[target], (*listPtr)[it.slotIdx]
	wid := (*listPtr)[target]
	m.commitCustomRows(rows, wid, fmt.Sprintf("Reordered %s in Row %d", hud.WidgetLabel(wid), it.rowIdx+1))
	return true
}

func (m *Model) moveComposeSlotRow(it *tabItem) bool {
	rows := cloneComposeRows3(m.ensureEditableCustomRows())
	srcPtr := zoneSlicePtr(&rows[it.rowIdx], it.zone)
	if it.slotIdx < 0 || it.slotIdx >= len(*srcPtr) {
		return false
	}
	wid := (*srcPtr)[it.slotIdx]
	*srcPtr = append((*srcPtr)[:it.slotIdx], (*srcPtr)[it.slotIdx+1:]...)
	nextRow := (it.rowIdx + 1) % 3
	dstPtr := zoneSlicePtr(&rows[nextRow], it.zone)
	*dstPtr = append(*dstPtr, wid)
	m.commitCustomRows(rows, wid, fmt.Sprintf("Moved %s -> Row %d", hud.WidgetLabel(wid), nextRow+1))
	return true
}

func (m *Model) removeComposeSlot(it *tabItem) bool {
	rows := cloneComposeRows3(m.ensureEditableCustomRows())
	srcPtr := zoneSlicePtr(&rows[it.rowIdx], it.zone)
	if it.slotIdx < 0 || it.slotIdx >= len(*srcPtr) {
		return false
	}
	wid := (*srcPtr)[it.slotIdx]
	*srcPtr = append((*srcPtr)[:it.slotIdx], (*srcPtr)[it.slotIdx+1:]...)
	m.commitCustomRows(rows, "", fmt.Sprintf("Removed %s from Row %d", hud.WidgetLabel(wid), it.rowIdx+1))
	return true
}

func (m *Model) addComposeWidget(wid hud.WidgetID) bool {
	rows := cloneComposeRows3(m.ensureEditableCustomRows())
	targetRow := 0
	targetZone := zoneRightIdx
	switch wid {
	case hud.WidgetIdentity, hud.WidgetQuota, hud.WidgetContext, hud.WidgetSwapBadge:
		targetZone = zoneLeftIdx
	case hud.WidgetFleet:
		targetRow = 1
		targetZone = zoneLeftIdx
	case hud.WidgetFleetSummary:
		targetRow = 1
		targetZone = zoneRightIdx
	}
	dst := zoneSlicePtr(&rows[targetRow], targetZone)
	*dst = append(*dst, wid)
	m.commitCustomRows(rows, wid, fmt.Sprintf("Added %s to Row %d", hud.WidgetLabel(wid), targetRow+1))
	return true
}

func (m *Model) swapComposeRows() bool {
	rows := cloneComposeRows3(m.ensureEditableCustomRows())
	rows[0], rows[1] = rows[1], rows[0]
	m.commitCustomRows(rows, "", "Swapped Row 1 ↔ Row 2 (press s to save)")
	return true
}

func cloneComposeRows3(src []hud.RowLayoutSpec) []hud.RowLayoutSpec {
	out := make([]hud.RowLayoutSpec, 3)
	for i := 0; i < len(src) && i < 3; i++ {
		out[i] = hud.RowLayoutSpec{
			Left:   append([]hud.WidgetID(nil), src[i].Left...),
			Center: append([]hud.WidgetID(nil), src[i].Center...),
			Right:  append([]hud.WidgetID(nil), src[i].Right...),
		}
	}
	return out
}

func zoneSlicePtr(row *hud.RowLayoutSpec, z composeZone) *[]hud.WidgetID {
	switch z {
	case zoneCenterIdx:
		return &row.Center
	case zoneRightIdx:
		return &row.Right
	default:
		return &row.Left
	}
}
