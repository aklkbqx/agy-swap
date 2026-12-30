package app

import (
	"fmt"
	"strings"
	"time"
)

type meterLabels uint8

const (
	labelsAbbrev meterLabels = iota // Gem, C/G
	labelsShort                     // G, C
	labelsFull                      // Gemini, Claude/GPT
)

func (a *Application) tuiStatusColor(status tuiAccountStatus) string {
	switch status {
	case statusReady:
		return a.p.Green
	case statusLimited, statusPending:
		return a.p.muted()
	case statusVerify, statusNoToken, statusAttention:
		return a.p.Red
	}
	return a.p.Yellow
}

// tuiStatusGlyph returns the zero-color-dependency symbol for an account row.
func tuiStatusGlyph(view tuiAccountView, p palette) string {
	if view.active {
		if view.needsAttention || view.verify != nil {
			return p.Red + "△" + p.Reset
		}
		return p.Blue + "●" + p.Reset
	}
	switch view.status {
	case statusReady:
		return p.Green + "○" + p.Reset
	case statusLow, statusGeminiOnly, statusClaudeGPTOnly:
		return p.Yellow + "◇" + p.Reset
	case statusVerify, statusNoToken, statusAttention:
		return p.Red + "△" + p.Reset
	case statusLimited:
		return p.muted() + "×" + p.Reset
	default:
		return p.muted() + "·" + p.Reset
	}
}

// tuiPoolMeters draws one meter per pool, Gemini first: a label, a fractional
// bar and the percentage. A pool the account does not have shows an empty track.
func (a *Application) tuiPoolMeters(pools []poolView, labels meterLabels, barWidth int) string {
	slots := []struct{ id, long, short, full string }{
		{"gemini", "Gem", "G", "Gemini"},
		{"third_party", "C/G", "C", "Claude/GPT"},
	}
	parts := make([]string, 0, len(slots))
	for _, slot := range slots {
		label := slot.long
		switch labels {
		case labelsShort:
			label = slot.short
		case labelsFull:
			label = slot.full
		}
		var found *poolView
		for i := range pools {
			if pools[i].id == slot.id {
				found = &pools[i]
			}
		}
		if found == nil {
			parts = append(parts, a.p.Gray+label+" "+a.p.Track+strings.Repeat("▂", barWidth)+a.p.Gray+fmt.Sprintf(" %4s", "—")+a.p.Reset)
			continue
		}
		color := poolColor(a.p, found.state)
		bar := renderMeter(tuiMeterStyle, found.limiting.fraction, barWidth, color, a.p.Track, a.p.Reset)
		parts = append(parts, a.p.Gray+label+a.p.Reset+" "+bar+" "+color+fmt.Sprintf("%4s", poolPercent(found.limiting.fraction))+a.p.Reset)
	}
	return strings.Join(parts, "  ")
}

