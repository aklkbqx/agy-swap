package app

import (
	"fmt"
	"strings"
	"time"
)

func (a *Application) tuiListTitle(state *tuiState) string {
	return a.tuiSectionTitle("ACCOUNTS") + "  " + a.p.Gray + fmt.Sprintf("%d", len(state.visibleEmails())) + "  " + tuiSelectionBar + " selected · ● active" + a.p.Reset
}

func (a *Application) tuiEmptyListRows(state *tuiState, width, height int) []string {
	if state.accounts == nil || state.accounts.Len() == 0 {
		return a.tuiWelcomeRows(state, width, maxInt(1, height))
	}
	return []string{a.p.Gray + "No matching accounts" + a.p.Reset + a.p.secondary() + " · press / to clear search" + a.p.Reset}
}

// tuiPoolBody draws Horizon v7's dashboard body for every terminal size:
// a vertical Desktop Console (Active Relay + Dual-Pool Telemetry Bay + Tabular Ledger)
// for >= 72 cols, and a Compact Pane (< 72 cols, matching 50x24 & 28x12).
func (a *Application) tuiPoolBody(state *tuiState, width, height int) []string {
	g := newTUIGeometry(width, height+6)
	g.bodyRows = maxInt(1, height)
	state.bodySplit = 0
	state.stackRule, state.stackRuleBase = -1, -1
	state.listHits = nil
	if state.accounts == nil || state.accounts.Len() == 0 {
		return a.tuiEmptyBody(state, g)
	}
	plan := tuiLayoutPlanFor(g.frameWidth, g.frameHeight)
	if g.frameWidth >= 72 && g.bodyRows >= 12 {
		return a.tuiHorizonDesktopBody(state, g, plan)
	}
	return a.tuiHorizonCompactBody(state, g, plan)
}

func (a *Application) tuiHorizonLedgerColumnHeaders(lang string, width, longestEmail int, wideTier bool) string {
	p := a.p
	muted := p.muted()
	m := tuiLedgerRowMetricsWithTier(width, longestEmail, wideTier)
	accountSpan := m.nameW
	if m.showEmail {
		accountSpan += 1 + m.emailW
	}
	stTitle := tuiT(lang, "col_state")
	padState := strings.Repeat(" ", maxInt(0, m.stateW-visibleWidth(stTitle))) + stTitle
	afterName, afterTier := tuiLedgerColumnGaps(m.rowW)
	row := "    " +
		fitVisible(muted+tuiT(lang, "col_account")+p.Reset, accountSpan, p) + afterName +
		fitVisible(muted+tuiT(lang, "col_tier")+p.Reset, m.tierW, p) + afterTier +
		fitVisible(muted+tuiT(lang, "col_gemini")+p.Reset, m.poolCellW, p) + "  " +
		fitVisible(muted+tightSlashLabel(tuiT(lang, "col_cg"), m.poolCellW)+p.Reset, m.poolCellW, p) + "  " +
		fitVisible(muted+tuiT(lang, "col_reset")+p.Reset, m.resetW, p) + "  " +
		muted + padState + p.Reset
	return fitVisible(row, width, p)
}

func (a *Application) tuiSwapMode(state *tuiState, lang string) (string, bool) {
	cfg := state.settings.AutoSwap
	paused := state.circuitOpen
	if state.circuitOpenCheckedAt.IsZero() && a.store != nil {
		paused = a.loadAutoSwapState().CircuitOpen
	}
	if paused {
		return tuiT(lang, "swap_paused"), false
	}
	if !cfg.Enabled {
		return tuiT(lang, "swap_off"), false
	}
	if cfg.Mode == "reactive-only" || cfg.SwitchOutPct <= 0 {
		return tuiT(lang, "swap_reactive"), false
	}
	return fmt.Sprintf(tuiT(lang, "swap_threshold"), cfg.SwitchOutPct), true
}

// Keep status visible even when a long display name fills the row.
func tuiStatusRow(left, right string, width int, p palette) string {
	space := width - visibleWidth(right) - 1
	if space <= 0 {
		return fitVisible(right, width, p)
	}
	if visibleWidth(left) > space {
		left = fitVisible(left, space, p)
	}
	return rowSpread(left, right, width, p)
}

