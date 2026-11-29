package app

import (
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/term"
)

const tuiCredit = "credit: aklkbqx"

type tuiHealthTone uint8

const (
	tuiHealthReady tuiHealthTone = iota
	tuiHealthWarning
	tuiHealthCritical
	tuiHealthLimited
	tuiHealthCooldown
	tuiHealthPending
)

type tuiAccountView struct {
	email           string
	name            string
	avatar          string
	selected        bool
	active          bool
	health          string
	tone            tuiHealthTone
	needsAttention  bool
	attentionReason string
	pools           []poolView
	status          tuiAccountStatus
	verify          *eligibilityError
	// banded: the list draws the selection as a band over the rows, so the
	// block itself carries neither the tint nor the selection bar.
	banded bool
	// activeFx is how far the switch effect on the active account has run
	// (1 at rest); statusFlash marks a status word that just changed.
	activeFx    float64
	statusFlash bool
	// breath is how far the idle active dot has dimmed, 0 to 1.
	breath float64
}

type tuiLayout uint8

const (
	tuiLayoutWide tuiLayout = iota
	tuiLayoutStacked
	tuiLayoutCompact
)

// tuiGeometry is the single source of truth for a frame. Renderers receive
// terminal-inner width for backwards compatibility, but all calculations are
// made from this structure so borders, panels, overlays and status rows share
// exactly the same width contract.
type tuiGeometry struct {
	frameWidth   int
	frameHeight  int
	innerWidth   int
	contentWidth int
	sidePad      int
	bodyRows     int
	layout       tuiLayout
	leftWidth    int
	rightWidth   int
}

func tuiLayoutFor(width, height int) tuiLayout {
	if width < 64 || height < 16 {
		return tuiLayoutCompact
	}
	if width >= 92 && height >= 18 {
		return tuiLayoutWide
	}
	return tuiLayoutStacked
}

func newTUIGeometry(innerWidth, height int) tuiGeometry {
	// The smallest terminal is 28 columns; Horizon v7 uses full-bleed surfaces
	// with 2-column padding on desktop (>=64) and 1-column padding on compact (<64).
	frameWidth := maxInt(28, innerWidth+2)
	frameHeight := maxInt(12, height)
	sidePad := 2
	if frameWidth < 64 {
		sidePad = 1
	}
	g := tuiGeometry{
		frameWidth:   frameWidth,
		frameHeight:  frameHeight,
		innerWidth:   frameWidth - 2,
		contentWidth: maxInt(1, frameWidth-2*sidePad),
		sidePad:      sidePad,
		bodyRows:     tuiBodyRowsForWidth(frameWidth, frameHeight),
		layout:       tuiLayoutFor(frameWidth, frameHeight),
	}
	if g.layout == tuiLayoutWide {
		// Give the account table enough room for identity and health columns,
		// while keeping the selected account details dominant on large screens.
		g.leftWidth = maxInt(48, minInt(68, (frameWidth-tuiWideChrome)*46/100))
		g.rightWidth = maxInt(1, frameWidth-tuiWideChrome-g.leftWidth)
	}
	return g
}

// tuiMaxFrameWidth is the widest the dashboard grows. On a wider terminal the
// frame keeps this width and sits in the middle, like a page container, instead
// of stretching the list and gauges across the screen.
const tuiMaxFrameWidth = 112

// tuiFrameBox is the frame width and its left margin on a terminal this wide.
func tuiFrameBox(terminalWidth int) (width, left int) {
	width = minInt(maxInt(28, terminalWidth), tuiMaxFrameWidth)
	return width, maxInt(0, terminalWidth-width) / 2
}

// frameColumn turns a 1-based terminal mouse column into a 0-based column of the centred frame.
func (s *tuiState) frameColumn(col int) int {
	_, left := tuiFrameBox(s.width)
	return col - left - 1
}

