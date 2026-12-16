package hudipc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClickDebugEnabledAndVerbose(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	if ClickDebugEnabled(nil) {
		t.Fatal("expected nil getenv to default enabled=false")
	}
	if ClickDebugEnabled(env(map[string]string{})) {
		t.Fatal("expected empty env to default enabled=false")
	}
	for _, on := range []string{"1", "true", "YES", "on", "verbose", "2"} {
		if !ClickDebugEnabled(env(map[string]string{"AGY_SWAP_CLICK_DEBUG": on})) {
			t.Fatalf("expected AGY_SWAP_CLICK_DEBUG=%q to enable logging", on)
		}
	}
	for _, off := range []string{"0", "false", "OFF", "no"} {
		if ClickDebugEnabled(env(map[string]string{"AGY_SWAP_CLICK_DEBUG": off})) {
			t.Fatalf("expected AGY_SWAP_CLICK_DEBUG=%q to disable logging", off)
		}
	}
	if ClickDebugEnabled(env(map[string]string{"AGY_SWAP_CLICK_DEBUG": "1", "AGY_SWAP_TRACE": "0"})) {
		t.Fatal("expected AGY_SWAP_TRACE=0 to disable click debug logging even when AGY_SWAP_CLICK_DEBUG=1")
	}
	if ClickDebugVerbose(env(map[string]string{"AGY_SWAP_CLICK_DEBUG": "1"})) {
		t.Fatal("expected AGY_SWAP_CLICK_DEBUG=1 not to enable verbose")
	}
	for _, v := range []string{"verbose", "VERBOSE", "2"} {
		if !ClickDebugVerbose(env(map[string]string{"AGY_SWAP_CLICK_DEBUG": v})) {
			t.Fatalf("expected AGY_SWAP_CLICK_DEBUG=%q to enable verbose", v)
		}
	}
}

func TestClickDebugRedactionAndEscapePreview(t *testing.T) {
	rawURL := "agy-swap://switch?k=4d283343ca40&p=71713&b=5989165&n=abcdef0123456789"
	redacted := RedactClickURL(rawURL)
	if strings.Contains(redacted, "abcdef0123456789") {
		t.Fatalf("expected HMAC signature redacted, got %q", redacted)
	}
	if !strings.Contains(redacted, "n=[redacted:16]") || !strings.Contains(redacted, "k=4d283343ca40") {
		t.Fatalf("unexpected redacted click URL: %q", redacted)
	}

	malformed := "agy-swap://switch?k=4d283343ca40&n=deadbeef12345678\x07\x1b"
	redactedMalformed := RedactClickURL(malformed)
	if strings.Contains(redactedMalformed, "deadbeef12345678") || !strings.Contains(redactedMalformed, "n=[redacted:16]") {
		t.Fatalf("expected malformed URL signature scrubbed, got %q", redactedMalformed)
	}

	sigParamURL := RedactClickURL("agy-swap://exec?k=4d283343ca40&sig=deadbeef12345678")
	if strings.Contains(sigParamURL, "deadbeef12345678") || !strings.Contains(sigParamURL, "sig=[redacted:16]") {
		t.Fatalf("expected sig= URL signature scrubbed, got %q", sigParamURL)
	}

	scrubbed := SanitizeClickDebugString("Bearer ya29.secret_tok\nline2 sk-1234567890abcdef", 256)
	if strings.Contains(scrubbed, "secret_tok") || strings.Contains(scrubbed, "1234567890abcdef") || strings.Contains(scrubbed, "\n") {
		t.Fatalf("expected secret tokens and newlines scrubbed, got %q", scrubbed)
	}

	prev := FormatEscapePreview([]byte("\x1b[<0;12;35M\r\n"), 64)
	if prev != `ESC[<0;12;35M\r\n` {
		t.Fatalf("unexpected FormatEscapePreview: %q", prev)
	}
}

