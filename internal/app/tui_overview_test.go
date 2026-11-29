package app

import (
	"strings"
	"testing"
	"time"
)

func overviewState() (*Application, *tuiState) {
	a := rowsApp()
	state := rowsState(map[string]Account{
		"alpha@example.invalid": namedPoolAccount("Alpha User",
			poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.86, 123*time.Hour)),
			poolGroup("third_party", "Claude and GPT models", poolBucket("weekly", 1, 123*time.Hour))),
		"beta@example.invalid": namedPoolAccount("Beta User",
			poolGroup("gemini", "Gemini models", poolBucket("weekly", 0.43, 16*time.Hour), poolBucket("5h", 0.93, 4*time.Hour+41*time.Minute)),
			poolGroup("third_party", "Claude and GPT models", poolBucket("weekly", 0, 22*time.Hour+43*time.Minute))),
		"c@example.invalid": namedPoolAccount("Only Claude",
			poolGroup("third_party", "Claude and GPT models", poolBucket("weekly", 0.5, 30*time.Hour))),
	}, "alpha@example.invalid", "beta@example.invalid", "c@example.invalid")
	state.selectedEmail = "beta@example.invalid"
	return a, state
}

func TestDashboardNeverRepeatsTheAccountList(t *testing.T) {
	a, state := overviewState()
	for _, size := range [][2]int{{118, 34}, {118, 56}, {235, 66}} {
		text := strings.Join(a.tuiLines(state, size[0], size[1]), "\n")
		if strings.Contains(text, "ALL ACCOUNTS") {
			t.Fatalf("%dx%d: the list is already beside the gauges, a second table repeats it:\n%s", size[0], size[1], text)
		}
		if n := strings.Count(text, "Only Claude"); n != 1 {
			t.Fatalf("%dx%d: Only Claude appears %d times, want once:\n%s", size[0], size[1], n, text)
		}
	}
}

func TestTheDividerRunsDownToTheStatusLineAtAnyHeight(t *testing.T) {
	a, state := overviewState()
	for _, size := range [][2]int{{100, 30}, {112, 56}, {235, 66}} {
		lines := a.tuiLines(state, minInt(size[0], tuiMaxFrameWidth)-2, size[1])
		col := dividerColumn(t, lines)
		first, bayRows := -1, 0
		last := len(lines) - 5
		for i := state.bodyTop; i <= last; i++ {
			runes := []rune(lines[i])
			if col < len(runes) && runes[col] == '│' {
				if first < 0 {
					first = i
				}
				bayRows++
			}
		}
		if first < 0 || bayRows < 3 {
			t.Fatalf("%dx%d: Telemetry Bay divider rows=%d from %d:\n%s", size[0], size[1], bayRows, first, strings.Join(lines, "\n"))
		}
		if col < len([]rune(lines[last+1])) && []rune(lines[last+1])[col] == '│' {
			t.Fatalf("%dx%d: the divider runs into the status line", size[0], size[1])
		}
	}
}

// dividerColumn is the 0-based column of the Telemetry Bay divider.
func dividerColumn(t *testing.T, lines []string) int {
	t.Helper()
	for _, line := range lines {
		plain := stripEscapes(line)
		for j, r := range []rune(plain) {
			if r == '│' && j > 10 && !strings.Contains(plain, "Waiting") {
				return j
			}
		}
	}
	t.Fatalf("no divider in:\n%s", strings.Join(lines, "\n"))
	return -1
}

func TestTheDragTargetMatchesWhereTheDividerIsDrawn(t *testing.T) {
	a, state := overviewState()
	state.accounts = sizesAccounts(24)
	for _, width := range []int{100, 112, 235} {
		for _, offset := range []int{-2, 0, 2} {
			state.width, state.height = width, 34
			state.stackOffset = offset
			lines := a.tuiScreen(state, width, 34)
			var ruleHit tuiHit
			for _, h := range state.hits {
				if h.kind == hitRule {
					ruleHit = h
					break
				}
			}
			if ruleHit.kind != hitRule {
				t.Fatalf("width %d missing hitRule", width)
			}
			ruleRow := state.bodyTop + state.stackRule
			if ruleHit.top != ruleRow || !strings.Contains(stripEscapes(lines[ruleRow]), "────────") {
				t.Fatalf("width %d offset %d: ruleRow=%d hitTop=%d line=%q", width, offset, ruleRow, ruleHit.top, lines[ruleRow])
			}
		}
	}
}

func TestDraggingFromTheHitZoneRoundTrips(t *testing.T) {
	a, state := overviewState()
	state.accounts = sizesAccounts(24)
	state.width, state.height = 235, 36
	a.tuiScreen(state, 235, 36)
	baseRule := state.bodyTop + state.stackRuleBase
	for _, delta := range []int{-2, 0, 2} {
		target := baseRule + delta + 1
		state.dragStackRule(target)
		a.tuiScreen(state, 235, 36)
		if got := state.bodyTop + state.stackRule + 1; got != target {
			t.Fatalf("dragged to row %d but rule settled at %d (base %d)", target, got, baseRule+1)
		}
	}
}