// tuiAccountBlock is one account in the list: an identity line with the status
// word on the right, then (in two-line mode) the pool meters.
func (a *Application) tuiAccountBlock(view tuiAccountView, state *tuiState, width, lines int) []string {
	// The last columns stay empty: air on the right inside the selection and hover tints.
	full := maxInt(1, width)
	padRight := 1
	if full >= 36 {
		padRight = 2
	}
	width = maxInt(1, full-padRight)
	tag := "" // the name says who it is; initials would only repeat it
	name, activeWord := a.tuiActiveName(view)
	if activeWord != "" {
		name += " " + activeWord
	}
	left := a.tuiSelectionMarker(view, state) + " " + a.tuiActiveMarker(view) + tag + " " + name
	if width >= 64 && lines == 2 {
		left += "  " + a.tuiSecondary(view.email)
	}
	word := a.tuiStatusColor(view.status) + a.p.Bold + view.status.String() + a.p.Reset
	if view.statusFlash && a.p.BodyBg != "" {
		// A status that just changed shows once on its own colour.
		word = tuiAsBackground(a.tuiStatusColor(view.status)) + tuiAsForeground(a.p.BodyBg) + a.p.Bold + view.status.String() + a.p.Reset
	}
	if view.status == statusNoToken {
		word = a.p.Yellow + a.p.Bold + "⚠ NO TOKEN" + a.p.Reset
	}
	highlight := func(rows []string) []string {
		for i, row := range rows {
			rows[i] = fitVisible(row, width, a.p) + strings.Repeat(" ", full-width)
		}
		if !view.selected || a.p.SelectBg == "" || view.banded {
			return rows
		}
		for i, row := range rows {
			rows[i] = a.p.SelectBg + strings.ReplaceAll(row, "\x1b[0m", "\x1b[0m"+a.p.SelectBg) + a.p.Reset
		}
		return rows
	}
	if lines == 1 {
		right := word
		if len(view.pools) > 0 && view.status != statusVerify && view.status != statusNoToken && view.status != statusAttention && width >= 46 {
			barWidth := 4
			right = word + "  " + a.tuiPoolMeters(view.pools, labelsShort, barWidth)
		}
		room := maxInt(1, width-visibleWidth(right)-1)
		if visibleWidth(left) > room && tag != "" {
			// The tag is the first thing to give way to a full name.
			left = a.tuiSelectionMarker(view, state) + " " + a.tuiActiveMarker(view) + " " + name
		}
		if visibleWidth(left) > room && activeWord != "" {
			// Then the word ACTIVE; the green name and dot still say it.
			plain, _ := a.tuiActiveName(view)
			left = a.tuiSelectionMarker(view, state) + " " + a.tuiActiveMarker(view) + " " + plain
		}
		return highlight([]string{fitVisible(fitVisible(left, room, a.p)+" "+right, width, a.p)})
	}
	first := rowSpread(left, word, width, a.p)
	second := a.tuiSelectionGutter(view) + "   "
	switch {
	case view.status == statusVerify:
		hint := " · run agy for link"
		if view.verify != nil && view.verify.URL != "" {
			hint = " · press w"
		}
		second += a.p.Yellow + "needs Google verification" + a.p.Reset + a.p.Gray + hint + a.p.Reset
	case len(view.pools) > 0 && view.status != statusNoToken && view.status != statusAttention:
		switch {
		case width < 40:
			second += a.tuiPoolMeters(view.pools, labelsShort, 6)
		case width >= 60:
			// Bars take whatever the names and percentages leave over.
			second += a.tuiPoolMeters(view.pools, labelsFull, minInt(40, maxInt(8, (width-34)/2)))
		default:
			second += a.tuiPoolMeters(view.pools, labelsAbbrev, maxInt(8, minInt(14, (width-24)/2)))
		}
		for _, pool := range view.pools {
			if pool.stale {
				second += "  " + a.p.Gray + "refresh due" + a.p.Reset
				break
			}
		}
	case view.needsAttention:
		second += a.p.Yellow + strings.TrimPrefix(tuiText(view.health), "⚠ ") + a.p.Reset
		if view.status == statusNoToken {
			second += a.p.Gray + " · agy-swap add" + a.p.Reset
		}
	default:
		second += a.p.Gray + tuiText(view.health) + a.p.Reset
	}
	return highlight([]string{fitVisible(first, width, a.p), fitVisible(second, width, a.p)})
}

func (a *Application) tuiAccountRows(state *tuiState, width, maxRows int) []string {
	return a.tuiAccountRowsFor(state, width, maxRows, 2)
}

// tuiAccountRowsFor lists the accounts in blocks of listLines lines, grouped
// under READY and ATTENTION REQUIRED dividers when some account needs
// attention, windowed around the selection when they do not all fit.
func (a *Application) tuiAccountRowsFor(state *tuiState, width, maxRows, listLines int) []string {
	return a.tuiAccountRowsSpaced(state, width, maxRows, listLines, true)
}

// tuiAccountRowsSpaced is tuiAccountRowsFor with the blank lines between
// accounts optional, so a caller can first measure the plain list.
func (a *Application) tuiAccountRowsSpaced(state *tuiState, width, maxRows, listLines int, allowSpacing bool) []string {
	rows, _ := a.tuiListRows(state, width, maxRows, listLines, allowSpacing, true)
	return rows
}

// tuiAccountRowsHits also returns, for every row, the account it belongs to
// ("" for dividers and spacing), which is what a mouse click needs.
func (a *Application) tuiAccountRowsHits(state *tuiState, width, maxRows, listLines int, allowSpacing bool) ([]string, []string) {
	return a.tuiListRows(state, width, maxRows, listLines, allowSpacing, true)
}

