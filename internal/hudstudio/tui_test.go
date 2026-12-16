package hudstudio

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseEventsKeyboardUTF8AndMouse(t *testing.T) {
	// Partial ESC waits when flushEsc=false, emits KeyEsc when flushEsc=true.
	evs, used := ParseEvents([]byte{0x1b}, false)
	if len(evs) != 0 || used != 0 {
		t.Fatalf("expected partial ESC to wait, got evs=%+v used=%d", evs, used)
	}
	evs, used = ParseEvents([]byte{0x1b}, true)
	if len(evs) != 1 || evs[0].Kind != KeyEsc || used != 1 {
		t.Fatalf("expected KeyEsc on flush, got evs=%+v used=%d", evs, used)
	}

	// Partial UTF-8 waits when flushEsc=false.
	utfBytes := []byte("ก")
	evs, used = ParseEvents(utfBytes[:1], false)
	if len(evs) != 0 || used != 0 {
		t.Fatalf("expected partial UTF-8 to wait, got evs=%+v used=%d", evs, used)
	}
	evs, used = ParseEvents(utfBytes, false)
	if len(evs) != 1 || evs[0].Kind != KeyRune || evs[0].Rune != 'ก' || used != len(utfBytes) {
		t.Fatalf("expected Thai rune decoded cleanly, got evs=%+v used=%d", evs, used)
	}

	// Combined sequences: CRLF, CSI arrows, SS3 Home/End, Shift+Tab, PgUp/PgDn, Ctrl+S, SGR mouse, OSC swallow.
	seq := []byte(
		"a\r\n" +
			"\x1b[A\x1b[B\x1b[C\x1b[D\x1b[Z" +
			"\x1bOH\x1bOF\x1b[5~\x1b[6~\x1b[3~" +
			"\x13" +
			"\x1b]0;title\x07" +
			"\x1b[<0;15;2M" +
			"\x1b[<0;15;2m" +
			"\x1b[<64;10;5M" +
			"\x1b[<65;10;5M",
	)
	evs, used = ParseEvents(seq, true)
	if used != len(seq) {
		t.Fatalf("expected all %d bytes consumed, got %d", len(seq), used)
	}
	wantKinds := []KeyKind{
		KeyRune, KeyEnter,
		KeyUp, KeyDown, KeyRight, KeyLeft, KeyBackTab,
		KeyHome, KeyEnd, KeyPageUp, KeyPageDown, KeyDelete,
		KeyCtrlS,
		KeyMouseLeft,
		KeyMouseWheelUp, KeyMouseWheelDown,
	}
	if len(evs) != len(wantKinds) {
		t.Fatalf("got %d events (%+v), want %d (%+v)", len(evs), evs, len(wantKinds), wantKinds)
	}
	for i, wk := range wantKinds {
		if evs[i].Kind != wk {
			t.Fatalf("event[%d] kind=%v, want %v", i, evs[i].Kind, wk)
		}
	}
	if evs[13].MouseX != 15 || evs[13].MouseY != 2 {
		t.Fatalf("unexpected mouse coordinates: %+v", evs[13])
	}
}

