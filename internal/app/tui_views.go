package app

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// tuiAction is intentionally data-only. The event loop owns the side effects,
// which keeps the palette renderable in tests and makes every action share the
// same dispatcher as keyboard shortcuts.
type tuiAction struct {
	ID          string
	Label       string
	Description string
	Shortcut    string
	Section     string
	Enabled     bool
}

func tuiActions(state *tuiState) []tuiAction {
	hasAccounts := state != nil && state.accounts != nil && state.accounts.Len() > 0
	needsVerification := false
	if hasAccounts {
		if _, account, ok := state.selectedAccount(); ok {
			_, needsVerification = accountEligibility(account)
		}
	}
	return []tuiAction{
		{ID: "dashboard", Label: "Dashboard", Description: "Return to the account dashboard", Shortcut: "g", Section: "Navigate", Enabled: true},
		{ID: "profiles", Label: "Profiles", Description: "Create and manage named account profiles", Shortcut: "p", Section: "Navigate", Enabled: true},
		{ID: "history", Label: "History", Description: "Review account switches and quota events", Shortcut: "h", Section: "Navigate", Enabled: true},
		{ID: "settings", Label: "Settings", Description: "Edit policy, notifications, and retention", Shortcut: "s", Section: "Navigate", Enabled: true},
		{ID: "doctor", Label: "Run health check", Description: "Check storage, vault, session, and platform", Shortcut: "o", Section: "Tools", Enabled: true},
		{ID: "backup", Label: "Backup & restore", Description: "Export, import, or verify account data", Shortcut: "b", Section: "Tools", Enabled: true},
		{ID: "language", Label: "Display language (EN/TH/JA/KO/ZH)", Description: "Switch live console interface language", Shortcut: "L", Section: "Interface", Enabled: true},
		{ID: "toggle-motion", Label: "Toggle subtle motion [0fps idle]", Description: "Switch subtle 160ms motion on or off", Shortcut: "M", Section: "Interface", Enabled: true},
		{ID: "recommend", Label: "Recommend best account", Description: "Score accounts using policy, tags, and cooldowns", Shortcut: "", Section: "Tools", Enabled: hasAccounts},
		{ID: "forecast", Label: "Forecast quota", Description: "Show remaining capacity and confidence", Shortcut: "", Section: "Tools", Enabled: hasAccounts},
		{ID: "watch-once", Label: "Run notification check", Description: "Check thresholds once and notify when configured", Shortcut: "", Section: "Tools", Enabled: hasAccounts},
		{ID: "metrics", Label: "Export metrics", Description: "Print a Prometheus-compatible snapshot", Shortcut: "", Section: "Tools", Enabled: true},
		{ID: "run-now", Label: "Run AGY now", Description: "Launch the configured Antigravity CLI immediately", Shortcut: "", Section: "Tools", Enabled: true},
		{ID: "statusline-install", Label: "Install statusline HUD", Description: "Configure fail-open statusLine hook and native click-switch handler", Shortcut: "", Section: "Integrations", Enabled: true},
		{ID: "statusline-studio", Label: "Open statusline Studio", Description: "Customize statusline themes, layout, and click-to-switch controls", Shortcut: "", Section: "Integrations", Enabled: true},
		{ID: "completion", Label: "Print shell completion", Description: "Generate bash completion for setup", Shortcut: "", Section: "Integrations", Enabled: true},
		{ID: "add-account", Label: "Add account", Description: "Sign in and save another account", Shortcut: "a", Section: "Accounts", Enabled: true},
		{ID: "switch-account", Label: "Switch selected account", Description: "Make the selected account active", Shortcut: "enter", Section: "Accounts", Enabled: hasAccounts},
		{ID: "next-account", Label: "Choose next available", Description: "Pick the next healthy account", Shortcut: "n", Section: "Accounts", Enabled: hasAccounts},
		{ID: "verify", Label: "Open verification page", Description: "Open Google's page for an account that needs verification", Shortcut: "w", Section: "Accounts", Enabled: needsVerification},
		{ID: "refresh", Label: "Smart sync quota", Description: "Reuse fresh cache (<15s) and fetch stale/reset accounts", Shortcut: "r", Section: "Accounts", Enabled: hasAccounts},
		{ID: "force-refresh", Label: "Force refresh all", Description: "Bypass cache and re-fetch every account now", Shortcut: "R", Section: "Accounts", Enabled: hasAccounts},
		{ID: "edit-tags", Label: "Edit account tags", Description: "Add searchable labels to the selected account", Shortcut: "e", Section: "Accounts", Enabled: hasAccounts},
		{ID: "toggle-tier", Label: "Toggle tier / paid status", Description: "Override paid/non-paid status (or manual tier before sync)", Shortcut: "t", Section: "Accounts", Enabled: hasAccounts},
		{ID: "migrate-vault", Label: "Move tokens into the vault", Description: "Move legacy tokens from accounts.json into the vault", Shortcut: "m", Section: "Security", Enabled: hasAccounts},
		{ID: "profile-create", Label: "Create profile", Description: "Save a named account preset", Shortcut: "c", Section: "Profiles", Enabled: hasAccounts},
		{ID: "profile-edit", Label: "Edit selected profile", Description: "Change the selected profile", Shortcut: "e", Section: "Profiles", Enabled: state != nil && state.view == tuiViewProfiles && len(state.profileNames) > 0},
		{ID: "profile-remove", Label: "Remove selected profile", Description: "Delete the selected profile", Shortcut: "d", Section: "Profiles", Enabled: state != nil && state.view == tuiViewProfiles && len(state.profileNames) > 0},
		{ID: "history-clear", Label: "Clear history", Description: "Remove local action history", Shortcut: "c", Section: "History", Enabled: state != nil && state.view == tuiViewHistory && len(state.history) > 0},
		{ID: "history-export", Label: "Export history", Description: "Write local history as JSON", Shortcut: "x", Section: "History", Enabled: state != nil && state.view == tuiViewHistory && len(state.history) > 0},
		{ID: "settings-edit", Label: "Edit settings", Description: "Change policy and notification defaults", Shortcut: "e", Section: "Settings", Enabled: state != nil && state.view == tuiViewSettings},
		{ID: "settings-reset", Label: "Reset settings", Description: "Restore safe default policy and retention", Shortcut: "", Section: "Settings", Enabled: state != nil && state.view == tuiViewSettings},
		{ID: "alias-create", Label: "Create alias", Description: "Name an account or profile", Shortcut: "a", Section: "Settings", Enabled: state != nil && state.view == tuiViewSettings},
		{ID: "binding-create", Label: "Create project binding", Description: "Bind a folder to a profile", Shortcut: "f", Section: "Settings", Enabled: state != nil && state.view == tuiViewSettings},
		{ID: "target-create", Label: "Register target", Description: "Add a compatible CLI target", Shortcut: "t", Section: "Settings", Enabled: state != nil && state.view == tuiViewSettings},
		{ID: "backup-export", Label: "Export backup", Description: "Write metadata-only or encrypted backup", Shortcut: "x", Section: "Backup", Enabled: state != nil && state.view == tuiViewBackup},
		{ID: "backup-export-encrypted", Label: "Encrypt export", Description: "Export encrypted backup with secrets", Shortcut: "e", Section: "Backup", Enabled: state != nil && state.view == tuiViewBackup},
		{ID: "backup-import", Label: "Import backup", Description: "Restore accounts and settings", Shortcut: "i", Section: "Backup", Enabled: state != nil && state.view == tuiViewBackup},
		{ID: "backup-verify", Label: "Verify backup", Description: "Check a backup file without importing", Shortcut: "v", Section: "Backup", Enabled: state != nil && state.view == tuiViewBackup},
		{ID: "split-widen", Label: "Widen accounts pane", Description: "Increase left accounts pane width", Shortcut: "]", Section: "Layout", Enabled: true},
		{ID: "split-narrow", Label: "Narrow accounts pane", Description: "Decrease left accounts pane width", Shortcut: "[", Section: "Layout", Enabled: true},
		{ID: "split-reset", Label: "Reset pane split", Description: "Reset layout split to default width", Shortcut: "=", Section: "Layout", Enabled: true},
		{ID: "update-check", Label: "Check for update", Description: "See whether a matching release asset is available", Shortcut: "", Section: "System", Enabled: true},
		{ID: "update", Label: "Install latest update", Description: "Download, verify, and install the latest release", Shortcut: "u", Section: "System", Enabled: true},
		{ID: "install-agy", Label: "Install Antigravity CLI", Description: "Download, verify, and install the official agy CLI", Shortcut: "", Section: "System", Enabled: true},
		{ID: "donate", Label: "Sponsor & donate", Description: "Open GitHub Sponsors in your browser", Shortcut: "", Section: "System", Enabled: true},
		{ID: "quit", Label: "Quit", Description: "Close the interactive console", Shortcut: "q", Section: "System", Enabled: true},
	}
}

