package app

import (
	"fmt"
	"math"
	"strings"
	"time"
)

func (state poolState) word() string {
	switch state {
	case poolLow:
		return "LOW"
	case poolNearlyOut:
		return "NEARLY OUT"
	case poolUsedUp:
		return "USED UP"
	}
	return "PLENTY"
}

func poolColor(p palette, state poolState) string {
	switch state {
	case poolLow:
		return p.Yellow
	case poolNearlyOut, poolUsedUp:
		return p.Red
	}
	return p.Green
}

func poolPercent(fraction float64) string {
	return fmt.Sprintf("%d%%", int(math.Round(max(0, min(1, fraction))*100)))
}

// rowSpread puts left and right on one row of exactly width columns.
func rowSpread(left, right string, width int, p palette) string {
	gap := width - visibleWidth(left) - visibleWidth(right)
	if gap < 1 {
		return fitVisible(left, width, p)
	}
	return left + strings.Repeat(" ", gap) + right
}

func tuiResetText(limit poolLimit, now time.Time) string {
	if limit.resetAt.IsZero() {
		return ""
	}
	if left := limit.resetAt.Sub(now); left > 0 {
		return "resets in " + formatDuration(left.Seconds())
	}
	return "refresh due"
}

func (pool poolView) otherLabel(lang string) string {
	switch pool.otherWindow {
	case "daily":
		return tuiT(lang, "window_daily")
	case "monthly":
		return tuiT(lang, "window_monthly")
	default:
		return tuiT(lang, "window_plan")
	}
}

// tuiLimitCaption sits under the big figure and names what the percentage is
// of: the limit that is tighter, or the one that is used up.
func tuiLimitCaption(pool poolView) string {
	window := map[string]string{"weekly": "weekly", "5h": "5-hour"}[pool.limitingWindow]
	if window == "" {
		// Unified plans report one "plan" limit instead of named windows.
		window = firstString(pool.limitingWindow, "plan")
	}
	if pool.state == poolUsedUp {
		return "% left · " + window + " limit used up"
	}
	return "% of the " + window + " limit left"
}

// tuiPoolPanelLines is the body of one pool's gauge panel, every row exactly
// width columns wide. The border is added by tuiBox.
func tuiPoolPanelLines(p palette, pool poolView, now time.Time, width int, digits tuiDigits) []string {
	return tuiPoolPanelScaled(p, pool, now, width, digits, 1, 0, 1)
}

// tuiPoolPanelScaled is tuiPoolPanelLines with the digits and bars grown by
// scale, gap extra blank rows between the sections and bars thick rows tall.
func tuiPoolPanelScaled(p palette, pool poolView, now time.Time, width int, digits tuiDigits, scale, gap, thick int) []string {
	scale, gap, thick = maxInt(1, scale), maxInt(0, gap), maxInt(1, thick)
	blank := func(lines *[]string, pad func(string) string) {
		for i := 0; i <= gap; i++ {
			*lines = append(*lines, pad(""))
		}
	}
	color := poolColor(p, pool.state)
	pad := func(value string) string { return fitVisible(value, width, p) }
	var lines []string
	title := p.Bold + p.White + strings.ToUpper(pool.label) + p.Reset
	lines = append(lines, pad(rowSpread(title, tuiChip(p, color, pool.state.word()), width, p)))
	if digits != tuiDigits(0) {
		rows := 5
		if digits == digitsThree || (scale == 1 && pool.state == poolPlenty) {
			rows = 3
		}
		lines = append(lines, pad(""))
		digitsOnly := strings.TrimSuffix(poolPercent(pool.limiting.fraction), "%")
		figure := bigNumber(digitsOnly, rows)
		if rows == 5 && scale > 1 {
			figure = bigNumberScaled(digitsOnly, scale)
		}
		caption := tuiLimitCaption(pool)
		indent := ""
		if scale > 1 {
			indent = strings.Repeat(" ", maxInt(0, (width-visibleWidth(figure[0]))/2))
		}
		for _, row := range figure {
			lines = append(lines, pad(indent+color+row+p.Reset))
		}
		if scale > 1 {
			indent = strings.Repeat(" ", maxInt(0, (width-len([]rune(caption)))/2))
		}
		lines = append(lines, pad(indent+p.Gray+caption+p.Reset))
	}
	blank(&lines, pad)
	limit := func(name string, l poolLimit, other poolLimit) {
		if !l.present {
			if name == "5-hour" && pool.paused {
				lines = append(lines, pad(rowSpread(p.secondary()+name+p.Reset, p.Gray+"paused"+p.Reset, width, p)))
				lines = append(lines, pad(p.Gray+"paused until weekly resets"+p.Reset))
			}
			return
		}
		tone := poolColor(p, poolStateFor(l.fraction))
		lines = append(lines, pad(rowSpread(p.secondary()+name+p.Reset, p.Bold+tone+poolPercent(l.fraction)+p.Reset, width, p)))
		if scale > 1 || thick > 1 {
			for _, row := range renderThickMeter(p, l.fraction, width, maxInt(1, thick), tone) {
				lines = append(lines, pad(row))
			}
		} else {
			lines = append(lines, pad(renderMeter(tuiMeterStyle, l.fraction, width, tone, p.Track, p.Reset)))
		}
		if reset := tuiResetText(l, now); reset != "" {
			lines = append(lines, pad(p.Gray+reset+p.Reset))
		}
	}
	limit("Weekly", pool.weekly, pool.fiveHour)
	if pool.weekly.present && (pool.fiveHour.present || pool.paused) {
		blank(&lines, pad)
	}
	limit("5-hour", pool.fiveHour, pool.weekly)
	if pool.other.present {
		if pool.weekly.present || pool.fiveHour.present {
			blank(&lines, pad)
		}
		limit(pool.otherLabel("en"), pool.other, pool.fiveHour)
	}
	switch {
	case pool.state == poolUsedUp && pool.backIn > 0:
		blank(&lines, pad)
		lines = append(lines, pad(p.Bold+p.Red+"back in "+formatDuration(pool.backIn.Seconds())+p.Reset))
	case pool.state == poolUsedUp:
		blank(&lines, pad)
		lines = append(lines, pad(p.Bold+p.Red+"used up"+p.Reset))
	case pool.state != poolPlenty:
		blank(&lines, pad)
		lines = append(lines, pad(p.Bold+color+"still usable"+p.Reset))
	}
	return lines
}

