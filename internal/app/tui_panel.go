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

// tuiLimitCaption sits under the big figure and names what the percentage is
// of: the limit that is tighter, or the one that is used up.
func tuiLimitCaption(pool poolView) string {
	window := map[string]string{"weekly": "weekly", "5h": "5-hour"}[pool.limitingWindow]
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
				lines = append(lines, pad(rowSpread(name, p.Gray+"paused"+p.Reset, width, p)))
				lines = append(lines, pad(p.Gray+"paused until weekly resets"+p.Reset))
			}
			return
		}
		tone := poolColor(p, poolStateFor(l.fraction))
		lines = append(lines, pad(rowSpread(name, p.Bold+tone+poolPercent(l.fraction)+p.Reset, width, p)))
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
		oneLine := width - labelWidth - 1 - len(percent) - 2 - len(reset)
		if reset == "" || oneLine < 10 {
			bar := renderMeter(tuiMeterStyle, l.fraction, maxInt(6, width-labelWidth-1-len(percent)), tone, p.Track, p.Reset)
			lines = append(lines, pad(label+bar+" "+tone+percent+p.Reset))
			if reset != "" {
				lines = append(lines, pad(strings.Repeat(" ", labelWidth)+resetColor+reset+p.Reset))
			}
			return
		}
		bar := renderMeter(tuiMeterStyle, l.fraction, oneLine, tone, p.Track, p.Reset)
		lines = append(lines, pad(label+bar+" "+tone+percent+p.Reset+"  "+resetColor+reset+p.Reset))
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
			lines = append(lines, pad(fmt.Sprintf("%-*s", labelWidth, "5-hour")+p.Gray+reason+p.Reset))
		} else {
			lines = append(lines, pad(fmt.Sprintf("%-*s", labelWidth, "5-hour")+p.Gray+"paused"+p.Reset))
			lines = append(lines, pad(strings.Repeat(" ", labelWidth)+p.Gray+"until weekly resets"+p.Reset))
		}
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

// formatHorizonBayRail formats one telemetry rail row and its reset info line.
func formatHorizonBayRail(p palette, lang string, pool poolView, lim poolLimit, isWeekly bool, railW, rightW int, now time.Time) (string, string) {
	muted := p.muted()
	if !lim.present {
		if !isWeekly && pool.paused {
			return muted + fitVisible(tuiT(lang, "win_5h"), 3, p) + p.Reset + muted + tuiT(lang, "paused_weekly") + p.Reset, ""
		}
		return "", ""
	}
	label := tuiT(lang, "win_5h")
	winLabel := tuiT(lang, "win_5h_label")
	if isWeekly {
		label = tuiT(lang, "win_wk")
		winLabel = tuiT(lang, "win_wk_label")
	}
	tone := tuiHorizonPoolTone(p, poolStateFor(lim.fraction), lim.fraction)
	bar := renderMeter(meterLine, lim.fraction, railW, tone, p.Track, p.Reset)
	pct := fmt.Sprintf("%3d%%", int(math.Round(max(0, min(1, lim.fraction))*100)))
	suffix := " · " + winLabel
	if !isWeekly && !lim.resetAt.IsZero() {
		if left := lim.resetAt.Sub(now); left > 0 {
			suffix = " · " + formatDuration(left.Seconds())
		} else {
			suffix = " · " + lim.resetAt.Local().Format("15:04")
		}
	}
	line := muted + fitVisible(label, 3, p) + p.Reset + bar + " " + tone + pct + p.Reset + muted + suffix + p.Reset
	info := ""
	if !lim.resetAt.IsZero() {
		if left := lim.resetAt.Sub(now); left > 0 {
			info = p.Gray + tuiT(lang, "resets_in") + " " + formatDuration(left.Seconds()) + " · " + winLabel + p.Reset
		} else {
			info = p.Yellow + "refresh due" + p.Reset
		}
	}
	return fitVisible(line, rightW, p), info
}

