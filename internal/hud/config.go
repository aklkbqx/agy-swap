package hud

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// GaugeStyle controls the glyph family used for quota and context bars.
type GaugeStyle string

const (
	GaugeLaser   GaugeStyle = "laser"
	GaugeBlock   GaugeStyle = "block"
	GaugeDots    GaugeStyle = "dots"
	GaugeBraille GaugeStyle = "braille"
	GaugeSlim    GaugeStyle = "slim"
	GaugeASCII   GaugeStyle = "ascii"
)

// SeparatorStyle controls the delimiter printed between right-hand HUD segments.
type SeparatorStyle string

const (
	SepDot   SeparatorStyle = "dot"
	SepPipe  SeparatorStyle = "pipe"
	SepSlash SeparatorStyle = "slash"
	SepArrow SeparatorStyle = "arrow"
	SepSpace SeparatorStyle = "space"
)

// PillStyle controls the active account / status badge framing on Row 1.
type PillStyle string

const (
	PillSolid   PillStyle = "solid"
	PillMinimal PillStyle = "minimal"
)

// BarScale controls relative gauge bar cell widths.
type BarScale string

const (
	BarScaleCompact BarScale = "compact"
	BarScaleNormal  BarScale = "normal"
	BarScaleWide    BarScale = "wide"
)

// GitRefreshProfile controls Git SWR cache TTLs and refresh behavior.
type GitRefreshProfile string

const (
	GitRefreshAdaptive GitRefreshProfile = "adaptive"
	GitRefreshFast     GitRefreshProfile = "fast"
	GitRefreshBattery  GitRefreshProfile = "battery"
	GitRefreshSync     GitRefreshProfile = "sync"
)

// ClickSwitchStyle controls how interactive Fleet Deck clicks are captured.
type ClickSwitchStyle string

const (
	ClickSwitchAuto ClickSwitchStyle = "auto"
	ClickSwitchOSC8 ClickSwitchStyle = "osc8"
	ClickSwitchPTY  ClickSwitchStyle = "pty"
	ClickSwitchOff  ClickSwitchStyle = "off"
)

// StyleOption describes a selectable style or behavior option for UI pickers and docs.
type StyleOption struct {
	ID          string
	Label       string
	Sample      string
	Description string
}

// GaugeStyles returns all supported gauge glyph styles in display order.
func GaugeStyles() []StyleOption {
	return []StyleOption{
		{ID: string(GaugeLaser), Label: "Laser", Sample: "━━━━╸─", Description: "Half-step continuous box-drawing beam (default)"},
		{ID: string(GaugeBlock), Label: "Blocks", Sample: "████▌░", Description: "Solid block progress bar with half-block tip"},
		{ID: string(GaugeDots), Label: "Dots", Sample: "●●●●◐○", Description: "Discrete dot orbs with half-filled tip"},
		{ID: string(GaugeBraille), Label: "Braille", Sample: "⣿⣿⣶⣀", Description: "High-density braille matrix gauge"},
		{ID: string(GaugeSlim), Label: "Slim", Sample: "▰▰▰▪▱", Description: "Segmented parallelograms with crisp gaps"},
		{ID: string(GaugeASCII), Label: "ASCII", Sample: "###=--", Description: "Universal plain-ASCII gauge for legacy fonts"},
	}
}

// SeparatorStyles returns all supported right-side group separators in display order.
func SeparatorStyles() []StyleOption {
	return []StyleOption{
		{ID: string(SepDot), Label: "Dot", Sample: " · ", Description: "Subtle middle dot delimiter (default)"},
		{ID: string(SepPipe), Label: "Pipe", Sample: " │ ", Description: "Crisp vertical bar separator"},
		{ID: string(SepSlash), Label: "Slash", Sample: " / ", Description: "Clean forward slash divider"},
		{ID: string(SepArrow), Label: "Chevron", Sample: " › ", Description: "Directional angle bracket divider"},
		{ID: string(SepSpace), Label: "Space", Sample: "  ", Description: "Minimal air gap with no visible glyph"},
	}
}