// tuiListRows draws the list into maxRows rows. When it is taller it scrolls,
// with a bar at the right edge, and keeps the selected account in view. Only
// a commit moves the scroll position and the selection band.
func (a *Application) tuiListRows(state *tuiState, width, maxRows, listLines int, allowSpacing, commit bool) ([]string, []string) {
	width = maxInt(1, width)
	listLines = pick2(listLines == 1, 1, 2)
	if maxRows <= 0 {
		return nil, nil
	}
	if len(state.visibleEmails()) == 0 {
		return nil, nil
	}
	now := a.renderTime()
	banded := a.p.SelectBg != ""
	rows, hits := a.tuiListAllRows(state, width, maxRows, listLines, allowSpacing, now)
	if len(rows) > maxRows && width > 12 {
		rows, hits = a.tuiListAllRows(state, width-2, maxRows, listLines, allowSpacing, now) // room for the bar
	}
	top, end := -1, -1
	for i, email := range hits {
		if email != "" && strings.EqualFold(email, state.selectedEmail) {
			if top < 0 {
				top = i
			}
			end = i + 1
		}
	}
	offset := state.scrollTo("list", state.selectedEmail, top, end, len(rows), maxRows, commit)
	if banded && commit {
		a.tuiSelectionBand(state, rows, hits, width, now)
	}
	if commit && a.p.BarBg != "" && state.hover.kind == hitAccount && !strings.EqualFold(state.hover.key, state.selectedEmail) {
		// The account under the pointer gets a faint tint: a click selects it.
		hTop, hEnd := -1, -1
		for i, email := range hits {
			if strings.EqualFold(email, state.hover.key) {
				if hTop < 0 {
					hTop = i
				}
				hEnd = i + 1
			}
		}
		if hTop >= 0 {
			if listLines == 2 && hTop > 0 && hits[hTop-1] == "" && strings.TrimSpace(stripEscapes(rows[hTop-1])) == "" {
				hTop--
			}
			if listLines == 2 && hEnd < len(rows) && hits[hEnd] == "" && strings.TrimSpace(stripEscapes(rows[hEnd])) == "" {
				hEnd++
			}
			for i := hTop; i < hEnd; i++ {
				rows[i] = a.tuiHoverRow(rows[i], width)
			}
		}
	}
	if len(rows) <= maxRows {
		return rows, hits
	}
	hits = hits[offset:minInt(len(hits), offset+maxRows)]
	if width > 12 {
		return a.tuiScrollWindow(rows, offset, maxRows, width), hits
	}
	return rows[offset:minInt(len(rows), offset+maxRows)], hits
}

// tuiListAllRows is every row of the list, before scrolling: account blocks,
// grouped under READY and ATTENTION REQUIRED dividers when some account needs
// attention, with a blank row between accounts when they all fit that way.
func (a *Application) tuiListAllRows(state *tuiState, width, maxRows, listLines int, allowSpacing bool, now time.Time) ([]string, []string) {
	ready, attention := state.partitionedEmails()
	type block struct {
		isHeader bool
		email    string
		lines    []string
	}
	var blocks []block
	// With a tint to draw, the selection is a band laid over the rows after
	// they are placed, so it can slide from one account to the next.
	banded := a.p.SelectBg != ""
	add := func(group []string) {
		for _, email := range group {
			view := a.tuiAccountView(state, email, now)
			view.banded = banded
			blocks = append(blocks, block{email: email, lines: a.tuiAccountBlock(view, state, width, listLines)})
		}
	}
	if len(attention) == 0 {
		add(ready)
	} else {
		if len(ready) > 0 {
			blocks = append(blocks, block{isHeader: true, lines: []string{a.tuiSectionDividerRow("READY", len(ready), false, width)}})
			add(ready)
		}
		blocks = append(blocks, block{isHeader: true, lines: []string{a.tuiSectionDividerRow("ATTENTION REQUIRED", len(attention), true, width)}})
		add(attention)
	}
	if listLines == 2 && allowSpacing {
		// With rows to spare, a blank line between accounts lets each read as one.
		total, accountsShown := 0, 0
		for _, b := range blocks {
			total += len(b.lines)
			if !b.isHeader {
				accountsShown++
			}
		}
		if total+accountsShown-1 <= maxRows {
			// One blank row is enough air; more makes the list read as scattered.
			// With two rows more to spare, the selected account gets a row of
			// padding above and below inside its tint; the blank rows that part
			// it from its neighbours stay outside as margin.
			padded := banded && total+accountsShown-1+2 <= maxRows
			spaced := make([]block, 0, len(blocks)*2)
			for i, b := range blocks {
				if padded && !b.isHeader && strings.EqualFold(b.email, state.selectedEmail) {
					pad := strings.Repeat(" ", width) // the band tints it
					b.lines = append(append([]string{pad}, b.lines...), pad)
				}
				spaced = append(spaced, b)
				if !b.isHeader && i+1 < len(blocks) {
					spaced = append(spaced, block{isHeader: true, lines: []string{strings.Repeat(" ", width)}})
				}
			}
			blocks = spaced
		}
	}
	var rows, hits []string
	for _, b := range blocks {
		for _, line := range b.lines {
			rows = append(rows, line)
			hits = append(hits, b.email)
		}
	}
	return rows, hits
}

