package app

import (
	"strings"
	"testing"
)

func headerApp() (*Application, *tuiState) {
	accounts := NewAccounts()
	accounts.Set("user@example.com", Account{"email": "user@example.com", "name": "User"})
	return &Application{Version: "2.13.0", p: palette{}, color: false}, newTUIState(accounts, "user@example.com")
}

func TestHeaderShowsTheWordmarkVersionAndCreditWhenThereIsRoom(t *testing.T) {
	a, state := headerApp()
	line := a.tuiHeaderLinesWithVersion("2.13.0", state, 118)[0]
	for _, want := range []string{"agy/swap", "v2.13.0", "◉", "◫", "◷", "❖", "✚", "▣", "LOCAL", "[L:EN]"} {
		if !strings.Contains(line, want) {
			t.Fatalf("header is missing %q: %q", want, line)
		}
	}
	if visibleWidth(line) != 120 {
		t.Fatalf("header row is %d wide: %q", visibleWidth(line), line)
	}
	status := strings.Join(a.tuiStatusLines(state, 118), "\n")
	if !strings.Contains(status, "aklkbqx") {
		t.Fatalf("statusline missing credit: %q", status)
	}
}

func TestHeaderDropsTheCreditBeforeTheSyncStateOnNarrowScreens(t *testing.T) {
	a, state := headerApp()
	for _, width := range []int{26, 30, 38, 46} {
		for _, refreshing := range []bool{false, true} {
			state.refreshing = refreshing
			rows := a.tuiHeaderLinesWithVersion("2.13.0", state, width)
			line := rows[0]
			joined := strings.Join(rows, "\n")
			if visibleWidth(line) != width+2 {
				t.Fatalf("width %d: row is %d wide: %q", width, visibleWidth(line), line)
			}
			if !strings.Contains(line, "agy/swap") {
				t.Fatalf("width %d missing wordmark: %q", width, line)
			}
			if width >= 38 {
				if refreshing && !strings.Contains(strings.ToLower(joined), "syncing") && !strings.Contains(joined, "◇") {
					t.Fatalf("width %d lost syncing state: %q", width, rows)
				}
				if !refreshing && !strings.Contains(joined, "LOCAL") && !strings.Contains(joined, "[L:EN]") {
					t.Fatalf("width %d lost local/lang indicator: %q", width, rows)
				}
			}
		}
	}
}

func TestHelpOpensWithTheLogoAndCreditThenTheKeys(t *testing.T) {
	a, _ := headerApp()
	text := strings.Join(a.tuiHelpLines(80), "\n")
	for _, want := range []string{"agy/swap", "aklkbqx", "MIT", "github.com/aklkbqx/agy-swap", "not affiliated with Google", "KEYBOARD GUIDE"} {
		if !strings.Contains(text, want) {
			t.Fatalf("help is missing %q:\n%s", want, text)
		}
	}
	if strings.Index(text, "agy/swap") > strings.Index(text, "KEYBOARD GUIDE") {
		t.Fatalf("the logo and credit must come before the key guide:\n%s", text)
	}
}

func TestHelpOverlayShowsTheLogoAndCreditAtCommonWindowSizes(t *testing.T) {
	a, state := headerApp()
	for _, size := range [][2]int{{100, 30}, {80, 24}, {63, 24}, {120, 40}} {
		state.openHelp(a.tuiHelpLines(size[0] - 2))
		text := strings.Join(a.tuiLines(state, size[0]-2, size[1]), "\n")
		for _, want := range []string{"agy/swap", "aklkbqx", "KEYBOARD GUIDE", "Enter"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%dx%d: help is missing %q:\n%s", size[0], size[1], want, text)
			}
		}
		if strings.Contains(text, "more in ? help") {
			t.Fatalf("%dx%d: the circular hint is back:\n%s", size[0], size[1], text)
		}
	}
}

func TestEmptyStateUsesTheWholeWidthAndNeverAsksToSelectAnAccount(t *testing.T) {
	a := &Application{Version: "2.13.0", p: palette{}}
	state := newTUIState(NewAccounts(), "")
	for _, size := range [][2]int{{120, 30}, {80, 24}, {63, 24}, {40, 24}, {28, 12}} {
		text := strings.Join(a.tuiLines(state, size[0]-2, size[1]), "\n")
		if strings.Contains(text, "Select an account") || strings.Contains(text, "inspect") {
			t.Fatalf("%dx%d: the empty state asks to select an account:\n%s", size[0], size[1], text)
		}
		if size[0] >= 63 && (!strings.Contains(text, "Welcome to agy-swap") || !strings.Contains(text, "Your tokens go to a private local vault after sign-in.")) {
			t.Fatalf("%dx%d: the welcome text is cut:\n%s", size[0], size[1], text)
		}
		if size[0] == 40 && (!strings.Contains(text, "vault after sign-in.") || !strings.Contains(text, "every action.")) {
			t.Fatalf("%dx%d: the welcome text is cut:\n%s", size[0], size[1], text)
		}
	}
}

func TestEveryScreenHasItsOwnHintInsteadOfTheDashboardOne(t *testing.T) {
	a, state := overviewState()
	for _, view := range []tuiView{tuiViewProfiles, tuiViewHistory, tuiViewSettings, tuiViewDoctor, tuiViewBackup} {
		state.view = view
		text := strings.Join(a.tuiStatusLines(state, 100), "\n")
		if strings.Contains(text, "inspect health") {
			t.Fatalf("view %v shows the dashboard hint: %q", view, text)
		}
	}
}

func TestATallWindowPutsARowOfAirBetweenTheLogoAndTheActiveLine(t *testing.T) {
	a, state := selectionState()
	state.active = "alpha@example.invalid"
	tall := a.tuiLines(state, 98, 40)
	if strings.TrimSpace(tall[0]) != "" || !strings.Contains(tall[1], "agy/swap") || !strings.Contains(tall[2], "Antigravity") {
		t.Fatalf("tall header:\n%s", strings.Join(tall[:5], "\n"))
	}
	short := a.tuiLines(state, 78, 24)
	if !strings.Contains(short[0], "agy/swap") || !strings.Contains(short[1], "Antigravity") {
		t.Fatalf("a short window keeps the 2-row masthead without top air:\n%s", strings.Join(short[:4], "\n"))
	}
	for _, lines := range [][]string{tall, short} {
		if len(lines) != map[bool]int{true: 40, false: 24}[len(lines) > 30] {
			t.Fatalf("rows = %d", len(lines))
		}
	}
	if tuiBodyRowsFor(40) != 40-8 || tuiBodyRowsFor(24) != 24-6 {
		t.Fatalf("body rows = %d, %d", tuiBodyRowsFor(40), tuiBodyRowsFor(24))
	}
}