// PillStyles returns all supported identity pill styles in display order.
func PillStyles() []StyleOption {
	return []StyleOption{
		{ID: string(PillSolid), Label: "Solid Pill", Sample: " ⬢ Studio ", Description: "Shaded pill background badge (default)"},
		{ID: string(PillMinimal), Label: "Minimal", Sample: "⬢ Studio", Description: "Borderless colored badge with no background fill"},
	}
}

// BarScales returns all supported gauge width profiles in display order.
func BarScales() []StyleOption {
	return []StyleOption{
		{ID: string(BarScaleCompact), Label: "Compact", Sample: "━━─", Description: "Shorter gauges leaving extra breathing room"},
		{ID: string(BarScaleNormal), Label: "Normal", Sample: "━━━━╸─", Description: "Balanced responsive gauge widths (default)"},
		{ID: string(BarScaleWide), Label: "Wide", Sample: "━━━━━━╸─", Description: "Longer high-resolution gauges on wide terminals"},
	}
}

// GitRefreshProfiles returns all supported Git refresh cadence profiles in display order.
func GitRefreshProfiles() []StyleOption {
	return []StyleOption{
		{ID: string(GitRefreshAdaptive), Label: "Adaptive SWR", Sample: "1s / 1.5s / 8s", Description: "Fast while active, relaxed when idle & clean (default)"},
		{ID: string(GitRefreshFast), Label: "Fast", Sample: "0.5s / 1s / 4s", Description: "Ultra-snappy background polling for busy branches"},
		{ID: string(GitRefreshBattery), Label: "Battery", Sample: "3s / 5s / 15s", Description: "Low-overhead polling for large monorepos"},
		{ID: string(GitRefreshSync), Label: "Synchronous", Sample: "Always live", Description: "Refresh git status inline on every stale render"},
	}
}

// ClickSwitchModes returns all supported Fleet click-to-switch trigger modes.
func ClickSwitchModes() []StyleOption {
	return []StyleOption{
		{ID: string(ClickSwitchAuto), Label: "Auto Dual", Sample: "OSC8 + PTY", Description: "Emit signed OSC 8 hyperlinks and PTY alt-screen Hit-Map (default)"},
		{ID: string(ClickSwitchOSC8), Label: "OSC 8 Link", Sample: "Cmd+Click", Description: "Emit signed agy-swap:// hyperlinks only (inline/external handler)"},
		{ID: string(ClickSwitchPTY), Label: "PTY Click", Sample: "Left-Click", Description: "Write Hit-Map for single left-click in supervised alt-screen only"},
		{ID: string(ClickSwitchOff), Label: "Disabled", Sample: "Read-only", Description: "Disable click links and Hit-Map generation"},
	}
}