// tuiSelectionBand tints the selected account's rows and draws the selection
// bar down them. When the selection moves, the band slides from the rows it
// covered to the new ones instead of jumping.
func (a *Application) tuiSelectionBand(state *tuiState, rows, hits []string, width int, now time.Time) {
	top, height := -1, 0
	for i, email := range hits {
		if email != "" && strings.EqualFold(email, state.selectedEmail) {
			if top < 0 {
				top = i
			}
			height++
		}
	}
	if top < 0 {
		return
	}
	// The band slides only when the selection moves; when the same account's
	// rows move (the list reflows or scrolls), it goes with them at once.
	if tween := state.tweens["selection"]; tween != nil && tween.to != float64(top) && strings.EqualFold(state.bandEmail, state.selectedEmail) {
		state.settle("selection", float64(top))
	}
	state.bandEmail = state.selectedEmail
	pos := state.follow("selection", float64(top), tuiMotionSlide, now)
	if a.p.BodyBg != "" && lerpColor(a.p.BodyBg, a.p.SelectBg, 0.5) != a.p.SelectBg {
		for i := range rows {
			overlap := min(pos+float64(height), float64(i+1)) - max(pos, float64(i))
			if overlap >= 0.99 {
				rows[i] = a.tuiBandRow(rows[i], width)
			} else if overlap > 0.01 {
				rows[i] = a.tuiBandRowAlpha(rows[i], width, overlap)
			}
		}
		return
	}
	at := int(pos + 0.5)
	for i := max(0, at); i < min(len(rows), at+height); i++ {
		rows[i] = a.tuiBandRow(rows[i], width)
	}
}

// tuiBandRow is one row under the selection band: the tint behind it and the
// selection bar in its first column.
func (a *Application) tuiBandRow(row string, width int) string {
	return a.tuiBandRowAlpha(row, width, 1)
}

func (a *Application) tuiBandRowAlpha(row string, width int, alpha float64) string {
	bg := a.p.SelectBg
	barColor := firstString(a.p.Blue, a.p.Orange)
	if alpha < 1 && a.p.BodyBg != "" {
		bg = lerpColor(a.p.BodyBg, a.p.SelectBg, alpha)
		barColor = lerpColor(tuiAsForeground(a.p.BodyBg), firstString(a.p.Blue, a.p.Orange), alpha)
	}
	rest := strings.ReplaceAll(visibleSpan(row, 1, width), a.p.Reset, a.p.Reset+bg)
	return bg + barColor + tuiSelectionBar + a.p.Reset + bg + rest + a.p.Reset
}

func (a *Application) tuiHoverRow(row string, width int) string {
	bg := a.p.BarBg
	padded := fitVisible(row, width, a.p)
	rest := strings.ReplaceAll(visibleSpan(padded, 0, width), a.p.Reset, a.p.Reset+bg)
	return bg + rest + a.p.Reset
}

func pick2(condition bool, yes, no int) int {
	if condition {
		return yes
	}
	return no
}

func tuiTierCell(p palette, acc Account, tierW int, selected bool) string {
	info := resolveAccountTier(acc)
	badge := accountTierBadgeForWidth(acc, tierW)
	fg := p.muted()
	if info.Paid {
		fg = p.secondary()
		if selected {
			fg = firstString(p.White, p.secondary())
		}
	} else if selected {
		fg = p.Gray
	}
	return fitVisible(fg+badge+p.Reset, tierW, p)
}

func findPool(pools []poolView, id string) (poolView, bool) {
	for _, pool := range pools {
		if pool.id == id {
			return pool, true
		}
	}
	return poolView{}, false
}

// applyLedgerRowSurface wraps a single-line ledger row with Horizon v7 selection
// (`▎` Cobalt bar on SelectBg) or hover (`BarBg`) tint without losing inner colors.
func (a *Application) applyLedgerRowSurface(row string, width int, selected, hovered bool) string {
	p := a.p
	bg := ""
	if selected {
		bg = p.SelectBg
	} else if hovered {
		bg = p.BarBg
	}
	fitted := fitVisible(row, width, p)
	if selected {
		barFg := firstString(p.Blue, p.Orange)
		fitted = barFg + p.Bold + tuiSelectionBar + p.Reset + bg + visibleSpan(fitted, 1, width)
	}
	if bg == "" {
		return fitted
	}
	body := strings.ReplaceAll(fitted, "\x1b[49m", bg)
	body = strings.ReplaceAll(body, p.Reset, p.Reset+bg)
	return bg + body + p.Reset
}

