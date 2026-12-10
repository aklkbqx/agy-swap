package app

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func selectionState() (*Application, *tuiState) {
	a := rowsApp()
	state := rowsState(map[string]Account{
		"alpha@example.invalid": namedPoolAccount("Alpha User",
			poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.9, 100*time.Hour)),
			poolGroup("third_party", "Claude and GPT models", poolBucket("weekly", 1.0, 100*time.Hour))),
		"beta@example.invalid": namedPoolAccount("Beta User",
			poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.5, 100*time.Hour)),
			poolGroup("third_party", "Claude and GPT models", poolBucket("weekly", 1.0, 100*time.Hour))),
	}, "alpha@example.invalid", "beta@example.invalid")
	state.selectedEmail = "beta@example.invalid"
	return a, state
}

func TestTheSelectedBlockCarriesAnAccentBarOnEveryLine(t *testing.T) {
	a, state := selectionState()
	selected := a.tuiAccountBlock(a.tuiAccountView(state, "beta@example.invalid", poolNow), state, 60, 2)
	for i, line := range selected {
		if !strings.HasPrefix(line, tuiSelectionBar) {
			t.Fatalf("selected line %d does not start with the accent bar: %q", i, line)
		}
	}
	other := a.tuiAccountBlock(a.tuiAccountView(state, "alpha@example.invalid", poolNow), state, 60, 2)
	for i, line := range other {
		if strings.Contains(line, tuiSelectionBar) {
			t.Fatalf("unselected line %d has the accent bar: %q", i, line)
		}
	}
	one := a.tuiAccountBlock(a.tuiAccountView(state, "beta@example.invalid", poolNow), state, 60, 1)
	if !strings.HasPrefix(one[0], tuiSelectionBar) {
		t.Fatalf("one-line row = %q", one[0])
	}
}

// The surfaces are one ramp of cool grays from the black body up: bars and
// cards, then the selection tint, then key chips and quiet lines, each a
// clear step lighter than the one below it.
func TestTheGraysAreOneRampAboveABlackBody(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	p := makePalette(true)
	rgb := func(code string) [3]int {
		var c [3]int
		if _, err := fmt.Sscanf(code[strings.Index(code, ";2;")+3:], "%d;%d;%dm", &c[0], &c[1], &c[2]); err != nil {
			t.Fatalf("%q is not a truecolor code: %v", code, err)
		}
		return c
	}
	body, bar, panel, sel, key, track := rgb(p.BodyBg), rgb(p.BarBg), rgb(p.PanelBg), rgb(p.SelectBg), rgb(p.KeyBg), rgb(p.Track)
	if body[0]+body[1]+body[2] > 60 {
		t.Fatalf("the body is not obsidian dark: %v", body)
	}
	if p.StatBg == "" || p.WellBg == "" || p.BorderStrong == "" || p.ArchLeft == "" || p.Peak == "" || p.Shimmer == "" {
		t.Fatalf("Horizon v7 palette fields missing: %+v", p)
	}
	if p.Blue != "\x1b[38;2;91;155;255m" || p.BodyBg != "\x1b[48;2;13;16;23m" || p.StatBg != "\x1b[48;2;10;13;19m" {
		t.Fatalf("Horizon v7 TrueColor hex mismatch: Blue=%q BodyBg=%q StatBg=%q", p.Blue, p.BodyBg, p.StatBg)
	}
	if bar != panel {
		t.Fatalf("bars %v and cards %v are one surface", bar, panel)
	}
	for _, step := range [][2][3]int{{body, bar}, {bar, sel}, {sel, key}} {
		if lo, hi := step[0], step[1]; hi[0]+hi[1]+hi[2] < lo[0]+lo[1]+lo[2]+24 {
			t.Fatalf("%v is not a clear step above %v", hi, lo)
		}
	}
	for _, c := range [][3]int{bar, sel, key, track} {
		if c[2] < c[1] || c[1] < c[0] {
			t.Fatalf("%v is not a cool gray (blue ≥ green ≥ red)", c)
		}
	}
	clearTrueColorEnv(t)
	t.Setenv("TERM", "xterm-256color")
	p = makePalette(true)
	if p.BodyBg == "" || p.StatBg == "" || p.WellBg == "" ||
		p.StatBg == p.BodyBg || p.BodyBg == p.BarBg || p.BarBg == p.SelectBg || p.SelectBg == p.KeyBg {
		t.Fatalf("256-colour ramp collapses: well=%q stat=%q body=%q bar=%q sel=%q key=%q",
			p.WellBg, p.StatBg, p.BodyBg, p.BarBg, p.SelectBg, p.KeyBg)
	}
}