// tuiScreen is every terminal row: the frame, indented by the margin that
// centres it.
func (a *Application) tuiScreen(state *tuiState, width, height int) []string {
	frameWidth, left := tuiFrameBox(width)
	lines := a.tuiLines(state, frameWidth-2, height)
	margin := strings.Repeat(" ", left)
	screen := make([]string, height)
	for i := range screen {
		line := ""
		if i < len(lines) {
			line = lines[i]
		}
		// tuiLines already guarantees this width. Keep the final clamp as a
		// terminal-safety net for unexpected data, never as layout logic.
		screen[i] = margin + fitVisible(line, frameWidth, a.p)
	}
	return screen
}

// frameTick says whether a timer frame should be drawn now. A frame that falls
// due while the terminal still holds the last one is skipped and owed: motion
// follows the clock, so nothing is lost, and the screen is drawn again as soon
// as the terminal has caught up instead of stopping on a stale frame.
func (s *tuiState) frameTick() bool {
	if s.frames.busy() {
		s.frameOwed = true
		return false
	}
	return true
}

// repaintWhole makes the next frame a whole paint, after the screen was left
// to another program.
func (s *tuiState) repaintWhole() {
	s.lastFrame = nil
	s.frames.repaintNext()
}

func (a *Application) renderTUI(state *tuiState, out *os.File) {
	width, height, err := termSize(out)
	if err != nil {
		width, height = 80, 24
	}
	state.width, state.height = maxInt(28, width), height
	lines := a.tuiScreen(state, state.width, height)
	if tuiUseASCII(os.Getenv) {
		lines = asciiLines(lines)
	}
	state.frameOwed = false
	if state.frames != nil {
		state.frames.submit(lines, state.width)
		return
	}
	if state.lastFrameWidth != state.width {
		state.lastFrame = nil // a new size is painted whole
	}
	if diff := tuiPaintDiff(state.lastFrame, lines, state.width); diff != "" {
		if out != nil && term.IsTerminal(int(out.Fd())) {
			// DEC private mode 2026 batches the entire diff into one atomic vblank
			// update on supporting terminals; older terminals ignore it cleanly.
			_, _ = ioWriteString(a.Out, "\x1b[?2026h"+diff+"\x1b[?2026l")
		} else {
			_, _ = ioWriteString(a.Out, diff)
		}
	}
	state.lastFrame, state.lastFrameWidth = lines, state.width
}

// tuiPaint is one full redraw: home, then every row. A row that fills the
// terminal leaves the cursor on its last column waiting to wrap, and any erase
// sent there (to the end of the line, or of the screen) wipes that column, so
// only a shorter row (a centred frame on a wide terminal) is followed by one.
// The rows cover the whole screen, so nothing below them needs clearing.
func tuiPaint(lines []string, width int) string {
	var output strings.Builder
	output.Grow((width + 8) * len(lines))
	output.WriteString("\x1b[H")
	for i, line := range lines {
		output.WriteString(line)
		if visibleWidth(line) < width {
			output.WriteString("\x1b[K")
		}
		if i < len(lines)-1 {
			output.WriteString("\r\n")
		}
	}
	if n := len(lines); n == 0 || visibleWidth(lines[n-1]) < width {
		output.WriteString("\x1b[J")
	}
	return output.String()
}

func termSize(file *os.File) (int, int, error) {
	width, height, err := termGetSize(file)
	if err != nil {
		return 0, 0, err
	}
	return maxInt(width, 28), maxInt(height, 12), nil
}

// Horizon v7 uses full-bleed horizontal surface bands rather than vertical side pillars.
const tuiRails = 0

func paintBodyBg(line, reset, bodyBg string) string {
	if bodyBg == "" {
		return line
	}
	line = strings.ReplaceAll(line, "\x1b[49m", bodyBg)
	var b strings.Builder
	b.Grow(len(line) + len(bodyBg)*2 + len(reset))
	if !strings.HasPrefix(line, "\x1b[48;") && !strings.HasPrefix(line, bodyBg) {
		b.WriteString(bodyBg)
	}
	rest := line
	for reset != "" {
		idx := strings.Index(rest, reset)
		if idx < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:idx])
		b.WriteString(reset)
		rest = rest[idx+len(reset):]
		if rest != "" && !strings.HasPrefix(rest, "\x1b[48;") && !strings.HasPrefix(rest, bodyBg) {
			b.WriteString(bodyBg)
		}
	}
	if reset == "" {
		b.WriteString(rest)
	} else if !strings.HasSuffix(b.String(), reset) {
		b.WriteString(reset)
	}
	return b.String()
}

