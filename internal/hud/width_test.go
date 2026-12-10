package hud

import (
	"strings"
	"testing"
)

func TestDisplayWidthANSIAndTruncateSupportOSC8(t *testing.T) {
	oscST := "\x1b]8;id=acc1;agy-swap://switch?k=0123456789ab&p=1&b=2&n=0123456789abcdef\x1b\\" +
		"\x1b[32mDev กุ้ง\x1b[0m" +
		"\x1b]8;;\x1b\\"
	// "Dev " (4) + "ก" (1) + "ุ" (0) + "้" (0) + "ง" (1) = 6 display columns.
	if got := DisplayWidthANSI(oscST); got != 6 {
		t.Fatalf("DisplayWidthANSI(OSC8 ST + Thai) = %d, want 6", got)
	}

	oscBEL := "\x1b]8;;agy-swap://switch?k=0123456789ab&p=1&b=2&n=0123456789abcdef\x07" +
		"Chip" +
		"\x1b]8;;\x07"
	if got := DisplayWidthANSI(oscBEL); got != 4 {
		t.Fatalf("DisplayWidthANSI(OSC8 BEL) = %d, want 4", got)
	}

	if got := hardTruncateANSI(oscST, 6, true); got != oscST {
		t.Fatalf("exact-width OSC8 link should not truncate: got %q", got)
	}

	trunc := hardTruncateANSI(oscST, 5, true)
	if got := DisplayWidthANSI(trunc); got != 5 {
		t.Fatalf("truncated OSC8 display width = %d, want 5 (got %q)", got, trunc)
	}
	if !strings.Contains(trunc, "\x1b]8;;\x1b\\") {
		t.Fatalf("mid-link truncation must close OSC 8 cleanly: %q", trunc)
	}
	if !strings.HasSuffix(trunc, "…\x1b[0m") {
		t.Fatalf("truncated colored string should end with ellipsis + SGR reset: %q", trunc)
	}
}
