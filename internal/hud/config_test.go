package hud

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUserConfigNormalizePresetsAndPersistence(t *testing.T) {
	cfgDir := t.TempDir()
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	_ = os.WriteFile(settingsPath, []byte(`{"colorScheme":"nord"}`), 0o600)

	env := envMap(map[string]string{
		"AGY_STATUSLINE_CONFIG_DIR": cfgDir,
		"AGY_SETTINGS_PATH":         settingsPath,
	})

	if def := DefaultUserConfig(); !def.IsDefault() {
		t.Fatalf("expected DefaultUserConfig to be default: %+v", def)
	}

	// Normalization collapses explicit defaults to zero value and clamps bounds.
	explicitDefaults := UserConfig{
		Theme:            "Tokyo Night",
		GaugeStyle:       GaugeLaser,
		SeparatorStyle:   SepDot,
		PillStyle:        PillSolid,
		BarScale:         BarScaleNormal,
		GitRefresh:       GitRefreshAdaptive,
		LowQuotaAlertPct: 25,
	}.Normalize()
	if explicitDefaults.Theme != "tokyo-night" {
		t.Fatalf("expected canonical theme tokyo-night, got %q", explicitDefaults.Theme)
	}
	if explicitDefaults.GaugeStyle != "" || explicitDefaults.SeparatorStyle != "" ||
		explicitDefaults.PillStyle != "" || explicitDefaults.BarScale != "" ||
		explicitDefaults.GitRefresh != "" || explicitDefaults.LowQuotaAlertPct != 0 {
		t.Fatalf("expected explicit defaults to normalize to zero values: %+v", explicitDefaults)
	}
	if low := (UserConfig{LowQuotaAlertPct: 3}).Normalize(); low.LowQuotaAlertPct != 10 {
		t.Fatalf("expected LowQuotaAlertPct clamp to 10, got %d", low.LowQuotaAlertPct)
	}
	if high := (UserConfig{LowQuotaAlertPct: 90}).Normalize(); high.LowQuotaAlertPct != 50 {
		t.Fatalf("expected LowQuotaAlertPct clamp to 50, got %d", high.LowQuotaAlertPct)
	}

	// Presets preserve appearance and realtime settings while setting widget visibilities.
	base := UserConfig{
		Theme:            "catppuccin",
		GaugeStyle:       GaugeDots,
		SeparatorStyle:   SepPipe,
		PillStyle:        PillMinimal,
		BarScale:         BarScaleWide,
		NoBlink:          true,
		GitRefresh:       GitRefreshFast,
		LowQuotaAlertPct: 35,
	}
	compact := PresetCompactConfig(base)
	if compact.Theme != "catppuccin" || compact.GaugeStyle != GaugeDots || compact.SingleLine || !compact.HideGitDetails || !compact.HideFleetSummary {
		t.Fatalf("unexpected compact preset: %+v", compact)
	}
	minimal := PresetMinimalConfig(base)
	if !minimal.SingleLine || !minimal.HideFleet || !minimal.HideCost || minimal.Theme != "catppuccin" || minimal.LowQuotaAlertPct != 35 {
		t.Fatalf("unexpected minimal preset: %+v", minimal)
	}
	full := PresetFullConfig(minimal)
	if full.SingleLine || full.HideFleet || full.HideCost || full.GaugeStyle != GaugeDots || full.LowQuotaAlertPct != 35 {
		t.Fatalf("unexpected full preset: %+v", full)
	}

	// Legacy theme file is picked up by LoadUserConfig and cleaned up on SaveUserConfig.
	legacyPath := ResolveThemeConfigPath(env)
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte("dracula\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loadedLegacy := LoadUserConfig(env)
	if loadedLegacy.Theme != "dracula" {
		t.Fatalf("expected LoadUserConfig to inherit legacy theme dracula, got %+v", loadedLegacy)
	}

	loadedLegacy.GaugeStyle = GaugeBraille
	cfgPath, err := SaveUserConfig(loadedLegacy, env)
	if err != nil {
		t.Fatalf("SaveUserConfig failed: %v", err)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("expected SaveUserConfig to remove legacy theme file %s, err=%v", legacyPath, err)
	}
	reloaded := LoadUserConfig(env)
	if !reloaded.Equal(loadedLegacy) {
		t.Fatalf("config round-trip mismatch: got %+v want %+v", reloaded, loadedLegacy)
	}

	// SaveThemePreference & ClearThemePreference keep config.json synchronized.
	if _, _, err := SaveThemePreference("gruvbox", env); err != nil {
		t.Fatalf("SaveThemePreference failed: %v", err)
	}
	afterTheme := LoadUserConfig(env)
	if afterTheme.Theme != "gruvbox" || afterTheme.GaugeStyle != GaugeBraille {
		t.Fatalf("SaveThemePreference did not preserve config.json fields: %+v", afterTheme)
	}
	if gotName, gotSrc := ResolveTheme("", env); gotName != "gruvbox" || gotSrc != "config" {
		t.Fatalf("ResolveTheme got (%q,%q), want (gruvbox,config)", gotName, gotSrc)
	}
	if gotAuto, autoSrc := ResolveAutoTheme(env); gotAuto != "nord" || autoSrc != "settings.json" {
		t.Fatalf("ResolveAutoTheme got (%q,%q), want (nord,settings.json)", gotAuto, autoSrc)
	}

	if _, removed, err := ClearThemePreference(env); err != nil || !removed {
		t.Fatalf("ClearThemePreference failed: removed=%v err=%v", removed, err)
	}
	afterClear := LoadUserConfig(env)
	if afterClear.Theme != "" || afterClear.GaugeStyle != GaugeBraille {
		t.Fatalf("ClearThemePreference did not clear theme cleanly: %+v", afterClear)
	}

	// ResetUserConfig removes config.json cleanly.
	if gotPath, removed, err := ResetUserConfig(env); err != nil || !removed || gotPath != cfgPath {
		t.Fatalf("ResetUserConfig failed: path=%q removed=%v err=%v", gotPath, removed, err)
	}
	if !LoadUserConfig(env).IsDefault() {
		t.Fatalf("expected default config after ResetUserConfig")
	}
}

func TestHUDCustomizationStylesAndWidgetToggles(t *testing.T) {
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	env := envMap(map[string]string{"TERM": "xterm-256color"})

	// Verify every gauge style and separator renders with valid width and balanced ANSI.
	for _, gOpt := range GaugeStyles() {
		for _, sOpt := range SeparatorStyles() {
			for _, pOpt := range PillStyles() {
				for _, bOpt := range BarScales() {
					cfg := UserConfig{
						Theme:          "tokyo-night",
						GaugeStyle:     GaugeStyle(gOpt.ID),
						SeparatorStyle: SeparatorStyle(sOpt.ID),
						PillStyle:      PillStyle(pOpt.ID),
						BarScale:       BarScale(bOpt.ID),
					}
					out := RenderDemoWithConfig(142, "idle", cfg, now, env)
					for idx, ln := range strings.Split(out, "\n") {
						if w := DisplayWidth(stripANSI(ln)); w > 142 {
							t.Fatalf("%s/%s/%s/%s line %d overflowed: %d > 142", gOpt.ID, sOpt.ID, pOpt.ID, bOpt.ID, idx+1, w)
						}
						if strings.Count(ln, "\x1b[") != 2*strings.Count(ln, "\x1b[0m") {
							t.Fatalf("%s/%s/%s/%s line %d unbalanced ANSI", gOpt.ID, sOpt.ID, pOpt.ID, bOpt.ID, idx+1)
						}
					}
				}
			}
		}
	}

	// Verify ASCII gauge + pipe separator + minimal pill + widget toggles.
	noColorEnv := envMap(map[string]string{"NO_COLOR": "1"})
	custom := UserConfig{
		GaugeStyle:       GaugeASCII,
		SeparatorStyle:   SepPipe,
		PillStyle:        PillMinimal,
		HideTier:         true,
		HideQuota7d:      true,
		HideCost:         true,
		HideTitle:        true,
		HideFleetSummary: true,
	}
	out := RenderDemoWithConfig(142, "idle", custom, now, noColorEnv)
	lines := strings.Split(out, "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d:\n%s", len(lines), out)
	}
	if !strings.Contains(lines[0], "#") || !strings.Contains(lines[0], " │ ") {
		t.Fatalf("expected ASCII gauge and pipe separator in row 1, got %q", lines[0])
	}
	if strings.Contains(lines[0], "ULTRA") || strings.Contains(lines[0], "7d") || strings.Contains(lines[0], "$0.42") || strings.Contains(lines[0], "‹Cockpit HUD›") {
		t.Fatalf("hidden row 1 widgets leaked into output: %q", lines[0])
	}
	if strings.Contains(lines[1], "SWAP READY") || strings.Contains(lines[1], "FLEET") {
		t.Fatalf("hidden fleet summary leaked into row 2: %q", lines[1])
	}

	// HideAccount + confirm state must not render a dangling "·" before CONFIRM.
	confirmAnon := RenderDemoWithConfig(120, "confirm", UserConfig{HideAccount: true}, now, noColorEnv)
	if strings.Contains(confirmAnon, "· CONFIRM") {
		t.Fatalf("unexpected dangling separator before CONFIRM when account is hidden: %q", confirmAnon)
	}
	if !strings.Contains(confirmAnon, "◉ CONFIRM") {
		t.Fatalf("expected clean '◉ CONFIRM' pill when account is hidden, got %q", confirmAnon)
	}

	// NoBlink suppresses SGR blink attribute (\x1b[...;5;...m).
	blinky := RenderDemoWithConfig(120, "confirm", UserConfig{Theme: "tokyo-night", NoBlink: false}, now, env)
	calm := RenderDemoWithConfig(120, "confirm", UserConfig{Theme: "tokyo-night", NoBlink: true}, now, env)
	if !strings.Contains(blinky, "\x1b[1;5;") {
		t.Fatalf("expected blink escape in default confirm state, got %q", blinky)
	}
	if strings.Contains(calm, "\x1b[1;5;") || strings.Contains(calm, "\x1b[5;") {
		t.Fatalf("NoBlink=true emitted SGR blink sequence: %q", calm)
	}

	// LowQuotaAlertPct controls when low-quota inline/fleet swap triggers (demo 5h = 9%, 7d = 47%).
	// Raise threshold test on 60% quota: at threshold 25% -> not low; at 45% -> not low? Wait: demo 5h is 9% (< 10%).
	// Use Render with 35% quota: 25% threshold = no swap pill; 45% threshold = SWAP READY.
	stateDir := t.TempDir()
	swapDir := writeMockAgySwap(t, now)
	renderEnv := envMap(map[string]string{
		"AGY_SWAP_DIR":             swapDir,
		"AGY_STATUSLINE_STATE_DIR": stateDir,
		"NO_COLOR":                 "1",
	})
	d35 := &StatusLineData{
		ConversationID: "thresh",
		Email:          "alex@example.com",
		TerminalWidth:  130,
		Model:          &ModelInfo{ID: "gemini-pro-orchestrator"},
		ContextWindow:  &ContextInfo{ContextWindowSize: 200_000, UsedPercentage: f64Ptr(20)},
		Quota: map[string]QuotaBucket{
			"gemini-5h": {RemainingFraction: f64Ptr(0.35), ResetInSeconds: i64Ptr(3600)},
		},
	}
	outDefaultThresh := Render(d35, now, renderEnv, RenderOptions{Config: &UserConfig{LowQuotaAlertPct: 25}})
	outHighThresh := Render(d35, now, renderEnv, RenderOptions{Config: &UserConfig{LowQuotaAlertPct: 45}})
	if strings.Contains(outDefaultThresh, "SWAP READY") {
		t.Fatalf("did not expect SWAP READY at 35%% with threshold 25%%:\n%s", outDefaultThresh)
	}
	if !strings.Contains(outHighThresh, "SWAP READY") {
		t.Fatalf("expected SWAP READY at 35%% with threshold 45%%:\n%s", outHighThresh)
	}
}