type tuiLedgerRowMetrics struct {
	rowW, railW, poolCellW, tierW, resetW, stateW, emailW, nameW int
	showEmail                                                    bool
}

// ledgerEmailMaxW caps the email column so one long address cannot starve
// the name column.
const ledgerEmailMaxW = 32

// tuiLedgerLongestEmail is the widest saved email, so the ledger can size its
// email column to show every address whole.
func tuiLedgerLongestEmail(state *tuiState) int {
	longest := 0
	if state == nil || state.accounts == nil {
		return 0
	}
	for _, email := range orderedAccountEmails(state.accounts) {
		longest = maxInt(longest, visibleWidth(tuiText(email)))
	}
	return longest
}

func tuiLedgerHasWideTier(state *tuiState) bool {
	if state == nil || state.accounts == nil {
		return false
	}
	for _, email := range state.visibleEmails() {
		acc, ok := state.accounts.Get(email)
		if !ok {
			continue
		}
		if visibleWidth(accountTierBadgeForWidth(acc, 9)) > 8 {
			return true
		}
	}
	return false
}

// tuiLedgerRowMetricsFor splits a ledger row into columns. The email column
// opens at the width of the longest email (capped) and only when the name
// column keeps a readable width beside it.
func tuiLedgerRowMetricsFor(rowW, longestEmail int) tuiLedgerRowMetrics {
	return tuiLedgerRowMetricsWithTier(rowW, longestEmail, false)
}

func tuiLedgerColumnGaps(rowW int) (afterName, afterTier string) {
	if rowW >= 84 {
		return "   ", "   "
	}
	return "  ", "  "
}

func tuiLedgerRowMetricsWithTier(rowW, longestEmail int, wideTier bool) tuiLedgerRowMetrics {
	railW := 10
	switch {
	case rowW < 74:
		railW = 5
	case rowW < 92:
		railW = 7
	}
	poolCellW := 4 + 1 + railW
	tierW, resetW, stateW := 6, 8, 12
	if wideTier && rowW >= 88 {
		tierW = 9
	} else if rowW >= 84 {
		tierW = 8
	}
	if rowW < 86 {
		stateW, resetW = 10, 7
	}
	afterName, afterTier := tuiLedgerColumnGaps(rowW)
	fixedW := 4 + tierW + len(afterName) + poolCellW + len(afterTier) + poolCellW + 2 + resetW + 2 + stateW + 2
	nameW := maxInt(8, rowW-fixedW)
	emailW := minInt(longestEmail, ledgerEmailMaxW)
	showEmail := emailW > 0 && rowW >= 96 && nameW-(emailW+1) >= 14
	m := tuiLedgerRowMetrics{
		rowW:      rowW,
		railW:     railW,
		poolCellW: poolCellW,
		tierW:     tierW,
		resetW:    resetW,
		stateW:    stateW,
		nameW:     nameW,
	}
	if showEmail {
		m.showEmail, m.emailW, m.nameW = true, emailW, nameW-(emailW+1)
	}
	return m
}

func tuiLedgerPoolCell(p palette, view tuiAccountView, id string, railW, poolCellW int, limitedMuted bool, boldIf string) string {
	muted := p.muted()
	if view.status == statusVerify || view.status == statusNoToken || view.status == statusAttention {
		return fitVisible(muted+"  —  "+p.Track+strings.Repeat("─", railW)+p.Reset, poolCellW, p)
	}
	pv, ok := findPool(view.pools, id)
	if !ok {
		if id == poolThirdParty && view.thirdPartyExcluded {
			return fitVisible(muted+" n/a "+p.Track+strings.Repeat("─", railW)+p.Reset, poolCellW, p)
		}
		return fitVisible(muted+"  —  "+p.Track+strings.Repeat("─", railW)+p.Reset, poolCellW, p)
	}
	tone := tuiHorizonPoolTone(p, pv.state, pv.limiting.fraction)
	if limitedMuted {
		tone = muted
	}
	pct := fmt.Sprintf("%4s", poolPercent(pv.limiting.fraction))
	bar := renderMeter(meterLine, pv.limiting.fraction, railW, tone, p.Track, p.Reset)
	return fitVisible(tone+boldIf+pct+p.Reset+" "+bar, poolCellW, p)
}

