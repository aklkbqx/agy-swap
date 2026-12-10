package hudstudio

import "testing"

func TestStripANSIRemovesCSIAndOSC8(t *testing.T) {
	in := "\x1b]8;id=1;agy-swap://switch?k=0123456789ab\x1b\\\x1b[38;2;10;20;30mDev Pro\x1b[0m\x1b]8;;\x1b\\ \x1b]0;title\x07OK"
	got := stripANSI(in)
	if got != "Dev Pro OK" {
		t.Fatalf("stripANSI = %q, want %q", got, "Dev Pro OK")
	}
}