func TestInputReaderDisambiguatesSplitEscapeSequence(t *testing.T) {
	pr, pw := io.Pipe()
	ir := StartInputReader(pr)
	defer func() {
		ir.Stop()
		_ = pw.Close()
		_ = pr.Close()
	}()

	// Write split ESC + "[A" across two synchronous io.Pipe reads -> must decode as KeyUp, not KeyEsc.
	if _, err := pw.Write([]byte{0x1b}); err != nil {
		t.Fatal(err)
	}
	if _, err := pw.Write([]byte("[A")); err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-ir.Events():
		if ev.Kind != KeyUp {
			t.Fatalf("expected split sequence to decode KeyUp, got %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for KeyUp")
	}

	// Lone ESC -> disambiguation timer emits KeyEsc.
	if _, err := pw.Write([]byte{0x1b}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-ir.Events():
		if ev.Kind != KeyEsc {
			t.Fatalf("expected lone ESC to decode KeyEsc, got %+v", ev)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timed out waiting for KeyEsc")
	}
}

func TestStudioModelTabsConfigSaveAndSetupCallbacks(t *testing.T) {
	cfgDir := t.TempDir()
	stateDir := t.TempDir()
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	_ = os.WriteFile(settingsPath, []byte(`{"colorScheme":"nord"}`), 0o600)

	env := envMap(map[string]string{
		"AGY_STATUSLINE_CONFIG_DIR": cfgDir,
		"AGY_STATUSLINE_STATE_DIR":  stateDir,
		"AGY_SETTINGS_PATH":         settingsPath,
		"AGY_SWAP_DIR":              filepath.Join(stateDir, "no-swap"),
		"TERM":                      "xterm-256color",
	})

	installed := false
	stackMode := false
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)

	m := NewModel(Options{
		Version: "0.1.2",
		CWD:     t.TempDir(),
		Getenv:  env,
		Now:     func() time.Time { return now },
		InspectSettings: func() SettingsStatus {
			return SettingsStatus{
				Path:             settingsPath,
				Exists:           true,
				Valid:            true,
				Installed:        installed,
				StackWithDefault: stackMode,
				FailOpenGuard:    true,
				ColorScheme:      "nord",
			}
		},
		InstallSettings: func(stack bool) (SettingsStatus, error) {
			installed = true
			stackMode = stack
			return SettingsStatus{
				Path:             settingsPath,
				Exists:           true,
				Valid:            true,
				Installed:        true,
				StackWithDefault: stack,
				FailOpenGuard:    true,
				ColorScheme:      "nord",
			}, nil
		},
		Uninstall: func() (SettingsStatus, error) {
			installed = false
			return SettingsStatus{Path: settingsPath, Exists: true, Valid: true, ColorScheme: "nord"}, nil
		},
		RunDoctor: func() DoctorReport {
			return DoctorReport{
				BinaryPath:  "/usr/local/bin/agy-statusline",
				ConfigPath:  hud.ResolveConfigPath(env),
				StateDir:    stateDir,
				ThemeName:   "nord",
				ThemeSource: "settings.json",
			}
		},
	}, 120, 30)

	// Initial auto theme resolves to nord (from settings.json).
	if got := m.EffectivePreviewTheme(); got != "nord" {
		t.Fatalf("expected initial hovered auto theme nord, got %q", got)
	}

	// Search for "latte", select catppuccin-latte with Enter, then hover auto again.
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: '/'})
	for _, r := range "latte" {
		m.HandleEvent(InputEvent{Kind: KeyRune, Rune: r})
	}
	m.HandleEvent(InputEvent{Kind: KeyEnter})
	if m.draft.Theme != "catppuccin-latte" || !m.IsDirty() {
		t.Fatalf("expected catppuccin-latte selected and dirty, draft=%+v dirty=%v", m.draft, m.IsDirty())
	}
	// Clear filter with Esc.
	m.HandleEvent(InputEvent{Kind: KeyEsc})
	if m.themeFilter != "" || m.shouldQuit {
		t.Fatalf("expected Esc to clear filter without quitting, filter=%q quit=%v", m.themeFilter, m.shouldQuit)
	}
	// Auto still resolves to nord (via settings.json) even while draft/saved theme is catppuccin-latte.
	m.moveToEdge(false)
	if got := m.EffectivePreviewTheme(); got != "nord" {
		t.Fatalf("expected hovering auto to preview settings.json nord, got %q", got)
	}

	// Switch to Tab 4 (Style), cycle GaugeStyle to dots.
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: '4'})
	if m.activeTab != TabStyle {
		t.Fatalf("expected TabStyle, got %v", m.activeTab)
	}
	// Move down to Gauge Glyph Style and press Right.
	for i := 0; i < 20 && (m.currentItem() == nil || m.currentItem().id != "gauge-style"); i++ {
		m.HandleEvent(InputEvent{Kind: KeyDown})
	}
	if m.currentItem() == nil || m.currentItem().id != "gauge-style" {
		t.Fatalf("failed to navigate to gauge-style item")
	}
	m.HandleEvent(InputEvent{Kind: KeyRight}) // laser -> block
	m.HandleEvent(InputEvent{Kind: KeyRight}) // block -> dots
	if m.draft.GaugeStyle != hud.GaugeDots {
		t.Fatalf("expected GaugeDots after 2 Right presses, got %q", m.draft.GaugeStyle)
	}

	// Switch to Tab 6 (Setup) via Tab key twice (Style -> Widgets -> Setup), run install, and adjust LowQuotaAlertPct.
	m.HandleEvent(InputEvent{Kind: KeyTab}) // Widgets
	m.HandleEvent(InputEvent{Kind: KeyTab}) // Setup
	if m.activeTab != TabSetup {
		t.Fatalf("expected TabSetup, got %v", m.activeTab)
	}
	m.HandleEvent(InputEvent{Kind: KeyEnter}) // install-stack
	if !installed || !stackMode {
		t.Fatalf("expected InstallSettings(true) invoked")
	}
	for i := 0; i < 15 && (m.currentItem() == nil || m.currentItem().id != "low-quota-pct"); i++ {
		m.HandleEvent(InputEvent{Kind: KeyDown})
	}
	if m.currentItem() == nil || m.currentItem().id != "low-quota-pct" {
		t.Fatalf("expected low-quota-pct selected, got %+v", m.currentItem())
	}
	m.HandleEvent(InputEvent{Kind: KeyRight}) // 25 -> 30
	if m.draft.LowQuotaAlertPct != 30 {
		t.Fatalf("expected LowQuotaAlertPct=30, got %d", m.draft.LowQuotaAlertPct)
	}

	// Dirty quit flow: q prompts confirmQuit, n cancels, q then s saves & quits.
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: 'q'})
	if !m.confirmQuit || m.shouldQuit {
		t.Fatalf("expected confirmQuit prompt when dirty")
	}
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: 'n'})
	if m.confirmQuit {
		t.Fatalf("expected n to cancel confirmQuit")
	}
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: 'q'})
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: 's'})
	if !m.shouldQuit {
		t.Fatalf("expected s during confirmQuit to save and quit")
	}

	reloaded := hud.LoadUserConfig(env)
	if reloaded.Theme != "catppuccin-latte" || reloaded.GaugeStyle != hud.GaugeDots || reloaded.LowQuotaAlertPct != 30 {
		t.Fatalf("saved config mismatch: %+v", reloaded)
	}

	// Verify Setup install failure propagates cleanly without crashing.
	m.opts.InstallSettings = func(bool) (SettingsStatus, error) {
		return SettingsStatus{}, errors.New("boom")
	}
	m.executeAction("install-replace")
	if !m.statusIsErr || !strings.Contains(m.statusMsg, "boom") {
		t.Fatalf("expected error status on install failure, got msg=%q err=%v", m.statusMsg, m.statusIsErr)
	}
}

