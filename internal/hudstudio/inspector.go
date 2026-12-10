package hudstudio

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

// renderInspectorPanel builds the contextual right-hand panel for the active tab.
func (m *Model) renderInspectorPanel(width, height int, st hud.ThemeStyles) []string {
	innerW := maxInt(10, width-4)
	switch m.activeTab {
	case TabThemes:
		title, badge, body := m.buildThemeInspector(innerW, st)
		return renderCard(title, badge, body, width, height, false, st)
	case TabLayouts:
		title, badge, body := m.buildLayoutInspector(innerW, st)
		return renderCard(title, badge, body, width, height, false, st)
	case TabCompose:
		title, badge, body := m.buildComposeBoardInspector(innerW, st)
		return renderCard(title, badge, body, width, height, true, st)
	case TabStyle:
		title, badge, body := m.buildStyleInspector(innerW, st)
		return renderCard(title, badge, body, width, height, false, st)
	case TabWidgets:
		title, badge, body := m.buildWidgetInspector(innerW, st)
		return renderCard(title, badge, body, width, height, false, st)
	default:
		title, badge, body := m.buildSetupInspector(innerW, st)
		return renderCard(title, badge, body, width, height, false, st)
	}
}

func inspectorRule(width int, st hud.ThemeStyles) string {
	col := st.Dim
	if st.Track != "" && !st.ANSI16 {
		col = st.Track
	}
	return col + strings.Repeat("─", maxInt(4, width)) + st.Reset
}

func (m *Model) buildThemeInspector(w int, st hud.ThemeStyles) (string, string, []string) {
	previewName := m.EffectivePreviewTheme()
	pst := hud.ResolveThemeStyles(previewName, m.colorEnabled())
	cur := m.currentItem()

	label := previewName
	desc := ""
	statusBadge := st.Dim + "PREVIEW" + st.Reset
	if cur != nil && cur.kind == itemTheme {
		label = cur.label
		if cur.value == "" {
			label = "auto → " + previewName
		}
		desc = cur.description
		if m.draft.Theme == cur.value {
			statusBadge = st.GreenBold + "● ACTIVE" + st.Reset
		} else if m.saved.Theme == cur.value {
			statusBadge = st.Amber + "* SAVED" + st.Reset
		}
	}

	catBadge := st.Cyan + strings.ToUpper(string(pst.Category)) + st.Reset
	var lines []string
	lines = append(lines, padBetweenANSI(st.TextBold+hud.ClipText(label, maxInt(10, w-12))+st.Reset, statusBadge, w, st))
	for _, dl := range wrapText(desc, w, 2) {
		lines = append(lines, st.Muted+dl+st.Reset)
	}
	lines = append(lines, "", inspectorRule(w, st))

	// Live 8-token palette swatches rendered in the hovered theme's own truecolor palette.
	lines = append(lines, st.Dim+"PALETTE SWATCHES"+st.Reset)
	swatch := func(col, name string) string {
		if !st.ColorEnabled {
			return "[" + name + "]"
		}
		return col + "██" + st.Reset + " " + st.Muted + name + st.Reset
	}
	colW := maxInt(9, w/2)
	row1 := fitWidthANSI(swatch(pst.Orange, "Orange"), colW, st) + swatch(pst.Cyan, "Cyan")
	row2 := fitWidthANSI(swatch(pst.Blue, "Blue"), colW, st) + swatch(pst.Green, "Green")
	row3 := fitWidthANSI(swatch(pst.Amber, "Amber"), colW, st) + swatch(pst.Red, "Red")
	row4 := fitWidthANSI(swatch(pst.Purple, "Purple"), colW, st) + swatch(pst.Text, "Text")
	lines = append(lines, row1, row2, row3, row4)

	lines = append(lines, "", inspectorRule(w, st))
	lines = append(lines, st.Dim+"HUD SAMPLE"+st.Reset)
	lines = append(lines, hud.SamplePreviewStyled(previewName, m.draft.EffectiveGaugeStyle(), m.draft.EffectivePillStyle(), m.colorEnabled()))
	lines = append(lines, "", st.Dim+"Enter select · / filter · s save"+st.Reset)

	return "INSPECTOR", catBadge, lines
}

