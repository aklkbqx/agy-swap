package app

import (
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

func (a *Application) tuiStatusLines(state *tuiState, width int) []string {
	g := newTUIGeometry(width, 24)
	lang := tuiStateLang(state)
	p := a.p
	muted := p.muted()
	accent := firstString(p.Blue, p.Cyan)
	content := ""
	switch {
	case state != nil && state.mode == tuiSearch:
		caret := "▌"
		if state.motionEnabled && a.renderTime().UnixMilli()/tuiCaretBlink.Milliseconds()%2 == 1 {
			caret = " "
		}
		content = accent + "/" + cleanText(state.search) + caret + p.Reset
	case state != nil && state.mode == tuiLangPicker:
		content = accent + "● " + p.Reset + p.White + tuiT(lang, "lang_modal_title") + p.Reset + muted + " · " + tuiT(lang, "lang_modal_footer") + p.Reset
	case state != nil && state.mode == tuiDialogOpen && state.dialog != nil && state.dialog.Kind != "help":
		content = p.Yellow + cleanText(state.dialog.Title) + "?" + p.Reset + p.Gray + "  ←→ choose · Enter select · Esc cancel" + p.Reset
	case state != nil && state.mode == tuiPalette:
		content = accent + "● " + p.Reset + p.White + tuiT(lang, "palette_title") + p.Reset + muted + " · " + tuiT(lang, "palette_footer") + p.Reset
	case state != nil && state.mode == tuiForm:
		content = accent + "Editing · choose a field, then Enter to save" + p.Reset
	case state != nil && state.job != nil && !state.job.Done:
		content = accent + "◐ " + cleanText(state.job.Label) + "…" + p.Reset
	case state != nil && state.refreshing:
		if state.refreshTotal > 1 && state.refreshDone > 0 {
			content = accent + fmt.Sprintf("◇ %s (%d/%d)…", tuiT(lang, "syncing"), state.refreshDone, state.refreshTotal) + p.Reset
		} else {
			content = accent + "◇ " + tuiT(lang, "syncing") + "…" + p.Reset
		}
	case state != nil && state.resolvingToken != "":
		content = accent + "⌁ Resolving active session…" + p.Reset
	case state != nil && state.message != "":
		prefix, color := "› ", accent
		switch state.messageType {
		case "success":
			prefix, color = "✓ ", p.Green
		case "error":
			prefix, color = "✕ ", p.Red
		case "warning":
			prefix, color = "⚠ ", p.Yellow
		}
		content = color + prefix + cleanText(state.message) + p.Reset
	case state != nil && state.mode == tuiBrowse && state.hover.kind == hitTab:
		icon, labelKey, shortcut := tuiViewTabMeta(state.hover.key)
		content = accent + icon + " " + p.Reset + p.White + p.Bold + tuiT(lang, labelKey) + p.Reset + muted + " [" + shortcut + "] · " + tuiViewHintFor(lang, state.view) + p.Reset
	case state == nil || state.accounts == nil || state.accounts.Len() == 0:
		if state != nil && state.view != tuiViewDashboard {
			icon, labelKey, _ := tuiViewTabMeta(tuiViewID(state.view))
			content = accent + icon + " " + p.Reset + p.White + p.Bold + tuiT(lang, labelKey) + p.Reset + muted + " · " + tuiViewHintFor(lang, state.view) + p.Reset
		} else {
			content = p.Yellow + tuiT(lang, "empty_status") + p.Reset
		}
	case state.view != tuiViewDashboard:
		icon, labelKey, _ := tuiViewTabMeta(tuiViewID(state.view))
		content = accent + icon + " " + p.Reset + p.White + p.Bold + tuiT(lang, labelKey) + p.Reset + p.Gray + " · " + tuiViewHintFor(lang, state.view) + p.Reset
	default:
		total := state.accounts.Len()
		pos := 1
		for i, em := range state.visibleEmails() {
			if strings.EqualFold(em, state.selectedEmail) {
				pos = i + 1
				break
			}
		}
		content = p.Green + "● " + p.Reset + muted + fmt.Sprintf("%d/%d · %s · %s", pos, total, tuiT(lang, "vault_sealed"), tuiT(lang, "status_ready_hi")) + p.Reset
	}

	motionLabel := "[M] " + tuiT(lang, "motion_subtle")
	if state != nil && !state.motionEnabled {
		motionLabel = "[M] " + tuiT(lang, "motion_off")
	}
	rightMeta := muted + motionLabel + " · " + tuiT(lang, "idle_0fps") + p.Reset
	if g.contentWidth >= 80 {
		withCredit := muted + motionLabel + " · " + tuiT(lang, "idle_0fps") + " · aklkbqx" + p.Reset
		if visibleWidth(content)+3+visibleWidth(withCredit) <= g.contentWidth {
			rightMeta = withCredit
		}
	}
	if visibleWidth(content)+3+visibleWidth(rightMeta) <= g.contentWidth {
		content = rowSpread(content, rightMeta, g.contentWidth, p)
	}
	return []string{
		a.bodyRow("", g),
		a.statRow(content, g),
	}
}

// tuiViewHintFor returns the localized status line of a screen other than the dashboard.
func tuiViewHintFor(lang string, view tuiView) string {
	switch view {
	case tuiViewProfiles:
		return tuiT(lang, "hint_profiles")
	case tuiViewHistory:
		return tuiT(lang, "hint_history")
	case tuiViewSettings:
		return tuiT(lang, "hint_settings")
	case tuiViewDoctor:
		return tuiT(lang, "hint_doctor")
	case tuiViewBackup:
		return tuiT(lang, "hint_backup")
	}
	return tuiT(lang, "hint_ready")
}

func (a *Application) tuiToastOverlay(base []string, state *tuiState, width, height int) []string {
	g := newTUIGeometry(width, height)
	now := a.renderTime()
	if !state.toastActive(now) {
		return fitFrameLines(base, g, a.p)
	}

	color, icon := a.p.Cyan, "›"
	switch state.toastType {
	case "success":
		color, icon = a.p.Green, "✓"
	case "error":
		color, icon = a.p.Red, "✕"
	}
	plain := icon + " " + tuiText(state.toast)
	boxWidth := minInt(maxInt(24, visibleWidth(plain)+4), maxInt(18, g.frameWidth-4))
	innerWidth := maxInt(1, boxWidth-2)
	top := color + "╭" + strings.Repeat("─", innerWidth) + "╮" + a.p.Reset
	body := color + "│" + a.p.Reset + fitVisible(" "+color+plain+a.p.Reset, innerWidth, a.p) + color + "│" + a.p.Reset
	// The bottom edge counts down: the part still lit is the time left.
	lit := innerWidth
	if !state.toastUntil.IsZero() {
		left := float64(state.toastUntil.Sub(now)) / float64(tuiToastDuration)
		lit = int(float64(innerWidth)*max(0, min(1, left)) + 0.5)
	}
	bottom := color + "╰" + strings.Repeat("─", lit)
	if lit < innerWidth {
		bottom += a.p.Track + strings.Repeat("─", innerWidth-lit) + color
	}
	bottom += "╯" + a.p.Reset
	box := []string{top, body, bottom}
	base = fitFrameLines(base, g, a.p)
	// Sit above the status divider so the box never merges with a frame rule;
	// a new toast rises two rows into place.
	rise := 1 - easeOutCubic(state.fxProgress(state.toastShownAt, tuiMotionToast, now))
	rowStart := maxInt(1, g.frameHeight-len(box)-5) + int(2*rise+0.5)
	left := maxInt(1, g.frameWidth-boxWidth-2)
	for index, line := range box {
		row := rowStart + index
		if row >= 0 && row < len(base) {
			base[row] = overlayVisible(base[row], line, left, a.p)
		}
	}
	return base
}

// formatKeycaps draws key hints. With colour a key is a chip, " Enter " on
// the key colour, the same width as the "[Enter]" drawn without colour.
// tuiFlashKey lights the chip of the key just pressed, for a moment, as the
// key's feedback.
func (a *Application) tuiFlashKey(state *tuiState, row string) string {
	if a.p.KeyBg == "" || state.fxProgress(state.keyFlashAt, tuiMotionFlash, a.renderTime()) >= 1 {
		return row
	}
	label := map[string]string{
		"enter": "Enter", "up": "↑↓", "down": "↑↓", "k": "↑↓", "j": "↑↓", "ctrl-k": "^K", ":": "^K",
		"?": "?", "q": "q", "w": "w", "b": "b", "c": "c", "x": "x", "i": "i", "v": "v", "e": "e",
		"a": "a", "t": "t", "d": "d", "f": "f", "[": "[ ]", "]": "[ ]", "L": "L", "M": "M", "/": "/", "r": "r",
	}[state.keyFlash]
	if label == "" {
		return row
	}
	accent := firstString(a.p.Blue, a.p.Orange)
	lit := tuiAsBackground(accent) + tuiAsForeground(firstString(a.p.WellBg, firstString(a.p.BodyBg, "\x1b[48;5;232m"))) + a.p.Bold + " " + label + " " + a.p.Reset
	for _, fg := range []string{a.p.White, a.p.Blue} {
		if fg == "" {
			continue
		}
		chip := a.p.KeyBg + a.p.Bold + fg + " " + label + " " + a.p.Reset
		if strings.Contains(row, chip) {
			return strings.Replace(row, chip, lit, 1)
		}
	}
	return row
}

// tuiAsBackground turns a foreground colour code into the same colour as a
// background, and tuiAsForeground the other way; black when there is none.
func tuiAsBackground(fg string) string {
	switch {
	case strings.HasPrefix(fg, "\x1b[38;"):
		return "\x1b[48;" + strings.TrimPrefix(fg, "\x1b[38;")
	case len(fg) == 5 && strings.HasPrefix(fg, "\x1b[3"):
		return "\x1b[4" + fg[3:]
	}
	return fg
}

func tuiAsForeground(bg string) string {
	if strings.HasPrefix(bg, "\x1b[48;") {
		return "\x1b[38;" + strings.TrimPrefix(bg, "\x1b[48;")
	}
	return "\x1b[30m"
}

func isPrimaryHorizonKey(inner string) bool {
	switch inner {
	case "^K", "Enter", "↵", "L", "M", "w", "a":
		return true
	}
	return false
}

func formatKeycaps(p palette, pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		key := p.White + pairs[i] + p.Reset
		if p.KeyBg != "" {
			inner := strings.TrimSuffix(strings.TrimPrefix(pairs[i], "["), "]")
			if inner == "[]/[]" {
				inner = "[ ]"
			}
			fg := p.White
			if isPrimaryHorizonKey(inner) && p.Blue != "" {
				fg = p.Blue
			}
			key = p.KeyBg + p.Bold + fg + " " + inner + " " + p.Reset
		}
		parts = append(parts, key+" "+p.muted()+pairs[i+1]+p.Reset)
	}
	return strings.Join(parts, "  ")
}

