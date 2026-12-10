package hud

import (
	"strconv"
	"strings"
	"time"
)

type renderContext struct {
	data        *StatusLineData
	quota       map[string]QuotaBucket
	swapInfo    AgySwapInfo
	git         GitDetail
	usedTokens  int
	ctxPct      float64
	ctxMax      int
	cachePct    float64
	sess        SessionView
	family      string
	now         time.Time
	getenv      func(string) string
	cfg         UserConfig
	bp          LayoutBlueprint
	th          theme
	working     bool
	needsAction bool
	lowQuota    bool
	hasFleetRow bool
	click       *clickRuntime
}

func renderModularHUD(rc renderContext, cols int) string {
	rowsSpec := rc.bp.Rows
	if len(rowsSpec) == 0 {
		rowsSpec = LookupLayoutBlueprint(LayoutCockpit).Rows
	}
	if rc.bp.SingleLine && len(rowsSpec) > 1 {
		rowsSpec = rowsSpec[:1]
	}

	rc.hasFleetRow = hasVisibleFleetRow(rowsSpec, rc, cols)

	rendered := make([]string, 0, len(rowsSpec)+2)
	if rc.bp.Divider == DividerHeader && cols >= 16 {
		rendered = append(rendered, renderDividerRule(DividerHeader, cols, rc.th))
	}

	for _, spec := range rowsSpec {
		line := renderModularRow(rc, spec, cols)
		if line != "" {
			rendered = append(rendered, hardTruncateANSI(line, cols, rc.th.enabled))
		}
	}

	if len(rendered) == 0 {
		return ""
	}
	if (rc.bp.Divider == DividerThin || rc.bp.Divider == DividerDashed) && len(rendered) > 1 {
		rule := renderDividerRule(rc.bp.Divider, cols, rc.th)
		withDiv := make([]string, 0, len(rendered)*2-1)
		for i, ln := range rendered {
			if i > 0 {
				withDiv = append(withDiv, rule)
			}
			withDiv = append(withDiv, ln)
		}
		rendered = withDiv
	}
	return strings.Join(rendered, "\n")
}

func hasVisibleFleetRow(rows []RowLayoutSpec, rc renderContext, cols int) bool {
	if rc.cfg.SingleLine || rc.cfg.HideAccount || rc.cfg.HideFleet || len(rc.swapInfo.Fleet) == 0 || cols < 58 {
		return false
	}
	for _, r := range rows {
		for _, w := range r.Left {
			if w == WidgetFleet {
				return true
			}
		}
		for _, w := range r.Center {
			if w == WidgetFleet {
				return true
			}
		}
		for _, w := range r.Right {
			if w == WidgetFleet {
				return true
			}
		}
	}
	return false
}

func isDedicatedFleetRow(spec RowLayoutSpec) bool {
	hasFleet := false
	for _, list := range [][]WidgetID{spec.Left, spec.Center, spec.Right} {
		for _, w := range list {
			if w == WidgetFleet {
				hasFleet = true
				continue
			}
			if w != WidgetFleetSummary {
				return false
			}
		}
	}
	return hasFleet
}

func renderModularRow(rc renderContext, spec RowLayoutSpec, cols int) string {
	if isDedicatedFleetRow(spec) {
		return renderModularFleetRow(rc, spec, cols)
	}

	sep := separatorString(rc.cfg.EffectiveSeparatorStyle())
	startLevel := preferredRow1Level(cols)

	for level := startLevel; level >= 0; level-- {
		leftSegs := buildZoneSegments(rc, spec.Left, level, 0)
		centerSegs := buildZoneSegments(rc, spec.Center, level, len(leftSegs))
		rightSegs := buildZoneSegments(rc, spec.Right, level, len(leftSegs)+len(centerSegs))

		line, totalW := layoutRowZones(leftSegs, centerSegs, rightSegs, rc.bp.Alignment, rc.bp.SegmentStyle, sep, rc.bp.Density, cols, rc.th)
		if totalW <= cols || level == 0 {
			if totalW > cols {
				return trimAndComposeFallback(leftSegs, centerSegs, rightSegs, rc.bp.Alignment, rc.bp.SegmentStyle, sep, rc.bp.Density, cols, rc.th)
			}
			return line
		}
	}
	return ""
}