func (s *tuiState) paletteActions() []tuiAction {
	if s == nil {
		return nil
	}
	query := strings.ToLower(strings.TrimSpace(s.paletteQuery))
	result := make([]tuiAction, 0)
	for _, action := range tuiActions(s) {
		if query != "" {
			text := strings.ToLower(action.Label + " " + action.Description + " " + action.Section)
			if !strings.Contains(text, query) {
				continue
			}
		}
		result = append(result, action)
	}
	switch {
	case len(result) == 0:
		s.paletteIndex = 0
	case s.paletteIndex >= len(result):
		s.paletteIndex = len(result) - 1
	case s.paletteIndex < 0:
		s.paletteIndex = 0
	}
	return result
}

func (s *tuiState) beginPalette() {
	s.paletteQuery = ""
	s.paletteIndex = 0
	s.mode = tuiPalette
	s.modalOpenedAt = time.Now()
}

func (s *tuiState) movePalette(delta int) {
	items := s.paletteActions()
	if len(items) == 0 {
		return
	}
	index := (s.paletteIndex + delta) % len(items)
	if index < 0 {
		index += len(items)
	}
	// Do not make disabled actions dead ends when a user searches for one.
	for i := 0; i < len(items); i++ {
		candidate := items[index]
		if candidate.Enabled {
			s.paletteIndex = index
			return
		}
		index = (index + map[bool]int{true: 1, false: -1}[delta >= 0]) % len(items)
		if index < 0 {
			index += len(items)
		}
	}
}

func (s *tuiState) selectedPaletteAction() (tuiAction, bool) {
	items := s.paletteActions()
	if len(items) == 0 || s.paletteIndex < 0 || s.paletteIndex >= len(items) {
		return tuiAction{}, false
	}
	item := items[s.paletteIndex]
	return item, item.Enabled
}

func formField(form *tuiFormState, key string) string {
	if form == nil {
		return ""
	}
	for _, field := range form.Fields {
		if field.Key == key {
			return field.Value
		}
	}
	return ""
}

func formBool(form *tuiFormState, key string) bool {
	value := strings.ToLower(strings.TrimSpace(formField(form, key)))
	return value == "on" || value == "true" || value == "yes" || value == "1"
}

func (s *tuiState) formKey(key string) (submit, cancel bool) {
	if s.form == nil {
		return false, true
	}
	form := s.form
	if len(form.Fields) == 0 {
		return key == "enter", key == "esc"
	}
	if key == "esc" {
		return false, true
	}
	if key == "up" || key == "shift-tab" {
		form.Index = (form.Index - 1 + len(form.Fields)) % len(form.Fields)
		return false, false
	}
	if key == "down" || key == "tab" {
		form.Index = (form.Index + 1) % len(form.Fields)
		return false, false
	}
	field := &form.Fields[form.Index]
	if key == "left" || key == "right" {
		if len(field.Options) > 0 {
			index := 0
			for i, option := range field.Options {
				if option == field.Value {
					index = i
					break
				}
			}
			delta := 1
			if key == "left" {
				delta = -1
			}
			index = (index + delta + len(field.Options)) % len(field.Options)
			field.Value = field.Options[index]
		}
		return false, false
	}
	if key == "enter" {
		if form.Index < len(form.Fields)-1 {
			form.Index++
			return false, false
		}
		return true, false
	}
	if key == "ctrl-s" {
		return true, false
	}
	if key == "backspace" {
		if len(field.Value) > 0 {
			field.Value = removeLastRune(field.Value)
		}
		return false, false
	}
	if key == "ctrl-u" {
		field.Value = ""
		return false, false
	}
	if key == "ctrl-w" {
		field.Value = strings.TrimRight(field.Value, " \t")
		if index := strings.LastIndexAny(field.Value, " \t"); index >= 0 {
			field.Value = field.Value[:index]
		} else {
			field.Value = ""
		}
		return false, false
	}
	if printableKey(key) && len(field.Options) == 0 {
		field.Value += key
	}
	return false, false
}

func (a *Application) tuiPaletteLines(state *tuiState, width int) []string {
	return a.tuiPaletteContent(state, width, 0)
}