// renderHorizonBayColumn draws one pool column with slim digits and weekly-first rails.
func renderHorizonBayColumn(p palette, lang string, pool poolView, colW int, showSub bool, errReason, staleNote string, now time.Time) []string {
	muted := p.muted()
	tickFg := firstString(p.Tick, muted)
	colPad := func(s string) string { return fitVisible(s, colW, p) }
	title := p.Gray + p.Bold + tuiBayPoolTitle(lang, pool) + p.Reset
	sub := ""
	if showSub {
		sub = muted + tuiT(lang, "pool_reserve_sub") + p.Reset
	}
	if pool.state != poolPlenty {
		sub = tuiHorizonPoolTone(p, pool.state, pool.limiting.fraction) + p.Bold + tuiT(lang, pool.state.i18nKey()) + p.Reset
	}
	rows := []string{colPad(rowSpread(title, sub, colW, p)), colPad("")}

	pctStr := strings.TrimSuffix(poolPercent(pool.limiting.fraction), "%")
	numColor := p.White
	if pool.state != poolPlenty {
		numColor = tuiHorizonPoolTone(p, pool.state, pool.limiting.fraction)
	}
	digits := slimNumber(pctStr)
	numW := visibleWidth(digits[0]) + 3
	if len(pctStr) >= 3 && colW < 42 {
		numW = visibleWidth(digits[0]) + 2
	}
	rightW := maxInt(14, colW-numW-1)
	metaWidth := 11
	if rightW < 30 {
		metaWidth = 9
	}
	railW := maxInt(6, rightW-4-4-metaWidth)

	var rightRows [4]string
	if pool.weekly.present {
		rwk, rwkInfo := formatHorizonBayRail(p, lang, pool, pool.weekly, true, railW, rightW, now)
		rightRows[0] = rwk
		if pool.fiveHour.present || pool.paused {
			r5h, r5hInfo := formatHorizonBayRail(p, lang, pool, pool.fiveHour, false, railW, rightW, now)
			if rwkInfo != "" {
				rightRows[1] = "   " + rwkInfo
			} else if r5hInfo != "" {
				rightRows[1] = "   " + r5hInfo
			}
			rightRows[2] = r5h
		} else if rwkInfo != "" {
			rightRows[1] = "   " + rwkInfo
		}
	} else if pool.fiveHour.present || pool.paused {
		r5h, r5hInfo := formatHorizonBayRail(p, lang, pool, pool.fiveHour, false, railW, rightW, now)
		rightRows[0] = r5h
		if r5hInfo != "" {
			rightRows[1] = "   " + r5hInfo
		}
	}
	switch {
	case pool.state == poolUsedUp && pool.backIn > 0:
		rightRows[3] = "   " + p.Red + p.Bold + tuiT(lang, "back_in") + " " + formatDuration(pool.backIn.Seconds()) + p.Reset
	case errReason != "" && staleNote == "":
		rightRows[3] = "   " + p.Yellow + errReason + p.Reset
	case staleNote != "":
		rightRows[3] = "   " + p.Yellow + staleNote + p.Reset
	default:
		rightRows[3] = "   " + tickFg + tuiTickRuler(railW) + p.Reset
	}

	for r := 0; r < 3; r++ {
		numCell := numColor + p.Bold + digits[r] + p.Reset
		if r == 2 {
			numCell += muted + " %" + p.Reset
		}
		rows = append(rows, colPad(fitVisible(numCell, numW, p)+" "+rightRows[r]))
	}
	return append(rows, colPad(strings.Repeat(" ", numW)+" "+rightRows[3]))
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

func renderHorizonBayShortRows(p palette, lang string, ordered []poolView, errReason, staleNote string, width, innerMax int, now time.Time) []string {
	muted := p.muted()
	var rows []string
	for _, pool := range ordered {
		if len(rows) >= innerMax || (len(rows) >= innerMax-1 && errReason != "") {
			break
		}
		tone := tuiHorizonPoolTone(p, pool.state, pool.limiting.fraction)
		railW := maxInt(10, minInt(24, width-32))
		bar := renderMeter(meterLine, pool.limiting.fraction, railW, tone, p.Track, p.Reset)
		reset := tuiResetText(pool.limiting, now)
		line := "  " + fitVisible(p.Gray+p.Bold+tuiBayPoolTitle(lang, pool)+p.Reset, 16, p) + " " + bar + " " +
			p.secondary() + fitVisible(poolPercent(pool.limiting.fraction), 4, p) + p.Reset + "  " + muted + reset + p.Reset
		rows = append(rows, line)
	}
	if errReason != "" && len(rows) < innerMax {
		rows = append(rows, "  "+p.Yellow+errReason+p.Reset)
	} else if staleNote != "" && len(rows) < innerMax {
		rows = append(rows, "  "+p.Yellow+staleNote+p.Reset)
	}
	return tuiWrapPanelSurface(p, rows, width, "")
}

func renderHorizonBayBody(p palette, lang string, ordered []poolView, errReason, staleNote string, innerW int, now time.Time) []string {
	muted := p.muted()
	sep := p.Track + "│" + p.Reset
	var body []string
	switch {
	case len(ordered) >= 3 && innerW >= 84:
		colW := (innerW - 4) / 3
		c0 := renderHorizonBayColumn(p, lang, ordered[0], colW, false, errReason, staleNote, now)
		c1 := renderHorizonBayColumn(p, lang, ordered[1], colW, false, errReason, staleNote, now)
		c2 := renderHorizonBayColumn(p, lang, ordered[2], innerW-4-2*colW, false, errReason, staleNote, now)
		for i := range c0 {
			body = append(body, "  "+c0[i]+" "+sep+" "+c1[i]+" "+sep+" "+c2[i]+"  ")
		}
	case len(ordered) >= 2:
		half := (innerW - 3) / 2
		left := renderHorizonBayColumn(p, lang, ordered[0], half, half >= 44, errReason, staleNote, now)
		right := renderHorizonBayColumn(p, lang, ordered[1], half, half >= 44, errReason, staleNote, now)
		midSep := sep
		if innerW-3-2*half > 0 {
			midSep = " " + sep
		}
		for i := range left {
			body = append(body, "  "+left[i]+" "+midSep+" "+right[i]+"  ")
		}
		for _, extra := range ordered[2:] {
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
	default:
		for _, r := range renderHorizonBayColumn(p, lang, ordered[0], innerW, true, errReason, staleNote, now) {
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
		msg := p.muted() + "Select an account to inspect reserve." + p.Reset
		return tuiWrapPanelSurface(p, []string{"", "  " + msg, ""}, width, "")
	}
	view := a.tuiAccountView(state, email, now)
	age, hasAge := quotaAge(account, now)
	staleNote := ""
	if hasAge && age > tuiStaleQuotaAge {
		staleNote = "updated " + formatDuration(age.Seconds()) + " ago"
	}
	errReason := tuiText(state.quotaErrors[email])
	if strings.HasPrefix(errReason, eligibilityErrorPrefix) {
		errReason = ""
	}
	if card, handled := renderHorizonBayStateCard(p, lang, view, account, errReason, width, maxRows, now); handled {
		return card
	}

	ordered := tuiOrderPoolsForBay(state.tweenPools("detail", view.pools, now))
	innerMax := maxRows
	if p.PanelBg == "" && maxRows > 0 {
		innerMax = maxInt(1, maxRows-2)
	}
	if maxRows > 0 && innerMax < 8 {
		return renderHorizonBayShortRows(p, lang, ordered, errReason, staleNote, width, innerMax, now)
	}

	body := renderHorizonBayBody(p, lang, ordered, errReason, staleNote, maxInt(1, width-4), now)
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

func tuiHorizonCompactSummaryRow(p palette, lang string, account Account, pools []poolView, now time.Time) string {
	best5h := 1.0
	found5h := false
	for _, pool := range pools {
		if pool.fiveHour.present && (!found5h || pool.fiveHour.fraction < best5h) {
			best5h = pool.fiveHour.fraction
			found5h = true
		}
	}
	summary := p.Green + tuiT(lang, "autoswap_armed") + p.Reset
	if found5h {
		sumTone := tuiHorizonPoolTone(p, poolStateFor(best5h), best5h)
		summary = sumTone + fmt.Sprintf("%s %s · %s", tuiT(lang, "win_5h_label"), poolPercent(best5h), tuiT(lang, "autoswap_armed")) + p.Reset
	}
	if age, ok := quotaAge(account, now); ok && age > tuiStaleQuotaAge {
		summary = p.Yellow + "updated " + formatDuration(age.Seconds()) + " ago" + p.Reset
	}
	return " " + summary
}

// tuiHorizonCompactBay renders the compact 3–4 row PanelBg bay for narrow panes (like 50x24).
func (a *Application) tuiHorizonCompactBay(state *tuiState, width, maxRows int) []string {
	if maxRows <= 0 {
		return nil
	}
	lang := tuiStateLang(state)
	p := a.p
	muted := p.muted()
	now := a.renderTime()
	email, account, ok := state.selectedAccount()
	if !ok {
		return nil
	}
	view := a.tuiAccountView(state, email, now)
	if view.verify != nil || view.needsAttention || len(view.pools) == 0 {
		if view.verify != nil {
			msg := "verify [w]"
			if view.verify.URL == "" {
				msg = "run 'agy' to verify"
			}
			return tuiWrapPanelSurface(p, []string{
				" " + p.Red + p.Bold + "△ " + tuiT(lang, "verify_required") + p.Reset,
				" " + p.secondary() + msg + p.Reset,
			}, width, p.Red)
		}
		if view.needsAttention {
			return tuiWrapPanelSurface(p, []string{
				" " + p.Yellow + p.Bold + "△ Needs re-auth" + p.Reset,
				" " + p.secondary() + "agy-swap add" + p.Reset,
			}, width, p.Yellow)
		}
		return tuiWrapPanelSurface(p, []string{
			" " + muted + "Waiting for quota refresh (r)" + p.Reset,
		}, width, "")
	}

	pools := tuiOrderPoolsForBay(state.tweenPools("detail", view.pools, now))
	var rows []string
	railW := maxInt(6, maxInt(8, width-2)-25)
	for _, pool := range pools {
		if len(rows) >= maxRows-1 && maxRows >= 3 {
			break
		}
		lim := pool.weekly
		winTag := "wk"
		if !lim.present && pool.fiveHour.present {
			lim = pool.fiveHour
			winTag = "5h"
		}
		shortName := "Pool"
		switch pool.id {
		case "gemini":
			shortName = "Gem " + winTag
		case "third_party":
			shortName = "C/G " + winTag
		case "argon":
			shortName = "Arg " + winTag
		}
		tone := tuiHorizonPoolTone(p, poolStateFor(lim.fraction), lim.fraction)
		bar := renderMeter(meterLine, lim.fraction, railW, tone, p.Track, p.Reset)
		dur := ""
		if !lim.resetAt.IsZero() && lim.resetAt.After(now) {
			dur = formatDuration(lim.resetAt.Sub(now).Seconds())
		}
		pct := fmt.Sprintf("%3s", poolPercent(lim.fraction))
		rows = append(rows, " "+p.Gray+fitVisible(shortName, 7, p)+p.Reset+" "+bar+" "+p.secondary()+pct+p.Reset+"  "+muted+dur+p.Reset)
	}
	if len(rows) < maxRows {
		rows = append(rows, tuiHorizonCompactSummaryRow(p, lang, account, pools, now))
	}
	if len(rows) < maxRows && width >= 38 {
		rows = append(rows, " "+muted+tuiT(lang, "vault_sealed")+" · "+tuiT(lang, "synced")+p.Reset)
	}
	if len(rows) > maxRows {
		rows = rows[:maxRows]
	}
	return tuiWrapPanelSurface(p, rows, width, "")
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
