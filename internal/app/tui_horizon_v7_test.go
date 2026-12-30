package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func horizonApp() (*Application, *tuiState) {
	accounts := NewAccounts()
	a1 := namedPoolAccount("Studio Primary",
		poolGroup("third_party", "Claude and GPT models",
			poolBucket("5h", 0.49, 4*time.Hour+37*time.Minute),
			poolBucket("weekly", 1.0, 120*time.Hour)),
		poolGroup("gemini", "Gemini models",
			poolBucket("5h", 0.99, 4*time.Hour+58*time.Minute),
			poolBucket("weekly", 1.0, 120*time.Hour)))
	a1["email"] = "work@studio.dev"
	a1["plan"] = "Ultra"
	a1["quota_snapshot"].(map[string]any)["tier"] = map[string]any{"id": "g1-ultra-tier", "name": "Google AI Ultra"}
	accounts.Set("work@studio.dev", a1)

	a2 := namedPoolAccount("Build Sandbox",
		poolGroup("third_party", "Claude and GPT models",
			poolBucket("5h", 0.88, 4*time.Hour+52*time.Minute),
			poolBucket("weekly", 1.0, 120*time.Hour)),
		poolGroup("gemini", "Gemini models",
			poolBucket("5h", 1.0, 4*time.Hour+59*time.Minute),
			poolBucket("weekly", 1.0, 120*time.Hour)))
	a2["email"] = "sandbox@studio.dev"
	a2["plan"] = "Pro"
	accounts.Set("sandbox@studio.dev", a2)

	a := &Application{
		Version:     "2.28.0",
		p:           makePalette(true),
		color:       true,
		renderClock: func() time.Time { return poolNow },
	}
	state := newTUIState(accounts, "")
	state.active = "work@studio.dev"
	state.selectedEmail = "work@studio.dev"
	return a, state
}

func TestHorizonV7MastheadShowsArchLogoCenteredTabsAndLangChip(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	a, state := horizonApp()

	lines := a.tuiLines(state, 110, 34)
	if len(lines) != 34 {
		t.Fatalf("rows = %d, want 34", len(lines))
	}
	for i, row := range lines {
		if got := visibleWidth(row); got != 112 {
			t.Fatalf("row %d width = %d, want 112 (%q)", i, got, row)
		}
	}

	topPlain := stripEscapes(strings.Join(lines[:4], "\n"))
	for _, want := range []string{"━━┓──·", "  ┗━━●", "agy/swap", "v2.28.0", "◉", "◫", "◷", "❖", "✚", "▣", "work@studio.dev", "L:EN"} {
		if !strings.Contains(topPlain, want) {
			t.Fatalf("masthead missing %q:\n%s", want, topPlain)
		}
	}
	// Active tab underline appears under Accounts; bodyTop starts at row 4 after the half-row spacer.
	if !strings.Contains(stripEscapes(lines[2]), "━━━") {
		t.Fatalf("expected Cobalt underline on active tab row 2: %q", stripEscapes(lines[2]))
	}
	if state.bodyTop != 4 {
		t.Fatalf("tall 34-row terminal bodyTop = %d, want 4 (top pad + 2 masthead rows + 1 half-row spacer)", state.bodyTop)
	}
	if strings.Contains(stripEscapes(lines[3]), "────────") {
		t.Fatalf("row 3 must not draw a static horizontal hairline: %q", stripEscapes(lines[3]))
	}
	if statusLines := a.tuiStatusLines(state, 108); len(statusLines) > 0 && strings.Contains(stripEscapes(statusLines[0]), "────────") {
		t.Fatalf("status strip should omit static hairline divider above status bar: %q", stripEscapes(statusLines[0]))
	}

	// Verify hitTab and hitChip targets were recorded for tabs and L:EN chip.
	var tabCount int
	var hasLangChip bool
	for _, hit := range state.hits {
		if hit.kind == hitTab {
			tabCount++
		}
		if hit.kind == hitChip && hit.key == "L" {
			hasLangChip = true
		}
	}
	if tabCount != 6 {
		t.Fatalf("recorded %d hitTab targets, want 6", tabCount)
	}
	if !hasLangChip {
		t.Fatalf("expected clickable L:EN chip hit target, got %+v", state.hits)
	}

	// Compact pane (< 64 cols) uses micro-arch and fits 50x24 cleanly.
	compact := a.tuiLines(state, 48, 24)
	compactTop := stripEscapes(strings.Join(compact[:3], "\n"))
	if !strings.Contains(compactTop, "┗━●") || !strings.Contains(compactTop, "agy/swap") || !strings.Contains(compactTop, "L:EN") {
		t.Fatalf("compact masthead unexpected:\n%s", compactTop)
	}
}

func TestHorizonV7Row3OrbitalShimmerAndZeroFPSIdle(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	a, state := horizonApp()
	state.motionEnabled = true

	// At rest (no animations, no refresh), idle must be 0fps (ambient == false, moving == false).
	_ = a.tuiLines(state, 110, 34)
	if state.ambient {
		t.Fatal("Horizon v7 idle must stay at 0fps (ambient=false by default)")
	}
	if state.moving(poolNow) {
		t.Fatal("settled Horizon v7 state must report moving=false")
	}

	// During active refresh with motion enabled, ONLY the footer spacer row (len-4 on 34-row frame) shimmers.
	state.refreshing = true
	state.refreshStartedAt = poolNow
	a.renderClock = func() time.Time { return poolNow.Add(tuiRefreshSweep / 3) }
	f1 := a.tuiLines(state, 110, 34)
	a.renderClock = func() time.Time { return poolNow.Add(tuiRefreshSweep/3 + tuiFrameInterval) }
	f2 := a.tuiLines(state, 110, 34)

	shimmerRow := len(f1) - 4
	if f1[shimmerRow] == f2[shimmerRow] {
		t.Fatalf("expected row %d Orbital Cobalt shimmer to animate between ticks", shimmerRow)
	}
	if !strings.Contains(f1[shimmerRow], a.p.Peak) && !strings.Contains(f1[shimmerRow], a.p.Blue) {
		t.Fatalf("shimmer row missing Cobalt/Peak highlight: %q", f1[shimmerRow])
	}
	for r := 0; r < state.bodyTop; r++ {
		if !strings.Contains(f1[r], "◇") && f1[r] != f2[r] {
			t.Fatalf("masthead content row %d should remain stable while shimmer sweeps", r)
		}
	}
	for r := state.bodyTop; r < shimmerRow; r++ {
		if f1[r] != f2[r] {
			t.Fatalf("body row %d changed during refresh shimmer", r)
		}
	}
}

