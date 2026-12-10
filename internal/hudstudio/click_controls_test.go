package hudstudio

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

func TestSetupTabClickSwitchAndHandlerControls(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	installed := false
	installCalls := 0
	uninstallCalls := 0

	m := NewModel(Options{
		Version: "test",
		BuildID: "test",
		Out:     &out,
		Getenv: func(k string) string {
			if k == "AGY_STATUSLINE_CONFIG_DIR" {
				return t.TempDir()
			}
			return ""
		},
		Now: func() time.Time { return now },
		InstallClickHandler: func() (string, error) {
			installCalls++
			installed = true
			return "cocoa-objc (/Applications/AgySwapHandler.app)", nil
		},
		UninstallClickHandler: func() (string, error) {
			uninstallCalls++
			installed = false
			return "removed handler", nil
		},
		ClickHandlerStatus: func() (bool, string) {
			if installed {
				return true, "cocoa-objc"
			}
			return false, "not registered"
		},
	}, 120, 36)
	m.switchTab(TabSetup)

	selectByID := func(id string) *tabItem {
		for idx := range m.items {
			if m.items[idx].id == id {
				m.cursors[TabSetup] = idx
				return &m.items[idx]
			}
		}
		t.Fatalf("Setup tab missing item %q", id)
		return nil
	}

	// 1. Cycle Click to Switch through auto -> osc8 -> pty -> off -> auto.
	selectByID("click-switch-mode")
	if got := m.draft.EffectiveClickSwitch(); got != hud.ClickSwitchAuto {
		t.Fatalf("initial ClickSwitch = %q, want auto", got)
	}
	m.adjustCurrent(1)
	if got := m.draft.EffectiveClickSwitch(); got != hud.ClickSwitchOSC8 {
		t.Fatalf("after step 1 ClickSwitch = %q, want osc8", got)
	}
	m.adjustCurrent(1)
	if got := m.draft.EffectiveClickSwitch(); got != hud.ClickSwitchPTY {
		t.Fatalf("after step 2 ClickSwitch = %q, want pty", got)
	}
	m.adjustCurrent(1)
	if got := m.draft.EffectiveClickSwitch(); got != hud.ClickSwitchOff {
		t.Fatalf("after step 3 ClickSwitch = %q, want off", got)
	}

	// 2. Toggle Allow Cooldown Click (default false -> true).
	selectByID("allow-cooldown-click")
	if m.draft.AllowCooldownClick {
		t.Fatalf("initial AllowCooldownClick should be false")
	}
	m.activateCurrent()
	if !m.draft.AllowCooldownClick {
		t.Fatalf("expected AllowCooldownClick toggled true")
	}

	// 3. Toggle Supervisor Badges (default enabled -> HideSupervisorState=true -> false).
	selectByID("supervisor-badges")
	if m.draft.HideSupervisorState {
		t.Fatalf("initial HideSupervisorState should be false (badges ON)")
	}
	m.activateCurrent()
	if !m.draft.HideSupervisorState {
		t.Fatalf("expected HideSupervisorState=true after toggling badges off")
	}

	// 4. Native Click Handler toggle: installs when absent, uninstalls when present.
	it := selectByID("click-handler-toggle")
	if it.badge != "Not registered" {
		t.Fatalf("initial handler badge = %q, want 'Not registered'", it.badge)
	}
	m.activateCurrent()
	if installCalls != 1 || !installed {
		t.Fatalf("expected install callback invocation, calls=%d installed=%v", installCalls, installed)
	}
	itAfterInstall := selectByID("click-handler-toggle")
	if !strings.Contains(itAfterInstall.badge, "Registered") {
		t.Fatalf("expected Registered badge after install, got %q", itAfterInstall.badge)
	}
	m.activateCurrent()
	if uninstallCalls != 1 || installed {
		t.Fatalf("expected uninstall callback invocation, calls=%d installed=%v", uninstallCalls, installed)
	}
}