func tuiLedgerResetText(view tuiAccountView, lang string, width int, now time.Time) string {
	switch {
	case view.verify != nil && lang == "th":
		return "รอยืนยัน"
	case view.verify != nil:
		return "action"
	case view.status == statusNoToken:
		return tuiT(lang, "sign_in_short")
	}
	if d := accountBackIn(view.pools); d > 0 {
		return durationFor(d.Seconds(), width)
	}
	var soonest time.Duration
	for _, pv := range view.pools {
		if pv.limiting.resetAt.IsZero() {
			continue
		}
		if rem := pv.limiting.resetAt.Sub(now); rem > 0 && (soonest == 0 || rem < soonest) {
			soonest = rem
		}
	}
	if soonest > 0 {
		return durationFor(soonest.Seconds(), width)
	}
	return "—"
}

func (a *Application) tuiHorizonLedgerRow(state *tuiState, m tuiLedgerRowMetrics, email, lang string, now time.Time) string {
	p := a.p
	muted := p.muted()
	view := a.tuiAccountView(state, email, now)
	acc := state.accounts.ByEmail[email]
	limitedMuted := view.status == statusLimited
	nameFg := p.White
	if limitedMuted {
		nameFg = muted
	}
	boldIf := ""
	if view.selected || view.active {
		boldIf = p.Bold
	}
	nameStr := fitVisible(nameFg+boldIf+view.name+p.Reset, m.nameW, p)
	emailCell := ""
	if m.showEmail {
		emailCell = " " + fitVisible(muted+tuiText(view.email)+p.Reset, m.emailW, p)
	}
	tierStr := tuiTierCell(p, acc, m.tierW, view.selected)
	gemCell := tuiLedgerPoolCell(p, view, "gemini", m.railW, m.poolCellW, limitedMuted, boldIf)
	cgCell := tuiLedgerPoolCell(p, view, "third_party", m.railW, m.poolCellW, limitedMuted, boldIf)

	resetFg := p.Gray
	if limitedMuted || view.verify != nil {
		resetFg = muted
	}
	resetCell := fitVisible(resetFg+tuiLedgerResetText(view, lang, m.resetW, now)+p.Reset, m.resetW, p)

	stText := tuiAccountLocalizedStatus(view, lang)
	stFg := a.tuiStatusColor(view.status)
	switch {
	case view.active && view.status == statusReady:
		stText, stFg = "● "+tuiT(lang, "status_active"), p.Blue
	case view.status == statusVerify && view.verify != nil && view.verify.URL != "":
		stText = tuiT(lang, "status_verify") + " [w]"
	case view.status == statusVerify:
		stText = "run agy"
	case view.status == statusNoToken:
		stText = tuiT(lang, "status_no_token")
	}
	stCell := stFg + boldIf + stText + p.Reset
	padState := strings.Repeat(" ", maxInt(0, m.stateW-visibleWidth(stCell))) + stCell
	afterName, afterTier := tuiLedgerColumnGaps(m.rowW)
	raw := "  " + tuiStatusGlyph(view, p) + " " + nameStr + emailCell + afterName + tierStr + afterTier + gemCell + "  " + cgCell + "  " + resetCell + "  " + padState
	hovered := state.hover.kind == hitAccount && strings.EqualFold(state.hover.key, email)
	return a.applyLedgerRowSurface(raw, m.rowW, view.selected, hovered)
}

func tuiScrollFocusTop(hits []string, selIdx, maxRows int) int {
	if selIdx > 0 && maxRows >= 2 && selIdx <= len(hits) && hits[selIdx-1] == "" {
		return selIdx - 1
	}
	return selIdx
}

func (a *Application) tuiHorizonAllTabularRows(state *tuiState, rowW int, lang string, now time.Time) ([]string, []string) {
	m := tuiLedgerRowMetricsWithTier(rowW, tuiLedgerLongestEmail(state), tuiLedgerHasWideTier(state))
	ready, attention := state.partitionedEmails()
	var allRows, allHits []string
	sections := groupAccountEmailsByTier(state.accounts, ready)
	if shouldShowTierGroupHeaders(sections) {
		for secIdx, sec := range sections {
			if secIdx > 0 {
				allRows = append(allRows, strings.Repeat(" ", rowW))
				allHits = append(allHits, "")
			}
			allRows = append(allRows, a.tuiTierGroupDividerRow(sec.Group, len(sec.Emails), rowW))
			allHits = append(allHits, "")
			for _, email := range sec.Emails {
				allRows = append(allRows, a.tuiHorizonLedgerRow(state, m, email, lang, now))
				allHits = append(allHits, email)
			}
		}
	} else {
		for _, email := range ready {
			allRows = append(allRows, a.tuiHorizonLedgerRow(state, m, email, lang, now))
			allHits = append(allHits, email)
		}
	}
	if len(attention) > 0 {
		if len(ready) > 0 {
			allRows = append(allRows, strings.Repeat(" ", rowW))
			allHits = append(allHits, "")
			allRows = append(allRows, a.tuiSectionDividerRow(tuiT(lang, "attention_required"), len(attention), true, rowW))
			allHits = append(allHits, "")
		}
		for _, email := range attention {
			allRows = append(allRows, a.tuiHorizonLedgerRow(state, m, email, lang, now))
			allHits = append(allHits, email)
		}
	}
	return allRows, allHits
}