// tuiPoolInlineLines is a pool with the 3-row digits beside its bars: a header
// and four rows, every row exactly width columns.
func tuiPoolInlineLines(p palette, pool poolView, now time.Time, width int) []string {
	const digitWidth = 14
	color := poolColor(p, pool.state)
	pad := func(value string) string { return fitVisible(value, width, p) }
	title := p.Bold + p.White + strings.ToUpper(pool.label) + p.Reset
	lines := []string{pad(rowSpread(title, tuiChip(p, color, pool.state.word()), width, p))}
	right := width - digitWidth - 1
	digits := bigNumber(strings.TrimSuffix(poolPercent(pool.limiting.fraction), "%"), 3)
	rowsRight := make([]string, 0, 4)
	limit := func(name string, l poolLimit, isLimiting bool) {
		tone := poolColor(p, poolStateFor(l.fraction))
		percent := fmt.Sprintf("%4s", poolPercent(l.fraction))
		label := fmt.Sprintf("%-8s", name)
		bar := renderMeter(tuiMeterStyle, l.fraction, maxInt(4, right-8-1-len(percent)), tone, p.Track, p.Reset)
		rowsRight = append(rowsRight, label+bar+" "+tone+percent+p.Reset)
		reset, resetColor := tuiResetText(l, now), p.Gray
		if isLimiting && pool.state == poolUsedUp && pool.backIn > 0 {
			reset, resetColor = "back in "+formatDuration(pool.backIn.Seconds()), p.Bold+p.Red
		}
		rowsRight = append(rowsRight, strings.Repeat(" ", 8)+resetColor+reset+p.Reset)
	}
	if pool.weekly.present {
		limit("Weekly", pool.weekly, pool.limitingWindow == "weekly")
	}
	switch {
	case pool.fiveHour.present:
		limit("5-hour", pool.fiveHour, pool.limitingWindow == "5h")
	case pool.paused:
		rowsRight = append(rowsRight, fmt.Sprintf("%-8s", "5-hour")+p.Gray+"paused"+p.Reset, strings.Repeat(" ", 8)+p.Gray+"until weekly resets"+p.Reset)
	}
	if pool.other.present {
		limit(pool.otherLabel("en"), pool.other, pool.limitingWindow != "weekly" && pool.limitingWindow != "5h")
	}
	for i := 0; i < 4; i++ {
		left := strings.Repeat(" ", digitWidth)
		if i < 3 {
			left = fitVisible(color+digits[i]+p.Reset, digitWidth, p)
			if i == 2 {
				left = fitVisible(color+digits[i]+" %"+p.Reset, digitWidth, p)
			}
		}
		rest := ""
		if i < len(rowsRight) {
			rest = rowsRight[i]
		}
		lines = append(lines, pad(left+" "+rest))
	}
	return lines
}

// tuiBox groups a panel's lines into a solid obsidian card or outlined box without color.
func tuiBox(p palette, lines []string, width int, borderColor string) []string {
	inner := maxInt(1, width-4)
	if p.PanelBg != "" {
		if borderColor == "" {
			borderColor = p.Track
		}
		edge := borderColor + p.PanelBg + "▌" + p.Reset + p.PanelBg
		card := []string{edge + strings.Repeat(" ", width-1) + p.Reset}
		for _, line := range lines {
			content := strings.ReplaceAll(fitVisible(line, inner, p), p.Reset, p.Reset+p.PanelBg)
			card = append(card, edge+" "+content+"  "+p.Reset)
		}
		return append(card, edge+strings.Repeat(" ", width-1)+p.Reset)
	}
	if borderColor == "" {
		borderColor = p.DarkGray
	}
	edge := func(left, right string) string {
		return borderColor + left + strings.Repeat("─", width-2) + right + p.Reset
	}
	box := []string{edge("╭", "╮")}
	for _, line := range lines {
		box = append(box, borderColor+"│"+p.Reset+" "+fitVisible(line, inner, p)+" "+borderColor+"│"+p.Reset)
	}
	return append(box, edge("╰", "╯"))
}