func (a *Application) tuiFooterLines(state *tuiState, width int) []string {
	g := newTUIGeometry(width, 24)
	lang := tuiStateLang(state)
	canVerify := false
	if state != nil && state.accounts != nil {
		if _, account, ok := state.selectedAccount(); ok {
			if ineligible, ok := accountEligibility(account); ok && ineligible.URL != "" {
				canVerify = true
			}
		}
		if !canVerify && state.view == tuiViewDoctor {
			for _, em := range state.accounts.Order {
				if acc := state.accounts.ByEmail[em]; acc != nil {
					if ineligible, ok := accountEligibility(acc); ok && ineligible.URL != "" {
						canVerify = true
						break
					}
				}
			}
		}
	}
	langLabel := strings.ToUpper(lang)
	emptyDashboard := state != nil && state.view == tuiViewDashboard && (state.accounts == nil || state.accounts.Len() == 0)
	var hints []keyHint
	switch {
	case emptyDashboard:
		hints = []keyHint{
			{"[a]", tuiT(lang, "key_add"), 5},
			{"[^K]", tuiT(lang, "key_palette"), 4},
			{"[L]", langLabel, 4},
			{"[M]", tuiT(lang, "key_motion"), 2},
			{"[?]", tuiT(lang, "key_help"), 3},
			{"[q]", tuiT(lang, "key_quit"), 5},
		}
	case canVerify:
		hints = []keyHint{
			{"[↑↓]", tuiT(lang, "key_move"), 4},
			{"[Enter]", tuiT(lang, "key_swap"), 5},
			{"[w]", tuiT(lang, "key_verify"), 5},
			{"[^K]", tuiT(lang, "key_palette"), 4},
			{"[L]", langLabel, 3},
			{"[?]", tuiT(lang, "key_help"), 2},
			{"[q]", tuiT(lang, "key_quit"), 5},
		}
		if state != nil && state.view == tuiViewDashboard && g.layout == tuiLayoutWide && g.contentWidth >= 96 {
			hints = []keyHint{
				{"[↑↓]", tuiT(lang, "key_move"), 4},
				{"[Enter]", tuiT(lang, "key_swap"), 5},
				{"[w]", tuiT(lang, "key_verify"), 5},
				{"[r]", tuiT(lang, "key_sync"), 2},
				{"[^K]", tuiT(lang, "key_palette"), 4},
				{"[L]", langLabel, 3},
				{"[?]", tuiT(lang, "key_help"), 2},
				{"[q]", tuiT(lang, "key_quit"), 5},
			}
		}
	default:
		hints = []keyHint{
			{"[↑↓]", tuiT(lang, "key_move"), 4},
			{"[Enter]", tuiT(lang, "key_swap"), 5},
			{"[/]", tuiT(lang, "key_search"), 2},
			{"[r]", tuiT(lang, "key_sync"), 3},
			{"[^K]", tuiT(lang, "key_palette"), 4},
			{"[L]", langLabel, 4},
			{"[M]", tuiT(lang, "key_motion"), 2},
			{"[?]", tuiT(lang, "key_help"), 3},
			{"[q]", tuiT(lang, "key_quit"), 5},
		}
	}
	footer := a.fitKeycaps(hints, g.contentWidth)
	if state != nil && state.view != tuiViewDashboard {
		viewHints := []keyHint{{"[↑↓]", "Navigate", 4}, {"[Enter]", "Edit", 5}, {"[b]", "Backup", 4}, {"[L]", langLabel, 2}, {"[^K]", tuiT(lang, "key_actions"), 3}, {"[?]", tuiT(lang, "key_help"), 1}}
		switch state.view {
		case tuiViewBackup:
			viewHints = []keyHint{{"[x]", "Export", 5}, {"[e]", "Encrypt export", 4}, {"[i]", "Import", 5}, {"[v]", "Verify", 3}, {"[b]", tuiT(lang, "key_back"), 4}, {"[^K]", tuiT(lang, "key_actions"), 2}}
		case tuiViewHistory:
			viewHints = []keyHint{{"[c]", "Clear", 5}, {"[x]", "Export", 4}, {"[b]", "Backup", 4}, {"[^K]", tuiT(lang, "key_actions"), 2}}
		case tuiViewSettings:
			viewHints = []keyHint{{"[e]", "Edit", 5}, {"[a]", "Alias", 3}, {"[f]", "Binding", 4}, {"[t]", "Target", 3}, {"[b]", "Backup", 4}, {"[^K]", tuiT(lang, "key_actions"), 2}}
		case tuiViewDoctor:
			viewHints = []keyHint{{"[Enter]", tuiT(lang, "key_run_again"), 5}, {"[M]", tuiT(lang, "key_motion"), 3}, {"[L]", langLabel, 3}, {"[b]", "Backup", 4}, {"[^K]", tuiT(lang, "key_actions"), 2}, {"[q]", tuiT(lang, "key_quit"), 4}}
			if canVerify {
				viewHints = append([]keyHint{{"[w]", tuiT(lang, "key_verify"), 5}}, viewHints...)
			}
		case tuiViewProfiles:
			viewHints = []keyHint{{"[c]", "Create", 5}, {"[Enter]", "Edit", 4}, {"[d]", "Delete", 3}, {"[b]", "Backup", 4}, {"[^K]", tuiT(lang, "key_actions"), 2}}
		}
		footer = a.fitKeycaps(viewHints, g.contentWidth)
	}
	if state != nil {
		switch state.mode {
		case tuiSearch:
			footer = a.fitKeycaps([]keyHint{{"[Type]", "Filter", 5}, {"[Enter]", tuiT(lang, "key_apply"), 5}, {"[Esc]", tuiT(lang, "key_cancel"), 4}, {"[Bksp]", "Erase", 2}}, g.contentWidth)
		case tuiLangPicker:
			footer = a.fitKeycaps([]keyHint{{"[↑↓]", tuiT(lang, "key_select"), 4}, {"[Enter]", tuiT(lang, "key_apply"), 5}, {"[1-5]", "Jump", 2}, {"[Esc]", tuiT(lang, "key_cancel"), 4}}, g.contentWidth)
		case tuiDialogOpen:
			if state.dialog != nil && state.dialog.Kind == "help" {
				footer = a.p.White + "[Any key]" + a.p.Reset + " " + a.p.Gray + tuiT(lang, "key_close") + a.p.Reset
			} else {
				footer = a.fitKeycaps([]keyHint{{"[←→]", tuiT(lang, "key_choose"), 4}, {"[Enter]", tuiT(lang, "key_select"), 5}, {"[y/n]", "Shortcut", 2}, {"[Esc]", tuiT(lang, "key_cancel"), 4}}, g.contentWidth)
			}
		case tuiPalette:
			footer = a.fitKeycaps([]keyHint{{"[↑↓]", tuiT(lang, "key_move"), 4}, {"[Enter]", "Run", 5}, {"[Type]", "Filter", 2}, {"[Esc]", tuiT(lang, "key_close"), 4}}, g.contentWidth)
		case tuiForm:
			footer = a.fitKeycaps([]keyHint{{"[↑↓]", "Field", 4}, {"[←→]", tuiT(lang, "key_choose"), 3}, {"[Enter]", "Next/Save", 5}, {"[Esc]", tuiT(lang, "key_cancel"), 4}}, g.contentWidth)
		}
	}
	return []string{a.statRow(a.tuiFlashKey(state, footer), g)}
}

