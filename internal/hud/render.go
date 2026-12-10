package hud

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

const maxStdinBytes = 256 * 1024

func readBounded(r io.Reader, limit int) ([]byte, error) {
	buf := make([]byte, 0, 4096)
	for len(buf) < limit {
		if len(buf) == cap(buf) {
			nextCap := cap(buf) * 2
			if nextCap > limit {
				nextCap = limit
			}
			grown := make([]byte, len(buf), nextCap)
			copy(grown, buf)
			buf = grown
		}
		end := cap(buf)
		if end > limit {
			end = limit
		}
		n, err := r.Read(buf[len(buf):end])
		buf = buf[:len(buf)+n]
		if err != nil {
			if err == io.EOF {
				return buf, nil
			}
			return buf, err
		}
	}
	return buf, nil
}

// RenderReader parses StatusLineData JSON from r and returns the formatted ANSI HUD.
func RenderReader(r io.Reader, now time.Time, getenv func(string) string, opts ...RenderOptions) string {
	raw, err := readBounded(r, maxStdinBytes)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var data StatusLineData
	if err := json.Unmarshal(raw, &data); err != nil {
		return ""
	}
	return Render(&data, now, getenv, opts...)
}

// Render builds the responsive 1-row or 2-row Cockpit HUD from data and environment config.
func Render(data *StatusLineData, now time.Time, getenv func(string) string, opts ...RenderOptions) string {
	if data == nil {
		return ""
	}
	if getenv == nil {
		getenv = func(string) string { return "" }
	}

	var opt RenderOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	var cfg UserConfig
	var checkLegacy bool
	if opt.Config != nil {
		cfg = opt.Config.Normalize()
	} else {
		var hasCfg bool
		cfg, hasCfg = readUserConfigFile(getenv)
		checkLegacy = !hasCfg
	}
	cfg = applyEnvConfigOverrides(cfg, opt.SingleLine, getenv)

	family := ActiveFamily(data.Model)
	stateDir := ResolveStateDir(getenv)
	hideAccount := cfg.HideAccount

	needFleetCache := (strings.TrimSpace(data.Email) != "" && len(data.Quota) > 0) || !hideAccount
	needSwapInfo := !hideAccount || len(data.Quota) == 0

	var swapIdx *compiledSwapIndex
	var hasSwapIdx bool
	if needSwapInfo {
		if swapDir := ResolveAgySwapDir(getenv); swapDir != "" {
			swapIdx, hasSwapIdx = loadCompiledSwapIndex(stateDir, swapDir)
		}
	}

	var fleetCache map[string]fleetCacheEntry
	if needFleetCache {
		activeTierOverride := resolvedActiveTierFromIndex(swapIdx, data.Email)
		fleetCache = loadAndUpdateFleetCache(stateDir, data, activeTierOverride, now)
	}

	var swapInfo AgySwapInfo
	if needSwapInfo {
		swapInfo = loadAgySwapInfoFromIndex(swapIdx, hasSwapIdx, data, family, fleetCache, now)
	}

	quota := data.Quota
	if len(quota) == 0 && len(swapInfo.FallbackQuota) > 0 {
		quota = swapInfo.FallbackQuota
	}

	usedTokens, ctxPct, ctxMax, cachePct := computeContextStats(data.ContextWindow, data.Exceeds200kTokens)
	sess := loadAndUpdateSessionState(stateDir, data, usedTokens, now)
	var git GitDetail
	if !cfg.HideGit {
		git = loadGitStatusWithProfile(data, stateDir, now, getenv, cfg.EffectiveGitRefresh())
	}

	click := newClickRuntime(swapInfo, stateDir, now, getenv, cfg, isHUDColorEnabled(getenv))
	return renderWithResolvedState(data, quota, swapInfo, git, usedTokens, ctxPct, ctxMax, cachePct, sess, family, now, getenv, opt, cfg, checkLegacy, click)
}

func isHUDColorEnabled(getenv func(string) string) bool {
	return getenv("NO_COLOR") == "" && !strings.EqualFold(getenv("TERM"), "dumb")
}

func applyEnvConfigOverrides(cfg UserConfig, forceSingleLine bool, getenv func(string) string) UserConfig {
	cfg.HideAccount = envBoolOverride(getenv, "AGY_CLI_HIDE_ACCOUNT_INFO", cfg.HideAccount)
	cfg.SingleLine = envBoolOverride(getenv, "AGY_STATUSLINE_SINGLE_LINE", forceSingleLine || cfg.SingleLine)
	cfg.NoBlink = envBoolOverride(getenv, "AGY_STATUSLINE_NO_BLINK", cfg.NoBlink)
	if getenv != nil {
		if rawClick := strings.TrimSpace(getenv("AGY_STATUSLINE_CLICK_SWITCH")); rawClick != "" {
			cfg.ClickSwitch = normalizeClickSwitch(ClickSwitchStyle(rawClick))
		}
	}
	return cfg
}