// tuiPoolCompactLines renders a pool without big digits for narrow screens.
func tuiPoolCompactLines(p palette, pool poolView, now time.Time, width int) []string {
	const labelWidth = 8
	color := poolColor(p, pool.state)
	pad := func(value string) string { return fitVisible(value, width, p) }
	title := p.Bold + p.White + strings.ToUpper(pool.label) + p.Reset
	lines := []string{pad(rowSpread(title, tuiChip(p, color, pool.state.word()), width, p))}
	limit := func(name string, l poolLimit, isLimiting bool) {
		tone := poolColor(p, poolStateFor(l.fraction))
		reset := tuiResetText(l, now)
		resetColor := p.Gray
		if isLimiting && pool.state == poolUsedUp && pool.backIn > 0 {
			reset, resetColor = "back in "+formatDuration(pool.backIn.Seconds()), p.Bold+p.Red
		}
		percent := fmt.Sprintf("%4s", poolPercent(l.fraction))
		label := fmt.Sprintf("%-*s", labelWidth, name)
		styledLabel := p.secondary() + label + p.Reset
		oneLine := width - labelWidth - 1 - len(percent) - 2 - len(reset)
		if reset == "" || oneLine < 10 {
			bar := renderMeter(tuiMeterStyle, l.fraction, maxInt(6, width-labelWidth-1-len(percent)), tone, p.Track, p.Reset)
			lines = append(lines, pad(styledLabel+bar+" "+tone+percent+p.Reset))
			if reset != "" {
				lines = append(lines, pad(strings.Repeat(" ", labelWidth)+resetColor+reset+p.Reset))
			}
			return
		}
		bar := renderMeter(tuiMeterStyle, l.fraction, oneLine, tone, p.Track, p.Reset)
		lines = append(lines, pad(styledLabel+bar+" "+tone+percent+p.Reset+"  "+resetColor+reset+p.Reset))
	}
	if pool.weekly.present {
		limit("Weekly", pool.weekly, pool.limitingWindow == "weekly")
	}
	switch {
	case pool.fiveHour.present:
		limit("5-hour", pool.fiveHour, pool.limitingWindow == "5h")
	case pool.paused:
		const reason = "paused until weekly resets"
		if width-labelWidth >= len(reason) {
			lines = append(lines, pad(p.secondary()+fmt.Sprintf("%-*s", labelWidth, "5-hour")+p.Reset+p.Gray+reason+p.Reset))
		} else {
			lines = append(lines, pad(p.secondary()+fmt.Sprintf("%-*s", labelWidth, "5-hour")+p.Reset+p.Gray+"paused"+p.Reset))
			lines = append(lines, pad(strings.Repeat(" ", labelWidth)+p.Gray+"until weekly resets"+p.Reset))
		}
	}
	if pool.other.present {
		limit(pool.otherLabel("en"), pool.other, pool.limitingWindow != "weekly" && pool.limitingWindow != "5h")
	}
	return lines
}

// tuiHorizonPoolTone chooses the Horizon v7 rail color: Coral for nearly-out/used-up,
// Amber for low, Cobalt Blue for mid-reserve (<70%), and Sage Green for high reserve.
func tuiHorizonPoolTone(p palette, st poolState, frac float64) string {
	switch st {
	case poolNearlyOut, poolUsedUp:
		return p.Red
	case poolLow:
		return p.Yellow
	}
	if frac < 0.70 && p.Blue != "" {
		return p.Blue
	}
	return p.Green
}

// tuiOrderPoolsForBay orders pools as Gemini first (left), Claude/GPT-OSS second (right),
// and Argon (or others) third, matching the Horizon v7 Telemetry Bay layout.
func tuiOrderPoolsForBay(pools []poolView) []poolView {
	if len(pools) <= 1 {
		return pools
	}
	rank := func(id string) int {
		switch id {
		case "gemini":
			return 0
		case "third_party":
			return 1
		case "argon":
			return 2
		default:
			return 3
		}
	}
	ordered := append([]poolView(nil), pools...)
	for i := 0; i < len(ordered); i++ {
		for j := i + 1; j < len(ordered); j++ {
			if rank(ordered[j].id) < rank(ordered[i].id) {
				ordered[i], ordered[j] = ordered[j], ordered[i]
			}
		}
	}
	return ordered
}

func tuiBayPoolTitle(lang string, pool poolView) string {
	switch pool.id {
	case "third_party":
		return tuiT(lang, "pool_cg")
	case "gemini":
		return tuiT(lang, "pool_gemini")
	case "argon":
		return tuiT(lang, "pool_argon")
	default:
		return strings.ToUpper(pool.label)
	}
}

func tuiTickRuler(width int) string {
	if width <= 4 {
		return strings.Repeat("·", maxInt(1, width))
	}
	var b strings.Builder
	step := maxInt(3, width/4)
	for i := 0; i < width; i++ {
		switch {
		case i == 0 || i == width-1 || i%step == 0:
			b.WriteRune('╵')
		case i%maxInt(2, step/2) == 0:
			b.WriteRune('·')
		default:
			b.WriteByte(' ')
		}
	}
	return b.String()
}

