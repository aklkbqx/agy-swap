package hudstudio

import (
	"fmt"
	"strings"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

type itemKind uint8

const (
	itemHeader itemKind = iota
	itemInfo
	itemTheme
	itemLayout
	itemComposeSlot
	itemComposeAdd
	itemPreset
	itemCycle
	itemToggle
	itemIntRange
	itemPreviewSource
	itemPreviewState
	itemPreviewWidth
	itemAction
)

type tabItem struct {
	kind        itemKind
	id          string
	label       string
	value       string
	badge       string
	description string

	// Composer metadata
	rowIdx   int
	zone     composeZone
	slotIdx  int
	widgetID hud.WidgetID

	options []hud.StyleOption
	getStr  func(*hud.UserConfig) string
	setStr  func(*hud.UserConfig, string)

	getBool func(*hud.UserConfig) bool
	setBool func(*hud.UserConfig, bool)

	getInt func(*hud.UserConfig) int
	setInt func(*hud.UserConfig, int)
	minInt int
	maxInt int
	step   int
}

func (it tabItem) selectable() bool {
	return it.kind != itemHeader && it.kind != itemInfo
}

func (m *Model) currentItem() *tabItem {
	idx := m.cursors[m.activeTab]
	if idx < 0 || idx >= len(m.items) {
		return nil
	}
	return &m.items[idx]
}

func (m *Model) rebuildItems() {
	switch m.activeTab {
	case TabThemes:
		m.items = m.buildThemeItems()
	case TabLayouts:
		m.items = m.buildLayoutGalleryItems()
	case TabCompose:
		m.items = m.buildComposeItems()
	case TabStyle:
		m.items = m.buildStyleItems()
	case TabWidgets:
		m.items = m.buildWidgetItems()
	case TabSetup:
		m.items = m.buildSetupItems()
	}
}

func (m *Model) buildThemeItems() []tabItem {
	filter := strings.ToLower(strings.TrimSpace(m.themeFilter))
	autoName := hud.ResolveAutoThemeName(m.opts.Getenv)
	items := make([]tabItem, 0, 26)

	const autoLabel = "auto settings.json match"
	if filter == "" || strings.Contains(autoLabel, filter) || strings.Contains(autoName, filter) {
		items = append(items, tabItem{
			kind:        itemTheme,
			id:          "theme-auto",
			label:       "auto",
			value:       "",
			badge:       "auto -> " + autoName,
			description: "Follow Antigravity CLI settings.json colorScheme automatically (currently " + autoName + ")",
		})
	}

	themes := hud.BuiltinThemes()
	sections := []struct {
		cat   hud.ThemeCategory
		title string
	}{
		{hud.ThemeCategoryDark, "Dark Palettes"},
		{hud.ThemeCategoryLight, "Light Palettes"},
		{hud.ThemeCategorySpecial, "Accessibility & Native"},
	}

	for _, sec := range sections {
		var matched []hud.ThemeInfo
		for _, th := range themes {
			if th.Category != sec.cat {
				continue
			}
			if filter != "" &&
				!strings.Contains(strings.ToLower(th.Name), filter) &&
				!strings.Contains(strings.ToLower(th.Description), filter) &&
				!strings.Contains(string(th.Category), filter) {
				continue
			}
			matched = append(matched, th)
		}
		if len(matched) == 0 {
			continue
		}
		items = append(items, tabItem{kind: itemHeader, label: sec.title})
		for _, th := range matched {
			items = append(items, tabItem{
				kind:        itemTheme,
				id:          "theme-" + th.Name,
				label:       th.Name,
				value:       th.Name,
				badge:       string(th.Category),
				description: th.Description,
			})
		}
	}

	if len(items) == 0 {
		items = append(items, tabItem{
			kind:        itemInfo,
			label:       fmt.Sprintf("No themes match %q (press Esc to clear)", m.themeFilter),
			description: "Clear filter with Esc or Backspace",
		})
	}
	return items
}

func (m *Model) buildLayoutGalleryItems() []tabItem {
	builtins := hud.BuiltinLayouts()
	items := make([]tabItem, 0, len(builtins)+4)
	items = append(items, tabItem{kind: itemHeader, label: "Built-in Layout Archetypes (Hover to Preview · Enter Select · e Customize)"})

	if m.draft.Layout == hud.LayoutCustom || len(m.draft.CustomRows) > 0 {
		items = append(items, tabItem{
			kind:        itemLayout,
			id:          "layout-custom",
			label:       "Custom Layout",
			value:       string(hud.LayoutCustom),
			badge:       fmt.Sprintf("Custom · %dR", len(m.draft.CustomRows)),
			description: "Your custom Row/Zone widget arrangement (press e or Tab to edit in 3 Compose)",
		})
	}

	for _, l := range builtins {
		items = append(items, tabItem{
			kind:        itemLayout,
			id:          "layout-" + string(l.ID),
			label:       l.Label + " (" + string(l.ID) + ")",
			value:       string(l.ID),
			badge:       l.Badge,
			description: l.Description + " · Press 'e' to customize in Composer",
		})
	}

	items = append(items,
		tabItem{kind: itemHeader, label: "Custom Row & Zone Builder"},
		tabItem{
			kind:        itemAction,
			id:          "open-composer",
			label:       "Customize Active Layout in Row/Zone Composer",
			badge:       "3 Compose",
			description: "Seed custom rows from the active layout and move/reorder widgets across Row 1–3 & Left/Center/Right",
		},
	)
	return items
}

func (m *Model) buildStyleItems() []tabItem {
	items := make([]tabItem, 0, 24)
	items = append(items, buildLayoutChromeStyleItems()...)
	items = append(items, buildVisualStyleItems()...)
	items = append(items, buildLayoutToggleItems()...)
	items = append(items, buildPresetItems()...)
	items = append(items, buildPreviewSandboxItems()...)
	return items
}

func buildLayoutChromeStyleItems() []tabItem {
	return []tabItem{
		{kind: itemHeader, label: "Layout Chrome, Alignment & Meters"},
		{
			kind:        itemCycle,
			id:          "seg-style",
			label:       "Segment Chrome Style",
			options:     hud.SegmentStyles(),
			getStr:      func(c *hud.UserConfig) string { return string(c.SegmentStyle) },
			setStr:      func(c *hud.UserConfig, v string) { c.SegmentStyle = hud.SegmentStyle(v) },
			description: "Visual framing per widget group: Plain, Floating Pills, Powerline, Powerline Safe, or Brackets",
		},
		{
			kind:        itemCycle,
			id:          "layout-align",
			label:       "Row Alignment Mode",
			options:     hud.LayoutAlignments(),
			getStr:      func(c *hud.UserConfig) string { return string(c.Alignment) },
			setStr:      func(c *hud.UserConfig, v string) { c.Alignment = hud.LayoutAlignment(v) },
			description: "Distribute widgets Edge Split, Left Flow (ultrawide), 3-Column, or Centered",
		},
		{
			kind:        itemCycle,
			id:          "layout-density",
			label:       "Spacing Density",
			options:     hud.LayoutDensities(),
			getStr:      func(c *hud.UserConfig) string { return string(c.Density) },
			setStr:      func(c *hud.UserConfig, v string) { c.Density = hud.LayoutDensity(v) },
			description: "Control inter-group breathing room: Compact, Balanced, or Airy",
		},
		{
			kind:        itemCycle,
			id:          "layout-divider",
			label:       "Row Divider Rule",
			options:     hud.DividerStyles(),
			getStr:      func(c *hud.UserConfig) string { return string(c.Divider) },
			setStr:      func(c *hud.UserConfig, v string) { c.Divider = hud.DividerStyle(v) },
			description: "Add hairline rules between rows or a framed top header line",
		},
		{
			kind:        itemCycle,
			id:          "meter-format",
			label:       "Quota & Context Meter Format",
			options:     hud.MeterFormats(),
			getStr:      func(c *hud.UserConfig) string { return string(c.MeterFormat) },
			setStr:      func(c *hud.UserConfig, v string) { c.MeterFormat = hud.MeterFormat(v) },
			description: "Choose Bar + %, Percent Only, Bar Only, or compact Pie + %",
		},
	}
}

func buildVisualStyleItems() []tabItem {
	return []tabItem{
		{kind: itemHeader, label: "Gauges, Separators & Pills"},
		{
			kind:        itemCycle,
			id:          "gauge-style",
			label:       "Gauge Glyph Style",
			options:     hud.GaugeStyles(),
			getStr:      func(c *hud.UserConfig) string { return string(c.EffectiveGaugeStyle()) },
			setStr:      func(c *hud.UserConfig, v string) { c.GaugeStyle = hud.GaugeStyle(v) },
			description: "Progress bar glyph set for 5h/7d quota and context meters (←/→ or Enter)",
		},
		{
			kind:        itemCycle,
			id:          "sep-style",
			label:       "Right Segment Separator",
			options:     hud.SeparatorStyles(),
			getStr:      func(c *hud.UserConfig) string { return string(c.EffectiveSeparatorStyle()) },
			setStr:      func(c *hud.UserConfig, v string) { c.SeparatorStyle = hud.SeparatorStyle(v) },
			description: "Delimiter printed between right-hand HUD groups (git, workspace, cost, time)",
		},
		{
			kind:        itemCycle,
			id:          "pill-style",
			label:       "Identity Pill Framing",
			options:     hud.PillStyles(),
			getStr:      func(c *hud.UserConfig) string { return string(c.EffectivePillStyle()) },
			setStr:      func(c *hud.UserConfig, v string) { c.PillStyle = hud.PillStyle(v) },
			description: "Choose between shaded background badge or borderless minimal icon+text",
		},
		{
			kind:        itemCycle,
			id:          "bar-scale",
			label:       "Gauge Width Scale",
			options:     hud.BarScales(),
			getStr:      func(c *hud.UserConfig) string { return string(c.EffectiveBarScale()) },
			setStr:      func(c *hud.UserConfig, v string) { c.BarScale = hud.BarScale(v) },
			description: "Adjust cell width of quota and context bars relative to terminal width",
		},
	}
}

func buildLayoutToggleItems() []tabItem {
	return []tabItem{
		{kind: itemHeader, label: "Accessibility & Privacy"},
		{
			kind:        itemToggle,
			id:          "single-line",
			label:       "Force Single-Line Mode",
			getBool:     func(c *hud.UserConfig) bool { return c.SingleLine },
			setBool:     func(c *hud.UserConfig, v bool) { c.SingleLine = v },
			description: "Collapse any layout to Row 1 only (omits Row 2–3; shows inline ⇄N when quota is low)",
		},
		{
			kind:        itemToggle,
			id:          "no-blink",
			label:       "Disable Blink Effects",
			getBool:     func(c *hud.UserConfig) bool { return c.NoBlink },
			setBool:     func(c *hud.UserConfig, v bool) { c.NoBlink = v },
			description: "Disable ANSI blink attribute on critical quota, action, and working indicators",
		},
		{
			kind:        itemToggle,
			id:          "hide-account",
			label:       "Privacy Mode (Hide Account & Fleet)",
			getBool:     func(c *hud.UserConfig) bool { return c.HideAccount },
			setBool:     func(c *hud.UserConfig, v bool) { c.HideAccount = v },
			description: "Hide active account alias, tier badge, and agy-swap reserve fleet",
		},
	}
}

func buildPresetItems() []tabItem {
	return []tabItem{
		{kind: itemHeader, label: "Quick Widget Density Presets"},
		{
			kind:        itemPreset,
			id:          "preset-full",
			label:       "Widgets: Full Telemetry",
			value:       "full",
			description: "Enable all telemetry metrics while preserving your theme, layout, and chrome",
		},
		{
			kind:        itemPreset,
			id:          "preset-compact",
			label:       "Widgets: Compact Essentials",
			value:       "compact",
			description: "Hide secondary 7d/delta/git details while keeping multi-row fleet deck",
		},
		{
			kind:        itemPreset,
			id:          "preset-minimal",
			label:       "Widgets: Minimal Single-Line",
			value:       "minimal",
			description: "Enable single-line mode and show only core alias, 5h quota, context %, workspace, branch",
		},
	}
}

func buildPreviewSandboxItems() []tabItem {
	return []tabItem{
		{kind: itemHeader, label: "Preview Sandbox (Session Only)"},
		{
			kind:        itemPreviewSource,
			id:          "preview-source",
			label:       "Preview Data Source",
			description: "Toggle between Live (your current CWD, Git, agy-swap) and Demo fixture (shortcut: p)",
		},
		{
			kind:        itemPreviewState,
			id:          "preview-state",
			label:       "Preview Agent State",
			description: "Cycle preview agent pill state: idle / thinking / confirm (shortcut: a)",
		},
		{
			kind:        itemPreviewWidth,
			id:          "preview-width",
			label:       "Preview Terminal Width",
			description: "Test responsive layout breakpoints: Auto / 142 / 96 / 52 cols (shortcut: w)",
		},
	}
}

func (m *Model) buildWidgetItems() []tabItem {
	type widgetSpec struct {
		id, label, desc string
		get             func(*hud.UserConfig) bool
		set             func(*hud.UserConfig, bool)
	}
	boolInv := func(getHide func(*hud.UserConfig) bool, setHide func(*hud.UserConfig, bool)) (func(*hud.UserConfig) bool, func(*hud.UserConfig, bool)) {
		return func(c *hud.UserConfig) bool { return !getHide(c) },
			func(c *hud.UserConfig, visible bool) { setHide(c, !visible) }
	}
	buildSection := func(title string, specs []widgetSpec) []tabItem {
		out := make([]tabItem, 0, len(specs)+1)
		out = append(out, tabItem{kind: itemHeader, label: title})
		for _, sp := range specs {
			g, s := boolInv(sp.get, sp.set)
			out = append(out, tabItem{kind: itemToggle, id: sp.id, label: sp.label, getBool: g, setBool: s, description: sp.desc})
		}
		return out
	}

	var items []tabItem
	items = append(items, buildSection("Identity & Quota", []widgetSpec{
		{"w-tier", "Plan Tier Badge (PRO / ULTRA)", "Show subscription tier inside the active identity pill", func(c *hud.UserConfig) bool { return c.HideTier }, func(c *hud.UserConfig, h bool) { c.HideTier = h }},
		{"w-5h", "Primary 5h Quota", "Show 5-hour quota gauge and remaining percentage", func(c *hud.UserConfig) bool { return c.HideQuota5h }, func(c *hud.UserConfig, h bool) { c.HideQuota5h = h }},
		{"w-7d", "Weekly 7d Quota", "Show weekly quota percentage and bar", func(c *hud.UserConfig) bool { return c.HideQuota7d }, func(c *hud.UserConfig, h bool) { c.HideQuota7d = h }},
		{"w-sec", "Secondary Model Pool (3P / GEM)", "Show secondary model pool status on wide terminals", func(c *hud.UserConfig) bool { return c.HideQuotaSecondary }, func(c *hud.UserConfig, h bool) { c.HideQuotaSecondary = h }},
		{"w-reset", "Quota Reset Countdown (↻)", "Show remaining time until quota window resets", func(c *hud.UserConfig) bool { return c.HideResetTime }, func(c *hud.UserConfig, h bool) { c.HideResetTime = h }},
		{"w-pace", "Burn Pace Warning (▲)", "Show amber ▲ warning when burn rate outpaces time elapsed", func(c *hud.UserConfig) bool { return c.HidePaceWarn }, func(c *hud.UserConfig, h bool) { c.HidePaceWarn = h }},
	})...)

	items = append(items, buildSection("Context Window", []widgetSpec{
		{"w-ctx", "Context Section (CTX)", "Show entire context window gauge and usage block", func(c *hud.UserConfig) bool { return c.HideContext }, func(c *hud.UserConfig, h bool) { c.HideContext = h }},
		{"w-tokens", "Token Counts (used / window)", "Show token ratio like 280k/1M next to context %", func(c *hud.UserConfig) bool { return c.HideContextTokens }, func(c *hud.UserConfig, h bool) { c.HideContextTokens = h }},
		{"w-delta", "Active Token Delta (+14k)", "Show recent token spike delta during active turns", func(c *hud.UserConfig) bool { return c.HideContextDelta }, func(c *hud.UserConfig, h bool) { c.HideContextDelta = h }},
		{"w-cache", "Prompt Cache Hit Ratio (⌁)", "Show cache hit percentage when >= 10%", func(c *hud.UserConfig) bool { return c.HideCacheHit }, func(c *hud.UserConfig, h bool) { c.HideCacheHit = h }},
	})...)

	items = append(items, buildSection("Workspace, Git & Session", []widgetSpec{
		{"w-ws", "Workspace Directory (⌂)", "Show active project / relative working directory", func(c *hud.UserConfig) bool { return c.HideWorkspace }, func(c *hud.UserConfig, h bool) { c.HideWorkspace = h }},
		{"w-git", "Git Branch & Status (⎇)", "Show Git branch and skip Git probing completely when disabled", func(c *hud.UserConfig) bool { return c.HideGit }, func(c *hud.UserConfig, h bool) { c.HideGit = h }},
		{"w-gitd", "Git Diff Counters (+/~/?/↑/↓)", "Show staged, modified, untracked, conflict, and ahead/behind counts", func(c *hud.UserConfig) bool { return c.HideGitDetails }, func(c *hud.UserConfig, h bool) { c.HideGitDetails = h }},
		{"w-act", "Subagents / Tasks / Artifacts", "Show running subagents (◈), tasks (◷), and artifacts (✦)", func(c *hud.UserConfig) bool { return c.HideActivity }, func(c *hud.UserConfig, h bool) { c.HideActivity = h }},
		{"w-cost", "Session Cost ($)", "Show session USD spend when reported in payload", func(c *hud.UserConfig) bool { return c.HideCost }, func(c *hud.UserConfig, h bool) { c.HideCost = h }},
		{"w-time", "Session Elapsed Time (◴)", "Show session elapsed duration >= 1m", func(c *hud.UserConfig) bool { return c.HideSessionTime }, func(c *hud.UserConfig, h bool) { c.HideSessionTime = h }},
		{"w-title", "Conversation Title (‹…›)", "Show clipped conversation title on extra-wide terminals", func(c *hud.UserConfig) bool { return c.HideTitle }, func(c *hud.UserConfig, h bool) { c.HideTitle = h }},
	})...)

	items = append(items, buildSection("Multi-Account Fleet Deck", []widgetSpec{
		{"w-fleet", "Fleet Reserve Chips", "Show non-active agy-swap reserve account chips", func(c *hud.UserConfig) bool { return c.HideFleet }, func(c *hud.UserConfig, h bool) { c.HideFleet = h }},
		{"w-fleetsum", "Fleet Right Summary (SWAP READY)", "Show right-aligned next reserve summary", func(c *hud.UserConfig) bool { return c.HideFleetSummary }, func(c *hud.UserConfig, h bool) { c.HideFleetSummary = h }},
	})...)

	return items
}

func (m *Model) buildSetupItems() []tabItem {
	st := m.settings
	doc := m.doctor
	statusLabel := formatSettingsStatusLabel(st)
	swapLabel := formatSwapStatusLabel(doc)
	cfgPath := doc.ConfigPath
	if cfgPath == "" {
		cfgPath = hud.ResolveConfigPath(m.opts.Getenv)
	}

	items := []tabItem{
		{kind: itemHeader, label: "Antigravity CLI Integration (settings.json)"},
		{kind: itemAction, id: "install-stack", label: "Enable in settings.json (Stack below built-in bar)", badge: statusLabel, description: "Recommended: register fail-open statusLine command in " + st.Path},
		{kind: itemAction, id: "install-replace", label: "Enable in settings.json (Replace built-in bar)", description: "Register statusLine with stack_with_default=false"},
		{kind: itemAction, id: "uninstall", label: "Uninstall / Revert statusLine in settings.json", description: "Clear statusLine command in settings.json while keeping all other keys intact"},
		{kind: itemAction, id: "refresh-doctor", label: "Refresh Doctor Diagnostics", description: "Re-scan binary, settings.json, git, agy CLI, and agy-swap state"},
		{kind: itemHeader, label: "Click-to-Switch & Supervisor HUD"},
		{
			kind:        itemCycle,
			id:          "click-switch-mode",
			label:       "Click to Switch",
			options:     hud.ClickSwitchModes(),
			getStr:      func(c *hud.UserConfig) string { return string(c.EffectiveClickSwitch()) },
			setStr:      func(c *hud.UserConfig, v string) { c.ClickSwitch = hud.ClickSwitchStyle(v) },
			description: "Select how clicking a Fleet chip swaps accounts (auto dual, OSC 8 link, PTY left-click, or off)",
		},
		{
			kind:        itemToggle,
			id:          "allow-cooldown-click",
			label:       "Allow Cooldown Click",
			getBool:     func(c *hud.UserConfig) bool { return c.AllowCooldownClick },
			setBool:     func(c *hud.UserConfig, v bool) { c.AllowCooldownClick = v },
			description: "Allow clicking exhausted/cooldown Fleet chips in addition to ready/partial reserves",
		},
		{
			kind:        itemToggle,
			id:          "supervisor-badges",
			label:       "Supervisor Badges",
			getBool:     func(c *hud.UserConfig) bool { return !c.HideSupervisorState },
			setBool:     func(c *hud.UserConfig, v bool) { c.HideSupervisorState = !v },
			description: "Show queued switch (◷turn), switch confirmation pulse (✓), and blocked status badges",
		},
		{
			kind:        itemAction,
			id:          "click-handler-toggle",
			label:       "Native Click Handler (agy-swap://)",
			badge:       formatClickHandlerBadge(m.opts.ClickHandlerStatus),
			description: "Press Enter to install/re-register or remove the silent OS URL handler for OSC 8 clicks",
		},
		{kind: itemHeader, label: "Realtime & Alert Tuning"},
		{
			kind:        itemCycle,
			id:          "git-refresh",
			label:       "Git Refresh Cadence",
			options:     hud.GitRefreshProfiles(),
			getStr:      func(c *hud.UserConfig) string { return string(c.EffectiveGitRefresh()) },
			setStr:      func(c *hud.UserConfig, v string) { c.GitRefresh = hud.GitRefreshProfile(v) },
			description: "Controls stale-while-revalidate Git cache TTLs (adaptive, fast, battery, or synchronous)",
		},
		{
			kind:        itemIntRange,
			id:          "low-quota-pct",
			label:       "Low-Quota Swap Highlight Threshold",
			minInt:      10,
			maxInt:      50,
			step:        5,
			getInt:      func(c *hud.UserConfig) int { return int(c.EffectiveLowQuotaPct()) },
			setInt:      func(c *hud.UserConfig, v int) { c.LowQuotaAlertPct = v },
			description: "Highlight SWAP READY / ⇄N when active primary quota drops below this percentage (10%-50%)",
		},
		{kind: itemHeader, label: "Doctor Diagnostics"},
		{kind: itemInfo, label: "Settings File : " + nonEmptyDash(st.Path), description: "Antigravity CLI settings.json path"},
		{kind: itemInfo, label: "Config File   : " + nonEmptyDash(cfgPath), description: "Persistent agy-statusline Studio customization JSON"},
		{kind: itemInfo, label: "ColorScheme   : " + nonEmptyDash(st.ColorScheme) + " (active: " + doc.ThemeName + " via " + doc.ThemeSource + ")", description: "Theme resolution across flag, env, config.json, and settings.json"},
		{kind: itemInfo, label: "Binary        : " + nonEmptyDash(doc.BinaryPath), description: "Executable path recorded when installing"},
		{kind: itemInfo, label: "State Cache   : " + nonEmptyDash(doc.StateDir) + fmt.Sprintf(" (orphaned temps: %d)", doc.OrphanedTemps), description: "Ephemeral session & git SWR cache directory"},
		{kind: itemInfo, label: "agy CLI       : " + nonEmptyDash(doc.AgyCLIPath), description: "Detected Google Antigravity CLI executable"},
		{kind: itemInfo, label: "git           : " + nonEmptyDash(doc.GitPath), description: "Detected git binary for working-tree telemetry"},
		{kind: itemInfo, label: "agy-swap      : " + swapLabel, description: "Read-only reserve fleet integration (zero secrets read)"},
		{kind: itemInfo, label: fmt.Sprintf("Terminal      : TERM=%q COLORTERM=%q", doc.Term, doc.ColorTerm), description: "Detected terminal color capabilities"},
	}

	return append(items, m.buildEnvOverrideItems()...)
}

func (m *Model) buildEnvOverrideItems() []tabItem {
	envKeys := []string{
		"AGY_STATUSLINE_THEME",
		"AGY_STATUSLINE_SINGLE_LINE",
		"AGY_STATUSLINE_NO_BLINK",
		"AGY_CLI_HIDE_ACCOUNT_INFO",
		"AGY_STATUSLINE_GIT_TTL_MS",
		"AGY_STATUSLINE_SYNC_GIT",
	}
	var out []tabItem
	for _, k := range envKeys {
		if v := strings.TrimSpace(m.opts.Getenv(k)); v != "" {
			out = append(out, tabItem{
				kind:        itemInfo,
				label:       fmt.Sprintf("Env Override  : %s=%q", k, v),
				description: "Shell environment override takes precedence over config.json during live renders",
			})
		}
	}
	return out
}

func formatSettingsStatusLabel(st SettingsStatus) string {
	if st.Exists && !st.Valid {
		return "INVALID JSON (refusing overwrite)"
	}
	if !st.Installed {
		return "Not configured"
	}
	mode := "replace"
	if st.StackWithDefault {
		mode = "stack below default"
	}
	guard := "raw"
	if st.FailOpenGuard {
		guard = "fail-open"
	}
	return fmt.Sprintf("Installed (%s, %s)", mode, guard)
}

func formatSwapStatusLabel(doc DoctorReport) string {
	if !doc.AgySwapConfigured {
		return "not configured"
	}
	fresh := "fresh"
	if doc.AgySwapStale > 0 {
		fresh = fmt.Sprintf("%d stale, oldest %s", doc.AgySwapStale, doc.AgySwapOldestAge)
	}
	return fmt.Sprintf("%d accounts (%d ready, %s)", doc.AgySwapAccounts, doc.AgySwapReady, fresh)
}

func nonEmptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(not detected)"
	}
	return s
}

func formatClickHandlerBadge(statusFn func() (bool, string)) string {
	if statusFn == nil {
		return "Run 'agy-swap click-handler install'"
	}
	installed, detail := statusFn()
	if installed {
		if detail != "" {
			return "Registered (" + detail + ")"
		}
		return "Registered"
	}
	return "Not registered"
}