func (a *Application) tuiPaletteContent(state *tuiState, width, maxRows int) []string {
	lang := tuiStateLang(state)
	p := a.p
	muted := p.muted()
	accent := firstString(p.Blue, p.Cyan)
	items := state.paletteActions()
	boxInner := minInt(64, maxInt(18, width-8))
	rowW := maxInt(16, boxInner-2)

	titleRow := rowSpread(p.White+p.Bold+tuiT(lang, "palette_title")+p.Reset, muted+fmt.Sprintf("%d actions · ^K", len(tuiActions(state)))+p.Reset, rowW, p)
	queryPart := p.White + tuiText(state.paletteQuery) + accent + "▌" + p.Reset
	if state.paletteQuery == "" {
		queryPart = muted + tuiT(lang, "palette_placeholder") + accent + "▌" + p.Reset
	}
	wellLine := fitVisible(" "+accent+p.Bold+": _"+p.Reset+" "+queryPart, rowW, p)
	if p.WellBg != "" {
		wellLine = p.WellBg + strings.ReplaceAll(wellLine, p.Reset, p.Reset+p.WellBg) + p.Reset
	}
	baseLines := []string{titleRow, "", wellLine, ""}
	if len(items) == 0 {
		state.paletteRows = []int{-1, -1, -1, -1}
		return append(baseLines, muted+"No matching actions"+p.Reset)
	}

	buildForCount := func(visibleCount int) ([]string, []int) {
		lines := append([]string(nil), baseLines...)
		paletteRows := []int{-1, -1, -1, -1}
		start := maxInt(0, state.paletteIndex-maxInt(0, visibleCount/2-1))
		end := minInt(len(items), start+visibleCount)
		if end-start < visibleCount {
			start = maxInt(0, end-visibleCount)
		}
		if state.paletteIndex < start {
			start = state.paletteIndex
			end = minInt(len(items), start+visibleCount)
		} else if state.paletteIndex >= end {
			end = state.paletteIndex + 1
			start = maxInt(0, end-visibleCount)
		}
		lastSection := ""
		for index := start; index < end; index++ {
			item := items[index]
			if item.Section != lastSection {
				lines = append(lines, p.Gray+p.Bold+strings.ToUpper(tuiText(item.Section))+p.Reset)
				paletteRows = append(paletteRows, -1)
				lastSection = item.Section
			}
			sel := index == state.paletteIndex
			marker := "  "
			if sel {
				marker = accent + p.Bold + tuiSelectionBar + " " + p.Reset
			}
			color := p.White
			if !sel {
				color = p.secondary()
			}
			if !item.Enabled {
				color = muted
			}
			shortcut := ""
			if item.Shortcut != "" {
				scColor := muted
				if sel || item.Shortcut == "L" {
					scColor = accent + p.Bold
				}
				shortcut = scColor + "[" + item.Shortcut + "]" + p.Reset
			}
			mainLine := rowSpread(marker+color+tuiText(item.Label)+p.Reset, shortcut, rowW, p)
			descLine := fitVisible("   "+muted+tuiText(item.Description)+p.Reset, rowW, p)
			if sel && p.SelectBg != "" {
				mainLine = p.SelectBg + strings.ReplaceAll(mainLine, p.Reset, p.Reset+p.SelectBg) + p.Reset
				descLine = p.SelectBg + strings.ReplaceAll(descLine, p.Reset, p.Reset+p.SelectBg) + p.Reset
			}
			lines = append(lines, mainLine, descLine)
			if item.Enabled {
				paletteRows = append(paletteRows, index, index)
			} else {
				paletteRows = append(paletteRows, -1, -1)
			}
		}
		lines = append(lines, "", muted+tuiT(lang, "palette_footer")+p.Reset)
		return lines, paletteRows
	}

	visibleCount := minInt(8, len(items))
	lines, paletteRows := buildForCount(visibleCount)
	if maxRows > 0 {
		for visibleCount > 1 && len(lines) > maxRows {
			visibleCount--
			lines, paletteRows = buildForCount(visibleCount)
		}
	}
	state.paletteRows = paletteRows
	for i := range lines {
		lines[i] = fitVisible(lines[i], rowW, p)
	}
	return lines
}

type tuiActionPillSpec struct {
	key    string
	index  int
	label  string
	active bool
}

func (a *Application) tuiActionPill(state *tuiState, spec tuiActionPillSpec) string {
	p := a.p
	text := " " + tuiText(spec.label) + " "
	hovered := state != nil && state.hoveringIndex(hitAction, spec.key, spec.index)
	switch {
	case spec.active:
		bg := firstString(p.SelectBg, p.WellBg)
		return bg + firstString(p.Blue, p.White) + p.Bold + text + p.Reset
	case hovered:
		bg := firstString(p.WellBg, tuiAsBackground(p.Backdrop))
		return bg + p.White + p.Bold + text + p.Reset
	default:
		bg := firstString(p.KeyBg, p.WellBg)
		return bg + p.secondary() + text + p.Reset
	}
}

func (a *Application) tuiActionBarRow(state *tuiState, localRow, width int, specs []tuiActionPillSpec) (string, []tuiHit) {
	if len(specs) == 0 || width <= 0 {
		return "", nil
	}
	var b strings.Builder
	var hits []tuiHit
	col := 0
	for _, spec := range specs {
		pill := a.tuiActionPill(state, spec)
		pw := visibleWidth(pill)
		gap := 0
		if col > 0 {
			gap = 1
		}
		if col+gap+pw > width {
			if col == 0 {
				pill = truncateVisible(pill, width, a.p)
				pw = visibleWidth(pill)
			} else {
				break
			}
		}
		if gap > 0 {
			b.WriteByte(' ')
			col += gap
		}
		b.WriteString(pill)
		hits = append(hits, tuiHit{
			kind:   hitAction,
			key:    spec.key,
			index:  spec.index,
			top:    localRow,
			bottom: localRow + 1,
			left:   col,
			right:  col + pw,
		})
		col += pw
	}
	return b.String(), hits
}

func (a *Application) tuiFormLines(state *tuiState, width int) []string {
	lines, _ := a.tuiFormContent(state, width, 64)
	return lines
}

func (a *Application) tuiFormContent(state *tuiState, width, maxRows int) ([]string, []tuiHit) {
	form := state.form
	sec := a.p.secondary()
	muted := a.p.muted()
	boxInner := minInt(64, maxInt(18, width-8))
	rowW := maxInt(16, boxInner-2)
	if form == nil {
		return []string{a.p.White + a.p.Bold + "FORM" + a.p.Reset, "", sec + "No form is active." + a.p.Reset}, nil
	}
	lines := []string{a.p.White + a.p.Bold + tuiText(form.Title) + a.p.Reset}
	if form.Description != "" {
		lines = append(lines, a.p.Gray+tuiText(form.Description)+a.p.Reset)
	}
	lines = append(lines, "")

	headerRows := len(lines)
	footerReserve := 4 // blank + buttons + hint + optional help
	if form.Index >= 0 && form.Index < len(form.Fields) && form.Fields[form.Index].Help != "" {
		footerReserve++
	}
	fieldBudget := maxInt(1, maxRows-headerRows-footerReserve)
	if len(form.Fields) > fieldBudget {
		fieldBudget = maxInt(1, fieldBudget-2)
	}
	start, end := 0, len(form.Fields)
	if len(form.Fields) > fieldBudget {
		start = maxInt(0, form.Index-fieldBudget/2)
		end = minInt(len(form.Fields), start+fieldBudget)
		if end-start < fieldBudget {
			start = maxInt(0, end-fieldBudget)
		}
	}
	if start > 0 {
		lines = append(lines, muted+fmt.Sprintf("  ↑ %d more fields above", start)+a.p.Reset)
	}
	var hits []tuiHit
	for index := start; index < end; index++ {
		field := form.Fields[index]
		sel := index == form.Index
		hov := state != nil && state.hoveringIndex(hitAction, "form-field", index)
		marker := "  "
		if sel {
			marker = firstString(a.p.Blue, a.p.Orange) + a.p.Bold + tuiSelectionBar + " " + a.p.Reset
		}
		value := field.Value
		if field.Secret && value != "" {
			value = strings.Repeat("•", maxInt(6, len([]rune(value))))
		}
		if value == "" {
			value = a.p.DarkGray + "(type a value)" + a.p.Reset
		} else {
			value = sec + value + a.p.Reset
		}
		if len(field.Options) > 0 && sel {
			value += " " + muted + "◂▸" + a.p.Reset
		}
		row := len(lines)
		valW := maxInt(8, rowW-2-visibleWidth(tuiText(field.Label))-2)
		line := marker + firstString(a.p.Blue, a.p.Cyan) + tuiText(field.Label) + a.p.Reset + "  " + fitVisible(value, valW, a.p)
		if sel && a.p.SelectBg != "" {
			line = a.p.SelectBg + strings.ReplaceAll(fitVisible(line, rowW, a.p), a.p.Reset, a.p.Reset+a.p.SelectBg) + a.p.Reset
		} else if hov && a.p.WellBg != "" {
			line = a.p.WellBg + strings.ReplaceAll(fitVisible(line, rowW, a.p), a.p.Reset, a.p.Reset+a.p.WellBg) + a.p.Reset
		}
		lines = append(lines, line)
		hits = append(hits, tuiHit{kind: hitAction, key: "form-field", index: index, top: row, bottom: row + 1, left: 0, right: rowW})
		if sel && field.Help != "" {
			lines = append(lines, "   "+a.p.Gray+tuiText(field.Help)+a.p.Reset)
		}
	}
	if end < len(form.Fields) {
		lines = append(lines, muted+fmt.Sprintf("  ↓ %d more fields below", len(form.Fields)-end)+a.p.Reset)
	}
	lines = append(lines, "")
	btnRow := len(lines)
	btnLine, btnHits := a.tuiActionBarRow(state, btnRow, rowW, []tuiActionPillSpec{
		{key: "form-submit", index: 0, label: "Save [Enter]", active: true},
		{key: "form-cancel", index: 1, label: "Cancel [Esc]"},
	})
	lines = append(lines, btnLine)
	hits = append(hits, btnHits...)
	lines = append(lines, a.p.Gray+"↑↓ Field  ←→ Choose  ^S Save  Esc Cancel"+a.p.Reset)
	for i := range lines {
		lines[i] = truncateVisible(lines[i], rowW, a.p)
	}
	return lines, hits
}