func TestStudioRenderLayoutAndMouseTabHits(t *testing.T) {
	env := envMap(map[string]string{
		"AGY_STATUSLINE_CONFIG_DIR": t.TempDir(),
		"AGY_STATUSLINE_STATE_DIR":  t.TempDir(),
		"AGY_SWAP_DIR":              t.TempDir(),
		"TERM":                      "xterm-256color",
	})

	for _, sz := range [][2]int{{142, 32}, {96, 24}, {52, 18}, {80, 9}} {
		cols, rows := sz[0], sz[1]
		m := NewModel(Options{
			Version: "0.1.2",
			Getenv:  env,
			Now:     func() time.Time { return time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC) },
		}, cols, rows)

		frame := m.Render()
		body := strings.TrimPrefix(frame, "\x1b[?2026h")
		body = strings.TrimPrefix(body, "\x1b[2J")
		body = strings.TrimPrefix(body, "\x1b[H")
		body = strings.TrimSuffix(body, "\x1b[?2026l")

		lines := strings.Split(body, "\r\n")
		if len(lines) > rows {
			t.Fatalf("%dx%d emitted %d lines (> %d rows)", cols, rows, len(lines), rows)
		}
		for i, ln := range lines {
			clean := strings.TrimSuffix(ln, "\x1b[K")
			if w := visibleWidthANSI(clean); w > cols {
				t.Fatalf("%dx%d line %d overflowed width: %d > %d", cols, rows, i+1, w, cols)
			}
		}
		if cols >= 60 && rows >= 14 {
			topIdx := 3 // after 2-row masthead + 1 hairline rule
			botIdx := topIdx + m.previewInnerRows() + 1
			if !strings.Contains(lines[topIdx], "╮") || !strings.Contains(lines[botIdx], "╯") {
				t.Fatalf("%dx%d stage box borders clipped: top=%q bot=%q", cols, rows, lines[topIdx], lines[botIdx])
			}
		}

		// Mouse click on Tab 5 ("Widgets") switches tab accurately across any masthead layout.
		if len(m.tabHits) != int(tabCount) {
			t.Fatalf("expected %d tabHit bounds, got %d", tabCount, len(m.tabHits))
		}
		hit := m.tabHits[TabWidgets]
		m.HandleEvent(InputEvent{Kind: KeyMouseLeft, MouseX: hit.startX + 1, MouseY: hit.startY})
		if m.activeTab != TabWidgets {
			t.Fatalf("%dx%d click on TabWidgets (%+v) failed, activeTab=%v", cols, rows, hit, m.activeTab)
		}
	}

	// NO_COLOR=1 emits zero SGR color sequences inside content lines across all 3 views.
	noColorModel := NewModel(Options{
		Getenv: envMap(map[string]string{"NO_COLOR": "1", "AGY_STATUSLINE_CONFIG_DIR": t.TempDir()}),
	}, 120, 32)
	for v := StudioView(0); v < studioViewCount; v++ {
		noColorModel.activeView = v
		ncFrame := noColorModel.Render()
		if strings.Contains(ncFrame, "38;2;") || strings.Contains(ncFrame, "48;2;") || strings.Contains(ncFrame, "\x1b[0m") {
			t.Fatalf("NO_COLOR view %s emitted color/reset escapes", v.Label())
		}
	}
}