// keyHint is one footer key. A higher keep value survives narrower screens.
type keyHint struct {
	key, label string
	keep       int
}

// fitKeycaps draws the hints in order. When the row is too wide it gives up
// the least useful things first: the labels and then the keys of the
// lowest-priority hints, then the labels of the more important ones.
func (a *Application) fitKeycaps(hints []keyHint, width int) string {
	return fitKeycapsPalette(a.p, hints, width)
}

func fitKeycapsPalette(p palette, hints []keyHint, width int) string {
	list := append([]keyHint(nil), hints...)
	render := func() string {
		pairs := make([]string, 0, len(list)*2)
		for _, hint := range list {
			pairs = append(pairs, hint.key, hint.label)
		}
		return strings.TrimRight(formatKeycaps(p, pairs...), " ")
	}
	fits := func() bool { return visibleWidth(render()) <= width }
	for level := 1; level <= 5 && !fits(); level++ {
		if level <= 2 {
			// A bare key such as [^K] says nothing, so these drop whole, one at a time from the right.
			for i := len(list) - 1; i >= 0 && !fits(); i-- {
				if list[i].keep <= level {
					list = append(list[:i], list[i+1:]...)
				}
			}
			continue
		}
		for i := len(list) - 1; i >= 0 && !fits(); i-- {
			if list[i].keep == level {
				list[i].label = ""
			}
		}
	}
	for !fits() && len(list) > 1 {
		lowest := 0
		for i, hint := range list {
			if hint.keep < list[lowest].keep {
				lowest = i
			}
		}
		list = append(list[:lowest], list[lowest+1:]...)
	}
	return render()
}