func (m *Model) buildLayoutInspector(w int, st hud.ThemeStyles) (string, string, []string) {
	cfg := m.EffectivePreviewConfig()
	bp := hud.ResolveLayoutBlueprint(cfg)
	cur := m.currentItem()

	title := string(bp.ID)
	desc := ""
	badge := st.Cyan + fmt.Sprintf("%dR", len(bp.Rows)) + st.Reset
	for _, info := range hud.BuiltinLayouts() {
		if info.ID == bp.ID {
			title = info.Label
			desc = info.Description
			badge = st.Cyan + info.Badge + st.Reset
			break
		}
	}
	if cur != nil && cur.kind == itemLayout && cur.value == string(hud.LayoutCustom) {
		title = "Custom Layout"
		desc = "User-composed Row 1–3 & Left/Center/Right widget layout."
		badge = st.PurpleBold + fmt.Sprintf("CUSTOM · %dR", len(bp.Rows)) + st.Reset
	}

	var lines []string
	activeTag := st.Dim + "PREVIEW" + st.Reset
	if m.draft.EffectiveLayoutID() == bp.ID {
		activeTag = st.GreenBold + "● ACTIVE" + st.Reset
	}
	lines = append(lines, padBetweenANSI(st.TextBold+hud.ClipText(title, maxInt(10, w-12))+st.Reset, activeTag, w, st))
	for _, dl := range wrapText(desc, w, 2) {
		lines = append(lines, st.Muted+dl+st.Reset)
	}
	lines = append(lines, "", inspectorRule(w, st))
	lines = append(lines, st.Dim+"ROW / ZONE BLUEPRINT"+st.Reset)
	lines = append(lines, renderBlueprintDiagram(bp, "", w, st)...)

	lines = append(lines, "", inspectorRule(w, st))
	lines = append(lines, st.Dim+"CHROME SPECS"+st.Reset)
	specRow := func(k, v string) string {
		return padBetweenANSI(st.Muted+k+st.Reset, st.Text+v+st.Reset, w, st)
	}
	lines = append(lines,
		specRow("Segment Chrome", string(bp.SegmentStyle)),
		specRow("Alignment", string(bp.Alignment)),
		specRow("Density / Divider", string(bp.Density)+" · "+string(bp.Divider)),
		specRow("Meter Format", string(bp.MeterFormat)),
	)
	lines = append(lines, "", st.Dim+"Enter apply · e customize in Compose"+st.Reset)

	return "BLUEPRINT", badge, lines
}

func (m *Model) buildComposeBoardInspector(w int, st hud.ThemeStyles) (string, string, []string) {
	bp := hud.ResolveLayoutBlueprint(m.draft)
	var focusWidget hud.WidgetID
	if cur := m.currentItem(); cur != nil && cur.kind == itemComposeSlot {
		focusWidget = cur.widgetID
	}

	var lines []string
	lines = append(lines, st.Dim+"VISUAL ROW / ZONE BOARD"+st.Reset)
	lines = append(lines, renderBlueprintDiagram(bp, focusWidget, w, st)...)
	lines = append(lines, "", inspectorRule(w, st))
	lines = append(lines, st.Dim+"ZONES"+st.Reset)
	lines = append(lines, st.CyanBold+"LEFT"+st.Reset+st.Dim+"  ·  "+st.Reset+st.PurpleBold+"CENTER"+st.Reset+st.Dim+"  ·  "+st.Reset+st.OrangeBold+"RIGHT"+st.Reset)
	lines = append(lines, "", st.Dim+"CONTROLS"+st.Reset)
	lines = append(lines,
		formatKeycap("←→", "Move zone", true, st)+"  "+formatKeycap("[]", "Reorder", false, st),
		formatKeycap("m", "Next row", true, st)+"   "+formatKeycap("⌫", "Remove", false, st),
	)
	return "SLOT BOARD", st.PurpleBold + fmt.Sprintf("%dR LIVE", len(bp.Rows)) + st.Reset, lines
}