func TestStudioViewsAtelierWorkbenchCardsAndModals(t *testing.T) {
	env := envMap(map[string]string{
		"AGY_STATUSLINE_CONFIG_DIR": t.TempDir(),
		"AGY_STATUSLINE_STATE_DIR":  t.TempDir(),
		"AGY_SWAP_DIR":              t.TempDir(),
		"TERM":                      "xterm-256color",
	})
	m := NewModel(Options{
		Version: "0.1.2",
		Getenv:  env,
		Now:     func() time.Time { return time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC) },
	}, 128, 34)

	// Cycle all 3 views with 'v' and verify zero width/row overflows across every tab.
	expectedViews := []StudioView{ViewAtelier, ViewWorkbench, ViewCards}
	for idx, wantView := range expectedViews {
		if m.activeView != wantView {
			t.Fatalf("step %d: got view %v, want %v", idx, m.activeView, wantView)
		}
		for tab := TabID(0); tab < tabCount; tab++ {
			m.switchTab(tab)
			frame := m.Render()
			body := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(frame, "\x1b[?2026h"), "\x1b[H"), "\x1b[?2026l")
			lines := strings.Split(body, "\r\n")
			if len(lines) > 34 {
				t.Fatalf("view=%s tab=%d emitted %d lines (>34)", wantView.Label(), tab, len(lines))
			}
			for i, ln := range lines {
				clean := strings.TrimSuffix(ln, "\x1b[K")
				if w := visibleWidthANSI(clean); w > 128 {
					t.Fatalf("view=%s tab=%d line %d width=%d > 128", wantView.Label(), tab, i+1, w)
				}
			}
		}
		if idx < len(expectedViews)-1 {
			m.HandleEvent(InputEvent{Kind: KeyRune, Rune: 'v'})
		}
	}

	// Verify 2D Cards grid navigation + click hitbox on Themes tab.
	m.switchTab(TabThemes)
	m.Render()
	if len(m.itemHits) < 2 {
		t.Fatalf("expected >=2 card itemHits in Cards view, got %d", len(m.itemHits))
	}
	second := m.itemHits[1]
	m.HandleEvent(InputEvent{Kind: KeyMouseLeft, MouseX: second.x1 + 1, MouseY: second.y1 + 1})
	if m.cursors[TabThemes] != second.index {
		t.Fatalf("expected click on second card to focus index %d, got %d", second.index, m.cursors[TabThemes])
	}

	// Verify Workbench sidebar click switches tab cleanly.
	m.activeView = ViewWorkbench
	m.Render()
	if len(m.tabHits) != int(tabCount) {
		t.Fatalf("expected %d sidebar tabHits, got %d", tabCount, len(m.tabHits))
	}
	wbHit := m.tabHits[TabCompose]
	m.HandleEvent(InputEvent{Kind: KeyMouseLeft, MouseX: wbHit.startX + 1, MouseY: wbHit.startY})
	if m.activeTab != TabCompose {
		t.Fatalf("workbench sidebar click failed, activeTab=%v", m.activeTab)
	}

	// Verify Help overlay renders cleanly within bounds.
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: '?'})
	helpFrame := m.Render()
	if !strings.Contains(helpFrame, "KEYBOARD SHORTCUTS") {
		t.Fatalf("expected help modal title in rendered frame")
	}
	m.HandleEvent(InputEvent{Kind: KeyEsc})
}