func (a *Application) tuiLangPickerLines(state *tuiState, width int) []string {
	lang := tuiStateLang(state)
	p := a.p
	muted := p.muted()
	boxInner := minInt(64, maxInt(18, width-8))
	lines := []string{
		rowSpread(p.White+p.Bold+tuiT(lang, "lang_modal_title")+" (L)"+p.Reset, muted+"settings.json"+p.Reset, boxInner-2, p),
		p.Track + strings.Repeat("─", maxInt(1, boxInner-2)) + p.Reset,
	}
	activeIdx := tuiLangIndexFor(state.lang)
	for idx, info := range tuiLangOrder {
		selected := idx == state.langIndex
		sym := muted + "○" + p.Reset
		tag := muted + "[" + info.Code + "] · " + tuiT(lang, "lang_modal_ready") + p.Reset
		if idx == activeIdx {
			sym = p.Blue + "●" + p.Reset
			tag = p.Blue + p.Bold + "[" + info.Code + "] · " + tuiT(lang, "lang_modal_active") + p.Reset
		}
		name := info.Native
		if info.Subtitle != "" && info.Subtitle != info.Native {
			name = info.Native + " · " + info.Subtitle
		}
		mark := "  "
		if selected {
			mark = p.Blue + p.Bold + tuiSelectionBar + " " + p.Reset
		}
		nameStyled := p.secondary() + name + p.Reset
		if selected {
			nameStyled = p.White + p.Bold + name + p.Reset
		}
		row := rowSpread(mark+sym+" "+nameStyled, tag, boxInner-2, p)
		if selected && p.SelectBg != "" {
			row = p.SelectBg + strings.ReplaceAll(fitVisible(row, boxInner-2, p), p.Reset, p.Reset+p.SelectBg) + p.Reset
		}
		lines = append(lines, row)
	}
	lines = append(lines, p.Track+strings.Repeat("─", maxInt(1, boxInner-2))+p.Reset)
	lines = append(lines, muted+tuiT(lang, "lang_modal_footer")+p.Reset)
	return lines
}