func tuiQuotaWarning(state *tuiState, email string, hasPools bool, now time.Time) string {
	lang := tuiStateLang(state)
	account := state.accounts.ByEmail[email]
	age, hasAge := quotaAge(account, now)
	switch {
	case isAccountReauthRequired(account):
		return tuiT(lang, "sign_in")
	case state.quotaErrors[email] != "":
		return tuiT(lang, "quota_failed")
	case !hasAge || !hasPools:
		return tuiT(lang, "quota_unknown")
	case unverifiedPlanQuota(account):
		return tuiT(lang, "quota_unverified")
	case age > tuiStaleQuotaAge || age > candidateStaleWindow(state.settings):
		return fmt.Sprintf(tuiT(lang, "quota_updated"), formatDuration(age.Seconds()))
	}
	return ""
}

func (a *Application) tuiHorizonRelayStrip(state *tuiState, width int) []string {
	lang := tuiStateLang(state)
	p := a.p
	muted := p.muted()
	now := a.renderTime()
	emails := state.visibleEmails()
	selectedEmail, account, ok := state.selectedAccount()
	if !ok {
		return nil
	}
	idx := 1
	for i, em := range emails {
		if strings.EqualFold(em, selectedEmail) {
			idx = i + 1
			break
		}
	}
	view := a.tuiAccountView(state, selectedEmail, now)
	tierFull := accountTierFullLabel(account)
	sessionLabel := tuiT(lang, "active_session")
	if !view.active {
		sessionLabel = tuiT(lang, "selected_account")
	}
	metaLeft := fmt.Sprintf("%02d / %02d · %s · %s · %s",
		idx, len(emails), sessionLabel, tierFull, tuiT(lang, "vault_sealed"))
	metaRight := p.Green + "● " + tuiT(lang, "live") + " · " + tuiT(lang, "synced") + p.Reset
	warning := tuiQuotaWarning(state, selectedEmail, len(view.pools) > 0, now)
	if warning != "" {
		metaRight = p.Yellow + warning + p.Reset
	}

	nameLeft := p.White + p.Bold + view.name + p.Reset + "  " + p.Gray + view.email + p.Reset
	mode, proactive := a.tuiSwapMode(state, lang)
	relayRight := muted + tuiT(lang, "relay_prefix") + " " + mode + p.Reset
	if proactive && view.active && warning == "" && !view.needsAttention && view.verify == nil {
		cfg := state.settings.AutoSwap
		switchIn := float64(cfg.SwitchInPct)
		if cfg.SwitchInPct <= 0 {
			switchIn = float64(defaultSettings().AutoSwap.SwitchInPct)
		}
		activeRank := accountTierRank(account)
		activeUnrestricted := !catalogLooksRestricted(account)

		bestName, bestPct, bestScore := "", -1.0, 1<<30
		fbName, fbPct := "", -1.0
		for _, em := range emails {
			if strings.EqualFold(em, selectedEmail) {
				continue
			}
			candAcc := state.accounts.ByEmail[em]
			if candAcc == nil || accountIsProtected(candAcc) || accountIsSuspended(candAcc) || accountTokenReauthRequired(candAcc) {
				continue
			}
			if state.quotaErrors[em] != "" || !freshCandidateQuota(candAcc, now, candidateStaleWindow(state.settings)) {
				continue
			}
			if cfg.ExcludeFreeTier && accountIsFreeTier(candAcc) {
				continue
			}
			candRank := accountTierRank(candAcc)
			if cfg.TierPolicy == "same-tier-only" && activeRank >= 0 && candRank != activeRank {
				continue
			}
			candView := a.tuiAccountView(state, em, now)
			if candView.needsAttention || candView.verify != nil || len(candView.pools) == 0 {
				continue
			}
			candPct, known := tuiBestReadySharedPoolPct(candAcc, now)
			if !known || candPct < switchIn {
				continue
			}
			candFrac := candPct / 100
			if activeUnrestricted && catalogLooksRestricted(candAcc) {
				if candFrac > fbPct {
					fbPct = candFrac
					fbName = candView.name
				}
				continue
			}
			score := tierPriorityScore(activeRank, candRank, cfg.TierPolicy, cfg.PreferPaidTiers)
			if bestName == "" || score < bestScore || (score == bestScore && candFrac > bestPct) {
				bestScore = score
				bestPct = candFrac
				bestName = candView.name
			}
		}
		if bestName != "" {
			relayRight += muted + "  →  " + p.Reset +
				p.secondary() + "○ " + bestName + " (" + poolPercent(bestPct) + ")" + p.Reset
		} else if fbName != "" {
			relayRight += muted + "  →  " + p.Reset +
				p.Yellow + "○ " + fbName + " (" + poolPercent(fbPct) + " · " + tuiT(lang, "limited_models") + ")" + p.Reset
		}
	}
	return []string{
		tuiStatusRow(p.Gray+metaLeft+p.Reset, metaRight, width, p),
		tuiStatusRow(nameLeft, relayRight, width, p),
	}
}