func buildDemoFixture(width int, agentState string) (*StatusLineData, AgySwapInfo, GitDetail, SessionView) {
	f := func(v float64) *float64 { return &v }
	i := func(v int64) *int64 { return &v }

	needsConfirm := strings.EqualFold(strings.TrimSpace(agentState), "confirm")
	effState := agentState
	if needsConfirm {
		effState = "idle"
	}

	data := &StatusLineData{
		ConversationID:          "demo",
		ConversationTitle:       "Cockpit HUD",
		AgentState:              effState,
		ToolConfirmationPending: needsConfirm,
		Model:                   &ModelInfo{ID: "gemini-pro-orchestrator", DisplayName: "Orchestrator (Carbon)"},
		Workspace:               &WorkspaceInfo{CurrentDir: "/workspace/agy-statusline", ProjectDir: "/workspace/agy-statusline"},
		ContextWindow: &ContextInfo{
			ContextWindowSize: 1_000_000,
			UsedPercentage:    f(28),
			CurrentUsage:      &CurrentUsageInfo{InputTokens: 40_000, CacheReadInputTokens: 214_000},
		},
		Quota: map[string]QuotaBucket{
			"gemini-5h":     {RemainingFraction: f(0.09), ResetInSeconds: i(2*3600 + 4*60)},
			"gemini-weekly": {RemainingFraction: f(0.47), ResetInSeconds: i(6*86400 + 11*3600)},
			"3p-5h":         {RemainingFraction: f(1.0), ResetInSeconds: i(5 * 3600)},
			"3p-weekly":     {RemainingFraction: f(1.0), ResetInSeconds: i(7 * 86400)},
		},
		Email:         "alex@example.com",
		PlanTier:      "ULTRA",
		TerminalWidth: width,
		Subagents:     []SubagentInfo{{Name: "reviewer", Status: "running"}},
		TaskCount:     1,
		ArtifactCount: 2,
		Cost:          &CostInfo{TotalUSD: 0.42},
	}

	swapInfo := AgySwapInfo{
		Alias:         "Studio Ultra",
		ActiveTier:    "ULTRA",
		ReadyReserves: 3,
		TotalAccounts: 5,
		Fleet: []FleetAccountView{
			{Email: "sam@example.com", Alias: "Dev Pro", Tier: "PRO", Status: "ready", PrimaryPct: 100},
			{Email: "riley@example.com", Alias: "Ship Pro", Tier: "PRO", Status: "ready", PrimaryPct: 100},
			{Email: "morgan@example.com", Alias: "Build Pro", Tier: "PRO", Status: "ready", PrimaryPct: 95},
			{Email: "jordan@example.com", Alias: "Lab Ultra", Tier: "ULTRA", Status: "partial", PrimaryPct: 100, SecondaryPct: 100, HasSecondary: true, WaitSeconds: 2*86400 + 21*3600},
		},
	}

	git := GitDetail{
		Branch:    "main",
		Staged:    1,
		Modified:  2,
		Untracked: 1,
		Ahead:     1,
		Probed:    true,
	}
	sess := SessionView{
		ElapsedSec:        14 * 60,
		ActiveDeltaTokens: 14_000,
	}
	return data, swapInfo, git, sess
}

// RenderDemo produces a synthetic preview with zero disk state writes.
func RenderDemo(width int, agentState string, themeName string, singleLine bool, now time.Time, getenv func(string) string) string {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	data, swapInfo, git, sess := buildDemoFixture(width, agentState)
	usedTokens, ctxPct, ctxMax, cachePct := computeContextStats(data.ContextWindow, nil)
	cfg := applyEnvConfigOverrides(UserConfig{}, singleLine, getenv)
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
		RenderOptions{SingleLine: singleLine, ThemeName: themeName},
		cfg,
		true,
		nil,
	)
}

func renderWithResolvedState(
	data *StatusLineData,
	quota map[string]QuotaBucket,
	swapInfo AgySwapInfo,
	git GitDetail,
	usedTokens int,
	ctxPct float64,
	ctxMax int,
	cachePct float64,
	sess SessionView,
	family string,
	now time.Time,
	getenv func(string) string,
	opt RenderOptions,
	cfg UserConfig,
	checkLegacy bool,
	click *clickRuntime,
) string {
	noColor := getenv("NO_COLOR") != "" || strings.EqualFold(getenv("TERM"), "dumb")
	var th theme
	if noColor {
		th = newThemeWithStyle("mono", false, cfg.NoBlink, cfg.EffectiveGaugeStyle(), cfg.EffectivePillStyle())
	} else {
		themeName := resolveThemeWithConfig(opt.ThemeName, cfg, checkLegacy, getenv)
		th = newThemeWithStyle(themeName, true, cfg.NoBlink, cfg.EffectiveGaugeStyle(), cfg.EffectivePillStyle())
	}

	cols := resolveWidth(data.TerminalWidth, getenv)
	if cfg.NeedsModularLayout() {
		primary5h, has5h := lookupBucket(quota, family, "5h")
		primary7d, has7d := lookupBucket(quota, family, "weekly")
		primaryMinPct, hasPrimaryMin := poolMinRemainingPct(primary5h, has5h, primary7d, has7d)
		rc := renderContext{
			data:        data,
			quota:       quota,
			swapInfo:    swapInfo,
			git:         git,
			usedTokens:  usedTokens,
			ctxPct:      ctxPct,
			ctxMax:      ctxMax,
			cachePct:    cachePct,
			sess:        sess,
			family:      family,
			now:         now,
			getenv:      getenv,
			cfg:         cfg,
			bp:          ResolveLayoutBlueprint(cfg),
			th:          th,
			working:     isWorkingState(data.AgentState),
			needsAction: data.ToolConfirmationPending || data.PendingInputCount > 0,
			lowQuota:    hasPrimaryMin && primaryMinPct < cfg.EffectiveLowQuotaPct(),
			click:       click,
		}
		return click.finalizeOutput(renderModularHUD(rc, cols), cols)
	}

	showRow2 := !cfg.SingleLine && cols >= 58 && !cfg.HideAccount && !cfg.HideFleet && len(swapInfo.Fleet) > 0

	row1 := renderRow1(data, quota, swapInfo, git, usedTokens, ctxPct, ctxMax, cachePct, sess, family, showRow2, cols, now, getenv, cfg, th, click)
	if !showRow2 {
		return click.finalizeOutput(row1, cols)
	}

	row2 := renderRow2(quota, swapInfo, family, cols, cfg, th, click)
	if row2 == "" {
		return click.finalizeOutput(row1, cols)
	}
	return click.finalizeOutput(row1+"\n"+row2, cols)
}

