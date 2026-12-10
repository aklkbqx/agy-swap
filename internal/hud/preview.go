package hud

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ThemeStyles exposes resolved ANSI escape sequences for external pure-Go UI renderers.
type ThemeStyles struct {
	Name         string
	Category     ThemeCategory
	ColorEnabled bool
	ANSI16       bool
	Reset        string

	Text     string
	TextBold string
	Muted    string
	Dim      string
	Track    string

	Orange     string
	OrangeBold string
	Cyan       string
	CyanBold   string
	Blue       string
	BlueBold   string
	Green      string
	GreenBold  string
	Amber      string
	AmberBold  string
	Red        string
	RedBold    string
	Purple     string
	PurpleBold string

	ActivePillBg string
	WorkPillBg   string
	ChipPillBg   string
	AlertPillBg  string
	SwapPillBg   string

	// Tonal Studio TUI surfaces derived from the palette (empty on ANSI-16 / NO_COLOR).
	BarBg   string
	PanelBg string
	KeyBg   string
	TrackBg string

	SelectedRow string
	ActiveTab   string
	HeaderBar   string
}

func blendRGB(a, b rgb, t float64) rgb {
	mix := func(x, y int) int {
		v := int(float64(x)*(1-t) + float64(y)*t + 0.5)
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return v
	}
	return rgb{r: mix(a.r, b.r), g: mix(a.g, b.g), b: mix(a.b, b.b)}
}

// ResolveThemeStyles converts a built-in theme name (or auto-resolved name) into ANSI escape tokens.
func ResolveThemeStyles(name string, colorEnabled bool) ThemeStyles {
	key := NormalizeThemeName(name)
	th := newThemeWithStyle(key, colorEnabled, true, GaugeLaser, PillSolid)
	st := ThemeStyles{
		Name:         th.p.Name,
		Category:     th.p.Category,
		ColorEnabled: th.enabled,
		ANSI16:       th.p.ANSI16,
		Reset:        th.reset(),
		Text:         th.fg(th.p.Text),
		TextBold:     th.fgBold(th.p.Text),
		Muted:        th.fg(th.p.Muted),
		Dim:          th.fg(th.p.Dim),
		Track:        th.fg(th.p.Track),
		Orange:       th.fg(th.p.Orange),
		OrangeBold:   th.fgBold(th.p.Orange),
		Cyan:         th.fg(th.p.Cyan),
		CyanBold:     th.fgBold(th.p.Cyan),
		Blue:         th.fg(th.p.Blue),
		BlueBold:     th.fgBold(th.p.Blue),
		Green:        th.fg(th.p.Green),
		GreenBold:    th.fgBold(th.p.Green),
		Amber:        th.fg(th.p.Amber),
		AmberBold:    th.fgBold(th.p.Amber),
		Red:          th.fg(th.p.Red),
		RedBold:      th.fgBold(th.p.Red),
		Purple:       th.fg(th.p.Purple),
		PurpleBold:   th.fgBold(th.p.Purple),
		ActivePillBg: th.bgOnly(th.p.BgActivePill),
		WorkPillBg:   th.bgOnly(th.p.BgWorkPill),
		ChipPillBg:   th.bgOnly(th.p.BgChipPill),
		AlertPillBg:  th.bgOnly(th.p.BgAlertPill),
		SwapPillBg:   th.bgOnly(th.p.BgSwapPill),
	}
	if !th.enabled {
		return st
	}
	if th.p.ANSI16 {
		st.SelectedRow = "\x1b[7m"
		st.ActiveTab = "\x1b[1;7m"
		st.HeaderBar = "\x1b[1m"
		return st
	}
	st.PanelBg = th.bgOnly(th.p.BgChipPill)
	st.BarBg = th.bgOnly(th.p.BgActivePill)
	st.KeyBg = formatTrueColorBg(blendRGB(th.p.BgActivePill, th.p.Track, 0.55))
	st.TrackBg = formatTrueColorBg(th.p.Track)
	st.SelectedRow = formatTrueColorStyle(th.p.Text, &th.p.BgWorkPill, true, false)
	st.ActiveTab = formatTrueColorStyle(th.p.Cyan, &th.p.BgActivePill, true, false)
	st.HeaderBar = formatTrueColorStyle(th.p.Text, &th.p.BgChipPill, false, false)
	return st
}