// renderBlueprintDiagram draws a clean multi-row Left / Center / Right visual wireframe of a layout blueprint.
func renderBlueprintDiagram(bp hud.LayoutBlueprint, highlight hud.WidgetID, w int, st hud.ThemeStyles) []string {
	var lines []string
	rowCount := len(bp.Rows)
	if rowCount < 2 {
		rowCount = 2
	}
	for rIdx := 0; rIdx < rowCount && rIdx < 3; rIdx++ {
		var row hud.RowLayoutSpec
		if rIdx < len(bp.Rows) {
			row = bp.Rows[rIdx]
		}
		header := st.Dim + fmt.Sprintf("ROW %d", rIdx+1) + st.Reset
		if len(row.Left) == 0 && len(row.Center) == 0 && len(row.Right) == 0 {
			lines = append(lines, header+"  "+st.Dim+"(empty)"+st.Reset)
			continue
		}
		lines = append(lines, header)
		if len(row.Left) > 0 {
			lines = append(lines, "  "+st.Cyan+"L"+st.Reset+" "+formatWidgetChips(row.Left, highlight, st.Cyan, w-4, st))
		}
		if len(row.Center) > 0 {
			lines = append(lines, "  "+st.Purple+"C"+st.Reset+" "+formatWidgetChips(row.Center, highlight, st.Purple, w-4, st))
		}
		if len(row.Right) > 0 {
			lines = append(lines, "  "+st.Orange+"R"+st.Reset+" "+formatWidgetChips(row.Right, highlight, st.Orange, w-4, st))
		}
	}
	return lines
}

func formatWidgetChips(ids []hud.WidgetID, highlight hud.WidgetID, zoneColor string, maxW int, st hud.ThemeStyles) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		short := shortWidgetName(id)
		switch {
		case id == highlight:
			if st.ColorEnabled && st.AlertPillBg != "" {
				parts = append(parts, st.AlertPillBg+st.OrangeBold+"▸"+short+st.Reset)
			} else {
				parts = append(parts, st.OrangeBold+"["+short+"]"+st.Reset)
			}
		case st.ColorEnabled && st.KeyBg != "":
			parts = append(parts, st.KeyBg+zoneColor+" "+short+" "+st.Reset)
		default:
			parts = append(parts, zoneColor+"["+short+"]"+st.Reset)
		}
	}
	return fitWidthANSI(strings.Join(parts, " "), maxInt(6, maxW), st)
}

func shortWidgetName(id hud.WidgetID) string {
	switch id {
	case hud.WidgetIdentity:
		return "ID"
	case hud.WidgetQuota:
		return "Quota"
	case hud.WidgetContext:
		return "Ctx"
	case hud.WidgetSwapBadge:
		return "Swap"
	case hud.WidgetWorkspace:
		return "Dir"
	case hud.WidgetGit:
		return "Git"
	case hud.WidgetActivity:
		return "Act"
	case hud.WidgetCost:
		return "Cost"
	case hud.WidgetTime:
		return "Time"
	case hud.WidgetTitle:
		return "Title"
	case hud.WidgetFleet:
		return "Fleet"
	case hud.WidgetFleetSummary:
		return "Next"
	default:
		return string(id)
	}
}

