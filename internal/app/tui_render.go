package app

import (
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
	email              string
	name               string
	avatar             string
	selected           bool
	active             bool
	health             string
	tone               tuiHealthTone
	needsAttention     bool
	attentionReason    string
	pools              []poolView
	status             tuiAccountStatus
	geminiRestricted   bool
	thirdPartyExcluded bool
	verify             *eligibilityError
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
		if i < len(lines) {
			screen[i] = margin + lines[i]
		} else {
			screen[i] = margin + fitVisible("", frameWidth, a.p)
		}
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
		mastheadRows := maxInt(0, state.bodyTop)
		for i, line := range lines {
			if i >= footerStart {
				continue
			}
			// Masthead rows (including the half-row BarBg/BodyBg transition) carry their own bg.
			if i < mastheadRows && !modal && a.p.BarBg != "" {
				continue
			}
			lines[i] = paintBodyBg(line, a.p.Reset, a.p.BodyBg)
		}
	}
	lines = a.tuiRefreshSweep(state, lines, footerStart, width+2, now)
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
	modalOpen := state != nil && oneOfMode(state.mode, tuiDialogOpen, tuiPalette, tuiForm, tuiLangPicker)
	topPad := g.frameHeight >= tuiHeaderAirMinHeight && g.frameWidth >= 48
	lines, headerChips := a.tuiMastheadLinesWithHits(a.displayVersion(), state, g, topPad)
	if g.frameWidth >= 48 && g.frameHeight >= 16 {
		if modalOpen {
			lines = append(lines, a.bodyRow("", g))
		} else {
			lines = append(lines, a.tuiHalfRowHeaderSpacer(g))
		}
	}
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
	if modalOpen {
		// A modal sits on a backdrop; its status line and key hints stay lit.
		lines = a.tuiBackdrop(lines, footerStart, lerpColor(a.p.Gray, a.p.Backdrop, open))
	}
	overlayDrawn := false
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
			overlayDrawn = true
			if open >= 1 {
				a.tuiDialogHits(state, g, len(content))
			}
		case tuiPalette:
			content := a.tuiPaletteContent(state, g.innerWidth, maxInt(8, g.frameHeight-4))
			lines = a.tuiOverlayOpening(lines, content, g.innerWidth, g.frameHeight, open)
			overlayDrawn = true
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
			overlayDrawn = true
			if open >= 1 {
				top, left, contentWidth := tuiOverlayBox(g, len(content))
				for k, index := range state.langPickerRows() {
					if index >= 0 && k < g.frameHeight-4 {
						state.addHit(tuiHit{kind: hitLang, index: index, top: top + 1 + k, bottom: top + 2 + k, left: left + 1, right: left + 1 + contentWidth})
					}
				}
			}
		case tuiForm:
			content, formHits := a.tuiFormContent(state, g.innerWidth, maxInt(6, g.frameHeight-4))
			lines = a.tuiOverlayOpening(lines, content, g.innerWidth, g.frameHeight, open)
			overlayDrawn = true
			if open >= 1 {
				top, left, _ := tuiOverlayBox(g, len(content))
				for _, h := range formHits {
					if h.top >= 0 && h.bottom <= g.frameHeight-4 {
						h.top += top + 1
						h.bottom += top + 1
						h.left += left + 2
						h.right += left + 2
						state.addHit(h)
					}
				}
			}
		}
		if state.toastActive(a.renderTime()) {
			lines = a.tuiToastOverlay(lines, state, g.innerWidth, g.frameHeight)
			overlayDrawn = true
		}
	}
	if overlayDrawn {
		return fitFrameLines(lines, g, a.p), footerStart
	}
	return lines, footerStart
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
	case tuiViewBackup:
		return 5
	default:
		return 0
	}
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