func TestHorizonV7DesktopDashboard112x34ShowsRelayTelemetryBayAndTabularLedger(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	a, state := horizonApp()
	state.settings = defaultSettings()
	state.settings.AutoSwap.Enabled = true

	lines := a.tuiLines(state, 110, 34)
	plain := stripEscapes(strings.Join(lines, "\n"))

	// Active Session & Relay Strip
	for _, want := range []string{
		"01 / 02", "Active session", "Google AI Ultra", "Keychain sealed",
		"Studio Primary", "work@studio.dev", "Auto-swap", "Build Sandbox",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("desktop relay strip missing %q:\n%s", want, plain)
		}
	}

	// Dual-Pool Telemetry Bay (Gemini left + Claude/GPT-OSS right) with slim 3-row digits, weekly top, & micro-ticks
	for _, want := range []string{
		"GEMINI", "CLAUDE / GPT-OSS", "Weekly & 5h quota",
		"╷ ╷ ╭─╮", "╰─┤ ╰─┤", "  ╵ ──╯", // slim 49
		"╭─╮ ╭─╮", "╰─┤ ╰─┤", // slim 99
		"╵", "resets in 5d 0h", "4h 37m", "100%",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("desktop telemetry bay missing %q:\n%s", want, plain)
		}
	}
	if strings.Index(plain, "GEMINI") > strings.Index(plain, "CLAUDE / GPT-OSS") {
		t.Fatalf("expected GEMINI on left of CLAUDE / GPT-OSS on desktop telemetry bay:\n%s", plain)
	}
	wkRow, fhRow := -1, -1
	for i, r := range lines {
		pr := stripEscapes(r)
		if strings.Contains(pr, "ACCOUNTS ·") {
			break
		}
		if wkRow < 0 && strings.Contains(pr, "wk ") && strings.Contains(pr, "weekly") {
			wkRow = i
		}
		if fhRow < 0 && strings.Contains(pr, "5h ") && strings.Contains(pr, "4h 37m") {
			fhRow = i
		}
	}
	if wkRow < 0 || fhRow < 0 || wkRow >= fhRow {
		t.Fatalf("expected weekly rail above 5h rail (wkRow=%d, fhRow=%d):\n%s", wkRow, fhRow, plain)
	}
	if !strings.Contains(strings.Join(lines, "\n"), a.p.PanelBg) {
		t.Fatalf("telemetry bay missing PanelBg")
	}

	// Single-Line Tabular Account Ledger (GEMINI column left of CLAUDE / GPT)
	for _, want := range []string{
		"ACCOUNTS · 2", "/ filter",
		"ACCOUNT", "TIER", "GEMINI", "CLAUDE / GPT", "RESET", "STATE",
		"▎", "●", "○", "Ultra", "Pro", "active", "ready", "49%", "88%",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("desktop ledger missing %q:\n%s", want, plain)
		}
	}
	var ledgerHdr string
	for _, r := range lines {
		pr := stripEscapes(r)
		if strings.Contains(pr, "ACCOUNT") && strings.Contains(pr, "TIER") {
			ledgerHdr = pr
			break
		}
	}
	if ledgerHdr == "" || strings.Index(ledgerHdr, "GEMINI") > strings.Index(ledgerHdr, "CLAUDE / GPT") {
		t.Fatalf("expected GEMINI column before CLAUDE / GPT in ledger header (%q):\n%s", ledgerHdr, plain)
	}

	// Each account has its hitAccount target recorded and zero body repetition.
	if n := strings.Count(plain, "Build Sandbox"); n != 2 { // 1 in relay target + 1 in ledger row
		t.Fatalf("expected Build Sandbox once in relay + once in ledger (got %d):\n%s", n, plain)
	}
	hitEmails := map[string]bool{}
	for _, h := range state.hits {
		if h.kind == hitAccount {
			hitEmails[h.key] = true
		}
	}
	if !hitEmails["work@studio.dev"] || !hitEmails["sandbox@studio.dev"] {
		t.Fatalf("missing hitAccount entries: %+v", hitEmails)
	}
}

func TestHorizonV7CompactPane50x24MatchesMobileSpec(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	a, state := horizonApp()

	lines := a.tuiLines(state, 48, 24)
	if len(lines) != 24 {
		t.Fatalf("compact rows = %d, want 24", len(lines))
	}
	for i, row := range lines {
		if got := visibleWidth(row); got != 50 {
			t.Fatalf("compact row %d width = %d, want 50 (%q)", i, got, row)
		}
	}
	plain := stripEscapes(strings.Join(lines, "\n"))
	for _, want := range []string{
		"┗━●", "agy/swap", "L:EN",
		"Studio Primary", "Gem wk", "Gem 5h", "C/G wk", "C/G 5h", "49%",
		"ACCOUNTS · 2", "Quota left",
		"▎", "●", "○", "88%",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("compact 50x24 missing %q:\n%s", want, plain)
		}
	}
	if strings.Index(plain, "Gem wk") > strings.Index(plain, "C/G wk") {
		t.Fatalf("expected Gem wk before C/G wk in compact 50x24:\n%s", plain)
	}
}