func TestGitRefreshProfilesAndReadOnlyPreviews(t *testing.T) {
	data := &StatusLineData{AgentState: "idle"}
	if ttl := effectiveGitTTLWithProfile(data, GitDetail{}, nil, GitRefreshFast); ttl != 4*time.Second {
		t.Fatalf("expected fast clean TTL 4s, got %v", ttl)
	}
	if ttl := effectiveGitTTLWithProfile(data, GitDetail{Dirty: true}, nil, GitRefreshBattery); ttl != 5*time.Second {
		t.Fatalf("expected battery dirty TTL 5s, got %v", ttl)
	}
	if ttl := effectiveGitTTLWithProfile(data, GitDetail{}, envMap(map[string]string{"AGY_STATUSLINE_GIT_TTL_MS": "900"}), GitRefreshBattery); ttl != 900*time.Millisecond {
		t.Fatalf("expected env TTL override 900ms, got %v", ttl)
	}

	// Verify RenderLivePreviewWithConfig performs zero disk writes in stateDir/configDir while reading real git/agy-swap.
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	stateDir := t.TempDir()
	cfgDir := t.TempDir()
	swapDir := writeMockAgySwap(t, now)
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "feat/studio")
	_ = os.WriteFile(filepath.Join(repo, "a.txt"), []byte("x\n"), 0o644)
	runGit("add", "a.txt")
	runGit("commit", "-m", "init")

	env := envMap(map[string]string{
		"AGY_STATUSLINE_STATE_DIR":  stateDir,
		"AGY_STATUSLINE_CONFIG_DIR": cfgDir,
		"AGY_SWAP_DIR":              swapDir,
		"NO_COLOR":                  "1",
	})
	live := RenderLivePreviewWithConfig(140, repo, "idle", UserConfig{}, now, env)
	if !strings.Contains(live, "⎇ feat/studio") || !strings.Contains(live, "Dev Pro") {
		t.Fatalf("expected live git branch and real agy-swap reserve in live preview, got:\n%s", live)
	}
	if entries, err := os.ReadDir(stateDir); err != nil || len(entries) != 0 {
		t.Fatalf("expected zero writes in stateDir during read-only preview, got entries=%v err=%v", entries, err)
	}
	if entries, err := os.ReadDir(cfgDir); err != nil || len(entries) != 0 {
		t.Fatalf("expected zero writes in cfgDir during read-only preview, got entries=%v err=%v", entries, err)
	}

	// Verify ResolveThemeStyles handles TrueColor, ANSI-16, and NO_COLOR cleanly.
	tc := ResolveThemeStyles("tokyo-night", true)
	if !tc.ColorEnabled || tc.ANSI16 || !strings.Contains(tc.ActiveTab, "38;2;") {
		t.Fatalf("unexpected TrueColor ThemeStyles: %+v", tc)
	}
	a16 := ResolveThemeStyles("terminal", true)
	if !a16.ColorEnabled || !a16.ANSI16 || a16.SelectedRow != "\x1b[7m" {
		t.Fatalf("unexpected ANSI-16 ThemeStyles: %+v", a16)
	}
	nc := ResolveThemeStyles("tokyo-night", false)
	if nc.ColorEnabled || nc.ActiveTab != "" || nc.Reset != "" {
		t.Fatalf("unexpected NO_COLOR ThemeStyles: %+v", nc)
	}

	// HardTruncateANSI must preserve exact-width lines without appending ellipsis.
	exact := "\x1b[32mhello\x1b[0m"
	if got := HardTruncateANSI(exact, 5, true); got != exact {
		t.Fatalf("exact-width HardTruncateANSI truncated unexpectedly: got %q want %q", got, exact)
	}
	if got := HardTruncateANSI(exact, 4, true); got != "\x1b[32mhel…\x1b[0m" {
		t.Fatalf("overflow HardTruncateANSI got %q", got)
	}
}

func TestLowQuotaAlertPctNegativeClampsToZero(t *testing.T) {
	got := (UserConfig{LowQuotaAlertPct: -5}).Normalize()
	if got.LowQuotaAlertPct != 0 {
		t.Fatalf("Normalize(-5).LowQuotaAlertPct = %d, want 0", got.LowQuotaAlertPct)
	}
	if low := (UserConfig{LowQuotaAlertPct: 5}).Normalize().LowQuotaAlertPct; low != 10 {
		t.Fatalf("Normalize(5).LowQuotaAlertPct = %d, want 10", low)
	}
}