func tuiWrapPanelSurface(p palette, rows []string, width int, accentFg string) []string {
	if p.PanelBg != "" {
		out := make([]string, len(rows))
		for i, row := range rows {
			fitted := fitVisible(row, width, p)
			if accentFg != "" {
				fitted = accentFg + p.Bold + tuiSelectionBar + p.Reset + p.PanelBg + visibleSpan(fitted, 1, width)
			}
			body := strings.ReplaceAll(fitted, p.Reset, p.Reset+p.PanelBg)
			out[i] = p.PanelBg + body + p.Reset
		}
		return out
	}
	inner := maxInt(1, width-4)
	border := firstString(p.Track, p.DarkGray)
	if accentFg != "" {
		border = accentFg
	}
	box := []string{border + "╭" + strings.Repeat("─", maxInt(1, width-2)) + "╮" + p.Reset}
	for _, row := range rows {
		box = append(box, border+"│"+p.Reset+" "+fitVisible(row, inner, p)+" "+border+"│"+p.Reset)
	}
	box = append(box, border+"╰"+strings.Repeat("─", maxInt(1, width-2))+"╯"+p.Reset)
	return box
}

// bayRailSuffix is the plain text after a rail's percentage: the window name
// for the weekly rail, the time left for the 5h rail.
func bayRailSuffix(lang string, lim poolLimit, isWeekly bool, now time.Time) string {
	if !lim.present {
		return ""
	}
	if isWeekly {
		return " · " + tuiT(lang, "win_wk_label")
	}
	if !lim.resetAt.IsZero() {
		if left := lim.resetAt.Sub(now); left > 0 {
			return " · " + formatDuration(left.Seconds())
		}
		return " · " + lim.resetAt.Local().Format("15:04")
	}
	return " · " + tuiT(lang, "win_5h_label")
}

// bayRailFixedW is the rail row width besides the bar and suffix: the
// three-column label, the space after the bar and the percentage.
const bayRailFixedW = 3 + 1 + 4

// formatHorizonBayRail formats one telemetry rail row and its reset info line.
// The suffix is left out when the column has no room for it; the info line
// falls back to shorter forms so it never needs an ellipsis.
func poolLimitingResetPassed(pool poolView) bool {
	return (pool.limitingWindow == "weekly" && pool.weeklyResetPassed) ||
		(pool.limitingWindow == "5h" && pool.fiveHourResetPassed)
}

func formatHorizonBayRail(p palette, lang string, pool poolView, lim poolLimit, isWeekly, showSuffix bool, railW, rightW int, now time.Time) (string, string) {
	muted := p.muted()
	if !lim.present {
		if !isWeekly && pool.paused {
			return muted + fitVisible(tuiT(lang, "win_5h"), 3, p) + p.Reset + muted + tuiT(lang, "paused_weekly") + p.Reset, ""
		}
		return "", ""
	}
	label := tuiT(lang, "win_5h")
	winLabel := tuiT(lang, "win_5h_label")
	switch {
	case isWeekly:
		label = tuiT(lang, "win_wk")
		winLabel = tuiT(lang, "win_wk_label")
	case !pool.fiveHour.present && pool.other.present && pool.otherWindow != "" && pool.otherWindow != "plan":
		label, winLabel = compactWindowTag(pool.otherWindow), pool.otherLabel(lang)
	case pool.limitingWindow == "" && !pool.fiveHour.present && !pool.weekly.present && pool.other.present:
		label, winLabel = "plan", "plan"
	}
	if (isWeekly && pool.weeklyResetPassed) || (!isWeekly && pool.fiveHourResetPassed) {
		note := firstFitting(maxInt(6, rightW-3), "reset · verify", "reset?")
		if isWeekly {
			note = firstFitting(maxInt(6, rightW-3), "reset passed", "reset?")
		}
		line := muted + fitVisible(label, 3, p) + p.Reset + muted + note + p.Reset
		return fitVisible(line, rightW, p), ""
	}
	tone := tuiHorizonPoolTone(p, poolStateFor(lim.fraction), lim.fraction)
	bar := renderMeter(meterLine, lim.fraction, railW, tone, p.Track, p.Reset)
	pct := fmt.Sprintf("%3d%%", int(math.Round(max(0, min(1, lim.fraction))*100)))
	suffix := ""
	if showSuffix {
		if pool.limitingWindow == "" && !pool.fiveHour.present && !pool.weekly.present && pool.other.present {
			suffix = " · plan"
		} else {
			suffix = bayRailSuffix(lang, lim, isWeekly, now)
		}
	}
	line := muted + fitVisible(label, 3, p) + p.Reset + bar + " " + tone + pct + p.Reset + muted + suffix + p.Reset
	info := ""
	if !lim.resetAt.IsZero() {
		if left := lim.resetAt.Sub(now); left > 0 {
			resets := tuiT(lang, "resets_in") + " "
			text := firstFitting(rightW-3,
				resets+formatDuration(left.Seconds())+" · "+winLabel,
				resets+formatDuration(left.Seconds()),
				resets+compactDuration(left.Seconds()),
				formatDuration(left.Seconds()),
				compactDuration(left.Seconds()))
			info = p.Gray + text + p.Reset
		} else {
			info = p.Yellow + "refresh due" + p.Reset
		}
	}
	return fitVisible(line, rightW, p), info
}

