package hud

import (
	"strings"
	"testing"
	"time"
)

func TestAllBuiltinLayoutsWidthANSIBalanceAndCapabilities(t *testing.T) {
	layouts := BuiltinLayouts()
	if len(layouts) != 8 {
		t.Fatalf("expected 8 built-in layouts, got %d", len(layouts))
	}

	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	themes := []struct {
		name string
		env  map[string]string
	}{
		{"tokyo-night", map[string]string{"TERM": "xterm-256color"}},
		{"github-light", map[string]string{"TERM": "xterm-256color"}},
		{"terminal", map[string]string{"TERM": "xterm-256color"}},
		{"tokyo-night", map[string]string{"NO_COLOR": "1"}},
	}
	widths := []int{160, 142, 96, 68, 52, 36}

	for _, l := range layouts {
		for _, tc := range themes {
			env := envMap(tc.env)
			isNoColor := tc.env["NO_COLOR"] != ""
			for _, cols := range widths {
				cfg := UserConfig{Theme: tc.name, Layout: l.ID}
				out := RenderDemoWithConfig(cols, "idle", cfg, now, env)
				if out == "" {
					t.Fatalf("layout=%s theme=%s cols=%d rendered empty output", l.ID, tc.name, cols)
				}
				lines := strings.Split(out, "\n")
				for idx, ln := range lines {
					w := DisplayWidthANSI(ln)
					if w > cols {
						t.Fatalf("layout=%s theme=%s cols=%d line %d overflowed: %d > %d\n%q", l.ID, tc.name, cols, idx+1, w, cols, ln)
					}
					if isNoColor {
						if strings.Contains(ln, "\x1b[") {
							t.Fatalf("layout=%s NO_COLOR emitted ANSI: %q", l.ID, ln)
						}
						continue
					}
					if tc.name == "terminal" && (strings.Contains(ln, "38;2;") || strings.Contains(ln, "48;2;")) {
						t.Fatalf("layout=%s terminal ANSI-16 emitted TrueColor: %q", l.ID, ln)
					}
					if strings.Count(ln, "\x1b[") != 2*strings.Count(ln, "\x1b[0m") {
						t.Fatalf("layout=%s theme=%s cols=%d line %d unbalanced ANSI: %q", l.ID, tc.name, cols, idx+1, ln)
					}
				}
			}
		}
	}
}

