package colab

import (
	"bytes"
	"strings"
	"testing"
)

func TestColabRenderSanitizesAllExternalFieldsAndCapsRunnerBuffers(t *testing.T) {
	evil := "ok\x1b[31mRED\x1b[0m\x1b]8;;https://evil\x07link\x1b]8;;\x07\u202e\n"
	for _, out := range []string{
		compactTier(evil),
		shortGPUBadgeName(evil),
		formatAlertMessage(AlertItem{Slot: evil, Code: "warn", Message: evil}),
		RenderEventLine(WatchEvent{TimestampUTC: "2026-12-16T00:00:00Z", EventType: evil, Slot: evil, Summary: evil}, false),
	} {
		if strings.ContainsAny(out, "\x1b\x07") || strings.ContainsRune(out, '\u202e') || strings.Contains(out, "[31m") {
			t.Fatalf("unsanitized escape or bidi control survived colab render: %q", out)
		}
	}

	buf := cappedOutputBuffer{max: 8}
	_, _ = buf.Write([]byte("1234567890abcdef"))
	if !bytes.Equal(buf.buf.Bytes(), []byte("12345678")) {
		t.Fatalf("cappedOutputBuffer = %q, want 12345678", buf.buf.String())
	}
}