func (m *Model) buildStyleInspector(w int, st hud.ThemeStyles) (string, string, []string) {
	cur := m.currentItem()
	var lines []string
	if cur != nil {
		lines = append(lines, st.TextBold+hud.ClipText(cur.label, w)+st.Reset)
		for _, dl := range wrapText(cur.description, w, 2) {
			lines = append(lines, st.Muted+dl+st.Reset)
		}
		lines = append(lines, "", inspectorRule(w, st))

		if cur.kind == itemCycle && len(cur.options) > 0 {
			activeVal := cur.getStr(&m.draft)
			lines = append(lines, st.Dim+"AVAILABLE OPTIONS (←/→)"+st.Reset)
			for _, opt := range cur.options {
				dot := st.Dim + "○" + st.Reset
				lbl := st.Muted + opt.Label + st.Reset
				if opt.ID == activeVal {
					dot = st.GreenBold + "●" + st.Reset
					lbl = st.TextBold + opt.Label + st.Reset
				}
				left := dot + " " + lbl
				if opt.Sample != "" {
					lines = append(lines, padBetweenANSI(left, st.Cyan+opt.Sample+st.Reset, w, st))
				} else {
					lines = append(lines, left)
				}
			}
			return "OPTION", st.Cyan + "CYCLE" + st.Reset, lines
		}
	}

	// Summary of active style settings when hovering toggles / presets / sandbox.
	lines = append(lines, st.Dim+"ACTIVE STYLE PROFILE"+st.Reset)
	row := func(k, v string) string {
		return padBetweenANSI(st.Muted+k+st.Reset, st.Text+v+st.Reset, w, st)
	}
	bp := hud.ResolveLayoutBlueprint(m.draft)
	lines = append(lines,
		row("Layout", string(bp.ID)),
		row("Chrome", string(bp.SegmentStyle)),
		row("Alignment", string(bp.Alignment)),
		row("Gauge", string(m.draft.EffectiveGaugeStyle())),
		row("Separator", string(m.draft.EffectiveSeparatorStyle())),
		row("Pill / Scale", string(m.draft.EffectivePillStyle())+" · "+string(m.draft.EffectiveBarScale())),
	)
	return "STYLE", st.Purple + string(bp.ID) + st.Reset, lines
}

func (m *Model) buildWidgetInspector(w int, st hud.ThemeStyles) (string, string, []string) {
	cur := m.currentItem()
	var lines []string
	var badge string

	if cur != nil && cur.kind == itemToggle && cur.getBool != nil {
		on := cur.getBool(&m.draft)
		pill := st.Dim + "○ HIDDEN" + st.Reset
		if on {
			pill = st.GreenBold + "● VISIBLE" + st.Reset
		}
		lines = append(lines, padBetweenANSI(st.TextBold+hud.ClipText(cur.label, maxInt(10, w-12))+st.Reset, pill, w, st))
		for _, dl := range wrapText(cur.description, w, 3) {
			lines = append(lines, st.Muted+dl+st.Reset)
		}
		lines = append(lines, "", inspectorRule(w, st))
	}

	lines = append(lines, st.Dim+"GROUP COVERAGE"+st.Reset)
	groups := []struct {
		name  string
		flags []bool
	}{
		{"Identity & Quota", []bool{!m.draft.HideTier, !m.draft.HideQuota5h, !m.draft.HideQuota7d, !m.draft.HideQuotaSecondary, !m.draft.HideResetTime, !m.draft.HidePaceWarn}},
		{"Context Window", []bool{!m.draft.HideContext, !m.draft.HideContextTokens, !m.draft.HideContextDelta, !m.draft.HideCacheHit}},
		{"Workspace & Git", []bool{!m.draft.HideWorkspace, !m.draft.HideGit, !m.draft.HideGitDetails, !m.draft.HideActivity, !m.draft.HideCost, !m.draft.HideSessionTime, !m.draft.HideTitle}},
		{"Fleet Reserve", []bool{!m.draft.HideFleet, !m.draft.HideFleetSummary}},
	}
	totalOn, totalAll := 0, 0
	for _, grp := range groups {
		on := 0
		for _, f := range grp.flags {
			if f {
				on++
			}
		}
		totalOn += on
		totalAll += len(grp.flags)
		bar := st.Green + strings.Repeat("▰", on) + st.Track + strings.Repeat("▱", len(grp.flags)-on) + st.Reset
		count := st.Muted + fmt.Sprintf("%d/%d", on, len(grp.flags)) + st.Reset
		lines = append(lines, padBetweenANSI(st.Text+grp.name+st.Reset, bar+" "+count, w, st))
	}

	if m.draft.HideAccount {
		lines = append(lines, "", st.AmberBold+"⚠ Privacy Mode ON"+st.Reset, st.Muted+"Account alias & Fleet hidden."+st.Reset)
	}
	badge = st.Cyan + fmt.Sprintf("%d/%d ON", totalOn, totalAll) + st.Reset
	return "WIDGETS", badge, lines
}