// UserConfig stores persistent HUD appearance, widget visibility, and realtime preferences.
// Its zero value reproduces the exact default behavior with zero disk configuration.
type UserConfig struct {
	Theme          string          `json:"theme,omitempty"`
	Layout         LayoutID        `json:"layout,omitempty"`
	SegmentStyle   SegmentStyle    `json:"segment_style,omitempty"`
	Alignment      LayoutAlignment `json:"alignment,omitempty"`
	Density        LayoutDensity   `json:"density,omitempty"`
	Divider        DividerStyle    `json:"divider,omitempty"`
	MeterFormat    MeterFormat     `json:"meter_format,omitempty"`
	CustomRows     []RowLayoutSpec `json:"custom_rows,omitempty"`
	GaugeStyle     GaugeStyle      `json:"gauge_style,omitempty"`
	SeparatorStyle SeparatorStyle  `json:"separator_style,omitempty"`
	PillStyle      PillStyle       `json:"pill_style,omitempty"`
	BarScale       BarScale        `json:"bar_scale,omitempty"`
	SingleLine     bool            `json:"single_line,omitempty"`
	NoBlink        bool            `json:"no_blink,omitempty"`
	HideAccount    bool            `json:"hide_account,omitempty"`

	HideTier           bool `json:"hide_tier,omitempty"`
	HideQuota5h        bool `json:"hide_quota_5h,omitempty"`
	HideQuota7d        bool `json:"hide_quota_7d,omitempty"`
	HideQuotaSecondary bool `json:"hide_quota_secondary,omitempty"`
	HideResetTime      bool `json:"hide_reset_time,omitempty"`
	HidePaceWarn       bool `json:"hide_pace_warn,omitempty"`
	HideContext        bool `json:"hide_context,omitempty"`
	HideContextTokens  bool `json:"hide_context_tokens,omitempty"`
	HideContextDelta   bool `json:"hide_context_delta,omitempty"`
	HideCacheHit       bool `json:"hide_cache_hit,omitempty"`
	HideWorkspace      bool `json:"hide_workspace,omitempty"`
	HideGit            bool `json:"hide_git,omitempty"`
	HideGitDetails     bool `json:"hide_git_details,omitempty"`
	HideActivity       bool `json:"hide_activity,omitempty"`
	HideCost           bool `json:"hide_cost,omitempty"`
	HideSessionTime    bool `json:"hide_session_time,omitempty"`
	HideTitle          bool `json:"hide_title,omitempty"`
	HideFleet          bool `json:"hide_fleet,omitempty"`
	HideFleetSummary   bool `json:"hide_fleet_summary,omitempty"`

	GitRefresh          GitRefreshProfile `json:"git_refresh,omitempty"`
	LowQuotaAlertPct    int               `json:"low_quota_alert_pct,omitempty"`
	ClickSwitch         ClickSwitchStyle  `json:"click_switch,omitempty"`
	AllowCooldownClick  bool              `json:"allow_cooldown_click,omitempty"`
	HideSupervisorState bool              `json:"hide_supervisor_state,omitempty"`
}

// DefaultUserConfig returns the default HUD configuration (zero value).
func DefaultUserConfig() UserConfig {
	return UserConfig{}
}

// PresetFullConfig enables all telemetry widgets across 2 rows while preserving theme, style, and realtime settings.
func PresetFullConfig(base UserConfig) UserConfig {
	out := base.Normalize()
	clearWidgetHides(&out)
	out.SingleLine = false
	return out.Normalize()
}

// PresetCompactConfig hides secondary details while keeping appearance, theme, and realtime settings.
func PresetCompactConfig(base UserConfig) UserConfig {
	out := base.Normalize()
	clearWidgetHides(&out)
	out.SingleLine = false
	out.HideTier = true
	out.HideQuota7d = true
	out.HideQuotaSecondary = true
	out.HidePaceWarn = true
	out.HideContextDelta = true
	out.HideCacheHit = true
	out.HideGitDetails = true
	out.HideCost = true
	out.HideTitle = true
	out.HideFleetSummary = true
	return out.Normalize()
}

// PresetMinimalConfig enables single-line essential telemetry while preserving theme and style choices.
func PresetMinimalConfig(base UserConfig) UserConfig {
	out := base.Normalize()
	clearWidgetHides(&out)
	out.SingleLine = true
	out.HideTier = true
	out.HideQuota7d = true
	out.HideQuotaSecondary = true
	out.HideResetTime = true
	out.HidePaceWarn = true
	out.HideContextTokens = true
	out.HideContextDelta = true
	out.HideCacheHit = true
	out.HideGitDetails = true
	out.HideActivity = true
	out.HideCost = true
	out.HideSessionTime = true
	out.HideTitle = true
	out.HideFleet = true
	return out.Normalize()
}

func clearWidgetHides(c *UserConfig) {
	c.HideTier = false
	c.HideQuota5h = false
	c.HideQuota7d = false
	c.HideQuotaSecondary = false
	c.HideResetTime = false
	c.HidePaceWarn = false
	c.HideContext = false
	c.HideContextTokens = false
	c.HideContextDelta = false
	c.HideCacheHit = false
	c.HideWorkspace = false
	c.HideGit = false
	c.HideGitDetails = false
	c.HideActivity = false
	c.HideCost = false
	c.HideSessionTime = false
	c.HideTitle = false
	c.HideFleet = false
	c.HideFleetSummary = false
}