// bayRailLayout picks one bar width for both rails of a column. Suffixes
// are dropped, weekly first, before the bar gets narrower than minRail.
func bayRailLayout(lang string, pool poolView, rightW int, now time.Time) (railW int, showWk, show5h bool) {
	const minRail = 6
	wkW := visibleWidth(bayRailSuffix(lang, pool.weekly, true, now))
	fhW := visibleWidth(bayRailSuffix(lang, pool.fiveHour, false, now))
	if !pool.weekly.present && !pool.fiveHour.present && pool.other.present {
		fhW = visibleWidth(" · plan")
	}
	base := rightW - bayRailFixedW
	if railW = base - maxInt(wkW, fhW); railW >= minRail {
		return railW, true, true
	}
	if railW = base - fhW; railW >= minRail {
		return railW, false, true
	}
	return maxInt(4, base), false, false
}

// renderHorizonBayColumn draws one pool column with slim digits and weekly-first rails.
func renderHorizonBayColumn(p palette, lang string, pool poolView, colW int, showSub bool, errReason, staleNote, catalogNote string, now time.Time) []string {
	muted := p.muted()
	tickFg := firstString(p.Tick, muted)
	colPad := func(s string) string { return fitVisible(s, colW, p) }
	title := p.Gray + p.Bold + tuiBayPoolTitle(lang, pool) + p.Reset
	sub := ""
	if showSub {
		sub = muted + tuiT(lang, "pool_reserve_sub") + p.Reset
	}
	if poolLimitingResetPassed(pool) {
		sub = muted + firstFitting(maxInt(6, colW-visibleWidth(title)-1), "reset passed", "reset?") + p.Reset
	} else if pool.state != poolPlenty {
		sub = tuiHorizonPoolTone(p, pool.state, pool.limiting.fraction) + p.Bold + tuiT(lang, pool.state.i18nKey()) + p.Reset
	}
	rows := []string{colPad(rowSpread(title, sub, colW, p)), colPad("")}

	pctStr := strings.TrimSuffix(poolPercent(pool.limiting.fraction), "%")
	numColor := p.White
	if poolLimitingResetPassed(pool) {
		numColor = muted
	} else if pool.state != poolPlenty {
		numColor = tuiHorizonPoolTone(p, pool.state, pool.limiting.fraction)
	}
	digits := slimNumber(pctStr)
	numW := visibleWidth(digits[0]) + 3
	if len(pctStr) >= 3 && colW < 42 {
		numW = visibleWidth(digits[0]) + 2
	}
	rightW := maxInt(14, colW-numW-1)
	railW, showWk, show5h := bayRailLayout(lang, pool, rightW, now)

	var rightRows [4]string
	switch {
	case pool.weekly.present:
		rwk, rwkInfo := formatHorizonBayRail(p, lang, pool, pool.weekly, true, showWk, railW, rightW, now)
		rightRows[0] = rwk
		if pool.fiveHour.present || pool.paused {
			r5h, r5hInfo := formatHorizonBayRail(p, lang, pool, pool.fiveHour, false, show5h, railW, rightW, now)
			if rwkInfo != "" {
				rightRows[1] = "   " + rwkInfo
			} else if r5hInfo != "" {
				rightRows[1] = "   " + r5hInfo
			}
			rightRows[2] = r5h
		} else if rwkInfo != "" {
			rightRows[1] = "   " + rwkInfo
		}
	case pool.fiveHour.present || pool.paused:
		r5h, r5hInfo := formatHorizonBayRail(p, lang, pool, pool.fiveHour, false, show5h, railW, rightW, now)
		rightRows[0] = r5h
		if r5hInfo != "" {
			rightRows[1] = "   " + r5hInfo
		}
	case pool.other.present:
		ro, roInfo := formatHorizonBayRail(p, lang, pool, pool.other, false, show5h, railW, rightW, now)
		rightRows[0] = ro
		if roInfo != "" {
			rightRows[1] = "   " + roInfo
		}
	}
	if pool.other.present && pool.limitingWindow == pool.otherWindow && (pool.weekly.present || pool.fiveHour.present) {
		rightRows[1] = muted + "   " + pool.otherLabel(lang) + " · " + poolPercent(pool.other.fraction) + p.Reset
	}
	var catalogNoteRow string
	switch {
	case pool.state == poolUsedUp && pool.backIn > 0:
		backStr := p.Red + p.Bold + tuiT(lang, "back_in") + " " + formatDuration(pool.backIn.Seconds()) + p.Reset
		if catalogNote != "" {
			catalogNoteRow = backStr + muted + " · " + catalogNote + p.Reset
		} else {
			rightRows[3] = "   " + backStr
		}
	case errReason != "" && staleNote == "":
		rightRows[3] = "   " + p.Yellow + errReason + p.Reset
	case staleNote != "":
		rightRows[3] = "   " + p.Yellow + staleNote + p.Reset
	case catalogNote != "":
		catalogNoteRow = muted + catalogNote + p.Reset
	default:
		rightRows[3] = "   " + tickFg + tuiTickRuler(railW) + p.Reset
	}

	for r := 0; r < 3; r++ {
		numCell := numColor + digits[r] + p.Reset
		if r == 2 {
			numCell += muted + " %" + p.Reset
		}
		rows = append(rows, colPad(fitVisible(numCell, numW, p)+" "+rightRows[r]))
	}
	if catalogNoteRow != "" {
		noteW := visibleWidth(catalogNoteRow)
		if numW+4+noteW <= colW {
			return append(rows, colPad(strings.Repeat(" ", numW)+"    "+catalogNoteRow))
		}
		if 2+noteW <= colW {
			return append(rows, colPad("  "+catalogNoteRow))
		}
		return append(rows, colPad(catalogNoteRow))
	}
	return append(rows, colPad(strings.Repeat(" ", numW)+" "+rightRows[3]))
}