// tuiBestReadySharedPoolPct returns the highest remaining percentage across
// shared pools (gemini, third_party) that are not currently in cooldown, so a
// 0% third_party pool does not hide a healthy Gemini standby on the relay strip.
func tuiBestReadySharedPoolPct(account Account, now time.Time) (float64, bool) {
	bestPct := -1.0
	for _, pool := range []string{poolGemini, poolThirdParty} {
		pct, known := bestSharedPoolRemainingPctAt(account, pool, now)
		if !known {
			continue
		}
		if wait, hasWait := accountCooldown(account, now, pool); hasWait && wait > 0 {
			continue
		}
		if pct > bestPct {
			bestPct = pct
		}
	}
	if bestPct < 0 {
		return 0, false
	}
	return bestPct, true
}

// tuiHorizonDesktopBody renders Horizon v7's vertical Obsidian Console (72..112 cols).
func (a *Application) tuiHorizonDesktopBody(state *tuiState, g tuiGeometry, _ tuiLayoutPlan) []string {
	lang := tuiStateLang(state)
	p := a.p
	muted := p.muted()
	var lines []string

	// Top air is supplied by tuiFrameLines row 3; start directly with Active Session & Relay Strip.
	airy := g.bodyRows >= 20
	if g.bodyRows >= 15 {
		for _, r := range a.tuiHorizonRelayStrip(state, g.contentWidth) {
			lines = append(lines, frameRow(r, g, p))
		}
		if airy {
			lines = append(lines, frameRow("", g, p))
		}
	}

	// Calculate Telemetry Bay budget vs Account Ledger budget (stackOffset adjusts proportionally)
	fullBayBudget := 8
	if g.bodyRows < 22 {
		fullBayBudget = 4
	}
	baseBudget := fullBayBudget
	if p.PanelBg == "" {
		baseBudget += 2
	}
	baseBayRows := a.tuiHorizonDesktopBay(state, g.contentWidth, baseBudget)
	baseLen := len(baseBayRows)
	airAfter := 0
	baseRuleOffset := 0
	totalLedger := 0
	if state != nil {
		ready, attention := state.partitionedEmails()
		totalLedger = len(ready) + len(attention)
		if sections := groupAccountEmailsByTier(state.accounts, ready); shouldShowTierGroupHeaders(sections) {
			totalLedger += len(sections)
		}
		if len(ready) > 0 && len(attention) > 0 {
			totalLedger += 2
		}
	}
	baseAvailLedger := maxInt(1, g.bodyRows-(len(lines)+baseLen+airAfter+1+2))
	minBay := minInt(baseLen, 3)
	if p.PanelBg == "" {
		minBay = minInt(baseLen, 4)
	}
	maxBay := maxInt(baseLen, minInt(baseLen+4, g.bodyRows-len(lines)-airAfter-4))
	bayRows := baseBayRows
	if state != nil && state.stackOffset != 0 {
		if fullBayBudget >= 8 && totalLedger <= baseAvailLedger {
			state.stackOffset = 0
		} else {
			targetLen := maxInt(minBay, minInt(maxBay, baseLen+state.stackOffset))
			if targetLen != baseLen {
				bayRows = a.tuiHorizonDesktopBay(state, g.contentWidth, targetLen)
				if len(bayRows) < targetLen && len(bayRows) > 0 {
					padBox := tuiWrapPanelSurface(p, []string{""}, g.contentWidth, "")
					padRow := padBox[0]
					if p.PanelBg == "" && len(padBox) > 1 {
						padRow = padBox[1]
					}
					for len(bayRows) < targetLen {
						last := bayRows[len(bayRows)-1]
						bayRows = append(bayRows[:len(bayRows)-1], padRow, last)
					}
				}
			}
			state.stackOffset = len(bayRows) - baseLen
		}
	}
	if state != nil {
		state.stackRuleBase = len(lines) + baseLen + baseRuleOffset
	}
	for _, r := range bayRows {
		lines = append(lines, frameRow(r, g, p))
	}

	// Draggable section zone between Telemetry Bay and Account Ledger.
	// Stay completely blank at rest and on hover; show grip only while dragging.
	if state != nil {
		state.stackRule = len(lines)
		state.addHit(tuiHit{kind: hitRule, top: state.bodyTop + len(lines), bottom: state.bodyTop + len(lines) + 1, left: 0, right: g.frameWidth})
	}
	if state != nil && state.dragging {
		if grip := a.tuiGripColor(state, hitRule); grip != "" {
			lines = append(lines, a.tuiRuleRow(g, grip))
		} else {
			lines = append(lines, frameRow("", g, p))
		}
	} else {
		lines = append(lines, frameRow("", g, p))
	}

	// Account Ledger Header & Column Titles
	countLabel := fmt.Sprintf("%s · %d %s", tuiT(lang, "col_accounts"), len(state.visibleEmails()), tuiT(lang, "col_saved"))
	lines = append(lines, frameRow(rowSpread(p.Gray+p.Bold+countLabel+p.Reset, muted+tuiT(lang, "filter_hint")+p.Reset, g.contentWidth, p), g, p))

	availLedger := maxInt(1, g.bodyRows-len(lines)-1)
	listRows, hits, rowW := a.tuiHorizonTabularRowsHitsWidth(state, g.contentWidth, availLedger, true)
	hdr := fitVisible(a.tuiHorizonLedgerColumnHeaders(lang, rowW, tuiLedgerLongestEmail(state), tuiLedgerHasWideTier(state)), g.contentWidth, p)
	lines = append(lines, frameRow(hdr, g, p))
	state.listHits = hits
	state.listFirstRow = len(lines)
	state.addAccountHits(hits, state.bodyTop+state.listFirstRow, g.sidePad, g.sidePad+g.contentWidth)
	state.addScrollHits("list", state.bodyTop+state.listFirstRow, state.bodyTop+state.listFirstRow+len(listRows), 0, g.frameWidth, g.sidePad+g.contentWidth-1)
	for _, r := range listRows {
		lines = append(lines, frameRow(r, g, p))
	}
	return fitBodyLines(lines, g, p)
}

