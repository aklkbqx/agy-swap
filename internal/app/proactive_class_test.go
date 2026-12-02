package app

import (
	"strings"
	"testing"
	"time"
)

func TestProactiveClassSwitchesWithoutHalting(t *testing.T) {
	if !agyErrClassProactive.canSwap() {
		t.Fatal("proactive class must allow a switch")
	}
	if got := agyErrorActions[agyErrClassProactive]; got != agyErrActionSwitch {
		t.Fatalf("proactive action = %q, want switch", got)
	}
	now := time.Now()
	prev := recoveryHistory{Class: agyErrClassProactive, At: now.Add(-10 * time.Second), Step: recoverySwitch}
	if got := decideRecovery(agyErrClassProactive, prev, now); got != recoverySwitch {
		t.Fatalf("proactive after proactive = %q, want switch (swap guardrails decide, not the repeat halt)", got)
	}
	if got := decideRecovery(agyErrClassProactive, recoveryHistory{}, now); got != recoverySwitch {
		t.Fatalf("first proactive = %q, want switch", got)
	}
}

func TestProactiveClassLabels(t *testing.T) {
	if got := autoSwapReasonLabel(string(agyErrClassProactive)); got != "Low quota, compacted" {
		t.Fatalf("reason label = %q", got)
	}
	lead := recoveryPromptLead(agyErrClassProactive, recoverySwitch)
	if !strings.Contains(lead, "compact") || strings.Contains(lead, "due to quota.") {
		t.Fatalf("prompt lead = %q", lead)
	}
	// Proactive is raised by the supervisor itself, never parsed from agy output.
	if info := classifyAgyErrorLine("proactive"); info.Class == agyErrClassProactive {
		t.Fatal("agy output must not classify as proactive")
	}
}
