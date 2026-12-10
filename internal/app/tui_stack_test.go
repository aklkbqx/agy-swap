package app

import (
	"strings"
	"testing"
)

// stackedApp is a dashboard narrow enough that the list sits above the
// detail, with more accounts than the list has room for.
func stackedApp() (*Application, *tuiState) {
	a, state := listApp()
	state.accounts = sizesAccounts(24)
	state.active, state.selectedEmail = "user00@example.invalid", "user01@example.invalid"
	state.motionEnabled = false
	state.width, state.height = 80, 44
	return a, state
}

// stackedRule is the frame line index of the body separator row between Telemetry Bay and Account Ledger.
func stackedRule(t *testing.T, state *tuiState, lines []string) int {
	t.Helper()
	row := state.bodyTop + state.stackRule
	if row < maxInt(0, state.bodyTop) || row >= len(lines)-4 {
		t.Fatalf("stackedRule row=%d out of body bounds [bodyTop=%d, len=%d):\n%s", row, state.bodyTop, len(lines), stripEscapes(strings.Join(lines, "\n")))
	}
	return row
}

func blankLine(line string) bool { return strings.TrimSpace(stripEscapes(line)) == "" }

func TestTheStackedDashboardKeepsAirAroundTheTitleAndTheRule(t *testing.T) {
	a, state := stackedApp()
	lines := a.tuiLines(state, state.width-2, state.height)
	rule := stackedRule(t, state, lines)
	text := stripEscapes(strings.Join(lines, "\n"))
	if !blankLine(lines[rule]) {
		t.Fatalf("the idle split zone needs a single clean blank spacer row:\n%s", text)
	}
	if !strings.Contains(stripEscapes(lines[rule+1]), "ACCOUNTS") {
		t.Fatalf("expected ACCOUNTS header cleanly after the 1-row spacer:\n%s", text)
	}
	// Hovering does NOT render any static line; dragging highlights the grip cleanly.
	a.p.Track = "\x1b[38;5;238m"
	a.p.Gray = "\x1b[38;5;245m"
	state.hover.kind = hitRule
	hoverLines := a.tuiLines(state, state.width-2, state.height)
	if strings.Contains(stripEscapes(hoverLines[rule]), "────────") {
		t.Fatalf("hovering split zone must NOT render a rule at row %d, got %q", rule, stripEscapes(hoverLines[rule]))
	}
	state.dragging = true
	dragLines := a.tuiLines(state, state.width-2, state.height)
	if !strings.Contains(stripEscapes(dragLines[rule]), "────────") {
		t.Fatalf("expected active drag grip rule at row %d, got %q", rule, stripEscapes(dragLines[rule]))
	}
}

func TestTheStackedRuleMovesWithTheOffsetAndStopsAtTheEnds(t *testing.T) {
	a, state := stackedApp()
	base := stackedRule(t, state, a.tuiLines(state, state.width-2, state.height))
	state.stackOffset = 2
	if got := stackedRule(t, state, a.tuiLines(state, state.width-2, state.height)); got != base+2 {
		t.Fatalf("offset +2 put the rule at %d, want %d", got, base+2)
	}
	state.stackOffset = -100
	lines := a.tuiLines(state, state.width-2, state.height)
	top := stackedRule(t, state, lines)
	if state.stackOffset != top-base {
		t.Fatalf("the offset was not clamped to where the rule stopped: %d, want %d", state.stackOffset, top-base)
	}
	if !strings.Contains(strings.Join(lines[top+2:], "\n"), tuiSelectionBar) {
		t.Fatalf("the ledger lost the selection bar:\n%s", stripEscapes(strings.Join(lines, "\n")))
	}
	state.stackOffset = 100
	lines = a.tuiLines(state, state.width-2, state.height)
	if bottom := stackedRule(t, state, lines); bottom > state.bodyTop+tuiBodyRowsFor(state.height)-4 {
		t.Fatalf("the ledger must keep room, rule at %d:\n%s", bottom, stripEscapes(strings.Join(lines, "\n")))
	}
}

func TestTheStackedRuleCanBeDraggedToARow(t *testing.T) {
	a, state := stackedApp()
	lines := a.tuiLines(state, state.width-2, state.height)
	rule := stackedRule(t, state, lines)
	row := rule + 1 // terminal rows start at 1
	onRule := func(row int) bool { _, ok := state.hitAt(row-1, 10, hitRule); return ok }
	if !onRule(row) || onRule(row-3) {
		t.Fatalf("hit test wrong around terminal row %d", row)
	}
	state.dragStackRule(row + 2)
	if got := stackedRule(t, state, a.tuiLines(state, state.width-2, state.height)); got != rule+2 {
		t.Fatalf("dragging to row %d put the rule at line %d, want %d", row+2, got, rule+2)
	}
}

func TestTheSplitKeysResizeTheStackedList(t *testing.T) {
	a, state := stackedApp()
	a.tuiLines(state, state.width-2, state.height)
	state.adjustSplit(2)
	if state.stackOffset != 1 || state.splitOffset != 0 {
		t.Fatalf("] on a stacked dashboard: stack %d split %d, want 1 and 0", state.stackOffset, state.splitOffset)
	}
	state.adjustSplit(-6)
	if state.stackOffset != -2 {
		t.Fatalf("[ on a stacked dashboard: stack %d, want -2", state.stackOffset)
	}
	state.resetSplit()
	if state.stackOffset != 0 {
		t.Fatalf("= left the stack offset at %d", state.stackOffset)
	}
}

func TestThereIsNoQuotaOverviewPage(t *testing.T) {
	_, state := listApp()
	for _, action := range tuiActions(state) {
		if action.ID == "quota" || strings.Contains(strings.ToLower(action.Label), "overview") {
			t.Fatalf("the palette still offers %q", action.Label)
		}
	}
}

// The rule moves only as far as it changes what shows: with every account
// and full Telemetry Bay in view there is nothing to resize, so it stays put.
func TestTheStackedRuleStaysWhenEverythingFits(t *testing.T) {
	a, state := listApp()
	state.motionEnabled = false
	state.width, state.height = 80, 44
	a.tuiLines(state, state.width-2, state.height)
	base := stackedRule(t, state, a.tuiLines(state, state.width-2, state.height))
	for _, offset := range []int{-5, 5} {
		state.stackOffset = offset
		if got := stackedRule(t, state, a.tuiLines(state, state.width-2, state.height)); got != base || state.stackOffset != 0 {
			t.Fatalf("offset %d moved the rule to %d (from %d), offset now %d", offset, got, base, state.stackOffset)
		}
	}
}