func resolveWidth(payloadWidth int, getenv func(string) string) int {
	if payloadWidth > 0 {
		return payloadWidth
	}
	if getenv != nil {
		if c := strings.TrimSpace(getenv("COLUMNS")); c != "" {
			if n, err := strconv.Atoi(c); err == nil && n > 0 {
				return n
			}
		}
	}
	return 100
}

// ── Row 1: Primary Session & Telemetry Builder ─────────────────────────────

func isWorkingState(agentState string) bool {
	s := strings.ToLower(strings.TrimSpace(agentState))
	switch s {
	case "", "idle", "ready", "done", "completed", "waiting", "stopped":
		return false
	default:
		return true
	}
}

func formatWorkingLabel(agentState string) string {
	s := strings.ToLower(strings.TrimSpace(agentState))
	switch s {
	case "thinking":
		return "THINKING"
	case "tool_use", "tool", "executing":
		return "TOOL"
	case "streaming", "generating":
		return "STREAM"
	case "retrying":
		return "RETRY"
	case "initializing":
		return "INIT"
	case "working", "running":
		return "WORKING"
	default:
		return clip(strings.ToUpper(s), 8)
	}
}

func renderRow1(
	data *StatusLineData,
	quota map[string]QuotaBucket,
	swapInfo AgySwapInfo,
	git GitDetail,
	usedTokens int,
	ctxPct float64,
	ctxMax int,
	cachePct float64,
	sess SessionView,
	family string,
	showRow2 bool,
	cols int,
	now time.Time,
	getenv func(string) string,
	cfg UserConfig,
	th theme,
	click *clickRuntime,
) string {
	working := isWorkingState(data.AgentState)
	needsAction := data.ToolConfirmationPending || data.PendingInputCount > 0
	sep := separatorString(cfg.EffectiveSeparatorStyle())
	sepW := DisplayWidth(sep)

	startLevel := preferredRow1Level(cols)
	for level := startLevel; level >= 0; level-- {
		leftGroups := buildRow1LeftGroups(data, quota, swapInfo, usedTokens, ctxPct, ctxMax, cachePct, sess, family, showRow2, working, needsAction, level, now, cfg, th, click)
		leftW := groupsWidth(leftGroups)
		if leftW > cols && level > 0 {
			continue
		}

		candidates := buildRow1RightCandidates(data, git, sess, level, getenv, cfg, th)
		if level >= 2 && len(candidates) > 0 {
			minRight := spansWidth(candidates[0].spans)
			if leftW+2+minRight > cols {
				continue
			}
		}

		var b strings.Builder
		b.Grow(cols * 6)
		if leftW > cols {
			renderGroupsInto(&b, leftGroups, th)
			return hardTruncateANSI(b.String(), cols, th.enabled)
		}

		selected, rightW := selectRightCandidates(candidates, cols-leftW-2, sepW)
		renderGroupsInto(&b, leftGroups, th)
		if rightW > 0 {
			gap := cols - leftW - rightW
			if gap < 2 {
				gap = 2
			}
			b.WriteString(spaces(gap))
			writeRightCandidatesInto(&b, selected, sep, th)
		}
		return b.String()
	}

	leftGroups := buildRow1LeftGroups(data, quota, swapInfo, usedTokens, ctxPct, ctxMax, cachePct, sess, family, showRow2, working, needsAction, 0, now, cfg, th, click)
	var b strings.Builder
	b.Grow(cols * 4)
	renderGroupsInto(&b, leftGroups, th)
	return hardTruncateANSI(b.String(), cols, th.enabled)
}

func preferredRow1Level(cols int) int {
	switch {
	case cols >= 144:
		return 5
	case cols >= 118:
		return 4
	case cols >= 92:
		return 3
	case cols >= 68:
		return 2
	case cols >= 48:
		return 1
	default:
		return 0
	}
}