func (a *Application) tuiViewBody(state *tuiState, width, height int) []string {
	g := newTUIGeometry(width, height+8)
	g.bodyRows = maxInt(1, height)
	// Top air comes from the shared masthead spacer; reserve one row below content.
	rows, headerLen, localHits := a.tuiViewRowsWithHits(state, g.contentWidth, maxInt(1, g.bodyRows-1))
	if len(rows) > g.bodyRows-1 {
		rows = rows[:maxInt(0, g.bodyRows-1)]
	}
	visibleContentRows := maxInt(0, len(rows)-headerLen)
	for _, h := range localHits {
		if h.bottom <= 0 || h.top >= visibleContentRows {
			continue
		}
		h.top = maxInt(0, h.top) + state.bodyTop + headerLen
		h.bottom = minInt(visibleContentRows, h.bottom) + state.bodyTop + headerLen
		h.left += g.sidePad
		h.right += g.sidePad
		state.addHit(h)
	}
	framed := make([]string, 0, len(rows))
	for _, row := range rows {
		framed = append(framed, frameRow(row, g, a.p))
	}
	return fitBodyLines(framed, g, a.p)
}

func (a *Application) tuiViewRowsWithHits(state *tuiState, width, height int) ([]string, int, []tuiHit) {
	lang := tuiStateLang(state)
	title, subtitle := tuiViewTitleFor(lang, state.view), tuiViewSubtitleFor(lang, state.view)
	rows := []string{a.tuiSectionTitle(title)}
	if subtitle != "" {
		rows = append(rows, a.p.Gray+tuiText(subtitle)+a.p.Reset)
	}
	rows = append(rows, "")
	headerLen := len(rows)
	remaining := maxInt(1, height-headerLen)
	var content []string
	var hits []tuiHit
	switch state.view {
	case tuiViewProfiles:
		content, hits = a.tuiProfileViewContent(state, width, remaining)
	case tuiViewHistory:
		content, hits = a.tuiHistoryViewContent(state, width, remaining)
	case tuiViewSettings:
		content, hits = a.tuiSettingsViewContent(state, width, remaining)
	case tuiViewDoctor:
		content, hits = a.tuiDoctorViewContent(state, width, remaining)
	case tuiViewBackup:
		content, hits = a.tuiBackupViewContent(state, width, remaining)
	}
	return append(rows, content...), headerLen, hits
}

func tuiViewTitleFor(lang string, view tuiView) string {
	switch view {
	case tuiViewProfiles:
		return tuiT(lang, "view_profiles_title")
	case tuiViewHistory:
		return tuiT(lang, "view_history_title")
	case tuiViewSettings:
		return tuiT(lang, "view_settings_title")
	case tuiViewDoctor:
		return tuiT(lang, "view_doctor_title")
	case tuiViewBackup:
		return tuiT(lang, "view_backup_title")
	default:
		return tuiT(lang, "view_dashboard_title")
	}
}

func tuiViewTitle(view tuiView) string {
	return tuiViewTitleFor("en", view)
}

func tuiViewSubtitleFor(lang string, view tuiView) string {
	switch view {
	case tuiViewProfiles:
		return tuiT(lang, "view_profiles_sub")
	case tuiViewHistory:
		return tuiT(lang, "view_history_sub")
	case tuiViewSettings:
		return tuiT(lang, "view_settings_sub")
	case tuiViewDoctor:
		return tuiT(lang, "view_doctor_sub")
	case tuiViewBackup:
		return tuiT(lang, "view_backup_sub")
	default:
		return ""
	}
}

func (a *Application) tuiProfileViewRows(state *tuiState, width, height int) []string {
	rows, _ := a.tuiProfileViewContent(state, width, height)
	return rows
}

func (a *Application) tuiProfileViewContent(state *tuiState, width, height int) ([]string, []tuiHit) {
	lang := tuiStateLang(state)
	sec := a.p.secondary()
	muted := a.p.muted()
	if len(state.profileNames) == 0 {
		if state == nil || state.accounts == nil || state.accounts.Len() == 0 {
			return []string{muted + "No profiles yet." + a.p.Reset, "", sec + tuiT(lang, "view_profiles_empty_no_accounts") + a.p.Reset}, nil
		}
		bar, barHits := a.tuiActionBarRow(state, 4, width, []tuiActionPillSpec{
			{key: "key:c", index: 0, label: "c New Profile", active: true},
		})
		return []string{muted + "No profiles yet." + a.p.Reset, "", sec + "Press c to create a profile for the selected account." + a.p.Reset, "", bar}, barHits
	}
	actionReserve := 0
	if height >= 4 {
		actionReserve = 2
	}
	availH := maxInt(1, height-actionReserve)
	showSelected := state.profileIndex >= 0 && state.profileIndex < len(state.profileNames) && availH >= 6
	listBudget := availH
	if showSelected {
		listBudget = maxInt(1, availH-4)
	}
	hasBar := len(state.profileNames) > listBudget && width > 12
	itemW := width
	if hasBar {
		itemW = width - 2
	}
	allRows := make([]string, 0, len(state.profileNames))
	for index, name := range state.profileNames {
		profile := state.settings.Profiles[name]
		sel := index == state.profileIndex
		hov := state.hoveringIndex(hitAction, "profile-select", index)
		marker := "  "
		if sel {
			marker = firstString(a.p.Blue, a.p.Orange) + a.p.Bold + tuiSelectionBar + " " + a.p.Reset
		}
		family := profile.Family
		if family == "" {
			family = "any model family"
		}
		line := fitVisible(marker+a.p.White+a.p.Bold+tuiText(name)+a.p.Reset+"  "+muted+tuiText(profile.Account)+" · "+tuiText(family)+a.p.Reset, itemW, a.p)
		if sel && a.p.SelectBg != "" {
			line = a.p.SelectBg + strings.ReplaceAll(line, a.p.Reset, a.p.Reset+a.p.SelectBg) + a.p.Reset
		} else if hov && a.p.WellBg != "" {
			line = a.p.WellBg + strings.ReplaceAll(line, a.p.Reset, a.p.Reset+a.p.WellBg) + a.p.Reset
		}
		allRows = append(allRows, line)
	}
	offset := state.scrollTo("profiles", strconv.Itoa(state.profileIndex), state.profileIndex, state.profileIndex+1, len(allRows), listBudget, true)
	var rows []string
	if hasBar {
		rows = a.tuiScrollWindow(allRows, offset, listBudget, width)
	} else {
		end := minInt(len(allRows), offset+listBudget)
		rows = append(rows, allRows[offset:end]...)
	}
	var hits []tuiHit
	shown := len(rows)
	hits = append(hits, tuiHit{kind: hitScroll, key: "profiles", top: 0, bottom: shown, left: 0, right: width})
	if hasBar {
		hits = append(hits, tuiHit{kind: hitScrollbar, key: "profiles", top: 0, bottom: shown, left: width - 1, right: width})
	}
	for r := 0; r < shown; r++ {
		hits = append(hits, tuiHit{kind: hitAction, key: "profile-select", index: offset + r, top: r, bottom: r + 1, left: 0, right: itemW})
	}
	if showSelected {
		name := state.profileNames[state.profileIndex]
		profile := state.settings.Profiles[name]
		rows = append(rows, "", firstString(a.p.Blue, a.p.Cyan)+"Selected profile"+a.p.Reset, sec+"  account: "+tuiText(profile.Account)+a.p.Reset, sec+"  policy: "+tuiText(firstString(profile.Policy, state.settings.Policy.Name))+a.p.Reset)
	}
	if actionReserve > 0 {
		rows = append(rows, "")
		bar, barHits := a.tuiActionBarRow(state, len(rows), width, []tuiActionPillSpec{
			{key: "key:c", index: 0, label: "c New"},
			{key: "key:e", index: 1, label: "e Edit", active: true},
			{key: "key:d", index: 2, label: "d Remove"},
		})
		rows = append(rows, bar)
		hits = append(hits, barHits...)
	}
	return rows, hits
}