func renderModularFleetRow(rc renderContext, spec RowLayoutSpec, cols int) string {
	if rc.cfg.HideAccount || rc.cfg.HideFleet || len(rc.swapInfo.Fleet) == 0 || cols < 58 {
		return ""
	}
	hasSummary := false
	for _, list := range [][]WidgetID{spec.Left, spec.Center, spec.Right} {
		for _, w := range list {
			if w == WidgetFleetSummary {
				hasSummary = true
			}
		}
	}
	cfg := rc.cfg
	if !hasSummary {
		cfg.HideFleetSummary = true
	}
	if rc.bp.Alignment == AlignLeft {
		return renderLeftFlowFleetRow(rc, cfg, cols)
	}
	return renderRow2(rc.quota, rc.swapInfo, rc.family, cols, cfg, rc.th, rc.click)
}

func renderLeftFlowFleetRow(rc renderContext, cfg UserConfig, cols int) string {
	bestReady := bestReadyAccount(rc.swapInfo)
	var rightW int
	var rightStr string
	if !cfg.HideFleetSummary {
		rightW, rightStr = renderFleetRightSummary(rc.swapInfo.ReadyReserves, len(rc.swapInfo.Fleet), bestReady, rc.lowQuota, cols, rc.th, rc.click)
	}
	avail := cols
	if rightW > 0 {
		avail = cols - rightW - 2
	}
	fitted := fitRow2FallbackChips(rc.swapInfo.Fleet, rc.family, bestReady, rc.lowQuota, avail, rc.th, rc.click)
	if len(fitted) == 0 {
		return rightStr
	}
	var b strings.Builder
	joinChipsInto(&b, fitted, rc.th)
	if rightW > 0 {
		b.WriteString("  ")
		b.WriteString(rightStr)
	}
	return b.String()
}

func buildZoneSegments(rc renderContext, widgets []WidgetID, level, baseIdx int) []decoratedSegment {
	if len(widgets) == 0 {
		return nil
	}
	out := make([]decoratedSegment, 0, len(widgets))
	for _, w := range widgets {
		g := buildModularWidget(rc, w, level)
		if len(g) == 0 {
			continue
		}
		idx := baseIdx + len(out)
		out = append(out, decoratedSegment{
			id:       w,
			spans:    g,
			bg:       segmentBgForWidget(w, idx, rc.working, rc.needsAction, rc.lowQuota, rc.th),
			hasOwnBg: groupHasBackground(g),
		})
	}
	return out
}