// Normalize canonicalizes enum fields, theme identifiers, custom rows, and bounds, collapsing explicit defaults to zero values.
func (c UserConfig) Normalize() UserConfig {
	if c.Theme != "" {
		if canonical, ok := IsValidThemeName(c.Theme); ok {
			c.Theme = canonical
		} else {
			c.Theme = ""
		}
	}
	c.CustomRows = normalizeRowSpecs(c.CustomRows)
	if c.Layout != "" {
		c.Layout = normalizeLayoutID(c.Layout)
		if c.Layout == LayoutCockpit {
			c.Layout = ""
		}
		if c.Layout == LayoutCustom && len(c.CustomRows) == 0 {
			c.Layout = ""
		}
	}
	c.SegmentStyle = normalizeSegmentStyle(c.SegmentStyle)
	c.Alignment = normalizeLayoutAlignment(c.Alignment)
	c.Density = normalizeLayoutDensity(c.Density)
	c.Divider = normalizeDividerStyle(c.Divider)
	c.MeterFormat = normalizeMeterFormat(c.MeterFormat)
	c.GaugeStyle = normalizeGaugeStyle(c.GaugeStyle)
	if c.GaugeStyle == GaugeLaser {
		c.GaugeStyle = ""
	}
	c.SeparatorStyle = normalizeSeparatorStyle(c.SeparatorStyle)
	if c.SeparatorStyle == SepDot {
		c.SeparatorStyle = ""
	}
	c.PillStyle = normalizePillStyle(c.PillStyle)
	if c.PillStyle == PillSolid {
		c.PillStyle = ""
	}
	c.BarScale = normalizeBarScale(c.BarScale)
	if c.BarScale == BarScaleNormal {
		c.BarScale = ""
	}
	c.GitRefresh = normalizeGitRefresh(c.GitRefresh)
	if c.GitRefresh == GitRefreshAdaptive {
		c.GitRefresh = ""
	}
	c.ClickSwitch = normalizeClickSwitch(c.ClickSwitch)
	if c.ClickSwitch == ClickSwitchAuto {
		c.ClickSwitch = ""
	}
	if c.LowQuotaAlertPct < 0 {
		c.LowQuotaAlertPct = 0
	} else if c.LowQuotaAlertPct > 0 {
		if c.LowQuotaAlertPct < 10 {
			c.LowQuotaAlertPct = 10
		} else if c.LowQuotaAlertPct > 50 {
			c.LowQuotaAlertPct = 50
		}
		if c.LowQuotaAlertPct == 25 {
			c.LowQuotaAlertPct = 0
		}
	}
	return c
}

// Clone returns a deep copy of c so slice fields like CustomRows are never aliased.
func (c UserConfig) Clone() UserConfig {
	c.CustomRows = cloneRowSpecs(c.CustomRows)
	return c
}

// Equal compares two UserConfig values after normalization.
func (c UserConfig) Equal(other UserConfig) bool {
	a := c.Normalize()
	b := other.Normalize()
	if !equalRowSpecs(a.CustomRows, b.CustomRows) {
		return false
	}
	a.CustomRows = nil
	b.CustomRows = nil
	return a.scalarFieldsEqual(b)
}

func (c UserConfig) scalarFieldsEqual(o UserConfig) bool {
	return c.Theme == o.Theme &&
		c.Layout == o.Layout &&
		c.SegmentStyle == o.SegmentStyle &&
		c.Alignment == o.Alignment &&
		c.Density == o.Density &&
		c.Divider == o.Divider &&
		c.MeterFormat == o.MeterFormat &&
		c.GaugeStyle == o.GaugeStyle &&
		c.SeparatorStyle == o.SeparatorStyle &&
		c.PillStyle == o.PillStyle &&
		c.BarScale == o.BarScale &&
		c.SingleLine == o.SingleLine &&
		c.NoBlink == o.NoBlink &&
		c.HideAccount == o.HideAccount &&
		c.HideTier == o.HideTier &&
		c.HideQuota5h == o.HideQuota5h &&
		c.HideQuota7d == o.HideQuota7d &&
		c.HideQuotaSecondary == o.HideQuotaSecondary &&
		c.HideResetTime == o.HideResetTime &&
		c.HidePaceWarn == o.HidePaceWarn &&
		c.HideContext == o.HideContext &&
		c.HideContextTokens == o.HideContextTokens &&
		c.HideContextDelta == o.HideContextDelta &&
		c.HideCacheHit == o.HideCacheHit &&
		c.HideWorkspace == o.HideWorkspace &&
		c.HideGit == o.HideGit &&
		c.HideGitDetails == o.HideGitDetails &&
		c.HideActivity == o.HideActivity &&
		c.HideCost == o.HideCost &&
		c.HideSessionTime == o.HideSessionTime &&
		c.HideTitle == o.HideTitle &&
		c.HideFleet == o.HideFleet &&
		c.HideFleetSummary == o.HideFleetSummary &&
		c.GitRefresh == o.GitRefresh &&
		c.LowQuotaAlertPct == o.LowQuotaAlertPct &&
		c.ClickSwitch == o.ClickSwitch &&
		c.AllowCooldownClick == o.AllowCooldownClick &&
		c.HideSupervisorState == o.HideSupervisorState
}