func (a *Application) tuiHistoryViewRows(state *tuiState, width, height int) []string {
	rows, _ := a.tuiHistoryViewContent(state, width, height)
	return rows
}

func (a *Application) tuiHistoryViewContent(state *tuiState, width, height int) ([]string, []tuiHit) {
	sec := a.p.secondary()
	muted := a.p.muted()
	if len(state.history) == 0 {
		return []string{muted + "No local history yet." + a.p.Reset, "", sec + "History is written as actions happen." + a.p.Reset}, nil
	}
	actionReserve := 0
	if height >= 4 {
		actionReserve = 2
	}
	listBudget := maxInt(1, height-actionReserve)
	hasBar := len(state.history) > listBudget && width > 12
	itemW := width
	if hasBar {
		itemW = width - 2
	}
	allRows := make([]string, 0, len(state.history))
	for index, event := range state.history {
		sel := index == state.historyIndex
		hov := state.hoveringIndex(hitAction, "history-select", index)
		marker := "  "
		if sel {
			marker = firstString(a.p.Blue, a.p.Orange) + a.p.Bold + tuiSelectionBar + " " + a.p.Reset
		}
		at := event.At
		if parsed, err := parseUTC(event.At); err == nil {
			at = parsed.Local().Format("2006-01-02 15:04")
		}
		target := event.Email
		if target == "" {
			target = "system"
		}
		line := fitVisible(marker+muted+at+a.p.Reset+"  "+firstString(a.p.Blue, a.p.Cyan)+fitVisible(event.Kind, 16, a.p)+a.p.Reset+"  "+sec+tuiText(target)+a.p.Reset, itemW, a.p)
		if sel && a.p.SelectBg != "" {
			line = a.p.SelectBg + strings.ReplaceAll(line, a.p.Reset, a.p.Reset+a.p.SelectBg) + a.p.Reset
		} else if hov && a.p.WellBg != "" {
			line = a.p.WellBg + strings.ReplaceAll(line, a.p.Reset, a.p.Reset+a.p.WellBg) + a.p.Reset
		}
		allRows = append(allRows, line)
	}
	offset := state.scrollTo("history", strconv.Itoa(state.historyIndex), state.historyIndex, state.historyIndex+1, len(allRows), listBudget, true)
	var rows []string
	if hasBar {
		rows = a.tuiScrollWindow(allRows, offset, listBudget, width)
	} else {
		end := minInt(len(allRows), offset+listBudget)
		rows = append(rows, allRows[offset:end]...)
	}
	var hits []tuiHit
	shown := len(rows)
	hits = append(hits, tuiHit{kind: hitScroll, key: "history", top: 0, bottom: shown, left: 0, right: width})
	if hasBar {
		hits = append(hits, tuiHit{kind: hitScrollbar, key: "history", top: 0, bottom: shown, left: width - 1, right: width})
	}
	for r := 0; r < shown; r++ {
		hits = append(hits, tuiHit{kind: hitAction, key: "history-select", index: offset + r, top: r, bottom: r + 1, left: 0, right: itemW})
	}
	if actionReserve > 0 {
		rows = append(rows, "")
		bar, barHits := a.tuiActionBarRow(state, len(rows), width, []tuiActionPillSpec{
			{key: "key:x", index: 0, label: "x Export", active: true},
			{key: "key:c", index: 1, label: "c Clear"},
		})
		rows = append(rows, bar)
		hits = append(hits, barHits...)
	}
	return rows, hits
}

func (a *Application) tuiSettingsViewRows(state *tuiState, width, height int) []string {
	rows, _ := a.tuiSettingsViewContent(state, width, height)
	return rows
}