func buildModularWidget(rc renderContext, id WidgetID, level int) group {
	switch id {
	case WidgetIdentity:
		// Suppress duplicate inline swap badge inside identity when layout explicitly places WidgetSwapBadge.
		showRow2 := rc.hasFleetRow || layoutContainsWidget(rc.bp.Rows, WidgetSwapBadge)
		return buildRow1IdentityGroup(rc.data, rc.swapInfo, rc.lowQuota, showRow2, rc.working, rc.needsAction, level, rc.cfg, rc.th, rc.click)
	case WidgetQuota:
		return buildModularQuotaWidget(rc, level)
	case WidgetContext:
		if rc.cfg.HideContext {
			return nil
		}
		return buildModularContextWidget(rc, level)
	case WidgetWorkspace:
		if rc.cfg.HideWorkspace || level < 1 {
			return nil
		}
		ws := workspaceLabel(rc.data, maxIntHUD(level, 2), rc.getenv)
		if ws == "" {
			return nil
		}
		return group{
			{text: "⌂ ", style: rc.th.fg(rc.th.p.Dim)},
			{text: ws, style: rc.th.fg(rc.th.p.Cyan)},
		}
	case WidgetGit:
		if rc.cfg.HideGit {
			return nil
		}
		return buildGitRightGroup(rc.git, level, rc.cfg.HideGitDetails, rc.th)
	case WidgetActivity:
		if rc.cfg.HideActivity {
			return nil
		}
		return buildActivityRightGroup(rc.data, level, rc.th)
	case WidgetCost:
		if rc.cfg.HideCost || level < 2 || rc.data.Cost == nil || rc.data.Cost.TotalUSD < 0.005 {
			return nil
		}
		return group{{text: formatMoney(rc.data.Cost.TotalUSD), style: rc.th.fg(rc.th.p.Muted)}}
	case WidgetTime:
		if rc.cfg.HideSessionTime || level < 2 || rc.sess.ElapsedSec < 60 {
			return nil
		}
		return group{{text: "◴" + formatCompactSpan(rc.sess.ElapsedSec), style: rc.th.fg(rc.th.p.Dim)}}
	case WidgetTitle:
		if rc.cfg.HideTitle || level < 3 || strings.TrimSpace(rc.data.ConversationTitle) == "" {
			return nil
		}
		maxT := 16
		if level >= 5 {
			maxT = 20
		}
		return group{{text: "‹" + clip(strings.TrimSpace(rc.data.ConversationTitle), maxT) + "›", style: rc.th.fg(rc.th.p.Muted)}}
	case WidgetSwapBadge:
		if rc.cfg.HideAccount || !rc.lowQuota {
			return nil
		}
		g := inlineSwapSpan(rc.swapInfo.ReadyReserves, false, rc.th)
		if rc.click != nil {
			if best := bestReadyAccount(rc.swapInfo); best != nil {
				return rc.click.wrapGroup("swap_ready", best.Email, best.Alias, best.Status, g)
			}
		}
		return g
	case WidgetFleetSummary:
		if rc.cfg.HideAccount || rc.cfg.HideFleetSummary || len(rc.swapInfo.Fleet) == 0 {
			return nil
		}
		return buildCompactFleetSummarySpan(rc)
	}
	return nil
}

func buildCompactFleetSummarySpan(rc renderContext) group {
	ready := rc.swapInfo.ReadyReserves
	total := len(rc.swapInfo.Fleet)
	txt := "FLEET " + strconv.Itoa(ready) + "/" + strconv.Itoa(total)
	if rc.lowQuota && ready > 0 {
		g := group{
			{text: "⇄ ", style: rc.th.style(rc.th.p.Green, nil, true, true)},
			{text: txt, style: rc.th.fgBold(rc.th.p.Green)},
		}
		if rc.click != nil {
			if best := bestReadyAccount(rc.swapInfo); best != nil {
				return rc.click.wrapGroup("swap_ready", best.Email, best.Alias, best.Status, g)
			}
		}
		return g
	}
	return group{{text: txt, style: rc.th.fg(rc.th.p.Muted)}}
}