// tuiHorizonTabularRowsHits renders Horizon v7's single-line tabular account ledger
// (`▎`, glyph, name, email, tier, Gemini rail, C/G rail, reset duration, localized state).
func (a *Application) tuiHorizonTabularRowsHits(state *tuiState, width, maxRows int, commit bool) (rows, hits []string) {
	rows, hits, _ = a.tuiHorizonTabularRowsHitsWidth(state, width, maxRows, commit)
	return rows, hits
}

func (a *Application) tuiHorizonTabularRowsHitsWidth(state *tuiState, width, maxRows int, commit bool) (rows, hits []string, rowW int) {
	width = maxInt(1, width)
	rowW = width
	if maxRows <= 0 || state == nil || len(state.visibleEmails()) == 0 {
		return nil, nil, rowW
	}
	lang := tuiStateLang(state)
	now := a.renderTime()
	rows, hits = a.tuiHorizonAllTabularRows(state, rowW, lang, now)
	if len(rows) > maxRows && width > 12 {
		rowW = width - 2
		rows, hits = a.tuiHorizonAllTabularRows(state, rowW, lang, now)
	}
	selIdx := -1
	for i, email := range hits {
		if email != "" && strings.EqualFold(email, state.selectedEmail) {
			selIdx = i
			break
		}
	}
	focusTop := tuiScrollFocusTop(hits, selIdx, maxRows)
	offset := state.scrollTo("list", state.selectedEmail, focusTop, selIdx+1, len(rows), maxRows, commit)
	if len(rows) <= maxRows {
		return rows, hits, rowW
	}
	hits = hits[offset:minInt(len(hits), offset+maxRows)]
	if width > 12 {
		return a.tuiScrollWindow(rows, offset, maxRows, width), hits, rowW
	}
	return rows[offset:minInt(len(rows), offset+maxRows)], hits, rowW
}

func (a *Application) tuiHorizonCompactRow(state *tuiState, email, lang string, rowW int, now time.Time) string {
	p := a.p
	muted := p.muted()
	view := a.tuiAccountView(state, email, now)
	glyph := tuiStatusGlyph(view, p)
	rightTxt := tuiT(lang, "status_pending")
	rightFg := muted
	switch {
	case view.status == statusVerify:
		rightTxt = strings.ToLower(tuiT(lang, "status_verify"))
		if view.verify == nil || view.verify.URL == "" {
			rightTxt = "agy"
		}
		rightFg = p.Red
	case view.status == statusNoToken || accountTokenReauthRequired(state.accounts.ByEmail[email]):
		rightTxt = firstFitting(rowW-12, tuiT(lang, "sign_in"), tuiT(lang, "sign_in_short"))
		rightFg = p.Red
	case view.status == statusAttention:
		rightTxt = tuiT(lang, "status_attention")
		rightFg = p.Red
	case view.status == statusLimited:
		rightTxt = "0%"
		if d := accountBackIn(view.pools); d > 0 {
			wait := strings.TrimSuffix(compactDuration(d.Seconds()), " 0m")
			rightTxt = firstFitting(rowW-10, tuiT(lang, "back_in")+" "+wait, wait)
		}
	case len(view.pools) > 0:
		var parts []string
		for _, pv := range view.pools {
			label := ""
			switch pv.id {
			case poolGemini:
				label = "Gem"
			case poolThirdParty:
				label = "C/G"
			default:
				continue
			}
			if rowW >= 56 {
				label = pv.label
			}
			if rowW < 28 {
				label = map[string]string{poolGemini: "G", poolThirdParty: "C/G"}[pv.id]
			}
			frac := pv.limiting.fraction
			if pv.cooldownActive {
				frac = 0
			}
			parts = append(parts, label+" "+poolPercent(frac))
		}
		if len(parts) > 0 {
			rightTxt = strings.Join(parts, "  ")
		} else {
			pv := view.pools[0]
			rightTxt = pv.label + " " + poolPercent(pv.limiting.fraction)
		}
		if view.active {
			rightFg = p.Blue
		} else {
			rightFg = p.White
		}
	}
	rightStr := rightFg + rightTxt + p.Reset
	nameFg := p.White
	if view.status == statusLimited {
		nameFg = muted
	}
	boldIf := ""
	if view.selected || view.active {
		boldIf = p.Bold
	}
	nameMax := maxInt(4, rowW-5-visibleWidth(rightStr))
	left := "  " + glyph + " " + fitVisible(nameFg+boldIf+view.name+p.Reset, nameMax, p)
	raw := rowSpread(left, rightStr, rowW, p)
	hovered := state.hover.kind == hitAccount && strings.EqualFold(state.hover.key, email)
	return a.applyLedgerRowSurface(raw, rowW, view.selected, hovered)
}