func TestStudioLayoutsGalleryAndComposerWorkflow(t *testing.T) {
	cfgDir := t.TempDir()
	env := envMap(map[string]string{
		"AGY_STATUSLINE_CONFIG_DIR": cfgDir,
		"AGY_STATUSLINE_STATE_DIR":  t.TempDir(),
		"AGY_SWAP_DIR":              t.TempDir(),
		"TERM":                      "xterm-256color",
	})
	m := NewModel(Options{
		Version: "0.1.2",
		Getenv:  env,
		Now:     func() time.Time { return time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC) },
	}, 120, 32)

	// Switch to Tab 2 (Layouts) and hover over "dashboard" -> preview dynamically expands for 3R+header.
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: '2'})
	if m.activeTab != TabLayouts {
		t.Fatalf("expected TabLayouts, got %v", m.activeTab)
	}
	for i := 0; i < 12 && (m.currentItem() == nil || m.currentItem().value != string(hud.LayoutDashboard)); i++ {
		m.HandleEvent(InputEvent{Kind: KeyDown})
	}
	if m.currentItem() == nil || m.currentItem().value != string(hud.LayoutDashboard) {
		t.Fatalf("failed to focus dashboard layout")
	}
	if m.EffectivePreviewConfig().Layout != hud.LayoutDashboard {
		t.Fatalf("hover preview did not switch to dashboard")
	}
	if m.previewInnerRows() < 3 {
		t.Fatalf("expected dashboard preview box to expand >= 3 inner rows, got %d", m.previewInnerRows())
	}

	// Press 'e' on dashboard -> enters Tab 3 (Compose) seeded with dashboard rows in custom mode.
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: 'e'})
	if m.activeTab != TabCompose || m.draft.Layout != hud.LayoutCustom {
		t.Fatalf("expected TabCompose with custom layout, got tab=%v layout=%q", m.activeTab, m.draft.Layout)
	}

	// Navigate to first compose slot (Identity), move zone Left -> Center (Right arrow), move row (m), then save.
	for i := 0; i < 10 && (m.currentItem() == nil || m.currentItem().kind != itemComposeSlot); i++ {
		m.HandleEvent(InputEvent{Kind: KeyDown})
	}
	cur := m.currentItem()
	if cur == nil || cur.kind != itemComposeSlot {
		t.Fatalf("expected compose slot focused")
	}
	movedWidget := cur.widgetID
	m.HandleEvent(InputEvent{Kind: KeyRight}) // Left -> Center
	if cur2 := m.currentItem(); cur2 == nil || cur2.widgetID != movedWidget || cur2.zone != zoneCenterIdx {
		t.Fatalf("expected %s focused in Center after Right, got %+v", movedWidget, cur2)
	}
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: 'm'}) // Row 1 -> Row 2
	if cur3 := m.currentItem(); cur3 == nil || cur3.widgetID != movedWidget || cur3.rowIdx != 1 {
		t.Fatalf("expected %s focused in Row 2 after m, got %+v", movedWidget, cur3)
	}

	// Remove widget with Backspace, then verify frame renders cleanly and save persists custom_rows.
	m.HandleEvent(InputEvent{Kind: KeyBackspace})
	frame := m.Render()
	if !strings.Contains(frame, "SLOT BOARD") || !strings.Contains(frame, "Compose") {
		t.Fatalf("compose frame missing SLOT BOARD or Compose tab")
	}
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: 's'})
	reloaded := hud.LoadUserConfig(env)
	if reloaded.Layout != hud.LayoutCustom || len(reloaded.CustomRows) == 0 {
		t.Fatalf("expected saved custom layout in config.json, got %+v", reloaded)
	}
}

