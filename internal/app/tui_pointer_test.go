package app

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// pointerRig drives tuiPointer the way the TUI loop does and records the keys
// a click presses.
type pointerRig struct {
	a       *Application
	state   *tuiState
	ptr     *tuiPointerState
	pressed []string
	clock   time.Time
}

func newPointerRig(a *Application, state *tuiState) *pointerRig {
	r := &pointerRig{a: a, state: state, clock: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	var dragging bool
	var thumb string
	var grab, thumbTop, lastCol, lastRow int
	var lastTime time.Time
	r.ptr = &tuiPointerState{
		dragging: &dragging, thumb: &thumb, grab: &grab, thumbTop: &thumbTop,
		lastTime: &lastTime, lastCol: &lastCol, lastRow: &lastRow,
		press:         func(key string) { r.pressed = append(r.pressed, key) },
		confirmSwitch: func() { r.pressed = append(r.pressed, "switch") },
		now:           func() time.Time { return r.clock },
	}
	r.draw()
	return r
}

func (r *pointerRig) draw() []string {
	return r.a.tuiLines(r.state, r.state.width-2, r.state.height)
}

// at sends a pointer event at a frame line and column.
func (r *pointerRig) at(action string, line, x int) bool {
	_, left := tuiFrameBox(r.state.width)
	return r.a.tuiPointer(r.state, fmt.Sprintf("mouse:%s:%d:%d", action, x+1+left, line+1), r.ptr)
}

// find is the first target of a kind (and key, when given).
func (r *pointerRig) find(t *testing.T, kind tuiHitKind, key string) tuiHit {
	t.Helper()
	for _, h := range r.state.hits {
		if h.kind == kind && (key == "" || h.key == key) {
			return h
		}
	}
	t.Fatalf("no target of kind %d key %q among %+v", kind, key, r.state.hits)
	return tuiHit{}
}

func wideRig() *pointerRig {
	a, state := listApp()
	a.p.KeyBg, a.p.BarBg, a.p.Track, a.p.Backdrop = "\x1b[48;5;238m", "\x1b[48;5;234m", "\x1b[38;5;238m", "\x1b[38;5;240m"
	state.motionEnabled = false
	state.width, state.height = 140, 40
	return newPointerRig(a, state)
}

func TestTheMoveReportDecodesAsAPointerMove(t *testing.T) {
	if got := decodeCSI([]byte("<35;10;5M")); got != "mouse:move:10:5" {
		t.Fatalf("motion with no button = %q", got)
	}
	if got := decodeCSI([]byte("<32;10;5M")); got != "mouse:drag:10:5" {
		t.Fatalf("motion with the left button = %q", got)
	}
}

func TestClickingAnAccountSelectsItAndASecondClickSwitches(t *testing.T) {
	r := wideRig()
	hit := r.find(t, hitAccount, "c@example.invalid")
	r.at("down", hit.top, hit.left+3)
	if r.state.selectedEmail != "c@example.invalid" || len(r.pressed) != 0 {
		t.Fatalf("selected %q, pressed %v", r.state.selectedEmail, r.pressed)
	}
	r.clock = r.clock.Add(200 * time.Millisecond)
	r.at("down", hit.top, hit.left+3)
	if strings.Join(r.pressed, ",") != "switch" {
		t.Fatalf("a second click pressed %v, want a switch", r.pressed)
	}
}

func TestHoverTintsTheAccountWithoutSelectingIt(t *testing.T) {
	r := wideRig()
	hit := r.find(t, hitAccount, "c@example.invalid")
	if !r.at("move", hit.top, hit.left+3) {
		t.Fatal("moving onto an account must redraw")
	}
	if r.at("move", hit.top, hit.left+4) {
		t.Fatal("moving within the same target must not redraw")
	}
	if r.state.selectedEmail != "b@example.invalid" || r.state.hover.key != "c@example.invalid" {
		t.Fatalf("hover changed the selection or missed the account: %q %+v", r.state.selectedEmail, r.state.hover)
	}
	lines := r.draw()
	if !strings.Contains(lines[hit.top], r.a.p.BarBg) {
		t.Fatalf("the hovered row has no tint: %q", lines[hit.top])
	}
	r.at("move", 0, 0)
	if r.state.hover.kind != 0 {
		t.Fatalf("leaving the account kept the hover: %+v", r.state.hover)
	}
}

func TestClickingAFooterKeyPressesIt(t *testing.T) {
	r := wideRig()
	chip := r.find(t, hitChip, "enter")
	r.at("down", chip.top, chip.left)
	if strings.Join(r.pressed, ",") != "enter" {
		t.Fatalf("pressed %v, want enter", r.pressed)
	}
	r.at("move", chip.top, chip.left)
	if lines := r.draw(); !strings.Contains(lines[chip.top], tuiAsBackground(r.a.p.Backdrop)) {
		t.Fatalf("the hovered key is not lit: %q", lines[chip.top])
	}
}

func TestDialogButtonsFollowThePointerAndPressOnClick(t *testing.T) {
	r := wideRig()
	r.state.openDialog(confirmDialog("switch", "c@example.invalid", "Gamma User"))
	r.draw()
	cancel := r.find(t, hitButton, "Cancel")
	r.at("move", cancel.top, cancel.left+1)
	if r.state.dialog.Index != cancel.index {
		t.Fatalf("hover left the choice on %d, want %d", r.state.dialog.Index, cancel.index)
	}
	switchButton := r.find(t, hitButton, "Switch")
	r.at("down", switchButton.top, switchButton.left+1)
	if r.state.dialog.Index != switchButton.index || strings.Join(r.pressed, ",") != "enter" {
		t.Fatalf("click chose %d and pressed %v", r.state.dialog.Index, r.pressed)
	}
	r.pressed = nil
	behind := r.find(t, hitAccount, "a@example.invalid")
	r.at("move", behind.top, behind.left+2)
	if r.state.hover.kind != 0 {
		t.Fatalf("an account behind the dialog took the hover: %+v", r.state.hover)
	}
	r.at("down", behind.top, behind.left+2)
	if strings.Join(r.pressed, ",") != "esc" || r.state.selectedEmail != "b@example.invalid" {
		t.Fatalf("a click on the backdrop pressed %v and selected %q; want esc and no change", r.pressed, r.state.selectedEmail)
	}
	r.pressed = nil
	r.at("down", 0, 0)
	if strings.Join(r.pressed, ",") != "esc" {
		t.Fatalf("a click beside the dialog pressed %v, want esc", r.pressed)
	}
}

func TestPaletteRowsRunOnClick(t *testing.T) {
	r := wideRig()
	r.state.beginPalette()
	r.draw()
	row := r.find(t, hitPalette, "")
	for _, h := range r.state.hits {
		if h.kind == hitPalette && h.index > row.index {
			row = h
			break
		}
	}
	r.at("down", row.top, row.left+2)
	if r.state.paletteIndex != row.index || strings.Join(r.pressed, ",") != "enter" {
		t.Fatalf("palette index %d, pressed %v; want %d and enter", r.state.paletteIndex, r.pressed, row.index)
	}
}

func TestTheDividerLightsUnderThePointerAndDrags(t *testing.T) {
	a, state := listApp()
	a.p.KeyBg, a.p.BarBg, a.p.Track, a.p.Backdrop = "\x1b[48;5;238m", "\x1b[48;5;234m", "\x1b[38;5;238m", "\x1b[38;5;240m"
	state.accounts = sizesAccounts(24)
	state.motionEnabled = false
	state.width, state.height = 112, 34
	r := newPointerRig(a, state)
	rule := r.find(t, hitRule, "")
	r.at("move", rule.top, rule.left+5)
	if lines := r.draw(); strings.Contains(lines[rule.top], "─") {
		t.Fatalf("hovering the section rule should stay unlit: %q", lines[rule.top])
	}
	before := r.state.stackOffset
	r.at("down", rule.top, rule.left+5)
	r.at("drag", rule.top+3, rule.left+5)
	if lines := r.draw(); !strings.Contains(lines[rule.top+3], "─") {
		t.Fatalf("dragging the section rule should show grip: %q", lines[rule.top+3])
	}
	r.at("up", rule.top+3, rule.left+5)
	if lines := r.draw(); r.state.stackOffset != before+3 || r.state.dragging {
		t.Fatalf("drag moved the rule %d -> %d (dragging %v), want +3", before, r.state.stackOffset, r.state.dragging)
	} else if strings.Contains(lines[rule.top+3], "─") {
		t.Fatalf("released section rule should stay unlit: %q", lines[rule.top+3])
	}
}

func TestTheScrollbarPagesAndItsThumbDrags(t *testing.T) {
	a, state := stackedApp()
	state.accounts = sizesAccounts(30)
	state.selectedEmail = "user01@example.invalid"
	r := newPointerRig(a, state)
	bar := r.find(t, hitScrollbar, "list")
	sc := state.scrollState("list")
	start := sc.offset
	r.at("down", bar.bottom-1, bar.left)
	if sc.offset <= start {
		t.Fatalf("a click on the track below the thumb did not page down: %d -> %d", start, sc.offset)
	}
	r.draw()
	at, _ := scrollThumb(sc.offset, sc.total, sc.view)
	r.at("down", bar.top+at, bar.left)
	r.at("drag", bar.top, bar.left)
	r.at("up", bar.top, bar.left)
	if sc.offset != 0 {
		t.Fatalf("dragging the thumb to the top left the view at %d", sc.offset)
	}
}

func TestChipKeysNameOneKeyOrNone(t *testing.T) {
	for label, want := range map[string]string{"Enter": "enter", "^K": "ctrl-k", "?": "?", "q": "q", "Esc": "esc", "Any key": "esc", "↑↓": "", "←→": "", "Type": "", "[ ]": ""} {
		if got := chipKey(label); got != want {
			t.Errorf("chipKey(%q) = %q, want %q", label, got, want)
		}
	}
}

func TestTheMouseCanBeTurnedOff(t *testing.T) {
	t.Setenv("AGY_SWAP_MOUSE", "0")
	if tuiMouseEnabled() {
		t.Fatal("AGY_SWAP_MOUSE=0 must turn mouse reports off")
	}
	t.Setenv("AGY_SWAP_MOUSE", "")
	if !tuiMouseEnabled() {
		t.Fatal("the mouse is on by default")
	}
}

func activeBgAtCol(line string, targetCol int) string {
	col, bg := 0, ""
	for len(line) > 0 {
		if size := ansiPrefixLen(line); size > 0 {
			code := line[:size]
			switch {
			case code == "\x1b[0m" || code == "\x1b[m" || code == "\x1b[49m":
				bg = ""
			case strings.HasPrefix(code, "\x1b[48;") || (len(code) == 5 && strings.HasPrefix(code, "\x1b[4")):
				bg = code
			}
			line = line[size:]
			continue
		}
		r, size := utf8.DecodeRuneInString(line)
		if col == targetCol {
			return bg
		}
		col += terminalRuneWidth(r)
		line = line[size:]
	}
	return bg
}

func TestHoverHasTopBottomAndRightPaddingWithoutOverflowingIntoDivider(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	r := wideRig()
	r.state.width, r.state.height = 112, 34
	r.a.p = makePalette(true)
	r.draw()
	frameWidth := r.state.width
	for _, email := range []string{"a@example.invalid", "c@example.invalid"} {
		hit := r.find(t, hitAccount, email)
		r.at("move", hit.top, hit.left+3)
		lines := r.draw()
		row := lines[hit.top]
		if strings.Contains(row, "\x1b[49m") {
			t.Fatalf("row %d for %s leaked default background \\x1b[49m: %q", hit.top, email, row)
		}
		if got := activeBgAtCol(row, 2); got != r.a.p.BarBg {
			t.Fatalf("row %d for %s hover bg at col 2 = %q, want BarBg %q", hit.top, email, got, r.a.p.BarBg)
		}
		if got := activeBgAtCol(row, frameWidth-3); got != r.a.p.BarBg {
			t.Fatalf("row %d for %s hover bg at col %d = %q, want BarBg %q", hit.top, email, frameWidth-3, got, r.a.p.BarBg)
		}
		for _, marginCol := range []int{0, 1, frameWidth - 2, frameWidth - 1} {
			if got := activeBgAtCol(row, marginCol); got != r.a.p.BodyBg {
				t.Fatalf("row %d col %d for %s overflowed hover bg into margin (want BodyBg %q, got %q)", hit.top, marginCol, email, r.a.p.BodyBg, got)
			}
		}
	}
}

func TestClickingAndHoveringAllSixMastheadTabs(t *testing.T) {
	r := wideRig()
	r.state.width, r.state.height = 112, 34
	r.draw()

	expected := []struct {
		id       string
		shortcut string
		tooltip  string
	}{
		{"dashboard", "g", "Accounts [g]"},
		{"profiles", "p", "Profiles [p]"},
		{"history", "h", "History [h]"},
		{"settings", "s", "Settings [s]"},
		{"doctor", "o", "Doctor [o]"},
		{"backup", "b", "Backup [b]"},
	}
	for _, tc := range expected {
		hit := r.find(t, hitTab, tc.id)
		r.at("move", hit.top, hit.left+1)
		if r.state.hover.kind != hitTab || r.state.hover.key != tc.id {
			t.Fatalf("hovering tab %q left hover=%+v", tc.id, r.state.hover)
		}
		status := stripEscapes(strings.Join(r.a.tuiStatusLines(r.state, r.state.width-2), "\n"))
		if !strings.Contains(status, tc.tooltip) {
			t.Fatalf("hovering tab %q status missing tooltip %q: %q", tc.id, tc.tooltip, status)
		}
		r.pressed = nil
		r.at("down", hit.top, hit.left+1)
		if strings.Join(r.pressed, ",") != tc.shortcut {
			t.Fatalf("clicking tab %q pressed %v, want %q", tc.id, r.pressed, tc.shortcut)
		}
	}
}

func TestSubviewRowsActionPillsAndFormPointerInteractions(t *testing.T) {
	r := wideRig()
	r.state.width, r.state.height = 112, 34
	r.state.settingsLoaded = true
	r.state.settings.Profiles = map[string]Profile{
		"work": {Account: "a@example.invalid", Family: "claude"},
		"play": {Account: "b@example.invalid", Family: "gemini"},
	}
	r.state.profileNames = []string{"play", "work"}

	// Profiles: click row to select, double-click to edit, click 'c New' pill.
	r.state.view = tuiViewProfiles
	r.draw()
	profHit := r.find(t, hitAction, "profile-select")
	r.at("down", profHit.top, profHit.left+2)
	if r.state.profileIndex != profHit.index {
		t.Fatalf("profile click selected %d, want %d", r.state.profileIndex, profHit.index)
	}
	r.pressed = nil
	r.clock = r.clock.Add(100 * time.Millisecond)
	r.at("down", profHit.top, profHit.left+2)
	if strings.Join(r.pressed, ",") != "e" {
		t.Fatalf("profile double-click pressed %v, want e", r.pressed)
	}
	r.pressed = nil
	newPill := r.find(t, hitAction, "key:c")
	r.at("down", newPill.top, newPill.left+1)
	if strings.Join(r.pressed, ",") != "c" {
		t.Fatalf("clicking New Profile pill pressed %v, want c", r.pressed)
	}

	// Settings: click section + click Edit All pill.
	r.state.view = tuiViewSettings
	r.draw()
	var sec1 tuiHit
	for _, h := range r.state.hits {
		if h.kind == hitAction && h.key == "settings-section" && h.index == 1 {
			sec1 = h
			break
		}
	}
	if sec1.right == 0 {
		t.Fatal("missing settings-section index 1 hit")
	}
	r.at("down", sec1.top, sec1.left+2)
	if r.state.settingsIndex != 1 {
		t.Fatalf("clicking settings section 1 left index=%d", r.state.settingsIndex)
	}
	r.pressed = nil
	editPill := r.find(t, hitAction, "key:e")
	r.at("down", editPill.top, editPill.left+1)
	if strings.Join(r.pressed, ",") != "e" {
		t.Fatalf("clicking Edit All pill pressed %v, want e", r.pressed)
	}

	// Doctor: click action pill M Motion.
	r.state.view = tuiViewDoctor
	r.draw()
	var docMotion tuiHit
	for _, h := range r.state.hits {
		if h.kind == hitAction && h.key == "doctor-action" && h.index == 1 {
			docMotion = h
			break
		}
	}
	if docMotion.right == 0 {
		t.Fatal("missing doctor-action index 1 hit")
	}
	r.pressed = nil
	r.at("down", docMotion.top, docMotion.left+1)
	if r.state.doctorIndex != 1 || strings.Join(r.pressed, ",") != "enter" {
		t.Fatalf("clicking doctor-action 1 got index=%d pressed=%v", r.state.doctorIndex, r.pressed)
	}

	// Backup: hover tints row, click selects & triggers enter.
	r.state.view = tuiViewBackup
	r.draw()
	var bak2 tuiHit
	for _, h := range r.state.hits {
		if h.kind == hitAction && h.key == "backup-action" && h.index == 2 {
			bak2 = h
			break
		}
	}
	if bak2.right == 0 {
		t.Fatal("missing backup-action index 2 hit")
	}
	r.at("move", bak2.top, bak2.left+2)
	if !r.state.hoveringIndex(hitAction, "backup-action", 2) {
		t.Fatalf("hovering backup-action 2 missed hover: %+v", r.state.hover)
	}
	r.pressed = nil
	r.at("down", bak2.top, bak2.left+2)
	if r.state.backupIndex != 2 || strings.Join(r.pressed, ",") != "enter" {
		t.Fatalf("clicking backup-action 2 got index=%d pressed=%v", r.state.backupIndex, r.pressed)
	}

	// Form overlay: click fields, Save, Cancel, and outside-click closes.
	r.state.form = &tuiFormState{
		Title: "Test Form",
		Fields: []tuiFormField{
			{Label: "Name", Value: "alpha"},
			{Label: "Mode", Value: "auto", Options: []string{"auto", "manual"}},
		},
	}
	r.state.mode = tuiForm
	r.draw()
	var field1 tuiHit
	for _, h := range r.state.hits {
		if h.kind == hitAction && h.key == "form-field" && h.index == 1 {
			field1 = h
			break
		}
	}
	if field1.right == 0 {
		t.Fatal("missing form-field index 1 hit")
	}
	r.at("down", field1.top, field1.left+1)
	if r.state.form.Index != 1 {
		t.Fatalf("clicking form-field 1 set Index=%d, want 1", r.state.form.Index)
	}
	r.pressed = nil
	saveHit := r.find(t, hitAction, "form-submit")
	r.at("down", saveHit.top, saveHit.left+1)
	if strings.Join(r.pressed, ",") != "ctrl-s" {
		t.Fatalf("clicking form-submit pressed %v, want ctrl-s", r.pressed)
	}
	r.pressed = nil
	cancelHit := r.find(t, hitAction, "form-cancel")
	r.at("down", cancelHit.top, cancelHit.left+1)
	if strings.Join(r.pressed, ",") != "esc" {
		t.Fatalf("clicking form-cancel pressed %v, want esc", r.pressed)
	}
	r.pressed = nil
	r.at("down", 0, 0)
	if strings.Join(r.pressed, ",") != "esc" {
		t.Fatalf("clicking outside form pressed %v, want esc", r.pressed)
	}
}