// tuiLines draws the full screen for a terminal width+2 columns wide.
func (a *Application) tuiLines(state *tuiState, width, height int) []string {
	now := a.renderTime()
	// Horizon v7 keeps idle strictly at 0fps unless explicitly opted in.
	state.ambient = os.Getenv("AGY_SWAP_AMBIENT") == "1" && !state.ambientDisabled && state.motionEnabled && state.active != "" && strings.HasPrefix(a.p.Blue, "\x1b[38;2;")
	if state.active != state.prevActive {
		// A switch from one account to another starts the switch effect.
		if state.prevActive != "" && state.active != "" {
			state.activeChangedAt = now
		}
		state.prevActive = state.active
	}
	lines, footerStart := a.tuiFrameLines(state, maxInt(1, width), height)
	modal := oneOfMode(state.mode, tuiDialogOpen, tuiPalette, tuiForm, tuiLangPicker)
	if a.p.BodyBg != "" {
		hairline := maxInt(0, state.bodyTop-1)
		for i, line := range lines {
			if i >= footerStart {
				continue
			}
			// Masthead rows already carry BarBg (unless dimmed under a modal);
			// the hairline and body rows carry Obsidian BodyBg edge to edge.
			if i < hairline && !modal && a.p.BarBg != "" {
				continue
			}
			lines[i] = paintBodyBg(line, a.p.Reset, a.p.BodyBg)
		}
	}
	lines = a.tuiRefreshSweep(state, lines, width+2, now)
	return a.tuiWipe(state, lines, footerStart, width+2, now)
}

// tuiWipe reveals the screen from the top: all of it once at start-up, the
// body after a change of view. Rows not reached yet are blank.
func (a *Application) tuiWipe(state *tuiState, lines []string, footerStart, width int, now time.Time) []string {
	from, to, reach := 0, len(lines), 1.0
	if p := state.fxProgress(state.startedAt, tuiMotionStart, now); p < 1 {
		reach = easeOutCubic(p)
	} else if p := state.fxProgress(state.viewChangedAt, tuiMotionView, now); p < 1 {
		from, to, reach = state.bodyTop, footerStart, easeOutCubic(p)
	}
	if reach >= 1 {
		return lines
	}
	blank := strings.Repeat(" ", width)
	if a.p.BodyBg != "" {
		blank = a.p.BodyBg + blank + a.p.Reset
	}
	for i := from + int(float64(to-from)*reach+0.5); i < to; i++ {
		lines[i] = blank
	}
	return lines
}

