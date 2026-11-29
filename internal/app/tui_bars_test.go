package app

import (
	"strings"
	"testing"
)

const (
	testBarBg = "\x1b[48;5;236m"
	testKeyBg = "\x1b[48;5;239m"
)

func barApp() (*Application, *tuiState) {
	a, state := selectionState()
	a.p = palette{Green: "\x1b[32m", Yellow: "\x1b[33m", Orange: "\x1b[31m", Blue: "\x1b[34m", Gray: "\x1b[90m", White: "\x1b[37m", Bold: "\x1b[1m", Reset: "\x1b[0m", BarBg: testBarBg, KeyBg: testKeyBg}
	state.active = "alpha@example.invalid"
	return a, state
}

// assertSolidBar checks that a row's inside is one unbroken bar: every reset
// inside it hands straight back to the bar colour.
func assertSolidBar(t *testing.T, name, row string) {
	t.Helper()
	if !strings.HasPrefix(row, testBarBg) || !strings.HasSuffix(row, "\x1b[0m") {
		t.Fatalf("%s is not a full-width bar: %q", name, row)
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(row, testBarBg), "\x1b[0m")
	for i := strings.Index(inner, "\x1b[0m"); i >= 0; {
		if !strings.HasPrefix(inner[i+len("\x1b[0m"):], testBarBg) {
			t.Fatalf("%s: the bar breaks after a reset: %q", name, row)
		}
		next := strings.Index(inner[i+1:], "\x1b[0m")
		if next < 0 {
			break
		}
		i += 1 + next
	}
}

func TestTheHeaderAndFooterAreSolidBars(t *testing.T) {
	a, state := barApp()
	lines := a.tuiLines(state, 98, 40)
	assertSolidBar(t, "top padding", lines[0])
	assertSolidBar(t, "masthead row 0", lines[1])
	assertSolidBar(t, "masthead row 1", lines[2])
	if strings.HasPrefix(lines[3], testBarBg) {
		t.Fatalf("masthead hairline row unexpectedly carries BarBg: %q", lines[3])
	}
	assertSolidBar(t, "status row", lines[len(lines)-3])
	assertSolidBar(t, "key row", lines[len(lines)-2])
	assertSolidBar(t, "bottom padding", lines[len(lines)-1])
	for i := 4; i < len(lines)-4; i++ {
		if strings.Contains(lines[i], testBarBg) {
			t.Fatalf("body row %d unexpectedly carries BarBg: %q", i, lines[i])
		}
	}
	for i, line := range lines {
		if visibleWidth(line) != 100 {
			t.Fatalf("row %d is %d wide", i, visibleWidth(line))
		}
	}
}

func TestKeysAreChipsWithColourAndBracketsWithout(t *testing.T) {
	a, state := barApp()
	row := a.tuiFooterLines(state, 98)[0]
	if !strings.Contains(row, testKeyBg+"\x1b[1m\x1b[34m Enter \x1b[0m") || !strings.Contains(row, testKeyBg+"\x1b[1m\x1b[37m q \x1b[0m") || strings.Contains(row, "[Enter]") {
		t.Fatalf("coloured key row = %q", row)
	}
	if got := formatKeycaps(palette{}, "[Enter]", "Switch"); got != "[Enter] Switch" {
		t.Fatalf("plain key row = %q", got)
	}
	if got := formatKeycaps(a.p, "[[]/[]]", "Resize"); !strings.Contains(got, " [ ] ") {
		t.Fatalf("resize chip = %q", got)
	}
	for _, width := range []int{26, 36, 50, 118} {
		if got := visibleWidth(a.tuiFooterLines(state, width)[0]); got != width+2 {
			t.Fatalf("width %d: key row is %d wide", width, got)
		}
	}
}

// A bar has balanced horizontal air and full-bleed surface treatment across the masthead and footer.
func TestBarsHaveEqualPaddingOnEverySide(t *testing.T) {
	a, state := barApp()
	isBar := func(line string) bool { return strings.HasPrefix(line, testBarBg) }
	blank := func(line string) bool { return isBar(line) && strings.TrimSpace(stripEscapes(line)) == "" }
	for _, tc := range []struct {
		height int
		header []string
	}{
		{40, []string{"pad", "logo", "sub"}},
		{24, []string{"logo", "sub"}},
	} {
		lines := a.tuiLines(state, 98, tc.height)
		for i, kind := range tc.header {
			switch {
			case kind == "pad" && !blank(lines[i]):
				t.Fatalf("height %d: header row %d is not padding: %q", tc.height, i, lines[i])
			case kind == "logo" && !strings.Contains(stripEscapes(lines[i]), "agy/swap"):
				t.Fatalf("height %d: header row %d is not the masthead logo: %q", tc.height, i, lines[i])
			case kind == "sub" && !strings.Contains(lines[i], "Antigravity"):
				t.Fatalf("height %d: header row %d is not the subtitle row: %q", tc.height, i, lines[i])
			}
		}
		if isBar(lines[len(tc.header)]) {
			t.Fatalf("height %d: header runs without hairline separator into body: %q", tc.height, lines[len(tc.header)])
		}
		n := len(lines)
		if tc.height >= tuiHeaderAirMinHeight {
			if isBar(lines[n-4]) || !isBar(lines[n-3]) || !isBar(lines[n-2]) || !blank(lines[n-1]) {
				t.Fatalf("height %d footer mismatch:\n%q", tc.height, lines[n-4:])
			}
			if !strings.HasPrefix(stripEscapes(lines[n-2]), "  ") || !strings.Contains(lines[n-2], testKeyBg) {
				t.Fatalf("height %d: key row is not inset by 2 cols: %q", tc.height, lines[n-2])
			}
		} else if isBar(lines[n-3]) || !isBar(lines[n-2]) || !isBar(lines[n-1]) {
			t.Fatalf("height %d compact footer mismatch:\n%q", tc.height, lines[n-3:])
		}
	}
}

func TestTheBodySitsInsideASolidFrame(t *testing.T) {
	a, state := barApp()
	lines := a.tuiLines(state, 98, 40)
	body := 0
	for i := 4; i < len(lines)-4; i++ {
		line := lines[i]
		if strings.Contains(line, testBarBg) {
			t.Fatalf("body row %d unexpectedly has BarBg: %q", i, line)
		}
		if plain := stripEscapes(line); !strings.HasPrefix(plain, "  ") || !strings.HasSuffix(plain, "  ") {
			t.Fatalf("body row %d has no two columns of air at edges: %q", i, line)
		}
		if visibleWidth(line) != 100 {
			t.Fatalf("body row %d is %d wide", i, visibleWidth(line))
		}
		body++
	}
	if body < 20 {
		t.Fatalf("checked %d body rows", body)
	}
	plain, _ := selectionState()
	for _, line := range plain.tuiLines(state, 98, 40) {
		if strings.Contains(line, "\x1b[") {
			t.Fatalf("without colour there are no escapes: %q", line)
		}
	}
}