// IsDefault reports whether all fields match default HUD settings.
func (c UserConfig) IsDefault() bool {
	return c.Equal(UserConfig{})
}

// EffectiveLayoutID returns the resolved canonical layout ID.
func (c UserConfig) EffectiveLayoutID() LayoutID { return normalizeLayoutID(c.Layout) }

// NeedsModularLayout reports whether c uses a non-default layout, chrome, alignment, density, divider, meter format, or custom rows.
func (c UserConfig) NeedsModularLayout() bool {
	n := c.Normalize()
	return n.Layout != "" ||
		len(n.CustomRows) > 0 ||
		n.SegmentStyle != SegInherit ||
		n.Alignment != AlignInherit ||
		n.Density != DensityInherit ||
		n.Divider != DividerInherit ||
		n.MeterFormat != MeterInherit
}

// EffectiveGaugeStyle returns the resolved gauge glyph style.
func (c UserConfig) EffectiveGaugeStyle() GaugeStyle { return normalizeGaugeStyle(c.GaugeStyle) }

// EffectiveSeparatorStyle returns the resolved right-side delimiter style.
func (c UserConfig) EffectiveSeparatorStyle() SeparatorStyle {
	return normalizeSeparatorStyle(c.SeparatorStyle)
}

// EffectivePillStyle returns the resolved identity badge framing style.
func (c UserConfig) EffectivePillStyle() PillStyle { return normalizePillStyle(c.PillStyle) }

// EffectiveBarScale returns the resolved gauge bar scale.
func (c UserConfig) EffectiveBarScale() BarScale { return normalizeBarScale(c.BarScale) }

// EffectiveGitRefresh returns the resolved Git SWR cadence profile.
func (c UserConfig) EffectiveGitRefresh() GitRefreshProfile {
	return normalizeGitRefresh(c.GitRefresh)
}

// EffectiveClickSwitch returns the resolved click-to-switch trigger mode.
func (c UserConfig) EffectiveClickSwitch() ClickSwitchStyle {
	return normalizeClickSwitch(c.ClickSwitch)
}

// EffectiveLowQuotaPct returns the low-quota swap highlight threshold percentage.
func (c UserConfig) EffectiveLowQuotaPct() float64 {
	if c.LowQuotaAlertPct <= 0 {
		return 25.0
	}
	if c.LowQuotaAlertPct < 10 {
		return 10.0
	}
	if c.LowQuotaAlertPct > 50 {
		return 50.0
	}
	return float64(c.LowQuotaAlertPct)
}

func normalizeGaugeStyle(s GaugeStyle) GaugeStyle {
	switch GaugeStyle(strings.ToLower(strings.TrimSpace(string(s)))) {
	case GaugeBlock:
		return GaugeBlock
	case GaugeDots:
		return GaugeDots
	case GaugeBraille:
		return GaugeBraille
	case GaugeSlim:
		return GaugeSlim
	case GaugeASCII:
		return GaugeASCII
	default:
		return GaugeLaser
	}
}