func TestHorizonV7TelemetryBayShowsArgonVerifyAndStaleStates(t *testing.T) {
	a, state := horizonApp()
	// Verify account with URL must surface [w] without exposing https:// or re-auth.
	verAcc := Account{
		"email":       "verify@studio.dev",
		"name":        "Staging Pool",
		"eligibility": (&eligibilityError{Reason: "VALIDATION_REQUIRED", Message: "Verify", URL: "https://accounts.google.com/v"}).record(poolNow),
	}
	state.accounts.Set("verify@studio.dev", verAcc)
	state.selectedEmail = "verify@studio.dev"
	lines := a.tuiLines(state, 110, 34)
	plain := stripEscapes(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "[w]") || !strings.Contains(plain, "Verify") {
		t.Fatalf("expected [w] verification action in bay:\n%s", plain)
	}
	if strings.Contains(plain, "https://") || strings.Contains(plain, "re-auth") {
		t.Fatalf("telemetry bay leaked forbidden verify text:\n%s", plain)
	}

	// Argon 3-pool account shows all three pools on wide (112) and stage (80) widths.
	state.accounts.Set("argon@studio.dev", argonPoolAccount("Argon Pro", 0.25))
	state.selectedEmail = "argon@studio.dev"
	for _, sz := range [][2]int{{110, 34}, {78, 38}} {
		plain = stripEscapes(strings.Join(a.tuiLines(state, sz[0], sz[1]), "\n"))
		for _, want := range []string{"CLAUDE / GPT", "GEMINI", "ARGON"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("3-pool telemetry bay %dx%d missing %q:\n%s", sz[0]+2, sz[1], want, plain)
			}
		}
	}
}

func TestHorizonV7LanguageSwitcherAndMotionTogglePreserveLowercaseKeys(t *testing.T) {
	f := newCLIFixture(t, "work@studio.dev", "sandbox@studio.dev")
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	state := newTUIState(accounts, "")
	state.motionEnabled = true
	ctrl := &tuiController{
		app:               f.a,
		state:             state,
		invalidateRefresh: func() {},
		finish:            func() {},
		confirmSwitch:     func() {},
		startRefresh:      func(bool, bool) {},
	}
	noopArm := func() {}

	// Lowercase 'l' MUST keep opening Logout confirm dialog (not language switcher).
	ctrl.handleKeyEvent("l", "l", noopArm)
	if state.mode != tuiDialogOpen || state.dialog == nil || state.dialog.Kind != "logout" {
		t.Fatalf("lowercase l mode=%v dialog=%+v, want logout dialog", state.mode, state.dialog)
	}
	ctrl.handleKeyEvent("esc", "esc", noopArm)

	// Uppercase 'L' opens Display Language Switcher modal, down arrow live-previews Thai, Esc reverts.
	ctrl.handleKeyEvent("L", "l", noopArm)
	if state.mode != tuiLangPicker {
		t.Fatalf("uppercase L mode = %v, want tuiLangPicker", state.mode)
	}
	ctrl.handleKeyEvent("down", "down", noopArm)
	if state.lang != "th" {
		t.Fatalf("moving down in language picker did not live-preview th: got %q", state.lang)
	}
	state.modalOpenedAt = time.Time{} // settle modal opening transition for snapshot check
	lines := f.a.tuiLines(state, 110, 34)
	plain := stripEscapes(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "ภาษาที่แสดง") || !strings.Contains(plain, "ไทย · ภาษาไทย") {
		t.Fatalf("Thai live preview / modal content missing:\n%s", plain)
	}
	ctrl.handleKeyEvent("esc", "esc", noopArm)
	if state.mode != tuiBrowse || state.lang != "en" {
		t.Fatalf("esc did not revert language: mode=%v lang=%q", state.mode, state.lang)
	}

	// Uppercase 'L', down, Enter persists UI.Language="th" to settings.json.
	ctrl.handleKeyEvent("L", "l", noopArm)
	ctrl.handleKeyEvent("down", "down", noopArm)
	ctrl.handleKeyEvent("enter", "enter", noopArm)
	if state.mode != tuiBrowse || state.lang != "th" {
		t.Fatalf("enter did not commit th: mode=%v lang=%q", state.mode, state.lang)
	}
	saved, err := f.a.loadSettings()
	if err != nil || saved.UI.Language != "th" {
		t.Fatalf("settings.UI.Language = %q (err=%v), want th", saved.UI.Language, err)
	}

	// Uppercase 'M' toggles motion and persists UI.Motion; lowercase 'm' triggers Vault Migrate (suspended).
	ctrl.handleKeyEvent("M", "m", noopArm)
	if state.motionEnabled {
		t.Fatal("first uppercase M did not turn motion off")
	}
	saved, err = f.a.loadSettings()
	if err != nil || saved.UI.Motion != "off" {
		t.Fatalf("settings.UI.Motion = %q (err=%v), want off", saved.UI.Motion, err)
	}
	ctrl.handleKeyEvent("M", "m", noopArm)
	if !state.motionEnabled {
		t.Fatal("second uppercase M did not restore motion")
	}
	migrateCalled := false
	ctrl.suspendPause = func(func() int) int { migrateCalled = true; return 0 }
	ctrl.handleKeyEvent("m", "m", noopArm)
	if !migrateCalled {
		t.Fatal("lowercase m no longer invoked vault migrate")
	}
}