func (a *Application) tuiSettingsViewContent(state *tuiState, width, height int) ([]string, []tuiHit) {
	if !state.settingsLoaded {
		return []string{a.p.Yellow + "Loading settings…" + a.p.Reset}, nil
	}
	s := state.settings
	uiMotion := firstString(s.UI.Motion, "subtle")
	uiLang := strings.ToUpper(normalizeTUILanguage(firstString(state.lang, s.UI.Language)))
	head := a.p.White + a.p.Bold
	sec := a.p.secondary()
	accent := firstString(a.p.Blue, a.p.Orange)

	type settingsGroup struct {
		title string
		lines []string
	}
	groups := []settingsGroup{
		{
			title: "Policy",
			lines: []string{
				sec + "  name: " + tuiText(s.Policy.Name) + a.p.Reset,
				sec + "  preferred family: " + firstString(tuiText(s.Policy.PreferFamily), "any") + a.p.Reset,
				sec + fmt.Sprintf("  minimum remaining: %d%% · auto apply: %s", s.Policy.MinRemainingPct, onOff(s.Policy.AllowApply)) + a.p.Reset,
			},
		},
		{
			title: "Interface",
			lines: []string{
				sec + fmt.Sprintf("  language: %s [L] · motion: %s [M]", uiLang, uiMotion) + a.p.Reset,
			},
		},
		{
			title: "Notifications",
			lines: []string{
				sec + "  enabled: " + onOff(s.Notifications.Enabled) + " · threshold: " + strconv.Itoa(s.Notifications.Threshold) + "%" + a.p.Reset,
				sec + "  reset: " + onOff(s.Notifications.Reset) + " · auth: " + onOff(s.Notifications.AuthFailure) + " · stale: " + onOff(s.Notifications.Stale) + a.p.Reset,
			},
		},
		{
			title: "History",
			lines: []string{
				sec + "  enabled: " + onOff(s.History.Enabled) + " · retention: " + strconv.Itoa(s.History.RetentionDays) + " days · max: " + strconv.Itoa(s.History.MaxBytes) + " bytes" + a.p.Reset,
			},
		},
		{
			title: "Integrations",
			lines: []string{
				sec + fmt.Sprintf("  aliases: %d · tags: %d · bindings: %d · targets: %d", len(s.Aliases), len(s.Tags), len(s.Bindings), len(s.Targets)) + a.p.Reset,
			},
		},
	}

	var rows []string
	var hits []tuiHit
	if height >= 15 {
		bar, barHits := a.tuiActionBarRow(state, 0, width, []tuiActionPillSpec{
			{key: "key:e", index: 0, label: "e Edit All", active: true},
			{key: "key:L", index: 1, label: "L Language"},
			{key: "key:M", index: 2, label: "M Motion"},
			{key: "key:a", index: 3, label: "a Alias"},
			{key: "key:f", index: 4, label: "f Binding"},
			{key: "key:t", index: 5, label: "t Target"},
		})
		rows = append(rows, bar, "")
		hits = append(hits, barHits...)
	}
	for idx, g := range groups {
		sel := idx == state.settingsIndex
		hov := state.hoveringIndex(hitAction, "settings-section", idx)
		marker := "  "
		if sel {
			marker = accent + a.p.Bold + tuiSelectionBar + " " + a.p.Reset
		}
		hdr := fitVisible(marker+head+g.title+a.p.Reset, width, a.p)
		if sel && a.p.SelectBg != "" {
			hdr = a.p.SelectBg + strings.ReplaceAll(hdr, a.p.Reset, a.p.Reset+a.p.SelectBg) + a.p.Reset
		} else if hov && a.p.WellBg != "" {
			hdr = a.p.WellBg + strings.ReplaceAll(hdr, a.p.Reset, a.p.Reset+a.p.WellBg) + a.p.Reset
		}
		startRow := len(rows)
		rows = append(rows, hdr)
		for _, dl := range g.lines {
			rows = append(rows, fitVisible(dl, width, a.p))
		}
		hits = append(hits, tuiHit{kind: hitAction, key: "settings-section", index: idx, top: startRow, bottom: len(rows), left: 0, right: width})
	}
	if len(rows) > height {
		rows = rows[:height]
	}
	return rows, hits
}

func (a *Application) tuiDoctorViewContent(state *tuiState, width, height int) ([]string, []tuiHit) {
	lang := tuiStateLang(state)
	p := a.p
	muted := p.muted()
	accent := firstString(p.Blue, p.Cyan)

	// Find any account requiring verification to surface the inline Coral action banner.
	var verName, verEmail string
	var verHasURL bool
	if state != nil && state.accounts != nil {
		for _, em := range state.accounts.Order {
			acc := state.accounts.ByEmail[em]
			if elig, ok := accountEligibility(acc); ok {
				verEmail = em
				verName = firstString(tuiText(getString(acc, "name")), em)
				verHasURL = elig.URL != ""
				break
			}
		}
	}

	var actionHits []tuiHit
	buildChecksCol := func(colW int) ([]string, []tuiHit) {
		var rows []string
		var colHits []tuiHit
		if verEmail != "" {
			innerW := colW
			if p.PanelBg == "" {
				innerW = maxInt(1, colW-4)
			}
			linkBtn := ""
			if verHasURL && p.Blue != "" {
				linkBtn = tuiAsBackground(p.Blue) + tuiAsForeground(firstString(p.WellBg, firstString(p.BodyBg, "\x1b[48;5;232m"))) + p.Bold + " w Link " + p.Reset
			}
			line1 := fitVisible("  "+p.Red+p.Bold+verName+" · "+tuiT(lang, "verify_banner_title")+p.Reset, innerW, p)
			if linkBtn != "" {
				line1 = rowSpread("  "+p.Red+p.Bold+verName+" · "+tuiT(lang, "verify_banner_title")+p.Reset, linkBtn+" ", innerW, p)
				btnW := visibleWidth(linkBtn)
				colHits = append(colHits, tuiHit{kind: hitAction, key: "key:w", index: 3, top: 0, bottom: 2, left: maxInt(0, innerW-btnW-2), right: colW})
			}
			line2 := fitVisible("  "+p.secondary()+"Google check: "+verEmail+p.Reset, innerW, p)
			rows = append(rows, tuiWrapPanelSurface(p, []string{line1, line2}, colW, p.Red)...)
			rows = append(rows, "")
		}
		okCount := 0
		for _, chk := range state.doctorChecks {
			if chk.Status != "warning" && chk.Status != "error" {
				okCount++
			}
		}
		statBadge := p.Green + p.Bold + "● Nominal" + p.Reset
		if !state.doctorHealthy && len(state.doctorChecks) > 0 {
			statBadge = p.Red + p.Bold + "△ Attention" + p.Reset
		}
		hdrLeft := p.White + p.Bold + fmt.Sprintf("%s · %d / %d OK", tuiT(lang, "doctor_title"), okCount, len(state.doctorChecks)) + p.Reset
		rows = append(rows, rowSpread(hdrLeft, statBadge, colW, p))
		rows = append(rows, p.Track+strings.Repeat("─", maxInt(1, colW))+p.Reset)

		if len(state.doctorChecks) == 0 {
			rows = append(rows, p.Gray+"Press r or Enter to run the health check."+p.Reset)
		} else {
			for _, check := range state.doctorChecks {
				symbol, color, tag := "✓", p.Green, "ok"
				if check.Status == "warning" {
					symbol, color, tag = "!", p.Yellow, "warn"
				}
				if check.Status == "error" {
					symbol, color, tag = "✕", p.Red, "err"
				}
				nameStr := fitVisible(color+p.Bold+tuiText(check.Name)+p.Reset, minInt(12, maxInt(6, colW/4)), p)
				leftPart := color + symbol + p.Reset + " " + nameStr + " " + p.secondary() + tuiText(check.Message) + p.Reset
				rows = append(rows, rowSpread(leftPart, color+p.Bold+tag+p.Reset, colW, p))
			}
			rows = append(rows, p.Track+strings.Repeat("─", maxInt(1, colW))+p.Reset)
			if verEmail != "" {
				rows = append(rows, muted+"Next action: [w] verify · [r] refresh quota"+p.Reset)
			} else {
				statusText := "healthy"
				statusColor := p.Green
				if !state.doctorHealthy {
					statusText, statusColor = "needs attention", p.Red
				}
				rows = append(rows, statusColor+"Overall: "+statusText+p.Reset)
			}
		}
		rows = append(rows, "")
		specs := []tuiActionPillSpec{
			{key: "doctor-action", index: 0, label: "r Check", active: state.doctorIndex == 0},
			{key: "doctor-action", index: 1, label: "M Motion", active: state.doctorIndex == 1},
			{key: "doctor-action", index: 2, label: "L Language", active: state.doctorIndex == 2},
		}
		if verEmail != "" {
			specs = append(specs, tuiActionPillSpec{key: "doctor-action", index: 3, label: "w Verify", active: state.doctorIndex == 3})
		}
		bar, barHits := a.tuiActionBarRow(state, len(rows), colW, specs)
		rows = append(rows, bar)
		colHits = append(colHits, barHits...)
		return rows, colHits
	}

	// Single-column fallback on < 84 cols.
	if width < 84 {
		rows, colHits := buildChecksCol(width)
		if len(rows) > height {
			rows = rows[:height]
		}
		return rows, colHits
	}

	leftW := maxInt(36, (width-3)*50/100)
	rightW := maxInt(34, width-3-leftW)
	leftCol, leftHits := buildChecksCol(leftW)
	actionHits = append(actionHits, leftHits...)

	// Right Column: Horizon v7 Runtime & Interface Contract
	motionMode := "subtle · 160ms · 0fps idle"
	if state != nil && !state.motionEnabled {
		motionMode = "off · reduced · 0fps idle"
	}
	capsLabel := "256 · UTF-8"
	if isTrueColorSupported() {
		capsLabel = "TrueColor · DEC 2026"
	}
	if tuiUseASCII(os.Getenv) {
		capsLabel += " · ASCII"
	}
	cardInnerW := rightW
	if p.PanelBg == "" {
		cardInnerW = maxInt(1, rightW-4)
	}
	cardRows := []string{
		rowSpread("  "+accent+p.Bold+"Motion"+p.Reset+"      "+p.secondary()+motionMode+p.Reset, accent+"[M]"+p.Reset+"  ", cardInnerW, p),
		"  " + p.Gray + "Sync sweep  " + p.Reset + p.secondary() + "Row 3 shimmer while refreshing only" + p.Reset,
		rowSpread("  "+accent+p.Bold+"Language"+p.Reset+"    "+p.secondary()+strings.ToUpper(lang)+" · live EN/TH/JA/KO/ZH"+p.Reset, accent+"[L]"+p.Reset+"  ", cardInnerW, p),
		"  " + p.Gray + "Auto-swap   " + p.Reset + p.secondary() + fmt.Sprintf("Sticky armed below %d%% reserve", maxInt(5, state.settings.AutoSwap.SwitchOutPct)) + p.Reset,
		"  " + p.Gray + "Frame sync  " + p.Reset + p.secondary() + capsLabel + p.Reset,
	}
	contractCard := tuiWrapPanelSurface(p, append([]string{""}, append(cardRows, "")...), rightW, "")

	rightCol := []string{
		rowSpread(p.White+p.Bold+tuiT(lang, "doctor_contract_title")+p.Reset, accent+"terminal-native"+p.Reset, rightW, p),
		p.Gray + "Every animation & control below is live Go code" + p.Reset,
		"",
	}
	rightCol = append(rightCol, contractCard...)
	// Record clickable [M] and [L] badges inside the Contract card.
	panelPad := 0
	if p.PanelBg == "" {
		panelPad = 1
	}
	motionRow := 4 + panelPad
	langRow := 6 + panelPad
	actionHits = append(actionHits,
		tuiHit{kind: hitAction, key: "key:M", index: 1, top: motionRow, bottom: motionRow + 1, left: leftW + 3 + maxInt(0, rightW-7), right: leftW + 3 + rightW},
		tuiHit{kind: hitAction, key: "key:L", index: 2, top: langRow, bottom: langRow + 1, left: leftW + 3 + maxInt(0, rightW-7), right: leftW + 3 + rightW},
	)
	rightCol = append(rightCol,
		"",
		muted+tuiT(lang, "doctor_glyph_key")+p.Reset,
		accent+p.Bold+"▎"+p.Reset+" "+p.secondary()+"selected  "+p.Blue+"●"+p.Reset+" active  "+p.Green+"○"+p.Reset+" ready  "+p.Yellow+"◇"+p.Reset+" low  "+p.Red+"△"+p.Reset+" verify",
		muted+tuiT(lang, "doctor_ascii_map")+p.Reset,
	)

	totalRows := maxInt(len(leftCol), len(rightCol))
	combined := make([]string, 0, minInt(height, totalRows))
	sep := " " + p.Track + "│" + p.Reset + " "
	for i := 0; i < totalRows && len(combined) < height; i++ {
		l, r := strings.Repeat(" ", leftW), strings.Repeat(" ", rightW)
		if i < len(leftCol) {
			l = fitVisible(leftCol[i], leftW, p)
		}
		if i < len(rightCol) {
			r = fitVisible(rightCol[i], rightW, p)
		}
		combined = append(combined, l+sep+r)
	}
	return combined, actionHits
}

