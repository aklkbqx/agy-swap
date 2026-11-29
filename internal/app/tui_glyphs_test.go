package app

import (
	"strings"
	"testing"
)

func TestBigNumberDrawsFiveRowDigitsFromOneBitmap(t *testing.T) {
	// Each pixel is two cells wide, so the digits come out square on a terminal.
	want := []string{
		"██████  ██████  ██  ██",
		"    ██  ██          ██",
		"██████  ██████    ██  ",
		"    ██  ██  ██  ██    ",
		"██████  ██████  ██  ██",
	}
	got := bigNumber("36%", 5)
	if len(got) != 5 {
		t.Fatalf("rows = %d", len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestBigNumberPacksThreeRowDigitsWithHalfBlocks(t *testing.T) {
	want := []string{"▀▀█ █▀▀ ▀ █", "▀▀█ █▀█ ▄▀ ", "▀▀▀ ▀▀▀ ▀ ▀"}
	got := bigNumber("36%", 3)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d = %q, want %q", i, got[i], want[i])
		}
	}
	zero := bigNumber("0%", 3)
	if zero[0] != "█▀█ ▀ █" || zero[1] != "█ █ ▄▀ " || zero[2] != "▀▀▀ ▀ ▀" {
		t.Fatalf("0%% = %q", zero)
	}
}

func TestBigNumberRowsHaveOneWidthAndUnknownRunesAreBlank(t *testing.T) {
	for _, text := range []string{"0%", "9%", "36%", "100%", "7"} {
		for _, rows := range []int{3, 5} {
			lines := bigNumber(text, rows)
			if len(lines) != rows {
				t.Fatalf("%q rows = %d", text, len(lines))
			}
			for _, line := range lines {
				if visibleWidth(line) != visibleWidth(lines[0]) {
					t.Fatalf("%q has ragged rows: %q", text, lines)
				}
			}
		}
	}
	if got := bigNumber("?", 3); strings.TrimSpace(strings.Join(got, "")) != "" {
		t.Fatalf("unknown rune drew %q", got)
	}
	if bigNumber("5", 4) != nil {
		t.Fatal("only 3 and 5 rows exist")
	}
}

func TestChipIsFilledWithColorAndBracketedWithout(t *testing.T) {
	colored := makePalette(true)
	if colored.Reset == "" {
		t.Skip("palette has no color in this environment")
	}
	chip := tuiChip(colored, colored.Yellow, "LOW")
	if !strings.Contains(chip, "\x1b[7m") || !strings.Contains(chip, " LOW ") || visibleWidth(chip) != 5 {
		t.Fatalf("chip = %q (width %d)", chip, visibleWidth(chip))
	}
	plain := tuiChip(palette{}, "", "USED UP")
	if plain != "[ USED UP ]" {
		t.Fatalf("plain chip = %q", plain)
	}
}

func TestWordmarkIsEightColumnsAndReadsAgySlashSwap(t *testing.T) {
	plain := tuiWordmark(palette{})
	if plain != "agy/swap" || visibleWidth(plain) != 8 {
		t.Fatalf("wordmark = %q (width %d)", plain, visibleWidth(plain))
	}
	colored := makePalette(true)
	if colored.Reset != "" {
		if got := tuiWordmark(colored); visibleWidth(got) != 8 || !strings.Contains(got, colored.Blue) {
			t.Fatalf("colored wordmark = %q", got)
		}
	}
}

func TestSlimNumberAndArchLogoMatchHorizonV7Spec(t *testing.T) {
	rows := slimNumber("49")
	if len(rows) != 3 {
		t.Fatalf("slimNumber rows = %d, want 3", len(rows))
	}
	want49 := []string{"╷ ╷ ╭─╮", "╰─┤ ╰─┤", "  ╵ ──╯"}
	for i := range want49 {
		if rows[i] != want49[i] {
			t.Fatalf("slimNumber(\"49\")[%d] = %q, want %q", i, rows[i], want49[i])
		}
	}
	for _, s := range []string{"0", "9", "49", "100"} {
		out := slimNumber(s)
		if len(out) != 3 {
			t.Fatalf("slimNumber(%q) len = %d", s, len(out))
		}
		for _, r := range out {
			if visibleWidth(r) != visibleWidth(out[0]) {
				t.Fatalf("slimNumber(%q) ragged width: %q", s, out)
			}
		}
	}
	arch := tuiArchLogo(palette{})
	if visibleWidth(arch[0]) != 6 || visibleWidth(arch[1]) != 6 {
		t.Fatalf("arch widths = %d, %d; want 6, 6", visibleWidth(arch[0]), visibleWidth(arch[1]))
	}
	if arch[0] != "━━┓──·" || arch[1] != "  ┗━━●" {
		t.Fatalf("arch = %q", arch)
	}
	if got := tuiCompactArch(palette{}); got != "┗━●" || visibleWidth(got) != 3 {
		t.Fatalf("compact arch = %q", got)
	}
	colored := makePalette(true)
	coloredArch := tuiArchLogo(colored)
	if visibleWidth(coloredArch[0]) != 6 || visibleWidth(coloredArch[1]) != 6 {
		t.Fatalf("colored arch widths = %d, %d; want 6, 6", visibleWidth(coloredArch[0]), visibleWidth(coloredArch[1]))
	}
	if got := tuiCompactArch(colored); visibleWidth(got) != 3 {
		t.Fatalf("colored compact arch width = %d; want 3", visibleWidth(got))
	}
}