func TestHorizonV7DoctorTwoColumnContractPaletteAllLocalesAndSizes(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	a, state := horizonApp()
	state.settings = defaultSettings()
	state.settings.AutoSwap.Enabled = true

	// Add an account needing verification so Doctor shows the verify banner too.
	verAcc := Account{
		"email":       "staging@studio.dev",
		"name":        "Staging Pool",
		"eligibility": (&eligibilityError{Reason: "VALIDATION_REQUIRED", Message: "Verify", URL: "https://accounts.google.com/v"}).record(poolNow),
	}
	state.accounts.Set("staging@studio.dev", verAcc)
	state.view = tuiViewDoctor
	state.doctorChecks = []doctorCheck{
		{Name: "vault", Status: "ok", Message: "keychain sealed · 3 tokens"},
		{Name: "account", Status: "warning", Message: "staging@studio.dev pending verify"},
	}
	state.doctorHealthy = false

	docPlain := stripEscapes(strings.Join(a.tuiLines(state, 110, 34), "\n"))
	for _, want := range []string{
		"DOCTOR CHECKS", "RUNTIME & INTERFACE CONTRACT",
		"Motion", "Sync sweep", "Language", "GLYPH & SYMBOL KEY", "% quota left",
		"Fallback ASCII map", "Staging Pool", "staging@studio.dev",
	} {
		if !strings.Contains(docPlain, want) {
			t.Fatalf("Horizon v7 Doctor view missing %q:\n%s", want, docPlain)
		}
	}

	// Command Palette exposes [L] and [M] plus WellBg input well.
	state.view = tuiViewDashboard
	state.beginPalette()
	palLines := a.tuiLines(state, 110, 34)
	palPlain := stripEscapes(strings.Join(palLines, "\n"))
	if !strings.Contains(palPlain, "Display language") || !strings.Contains(palPlain, "Toggle subtle motion") {
		t.Fatalf("command palette missing Horizon v7 L/M actions:\n%s", palPlain)
	}
	if !strings.Contains(strings.Join(palLines, "\n"), a.p.WellBg) {
		t.Fatalf("command palette input well missing WellBg")
	}

	// Footer exposes Cobalt primary chips (Swap/Switch, ^K, L, M) and right motion/0fps status.
	state.mode = tuiBrowse
	footerPlain := stripEscapes(strings.Join(a.tuiLines(state, 110, 34)[30:], "\n"))
	for _, want := range []string{"0fps idle", "^K", "L", "M", "?", "q"} {
		if !strings.Contains(footerPlain, want) {
			t.Fatalf("footer missing %q:\n%s", want, footerPlain)
		}
	}

	// Render every supported locale across key sizes with exact frame width.
	for _, info := range tuiLangOrder {
		state.lang = info.Code
		for _, sz := range [][2]int{{112, 34}, {80, 24}, {50, 24}, {28, 12}} {
			for _, m := range []tuiMode{tuiBrowse, tuiPalette, tuiLangPicker} {
				state.mode = m
				frame := a.tuiLines(state, sz[0]-2, sz[1])
				if len(frame) != sz[1] {
					t.Fatalf("lang=%s mode=%d %dx%d: %d rows", info.Code, m, sz[0], sz[1], len(frame))
				}
				for r, line := range frame {
					if got := visibleWidth(line); got != sz[0] {
						t.Fatalf("lang=%s mode=%d %dx%d row %d width=%d: %q", info.Code, m, sz[0], sz[1], r, got, line)
					}
				}
			}
		}
	}
}

func TestHorizonV7VisualSnapshots(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	a, state := horizonApp()
	state.accounts.Set("argon@studio.dev", argonPoolAccount("Argon Lab", 0.25))
	verAcc := Account{
		"email":       "verify@studio.dev",
		"name":        "Verify Needed",
		"eligibility": (&eligibilityError{Reason: "VALIDATION_REQUIRED", Message: "Verify", URL: "https://accounts.google.com/v"}).record(poolNow),
	}
	state.accounts.Set("verify@studio.dev", verAcc)

	snap := func(title string, w, h int) {
		t.Helper()
		lines := a.tuiLines(state, w-2, h)
		if len(lines) != h {
			t.Fatalf("%s: got %d rows, want %d", title, len(lines), h)
		}
		for i, line := range lines {
			if got := visibleWidth(line); got != w {
				t.Fatalf("%s row %d width=%d, want %d", title, i, got, w)
			}
		}
		if testing.Verbose() {
			t.Logf("\n=== %s (%dx%d) ===\n%s", title, w, h, stripEscapes(strings.Join(lines, "\n")))
		}
	}

	snap("Desktop EN", 112, 34)
	state.lang = "th"
	snap("Desktop TH", 112, 34)
	state.lang = "en"
	snap("Compact Mobile Pane", 50, 24)
	state.beginLangPicker()
	state.modalOpenedAt = time.Time{}
	snap("Language Switcher", 112, 34)
	state.beginPalette()
	state.modalOpenedAt = time.Time{}
	snap("Command Palette", 112, 34)
	state.mode = tuiBrowse
	state.view = tuiViewDoctor
	state.doctorChecks = []doctorCheck{
		{Name: "vault", Status: "ok", Message: "keychain sealed · 4 tokens"},
		{Name: "account", Status: "warning", Message: "verify@studio.dev pending verify"},
	}
	state.doctorHealthy = false
	snap("Doctor 2-Column", 112, 34)
}