// HardTruncateANSI truncates an ANSI-styled single line to at most maxCols visible cells.
func HardTruncateANSI(styled string, maxCols int, hasColor bool) string {
	return hardTruncateANSI(styled, maxCols, hasColor)
}

// ClipText clips plain text to at most maxCols terminal columns, appending an ellipsis if needed.
func ClipText(s string, maxCols int) string {
	return clip(s, maxCols)
}

// SamplePreviewStyled renders a short sample badge and gauges with the specified theme, gauge, and pill styles.
func SamplePreviewStyled(name string, gauge GaugeStyle, pill PillStyle, colorEnabled bool) string {
	th := newThemeWithStyle(name, colorEnabled, true, gauge, pill)
	g := make(group, 0, 14)

	var bg *rgb
	if th.pill != PillMinimal {
		b := th.p.BgActivePill
		bg = &b
	}
	if bg != nil {
		g = append(g, span{text: " ", style: th.bgOnly(*bg)})
	}
	g = append(g,
		span{text: "⬢ ", style: th.style(th.p.Orange, bg, false, false)},
		span{text: clip(th.p.Name, 17), style: th.style(th.p.Text, bg, true, false)},
	)
	if bg != nil {
		g = append(g, span{text: " ", style: th.bgOnly(*bg)})
	}
	pad := 18 - DisplayWidth(th.p.Name)
	if pad < 1 {
		pad = 1
	}
	g = append(g, span{text: spaces(pad), style: ""})
	g = append(g, renderLaserBar(68, 5, th.p.Green, false, th)...)
	g = append(g, span{text: " ", style: ""})
	g = append(g, renderLaserBar(34, 5, th.p.Amber, false, th)...)
	g = append(g, span{text: " ", style: ""})
	g = append(g, renderLaserBar(42, 4, th.p.Blue, true, th)...)

	_, out := renderSpans(g, th)
	return out
}

// LoadAgySwapInfoReadOnly inspects agy-swap metadata without writing swap-cache.bin.
func LoadAgySwapInfoReadOnly(family string, now time.Time, getenv func(string) string) AgySwapInfo {
	return loadAgySwapInfoWithStateDir("", nil, family, nil, now, getenv)
}

// RenderLayoutPreview renders a synthetic demo preview using layoutID layered onto cfg (preserving theme/gauge).
func RenderLayoutPreview(layoutID LayoutID, width int, cfg UserConfig, now time.Time, getenv func(string) string) string {
	previewCfg := cfg.Clone()
	previewCfg.Layout = normalizeLayoutID(layoutID)
	if previewCfg.Layout != LayoutCustom {
		previewCfg.CustomRows = nil
		previewCfg.SegmentStyle = SegInherit
		previewCfg.Alignment = AlignInherit
		previewCfg.Density = DensityInherit
		previewCfg.Divider = DividerInherit
		previewCfg.MeterFormat = MeterInherit
	}
	return RenderDemoWithConfig(width, "idle", previewCfg, now, getenv)
}

// RenderDemoWithConfig renders the synthetic HUD fixture using an explicit UserConfig with zero disk writes.
func RenderDemoWithConfig(width int, agentState string, cfg UserConfig, now time.Time, getenv func(string) string) string {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	data, swapInfo, git, sess := buildDemoFixture(width, agentState)
	usedTokens, ctxPct, ctxMax, cachePct := computeContextStats(data.ContextWindow, nil)
	normCfg := applyEnvConfigOverrides(cfg.Normalize(), cfg.SingleLine, getenv)
	return renderWithResolvedState(
		data,
		data.Quota,
		swapInfo,
		git,
		usedTokens,
		ctxPct,
		ctxMax,
		cachePct,
		sess,
		"gemini",
		now,
		getenv,
		RenderOptions{SingleLine: normCfg.SingleLine, ThemeName: normCfg.Theme, Config: &normCfg},
		normCfg,
		false,
		nil,
	)
}