func buildModularQuotaWidget(rc renderContext, level int) group {
	primary5h, has5h := lookupBucket(rc.quota, rc.family, "5h")
	primary7d, has7d := lookupBucket(rc.quota, rc.family, "weekly")
	if rc.bp.MeterFormat == MeterBarPct || rc.bp.MeterFormat == MeterInherit {
		return buildRow1QuotaGroup(rc.quota, rc.family, primary5h, has5h, primary7d, has7d, rc.working, level, rc.now, rc.cfg, rc.th)
	}
	if rc.cfg.HideQuota5h {
		has5h = false
	}
	if rc.cfg.HideQuota7d {
		has7d = false
	}
	if !has5h && !has7d {
		return nil
	}
	g := make(group, 0, 10)
	appendMetric := func(label string, b QuotaBucket, win int64) {
		if len(g) > 0 {
			g = append(g, span{text: " · ", style: rc.th.fg(rc.th.p.Dim)})
		}
		pct := bucketRemainingPct(b)
		c, pace := quotaColorRGB(pct, b, win, rc.now, rc.th)
		g = append(g, span{text: label + " ", style: rc.th.fg(rc.th.p.Dim)})
		switch rc.bp.MeterFormat {
		case MeterPie:
			g = append(g,
				span{text: renderPie(pct) + " ", style: rc.th.fg(c)},
				span{text: pctString(pct), style: rc.th.style(c, nil, pct <= 20, false)},
			)
		case MeterBarOnly:
			cells := scaleBarCells(5, rc.cfg.EffectiveBarScale())
			g = append(g, renderLaserBar(pct, cells, c, rc.working, rc.th)...)
		default: // MeterPctOnly
			g = append(g, span{text: pctString(pct), style: rc.th.style(c, nil, pct <= 20, false)})
		}
		if pace && !rc.cfg.HidePaceWarn {
			g = append(g, span{text: "▲", style: rc.th.fg(rc.th.p.Amber)})
		}
		if !rc.cfg.HideResetTime && label == "5h" {
			if remSec, ok := bucketResetSeconds(b, rc.now); ok && remSec > 0 && pct < 99.5 {
				g = append(g, span{text: " ↻" + formatCompactSpan(remSec), style: rc.th.fg(rc.th.p.Dim)})
			}
		}
	}
	if has5h {
		appendMetric("5h", primary5h, 18000)
	}
	if has7d && level >= 2 {
		appendMetric("7d", primary7d, 604800)
	}
	return g
}

func buildModularContextWidget(rc renderContext, level int) group {
	if rc.bp.MeterFormat == MeterBarPct || rc.bp.MeterFormat == MeterInherit {
		return buildRow1ContextGroup(rc.usedTokens, rc.ctxPct, rc.ctxMax, rc.cachePct, rc.sess.ActiveDeltaTokens, rc.working, level, rc.cfg, rc.th)
	}
	c := ctxColorRGB(rc.ctxPct, rc.th)
	g := make(group, 0, 8)
	g = append(g, span{text: "CTX ", style: rc.th.fg(rc.th.p.Muted)})
	switch rc.bp.MeterFormat {
	case MeterPie:
		g = append(g,
			span{text: renderPie(rc.ctxPct), style: rc.th.fg(c)},
			span{text: spacePctString(rc.ctxPct), style: rc.th.style(c, nil, rc.ctxPct >= 80, false)},
		)
	case MeterBarOnly:
		cells := scaleBarCells(5, rc.cfg.EffectiveBarScale())
		g = append(g, renderLaserBar(rc.ctxPct, cells, c, rc.working, rc.th)...)
	default: // MeterPctOnly
		g = append(g, span{text: pctString(rc.ctxPct), style: rc.th.style(c, nil, rc.ctxPct >= 80, false)})
	}
	if level >= 3 && rc.ctxMax > 0 && !rc.cfg.HideContextTokens {
		g = append(g, span{text: " " + formatTokens(rc.usedTokens) + "/" + formatTokens(rc.ctxMax), style: rc.th.fg(rc.th.p.Dim)})
	}
	return g
}