func TestLayoutChromeAlignmentDividerMeterAndCustomRows(t *testing.T) {
	now := time.Date(2026, 11, 18, 15, 55, 0, 0, time.UTC)
	colorEnv := envMap(map[string]string{"TERM": "xterm-256color"})
	noColorEnv := envMap(map[string]string{"NO_COLOR": "1"})

	// Powerline uses Nerd Font glyph in TrueColor and safe Unicode triangle in powerline-ascii.
	pl := RenderDemoWithConfig(142, "idle", UserConfig{Theme: "tokyo-night", Layout: LayoutPowerline}, now, colorEnv)
	if !strings.Contains(pl, "\ue0b0") || !strings.Contains(pl, "\ue0b2") {
		t.Fatalf("expected powerline arrows in TrueColor powerline layout, got:\n%s", pl)
	}
	plSafe := RenderDemoWithConfig(142, "idle", UserConfig{Theme: "tokyo-night", SegmentStyle: SegPowerlineSafe}, now, colorEnv)
	if !strings.Contains(plSafe, "▸") || !strings.Contains(plSafe, "◂") {
		t.Fatalf("expected safe Unicode arrows in powerline-ascii style, got:\n%s", plSafe)
	}

	// Brackets chrome frames groups with [ ].
	br := RenderDemoWithConfig(142, "idle", UserConfig{SegmentStyle: SegBrackets}, now, noColorEnv)
	if !strings.Contains(br, "[") || !strings.Contains(br, "]") {
		t.Fatalf("expected square brackets in SegBrackets style, got:\n%s", br)
	}

	// Dashboard emits framed header rule + telemetry + fleet rows.
	dash := RenderDemoWithConfig(130, "idle", UserConfig{Layout: LayoutDashboard}, now, noColorEnv)
	dashLines := strings.Split(dash, "\n")
	if len(dashLines) < 3 || !strings.HasPrefix(dashLines[0], "┌") || !strings.HasSuffix(dashLines[0], "┐") {
		t.Fatalf("expected framed dashboard header + multiple rows, got (%d lines):\n%s", len(dashLines), dash)
	}

	// Thin & dashed dividers insert hairline separator rows between multi-row layouts.
	thin := RenderDemoWithConfig(120, "idle", UserConfig{Layout: LayoutStacked, Divider: DividerThin}, now, noColorEnv)
	if !strings.Contains(thin, strings.Repeat("─", 20)) {
		t.Fatalf("expected thin divider rule in output:\n%s", thin)
	}
	dashed := RenderDemoWithConfig(120, "idle", UserConfig{Layout: LayoutStacked, Divider: DividerDashed}, now, noColorEnv)
	if !strings.Contains(dashed, strings.Repeat("┄", 20)) {
		t.Fatalf("expected dashed divider rule in output:\n%s", dashed)
	}

	// Zen layout is single-line with pie meters.
	zen := RenderDemoWithConfig(120, "idle", UserConfig{Layout: LayoutZen}, now, noColorEnv)
	if strings.Contains(zen, "\n") {
		t.Fatalf("expected zen layout to render single line, got:\n%s", zen)
	}
	if !strings.Contains(zen, "5h ") || !strings.Contains(zen, "CTX ") {
		t.Fatalf("expected zen layout core telemetry, got: %q", zen)
	}

	// Meter formats: pct-only omits laser bar glyphs; bar-only omits % on quota/context.
	pctOnly := RenderDemoWithConfig(130, "idle", UserConfig{MeterFormat: MeterPctOnly, SingleLine: true}, now, noColorEnv)
	if strings.Contains(pctOnly, "━") {
		t.Fatalf("pct-only meter should not emit bar glyphs: %q", pctOnly)
	}
	barOnly := RenderDemoWithConfig(130, "idle", UserConfig{MeterFormat: MeterBarOnly, SingleLine: true}, now, noColorEnv)
	if !strings.Contains(barOnly, "━") && !strings.Contains(barOnly, "╸") {
		t.Fatalf("bar-only meter expected bar glyphs: %q", barOnly)
	}

	// CustomRows deep clone, equality, persistence, and rendering.
	cfgDir := t.TempDir()
	saveEnv := envMap(map[string]string{"AGY_STATUSLINE_CONFIG_DIR": cfgDir})
	custom := UserConfig{
		Theme:        "dracula",
		Layout:       LayoutCustom,
		Alignment:    AlignThreeZone,
		SegmentStyle: SegPills,
		CustomRows: []RowLayoutSpec{
			{
				Left:   []WidgetID{WidgetWorkspace, WidgetGit},
				Center: []WidgetID{WidgetQuota},
				Right:  []WidgetID{WidgetContext, WidgetCost},
			},
			{
				Left:  []WidgetID{WidgetIdentity},
				Right: []WidgetID{WidgetTime},
			},
		},
	}
	cloned := custom.Clone()
	cloned.CustomRows[0].Left[0] = WidgetTitle
	if custom.CustomRows[0].Left[0] != WidgetWorkspace {
		t.Fatalf("Clone aliased CustomRows slice")
	}
	if custom.Equal(cloned) {
		t.Fatalf("expected Equal=false after mutating cloned CustomRows")
	}

	if _, err := SaveUserConfig(custom, saveEnv); err != nil {
		t.Fatalf("SaveUserConfig custom layout failed: %v", err)
	}
	reloaded := LoadUserConfig(saveEnv)
	if !reloaded.Equal(custom) {
		t.Fatalf("custom config round-trip mismatch:\ngot:  %+v\nwant: %+v", reloaded, custom)
	}
	customOut := RenderDemoWithConfig(130, "idle", reloaded, now, noColorEnv)
	customLines := strings.Split(customOut, "\n")
	if len(customLines) != 2 {
		t.Fatalf("expected 2 custom rows, got %d:\n%s", len(customLines), customOut)
	}
	if !strings.Contains(customLines[0], "⎇ main") || !strings.Contains(customLines[1], "Studio Ultra") {
		t.Fatalf("custom row placement not reflected:\n%s", customOut)
	}
}