func TestTheBodyIsPaintedBlackEdgeToEdge(t *testing.T) {
	a, state := barApp()
	a.p.BodyBg = "\x1b[48;5;232m"
	lines := a.tuiLines(state, 98, 40)
	for i, line := range lines {
		if !strings.HasPrefix(line, "\x1b[48;") {
			t.Fatalf("row %d does not start with explicit background: %q", i, line)
		}
		if strings.Contains(line, "\x1b[49m") {
			t.Fatalf("row %d leaked default bg reset: %q", i, line)
		}
		rest := strings.TrimSuffix(line, "\x1b[0m")
		for j := strings.Index(rest, "\x1b[0m"); j >= 0; j = strings.Index(rest, "\x1b[0m") {
			rest = rest[j+len("\x1b[0m"):]
			if !strings.HasPrefix(rest, "\x1b[48;") {
				t.Fatalf("row %d drops back to the terminal colour after a reset: %q", i, line)
			}
		}
	}
}

func TestDialogSlidingButtonsKeepPanelBg(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  string
	}{
		{name: "truecolor", env: "truecolor"},
		{name: "256color", env: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearTrueColorEnv(t)
			t.Setenv("NO_COLOR", "")
			t.Setenv("TERM", "xterm-256color")
			if tc.env != "" {
				t.Setenv("COLORTERM", tc.env)
			}
			a, state := selectionState()
			a.p = makePalette(true)
			a.color = true
			state.motionEnabled = true
			state.openDialog(confirmDialog("switch", "beta@example.invalid", "Beta User"))
			state.modalOpenedAt = time.Time{}
			// Trigger mid-flight tuiSlidingButtons via chosen=0.5 (dialog:switch from 1 -> 0).
			d := state.dialog
			d.Index = 0
			_ = state.follow("dialog:switch", 1, tuiMotionSlide, poolNow)
			a.renderClock = func() time.Time { return poolNow.Add(tuiMotionSlide / 2) }

			lines := a.tuiLines(state, 98, 34)
			for i, line := range lines {
				if strings.Contains(line, "\x1b[49m") {
					t.Fatalf("row %d leaked \\x1b[49m during sliding buttons: %q", i, line)
				}
				if strings.Contains(stripEscapes(line), "Switch") && strings.Contains(stripEscapes(line), "Cancel") {
					// Inside the modal border, button spacing must stay on PanelBg (not punched to BodyBg).
					if strings.Contains(line, a.p.BodyBg+"  ") && strings.Contains(line, a.p.PanelBg) {
						_, inside, _ := strings.Cut(line, a.p.PanelBg)
						if idx := strings.Index(inside, a.p.BodyBg); idx >= 0 && strings.Contains(inside[idx:], a.p.PanelBg) {
							t.Fatalf("dialog button row %d punched BodyBg hole inside PanelBg: %q", i, line)
						}
					}
				}
			}
		})
	}
}