// tuiHorizonCompactBody renders Screen 4 (50x24 & 28x12 compact mobile/tmux pane).
func (a *Application) tuiHorizonCompactBody(state *tuiState, g tuiGeometry, _ tuiLayoutPlan) []string {
	lang := tuiStateLang(state)
	p := a.p
	muted := p.muted()
	var lines []string

	if email, account, ok := state.selectedAccount(); ok && g.bodyRows >= 8 {
		now := a.renderTime()
		view := a.tuiAccountView(state, email, now)
		tier := accountTierBadgeForWidth(account, 8)
		rightTag := p.Blue + tier + " · " + tuiT(lang, "status_active") + p.Reset
		if !view.active {
			rightTag = view.status.colorOf(a) + view.status.localized(lang) + p.Reset
		}
		leftHead := tuiStatusGlyph(view, p) + " " + p.White + p.Bold + view.name + p.Reset
		if warning := tuiQuotaWarning(state, email, len(view.pools) > 0, now); warning != "" {
			stale := p.Yellow + warning + p.Reset
			combined := rightTag + muted + " · " + p.Reset + stale
			if visibleWidth(combined)+12 <= g.contentWidth {
				rightTag = combined
			} else {
				rightTag = stale
			}
		}
		header := tuiStatusRow(leftHead, rightTag, g.contentWidth, p)
		lines = append(lines, frameRow(header, g, p))
	}

	bayBudget := 5
	switch {
	case g.bodyRows < 12:
		bayBudget = 2
	case g.bodyRows < 16:
		bayBudget = 4
	}
	for _, r := range a.tuiHorizonCompactBay(state, g.contentWidth, bayBudget) {
		lines = append(lines, frameRow(r, g, p))
	}
	if len(lines) < g.bodyRows-2 {
		lines = append(lines, frameRow("", g, p))
	}

	hdrLeft := p.Gray + p.Bold + fmt.Sprintf("%s · %d", tuiT(lang, "col_accounts"), len(state.visibleEmails())) + p.Reset
	hdrRight := ""
	if g.contentWidth >= 34 {
		hdrRight = muted + tuiT(lang, "col_reserve") + p.Reset
	}
	lines = append(lines, frameRow(rowSpread(hdrLeft, hdrRight, g.contentWidth, p), g, p))

	avail := maxInt(1, g.bodyRows-len(lines))
	listRows, hits := a.tuiHorizonCompactRowsHits(state, g.contentWidth, avail, true)
	state.listHits = hits
	state.listFirstRow = len(lines)
	state.addAccountHits(hits, state.bodyTop+state.listFirstRow, g.sidePad, g.sidePad+g.contentWidth)
	state.addScrollHits("list", state.bodyTop+state.listFirstRow, state.bodyTop+state.listFirstRow+len(listRows), 0, g.frameWidth, g.sidePad+g.contentWidth-1)
	for _, r := range listRows {
		lines = append(lines, frameRow(r, g, p))
	}
	return fitBodyLines(lines, g, p)
}

