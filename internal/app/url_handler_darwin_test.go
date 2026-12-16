//go:build darwin

package app

import (
	"strings"
	"testing"
)

func TestDarwinHandlerObjCSourceIncludesClickDebug(t *testing.T) {
	src := darwinHandlerObjCSource(`/Users/test/.local/bin/agy-swap`)
	for _, want := range []string{
		"journals/click-debug.jsonl",
		"AGY_SWAP_CLICK_DEBUG",
		"agyAppendClickDebug",
		"[redacted:%lu]",
		"([?&](?:n|sig)=)",
		"NSPipe",
		"stderr_preview",
		"no_get_url_apple_event_within_1500ms",
		`@"timeout"`,
		`@"get_url"`,
		`@"exec_done"`,
		`@"url_rejected"`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("expected %q in darwinHandlerObjCSource", want)
		}
	}
}

func TestDarwinHandlerRejectsNewlinesInBinPathAndGuardsAppleScriptScheme(t *testing.T) {
	if err := validateDarwinHandlerBinPath("/usr/local/bin/agy-swap\nrm -rf /"); err == nil {
		t.Fatal("expected newline in binPath to be rejected")
	}
	if err := validateDarwinHandlerBinPath("/usr/local/bin/agy-swap"); err != nil {
		t.Fatalf("valid binPath rejected: %v", err)
	}
	script := darwinAppleScriptHandlerSource("/usr/local/bin/agy-swap")
	if !strings.Contains(script, "agy-swap://") || !strings.Contains(script, "512") {
		t.Fatalf("AppleScript fallback must validate agy-swap:// prefix and length <= 512:\n%s", script)
	}
}