func buildRow1LeftGroups(
	data *StatusLineData,
	quota map[string]QuotaBucket,
	swapInfo AgySwapInfo,
	usedTokens int,
	ctxPct float64,
	ctxMax int,
	cachePct float64,
	sess SessionView,
	family string,
	showRow2 bool,
	working bool,
	needsAction bool,
	level int,
	now time.Time,
	cfg UserConfig,
	th theme,
	click *clickRuntime,
) []group {
	groups := make([]group, 0, 3)

	primary5h, has5h := lookupBucket(quota, family, "5h")
	primary7d, has7d := lookupBucket(quota, family, "weekly")
	primaryMinPct, hasPrimaryMin := poolMinRemainingPct(primary5h, has5h, primary7d, has7d)
	lowQuota := hasPrimaryMin && primaryMinPct < cfg.EffectiveLowQuotaPct()

	if acct := buildRow1IdentityGroup(data, swapInfo, lowQuota, showRow2, working, needsAction, level, cfg, th, click); len(acct) > 0 {
		groups = append(groups, acct)
	}

	if qg := buildRow1QuotaGroup(quota, family, primary5h, has5h, primary7d, has7d, working, level, now, cfg, th); len(qg) > 0 {
		groups = append(groups, qg)
	}

	if !cfg.HideContext {
		if cg := buildRow1ContextGroup(usedTokens, ctxPct, ctxMax, cachePct, sess.ActiveDeltaTokens, working, level, cfg, th); len(cg) > 0 {
			groups = append(groups, cg)
		}
	}

	return groups
}

func buildRow1IdentityGroup(
	data *StatusLineData,
	swapInfo AgySwapInfo,
	lowQuota bool,
	showRow2 bool,
	working bool,
	needsAction bool,
	level int,
	cfg UserConfig,
	th theme,
	click *clickRuntime,
) group {
	hideAccount := cfg.HideAccount
	if hideAccount && !working && !needsAction {
		return nil
	}

	alias := ""
	if !hideAccount {
		maxA := 12
		if level >= 4 {
			maxA = 14
		} else if level <= 1 {
			maxA = 8
		}
		alias = shortAlias(swapInfo.Alias, maxA)
	}

	showInlineSwap := !hideAccount && lowQuota && (!showRow2 || len(swapInfo.Fleet) == 0)

	if level == 0 {
		if needsAction {
			return group{{text: "◉ ACTION", style: th.style(th.p.Amber, nil, true, true)}}
		}
		if working {
			return group{{text: "◆", style: th.style(th.p.Cyan, nil, true, true)}}
		}
		if showInlineSwap {
			return inlineSwapSpan(swapInfo.ReadyReserves, false, th)
		}
		return nil
	}

	if level == 1 {
		g := make(group, 0, 3)
		switch {
		case needsAction:
			g = append(g,
				span{text: "◉", style: th.style(th.p.Amber, nil, true, true)},
				span{text: " ACT", style: th.fgBold(th.p.Amber)},
			)
		case working:
			g = append(g, span{text: "◆", style: th.style(th.p.Cyan, nil, true, true)})
			if alias != "" {
				g = append(g, span{text: " " + alias, style: th.fg(th.p.Text)})
			}
		case alias != "":
			g = append(g,
				span{text: "⬢", style: th.fg(th.p.Orange)},
				span{text: alias, style: th.fg(th.p.Text)},
			)
		}
		if showInlineSwap {
			g = append(g, inlineSwapSpan(swapInfo.ReadyReserves, len(g) > 0, th)...)
		}
		return g
	}

	g := make(group, 0, 8)
	var bgPtr *rgb
	switch {
	case needsAction:
		if th.pill != PillMinimal {
			b := th.p.BgAlertPill
			bgPtr = &b
		}
		if bgPtr != nil {
			g = append(g, span{text: " ", style: th.bgOnly(*bgPtr)})
		}
		g = append(g, span{text: "◉", style: th.style(th.p.Amber, bgPtr, true, true)})
		if alias != "" {
			g = append(g,
				span{text: " " + alias, style: th.style(th.p.Text, bgPtr, true, false)},
				span{text: " · ", style: th.style(th.p.Muted, bgPtr, false, false)},
			)
		} else {
			g = append(g, span{text: " ", style: bgPadStyle(bgPtr, th)})
		}
		g = append(g, span{text: "CONFIRM", style: th.style(th.p.Amber, bgPtr, true, false)})
		if bgPtr != nil {
			g = append(g, span{text: " ", style: th.bgOnly(*bgPtr)})
		}
	case working:
		if th.pill != PillMinimal {
			b := th.p.BgWorkPill
			bgPtr = &b
		}
		if bgPtr != nil {
			g = append(g, span{text: " ", style: th.bgOnly(*bgPtr)})
		}
		g = append(g, span{text: "◆", style: th.style(th.p.Cyan, bgPtr, true, true)})
		if alias != "" {
			g = append(g,
				span{text: " " + alias, style: th.style(th.p.Text, bgPtr, true, false)},
				span{text: " · ", style: th.style(th.p.Dim, bgPtr, false, false)},
			)
		} else {
			g = append(g, span{text: " ", style: bgPadStyle(bgPtr, th)})
		}
		g = append(g, span{text: formatWorkingLabel(data.AgentState), style: th.style(th.p.Cyan, bgPtr, true, false)})
		if bgPtr != nil {
			g = append(g, span{text: " ", style: th.bgOnly(*bgPtr)})
		}
	default:
		if alias == "" {
			return nil
		}
		if th.pill != PillMinimal {
			b := th.p.BgActivePill
			bgPtr = &b
		}
		if bgPtr != nil {
			g = append(g, span{text: " ", style: th.bgOnly(*bgPtr)})
		}
		g = append(g,
			span{text: "⬢ ", style: th.style(th.p.Orange, bgPtr, false, false)},
		)
		if click != nil && click.justSwitchedActive(data.Email) && level >= 2 {
			g = append(g, span{text: "✓ ", style: th.style(th.p.Green, bgPtr, true, false)})
		}
		g = append(g,
			span{text: alias, style: th.style(th.p.Text, bgPtr, true, false)},
		)
		if !cfg.HideTier && level >= 4 && swapInfo.ActiveTier != "" {
			tcol := hudTierColor(swapInfo.ActiveTier, th.p)
			g = append(g,
				span{text: " · ", style: th.style(th.p.Dim, bgPtr, false, false)},
				span{text: swapInfo.ActiveTier, style: th.style(tcol, bgPtr, true, false)},
			)
		}
		if bgPtr != nil {
			g = append(g, span{text: " ", style: th.bgOnly(*bgPtr)})
		}
	}

	if click != nil && click.blockedReason != "" && level >= 2 {
		if level >= 3 {
			g = append(g,
				span{text: " ⏸ ", style: th.fg(th.p.Amber)},
				span{text: clip(click.blockedReason, 16), style: th.fg(th.p.Muted)},
			)
		} else {
			g = append(g, span{text: " ⏸", style: th.fg(th.p.Amber)})
		}
	}

	if showInlineSwap {
		sw := inlineSwapSpan(swapInfo.ReadyReserves, false, th)
		if click != nil && swapInfo.ReadyReserves > 0 {
			if best := bestReadyAccount(swapInfo); best != nil {
				sw = click.wrapGroup("swap_ready", best.Email, best.Alias, best.Status, sw)
			}
		}
		g = append(g, span{text: " "})
		g = append(g, sw...)
	}
	return g
}

