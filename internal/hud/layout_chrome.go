package hud

import "strings"

type zoneSide uint8

const (
	zoneLeft zoneSide = iota
	zoneCenter
	zoneRight
)

type decoratedSegment struct {
	id       WidgetID
	spans    group
	bg       rgb
	hasOwnBg bool
}

func densityGap(density LayoutDensity) int {
	switch density {
	case DensityCompact:
		return 1
	case DensityAiry:
		return 3
	default:
		return 2
	}
}

func segmentBgForWidget(id WidgetID, idx int, working, needsAction, lowQuota bool, th theme) rgb {
	if id == WidgetIdentity {
		if needsAction {
			return th.p.BgAlertPill
		}
		if working {
			return th.p.BgWorkPill
		}
		return th.p.BgActivePill
	}
	if id == WidgetFleetSummary && lowQuota {
		return th.p.BgSwapPill
	}
	if idx%2 == 0 {
		return th.p.BgChipPill
	}
	return th.p.BgActivePill
}

func groupHasBackground(g group) bool {
	for _, sp := range g {
		if strings.Contains(sp.style, "48;2;") {
			return true
		}
	}
	return false
}

func applyBgToSpanStyle(style string, bg rgb, th theme) string {
	if !th.enabled || th.p.ANSI16 {
		return style
	}
	if style == "" {
		return th.bgOnly(bg)
	}
	if strings.Contains(style, "48;2;") {
		return style
	}
	if strings.HasPrefix(style, "\x1b[") && strings.HasSuffix(style, "m") {
		return style[:len(style)-1] + ";" + strings.TrimPrefix(th.bgOnly(bg), "\x1b[")
	}
	return style
}

func wrapGroupWithPillBg(g group, bg rgb, padCols int, th theme) group {
	if !th.enabled || th.p.ANSI16 {
		if padCols <= 0 {
			return g
		}
		out := make(group, 0, len(g)+2)
		out = append(out, span{text: "[", style: th.fg(th.p.Dim)})
		out = append(out, g...)
		out = append(out, span{text: "]", style: th.fg(th.p.Dim)})
		return out
	}
	padStyle := th.bgOnly(bg)
	out := make(group, 0, len(g)+2)
	if padCols > 0 {
		out = append(out, span{text: spaces(padCols), style: padStyle})
	}
	for _, sp := range g {
		if sp.raw != "" {
			out = append(out, sp)
			continue
		}
		out = append(out, span{
			text:  sp.text,
			style: applyBgToSpanStyle(sp.style, bg, th),
		})
	}
	if padCols > 0 {
		out = append(out, span{text: spaces(padCols), style: padStyle})
	}
	return out
}

func wrapGroupWithBrackets(g group, th theme) group {
	out := make(group, 0, len(g)+2)
	out = append(out, span{text: "[", style: th.fg(th.p.Dim)})
	out = append(out, g...)
	out = append(out, span{text: "]", style: th.fg(th.p.Dim)})
	return out
}

func renderZoneDecorated(
	segs []decoratedSegment,
	side zoneSide,
	segStyle SegmentStyle,
	sep string,
	density LayoutDensity,
	th theme,
) (int, string) {
	if len(segs) == 0 {
		return 0, ""
	}
	switch segStyle {
	case SegPills:
		return renderZonePills(segs, density, th)
	case SegPowerline:
		return renderZonePowerline(segs, side, false, th)
	case SegPowerlineSafe:
		return renderZonePowerline(segs, side, true, th)
	case SegBrackets:
		return renderZoneBrackets(segs, density, th)
	default:
		return renderZonePlain(segs, side, sep, density, th)
	}
}

func renderZonePlain(segs []decoratedSegment, side zoneSide, sep string, density LayoutDensity, th theme) (int, string) {
	var b strings.Builder
	b.Grow(128)
	totalW := 0
	gap := spaces(densityGap(density))
	dimStyle := th.fg(th.p.Dim)
	rst := th.reset()

	for i, seg := range segs {
		if i > 0 {
			if side == zoneRight || (side == zoneLeft && isRightMetadataWidget(seg.id)) {
				if dimStyle != "" && th.enabled && strings.TrimSpace(sep) != "" {
					b.WriteString(dimStyle)
					b.WriteString(sep)
					b.WriteString(rst)
				} else {
					b.WriteString(sep)
				}
				totalW += DisplayWidth(sep)
			} else {
				b.WriteString(gap)
				totalW += len(gap)
			}
		}
		totalW += renderSpansInto(&b, seg.spans, th)
	}
	return totalW, b.String()
}