// tuiFrameLines draws the frame and reports the first footer row.
func (a *Application) tuiFrameLines(state *tuiState, width, height int) ([]string, int) {
	if state != nil {
		capHint := 8
		if state.accounts != nil && state.accounts.Len() > capHint {
			capHint = state.accounts.Len()
		}
		state.frameViews = make(map[string]tuiAccountView, capHint)
		defer func() { state.frameViews = nil }()
		state.hits = state.hits[:0]
	}
	g := newTUIGeometry(width, height)
	topPad := g.frameHeight >= tuiHeaderAirMinHeight && g.frameWidth >= 48
	lines, headerChips := a.tuiMastheadLinesWithHits(a.displayVersion(), state, g, topPad)
	lines = append(lines, a.tuiRuleRow(g, a.p.Track))
	if state != nil {
		state.bodyTop = len(lines)
	}
	if state != nil && state.view != tuiViewDashboard {
		lines = append(lines, a.tuiViewBody(state, g.innerWidth, g.bodyRows)...)
	} else {
		lines = append(lines, a.tuiPoolBody(state, g.innerWidth, g.bodyRows)...)
	}
	status := a.tuiStatusLines(state, g.innerWidth)
	footer := a.tuiFooterLines(state, g.innerWidth)
	lines = append(lines, status...)
	lines = append(lines, footer...)
	if g.frameHeight >= tuiHeaderAirMinHeight {
		lines = append(lines, a.statRow("", g))
	}
	lines = fitFrameLines(lines, g, a.p)
	footerRows := len(status) + len(footer)
	if g.frameHeight >= tuiHeaderAirMinHeight {
		footerRows++
	}
	footerStart := len(lines) - footerRows
	// A modal opens over 160 ms: the backdrop dims from the text colour and
	// the box opens from its centre line.
	open := 1.0
	if state != nil {
		open = easeOutCubic(state.fxProgress(state.modalOpenedAt, tuiMotionModal, a.renderTime()))
	}
	if state != nil && oneOfMode(state.mode, tuiDialogOpen, tuiPalette, tuiForm, tuiLangPicker) {
		// A modal sits on a backdrop; its status line and key hints stay lit.
		lines = a.tuiBackdrop(lines, footerStart, lerpColor(a.p.Gray, a.p.Backdrop, open))
	}
	if state != nil {
		for _, h := range headerChips {
			state.addHit(h)
		}
		a.tuiFooterHits(state, lines, footerStart+len(status))
		switch state.mode {
		case tuiDialogOpen:
			chosen := 0.0
			if state.dialog != nil {
				// The choice slides from one button to the next.
				chosen = state.follow("dialog:"+state.dialog.Kind, float64(state.dialog.Index), tuiMotionSlide, a.renderTime())
			}
			content := a.tuiDialogLinesAt(state.dialog, chosen)
			lines = a.tuiOverlayOpening(lines, content, g.innerWidth, g.frameHeight, open)
			if open >= 1 {
				a.tuiDialogHits(state, g, len(content))
			}
		case tuiPalette:
			content := a.tuiPaletteLines(state, g.innerWidth)
			lines = a.tuiOverlayOpening(lines, content, g.innerWidth, g.frameHeight, open)
			if open >= 1 {
				top, left, contentWidth := tuiOverlayBox(g, len(content))
				for k, index := range state.paletteRows {
					if index >= 0 && k < g.frameHeight-4 {
						state.addHit(tuiHit{kind: hitPalette, index: index, top: top + 1 + k, bottom: top + 2 + k, left: left + 1, right: left + 1 + contentWidth})
					}
				}
			}
		case tuiLangPicker:
			content := a.tuiLangPickerLines(state, g.innerWidth)
			lines = a.tuiOverlayOpening(lines, content, g.innerWidth, g.frameHeight, open)
			if open >= 1 {
				top, left, contentWidth := tuiOverlayBox(g, len(content))
				for k, index := range state.langPickerRows() {
					if index >= 0 && k < g.frameHeight-4 {
						state.addHit(tuiHit{kind: hitLang, index: index, top: top + 1 + k, bottom: top + 2 + k, left: left + 1, right: left + 1 + contentWidth})
					}
				}
			}
		case tuiForm:
			lines = a.tuiOverlayOpening(lines, a.tuiFormLines(state, g.innerWidth), g.innerWidth, g.frameHeight, open)
		}
		if state.toastActive(a.renderTime()) {
			lines = a.tuiToastOverlay(lines, state, g.innerWidth, g.frameHeight)
		}
	}
	return fitFrameLines(lines, g, a.p), footerStart
}

func tuiActiveTabIndex(view tuiView) int {
	switch view {
	case tuiViewProfiles:
		return 1
	case tuiViewHistory:
		return 2
	case tuiViewSettings:
		return 3
	case tuiViewDoctor:
		return 4
	default:
		return 0
	}
}