func (s tuiAccountStatus) colorOf(a *Application) string {
	return a.tuiStatusColor(s)
}

// tuiFitPlan keeps the richest digit mode whose detail fits the rows on offer,
// so a short terminal shows plain limit lines instead of a cut-off panel.
func (a *Application) tuiFitPlan(state *tuiState, width, budget int, plan tuiLayoutPlan) tuiLayoutPlan {
	fitted, _ := a.tuiFitPlanWithDetail(state, width, budget, plan)
	return fitted
}

func (a *Application) tuiFitPlanWithDetail(state *tuiState, width, budget int, plan tuiLayoutPlan) (tuiLayoutPlan, []string) {
	var candidates []tuiLayoutPlan
	with := func(digits tuiDigits, panels tuiPanels, tight bool) {
		candidate := plan
		candidate.digits, candidate.panels, candidate.tight = digits, panels, tight
		candidates = append(candidates, candidate)
	}
	switch plan.digits {
	case digitsFive:
		// Grow the digits into the room, but only so far: the biggest
		// scale (at most 2) whose digits still fit a panel and whose panels
		// still fit the rows, with at most a little air between the sections.
		// Beyond that the figures read as a poster, not a gauge.
		inner := width - 4
		if plan.panels == panelsSide {
			inner = (width-1)/2 - 4
		}
		if bigNumberWidth(3, 2) <= inner {
			// The bar stays one full-block row: a second row reads as two bars in
			// terminals that leave a gap between lines. The extra rows become air.
			for gap := 1; gap >= 0; gap-- {
				candidate := plan
				candidate.scale, candidate.gap, candidate.thick = 2, gap, 1
				candidates = append(candidates, candidate)
			}
		}
		with(digitsFive, plan.panels, false)
		with(digitsThree, plan.panels, false)
	case digitsThree:
		with(digitsThree, plan.panels, false)
	}
	if width >= 44 {
		with(digitsInline, panelsStack, false)
	}
	with(digitsNone, plan.panels, false)
	with(digitsNone, plan.panels, true)
	var lastDetail []string
	for _, candidate := range candidates {
		lastDetail = a.tuiGaugeDetail(state, width, 0, candidate)
		if len(lastDetail) <= budget {
			return candidate, lastDetail
		}
	}
	return candidates[len(candidates)-1], lastDetail
}

// tuiEmptyBody is the first screen: no accounts, so one column of welcome text
// across the whole width instead of an empty list beside an empty detail.
func (a *Application) tuiEmptyBody(state *tuiState, g tuiGeometry) []string {
	lines := []string{frameRow("", g, a.p)}
	for _, row := range a.tuiWelcomeRows(state, g.contentWidth, maxInt(1, g.bodyRows-2)) {
		lines = append(lines, frameRow(row, g, a.p))
	}
	return fitBodyLines(lines, g, a.p)
}

// tuiWideSplit is the one place that decides how wide the account list is in
// the two-column dashboard. The list grows a little on very wide screens; the
// detail pane keeps at least 44 columns and the list at least 34. The mouse
// drag, the [ ] keys and the renderer all read it, so they cannot disagree.
// tuiWideChrome is the columns a wide body spends around its two panes: two
// at each screen edge and two either side of the one-column divider.
const tuiWideChrome = 9