func TestClickDebugAppendRotateReadFilterAndClear(t *testing.T) {
	swapDir := t.TempDir()
	envOn := func(k string) string {
		if k == "AGY_SWAP_CLICK_DEBUG" {
			return "1"
		}
		return ""
	}

	err := appendClickDebugEventWithLimit(swapDir, ClickDebugEvent{
		PID:       101,
		SupPID:    100,
		Component: "HUD",
		Event:     "Hitmap_Written",
		Outcome:   "ok",
		Data: map[string]any{
			"row_signatures": map[int]string{0: "● Tase 05 100%", 1: "GEM 5h"},
			"click_secret":   "super-secret-hex",
			"hmac_sig":       "abcdef0123456789",
			"user_input":     "do not log",
			"width":          120,
		},
	}, envOn, 200)
	if err != nil {
		t.Fatalf("append 1: %v", err)
	}

	// Second append forces rotation under maxBytes=200 while preserving chronological read order.
	err = appendClickDebugEventWithLimit(swapDir, ClickDebugEvent{
		PID:       202,
		SupPID:    200,
		Component: "pty",
		Event:     "click_dispatched",
		Outcome:   "ok",
		Reason:    "matched",
		Data: map[string]any{
			"request_id": "pty-200-1",
		},
	}, envOn, 200)
	if err != nil {
		t.Fatalf("append 2: %v", err)
	}

	logPath := ClickDebugLogPath(swapDir)
	if _, statErr := os.Stat(logPath + ".1"); statErr != nil {
		t.Fatalf("expected rotated backup %s.1: %v", logPath, statErr)
	}
	info, statErr := os.Stat(logPath)
	if statErr != nil {
		t.Fatalf("expected active log %s: %v", logPath, statErr)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions on %s, got %#o", logPath, perm)
	}

	events, readErr := ReadClickDebugEvents(swapDir, ClickDebugFilter{Limit: 50})
	if readErr != nil {
		t.Fatalf("ReadClickDebugEvents: %v", readErr)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events across rotated + active files, got %d", len(events))
	}
	if events[0].Component != "hud" || events[0].Event != "hitmap_written" {
		t.Fatalf("unexpected first event: %+v", events[0])
	}
	if _, hasSecret := events[0].Data["click_secret"]; hasSecret {
		t.Fatalf("banned key click_secret leaked: %+v", events[0].Data)
	}
	if _, hasSig := events[0].Data["hmac_sig"]; hasSig {
		t.Fatalf("banned key hmac_sig leaked: %+v", events[0].Data)
	}
	if _, hasUserInput := events[0].Data["user_input"]; hasUserInput {
		t.Fatalf("banned key user_input leaked: %+v", events[0].Data)
	}
	if _, hasRowSigs := events[0].Data["row_signatures"]; !hasRowSigs {
		t.Fatalf("expected row_signatures preserved in sanitized data, got %+v", events[0].Data)
	}

	byPID, err := ReadClickDebugEvents(swapDir, ClickDebugFilter{PID: 200, Limit: 10})
	if err != nil || len(byPID) != 1 || byPID[0].Event != "click_dispatched" {
		t.Fatalf("expected SupPID filter to match event 2, got err=%v events=%+v", err, byPID)
	}

	byComp, err := ReadClickDebugEvents(swapDir, ClickDebugFilter{Component: "HUD", Limit: 10})
	if err != nil || len(byComp) != 1 || byComp[0].PID != 101 {
		t.Fatalf("expected component filter to match event 1, got err=%v events=%+v", err, byComp)
	}

	if clearErr := ClearClickDebugLog(swapDir); clearErr != nil {
		t.Fatalf("ClearClickDebugLog: %v", clearErr)
	}
	for _, p := range []string{logPath, logPath + ".1"} {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Fatalf("expected %s removed after ClearClickDebugLog, got err=%v", p, statErr)
		}
	}
	// Ensure dir remains clean with no leftover files after clear.
	entries, err := os.ReadDir(filepath.Dir(logPath))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty journals dir after clear, got %d entries", len(entries))
	}
}