func (a *Application) tuiBackupViewRows(state *tuiState, width, height int) []string {
	rows, _ := a.tuiBackupViewContent(state, width, height)
	return rows
}

func (a *Application) tuiBackupViewContent(state *tuiState, width, height int) ([]string, []tuiHit) {
	path := state.backupPath
	if path == "" {
		path = "agy-swap-backup.json"
	}
	sec := a.p.secondary()
	muted := a.p.muted()
	accent := firstString(a.p.Blue, a.p.Cyan)

	actions := []struct {
		key, desc string
	}{
		{"x", "Export a metadata-only backup"},
		{"e", "Export an encrypted backup with secrets"},
		{"i", "Import a backup"},
		{"v", "Verify a backup without importing"},
	}
	var rows []string
	var hits []tuiHit
	for idx, act := range actions {
		sel := idx == state.backupIndex
		hov := state.hoveringIndex(hitAction, "backup-action", idx)
		marker := "  "
		if sel {
			marker = accent + a.p.Bold + tuiSelectionBar + " " + a.p.Reset
		}
		badge := accent + a.p.Bold + "[" + act.key + "]" + a.p.Reset
		line := fitVisible(marker+badge+" "+sec+act.desc+a.p.Reset, width, a.p)
		if sel && a.p.SelectBg != "" {
			line = a.p.SelectBg + strings.ReplaceAll(line, a.p.Reset, a.p.Reset+a.p.SelectBg) + a.p.Reset
		} else if hov && a.p.WellBg != "" {
			line = a.p.WellBg + strings.ReplaceAll(line, a.p.Reset, a.p.Reset+a.p.WellBg) + a.p.Reset
		}
		hits = append(hits, tuiHit{kind: hitAction, key: "backup-action", index: idx, top: len(rows), bottom: len(rows) + 1, left: 0, right: width})
		rows = append(rows, line)
	}
	rows = append(rows,
		"",
		muted+"Metadata-only backups never contain account tokens."+a.p.Reset,
		muted+"Encrypted exports require a passphrase of 8+ characters."+a.p.Reset,
		"",
		muted+"Last path: "+a.p.Reset+sec+tuiText(path)+a.p.Reset,
	)
	if state.job != nil && state.job.Done && state.job.Message != "" {
		rows = append(rows, "", a.p.Green+"✓ "+tuiText(state.job.Message)+a.p.Reset)
	}
	if len(rows) > height {
		rows = rows[:height]
	}
	return rows, hits
}

func onOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}

func (a *Application) beginTUIView(state *tuiState, view tuiView) {
	if state.view != view {
		state.viewChangedAt = time.Now() // the body wipes in
	}
	state.view = view
	state.mode = tuiBrowse
	state.form = nil
	state.paletteQuery = ""
	switch view {
	case tuiViewProfiles:
		if settings, err := a.loadSettings(); err != nil {
			state.settingsLoaded = false
			state.message, state.messageType = err.Error(), "error"
		} else {
			state.settings, state.settingsLoaded = settings, true
		}
		state.profileNames = state.profileNames[:0]
		for name := range state.settings.Profiles {
			state.profileNames = append(state.profileNames, name)
		}
		sort.Strings(state.profileNames)
		if state.profileIndex >= len(state.profileNames) {
			state.profileIndex = maxInt(0, len(state.profileNames)-1)
		}
	case tuiViewSettings:
		settings, err := a.loadSettings()
		if err != nil {
			state.settingsLoaded = false
			state.message, state.messageType = err.Error(), "error"
		} else {
			state.settings, state.settingsLoaded = settings, true
		}
	case tuiViewHistory:
		events, err := a.readHistory(80)
		if err != nil {
			state.message, state.messageType = err.Error(), "error"
		} else {
			state.history = events
			state.historyIndex = minInt(state.historyIndex, maxInt(0, len(events)-1))
		}
	case tuiViewDoctor:
		state.doctorChecks = nil
		state.doctorHealthy = false
	case tuiViewBackup:
		if state.backupPath == "" {
			state.backupPath = "agy-swap-backup.json"
		}
	}
}

