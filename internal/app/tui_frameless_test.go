package app

import (
	"strings"
	"testing"
	"time"
)

func framelessApp() (*Application, *tuiState) {
	a, state := barApp()
	a.p.Track = "\x1b[38;5;240m"
	a.p.PanelBg = "\x1b[48;5;235m"
	return a, state
}

// The screen has no outer frame and no full-width rules; the one line left is
// the divider between the list and the gauges.
func TestTheScreenHasNoFrameOnlyTheMiddleDivider(t *testing.T) {
	a, state := framelessApp()
	for _, size := range [][2]int{{100, 40}, {80, 24}, {48, 24}} {
		lines := a.tuiLines(state, size[0]-2, size[1])
		for i, line := range lines {
			plain := stripEscapes(line)
			if visibleWidth(line) != size[0] {
				t.Fatalf("%v row %d is %d wide", size, i, visibleWidth(line))
			}
			runes := []rune(plain)
			if len(runes) > 0 && (runes[0] == '│' || runes[len(runes)-1] == '│' || strings.ContainsAny(string([]rune{runes[0], runes[len(runes)-1]}), "╭╮╰╯")) {
				t.Fatalf("%v row %d draws an outer edge border: %q", size, i, plain)
			}
		}
	}
	a2, state2 := overviewState()
	a2.p = a.p
	wide := a2.tuiLines(state2, 98, 40)
	bayHasDivider := false
	for _, row := range wide[7:15] {
		if strings.Contains(row, a2.p.Track+"│"+a2.p.Reset) {
			bayHasDivider = true
			break
		}
	}
	if !bayHasDivider {
		t.Fatalf("the Telemetry Bay divider is not drawn quietly:\n%s", strings.Join(wide[7:15], "\n"))
	}
	if !strings.HasPrefix(wide[0], testBarBg) || !strings.HasPrefix(wide[len(wide)-1], testBarBg) {
		t.Fatalf("the bars run from the first to the last row:\n%q\n%q", wide[0], wide[len(wide)-1])
	}
}

func TestQuotaPanelsAreSolidCardsWithAStateEdge(t *testing.T) {
	a, _ := framelessApp()
	pool := panelPool(t, poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.05, 54*time.Hour)))
	card := tuiBox(a.p, tuiPoolCompactLines(a.p, pool, poolNow, 30), 34, poolBorderColor(a.p, pool))
	for i, row := range card {
		if visibleWidth(row) != 34 {
			t.Fatalf("card row %d is %d wide", i, visibleWidth(row))
		}
		plain := stripEscapes(row)
		if strings.ContainsAny(plain, "╭╮╰╯│") {
			t.Fatalf("card row %d draws a border: %q", i, plain)
		}
		if !strings.HasPrefix(plain, "▌") || !strings.Contains(row, a.p.PanelBg) {
			t.Fatalf("card row %d is not a solid card with a state edge: %q", i, row)
		}
	}
	if boxed := tuiBox(palette{}, []string{"x"}, 10, ""); !strings.HasPrefix(boxed[0], "╭") {
		t.Fatalf("without colour a card keeps its outline: %q", boxed)
	}
}

func TestStackedCardsHaveAGapSoTheyDoNotMergeIntoOneBlock(t *testing.T) {
	a, _ := framelessApp()
	pools := poolViews(argonPoolAccount("Pro User", 0.25), poolNow)
	for _, tc := range []struct {
		plan tuiLayoutPlan
		gaps int
	}{
		{tuiLayoutPlan{panels: panelsStack, digits: digitsInline}, 2}, // three cards, two gaps
		{tuiLayoutPlan{panels: panelsStack, digits: digitsNone}, 2},
		{tuiLayoutPlan{panels: panelsStack, digits: digitsThree}, 2},
		{tuiLayoutPlan{panels: panelsSide, digits: digitsNone}, 1}, // a pair, then the third
	} {
		rows := a.tuiPoolPanels(pools, poolNow, 80, tc.plan)
		gaps := 0
		for _, row := range rows {
			if !strings.Contains(row, a.p.PanelBg) && strings.TrimSpace(stripEscapes(row)) == "" {
				gaps++
			}
		}
		if gaps != tc.gaps {
			t.Fatalf("plan %+v: %d blank rows between cards, want %d:\n%s", tc.plan, gaps, tc.gaps, strings.Join(rows, "\n"))
		}
	}
}

// The Telemetry Bay's internal divider keeps breathing space on each side and the
// section hairline spans cleanly across the content column.
func TestTheDividerHasTheSameAirAsTheScreenEdges(t *testing.T) {
	a, state := overviewState()
	lines := a.tuiLines(state, 118, 40)
	state.width, state.height = 112, 40
	a.tuiScreen(state, 112, 40)
	if state.stackRule <= 0 {
		t.Fatalf("expected stackRule > 0 on Horizon v7 desktop, got %d", state.stackRule)
	}
	foundRule := false
	for _, h := range state.hits {
		if h.kind == hitRule {
			foundRule = true
			if h.top != state.bodyTop+state.stackRule {
				t.Fatalf("hitRule top=%d want %d", h.top, state.bodyTop+state.stackRule)
			}
		}
	}
	if !foundRule {
		t.Fatal("missing hitRule target on Horizon v7 desktop")
	}
	for i := 7; i <= 10; i++ {
		plain := stripEscapes(lines[i])
		if col := strings.IndexRune(plain, '│'); col > 0 {
			runes := []rune(plain[:col])
			after := []rune(plain[col+len("│"):])
			if runes[len(runes)-1] != ' ' || after[0] != ' ' {
				t.Fatalf("row %d crowds the Bay divider: %q", i, plain)
			}
		}
	}
}

func TestSideBySideCardsAreTheSameWidth(t *testing.T) {
	a, _ := framelessApp()
	pools := poolViews(argonPoolAccount("Pro User", 0.25), poolNow)
	rows := a.tuiPoolPanels(pools, poolNow, 80, tuiLayoutPlan{panels: panelsSide, digits: digitsNone})
	plain := []rune(stripEscapes(rows[1]))
	second := -1
	for i, r := range plain {
		if r == '▌' && i > 0 {
			second = i
			break
		}
	}
	// 80 columns: two 39-column cards, and the odd column widens the gutter
	// so the right card ends flush with everything else on the right.
	if second != 41 || visibleWidth(rows[1]) != 80 {
		t.Fatalf("second card starts at %d, row is %d wide: %q", second, visibleWidth(rows[1]), string(plain))
	}
}