func hasExplicitForegroundForSubstring(line, target string) bool {
	idx := strings.Index(stripEscapes(line), target)
	if idx < 0 {
		return false
	}
	fg := ""
	byteIdx := 0
	for len(line) > 0 {
		if size := ansiPrefixLen(line); size > 0 {
			code := line[:size]
			switch {
			case code == "\x1b[0m" || code == "\x1b[m" || code == "\x1b[39m":
				fg = ""
			case strings.HasPrefix(code, "\x1b[38;"):
				fg = code
			case len(code) >= 4 && code[0] == '\x1b' && code[1] == '[':
				inner := code[2 : len(code)-1]
				if len(inner) == 2 && ((inner[0] == '3' && inner[1] >= '0' && inner[1] <= '7') || (inner[0] == '9' && inner[1] >= '0' && inner[1] <= '7')) {
					fg = code
				}
			}
			line = line[size:]
			continue
		}
		if byteIdx >= idx {
			return fg != ""
		}
		_, size := utf8.DecodeRuneInString(line)
		byteIdx += size
		line = line[size:]
	}
	return false
}

func TestHorizonChromeUsesExplicitFgAndNoLegacyOrange(t *testing.T) {
	clearTrueColorEnv(t)
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	p := makePalette(true)
	a := &Application{Version: "3.0.2", p: p, color: true, renderClock: func() time.Time { return poolNow }}

	// Empty state welcome copy must have explicit FG and zero p.Orange.
	emptyState := newTUIState(NewAccounts(), "")
	welcome := a.tuiLines(emptyState, 98, 34)
	welcomeJoined := strings.Join(welcome, "\n")
	if strings.Contains(welcomeJoined, p.Orange) {
		t.Fatalf("welcome screen emitted legacy p.Orange")
	}
	for _, sub := range []string{"No saved accounts yet.", "to sign in", "Your tokens go to a private local vault"} {
		found := false
		for _, line := range welcome {
			if strings.Contains(stripEscapes(line), sub) {
				found = true
				if !hasExplicitForegroundForSubstring(line, sub) {
					t.Fatalf("welcome text %q missing explicit foreground color: %q", sub, line)
				}
			}
		}
		if !found {
			t.Fatalf("welcome text %q not found", sub)
		}
	}

	// Help lines, dialog lines, form lines, and subviews must have explicit FG and zero p.Orange.
	helpLines := a.tuiHelpLines(80)
	if !hasExplicitForegroundForSubstring(helpLines[4], "KEYBOARD GUIDE") || !hasExplicitForegroundForSubstring(helpLines[5], "Move through accounts") {
		t.Fatalf("help lines missing explicit foreground color: %q / %q", helpLines[4], helpLines[5])
	}

	d := confirmDialog("switch", "work@studio.dev", "Studio")
	dlgLines := a.tuiDialogLines(&d)
	if !hasExplicitForegroundForSubstring(dlgLines[0], "Switch to Studio") || !hasExplicitForegroundForSubstring(dlgLines[2], "Antigravity will use") {
		t.Fatalf("dialog lines missing explicit foreground color: %q / %q", dlgLines[0], dlgLines[2])
	}

	emptyState.form = &tuiFormState{Title: "Add Profile", Fields: []tuiFormField{{Label: "Name", Value: "work"}}}
	formLines := a.tuiFormLines(emptyState, 80)
	if strings.Contains(strings.Join(formLines, "\n"), p.Orange) {
		t.Fatalf("form lines emitted legacy p.Orange")
	}
	if !hasExplicitForegroundForSubstring(formLines[0], "Add Profile") || !hasExplicitForegroundForSubstring(formLines[2], "work") {
		t.Fatalf("form lines missing explicit foreground color: %#v", formLines)
	}

	emptyState.settingsLoaded = true
	profRows := a.tuiProfileViewRows(emptyState, 80, 20)
	if len(profRows) < 3 || !hasExplicitForegroundForSubstring(profRows[2], stripEscapes(profRows[2])) {
		t.Fatalf("profiles subview prompt missing explicit foreground: %#v", profRows)
	}
	for _, check := range []struct {
		name  string
		lines []string
		sub   string
	}{
		{name: "profiles", lines: profRows, sub: "No profiles yet."},
		{name: "history", lines: a.tuiHistoryViewRows(emptyState, 80, 20), sub: "History is written"},
		{name: "settings", lines: a.tuiSettingsViewRows(emptyState, 80, 20), sub: "Policy"},
		{name: "backup", lines: a.tuiBackupViewRows(emptyState, 80, 20), sub: "Export a metadata-only"},
	} {
		found := false
		for _, line := range check.lines {
			if strings.Contains(stripEscapes(line), check.sub) {
				found = true
				if !hasExplicitForegroundForSubstring(line, check.sub) {
					t.Fatalf("%s subview line missing explicit foreground for %q: %q", check.name, check.sub, line)
				}
			}
		}
		if !found {
			t.Fatalf("%s subview missing %q", check.name, check.sub)
		}
	}

	emptyState.dragging = true
	if got := a.tuiGripColor(emptyState, hitRule); got == p.Orange {
		t.Fatalf("tuiGripColor returned legacy p.Orange when dragging")
	}
}