func (m *Model) buildSetupInspector(w int, st hud.ThemeStyles) (string, string, []string) {
	ss := m.settings
	doc := m.doctor
	cfgPath := doc.ConfigPath
	if cfgPath == "" {
		cfgPath = hud.ResolveConfigPath(m.opts.Getenv)
	}

	dot := func(ok bool, warn bool) string {
		if warn {
			return st.AmberBold + "▲" + st.Reset
		}
		if ok {
			return st.GreenBold + "●" + st.Reset
		}
		return st.Dim + "○" + st.Reset
	}

	kv := func(icon, label, val string) string {
		left := icon + " " + st.Muted + padPlain(label, 10) + st.Reset + " "
		avail := maxInt(6, w-visibleWidthANSI(left))
		return left + st.Text + hud.ClipText(val, avail) + st.Reset
	}

	badge := st.GreenBold + "HEALTHY" + st.Reset
	if ss.Exists && !ss.Valid {
		badge = st.RedBold + "INVALID JSON" + st.Reset
	} else if !ss.Installed {
		badge = st.Amber + "NOT LINKED" + st.Reset
	}

	lines := []string{
		st.Dim + "DOCTOR DIAGNOSTICS" + st.Reset,
		kv(dot(ss.Installed, ss.Exists && !ss.Valid), "StatusLine", formatSettingsStatusLabel(ss)),
		kv(dot(ss.Path != "", false), "Settings", nonEmptyDash(ss.Path)),
		kv(dot(cfgPath != "", false), "Config", nonEmptyDash(cfgPath)),
		kv(dot(doc.ThemeName != "", false), "Theme", doc.ThemeName+" ("+doc.ThemeSource+")"),
		kv(dot(doc.AgySwapConfigured && doc.AgySwapReady > 0, doc.AgySwapStale > 0), "agy-swap", formatSwapStatusLabel(doc)),
		kv(dot(doc.AgyCLIPath != "", false), "agy CLI", nonEmptyDash(doc.AgyCLIPath)),
		kv(dot(doc.GitPath != "", false), "git", nonEmptyDash(doc.GitPath)),
		kv(dot(doc.OrphanedTemps == 0, doc.OrphanedTemps > 0), "Cache", fmt.Sprintf("orphaned temps: %d", doc.OrphanedTemps)),
		kv(dot(doc.Term != "", false), "Terminal", fmt.Sprintf("%s · %s", nonEmptyDash(doc.Term), nonEmptyDash(doc.ColorTerm))),
	}

	// Append active env overrides if present.
	overrides := m.buildEnvOverrideItems()
	if len(overrides) > 0 {
		lines = append(lines, "", st.AmberBold+"ENV OVERRIDES ("+strconv.Itoa(len(overrides))+")"+st.Reset)
		for _, ov := range overrides {
			lines = append(lines, st.Muted+hud.ClipText(strings.TrimPrefix(ov.label, "Env Override  : "), w)+st.Reset)
		}
	}
	return "DOCTOR", badge, lines
}