func (a *Application) tuiHeaderLinesWithVersion(version string, state *tuiState, width int) []string {
	g := newTUIGeometry(width, 24)
	rows, _ := a.tuiMastheadLinesWithHits(version, state, g, false)
	return rows
}

func (a *Application) tuiMastheadLinesWithHits(version string, state *tuiState, g tuiGeometry, topPad bool) ([]string, []tuiHit) {
	lang := tuiStateLang(state)
	p := a.p
	barFg := firstString(p.BarBg, p.BodyBg)
	muted := p.muted()
	var rows []string
	var hits []tuiHit
	if topPad {
		rows = append(rows, a.barRow("", g))
	}
	startRow := len(rows)

	verStr := muted + "v" + tuiText(stateVersion(version)) + p.Reset
	updStr := ""
	if state != nil && state.availableUpdate != "" {
		updStr = "  " + p.Yellow + "v" + tuiText(state.availableUpdate) + " ↑" + p.Reset
	}

	// Build localized L:XX chip on right of masthead.
	langTag := strings.ToUpper(lang)
	langChip := "[" + "L:" + langTag + "]"
	if p.SelectBg != "" || p.KeyBg != "" {
		chipBg := firstString(p.SelectBg, p.KeyBg)
		langChip = chipBg + muted + " L:" + p.Reset + chipBg + p.Blue + p.Bold + langTag + " " + p.Reset
	}

	// Ultra-narrow or short header (<48 cols or <16 rows): single content row.
	if g.frameWidth < 48 || g.frameHeight < 16 {
		left := tuiCompactArch(p) + " " + tuiWordmark(p)
		if g.contentWidth >= visibleWidth(left)+visibleWidth(verStr)+1 {
			left += " " + verStr
		}
		if updStr != "" && g.contentWidth >= visibleWidth(left)+visibleWidth(updStr)+1 {
			left += updStr
		}
		right := ""
		if state != nil && state.refreshing {
			right = p.Blue + p.Bold + "◇" + p.Reset
			if g.contentWidth >= visibleWidth(left)+visibleWidth(right)+8 {
				right = p.Blue + p.Bold + "◇ " + tuiT(lang, "syncing") + p.Reset
			}
		} else if g.contentWidth >= visibleWidth(left)+visibleWidth(langChip)+2 {
			right = langChip
		}
		line := left
		if right != "" {
			line = rowSpread(left, right, g.contentWidth, p)
		}
		rows = append(rows, a.barRow(line, g))
		if right == langChip && langChip != "" {
			chipStart := g.sidePad + g.contentWidth - visibleWidth(langChip)
			hits = append(hits, tuiHit{kind: hitChip, key: "L", top: startRow, bottom: startRow + 1, left: chipStart, right: chipStart + visibleWidth(langChip)})
		}
		return rows, hits
	}

	tabs := []struct {
		id    string
		label string
	}{
		{"dashboard", tuiT(lang, "tab_accounts")},
		{"profiles", tuiT(lang, "tab_profiles")},
		{"history", tuiT(lang, "tab_history")},
		{"settings", tuiT(lang, "tab_settings")},
		{"doctor", tuiT(lang, "tab_doctor")},
	}
	activeIdx := 0
	if state != nil {
		activeIdx = tuiActiveTabIndex(state.view)
	}

	// Compact two-row masthead (48..63 cols, e.g., 50x24 pane).
	if g.frameWidth < 64 {
		arch := tuiCompactArch(p)
		leftBrand := arch + " " + tuiWordmark(p)
		shownTabs := []int{0, 1, 4} // Accounts, Profiles, Doctor
		if activeIdx == 2 || activeIdx == 3 {
			shownTabs = []int{0, activeIdx, 4}
		}
		tabGap := "  "
		var tabParts []string
		tabWidths := make([]int, len(shownTabs))
		totalTabW := 0
		for idx, ti := range shownTabs {
			tw := visibleWidth(tabs[ti].label)
			tabWidths[idx] = tw
			totalTabW += tw
			if idx > 0 {
				totalTabW += len(tabGap)
			}
			colFg := p.Gray
			if ti == activeIdx {
				colFg = p.White + p.Bold
			}
			tabParts = append(tabParts, colFg+tabs[ti].label+p.Reset)
		}
		tabsStr := strings.Join(tabParts, tabGap)
		rightChip := langChip
		if state != nil && state.refreshing {
			rightChip = p.Blue + p.Bold + "◇ " + tuiT(lang, "syncing") + p.Reset
		}
		leftW := visibleWidth(leftBrand)
		rightW := visibleWidth(rightChip)
		row0 := ""
		tabStartInRow0 := -1
		if leftW+2+totalTabW+2+rightW <= g.contentWidth {
			leftPad := maxInt(1, (g.contentWidth-rightW-totalTabW-leftW)/2)
			rightPad := maxInt(1, g.contentWidth-leftW-leftPad-totalTabW-rightW)
			row0 = leftBrand + strings.Repeat(" ", leftPad) + tabsStr + strings.Repeat(" ", rightPad) + rightChip
			tabStartInRow0 = leftW + leftPad
		} else {
			if leftW+1+totalTabW <= g.contentWidth {
				gap := maxInt(1, g.contentWidth-leftW-totalTabW)
				row0 = leftBrand + strings.Repeat(" ", gap) + tabsStr
				tabStartInRow0 = leftW + gap
			} else {
				row0 = rowSpread(leftBrand, rightChip, g.contentWidth, p)
			}
		}
		rows = append(rows, a.barRow(row0, g))

		if tabStartInRow0 >= 0 {
			cursor := g.sidePad + tabStartInRow0
			for idx, ti := range shownTabs {
				tw := tabWidths[idx]
				hits = append(hits, tuiHit{kind: hitTab, key: tabs[ti].id, index: ti, top: startRow, bottom: startRow + 2, left: cursor, right: cursor + tw})
				cursor += tw + len(tabGap)
			}
		}
		if rightChip == langChip {
			chipStart := g.sidePad + g.contentWidth - rightW
			hits = append(hits, tuiHit{kind: hitChip, key: "L", top: startRow, bottom: startRow + 1, left: chipStart, right: chipStart + rightW})
		}

		// Row 1: version left + Cobalt active tab underline + active email right.
		leftMeta := verStr
		if updStr != "" {
			leftMeta = verStr + updStr
		}
		rightMeta := muted + tuiT(lang, "local") + p.Reset
		if state != nil && state.refreshing {
			rightMeta = p.Blue + p.Bold + "◇ " + tuiT(lang, "syncing") + p.Reset
		} else if state != nil && state.active != "" {
			rightMeta = p.Blue + "● " + p.Reset + p.secondary() + tuiText(state.active) + p.Reset
		}
		var underStr string
		underX := -1
		if tabStartInRow0 >= 0 {
			cursor := tabStartInRow0
			for idx, ti := range shownTabs {
				if ti == activeIdx {
					underX = cursor
					underStr = p.Blue + p.Bold + strings.Repeat("━", tabWidths[idx]) + p.Reset
					break
				}
				cursor += tabWidths[idx] + len(tabGap)
			}
		}
		row1 := rowSpread(leftMeta, rightMeta, g.contentWidth, p)
		if underX >= 0 {
			underW := visibleWidth(underStr)
			leftSpace := maxInt(1, underX-visibleWidth(leftMeta))
			if visibleWidth(leftMeta) < underX && underX+underW < g.contentWidth {
				availRight := maxInt(0, g.contentWidth-underX-underW-1)
				trimmedRight := rightMeta
				if visibleWidth(trimmedRight) > availRight {
					if availRight >= 6 {
						trimmedRight = truncateVisible(trimmedRight, availRight, p)
					} else {
						trimmedRight = ""
					}
				}
				row1 = fitVisible(leftMeta, underX, p) + underStr
				if trimmedRight != "" {
					pad := maxInt(1, g.contentWidth-underX-underW-visibleWidth(trimmedRight))
					row1 += strings.Repeat(" ", pad) + trimmedRight
				}
				_ = leftSpace
			}
		}
		rows = append(rows, a.barRow(row1, g))
		return rows, hits
	}

	// Desktop 2-row masthead (64..112 cols).
	arch := tuiArchLogo(p)
	wordmark := tuiWordmark(p)
	left0 := arch[0] + "  " + wordmark + "  " + verStr + updStr
	left1 := arch[1] + "  " + muted + tuiT(lang, "subtitle") + p.Reset

	var right0 string
	langStartOffset := -1
	if state != nil && state.refreshing {
		if state.refreshTotal > 1 && state.refreshDone > 0 {
			right0 = p.Blue + p.Bold + fmt.Sprintf("◇ %s %d/%d", tuiT(lang, "syncing"), state.refreshDone, state.refreshTotal) + p.Reset
		} else {
			right0 = p.Blue + p.Bold + "◇ " + tuiT(lang, "syncing") + p.Reset
		}
		if g.contentWidth >= 92 {
			right0 += "  " + langChip
			langStartOffset = visibleWidth(right0) - visibleWidth(langChip)
		}
	} else {
		emailPart := muted + tuiT(lang, "local") + p.Reset
		if state != nil && state.active != "" {
			emailMax := 22
			if g.contentWidth < 92 {
				emailMax = 14
			}
			emailStr := truncateVisible(tuiText(state.active), emailMax, p)
			emailPart = p.Blue + "●" + p.Reset + " " + p.secondary() + emailStr + p.Reset
		}
		right0 = emailPart + "  " + langChip
		langStartOffset = visibleWidth(right0) - visibleWidth(langChip)
	}

	tabGap := "   "
	if g.contentWidth < 92 {
		tabGap = "  "
	}
	if g.contentWidth < 76 {
		tabGap = " "
	}
	var tabWidths []int
	var totalTabW int
	var tabsStr string
	buildTabs := func(gap string) {
		tabWidths = make([]int, len(tabs))
		totalTabW = 0
		tabParts := make([]string, 0, len(tabs))
		for i, tab := range tabs {
			tw := visibleWidth(tab.label)
			tabWidths[i] = tw
			totalTabW += tw
			if i > 0 {
				totalTabW += len(gap)
			}
			fg := p.Gray
			if i == activeIdx {
				fg = p.White + p.Bold
			}
			tabParts = append(tabParts, fg+tab.label+p.Reset)
		}
		tabsStr = strings.Join(tabParts, gap)
	}
	buildTabs(tabGap)

	left0W := visibleWidth(left0)
	right0W := visibleWidth(right0)
	verMovedToRow1 := false
	// Shrink secondary metadata gradually on 64..96-col screens so the 5 centered
	// tabs, [L:XX] language chip, and version tag all stay visible.
	if left0W+totalTabW+right0W+4 > g.contentWidth {
		if state == nil || !state.refreshing {
			right0 = langChip
			right0W = visibleWidth(right0)
			langStartOffset = 0
		}
		if left0W+totalTabW+right0W+4 > g.contentWidth && tabGap != " " {
			tabGap = " "
			buildTabs(tabGap)
		}
		if left0W+totalTabW+right0W+4 > g.contentWidth {
			left0 = arch[0] + " " + wordmark + " " + verStr + updStr
			left0W = visibleWidth(left0)
		}
		if left0W+totalTabW+right0W+4 > g.contentWidth {
			left0 = tuiCompactArch(p) + " " + wordmark + " " + verStr + updStr
			left0W = visibleWidth(left0)
		}
		if left0W+totalTabW+right0W+4 > g.contentWidth {
			left0 = tuiCompactArch(p) + " " + wordmark + updStr
			left0W = visibleWidth(left0)
			left1 = verStr
			verMovedToRow1 = true
		}
	}

	centeredTabX := (g.contentWidth - totalTabW) / 2
	minTabX := left0W + 2
	maxTabX := g.contentWidth - right0W - 2 - totalTabW
	tabX := maxInt(minTabX, minInt(maxTabX, centeredTabX))

	var row0, row1 string
	if tabX+totalTabW+2 <= g.contentWidth-right0W && tabX >= left0W+2 {
		gapLeft := tabX - left0W
		gapRight := g.contentWidth - tabX - totalTabW - right0W
		row0 = left0 + strings.Repeat(" ", gapLeft) + tabsStr + strings.Repeat(" ", gapRight) + right0

		// Active tab underline on Row 1 aligned directly below active tab.
		actX := tabX
		for i := 0; i < activeIdx; i++ {
			actX += tabWidths[i] + len(tabGap)
		}
		actW := tabWidths[activeIdx]
		under := p.Blue + p.Bold + strings.Repeat("━", actW) + p.Reset
		left1Limit := maxInt(6, actX-2)
		if verMovedToRow1 {
			left1Limit = maxInt(6, actX-1)
		}
		trimmedLeft1 := truncateVisible(left1, left1Limit, p)
		left1W := visibleWidth(trimmedLeft1)
		rightMeta := ""
		if state != nil && !state.refreshing {
			if state.accounts != nil && state.accounts.Len() > 0 {
				metaText := tuiT(lang, "idle_0fps")
				if actX+actW+2+visibleWidth(metaText) <= g.contentWidth {
					rightMeta = muted + metaText + p.Reset
				}
			}
		}
		row1 = trimmedLeft1 + strings.Repeat(" ", maxInt(1, actX-left1W)) + under
		if rightMeta != "" {
			rGap := g.contentWidth - actX - actW - visibleWidth(rightMeta)
			if rGap >= 2 {
				row1 += strings.Repeat(" ", rGap) + rightMeta
			}
		}

		// Record tab hit rectangles across rows 0..1.
		cursor := g.sidePad + tabX
		for i, tab := range tabs {
			hits = append(hits, tuiHit{
				kind:   hitTab,
				key:    tab.id,
				index:  i,
				top:    startRow,
				bottom: startRow + 2,
				left:   cursor,
				right:  cursor + tabWidths[i],
			})
			cursor += tabWidths[i] + len(tabGap)
		}
	} else {
		// Tight fallback (<68 cols): keep brand + version left, right chip intact.
		langStartOffset = visibleWidth(right0) - visibleWidth(langChip)
		if visibleWidth(left0)+1+visibleWidth(right0) > g.contentWidth {
			right0 = truncateVisible(right0, maxInt(1, g.contentWidth-visibleWidth(left0)-1), p)
		}
		row0 = rowSpread(left0, right0, g.contentWidth, p)
		row1 = fitVisible(left1, g.contentWidth, p)
	}

	if langStartOffset >= 0 {
		rightStart := g.sidePad + g.contentWidth - visibleWidth(right0) + langStartOffset
		chipW := visibleWidth(langChip)
		if rightStart >= 0 && rightStart+chipW <= g.frameWidth {
			hits = append(hits, tuiHit{
				kind:   hitChip,
				key:    "L",
				top:    startRow,
				bottom: startRow + 1,
				left:   rightStart,
				right:  rightStart + chipW,
			})
		}
	}
	_ = barFg
	rows = append(rows, a.barRow(row0, g), a.barRow(row1, g))
	return rows, hits
}

func (a *Application) displayVersion() string {
	v := stateVersion(a.Version)
	build := strings.TrimSpace(a.BuildID)
	if build == "dev" {
		if info, ok := readBuildInfo(); ok && !isLocalDevBuild(build, info) {
			return v
		}
	}
	if build != "" && build != "unknown" && build != "release" && build != "release-v"+v && build != "demo" {
		if !strings.HasSuffix(v, "-"+build) {
			return v + "-" + build
		}
	}
	return v
}

func (a *Application) tuiTopLines(state *tuiState, width int) []string {
	return a.tuiHeaderLinesWithVersion(a.displayVersion(), state, width)
}