func bgPadStyle(bgPtr *rgb, th theme) string {
	if bgPtr != nil {
		return th.bgOnly(*bgPtr)
	}
	return ""
}

func inlineSwapSpan(readyReserves int, leadingSpace bool, th theme) group {
	prefix := ""
	if leadingSpace {
		prefix = " "
	}
	if readyReserves > 0 {
		return group{{text: formatPrefixInt(prefix+"⇄", readyReserves), style: th.style(th.p.Green, nil, true, true)}}
	}
	return group{{text: prefix + "!0", style: th.style(th.p.Red, nil, true, true)}}
}

func buildRow1QuotaGroup(
	quota map[string]QuotaBucket,
	family string,
	b5h QuotaBucket,
	has5h bool,
	b7d QuotaBucket,
	has7d bool,
	working bool,
	level int,
	now time.Time,
	cfg UserConfig,
	th theme,
) group {
	if cfg.HideQuota5h {
		has5h = false
	}
	if cfg.HideQuota7d {
		has7d = false
	}
	if !has5h && !has7d {
		return nil
	}

	priLabel := "GEM"
	if level <= 2 {
		priLabel = "Gem"
	}
	secFam, secLabel := secondaryFamily(family)
	if family == "3p" {
		priLabel = "3P"
	}

	g := make(group, 0, 18)
	if level == 0 {
		if has5h {
			pct5h := bucketRemainingPct(b5h)
			c, pace := quotaColorRGB(pct5h, b5h, 18000, now, th)
			g = append(g, span{text: "5h ", style: th.fg(th.p.Muted)})
			if pct5h <= 15.0 {
				g = append(g, span{text: "●", style: th.style(th.p.Red, nil, true, true)})
			}
			g = append(g, span{text: pctString(pct5h), style: th.fgBold(c)})
			if pace && !cfg.HidePaceWarn {
				g = append(g, span{text: "▲", style: th.fg(th.p.Amber)})
			}
			if !cfg.HideResetTime {
				if remSec, ok := bucketResetSeconds(b5h, now); ok && remSec > 0 && pct5h <= 60.0 {
					g = append(g, span{text: "↻" + formatCompactSpan(remSec), style: th.fg(th.p.Dim)})
				}
			}
		} else {
			pct7d := bucketRemainingPct(b7d)
			c, _ := quotaColorRGB(pct7d, b7d, 604800, now, th)
			g = append(g,
				span{text: "7d ", style: th.fg(th.p.Muted)},
				span{text: pctString(pct7d), style: th.fgBold(c)},
			)
		}
		return g
	}

	if level == 1 {
		if has5h {
			pct5h := bucketRemainingPct(b5h)
			c, pace := quotaColorRGB(pct5h, b5h, 18000, now, th)
			g = append(g, span{text: "5h ", style: th.fg(th.p.Dim)})
			if pct5h <= 15.0 {
				g = append(g, span{text: "●", style: th.style(th.p.Red, nil, true, true)})
			}
			g = append(g, span{text: pctString(pct5h), style: th.style(c, nil, pct5h <= 20, false)})
			if pace && !cfg.HidePaceWarn {
				g = append(g, span{text: "▲", style: th.fg(th.p.Amber)})
			}
			if !cfg.HideResetTime {
				if remSec, ok := bucketResetSeconds(b5h, now); ok && remSec > 0 && pct5h < 99.5 {
					g = append(g, span{text: " ↻" + formatCompactSpan(remSec), style: th.fg(th.p.Dim)})
				}
			}
		}
		if has7d {
			if len(g) > 0 {
				g = append(g, span{text: " · ", style: th.fg(th.p.Dim)})
			}
			pct7d := bucketRemainingPct(b7d)
			c, pace := quotaColorRGB(pct7d, b7d, 604800, now, th)
			g = append(g,
				span{text: "7d ", style: th.fg(th.p.Dim)},
				span{text: pctString(pct7d), style: th.fg(c)},
			)
			if pace && !cfg.HidePaceWarn {
				g = append(g, span{text: "▲", style: th.fg(th.p.Amber)})
			}
		}
		return g
	}

	var bar5Cells int
	bar7Cells := 0
	barSecCells := 0
	switch level {
	case 5:
		bar5Cells, bar7Cells, barSecCells = 8, 5, 4
	case 4:
		bar5Cells, bar7Cells, barSecCells = 6, 4, 0
	case 3:
		bar5Cells, bar7Cells, barSecCells = 5, 0, 0
	default:
		bar5Cells, bar7Cells, barSecCells = 4, 0, 0
	}
	scale := cfg.EffectiveBarScale()
	bar5Cells = scaleBarCells(bar5Cells, scale)
	if bar7Cells > 0 {
		bar7Cells = scaleBarCells(bar7Cells, scale)
	}
	if barSecCells > 0 {
		barSecCells = scaleBarCells(barSecCells, scale)
	}

	g = append(g, span{text: priLabel + " ", style: th.fg(th.p.Muted)})
	firstAdded := false
	if has5h {
		pct5h := bucketRemainingPct(b5h)
		c, pace := quotaColorRGB(pct5h, b5h, 18000, now, th)
		g = append(g, span{text: "5h ", style: th.fg(th.p.Dim)})
		g = append(g, renderLaserBar(pct5h, bar5Cells, c, working, th)...)
		g = append(g, span{text: " ", style: ""})
		if pct5h <= 15.0 {
			g = append(g, span{text: "●", style: th.style(th.p.Red, nil, true, true)})
		}
		g = append(g, span{text: pctString(pct5h), style: th.style(c, nil, pct5h <= 20, false)})
		if pace && !cfg.HidePaceWarn {
			g = append(g, span{text: "▲", style: th.fg(th.p.Amber)})
		}
		if !cfg.HideResetTime {
			if remSec, ok := bucketResetSeconds(b5h, now); ok && remSec > 0 && pct5h < 99.5 {
				g = append(g, span{text: " ↻" + formatCompactSpan(remSec), style: th.fg(th.p.Dim)})
			}
		}
		firstAdded = true
	}

	if has7d {
		if firstAdded {
			g = append(g, span{text: " · ", style: th.fg(th.p.Dim)})
		}
		pct7d := bucketRemainingPct(b7d)
		c, pace := quotaColorRGB(pct7d, b7d, 604800, now, th)
		g = append(g, span{text: "7d ", style: th.fg(th.p.Dim)})
		if bar7Cells > 0 {
			g = append(g, renderLaserBar(pct7d, bar7Cells, c, working, th)...)
			g = append(g, span{text: " ", style: ""})
		}
		g = append(g, span{text: pctString(pct7d), style: th.style(c, nil, pct7d <= 20, false)})
		if pace && !cfg.HidePaceWarn {
			g = append(g, span{text: "▲", style: th.fg(th.p.Amber)})
		}
		if !cfg.HideResetTime {
			if remSec, ok := bucketResetSeconds(b7d, now); ok && remSec > 0 && pct7d <= 30.0 {
				g = append(g, span{text: " ↻" + formatCompactSpan(remSec), style: th.fg(th.p.Dim)})
			}
		}
	}

	if level >= 3 && !cfg.HideQuotaSecondary {
		sec5h, hasSec5h := lookupBucket(quota, secFam, "5h")
		sec7d, hasSec7d := lookupBucket(quota, secFam, "weekly")
		if secMin, ok := poolMinRemainingPct(sec5h, hasSec5h, sec7d, hasSec7d); ok {
			secCol := th.p.Muted
			if secMin < 50.0 {
				var ref QuotaBucket
				var win int64
				if hasSec5h && (!hasSec7d || bucketRemainingPct(sec5h) <= bucketRemainingPct(sec7d)) {
					ref = sec5h
					win = 18000
				} else {
					ref = sec7d
					win = 604800
				}
				secCol, _ = quotaColorRGB(secMin, ref, win, now, th)
			}
			g = append(g,
				span{text: " · ", style: th.fg(th.p.Dim)},
				span{text: secLabel + " ", style: th.fg(th.p.Dim)},
			)
			if barSecCells > 0 {
				barCol := th.p.Green
				if secMin < 50.0 {
					barCol = secCol
				}
				g = append(g, renderLaserBar(secMin, barSecCells, barCol, false, th)...)
				g = append(g, span{text: " ", style: ""})
			}
			g = append(g, span{text: pctString(secMin), style: th.fg(secCol)})
		}
	}
	return g
}

