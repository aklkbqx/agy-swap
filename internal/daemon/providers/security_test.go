package providers

import (
	"context"
	"strings"
	"testing"
)

func TestProvidersRejectLeadingDashAndControlChars(t *testing.T) {
	r := &fakeRunner{bins: map[string]string{
		"agy-swap": "/usr/local/bin/agy-swap",
		"cswap":    "/usr/local/bin/cswap",
		"claude":   "/usr/local/bin/claude",
		"gemini":   "/usr/local/bin/gemini",
		"codex":    "/usr/local/bin/codex",
	}}

	agy := NewAgyAdapter(nil, t.TempDir(), "", r)
	if _, err := agy.Swap(context.Background(), SwapRequest{Account: "--evil", Family: "gemini"}); err == nil {
		t.Fatal("expected AgyAdapter.Swap to reject leading-dash account")
	}
	if _, err := agy.Swap(context.Background(), SwapRequest{Account: "best", Family: "--evil"}); err == nil {
		t.Fatal("expected AgyAdapter.Swap to reject leading-dash family")
	}
	res, err := agy.Swap(context.Background(), SwapRequest{Account: "alice@example.test", NoRestartIDE: true})
	if err != nil {
		t.Fatalf("AgyAdapter.Swap valid account: %v", err)
	}
	if !res.Switched || len(r.calls) == 0 {
		t.Fatalf("expected Swap to invoke runner, got calls=%v", r.calls)
	}
	lastAgy := r.calls[len(r.calls)-1]
	if idxDash, idxFlag := indexOf(lastAgy, "--"), indexOf(lastAgy, "--no-restart-ide"); idxDash < 0 || idxFlag < 0 || idxFlag > idxDash {
		t.Fatalf("expected --no-restart-ide before --, got %v", lastAgy)
	}

	claude := NewClaudeAdapter(r)
	if _, err := claude.Swap(context.Background(), SwapRequest{Account: "-bad"}); err == nil {
		t.Fatal("expected ClaudeAdapter.Swap to reject leading-dash account")
	}
	if _, _, err := claude.BuildIsolatedLaunch("-bad", nil); err == nil {
		t.Fatal("expected ClaudeAdapter.BuildIsolatedLaunch to reject leading-dash account")
	}

	codex := NewCodexAdapter(t.TempDir(), r)
	if _, _, err := codex.BuildIsolatedLaunch("profile:../escape", nil); err == nil {
		t.Fatal("expected CodexAdapter.BuildIsolatedLaunch to reject traversal profile")
	}
	if _, _, err := codex.BuildIsolatedLaunch("profile:-bad", nil); err == nil {
		t.Fatal("expected CodexAdapter.BuildIsolatedLaunch to reject leading-dash profile")
	}

	gem := NewGeminiAdapter(t.TempDir(), agy, r)
	if _, _, err := gem.BuildIsolatedLaunch("profile:-bad", nil); err == nil {
		t.Fatal("expected GeminiAdapter.BuildIsolatedLaunch to reject leading-dash profile")
	}
	if _, _, err := gem.BuildIsolatedLaunch("profile:../escape", nil); err == nil {
		t.Fatal("expected GeminiAdapter.BuildIsolatedLaunch to reject traversal profile")
	}
	if _, _, err := gem.BuildIsolatedLaunch("bad\x03acct", nil); err == nil {
		t.Fatal("expected GeminiAdapter.BuildIsolatedLaunch to reject control byte account")
	}
	if _, err := ValidateCLIArg("account", "-bad", true); err == nil {
		t.Fatal("expected ValidateCLIArg to reject leading-dash")
	}
	if ValidateEnvKey("BAD-KEY") || !ValidateEnvKey("GOOD_KEY_1") {
		t.Fatal("ValidateEnvKey check mismatch")
	}
	if _, _, err := ValidateCLIArgForTest(claude, "-bad"); err == nil {
		t.Fatal("expected ValidateCLIArgForTest to fail")
	}
}

func indexOf(haystack []string, needle string) int {
	for i, s := range haystack {
		if strings.TrimSpace(s) == needle {
			return i
		}
	}
	return -1
}

// ValidateCLIArgForTest helper exercises RejectControlChars indirectly through Switch dry-run.
func ValidateCLIArgForTest(c *ClaudeAdapter, arg string) ([]string, map[string]string, error) {
	return c.BuildIsolatedLaunch(arg, nil)
}