func (a *Application) tuiHorizonAllCompactRows(state *tuiState, rowW int, showGroups bool, lang string, now time.Time) ([]string, []string) {
	ready, attention := state.partitionedEmails()
	outRows := make([]string, 0, len(ready)+len(attention)+4)
	outHits := make([]string, 0, len(ready)+len(attention)+4)
	sections := groupAccountEmailsByTier(state.accounts, ready)
	if showGroups && shouldShowTierGroupHeaders(sections) {
		for _, sec := range sections {
			outRows = append(outRows, a.tuiTierGroupDividerRow(sec.Group, len(sec.Emails), rowW))
			outHits = append(outHits, "")
			for _, email := range sec.Emails {
				outRows = append(outRows, a.tuiHorizonCompactRow(state, email, lang, rowW, now))
				outHits = append(outHits, email)
			}
		}
	} else {
		for _, email := range ready {
			outRows = append(outRows, a.tuiHorizonCompactRow(state, email, lang, rowW, now))
			outHits = append(outHits, email)
		}
	}
	if len(attention) > 0 {
		if showGroups && len(ready) > 0 {
			outRows = append(outRows, a.tuiSectionDividerRow(tuiT(lang, "attention_required"), len(attention), true, rowW))
			outHits = append(outHits, "")
		}
		for _, email := range attention {
			outRows = append(outRows, a.tuiHorizonCompactRow(state, email, lang, rowW, now))
			outHits = append(outHits, email)
		}
	}
	return outRows, outHits
}

// tuiHorizonCompactRowsHits renders the 1-line compact ledger rows for panes < 72 cols.
func (a *Application) tuiHorizonCompactRowsHits(state *tuiState, width, maxRows int, commit bool) (rows, hits []string) {
	width = maxInt(1, width)
	if maxRows <= 0 || state == nil || len(state.visibleEmails()) == 0 {
		return nil, nil
	}
	lang := tuiStateLang(state)
	now := a.renderTime()
	showGroups := maxRows >= 4

	rows, hits = a.tuiHorizonAllCompactRows(state, width, showGroups, lang, now)
	if len(rows) > maxRows && width > 12 {
		rows, hits = a.tuiHorizonAllCompactRows(state, width-2, showGroups, lang, now)
	}
	selIdx := -1
	for i, email := range hits {
		if email != "" && strings.EqualFold(email, state.selectedEmail) {
			selIdx = i
			break
		}
	}
	focusTop := tuiScrollFocusTop(hits, selIdx, maxRows)
	offset := state.scrollTo("list", state.selectedEmail, focusTop, selIdx+1, len(rows), maxRows, commit)
	if len(rows) <= maxRows {
		return rows, hits
	}
	hits = hits[offset:minInt(len(hits), offset+maxRows)]
	if width > 12 {
		return a.tuiScrollWindow(rows, offset, maxRows, width), hits
	}
	return rows[offset:minInt(len(rows), offset+maxRows)], hits
}

func tuiAccountLocalizedStatus(view tuiAccountView, lang string) string {
	if view.status == statusGeminiOnly && view.thirdPartyExcluded && view.geminiRestricted {
		return tuiT(lang, "status_gemini_limited")
	}
	return view.status.localized(lang)
}

func (s tuiAccountStatus) localized(lang string) string {
	switch s {
	case statusReady:
		return tuiT(lang, "status_ready")
	case statusLow:
		return tuiT(lang, "status_low")
	case statusGeminiOnly:
		return tuiT(lang, "status_gemini_only")
	case statusClaudeGPTOnly:
		return tuiT(lang, "status_cg_only")
	case statusLimited:
		return tuiT(lang, "status_limited")
	case statusVerify:
		return tuiT(lang, "status_verify")
	case statusNoToken:
		return tuiT(lang, "status_no_token")
	case statusAttention:
		return tuiT(lang, "status_attention")
	default:
		return tuiT(lang, "status_pending")
	}
}