func TestHorizonV7GeminiLeftAndWeeklyTopWithMixedWindows(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	accounts := NewAccounts()
	acc := namedPoolAccount("Mixed Pool",
		poolGroup("third_party", "Claude and GPT models",
			poolBucket("weekly", 0.50, (5*24+21)*time.Hour)),
		poolGroup("gemini", "Gemini models",
			poolBucket("weekly", 0.51, (5*24+20)*time.Hour),
			poolBucket("5h", 0.79, time.Hour+38*time.Minute)))
	acc["email"] = "mixed@studio.dev"
	acc["plan"] = "Ultra"
	accounts.Set("mixed@studio.dev", acc)

	a := &Application{
		Version:     "2.28.0",
		p:           makePalette(true),
		color:       true,
		renderClock: func() time.Time { return poolNow },
	}
	state := newTUIState(accounts, "")
	state.active = "mixed@studio.dev"
	state.selectedEmail = "mixed@studio.dev"

	lines := a.tuiLines(state, 110, 34)
	plain := stripEscapes(strings.Join(lines, "\n"))

	if strings.Index(plain, "GEMINI") > strings.Index(plain, "CLAUDE / GPT-OSS") {
		t.Fatalf("expected GEMINI panel on left of CLAUDE / GPT-OSS:\n%s", plain)
	}
	wkRow, wkResetRow, fhRow := -1, -1, -1
	var acctRow string
	for i, r := range lines {
		pr := stripEscapes(r)
		if strings.Contains(pr, "wk ") && strings.Contains(pr, "51%") {
			wkRow = i
		}
		if strings.Contains(pr, "resets in 5d 20h") {
			wkResetRow = i
		}
		if strings.Contains(pr, "5h ") && strings.Contains(pr, "79%") {
			fhRow = i
		}
		if strings.Contains(pr, "Mixed Pool") && strings.Contains(pr, "active") {
			acctRow = pr
		}
	}
	if wkRow < 0 || wkResetRow <= wkRow || fhRow <= wkResetRow {
		t.Fatalf("expected Gemini wk row (%d) -> weekly reset (%d) -> 5h row (%d):\n%s", wkRow, wkResetRow, fhRow, plain)
	}
	if acctRow == "" || strings.Index(acctRow, "51%") > strings.Index(acctRow, "50%") {
		t.Fatalf("expected Gemini 51%% before C/G 50%% on ledger row %q", acctRow)
	}

	compactPlain := stripEscapes(strings.Join(a.tuiLines(state, 48, 24), "\n"))
	if !strings.Contains(compactPlain, "Gem wk") || !strings.Contains(compactPlain, "Gem 5h") ||
		!strings.Contains(compactPlain, "C/G wk") ||
		strings.Index(compactPlain, "Gem wk") > strings.Index(compactPlain, "C/G wk") ||
		!strings.Contains(compactPlain, "79%") {
		t.Fatalf("compact layout unexpected:\n%s", compactPlain)
	}
}

func assertNoBoldBoxDrawingGlyphs(t *testing.T, label string, lines []string) {
	t.Helper()
	for rowIdx, line := range lines {
		bold := false
		for i := 0; i < len(line); {
			if line[i] == '\x1b' && i+1 < len(line) && line[i+1] == '[' {
				end := strings.IndexByte(line[i+2:], 'm')
				if end >= 0 && strings.Trim(line[i+2:i+2+end], "0123456789;") == "" {
					params := strings.Split(line[i+2:i+2+end], ";")
					for p := 0; p < len(params); p++ {
						switch params[p] {
						case "38", "48":
							if p+1 < len(params) {
								switch params[p+1] {
								case "5":
									p += 2
								case "2":
									p += 4
								}
							}
						case "", "0", "22":
							bold = false
						case "1":
							bold = true
						}
					}
					i += 2 + end + 1
					continue
				}
			}
			r, size := utf8.DecodeRuneInString(line[i:])
			if bold && r >= 0x2500 && r <= 0x257F {
				t.Fatalf("%s row %d rendered box-drawing glyph %q (U+%04X) with SGR bold active: %q", label, rowIdx, r, r, line)
			}
			i += size
		}
	}
}

func TestHorizonV7BoxDrawingGlyphsNeverUseBold(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	a, state := horizonApp()

	assertNoBoldBoxDrawingGlyphs(t, "desktop idle", a.tuiLines(state, 110, 34))
	assertNoBoldBoxDrawingGlyphs(t, "stage 80x38", a.tuiLines(state, 78, 38))

	state.motionEnabled = true
	state.refreshing = true
	state.refreshStartedAt = poolNow
	a.renderClock = func() time.Time { return poolNow.Add(tuiRefreshSweep / 3) }
	assertNoBoldBoxDrawingGlyphs(t, "refresh shimmer", a.tuiLines(state, 110, 34))
}