func TestTheAccentBarHasAnASCIIStandIn(t *testing.T) {
	if got := asciiLine(tuiSelectionBar + " Beta"); got != "> Beta" {
		t.Fatalf("ascii = %q", got)
	}
}

func activeColorApp() *Application {
	a := rowsApp()
	// Real escape codes, so the row widths are measured as on a terminal.
	a.p = palette{Green: "\x1b[32m", Yellow: "\x1b[33m", Orange: "\x1b[31m", Blue: "\x1b[34m", White: "\x1b[37m", Bold: "\x1b[1m", Reset: "\x1b[0m"}
	return a
}

// Green, yellow and red say how much quota is left; the active account is
// marked in blue so it never reads as a quota state.
func TestTheActiveAccountIsMarkedInBlueNotTheQuotaGreen(t *testing.T) {
	a, state := selectionState()
	a.p = activeColorApp().p
	state.active = "alpha@example.invalid"
	block := a.tuiAccountBlock(a.tuiAccountView(state, "alpha@example.invalid", poolNow), state, 70, 2)
	ready := "\x1b[32m\x1b[1mREADY" // the status word may be green; the rest may not
	identity, _, found := strings.Cut(block[0], ready)
	if !found {
		t.Fatalf("no READY on the active row: %q", block[0])
	}
	for _, want := range []string{"\x1b[34m●\x1b[0m", "\x1b[1m\x1b[37mAlpha User\x1b[0m", "\x1b[34m\x1b[1mACTIVE\x1b[0m"} {
		if !strings.Contains(identity, want) {
			t.Fatalf("active identity %q is missing %q", identity, want)
		}
	}
	if strings.Contains(identity, "\x1b[32m") {
		t.Fatalf("the active marker uses the quota green: %q", identity)
	}
	other := a.tuiAccountBlock(a.tuiAccountView(state, "beta@example.invalid", poolNow), state, 70, 2)
	if strings.Contains(other[0], "ACTIVE") || strings.Contains(other[0], "\x1b[34m●") {
		t.Fatalf("inactive identity line = %q", other[0])
	}
	if header := a.tuiActiveLine(state, 98); !strings.Contains(header, "\x1b[34m●\x1b[0m") || strings.Contains(header, "\x1b[32m●") {
		t.Fatalf("header = %q", header)
	}
}

func TestTheActiveWordGivesWayBeforeTheName(t *testing.T) {
	a, state := selectionState()
	state.active = "alpha@example.invalid"
	wide := a.tuiAccountBlock(a.tuiAccountView(state, "alpha@example.invalid", poolNow), state, 80, 1)[0]
	if !strings.Contains(wide, "Alpha User ACTIVE") {
		t.Fatalf("wide one-line row = %q", wide)
	}
	narrow := a.tuiAccountBlock(a.tuiAccountView(state, "alpha@example.invalid", poolNow), state, 26, 1)[0]
	if strings.Contains(narrow, "ACTIVE") || !strings.Contains(narrow, "Alpha") || visibleWidth(narrow) != 26 {
		t.Fatalf("narrow one-line row = %q", narrow)
	}
}