func layoutRowZones(
	leftSegs, centerSegs, rightSegs []decoratedSegment,
	align LayoutAlignment,
	segStyle SegmentStyle,
	sep string,
	density LayoutDensity,
	cols int,
	th theme,
) (string, int) {
	if align == AlignLeft || align == AlignCenter {
		combined := make([]decoratedSegment, 0, len(leftSegs)+len(centerSegs)+len(rightSegs))
		combined = append(combined, leftSegs...)
		combined = append(combined, centerSegs...)
		combined = append(combined, rightSegs...)
		if len(combined) == 0 {
			return "", 0
		}
		side := zoneLeft
		if align == AlignCenter {
			side = zoneCenter
		}
		w, s := renderZoneDecorated(combined, side, segStyle, sep, density, th)
		if align == AlignCenter && w < cols {
			pad := (cols - w) / 2
			return spaces(pad) + s, pad + w
		}
		return s, w
	}

	lw, ls := renderZoneDecorated(leftSegs, zoneLeft, segStyle, sep, density, th)
	cw, cs := renderZoneDecorated(centerSegs, zoneCenter, segStyle, sep, density, th)
	rw, rs := renderZoneDecorated(rightSegs, zoneRight, segStyle, sep, density, th)

	if cw == 0 {
		if lw == 0 {
			if rw == 0 {
				return "", 0
			}
			if rw < cols {
				return spaces(cols-rw) + rs, cols
			}
			return rs, rw
		}
		if rw == 0 {
			return ls, lw
		}
		gap := cols - lw - rw
		if gap < 2 {
			return ls + "  " + rs, lw + 2 + rw
		}
		return ls + spaces(gap) + rs, cols
	}

	// 3-zone balanced alignment: visually center Center zone when possible.
	minTotal := lw + cw + rw
	gaps := 0
	if lw > 0 {
		gaps += 2
	}
	if rw > 0 {
		gaps += 2
	}
	if minTotal+gaps > cols {
		var b strings.Builder
		if lw > 0 {
			b.WriteString(ls)
			b.WriteString("  ")
		}
		b.WriteString(cs)
		if rw > 0 {
			b.WriteString("  ")
			b.WriteString(rs)
		}
		return b.String(), minTotal + gaps
	}

	centerStart := (cols - cw) / 2
	if lw > 0 && centerStart < lw+2 {
		centerStart = lw + 2
	}
	if rw > 0 && centerStart+cw+2 > cols-rw {
		centerStart = cols - rw - 2 - cw
	}
	var b strings.Builder
	cur := 0
	if lw > 0 {
		b.WriteString(ls)
		cur = lw
	}
	if centerStart > cur {
		b.WriteString(spaces(centerStart - cur))
		cur = centerStart
	}
	b.WriteString(cs)
	cur += cw
	if rw > 0 {
		rightGap := cols - cur - rw
		if rightGap < 2 {
			rightGap = 2
		}
		b.WriteString(spaces(rightGap))
		b.WriteString(rs)
		cur += rightGap + rw
	}
	return b.String(), cur
}

func trimAndComposeFallback(
	leftSegs, centerSegs, rightSegs []decoratedSegment,
	align LayoutAlignment,
	segStyle SegmentStyle,
	sep string,
	density LayoutDensity,
	cols int,
	th theme,
) string {
	// Drop lowest-priority trailing right segments first, then center, before hard truncating.
	r := append([]decoratedSegment(nil), rightSegs...)
	c := append([]decoratedSegment(nil), centerSegs...)
	for len(r) > 0 {
		r = r[:len(r)-1]
		if line, w := layoutRowZones(leftSegs, c, r, align, segStyle, sep, density, cols, th); w <= cols {
			return line
		}
	}
	for len(c) > 0 {
		c = c[:len(c)-1]
		if line, w := layoutRowZones(leftSegs, c, nil, align, segStyle, sep, density, cols, th); w <= cols {
			return line
		}
	}
	line, _ := layoutRowZones(leftSegs, nil, nil, align, segStyle, sep, density, cols, th)
	return hardTruncateANSI(line, cols, th.enabled)
}

func layoutContainsWidget(rows []RowLayoutSpec, target WidgetID) bool {
	for _, r := range rows {
		for _, list := range [][]WidgetID{r.Left, r.Center, r.Right} {
			for _, w := range list {
				if w == target {
					return true
				}
			}
		}
	}
	return false
}

func maxIntHUD(a, b int) int {
	if a > b {
		return a
	}
	return b
}