func TestTheSplitCanUseTheWholeRangeOfALargeWindow(t *testing.T) {
	_, state := overviewState()
	state.width, state.height = 235, 66
	state.setSplit(1000)
	_, _, max, _, _ := state.wideSplitBounds()
	frameWidth, _ := tuiFrameBox(235)
	g := newTUIGeometry(frameWidth-2-tuiRails, 66)
	_, _, _, left := tuiWideSplit(g.frameWidth, state.splitOffset)
	if left != max || state.splitOffset <= 15 {
		t.Fatalf("left=%d max=%d offset=%d: the %d-column frame should allow > +15", left, max, state.splitOffset, frameWidth)
	}
	state.adjustSplit(-2)
	_, _, _, left2 := tuiWideSplit(g.frameWidth, state.splitOffset)
	if left2 != max-2 {
		t.Fatalf("after one step back the list should be %d wide, got %d", max-2, left2)
	}
	state.setSplit(-1000)
	_, min, _, _, _ := state.wideSplitBounds()
	_, _, _, left3 := tuiWideSplit(g.frameWidth, state.splitOffset)
	if left3 != min {
		t.Fatalf("narrowest list = %d, want %d", left3, min)
	}
}

func TestEveryListRowRemembersWhichAccountItBelongsTo(t *testing.T) {
	a, state := overviewState()
	state.width, state.height = 120, 40
	lines := a.tuiLines(state, 118, 40)
	if len(state.listHits) == 0 {
		t.Fatal("the wide dashboard recorded no click targets")
	}
	for _, email := range state.visibleEmails() {
		view := a.tuiAccountView(state, email, a.renderTime())
		row := -1
		for i, hit := range state.listHits {
			if hit == email {
				row = state.bodyTop + state.listFirstRow + i
				if strings.Contains(lines[row], view.name) {
					break
				}
			}
		}
		if row < 0 {
			t.Fatalf("%s has no click target", email)
		}
		found := false
		for i, hit := range state.listHits {
			if hit == email && strings.Contains(lines[state.bodyTop+state.listFirstRow+i], view.name) {
				found = true
			}
		}
		if !found {
			t.Fatalf("no row of %s carries its name at the recorded position:\n%s", email, strings.Join(lines, "\n"))
		}
	}
}

func TestTallWindowsKeepOneBlankRowBetweenAccounts(t *testing.T) {
	a, state := overviewState()
	tall := a.tuiAccountRowsFor(state, 60, 40, 2)
	if strings.TrimSpace(tall[2]) != "" || strings.TrimSpace(tall[3]) == "" {
		t.Fatalf("expected exactly one blank row between the first two accounts:\n%s", strings.Join(tall, "\n"))
	}
}

func TestTheListBarsGrowWithTheListWidth(t *testing.T) {
	a, state := overviewState()
	view := a.tuiAccountView(state, "beta@example.invalid", poolNow)
	narrow := a.tuiAccountBlock(view, state, 62, 2)[1]
	wide := a.tuiAccountBlock(view, state, 96, 2)[1]
	if strings.Count(wide, "━")+strings.Count(wide, "╸")+strings.Count(wide, "─") <= strings.Count(narrow, "━")+strings.Count(narrow, "╸")+strings.Count(narrow, "─") {
		t.Fatalf("a wider row should draw longer bars:\n%s\n%s", narrow, wide)
	}
	if visibleWidth(wide) != 96 {
		t.Fatalf("wide row = %d columns", visibleWidth(wide))
	}
}

func TestBigDigitsScaleSquare(t *testing.T) {
	for scale := 1; scale <= 5; scale++ {
		rows := bigNumberScaled("100", scale)
		if len(rows) != 5*scale {
			t.Fatalf("scale %d: %d rows", scale, len(rows))
		}
		for _, row := range rows {
			if visibleWidth(row) != bigNumberWidth(3, scale) {
				t.Fatalf("scale %d: row is %d wide, want %d", scale, visibleWidth(row), bigNumberWidth(3, scale))
			}
		}
	}
	if got, want := strings.Join(bigNumberScaled("36%", 1), "\n"), strings.Join(bigNumber("36%", 5), "\n"); got != want {
		t.Fatalf("scale 1 must equal the 5-row digits:\n%s\n%s", got, want)
	}
}

func TestBigWindowsGetBiggerDigitsButNotPosterSized(t *testing.T) {
	a, state := overviewState()
	state.width, state.height = 235, 66
	screen := a.tuiScreen(state, 235, 66)
	text := strings.Join(screen, "\n")
	if !strings.Contains(text, slimNumber("43")[0]) {
		t.Fatalf("a 235x66 window should show Horizon v7 slim digits:\n%s", text)
	}
	_, left := tuiFrameBox(235)
	for _, row := range screen {
		if got := visibleWidth(row); got != left+tuiMaxFrameWidth {
			t.Fatalf("row is %d wide, want %d: %q", got, left+tuiMaxFrameWidth, row)
		}
	}
	// Digits remain disciplined at 3 rows rather than poster-sized blocks.
	if strings.Count(text, "█") > 40 {
		t.Fatalf("a 235x66 window should not draw solid block posters")
	}
}