func TestStudioQuitModalSaveAndDiscardKeys(t *testing.T) {
	cfgDir := t.TempDir()
	env := envMap(map[string]string{"AGY_STATUSLINE_CONFIG_DIR": cfgDir})

	for _, tc := range []struct {
		name     string
		ev       InputEvent
		wantSave bool
		wantQuit bool
	}{
		{"y_saves", InputEvent{Kind: KeyRune, Rune: 'y'}, true, true},
		{"enter_saves", InputEvent{Kind: KeyEnter}, true, true},
		{"d_discards", InputEvent{Kind: KeyRune, Rune: 'd'}, false, true},
		{"q_discards", InputEvent{Kind: KeyRune, Rune: 'q'}, false, true},
		{"n_cancels", InputEvent{Kind: KeyRune, Rune: 'n'}, false, false},
		{"esc_cancels", InputEvent{Kind: KeyEsc}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subEnv := envMap(map[string]string{"AGY_STATUSLINE_CONFIG_DIR": t.TempDir()})
			_ = env
			m := NewModel(Options{Getenv: subEnv, Now: time.Now}, 100, 30)
			m.draft.Theme = "tokyo-night"
			m.requestQuit()
			if !m.confirmQuit {
				t.Fatal("expected confirmQuit to be true for dirty model")
			}
			m.HandleEvent(tc.ev)
			if m.shouldQuit != tc.wantQuit {
				t.Fatalf("%s: shouldQuit = %v, want %v", tc.name, m.shouldQuit, tc.wantQuit)
			}
			saved := hud.LoadUserConfig(subEnv)
			isSaved := saved.Theme == "tokyo-night"
			if isSaved != tc.wantSave {
				t.Fatalf("%s: saved theme=%q, wantSave=%v", tc.name, saved.Theme, tc.wantSave)
			}
		})
	}
}

func TestStudioNarrowTerminalCardGridStepAndModalWidth(t *testing.T) {
	m := NewModel(Options{Getenv: envMap(nil), Now: time.Now}, 48, 16)
	m.activeView = ViewCards
	m.switchTab(TabThemes)
	if step := m.cardGridStep(); step != 1 {
		t.Fatalf("narrow cardGridStep() = %d, want 1", step)
	}
	before := m.cursors[TabThemes]
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: '+'})
	if m.cursors[TabThemes] != before {
		t.Fatalf("narrow '+' moved theme cursor from %d to %d", before, m.cursors[TabThemes])
	}

	// Wide grid mode steps rows on j/k just like Down/Up.
	m.resize(120, 28)
	m.cursors[TabThemes] = 0
	m.ensureSelectableCursor()
	start := m.cursors[TabThemes]
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: 'j'})
	stepJ := m.cursors[TabThemes] - start
	m.HandleEvent(InputEvent{Kind: KeyRune, Rune: 'k'})
	if stepJ < 2 || m.cursors[TabThemes] != start {
		t.Fatalf("wide grid j/k step=%d cursor=%d start=%d", stepJ, m.cursors[TabThemes], start)
	}

	// Narrow modals never exceed terminal cols, and Setup ensureCursorVisible handles filtered Doctor items.
	m.switchTab(TabSetup)
	m.moveToEdge(true)
	m.ensureCursorVisible()
	m.resize(28, 12)
	if m.listViewportHeight() < 1 {
		t.Fatalf("invalid listViewportHeight %d", m.listViewportHeight())
	}
	checkModalWidth := func(label, raw string) {
		t.Helper()
		body := strings.TrimPrefix(raw, "\x1b[?2026h")
		body = strings.TrimPrefix(body, "\x1b[2J")
		body = strings.TrimPrefix(body, "\x1b[H")
		body = strings.TrimSuffix(body, "\x1b[?2026l")
		for i, line := range strings.Split(body, "\r\n") {
			clean := strings.TrimSuffix(line, "\x1b[K")
			if w := hud.DisplayWidth(stripANSI(clean)); w > 28 {
				t.Fatalf("%s line %d width=%d > 28: %q", label, i, w, stripANSI(clean))
			}
		}
	}
	m.showHelp = true
	checkModalWidth("narrow help modal", m.Render())
	m.showHelp = false
	m.draft.Theme = "nord"
	m.confirmQuit = true
	checkModalWidth("narrow quit modal", m.Render())
}

func TestStudioRunLoopExitsOnSignal(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = inW.Close()
		_ = inR.Close()
	}()
	var out strings.Builder
	sigCh := make(chan os.Signal, 1)
	sigCh <- os.Interrupt
	done := make(chan error, 1)
	go func() {
		done <- runLoop(Options{
			In:      inR,
			Out:     &out,
			NoMouse: true,
			Getenv:  envMap(nil),
			Now:     time.Now,
		}, 100, 30, make(chan struct{}), sigCh)
	}()
	select {
	case runErr := <-done:
		if runErr != nil {
			t.Fatalf("runLoop returned error: %v", runErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runLoop did not exit on os.Interrupt signal")
	}
}