func TestHorizonV7Compact50x24ShowsPerPool5hAndPreservesItWhenStale(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")

	accounts := NewAccounts()
	tase10 := namedPoolAccount("Tase 10",
		poolGroup("gemini", "Gemini models",
			poolBucket("weekly", 0.52, (6*24+6)*time.Hour+54*time.Minute),
			poolBucket("5h", 0.0, 20*time.Minute)),
		poolGroup("third_party", "Claude and GPT models",
			poolBucket("weekly", 0.0, (2*24+19)*time.Hour+49*time.Minute)))
	tase10["email"] = "tase10@studio.dev"
	tase10["plan"] = "Ultra"
	tase10["quota_snapshot"].(map[string]any)["observed_at"] = isoTime(poolNow.Add(-6 * time.Minute))
	accounts.Set("tase10@studio.dev", tase10)

	prod := namedPoolAccount("Prod. TasKy",
		poolGroup("gemini", "Gemini models",
			poolBucket("weekly", 0.64, 5*24*time.Hour),
			poolBucket("5h", 0.80, 4*time.Hour)),
		poolGroup("third_party", "Claude and GPT models",
			poolBucket("weekly", 0.90, 5*24*time.Hour)))
	prod["email"] = "tasekaya02@gmail.com"
	prod["plan"] = "Pro"
	accounts.Set("tasekaya02@gmail.com", prod)

	a := &Application{
		Version:     "3.0.0",
		p:           makePalette(true),
		color:       true,
		renderClock: func() time.Time { return poolNow },
	}
	state := newTUIState(accounts, "")
	state.active = "tasekaya02@gmail.com"
	state.selectedEmail = "tase10@studio.dev"

	lines := a.tuiLines(state, 48, 24)
	if len(lines) != 24 {
		t.Fatalf("compact rows = %d, want 24", len(lines))
	}
	for i, row := range lines {
		if got := visibleWidth(row); got != 50 {
			t.Fatalf("compact row %d width = %d, want 50 (%q)", i, got, row)
		}
	}
	plain := stripEscapes(strings.Join(lines, "\n"))
	for _, want := range []string{
		"× Tase 10", "6m ago",
		"Gem wk", "52%",
		"Gem 5h", "0%", "20m",
		"C/G wk", "C/G 5h",
		"back in 20m", "Auto-swap OFF",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("compact 50x24 stale 5h view missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "● Tase 10") {
		t.Fatalf("non-active selected account header must not draw active dot ●:\n%s", plain)
	}
	assertNoBoldBoxDrawingGlyphs(t, "compact 50x24 5h", lines)

	// Tight 28x12 must surface the limiting 5h window (0% 20m) instead of weekly 52%.
	tight := stripEscapes(strings.Join(a.tuiLines(state, 26, 12), "\n"))
	if !strings.Contains(tight, "Gem 5h") {
		t.Fatalf("tight 28x12 must show limiting Gem 5h window:\n%s", tight)
	}

	// All 5 locales maintain exact frame width on 50x24 and 28x12.
	for _, info := range tuiLangOrder {
		state.lang = info.Code
		for _, sz := range [][2]int{{50, 24}, {28, 12}} {
			frame := a.tuiLines(state, sz[0]-2, sz[1])
			for r, line := range frame {
				if got := visibleWidth(line); got != sz[0] {
					t.Fatalf("lang=%s %dx%d row %d width=%d, want %d: %q", info.Code, sz[0], sz[1], r, got, sz[0], line)
				}
			}
		}
	}
}

func TestHorizonV7ShortDesktop80x24ShowsBothWeeklyAnd5h(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")

	accounts := NewAccounts()
	acc := namedPoolAccount("Tase 10",
		poolGroup("gemini", "Gemini models",
			poolBucket("weekly", 0.52, (6*24+6)*time.Hour),
			poolBucket("5h", 0.0, 20*time.Minute)),
		poolGroup("third_party", "Claude and GPT models",
			poolBucket("weekly", 0.80, 3*24*time.Hour),
			poolBucket("5h", 0.45, 3*time.Hour+10*time.Minute)))
	acc["email"] = "tase10@studio.dev"
	acc["plan"] = "Ultra"
	accounts.Set("tase10@studio.dev", acc)

	a := &Application{
		Version:     "3.0.0",
		p:           makePalette(true),
		color:       true,
		renderClock: func() time.Time { return poolNow },
	}
	state := newTUIState(accounts, "")
	state.active = "tase10@studio.dev"
	state.selectedEmail = "tase10@studio.dev"

	lines := a.tuiLines(state, 78, 24)
	if len(lines) != 24 {
		t.Fatalf("80x24 rows = %d, want 24", len(lines))
	}
	for i, row := range lines {
		if got := visibleWidth(row); got != 80 {
			t.Fatalf("80x24 row %d width = %d, want 80 (%q)", i, got, row)
		}
	}
	plain := stripEscapes(strings.Join(lines, "\n"))
	for _, want := range []string{"wk", "52%", "5h", "0%", "20m", "80%", "45%"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("short desktop 80x24 bay missing %q:\n%s", want, plain)
		}
	}
	assertNoBoldBoxDrawingGlyphs(t, "short desktop 80x24", lines)
}

func TestHorizonV7SinglePoolGeminiOnlyAndDisabledCatalogHint(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")

	accounts := NewAccounts()
	acc := namedPoolAccount("Tase 05",
		poolGroup("gemini", "Gemini models",
			poolBucket("weekly", 0.73, (6*24+3)*time.Hour)))
	acc["email"] = "tase05@studio.dev"
	acc["plan"] = "Pro"
	seedModelCatalog(acc,
		[]string{"gemini-3-flash"},
		[]string{"claude-opus-5-5", "claude-sonnet-5-5", "gemini-4-carbon", "gemini-4-neon"},
		poolNow)
	accounts.Set("tase05@studio.dev", acc)

	a := &Application{
		Version:     "3.0.0",
		p:           makePalette(true),
		color:       true,
		renderClock: func() time.Time { return poolNow },
	}
	state := newTUIState(accounts, "")
	state.selectedEmail = "tase05@studio.dev"

	for _, sz := range [][2]int{{110, 34}, {80, 24}} {
		lines := a.tuiLines(state, sz[0]-2, sz[1])
		for i, row := range lines {
			if got := visibleWidth(row); got != sz[0] {
				t.Fatalf("%dx%d row %d width = %d, want %d (%q)", sz[0], sz[1], i, got, sz[0], row)
			}
		}
		plain := stripEscapes(strings.Join(lines, "\n"))
		if !strings.Contains(plain, "gem·ltd") {
			t.Fatalf("%dx%d ledger must label restricted single-pool Gemini account as 'gem·ltd':\n%s", sz[0], sz[1], plain)
		}
		if !strings.Contains(plain, "models: 3-flash only") {
			t.Fatalf("%dx%d telemetry bay missing positive-first Gemini model hint:\n%s", sz[0], sz[1], plain)
		}
		if !strings.Contains(plain, "Not included in plan") || !strings.Contains(plain, "no opus-5-5, sonnet-5-5") {
			t.Fatalf("%dx%d telemetry bay missing muted 3P exclusion column:\n%s", sz[0], sz[1], plain)
		}
	}

	cli := accountStatus(acc, palette{}, poolNow)
	if !strings.Contains(cli, "models: 3-flash only") {
		t.Fatalf("CLI accountStatus missing positive-first model hint: %q", cli)
	}
}