func (a *Application) tuiHelpLines(width int) []string {
	sec := a.p.secondary()
	lines := []string{
		tuiWordmark(a.p) + a.p.Gray + "  v" + tuiText(stateVersion(a.Version)) + "  ·  by " + strings.TrimPrefix(tuiCredit, "credit: ") + "  ·  MIT" + a.p.Reset,
		a.p.Gray + "github.com/aklkbqx/agy-swap" + a.p.Reset,
		a.p.Gray + "Independent, not affiliated with Google." + a.p.Reset,
		"",
		a.p.White + a.p.Bold + "KEYBOARD GUIDE" + a.p.Reset,
		sec + "↑ ↓ / j k   Move through accounts" + a.p.Reset,
		sec + "1 – 9       Select an account by number" + a.p.Reset,
		sec + "Enter       Switch selected account" + a.p.Reset,
		sec + "/           Search by name or email" + a.p.Reset,
		sec + "Ctrl-K / :  Open action palette" + a.p.Reset,
		sec + "L           Switch display language (EN/TH/JA/KO/ZH)" + a.p.Reset,
		sec + "M           Toggle subtle motion (0fps idle)" + a.p.Reset,
		sec + "p h s o b   Profiles, history, settings, doctor, backup" + a.p.Reset,
		sec + "r / R       Smart sync (R force-refresh all)" + a.p.Reset,
		sec + "w           Open Google's verification page (VERIFY)" + a.p.Reset,
		sec + "n           Refresh, then pick the next account" + a.p.Reset,
		sec + "a           Add account        d  Delete account" + a.p.Reset,
		sec + "t           Toggle manual tier  l  Log out" + a.p.Reset,
		sec + "m           Move tokens into the vault" + a.p.Reset,
		sec + "e           Edit tags / selected item" + a.p.Reset,
		sec + "x i v c     In managers: export, import, verify, create/clear" + a.p.Reset,
		sec + "[ ] / + -   Resize the accounts split (drag, = resets)" + a.p.Reset,
		sec + "Mouse       Click, drag and scroll; hover shows what a click does" + a.p.Reset,
		sec + "u           Download and install the latest release" + a.p.Reset,
		sec + "b           Return to dashboard" + a.p.Reset,
		sec + "Esc / any   Close help" + a.p.Reset,
		"",
		a.p.White + a.p.Bold + "SUPPORT" + a.p.Reset,
		sec + "Sponsor     github.com/sponsors/aklkbqx" + a.p.Reset,
	}
	for i := range lines {
		lines[i] = truncateVisible(lines[i], maxInt(18, width-8), a.p)
	}
	return lines
}