func scaleBarCells(base int, scale BarScale) int {
	switch scale {
	case BarScaleCompact:
		if base-2 < 2 {
			return 2
		}
		return base - 2
	case BarScaleWide:
		if base+3 > 16 {
			return 16
		}
		return base + 3
	default:
		return base
	}
}

func computeContextStats(ctx *ContextInfo, exceeds200k *bool) (usedTokens int, pct float64, windowSize int, cachePct float64) {
	if ctx == nil {
		return 0, 0, 0, 0
	}
	windowSize = ctx.ContextWindowSize
	if ctx.CurrentUsage != nil {
		cu := ctx.CurrentUsage
		usedTokens = cu.InputTokens + cu.CacheCreationInputTokens + cu.CacheReadInputTokens
		if usedTokens >= 2000 && cu.CacheReadInputTokens > 0 {
			cachePct = clamp(float64(cu.CacheReadInputTokens)/float64(usedTokens)*100.0, 0, 100)
		}
	}
	if ctx.UsedPercentage != nil {
		pct = clamp(*ctx.UsedPercentage, 0, 100)
	} else if windowSize > 0 && usedTokens > 0 {
		pct = clamp(float64(usedTokens)/float64(windowSize)*100.0, 0, 100)
	}
	if usedTokens == 0 && pct > 0 && windowSize > 0 {
		usedTokens = int(math.Round(pct / 100.0 * float64(windowSize)))
	}
	allowExceed := exceeds200k != nil && *exceeds200k
	if windowSize > 0 && !allowExceed && usedTokens > windowSize {
		usedTokens = windowSize
	}
	return usedTokens, pct, windowSize, cachePct
}