func renderHorizonExcludedThirdPartyColumn(p palette, lang string, colW int, thirdPartyNote string) []string {
	muted := p.muted()
	colPad := func(s string) string { return fitVisible(s, colW, p) }
	title := p.Gray + p.Bold + tuiT(lang, "col_cg") + p.Reset
	sub := muted + firstFitting(maxInt(6, colW-visibleWidth(title)-1), "not in plan", "n/a") + p.Reset
	noteLine := ""
	if thirdPartyNote != "" {
		noteLine = muted + "  " + thirdPartyNote + p.Reset
	}
	return []string{
		colPad(rowSpread(title, sub, colW, p)),
		colPad(""),
		colPad(muted + "  Not included in plan" + p.Reset),
		colPad(noteLine),
		colPad(""),
		colPad(""),
	}
}

func renderHorizonBayStateCard(p palette, lang string, view tuiAccountView, account Account, errReason string, width, maxRows int, now time.Time) ([]string, bool) {
	if view.verify != nil {
		msg := firstString(tuiText(view.verify.Message), "Google needs this account verified before Antigravity can use it.")
		actionHint := p.White + "Run 'agy' to see Google's link, then [r] to check again" + p.Reset
		if view.verify.URL != "" {
			actionHint = p.White + "[w] open Google's verification page in the browser, then [r] to check again" + p.Reset
		}
		header := p.Red + p.Bold + "△ " + tuiT(lang, "verify_required") + p.Reset + " · " + p.secondary() + msg + p.Reset
		if view.verify.URL != "" && p.Blue != "" {
			chip := p.Blue + p.Bold + " w Link " + p.Reset
			header = rowSpread(header, chip, maxInt(1, width-4), p)
		}
		rows := []string{"", "  " + header, "  " + actionHint}
		if errReason != "" {
			rows = append(rows, "  "+p.Yellow+errReason+p.Reset)
		}
		rows = append(rows, "")
		if maxRows > 0 && len(rows) > maxRows {
			rows = rows[:maxRows]
		}
		return tuiWrapPanelSurface(p, rows, width, p.Red), true
	}
	if view.needsAttention {
		rows := []string{
			"",
			"  " + p.Yellow + p.Bold + "△ Needs re-auth" + p.Reset + " · " + p.secondary() + tuiText(view.attentionReason) + p.Reset,
			"  " + p.White + "Run 'agy-swap add' to re-authenticate or 'd' to remove" + p.Reset,
			"",
		}
		if maxRows > 0 && len(rows) > maxRows {
			rows = rows[:maxRows]
		}
		return tuiWrapPanelSurface(p, rows, width, p.Yellow), true
	}
	if len(view.pools) > 0 {
		return nil, false
	}
	rows := []string{""}
	shown := false
	for _, limit := range activeLimits(account, now) {
		if bar := formatCooldownBar(limit.Limit, p, now, tuiQuotaBarWidth(maxInt(8, width-20))); bar != "" {
			rows = append(rows, "  "+tuiDetailKV(tuiText(getString(limit.Limit, "model")), bar, maxInt(8, width-4), 14, p))
			shown = true
		}
	}
	if !shown {
		rows = append(rows, "  "+p.muted()+"Waiting for the first refresh. Press r to refresh."+p.Reset)
	}
	if errReason != "" {
		rows = append(rows, "  "+p.Yellow+errReason+p.Reset)
	}
	rows = append(rows, "")
	return tuiWrapPanelSurface(p, rows, width, ""), true
}

func formatShortDesktopCompanion(p palette, lang string, pool poolView, now time.Time) string {
	muted := p.muted()
	if !pool.weekly.present {
		return ""
	}
	if pool.fiveHour.present {
		if pool.fiveHourResetPassed {
			return p.Track + "│" + p.Reset + " " + muted + tuiT(lang, "win_5h") + " reset · verify" + p.Reset
		}
		fh := pool.fiveHour
		tone := tuiHorizonPoolTone(p, poolStateFor(fh.fraction), fh.fraction)
		pct := fmt.Sprintf("%4s", poolPercent(fh.fraction))
		dur := ""
		if !fh.resetAt.IsZero() && fh.resetAt.After(now) {
			dur = " · " + durationFor(fh.resetAt.Sub(now).Seconds(), 7)
		}
		return p.Track + "│" + p.Reset + " " + muted + tuiT(lang, "win_5h") + p.Reset + " " + tone + pct + p.Reset + muted + dur + p.Reset
	}
	if pool.paused {
		return p.Track + "│" + p.Reset + " " + muted + tuiT(lang, "win_5h") + " " + tuiT(lang, "paused_weekly") + p.Reset
	}
	return ""
}