// tuiOverlayOpening draws a dialog box over base. While it opens (open < 1)
// only its frame and the middle of its content show, centred where the whole
// box will sit, so it grows from its centre line.
// tuiOverlayBox is where a dialog of n content lines sits once open: its top
// border's frame line, its left border's column and its content width. Line
// k of the content is at frame line top+1+k, from column left+2.
func tuiOverlayBox(g tuiGeometry, n int) (top, left, contentWidth int) {
	contentWidth = minInt(64, maxInt(18, g.frameWidth-10))
	n = minInt(n, maxInt(1, g.frameHeight-4))
	top = maxInt(1, (g.frameHeight-(n+2))/2)
	left = maxInt(0, (g.frameWidth-(contentWidth+2))/2)
	return top, left, contentWidth
}

func (a *Application) tuiOverlayOpening(base, overlay []string, width, height int, open float64) []string {
	g := newTUIGeometry(width, height)
	base = fitFrameLines(base, g, a.p)
	if len(overlay) == 0 {
		return base
	}
	_, _, contentWidth := tuiOverlayBox(g, len(overlay))
	maxContent := maxInt(1, g.frameHeight-4)
	if len(overlay) > maxContent {
		overlay = append([]string(nil), overlay[:maxContent]...)
		overlay[len(overlay)-1] = a.p.Gray + "… the window is too short for every key" + a.p.Reset
	}
	dialog := make([]string, 0, len(overlay)+2)
	borderColor := firstString(a.p.Blue, a.p.BorderStrong)
	innerBg := a.p.PanelBg
	paintBoxLine := func(content string) string {
		if innerBg == "" {
			return content
		}
		content = strings.ReplaceAll(content, "\x1b[49m", innerBg)
		return innerBg + strings.ReplaceAll(content, a.p.Reset, a.p.Reset+innerBg)
	}
	dialog = append(dialog, innerBg+borderColor+"╭"+strings.Repeat("─", contentWidth)+"╮"+a.p.Reset)
	for _, line := range overlay {
		content := fitVisible(" "+line, contentWidth, a.p)
		dialog = append(dialog, innerBg+borderColor+"│"+a.p.Reset+paintBoxLine(content)+innerBg+borderColor+"│"+a.p.Reset)
	}
	dialog = append(dialog, innerBg+borderColor+"╰"+strings.Repeat("─", contentWidth)+"╯"+a.p.Reset)
	start := maxInt(1, (g.frameHeight-len(dialog))/2)
	if open < 1 && len(dialog) > 2 {
		inner := dialog[1 : len(dialog)-1]
		show := int(float64(len(inner))*open + 0.5)
		from := (len(inner) - show) / 2
		start += from
		dialog = append(append([]string{dialog[0]}, inner[from:from+show]...), dialog[len(dialog)-1])
	}
	for i, line := range dialog {
		row := start + i
		if row >= 0 && row < len(base) {
			// The backdrop carries on either side of the dialog.
			left := maxInt(0, (g.frameWidth-visibleWidth(line))/2)
			base[row] = overlayVisible(base[row], line, left, a.p)
		}
	}
	return fitFrameLines(base, g, a.p)
}