func TestKeyboard100PercentNavigationAcrossAllSixViewsAndModals(t *testing.T) {
	f := newCLIFixture(t, "work@studio.dev", "sandbox@studio.dev")
	accounts, err := f.a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	state := newTUIState(accounts, "work@studio.dev")
	state.backupPath = filepath.Join(t.TempDir(), "backup.json")
	var startedJobs []string
	ctrl := &tuiController{
		app:               f.a,
		state:             state,
		ctx:               context.Background,
		invalidateRefresh: func() {},
		finish:            func() {},
		confirmSwitch:     func() {},
		startRefresh:      func(bool, bool) {},
		startJob: func(kind, label string, work func(context.Context) tuiJobResult) {
			startedJobs = append(startedJobs, kind)
			if kind == "doctor" {
				state.doctorHealthy = true
				state.doctorChecks = []doctorCheck{{Name: "vault", Status: "ok", Message: "ready"}}
				return
			}
			if work != nil {
				res := work(context.Background())
				if res.message != "" {
					state.message = res.message
				}
			}
		},
	}
	noopArm := func() {}

	// 1. Tab cycles cleanly through all 6 views and back, auto-running Doctor.
	wantOrder := []tuiView{
		tuiViewProfiles,
		tuiViewHistory,
		tuiViewSettings,
		tuiViewDoctor,
		tuiViewBackup,
		tuiViewDashboard,
	}
	for _, want := range wantOrder {
		ctrl.handleKeyEvent("tab", "tab", noopArm)
		if state.view != want {
			t.Fatalf("Tab -> view %v, want %v", state.view, want)
		}
	}
	if len(state.doctorChecks) == 0 || !strings.Contains(strings.Join(startedJobs, ","), "doctor") {
		t.Fatalf("expected cycling into Doctor view to auto-run doctor checks (jobs=%v checks=%d)", startedJobs, len(state.doctorChecks))
	}

	// Shift-Tab cycles backward into Backup.
	ctrl.handleKeyEvent("shift-tab", "shift-tab", noopArm)
	if state.view != tuiViewBackup {
		t.Fatalf("Shift-Tab from Dashboard -> view %v, want Backup", state.view)
	}

	// 2. Backup view: Up/Down/Home/End + Enter opens form; Ctrl+S submits form.
	ctrl.handleKeyEvent("down", "down", noopArm)
	if state.backupIndex != 1 {
		t.Fatalf("Backup down -> index %d, want 1", state.backupIndex)
	}
	ctrl.handleKeyEvent("end", "end", noopArm)
	if state.backupIndex != 3 {
		t.Fatalf("Backup end -> index %d, want 3", state.backupIndex)
	}
	ctrl.handleKeyEvent("home", "home", noopArm)
	if state.backupIndex != 0 {
		t.Fatalf("Backup home -> index %d, want 0", state.backupIndex)
	}
	ctrl.handleKeyEvent("enter", "enter", noopArm)
	if state.mode != tuiForm || state.form == nil {
		t.Fatalf("Backup Enter did not open export form: mode=%v form=%v", state.mode, state.form)
	}
	ctrl.handleKeyEvent("ctrl-s", "ctrl-s", noopArm)
	if state.mode != tuiBrowse {
		t.Fatalf("Ctrl+S did not submit/close form: mode=%v msg=%q", state.mode, state.message)
	}

	// 3. Profiles -> pressing 'b' jumps to Backup view.
	ctrl.setView(tuiViewProfiles)
	ctrl.handleKeyEvent("b", "b", noopArm)
	if state.view != tuiViewBackup {
		t.Fatalf("pressing 'b' in Profiles -> view %v, want Backup", state.view)
	}

	// 4. Doctor: Down -> Enter toggles Motion; 'w' triggers verification notice cleanly.
	ctrl.setView(tuiViewDoctor)
	state.motionEnabled = true
	ctrl.handleKeyEvent("down", "down", noopArm)
	if state.doctorIndex != 1 {
		t.Fatalf("Doctor down -> index %d, want 1", state.doctorIndex)
	}
	ctrl.handleKeyEvent("enter", "enter", noopArm)
	if state.motionEnabled {
		t.Fatal("Doctor Enter on M Motion did not toggle motionEnabled off")
	}
	ctrl.handleKeyEvent("w", "w", noopArm)
	if !strings.Contains(state.message, "verification") {
		t.Fatalf("Doctor 'w' message = %q, want verification status", state.message)
	}

	// 5. Settings: index 1 opens LangPicker, index 2 opens settings form; Esc cancels back.
	ctrl.setView(tuiViewSettings)
	ctrl.handleKeyEvent("down", "down", noopArm)
	if state.settingsIndex != 1 {
		t.Fatalf("Settings down -> index %d, want 1", state.settingsIndex)
	}
	ctrl.handleKeyEvent("enter", "enter", noopArm)
	if state.mode != tuiLangPicker {
		t.Fatalf("Settings index 1 Enter did not open LangPicker: mode=%v", state.mode)
	}
	ctrl.handleKeyEvent("esc", "esc", noopArm)
	if state.mode != tuiBrowse || state.view != tuiViewSettings {
		t.Fatalf("LangPicker Esc did not return to Settings: mode=%v view=%v", state.mode, state.view)
	}
	ctrl.handleKeyEvent("down", "down", noopArm)
	if state.settingsIndex != 2 {
		t.Fatalf("Settings second down -> index %d, want 2", state.settingsIndex)
	}
	ctrl.handleKeyEvent("enter", "enter", noopArm)
	if state.mode != tuiForm || state.form == nil {
		t.Fatalf("Settings index 2 Enter did not open form: mode=%v", state.mode)
	}
	ctrl.handleKeyEvent("esc", "esc", noopArm)
	if state.mode != tuiBrowse || state.view != tuiViewSettings {
		t.Fatalf("Form Esc did not return to Settings: mode=%v view=%v", state.mode, state.view)
	}

	// 6. Palette & LangPicker support Tab / Shift-Tab navigation.
	ctrl.handleKeyEvent("ctrl-k", "ctrl-k", noopArm)
	if state.mode != tuiPalette {
		t.Fatalf("Ctrl+K did not open Palette: mode=%v", state.mode)
	}
	ctrl.handleKeyEvent("tab", "tab", noopArm)
	if state.paletteIndex != 1 {
		t.Fatalf("Palette Tab -> index %d, want 1", state.paletteIndex)
	}
	ctrl.handleKeyEvent("shift-tab", "shift-tab", noopArm)
	if state.paletteIndex != 0 {
		t.Fatalf("Palette Shift-Tab -> index %d, want 0", state.paletteIndex)
	}
	ctrl.handleKeyEvent("esc", "esc", noopArm)

	ctrl.handleKeyEvent("L", "l", noopArm)
	if state.mode != tuiLangPicker {
		t.Fatalf("L did not open LangPicker: mode=%v", state.mode)
	}
	ctrl.handleKeyEvent("tab", "tab", noopArm)
	if state.langIndex != 1 {
		t.Fatalf("LangPicker Tab -> index %d, want 1", state.langIndex)
	}
	ctrl.handleKeyEvent("shift-tab", "shift-tab", noopArm)
	if state.langIndex != 0 {
		t.Fatalf("LangPicker Shift-Tab -> index %d, want 0", state.langIndex)
	}
	ctrl.handleKeyEvent("esc", "esc", noopArm)
}