func (a *Application) beginTUIForm(state *tuiState, kind string) {
	settings := state.settings
	if !state.settingsLoaded {
		loaded, err := a.loadSettings()
		if err != nil {
			state.message, state.messageType = err.Error(), "error"
			return
		}
		settings = loaded
		state.settings = settings
		state.settingsLoaded = true
	}
	form := &tuiFormState{Kind: kind, PreviousView: state.view}
	state.modalOpenedAt = time.Now()
	switch kind {
	case "profile-create", "profile-edit":
		name, account, family, threshold := "", state.active, "", ""
		if kind == "profile-edit" && state.profileIndex >= 0 && state.profileIndex < len(state.profileNames) {
			name = state.profileNames[state.profileIndex]
			form.OriginalKey = name
			profile := settings.Profiles[name]
			account, family = profile.Account, profile.Family
			if profile.NotifyThreshold > 0 {
				threshold = strconv.Itoa(profile.NotifyThreshold)
			}
		}
		form.Title = "PROFILE"
		form.Description = "Give a saved account a short, repeatable name."
		form.Fields = []tuiFormField{
			{Key: "name", Label: "Name", Value: name, Help: "Letters, numbers, dots, dashes, or underscores."},
			{Key: "account", Label: "Account", Value: account, Help: "Email, alias, or another saved profile."},
			{Key: "family", Label: "Family", Value: family, Options: append([]string{""}, quotaFamilies...)},
			{Key: "threshold", Label: "Notify %", Value: threshold, Help: "Optional 0–100 threshold; leave blank for default."},
		}
	case "tags":
		email, _, ok := state.selectedAccount()
		if !ok {
			return
		}
		form.Title = "ACCOUNT TAGS"
		form.Description = "Separate tags with commas; they stay local to this machine."
		form.Fields = []tuiFormField{{Key: "tags", Label: "Tags", Value: strings.Join(settings.Tags[email], ", ")}}
	case "settings":
		family := settings.Policy.PreferFamily
		form.Title = "SETTINGS"
		form.Description = "Use arrows for choices, then Enter to save."
		form.Fields = []tuiFormField{
			{Key: "policy.name", Label: "Policy", Value: settings.Policy.Name, Options: []string{"sticky", "balanced", "round-robin"}},
			{Key: "policy.prefer_family", Label: "Family", Value: family, Options: append([]string{""}, quotaFamilies...)},
			{Key: "policy.min_remaining_pct", Label: "Min %", Value: strconv.Itoa(settings.Policy.MinRemainingPct)},
			{Key: "policy.allow_apply", Label: "Auto apply", Value: onOff(settings.Policy.AllowApply), Options: []string{"off", "on"}},
			{Key: "notifications.enabled", Label: "Notify", Value: onOff(settings.Notifications.Enabled), Options: []string{"off", "on"}},
			{Key: "notifications.threshold", Label: "Alert %", Value: strconv.Itoa(settings.Notifications.Threshold)},
			{Key: "notifications.reset", Label: "Reset alerts", Value: onOff(settings.Notifications.Reset), Options: []string{"off", "on"}},
			{Key: "notifications.auth_failure", Label: "Auth alerts", Value: onOff(settings.Notifications.AuthFailure), Options: []string{"off", "on"}},
			{Key: "notifications.stale", Label: "Stale alerts", Value: onOff(settings.Notifications.Stale), Options: []string{"off", "on"}},
			{Key: "notifications.cooldown_seconds", Label: "Alert cooldown", Value: strconv.Itoa(settings.Notifications.CooldownSeconds)},
			{Key: "history.enabled", Label: "History", Value: onOff(settings.History.Enabled), Options: []string{"off", "on"}},
			{Key: "history.retention_days", Label: "Keep days", Value: strconv.Itoa(settings.History.RetentionDays)},
			{Key: "history.max_bytes", Label: "Max bytes", Value: strconv.Itoa(settings.History.MaxBytes)},
			{Key: "ui.language", Label: "Language", Value: normalizeTUILanguage(settings.UI.Language), Options: []string{"en", "th", "ja", "ko", "zh"}},
			{Key: "ui.motion", Label: "Motion", Value: firstString(settings.UI.Motion, "subtle"), Options: []string{"subtle", "off"}},
		}
	case "alias":
		form.Title, form.Description = "ALIAS", "Give an account or profile a short command name."
		form.Fields = []tuiFormField{{Key: "name", Label: "Name"}, {Key: "target", Label: "Target", Value: state.active}}
	case "binding":
		form.Title, form.Description = "PROJECT BINDING", "Bind a folder to a named profile."
		form.Fields = []tuiFormField{{Key: "path", Label: "Path"}, {Key: "profile", Label: "Profile"}, {Key: "mode", Label: "Mode", Value: "prompt", Options: []string{"prompt", "recommend", "auto", "disabled"}}}
	case "target":
		form.Title, form.Description = "TARGET", "Register a compatible CLI executable."
		form.Fields = []tuiFormField{{Key: "name", Label: "Name"}, {Key: "command", Label: "Command"}}
	case "history-export":
		form.Title, form.Description = "EXPORT HISTORY", "Write the local event log as JSON."
		form.Fields = []tuiFormField{{Key: "path", Label: "Path", Value: "agy-swap-history.json"}}
	case "backup-export", "backup-export-encrypted":
		encrypted := "off"
		if kind == "backup-export-encrypted" {
			encrypted = "on"
		}
		form.Kind = "backup-export"
		form.Title, form.Description = "EXPORT BACKUP", "Metadata-only is safe to share; encrypted includes secrets."
		form.Fields = []tuiFormField{{Key: "path", Label: "Path", Value: firstString(state.backupPath, "agy-swap-backup.json")}, {Key: "encrypted", Label: "Encrypted", Value: encrypted, Options: []string{"off", "on"}}, {Key: "passphrase", Label: "Passphrase", Secret: true, Help: "Required when encrypted is on."}}
	case "backup-import":
		form.Title, form.Description = "IMPORT BACKUP", "Import replaces accounts unless Merge is on."
		form.Fields = []tuiFormField{{Key: "path", Label: "Path"}, {Key: "merge", Label: "Merge", Value: "on", Options: []string{"off", "on"}}, {Key: "passphrase", Label: "Passphrase", Secret: true}}
	case "backup-verify":
		form.Title, form.Description = "VERIFY BACKUP", "Encrypted backups need their passphrase."
		form.Fields = []tuiFormField{{Key: "path", Label: "Path"}, {Key: "passphrase", Label: "Passphrase", Secret: true}}
	}
	if len(form.Fields) == 0 {
		return
	}
	state.form = form
	state.mode = tuiForm
}