func buildRow1ContextGroup(
	usedTokens int,
	pct float64,
	windowSize int,
	cachePct float64,
	activeDelta int,
	working bool,
	level int,
	cfg UserConfig,
	th theme,
) group {
	c := ctxColorRGB(pct, th)

	if level <= 1 {
		return group{
			{text: renderPie(pct), style: th.fg(c)},
			{text: spacePctString(pct), style: th.style(c, nil, pct >= 80, false)},
		}
	}

	cells := 4
	switch level {
	case 5:
		cells = 8
	case 4:
		cells = 6
	case 3:
		cells = 5
	}
	cells = scaleBarCells(cells, cfg.EffectiveBarScale())

	g := make(group, 0, 10)
	g = append(g, span{text: "CTX ", style: th.fg(th.p.Muted)})
	g = append(g, renderLaserBar(pct, cells, c, working, th)...)
	g = append(g, span{text: spacePctString(pct), style: th.style(c, nil, pct >= 80, false)})

	if level >= 3 && windowSize > 0 && !cfg.HideContextTokens {
		g = append(g, span{
			text:  " " + formatTokens(usedTokens) + "/" + formatTokens(windowSize),
			style: th.fg(th.p.Dim),
		})
	}
	if level >= 4 && activeDelta >= 500 && !cfg.HideContextDelta {
		g = append(g, span{
			text:  " +" + formatTokens(activeDelta),
			style: th.fg(th.p.Cyan),
		})
	}
	if level >= 4 && cachePct >= 10.0 && !cfg.HideCacheHit {
		g = append(g, span{
			text:  " ⌁" + pctString(cachePct),
			style: th.fg(th.p.Green),
		})
	}
	return g
}

type rightCandidate struct {
	priority int
	order    int
	spans    group
}

func buildRow1RightCandidates(
	data *StatusLineData,
	git GitDetail,
	sess SessionView,
	level int,
	getenv func(string) string,
	cfg UserConfig,
	th theme,
) []rightCandidate {
	out := make([]rightCandidate, 0, 6)

	if !cfg.HideGit {
		if gg := buildGitRightGroup(git, level, cfg.HideGitDetails, th); len(gg) > 0 {
			out = append(out, rightCandidate{priority: 1, order: 3, spans: gg})
		}
	}

	if level >= 2 && !cfg.HideWorkspace {
		if ws := workspaceLabel(data, level, getenv); ws != "" {
			out = append(out, rightCandidate{
				priority: 2,
				order:    2,
				spans: group{
					{text: "⌂ ", style: th.fg(th.p.Dim)},
					{text: ws, style: th.fg(th.p.Cyan)},
				},
			})
		}
	}

	if !cfg.HideActivity {
		if act := buildActivityRightGroup(data, level, th); len(act) > 0 {
			out = append(out, rightCandidate{priority: 3, order: 4, spans: act})
		}
	}

	if level >= 2 && !cfg.HideCost && data.Cost != nil && data.Cost.TotalUSD >= 0.005 {
		out = append(out, rightCandidate{
			priority: 4,
			order:    5,
			spans:    group{{text: formatMoney(data.Cost.TotalUSD), style: th.fg(th.p.Muted)}},
		})
	}

	if level >= 3 && !cfg.HideSessionTime && sess.ElapsedSec >= 60 {
		out = append(out, rightCandidate{
			priority: 5,
			order:    6,
			spans:    group{{text: "◴" + formatCompactSpan(sess.ElapsedSec), style: th.fg(th.p.Dim)}},
		})
	}

	if level >= 4 && !cfg.HideTitle && strings.TrimSpace(data.ConversationTitle) != "" {
		maxT := 16
		if level >= 5 {
			maxT = 20
		}
		out = append(out, rightCandidate{
			priority: 6,
			order:    1,
			spans:    group{{text: "‹" + clip(strings.TrimSpace(data.ConversationTitle), maxT) + "›", style: th.fg(th.p.Muted)}},
		})
	}

	return out
}