func TestHorizonTabularHeaderMatchesScrolledRowWidth(t *testing.T) {
	accounts := NewAccounts()
	for i := 0; i < 12; i++ {
		email := string(rune('a'+i)) + "@studio.dev"
		acc := namedPoolAccount("Acct "+string(rune('A'+i)),
			poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.9, 48*time.Hour)),
			poolGroup("third_party", "Claude and GPT models", poolBucket("5h", 0.8, 3*time.Hour)))
		acc["email"] = email
		accounts.Set(email, acc)
	}
	a := &Application{
		Version:     "3.0.0",
		p:           makePalette(false),
		color:       false,
		renderClock: func() time.Time { return poolNow },
	}
	if aAcc, ok := accounts.Get("a@studio.dev"); ok {
		aAcc["eligibility"] = map[string]any{
			"state":  "verify_required",
			"reason": "verification",
			"url":    "https://accounts.google.com/verify",
		}
		accounts.Set("a@studio.dev", aAcc)
	}
	state := newTUIState(accounts, "")
	state.active = "a@studio.dev"
	state.selectedEmail = "a@studio.dev"
	state.doctorChecks = []doctorCheck{{Name: "auth", Status: "warning", Message: "Needs check"}}

	rows, hits, rowW := a.tuiHorizonTabularRowsHitsWidth(state, 90, 4, true)
	if len(rows) != 4 || len(hits) != 4 || rowW != 88 {
		t.Fatalf("scrolled ledger rows=%d hits=%d rowW=%d, want 4/4/88", len(rows), len(hits), rowW)
	}
	hdr := stripEscapes(a.tuiHorizonLedgerColumnHeaders("en", rowW, tuiLedgerLongestEmail(state), tuiLedgerHasWideTier(state)))
	if visibleWidth(hdr) > rowW {
		t.Fatalf("ledger header width = %d > rowW=%d: %q", visibleWidth(hdr), rowW, hdr)
	}

	// Form truncation with long value/help fits inside narrow rowW.
	state.form = &tuiFormState{
		Title: "Long Form",
		Fields: []tuiFormField{{
			Key:   "very_long_field_key",
			Label: "Very Long Field Label",
			Value: strings.Repeat("x", 90),
			Help:  strings.Repeat("h", 90),
		}},
	}
	formLines, _ := a.tuiFormContent(state, 46, 12)
	maxFormW := maxInt(16, minInt(64, maxInt(18, 46-8))-2)
	for i, ln := range formLines {
		if w := visibleWidth(stripEscapes(ln)); w > maxFormW {
			t.Fatalf("form line %d width=%d > %d: %q", i, w, maxFormW, ln)
		}
	}

	// Palette overlay fits within maxRows cleanly.
	palLines := a.tuiPaletteContent(state, 80, 10)
	if len(palLines) > 10 {
		t.Fatalf("palette len=%d > maxRows=10", len(palLines))
	}

	// Compact bay and Doctor view respect border subtraction when PanelBg == "".
	bay := a.tuiHorizonCompactBay(state, 48, 6)
	if len(bay) > 6 {
		t.Fatalf("compact bay height=%d > 6", len(bay))
	}
	for i, ln := range bay {
		if w := visibleWidth(stripEscapes(ln)); w > 48 {
			t.Fatalf("compact bay line %d width=%d > 48: %q", i, w, ln)
		}
	}
	docLines, _ := a.tuiDoctorViewContent(state, 90, 24)
	for i, ln := range docLines {
		if w := visibleWidth(stripEscapes(ln)); w > 90 {
			t.Fatalf("doctor line %d width=%d > 90: %q", i, w, ln)
		}
	}
}