func normalizeSeparatorStyle(s SeparatorStyle) SeparatorStyle {
	switch SeparatorStyle(strings.ToLower(strings.TrimSpace(string(s)))) {
	case SepPipe:
		return SepPipe
	case SepSlash:
		return SepSlash
	case SepArrow:
		return SepArrow
	case SepSpace:
		return SepSpace
	default:
		return SepDot
	}
}

func normalizePillStyle(s PillStyle) PillStyle {
	switch PillStyle(strings.ToLower(strings.TrimSpace(string(s)))) {
	case PillMinimal:
		return PillMinimal
	default:
		return PillSolid
	}
}

func normalizeBarScale(s BarScale) BarScale {
	switch BarScale(strings.ToLower(strings.TrimSpace(string(s)))) {
	case BarScaleCompact:
		return BarScaleCompact
	case BarScaleWide:
		return BarScaleWide
	default:
		return BarScaleNormal
	}
}

func normalizeGitRefresh(p GitRefreshProfile) GitRefreshProfile {
	switch GitRefreshProfile(strings.ToLower(strings.TrimSpace(string(p)))) {
	case GitRefreshFast:
		return GitRefreshFast
	case GitRefreshBattery:
		return GitRefreshBattery
	case GitRefreshSync:
		return GitRefreshSync
	default:
		return GitRefreshAdaptive
	}
}

func normalizeClickSwitch(s ClickSwitchStyle) ClickSwitchStyle {
	switch ClickSwitchStyle(strings.ToLower(strings.TrimSpace(string(s)))) {
	case ClickSwitchOSC8:
		return ClickSwitchOSC8
	case ClickSwitchPTY:
		return ClickSwitchPTY
	case ClickSwitchOff, "false", "disabled", "none":
		return ClickSwitchOff
	default:
		return ClickSwitchAuto
	}
}

// ResolveConfigPath returns the path to the persistent config.json file.
func ResolveConfigPath(getenv func(string) string) string {
	dir := ResolveConfigDir(getenv)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "config.json")
}

// LoadUserConfig reads and normalizes ~/.config/agy-statusline/config.json,
// falling back to any legacy theme file before returning zero defaults.
func LoadUserConfig(getenv func(string) string) UserConfig {
	cfg, hasCfg := readUserConfigFile(getenv)
	if !hasCfg {
		if legacy := readSavedThemePreference(getenv); legacy != "" {
			cfg.Theme = legacy
		}
	}
	return cfg
}

func readUserConfigFile(getenv func(string) string) (UserConfig, bool) {
	cfgPath := ResolveConfigPath(getenv)
	if cfgPath == "" {
		return UserConfig{}, false
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return UserConfig{}, false
	}
	var cfg UserConfig
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return UserConfig{}, true
		}
	}
	return cfg.Normalize(), true
}

// SaveUserConfig writes normalized config.json atomically and cleans up any legacy theme file.
func SaveUserConfig(cfg UserConfig, getenv func(string) string) (string, error) {
	cfgPath := ResolveConfigPath(getenv)
	if cfgPath == "" {
		return "", errors.New("cannot resolve config directory")
	}
	norm := cfg.Normalize()
	data, err := json.MarshalIndent(norm, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	if err := writeBytesAtomic(filepath.Dir(cfgPath), cfgPath, data, false); err != nil {
		return "", err
	}
	if legacy := ResolveThemeConfigPath(getenv); legacy != "" {
		_ = os.Remove(legacy) // best-effort cleanup of superseded legacy theme file
	}
	return cfgPath, nil
}

// ResetUserConfig removes config.json and any legacy theme override file.
func ResetUserConfig(getenv func(string) string) (string, bool, error) {
	cfgPath := ResolveConfigPath(getenv)
	legacyPath := ResolveThemeConfigPath(getenv)
	removed := false
	for _, p := range []string{cfgPath, legacyPath} {
		if p == "" {
			continue
		}
		if err := os.Remove(p); err == nil {
			removed = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return cfgPath, removed, err
		}
	}
	return cfgPath, removed, nil
}

func envBoolOverride(getenv func(string) string, key string, fallback bool) bool {
	if getenv == nil {
		return fallback
	}
	v := strings.ToLower(strings.TrimSpace(getenv(key)))
	if v == "" {
		return fallback
	}
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}
