package hud

import (
	"strings"
	"testing"
)

func TestSpanSanitizationStripsEscapeAndBidiFromUntrustedText(t *testing.T) {
	evil := "demo\x1b[31mRED\x1b[0m\x1b]8;;https://evil\x07\u202e\n"
	g := group{
		{raw: "\x1b]8;;agy-swap://safe\x1b\\"},
		{text: evil},
		{raw: "\x1b]8;;\x1b\\"},
	}
	w, rendered := renderSpans(g, theme{})
	if strings.Contains(rendered, "[31m") || strings.Contains(rendered, "https://evil") || strings.ContainsRune(rendered, '\u202e') {
		t.Fatalf("untrusted ANSI/OSC/Bidi leaked into rendered spans: %q", rendered)
	}
	if !strings.Contains(rendered, "agy-swap://safe") {
		t.Fatalf("trusted sp.raw OSC8 link must be preserved: %q", rendered)
	}
	if w != spansWidth(g) || w != len("demoRED ") {
		t.Fatalf("spansWidth=%d renderSpans w=%d rendered=%q", spansWidth(g), w, rendered)
	}
}