func isRightMetadataWidget(id WidgetID) bool {
	switch id {
	case WidgetWorkspace, WidgetGit, WidgetActivity, WidgetCost, WidgetTime, WidgetTitle:
		return true
	default:
		return false
	}
}

func renderZonePills(segs []decoratedSegment, density LayoutDensity, th theme) (int, string) {
	var b strings.Builder
	b.Grow(160)
	totalW := 0
	gapW := 1
	if density == DensityAiry {
		gapW = 2
	}
	gap := spaces(gapW)
	for i, seg := range segs {
		if i > 0 {
			b.WriteString(gap)
			totalW += gapW
		}
		g := seg.spans
		if !seg.hasOwnBg {
			g = wrapGroupWithPillBg(g, seg.bg, 1, th)
		}
		totalW += renderSpansInto(&b, g, th)
	}
	return totalW, b.String()
}

func renderZoneBrackets(segs []decoratedSegment, density LayoutDensity, th theme) (int, string) {
	var b strings.Builder
	b.Grow(160)
	totalW := 0
	gapW := 1
	if density == DensityAiry {
		gapW = 2
	}
	gap := spaces(gapW)
	for i, seg := range segs {
		if i > 0 {
			b.WriteString(gap)
			totalW += gapW
		}
		g := seg.spans
		if !seg.hasOwnBg {
			g = wrapGroupWithBrackets(g, th)
		}
		totalW += renderSpansInto(&b, g, th)
	}
	return totalW, b.String()
}

func renderZonePowerline(segs []decoratedSegment, side zoneSide, safe bool, th theme) (int, string) {
	rightGlyph := "\ue0b0" // 
	leftGlyph := "\ue0b2"  // 
	if safe || !th.enabled || th.p.ANSI16 {
		rightGlyph = "▸"
		leftGlyph = "◂"
	}

	// Fallback cleanly in NO_COLOR / ANSI-16 without TrueColor backgrounds.
	if !th.enabled || th.p.ANSI16 {
		var b strings.Builder
		totalW := 0
		sepGlyph := " " + rightGlyph + " "
		if side == zoneRight {
			sepGlyph = " " + leftGlyph + " "
		}
		for i, seg := range segs {
			if i > 0 {
				totalW += renderSpansInto(&b, group{{text: sepGlyph, style: th.fg(th.p.Dim)}}, th)
			}
			totalW += renderSpansInto(&b, seg.spans, th)
		}
		return totalW, b.String()
	}

	var b strings.Builder
	b.Grow(220)
	totalW := 0

	if side == zoneRight {
		for i, seg := range segs {
			var capBg *rgb
			if i > 0 {
				prev := segs[i-1].bg
				capBg = &prev
			}
			totalW += renderSpansInto(&b, group{{text: leftGlyph, style: th.style(seg.bg, capBg, false, false)}}, th)
			g := seg.spans
			if !seg.hasOwnBg {
				g = wrapGroupWithPillBg(g, seg.bg, 1, th)
			}
			totalW += renderSpansInto(&b, g, th)
		}
		return totalW, b.String()
	}

	if side == zoneCenter {
		totalW += renderSpansInto(&b, group{{text: leftGlyph, style: th.style(segs[0].bg, nil, false, false)}}, th)
	}
	for i, seg := range segs {
		g := seg.spans
		if !seg.hasOwnBg {
			g = wrapGroupWithPillBg(g, seg.bg, 1, th)
		}
		totalW += renderSpansInto(&b, g, th)
		var nextBg *rgb
		if i+1 < len(segs) {
			nb := segs[i+1].bg
			nextBg = &nb
		}
		totalW += renderSpansInto(&b, group{{text: rightGlyph, style: th.style(seg.bg, nextBg, false, false)}}, th)
	}
	return totalW, b.String()
}

func renderDividerRule(style DividerStyle, cols int, th theme) string {
	if cols <= 0 || style == DividerNone || style == DividerInherit {
		return ""
	}
	col := th.p.Track
	if th.p.ANSI16 {
		col = th.p.Dim
	}
	var line string
	switch style {
	case DividerDashed:
		line = strings.Repeat("┄", cols)
	case DividerHeader:
		if cols >= 4 {
			line = "┌" + strings.Repeat("─", cols-2) + "┐"
		} else {
			line = strings.Repeat("─", cols)
		}
	default:
		line = strings.Repeat("─", cols)
	}
	if !th.enabled {
		return line
	}
	return th.fg(col) + line + th.reset()
}