// tuiBackdrop redraws rows [0, end) in the backdrop colour, dropping their own
// colours, so the modal drawn over them is the only thing in full colour.
// Pure half-block seam rows (BarBg->BodyBg) become spaces instead of bright bars.
// Without colour there is nothing to dim and the rows are kept.
func (a *Application) tuiBackdrop(lines []string, end int, color string) []string {
	if a.p.Backdrop == "" {
		return lines
	}
	for i := 0; i < end && i < len(lines); i++ {
		plain := stripEscapes(lines[i])
		if isHalfBlockSeamLine(plain) {
			plain = strings.Repeat(" ", len([]rune(plain)))
		}
		lines[i] = color + plain + a.p.Reset
	}
	return lines
}

func isHalfBlockSeamLine(plain string) bool {
	if plain == "" {
		return false
	}
	for _, r := range plain {
		if r != '▀' && r != '▄' {
			return false
		}
	}
	return true
}

func oneOfMode(mode tuiMode, modes ...tuiMode) bool {
	for _, m := range modes {
		if mode == m {
			return true
		}
	}
	return false
}

// barRow is a full-bleed row drawn on the masthead surface (BarBg). Every
// reset inside it hands back to BarBg so inline accents stay grounded.
func (a *Application) barRow(content string, g tuiGeometry) string {
	pad := strings.Repeat(" ", maxInt(1, g.sidePad))
	inner := pad + fitVisible(content, g.contentWidth, a.p) + pad
	if a.p.BarBg == "" {
		return inner
	}
	return a.p.BarBg + strings.ReplaceAll(inner, a.p.Reset, a.p.Reset+a.p.BarBg) + a.p.Reset
}

// statRow is a full-bleed row drawn on the footer statusline surface (StatBg,
// falling back to BarBg when partial test palettes omit StatBg).
func (a *Application) statRow(content string, g tuiGeometry) string {
	pad := strings.Repeat(" ", maxInt(1, g.sidePad))
	inner := pad + fitVisible(content, g.contentWidth, a.p) + pad
	bg := firstString(a.p.StatBg, a.p.BarBg)
	if bg == "" {
		return inner
	}
	return bg + strings.ReplaceAll(inner, a.p.Reset, a.p.Reset+bg) + a.p.Reset
}

func tuiBgAsFg(bg string) string {
	switch {
	case strings.HasPrefix(bg, "\x1b[48;"):
		return "\x1b[38;" + bg[5:]
	case strings.HasPrefix(bg, "\x1b[4"):
		return "\x1b[3" + bg[3:]
	case strings.HasPrefix(bg, "\x1b[10"):
		return "\x1b[9" + bg[4:]
	}
	return ""
}

func (a *Application) bodyRow(content string, g tuiGeometry) string {
	row := frameRow(content, g, a.p)
	if a.p.BodyBg != "" {
		return paintBodyBg(row, a.p.Reset, a.p.BodyBg)
	}
	return row
}

// tuiHalfRowHeaderSpacer paints a seamless half-cell BarBg->BodyBg step below
// the masthead when terminal palette tokens are active, giving subtle air
// between the header underline and the top body strip.
func (a *Application) tuiHalfRowHeaderSpacer(g tuiGeometry) string {
	if a.color && a.p.BarBg != "" && a.p.BodyBg != "" {
		if fg := tuiBgAsFg(a.p.BarBg); fg != "" {
			return a.p.BodyBg + fg + strings.Repeat("▀", maxInt(1, g.frameWidth)) + a.p.Reset
		}
	}
	return a.bodyRow("", g)
}

// tuiRuleRow draws a hairline rule inside the geometry content span.
func (a *Application) tuiRuleRow(g tuiGeometry, fg string) string {
	if fg == "" {
		fg = a.p.Track
	}
	return a.bodyRow(fg+strings.Repeat("─", g.contentWidth)+a.p.Reset, g)
}

func frameRow(content string, g tuiGeometry, p palette) string {
	pad := strings.Repeat(" ", maxInt(1, g.sidePad))
	return pad + fitVisible(content, g.contentWidth, p) + pad
}

func panelRowWithDivider(left, right string, g tuiGeometry, p palette, dividerColor string) string {
	if dividerColor == "" {
		dividerColor = p.Track
	}
	// The one line left on screen: a quiet divider between list and gauges.
	return "  " + fitVisible(left, g.leftWidth, p) + "  " + dividerColor + "│" + p.Reset + "  " + fitVisible(right, g.rightWidth, p) + "  "
}

func fitBodyLines(lines []string, g tuiGeometry, p palette) []string {
	result := make([]string, 0, g.bodyRows)
	for _, line := range lines {
		if len(result) >= g.bodyRows {
			break
		}
		result = append(result, fitVisible(line, g.frameWidth, p))
	}
	for len(result) < g.bodyRows {
		result = append(result, frameRow("", g, p))
	}
	return result
}