func buildGitRightGroup(git GitDetail, level int, hideDetails bool, th theme) group {
	if git.Branch == "" {
		return nil
	}
	g := make(group, 0, 10)
	if level >= 2 && git.IsWorktree {
		g = append(g, span{text: "⧉ ", style: th.fg(th.p.Muted)})
	}
	maxBranch := 10
	switch {
	case level >= 4:
		maxBranch = 22
	case level >= 2:
		maxBranch = 15
	}
	g = append(g,
		span{text: "⎇ ", style: th.fg(th.p.Dim)},
		span{text: clip(git.Branch, maxBranch), style: th.fg(th.p.Purple)},
	)
	if hideDetails {
		return g
	}

	switch {
	case level >= 4:
		if git.Conflicts > 0 {
			g = append(g, span{text: formatPrefixInt(" ✖", git.Conflicts), style: th.fgBold(th.p.Red)})
		}
		if git.Staged > 0 {
			g = append(g, span{text: formatPrefixInt(" +", git.Staged), style: th.fg(th.p.Green)})
		}
		if git.Modified > 0 {
			g = append(g, span{text: formatPrefixInt(" ~", git.Modified), style: th.fg(th.p.Amber)})
		}
		if level >= 5 && git.Untracked > 0 {
			g = append(g, span{text: formatPrefixInt(" ?", git.Untracked), style: th.fg(th.p.Dim)})
		}
		if !git.Probed && git.Dirty && git.Conflicts+git.Staged+git.Modified+git.Untracked == 0 {
			g = append(g, span{text: " ●", style: th.fg(th.p.Amber)})
		}
		if git.Ahead > 0 {
			g = append(g, span{text: formatPrefixInt(" ↑", git.Ahead), style: th.fg(th.p.Cyan)})
		}
		if git.Behind > 0 {
			g = append(g, span{text: formatPrefixInt(" ↓", git.Behind), style: th.fg(th.p.Amber)})
		}
	case level >= 2:
		if git.Conflicts > 0 {
			g = append(g, span{text: formatPrefixInt(" ✖", git.Conflicts), style: th.fgBold(th.p.Red)})
		} else if git.Staged+git.Modified+git.Untracked > 0 || git.Dirty {
			g = append(g, span{text: " ●", style: th.fg(th.p.Amber)})
		}
		if git.Ahead > 0 {
			g = append(g, span{text: formatPrefixInt(" ↑", git.Ahead), style: th.fg(th.p.Cyan)})
		}
		if git.Behind > 0 {
			g = append(g, span{text: formatPrefixInt(" ↓", git.Behind), style: th.fg(th.p.Amber)})
		}
	case level == 1:
		if git.Conflicts > 0 {
			g = append(g, span{text: " ✖", style: th.fgBold(th.p.Red)})
		} else if git.Staged+git.Modified+git.Untracked > 0 || git.Dirty {
			g = append(g, span{text: " ●", style: th.fg(th.p.Amber)})
		}
	}
	return g
}

func buildActivityRightGroup(data *StatusLineData, level int, th theme) group {
	if level < 2 {
		return nil
	}
	g := make(group, 0, 5)
	addGap := func() {
		if len(g) > 0 {
			g = append(g, span{text: " ", style: ""})
		}
	}
	if activeSub := countActiveSubagents(data.Subagents); activeSub > 0 {
		addGap()
		g = append(g,
			span{text: "◈", style: th.style(th.p.Purple, nil, true, true)},
			span{text: strconv.Itoa(activeSub), style: th.fg(th.p.Purple)},
		)
	}
	if data.TaskCount > 0 {
		addGap()
		g = append(g, span{text: formatPrefixInt("◷", data.TaskCount), style: th.fg(th.p.Cyan)})
	}
	if level >= 4 && data.ArtifactCount > 0 {
		addGap()
		g = append(g, span{text: formatPrefixInt("✦", data.ArtifactCount), style: th.fg(th.p.Amber)})
	}
	return g
}

func separatorString(style SeparatorStyle) string {
	switch style {
	case SepPipe:
		return " │ "
	case SepSlash:
		return " / "
	case SepArrow:
		return " › "
	case SepSpace:
		return "  "
	default:
		return " · "
	}
}

func selectRightCandidates(candidates []rightCandidate, maxWidth, sepWidth int) ([]rightCandidate, int) {
	if maxWidth <= 0 || len(candidates) == 0 {
		return nil, 0
	}
	selected := make([]rightCandidate, 0, len(candidates))
	usedW := 0
	// candidates are emitted in ascending priority; insertion sort guard ensures deterministic priority order.
	sorted := make([]rightCandidate, len(candidates))
	copy(sorted, candidates)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j].priority < sorted[j-1].priority; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	for _, c := range sorted {
		cw := spansWidth(c.spans)
		needed := cw
		if len(selected) > 0 {
			needed += sepWidth
		}
		if usedW+needed <= maxWidth {
			selected = append(selected, c)
			usedW += needed
		}
	}
	if len(selected) == 0 {
		return nil, 0
	}
	for i := 1; i < len(selected); i++ {
		for j := i; j > 0 && selected[j].order < selected[j-1].order; j-- {
			selected[j], selected[j-1] = selected[j-1], selected[j]
		}
	}
	return selected, usedW
}

func writeRightCandidatesInto(b *strings.Builder, selected []rightCandidate, sep string, th theme) {
	dimStyle := th.fg(th.p.Dim)
	rst := th.reset()
	for i, c := range selected {
		if i > 0 {
			if dimStyle != "" && th.enabled && strings.TrimSpace(sep) != "" {
				b.WriteString(dimStyle)
				b.WriteString(sep)
				b.WriteString(rst)
			} else {
				b.WriteString(sep)
			}
		}
		renderSpansInto(b, c.spans, th)
	}
}