func tuiWideSplit(frameWidth, offset int) (base, minLeft, maxLeft, left int) {
	totalAvail := maxInt(2, frameWidth-tuiWideChrome)
	minLeft = minInt(34, totalAvail-1)
	maxLeft = maxInt(minLeft, totalAvail-44)
	base = maxInt(42, minInt(96, totalAvail*30/100))
	left = maxInt(minLeft, minInt(maxLeft, base+offset))
	return base, minLeft, maxLeft, left
}

func (a *Application) tuiPoolWideBody(state *tuiState, g tuiGeometry, plan tuiLayoutPlan) []string {
	offset := 0
	if state != nil {
		offset = state.splitOffset
	}
	_, _, _, left := tuiWideSplit(g.frameWidth, offset)
	g.leftWidth = left
	g.rightWidth = maxInt(1, maxInt(2, g.frameWidth-tuiWideChrome)-left)
	dividerColor := a.tuiGripColor(state, hitDivider)
	lines := []string{panelRowWithDivider("", "", g, a.p, dividerColor)}
	available := maxInt(0, g.bodyRows-len(lines))
	list := []string{a.tuiListTitle(state), ""}
	rows, hits := a.tuiAccountRowsHits(state, g.leftWidth, maxInt(0, available-len(list)), plan.listLines, true)
	state.listHits = hits
	state.listFirstRow = 1 + len(list) // body index of the first account row
	if len(rows) == 0 {
		rows = a.tuiEmptyListRows(state, g.leftWidth, available-len(list))
	}
	hoverUnselected := plan.listLines == 2 && a.p.BarBg != "" && state != nil && state.hover.kind == hitAccount && state.hover.key != "" && !strings.EqualFold(state.hover.key, state.selectedEmail)
	if hoverUnselected && len(hits) > 0 && strings.EqualFold(hits[0], state.hover.key) {
		list[len(list)-1] = a.tuiHoverRow("", g.leftWidth)
	}
	list = append(list, rows...)
	if hoverUnselected && len(hits) > 0 && strings.EqualFold(hits[len(hits)-1], state.hover.key) && len(list) < available {
		list = append(list, a.tuiHoverRow("", g.leftWidth))
	}
	plan, fittedDetail := a.tuiFitPlanWithDetail(state, g.rightWidth, available, plan)
	details := a.tuiScrollDetail(state, fittedDetail, available, g.rightWidth, func(width int) []string {
		return a.tuiGaugeDetail(state, width, 0, plan)
	})
	state.bodySplit = g.leftWidth + 4
	// Pointer targets, in frame columns: the list runs from column 2 up to
	// the divider at leftWidth+4, the gauges from leftWidth+7.
	top := state.bodyTop
	state.addAccountHits(hits, top+state.listFirstRow, 2, 2+g.leftWidth)
	state.addScrollHits("list", top+state.listFirstRow, top+state.listFirstRow+len(rows), 0, g.leftWidth+3, 1+g.leftWidth)
	state.addHit(tuiHit{kind: hitDivider, top: top, bottom: top + g.bodyRows, left: g.leftWidth + 3, right: g.leftWidth + 6})
	state.addScrollHits("detail", top+1, top+g.bodyRows, g.leftWidth+6, g.frameWidth, g.leftWidth+6+g.rightWidth)
	count := maxInt(len(list), len(details))
	for i := 0; i < count && len(lines) < g.bodyRows; i++ {
		left, right := "", ""
		if i < len(list) {
			left = list[i]
		}
		if i < len(details) {
			right = details[i]
		}
		lines = append(lines, panelRowWithDivider(left, right, g, a.p, dividerColor))
	}
	// The divider runs down to the status rule however short the content is.
	for len(lines) < g.bodyRows {
		lines = append(lines, panelRowWithDivider("", "", g, a.p, dividerColor))
	}
	return fitBodyLines(lines, g, a.p)
}

// tuiGripColor is the colour of the divider or rule when it is not quiet:
// the action colour while dragged, the text gray under the pointer.
func (a *Application) tuiGripColor(state *tuiState, kind tuiHitKind) string {
	switch {
	case a.p.Track == "" || state == nil:
		return ""
	case state.dragging:
		return firstString(a.p.Blue, a.p.Orange)
	case state.hover.kind == kind:
		return a.p.Gray
	}
	return ""
}
