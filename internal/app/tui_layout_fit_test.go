package app

import (
	"os"
	"strings"
	"testing"
	"time"
)

// renderDemoAccounts renders the demo Accounts screen in color at one width
// and returns the lines with escapes stripped.
func renderDemoAccounts(t *testing.T, width int) []string {
	t.Helper()
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	a, err := NewDemo("2.28.0", nil, os.Stdout, os.Stderr, DemoOptions{Home: t.TempDir(), Now: now})
	if err != nil {
		t.Fatal(err)
	}
	a.color = true
	a.p = makePalette(true)
	accounts, err := a.store.Load(false)
	if err != nil {
		t.Fatal(err)
	}
	state := newTUIState(accounts, "")
	state.active = "alpha@example.invalid"
	state.selectedEmail = "alpha@example.invalid"
	raw := a.tuiLines(state, width, 34)
	out := make([]string, len(raw))
	for i, l := range raw {
		out[i] = stripEscapes(l)
	}
	return out
}

func findLine(lines []string, needle string) (string, bool) {
	for _, l := range lines {
		if strings.Contains(l, needle) {
			return l, true
		}
	}
	return "", false
}

// TestDesktopAccountsNeverCutsText renders the desktop Accounts screen at every
// width from the desktop breakpoint up and checks that nothing is cut with an
// ellipsis: quota rails, reset lines, column titles, reset times, the state
// column and the masthead subtitle.
func TestDesktopAccountsNeverCutsText(t *testing.T) {
	for w := 72; w <= 160; w += 2 {
		lines := renderDemoAccounts(t, w)
		want := visibleWidth(lines[0])
		for i, l := range lines {
			if got := visibleWidth(l); got != want {
				t.Errorf("width %d line %d is %d columns, want %d: %q", w, i, got, want, l)
			}
			if strings.Contains(l, "…") {
				t.Errorf("width %d line %d is cut: %q", w, i, l)
			}
		}
		header, ok := findLine(lines, "ACCOUNT ")
		if !ok {
			t.Fatalf("width %d: ledger header missing", w)
		}
		for _, col := range []string{"GEMINI", "RESET", "STATE"} {
			if !strings.Contains(header, col) {
				t.Errorf("width %d: header lacks %q: %q", w, col, header)
			}
		}
		if !strings.Contains(header, "CLAUDE / GPT") && !strings.Contains(header, "CLAUDE/GPT") {
			t.Errorf("width %d: header lacks the Claude/GPT column: %q", w, header)
		}
		alpha, ok := findLine(lines, "● active")
		if !ok {
			t.Errorf("width %d: active row lost its state", w)
		} else if !strings.Contains(alpha, "5d 3h") {
			t.Errorf("width %d: active row lost its reset time: %q", w, alpha)
		}
		if w >= 80 {
			if _, ok := findLine(lines, "Antigravity Console"); !ok {
				t.Errorf("width %d: masthead subtitle missing", w)
			}
		}
	}
}

func TestLedgerRowMetricsFitTheRow(t *testing.T) {
	for rowW := 66; rowW <= 160; rowW++ {
		for _, longest := range []int{0, 21, 48} {
			checkLedgerRowMetrics(t, rowW, longest)
		}
	}
}

func checkLedgerRowMetrics(t *testing.T, rowW, longest int) {
	t.Helper()
	m := tuiLedgerRowMetricsFor(rowW, longest)
	afterName, afterTier := tuiLedgerColumnGaps(rowW)
	total := 4 + m.nameW + len(afterName) + m.tierW + len(afterTier) + m.poolCellW + 2 + m.poolCellW + 2 + m.resetW + 2 + m.stateW
	if m.showEmail {
		total += 1 + m.emailW
	}
	if total != rowW {
		t.Errorf("rowW %d: columns add up to %d", rowW, total)
	}
	a := &Application{p: makePalette(false)}
	hdr := stripEscapes(a.tuiHorizonLedgerColumnHeaders("en", rowW, longest, false))
	wantTierCol := 4 + m.nameW + len(afterName)
	if m.showEmail {
		wantTierCol += 1 + m.emailW
	}
	if got := strings.Index(hdr, "TIER"); got != wantTierCol {
		t.Errorf("rowW %d longest %d: TIER header col = %d, want %d (%q)", rowW, longest, got, wantTierCol, hdr)
	}
	if m.resetW < 7 {
		t.Errorf("rowW %d: reset column %d is too narrow for a duration", rowW, m.resetW)
	}
	if m.nameW < 8 {
		t.Errorf("rowW %d: name column %d", rowW, m.nameW)
	}
	if m.showEmail && (m.emailW > ledgerEmailMaxW || (longest <= ledgerEmailMaxW && m.emailW != longest)) {
		t.Errorf("rowW %d longest %d: email column %d", rowW, longest, m.emailW)
	}
	if longest == 0 && m.showEmail {
		t.Errorf("rowW %d: email column open with no emails", rowW)
	}
}

func TestCompactDurationFitsSevenColumns(t *testing.T) {
	cases := map[time.Duration]string{
		5*24*time.Hour + 3*time.Hour:                   "5d 3h",
		6*24*time.Hour + 23*time.Hour + 59*time.Minute: "6d 23h",
		22*time.Hour + 43*time.Minute:                  "22h 43m",
		12 * time.Minute:                               "12m",
	}
	for d, want := range cases {
		if got := compactDuration(d.Seconds()); got != want {
			t.Errorf("compactDuration(%v) = %q, want %q", d, got, want)
		}
	}
}