// RenderLivePreviewWithConfig renders a read-only live preview combining the real workspace/git/agy-swap
// state (with zero disk writes or background spawns) and synthetic telemetry fallback.
func RenderLivePreviewWithConfig(width int, cwd string, agentState string, cfg UserConfig, now time.Time, getenv func(string) string) string {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	data, demoSwap, _, sess := buildDemoFixture(width, agentState)
	if strings.TrimSpace(cwd) != "" {
		cleanCWD := filepath.Clean(cwd)
		data.CWD = cleanCWD
		data.Workspace = &WorkspaceInfo{
			CurrentDir: cleanCWD,
			ProjectDir: cleanCWD,
		}
	}

	realStateDir := ResolveStateDir(getenv)
	var fleetCache map[string]fleetCacheEntry
	if realStateDir != "" {
		fleetCache = readFleetCache(filepath.Join(realStateDir, "fleet.json"))
	}

	swapInfo := demoSwap
	if !cfg.HideAccount {
		// Clear synthetic Email and pass empty stateDir so previews show real fleet reserves without caching.
		swapProbe := *data
		swapProbe.Email = ""
		liveSwap := loadAgySwapInfoWithStateDir("", &swapProbe, "gemini", fleetCache, now, getenv)
		if liveSwap.TotalAccounts > 0 || liveSwap.Alias != "" || len(liveSwap.Fleet) > 0 {
			if liveSwap.Alias == "" {
				liveSwap.Alias = demoSwap.Alias
			}
			if liveSwap.ActiveTier == "" {
				liveSwap.ActiveTier = demoSwap.ActiveTier
			}
			swapInfo = liveSwap
		}
	}

	var git GitDetail
	if !cfg.HideGit {
		git = loadGitStatusReadOnly(data.CWD, realStateDir, getenv)
	}

	usedTokens, ctxPct, ctxMax, cachePct := computeContextStats(data.ContextWindow, nil)
	normCfg := applyEnvConfigOverrides(cfg.Normalize(), cfg.SingleLine, getenv)
	return renderWithResolvedState(
		data,
		data.Quota,
		swapInfo,
		git,
		usedTokens,
		ctxPct,
		ctxMax,
		cachePct,
		sess,
		"gemini",
		now,
		getenv,
		RenderOptions{SingleLine: normCfg.SingleLine, ThemeName: normCfg.Theme, Config: &normCfg},
		normCfg,
		false,
		nil,
	)
}

func loadGitStatusReadOnly(dir, stateDir string, getenv func(string) string) GitDetail {
	var detail GitDetail
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return detail
	}
	home := ""
	if getenv != nil {
		home = strings.TrimSpace(getenv("HOME"))
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" && filepath.Clean(dir) == filepath.Clean(home) {
		if _, err := os.Stat(filepath.Join(home, ".git")); err != nil {
			return detail
		}
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return detail
	}

	repoRoot, gitDir, commonDir, isWorktree, isRepo := resolveGitDir(dir)
	if !isRepo {
		return detail
	}
	cleanDir := filepath.Clean(dir)
	headBranch, refRelPath := readHeadInfo(gitDir)
	fp := gitFingerprint(repoRoot, cleanDir, gitDir, commonDir, refRelPath)

	var cachedDetail GitDetail
	var hasCached bool
	if stateDir != "" {
		cachePath := filepath.Join(stateDir, "git", shortHash(cleanDir)+".json")
		if cached, ok := readGitCache(cachePath); ok {
			res := cached.Detail
			res.IsWorktree = isWorktree
			if cached.Fingerprint == fp {
				return res
			}
			if headBranch != "" {
				res.Branch = headBranch
			}
			cachedDetail = res
			hasCached = true
		}
	}

	if probed, ok := probeGitPorcelainInternal(cleanDir, coldGitBudget, isWorktree); ok {
		return probed
	}
	if hasCached {
		return cachedDetail
	}
	detail.Branch = headBranch
	detail.IsWorktree = isWorktree
	return detail
}