func fitFrameLines(lines []string, g tuiGeometry, p palette) []string {
	result := make([]string, 0, g.frameHeight)
	for _, line := range lines {
		if len(result) >= g.frameHeight {
			break
		}
		result = append(result, fitVisible(line, g.frameWidth, p))
	}
	for len(result) < g.frameHeight {
		result = append(result, frameRow("", g, p))
	}
	return result
}

func fitVisible(value string, width int, p palette) string {
	width = maxInt(0, width)
	if width == 0 {
		return ""
	}
	valueWidth := visibleWidth(value)
	if valueWidth > width {
		value = truncateVisible(value, width, p)
		valueWidth = visibleWidth(value)
	}
	if valueWidth < width {
		return value + strings.Repeat(" ", width-valueWidth)
	}
	return value
}

// overlayVisible draws overlay over base from visible column left. The base
// columns on both sides stay in place, so a toast or dialog never erases the
// frame border beside it.
func overlayVisible(base, overlay string, left int, p palette) string {
	width := visibleWidth(base)
	left = maxInt(0, left)
	if left >= width {
		return base
	}
	overlay = fitVisible(overlay, minInt(visibleWidth(overlay), width-left), p)
	right := left + visibleWidth(overlay)
	return visibleSpan(base, 0, left) + p.Reset + overlay + p.Reset + visibleSpan(base, right, width)
}

// visibleSpan returns columns [from, to) of s. Every escape sequence is kept,
// so the span starts and ends with the colors of the original row. A wide rune
// cut by either edge becomes spaces to preserve the column count, and zero-width
// combining marks stay attached only to base glyphs rendered inside [from, to).
func visibleSpan(s string, from, to int) string {
	var b strings.Builder
	col := 0
	lastIncluded := false
	for len(s) > 0 {
		if s[0] == '\x1b' {
			if size := ansiPrefixLen(s); size > 0 {
				b.WriteString(s[:size])
				s = s[size:]
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s)
		runeWidth := terminalRuneWidth(r)
		if runeWidth == 0 {
			if lastIncluded {
				b.WriteString(s[:size])
			}
			s = s[size:]
			continue
		}
		switch {
		case col >= from && col+runeWidth <= to:
			b.WriteString(s[:size])
			lastIncluded = true
		case col < to && col+runeWidth > from:
			b.WriteString(strings.Repeat(" ", minInt(col+runeWidth, to)-maxInt(col, from)))
			lastIncluded = false
		default:
			lastIncluded = false
		}
		col += runeWidth
		s = s[size:]
	}
	return b.String()
}

func stateVersion(version string) string {
	return strings.TrimPrefix(version, "v")
}

func ioWriteString(writer interface{ Write([]byte) (int, error) }, value string) (int, error) {
	if writer == nil {
		return 0, nil
	}
	return writer.Write([]byte(value))
}

func termGetSize(file *os.File) (int, int, error) {
	return term.GetSize(int(file.Fd()))
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// tuiFooterHits records the key hints on the footer's middle line, each
// pressing its key when clicked, and lights the one under the pointer.
func (a *Application) tuiFooterHits(state *tuiState, lines []string, line int) {
	if line < 0 || line >= len(lines) {
		return
	}
	for _, chip := range a.tuiChips(lines[line]) {
		key := chipKey(chip.label)
		if key == "" {
			continue
		}
		state.addHit(tuiHit{kind: hitChip, key: key, top: line, bottom: line + 1, left: chip.start, right: chip.end})
		if state.hovering(hitChip, key) && a.p.Backdrop != "" {
			lit := tuiAsBackground(a.p.Backdrop)
			lines[line] = tintColumns(lines[line], func(col int) string {
				if col >= chip.start && col < chip.end {
					return lit
				}
				return ""
			})
		}
	}
}

// tuiDialogHits records the open dialog's buttons. Each is as wide as its
// label and four columns, two apart, on the second-last content line.
func (a *Application) tuiDialogHits(state *tuiState, g tuiGeometry, n int) {
	d := state.dialog
	if d == nil || len(d.Buttons) == 0 || n < 2 || n-2 >= g.frameHeight-4 {
		return
	}
	top, left, _ := tuiOverlayBox(g, n)
	line := top + 1 + n - 2
	col := left + 2
	for i, button := range d.Buttons {
		width := len(button.Label) + 4
		state.addHit(tuiHit{kind: hitButton, key: button.Label, index: i, top: line, bottom: line + 1, left: col, right: col + width})
		col += width + 2
	}
}