func renderHorizonBayShortRows(p palette, lang string, ordered []poolView, thirdPartyExcluded bool, errReason, staleNote, catalogNote, thirdPartyNote string, width, innerMax int, now time.Time) []string {
	muted := p.muted()
	innerW := width
	if p.PanelBg == "" {
		innerW = maxInt(8, width-4)
	}
	var rows []string
	for _, pool := range ordered {
		if len(rows) >= innerMax || (len(rows) >= innerMax-1 && errReason != "") {
			break
		}
		primary := pool.weekly
		winLabel := tuiT(lang, "win_wk")
		primaryResetPassed := pool.weeklyResetPassed
		if !primary.present && pool.fiveHour.present {
			primary = pool.fiveHour
			winLabel = tuiT(lang, "win_5h")
			primaryResetPassed = pool.fiveHourResetPassed
		}
		companion := formatShortDesktopCompanion(p, lang, pool, now)
		titleW := 12
		title := fitVisible(p.Gray+p.Bold+tightSlashLabel(tuiBayPoolTitle(lang, pool), titleW)+p.Reset, titleW, p)
		winPrefix := muted + winLabel + p.Reset + " "
		if primaryResetPassed {
			line := "  " + title + " " + winPrefix + muted + "reset passed" + p.Reset
			if companion != "" {
				line += "  " + companion
			}
			rows = append(rows, fitVisible(line, innerW, p))
			continue
		}
		tone := tuiHorizonPoolTone(p, poolStateFor(primary.fraction), primary.fraction)
		pctStr := tone + fmt.Sprintf("%4s", poolPercent(primary.fraction)) + p.Reset
		durStr := ""
		if !primary.resetAt.IsZero() && primary.resetAt.After(now) {
			durStr = muted + " · " + durationFor(primary.resetAt.Sub(now).Seconds(), 7) + p.Reset
		}
		fixedW := 2 + titleW + 1 + visibleWidth(winPrefix) + 1 + 4 + visibleWidth(durStr)
		if companion != "" {
			fixedW += 2 + visibleWidth(companion)
		}
		railW := maxInt(6, minInt(18, innerW-fixedW-2))
		bar := renderMeter(meterLine, primary.fraction, railW, tone, p.Track, p.Reset)
		line := "  " + title + " " + winPrefix + bar + " " + pctStr + durStr
		if companion != "" {
			line += "  " + companion
		}
		rows = append(rows, fitVisible(line, innerW, p))
	}
	if thirdPartyExcluded && len(rows) < innerMax {
		msg := "Not included in plan"
		if thirdPartyNote != "" {
			msg += " · " + thirdPartyNote
		}
		titleW := 12
		title := fitVisible(p.Gray+p.Bold+tightSlashLabel(tuiT(lang, "col_cg"), titleW)+p.Reset, titleW, p)
		rows = append(rows, fitVisible("  "+title+" "+muted+msg+p.Reset, innerW, p))
	}
	if len(rows) < innerMax {
		switch {
		case errReason != "":
			rows = append(rows, "  "+p.Yellow+errReason+p.Reset)
		case staleNote != "":
			rows = append(rows, "  "+p.Yellow+staleNote+p.Reset)
		case catalogNote != "":
			rows = append(rows, "  "+muted+catalogNote+p.Reset)
		}
	}
	return tuiWrapPanelSurface(p, rows, width, "")
}

// bayThreeColumnMinW is the narrowest bay that gives each of three pool
// columns room for its rails and reset line.
const bayThreeColumnMinW = 108

func assignBayCatalogNotes(ordered []poolView, catalogNote string, cols int) []string {
	notes := make([]string, cols)
	if catalogNote == "" || cols <= 0 {
		return notes
	}
	limit := minInt(len(ordered), cols)
	for i := 0; i < limit; i++ {
		if ordered[i].id == poolGemini {
			notes[i] = catalogNote
			return notes
		}
	}
	notes[0] = catalogNote
	return notes
}

func renderHorizonBayBody(p palette, lang string, ordered []poolView, thirdPartyExcluded bool, errReason, staleNote, catalogNote, thirdPartyNote string, innerW int, now time.Time) []string {
	muted := p.muted()
	sep := p.Track + "│" + p.Reset
	var body []string
	switch {
	case len(ordered) >= 3 && innerW >= bayThreeColumnMinW:
		// Two " │ " separators take six columns between the three pools.
		colW := (innerW - 6) / 3
		notes := assignBayCatalogNotes(ordered, catalogNote, 3)
		c0 := renderHorizonBayColumn(p, lang, ordered[0], colW, false, errReason, staleNote, notes[0], now)
		c1 := renderHorizonBayColumn(p, lang, ordered[1], colW, false, errReason, staleNote, notes[1], now)
		c2 := renderHorizonBayColumn(p, lang, ordered[2], innerW-6-2*colW, false, errReason, staleNote, notes[2], now)
		for i := range c0 {
			body = append(body, "  "+c0[i]+" "+sep+" "+c1[i]+" "+sep+" "+c2[i]+"  ")
		}
	case len(ordered) >= 2:
		half := (innerW - 3) / 2
		notes := assignBayCatalogNotes(ordered, catalogNote, 2)
		left := renderHorizonBayColumn(p, lang, ordered[0], half, half >= 44, errReason, staleNote, notes[0], now)
		right := renderHorizonBayColumn(p, lang, ordered[1], half, half >= 44, errReason, staleNote, notes[1], now)
		midSep := sep
		if innerW-3-2*half > 0 {
			midSep = " " + sep
		}
		for i := range left {
			body = append(body, "  "+left[i]+" "+midSep+" "+right[i]+"  ")
		}
		for _, extra := range ordered[2:] {
			if poolLimitingResetPassed(extra) {
				extraRow := fitVisible(p.Gray+p.Bold+tuiBayPoolTitle(lang, extra)+p.Reset, 14, p) + " " + muted + "reset passed" + p.Reset
				body = append(body, "  "+fitVisible(extraRow, innerW, p)+"  ")
				continue
			}
			tone := tuiHorizonPoolTone(p, extra.state, extra.limiting.fraction)
			railW := maxInt(10, minInt(24, innerW-36))
			bar := renderMeter(meterLine, extra.limiting.fraction, railW, tone, p.Track, p.Reset)
			meta := muted + tuiResetText(extra.limiting, now) + p.Reset
			if extra.state == poolUsedUp && extra.backIn > 0 {
				meta = p.Red + p.Bold + tuiT(lang, "back_in") + " " + formatDuration(extra.backIn.Seconds()) + p.Reset
			}
			extraRow := fitVisible(p.Gray+p.Bold+tuiBayPoolTitle(lang, extra)+p.Reset, 14, p) + " " + bar + " " +
				tone + p.Bold + fitVisible(poolPercent(extra.limiting.fraction), 4, p) + p.Reset + "  " + meta
			body = append(body, "  "+fitVisible(extraRow, innerW, p)+"  ")
		}
	case thirdPartyExcluded && len(ordered) == 1 && ordered[0].id == poolGemini:
		half := (innerW - 3) / 2
		left := renderHorizonBayColumn(p, lang, ordered[0], half, half >= 44, errReason, staleNote, catalogNote, now)
		right := renderHorizonExcludedThirdPartyColumn(p, lang, half, thirdPartyNote)
		midSep := sep
		if innerW-3-2*half > 0 {
			midSep = " " + sep
		}
		for i := range left {
			body = append(body, "  "+left[i]+" "+midSep+" "+right[i]+"  ")
		}
	default:
		for _, r := range renderHorizonBayColumn(p, lang, ordered[0], innerW, true, errReason, staleNote, catalogNote, now) {
			body = append(body, "  "+r+"  ")
		}
	}
	return body
}

// tuiHorizonDesktopBay renders the full-width Obsidian PanelBg Telemetry Bay for
// the currently selected account inside g.contentWidth columns.
func (a *Application) tuiHorizonDesktopBay(state *tuiState, width, maxRows int) []string {
	lang := tuiStateLang(state)
	p := a.p
	now := a.renderTime()

	email, account, ok := state.selectedAccount()
	if !ok {
		msg := p.muted() + tuiT(lang, "quota_select") + p.Reset
		return tuiWrapPanelSurface(p, []string{"", "  " + msg, ""}, width, "")
	}
	view := a.tuiAccountView(state, email, now)
	age, hasAge := quotaAge(account, now)
	staleNote := ""
	if hasAge && age > tuiStaleQuotaAge {
		staleNote = fmt.Sprintf(tuiT(lang, "quota_updated"), formatDuration(age.Seconds()))
	}
	errReason := tuiText(state.quotaErrors[email])
	if strings.HasPrefix(errReason, eligibilityErrorPrefix) {
		errReason = ""
	}
	if card, handled := renderHorizonBayStateCard(p, lang, view, account, errReason, width, maxRows, now); handled {
		return card
	}

	ordered := tuiOrderPoolsForBay(state.tweenPools("detail", view.pools, now))
	catalogNote := accountPositiveModelSummary(account)
	thirdPartyNote := accountThirdPartyExcludedNote(account)
	innerMax := maxRows
	if p.PanelBg == "" && maxRows > 0 {
		innerMax = maxInt(1, maxRows-2)
	}
	if maxRows > 0 && innerMax < 8 {
		return renderHorizonBayShortRows(p, lang, ordered, view.thirdPartyExcluded, errReason, staleNote, catalogNote, thirdPartyNote, width, innerMax, now)
	}

	bodyW := maxInt(1, width-4)
	if p.PanelBg == "" {
		bodyW = maxInt(1, width-8)
	}
	body := renderHorizonBayBody(p, lang, ordered, view.thirdPartyExcluded, errReason, staleNote, catalogNote, thirdPartyNote, bodyW, now)
	framed := make([]string, 0, len(body)+2)
	if maxRows <= 0 || len(body)+2 <= innerMax {
		framed = append(framed, "")
		framed = append(framed, body...)
		framed = append(framed, "")
	} else {
		if len(body) < innerMax {
			framed = append(framed, "")
		}
		framed = append(framed, body...)
		if len(framed) > innerMax {
			framed = framed[:innerMax]
		}
	}
	return tuiWrapPanelSurface(p, framed, width, "")
}

func (state poolState) i18nKey() string {
	switch state {
	case poolLow:
		return "status_low"
	case poolNearlyOut:
		return "status_nearly_out"
	case poolUsedUp:
		return "status_limited"
	default:
		return "status_ready"
	}
}
