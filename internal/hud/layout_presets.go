package hud

import "strings"

// LayoutID identifies a built-in HUD layout archetype or user-composed custom layout.
type LayoutID string

const (
	LayoutCockpit   LayoutID = "cockpit"
	LayoutPowerline LayoutID = "powerline"
	LayoutPills     LayoutID = "pills"
	LayoutStacked   LayoutID = "stacked"
	LayoutCentered  LayoutID = "centered"
	LayoutDashboard LayoutID = "dashboard"
	LayoutTicker    LayoutID = "ticker"
	LayoutZen       LayoutID = "zen"
	LayoutCustom    LayoutID = "custom"
)

// SegmentStyle controls how telemetry widget groups are framed visually.
type SegmentStyle string

const (
	SegInherit       SegmentStyle = ""
	SegPlain         SegmentStyle = "plain"
	SegPills         SegmentStyle = "pills"
	SegPowerline     SegmentStyle = "powerline"
	SegPowerlineSafe SegmentStyle = "powerline-ascii"
	SegBrackets      SegmentStyle = "brackets"
)

// LayoutAlignment controls horizontal distribution of zones across each row.
type LayoutAlignment string

const (
	AlignInherit   LayoutAlignment = ""
	AlignSplit     LayoutAlignment = "split"
	AlignLeft      LayoutAlignment = "left"
	AlignThreeZone LayoutAlignment = "three-zone"
	AlignCenter    LayoutAlignment = "center"
)

// LayoutDensity controls inter-widget spacing and padding compactness.
type LayoutDensity string

const (
	DensityInherit  LayoutDensity = ""
	DensityCompact  LayoutDensity = "compact"
	DensityBalanced LayoutDensity = "balanced"
	DensityAiry     LayoutDensity = "airy"
)

// DividerStyle controls hairline rules rendered around or between HUD rows.
type DividerStyle string

const (
	DividerInherit DividerStyle = ""
	DividerNone    DividerStyle = "none"
	DividerThin    DividerStyle = "thin"
	DividerDashed  DividerStyle = "dashed"
	DividerHeader  DividerStyle = "header"
)

// MeterFormat controls how quota and context meters display bars and percentages.
type MeterFormat string

const (
	MeterInherit MeterFormat = ""
	MeterBarPct  MeterFormat = "bar-pct"
	MeterPctOnly MeterFormat = "pct-only"
	MeterBarOnly MeterFormat = "bar-only"
	MeterPie     MeterFormat = "pie"
)

// WidgetID identifies a placeable telemetry block for row/zone layout composition.
type WidgetID string

const (
	WidgetIdentity     WidgetID = "identity"
	WidgetQuota        WidgetID = "quota"
	WidgetContext      WidgetID = "context"
	WidgetWorkspace    WidgetID = "workspace"
	WidgetGit          WidgetID = "git"
	WidgetActivity     WidgetID = "activity"
	WidgetCost         WidgetID = "cost"
	WidgetTime         WidgetID = "time"
	WidgetTitle        WidgetID = "title"
	WidgetFleet        WidgetID = "fleet"
	WidgetFleetSummary WidgetID = "fleet_summary"
	WidgetSwapBadge    WidgetID = "swap_badge"
)

// RowLayoutSpec defines widget placement across Left, Center, and Right zones for one row.
type RowLayoutSpec struct {
	Left   []WidgetID `json:"left,omitempty"`
	Center []WidgetID `json:"center,omitempty"`
	Right  []WidgetID `json:"right,omitempty"`
}

// LayoutBlueprint defines resolved visual and structural defaults for a layout.
type LayoutBlueprint struct {
	ID           LayoutID
	Alignment    LayoutAlignment
	SegmentStyle SegmentStyle
	Density      LayoutDensity
	Divider      DividerStyle
	MeterFormat  MeterFormat
	SingleLine   bool
	Rows         []RowLayoutSpec
}

// LayoutInfo describes a selectable built-in layout archetype.
type LayoutInfo struct {
	ID          LayoutID
	Label       string
	RowsLabel   string
	Badge       string
	Description string
	Blueprint   LayoutBlueprint
}

// WidgetMeta describes a placeable widget for the TUI Layout Composer.
type WidgetMeta struct {
	ID          WidgetID
	Label       string
	Short       string
	Description string
}

// AllWidgets returns all placeable HUD widget blocks in display order.
func AllWidgets() []WidgetMeta {
	return []WidgetMeta{
		{WidgetIdentity, "Identity & State Pill", "Identity", "Active account alias, plan tier, and working/confirm status"},
		{WidgetQuota, "Quota Gauges (5h / 7d / 3P)", "Quota", "Primary 5h/7d and secondary model pool remaining gauges"},
		{WidgetContext, "Context Window (CTX)", "Context", "Context usage gauge, token counts, streaming delta, and cache hit"},
		{WidgetWorkspace, "Workspace Directory", "Workspace", "Active project / relative working directory (⌂)"},
		{WidgetGit, "Git Branch & Diff", "Git", "Git branch, worktree badge, staged/modified/ahead/behind counters (⎇)"},
		{WidgetActivity, "Activity Counters", "Activity", "Running subagents (◈), background tasks (◷), and artifacts (✦)"},
		{WidgetCost, "Session Cost ($)", "Cost", "Session USD spend"},
		{WidgetTime, "Session Elapsed Time", "Time", "Elapsed conversation duration (◴)"},
		{WidgetTitle, "Conversation Title", "Title", "Clipped conversation title (‹…›)"},
		{WidgetFleet, "Fleet Reserve Chips", "Fleet", "agy-swap non-active reserve account chips"},
		{WidgetFleetSummary, "Fleet Swap Summary", "FleetSum", "Right-aligned SWAP READY / FLEET N/M READY summary"},
		{WidgetSwapBadge, "Inline Swap Badge (⇄N)", "Swap", "Compact inline ready-reserve count when active quota is low"},
	}
}

// WidgetLabel returns the human-readable label for a WidgetID.
func WidgetLabel(id WidgetID) string {
	for _, w := range AllWidgets() {
		if w.ID == id {
			return w.Label
		}
	}
	return string(id)
}

// IsValidLayoutID checks whether raw matches a built-in layout ID or known alias.
func IsValidLayoutID(raw string) (LayoutID, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	switch s {
	case "cockpit", "classic", "default":
		return LayoutCockpit, true
	case "powerline", "ribbon":
		return LayoutPowerline, true
	case "pills", "capsule", "capsules", "chips":
		return LayoutPills, true
	case "stacked", "stack", "two-row":
		return LayoutStacked, true
	case "centered", "center", "balanced", "3-col", "three-col":
		return LayoutCentered, true
	case "dashboard", "framed", "card", "box":
		return LayoutDashboard, true
	case "ticker", "stream", "left", "left-flow", "ultrawide":
		return LayoutTicker, true
	case "zen", "minimal", "focus":
		return LayoutZen, true
	case "custom":
		return LayoutCustom, true
	default:
		return "", false
	}
}

// LookupLayoutBlueprint returns the blueprint for a built-in layout ID (falling back to cockpit).
func LookupLayoutBlueprint(id LayoutID) LayoutBlueprint {
	norm := normalizeLayoutID(id)
	for _, info := range BuiltinLayouts() {
		if info.ID == norm {
			bp := info.Blueprint
			bp.Rows = cloneRowSpecs(bp.Rows)
			return bp
		}
	}
	bp := BuiltinLayouts()[0].Blueprint
	bp.Rows = cloneRowSpecs(bp.Rows)
	return bp
}

// ResolveLayoutBlueprint resolves the active blueprint combining the selected layout preset,
// explicit UserConfig style overrides, and any CustomRows.
func ResolveLayoutBlueprint(cfg UserConfig) LayoutBlueprint {
	baseID := normalizeLayoutID(cfg.Layout)
	if baseID == LayoutCustom {
		baseID = LayoutCockpit
	}
	bp := LookupLayoutBlueprint(baseID)
	if cfg.Layout == LayoutCustom && len(cfg.CustomRows) > 0 {
		bp.ID = LayoutCustom
		bp.Rows = cloneRowSpecs(cfg.CustomRows)
	} else if len(cfg.CustomRows) > 0 {
		bp.Rows = cloneRowSpecs(cfg.CustomRows)
	}
	if cfg.SegmentStyle != SegInherit {
		bp.SegmentStyle = normalizeSegmentStyle(cfg.SegmentStyle)
	}
	if cfg.Alignment != AlignInherit {
		bp.Alignment = normalizeLayoutAlignment(cfg.Alignment)
	}
	if cfg.Density != DensityInherit {
		bp.Density = normalizeLayoutDensity(cfg.Density)
	}
	if cfg.Divider != DividerInherit {
		bp.Divider = normalizeDividerStyle(cfg.Divider)
	}
	if cfg.MeterFormat != MeterInherit {
		bp.MeterFormat = normalizeMeterFormat(cfg.MeterFormat)
	}
	if cfg.SingleLine {
		bp.SingleLine = true
	}
	return bp
}

// SegmentStyles returns selectable segment chrome options for UI pickers.
func SegmentStyles() []StyleOption {
	return []StyleOption{
		{ID: "", Label: "Auto (Layout)", Sample: "preset", Description: "Inherit segment framing from the active layout preset"},
		{ID: string(SegPlain), Label: "Plain", Sample: "A · B", Description: "Clean borderless segments separated by your chosen delimiter"},
		{ID: string(SegPills), Label: "Floating Pills", Sample: " A  B ", Description: "Shaded capsule badge around each telemetry group"},
		{ID: string(SegPowerline), Label: "Powerline", Sample: "AB", Description: "Connected Nerd Font ribbon arrows (auto-safe in ANSI-16/NO_COLOR)"},
		{ID: string(SegPowerlineSafe), Label: "Powerline Safe", Sample: "A▸B▸", Description: "Connected ribbon style using universal Unicode triangles (no Nerd Font needed)"},
		{ID: string(SegBrackets), Label: "Brackets", Sample: "[A] [B]", Description: "Subtle square-bracket framing around each telemetry group"},
	}
}

// LayoutAlignments returns selectable horizontal alignment options for UI pickers.
func LayoutAlignments() []StyleOption {
	return []StyleOption{
		{ID: "", Label: "Auto (Layout)", Sample: "preset", Description: "Inherit row alignment from the active layout preset"},
		{ID: string(AlignSplit), Label: "Edge Split", Sample: "L ─── R", Description: "Flush-left and flush-right across full terminal width"},
		{ID: string(AlignLeft), Label: "Left Flow", Sample: "L·C·R  ", Description: "Pack all widgets continuously from left to right (great for ultrawide)"},
		{ID: string(AlignThreeZone), Label: "3-Column", Sample: "L ─ C ─ R", Description: "Balance Left, Center, and Right zones evenly across the row"},
		{ID: string(AlignCenter), Label: "Centered", Sample: " ─ C ─ ", Description: "Center the combined strip horizontally in the terminal"},
	}
}

// LayoutDensities returns selectable spacing density options for UI pickers.
func LayoutDensities() []StyleOption {
	return []StyleOption{
		{ID: "", Label: "Auto (Layout)", Sample: "preset", Description: "Inherit spacing density from the active layout preset"},
		{ID: string(DensityCompact), Label: "Compact", Sample: "A B", Description: "Tighter gaps maximizing room for widgets on narrower panes"},
		{ID: string(DensityBalanced), Label: "Balanced", Sample: "A  B", Description: "Default balanced breathing room between telemetry groups"},
		{ID: string(DensityAiry), Label: "Airy", Sample: "A   B", Description: "Generous spacing for clean dashboard readability on wide monitors"},
	}
}

// DividerStyles returns selectable hairline rule options for UI pickers.
func DividerStyles() []StyleOption {
	return []StyleOption{
		{ID: "", Label: "Auto (Layout)", Sample: "preset", Description: "Inherit divider rules from the active layout preset"},
		{ID: string(DividerNone), Label: "None", Sample: "(off)", Description: "No horizontal divider lines between rows"},
		{ID: string(DividerThin), Label: "Thin Rule", Sample: "──────", Description: "Subtle box-drawing hairline between multi-row HUD sections"},
		{ID: string(DividerDashed), Label: "Dashed Rule", Sample: "┄┄┄┄┄┄", Description: "Light dashed separator line between HUD rows"},
		{ID: string(DividerHeader), Label: "Header Frame", Sample: "┌────┐", Description: "Framed top hairline above Row 1 for dashboard-card presence"},
	}
}

// MeterFormats returns selectable quota/context meter display formats.
func MeterFormats() []StyleOption {
	return []StyleOption{
		{ID: "", Label: "Auto (Layout)", Sample: "preset", Description: "Inherit meter format from the active layout preset"},
		{ID: string(MeterBarPct), Label: "Bar + %", Sample: "━━╸─ 70%", Description: "Full progress gauge paired with numeric percentage (default)"},
		{ID: string(MeterPctOnly), Label: "Percent Only", Sample: "70%", Description: "Ultra-compact colored numeric percentages with no progress bars"},
		{ID: string(MeterBarOnly), Label: "Bar Only", Sample: "━━━━╸─", Description: "Minimal visual progress bars without numeric percentage labels"},
		{ID: string(MeterPie), Label: "Pie + %", Sample: "◕ 70%", Description: "Compact 1-cell circular pie glyph paired with numeric percentage"},
	}
}

func normalizeLayoutID(id LayoutID) LayoutID {
	if canonical, ok := IsValidLayoutID(string(id)); ok {
		return canonical
	}
	return LayoutCockpit
}

func normalizeSegmentStyle(s SegmentStyle) SegmentStyle {
	switch SegmentStyle(strings.ToLower(strings.TrimSpace(string(s)))) {
	case SegPlain:
		return SegPlain
	case SegPills:
		return SegPills
	case SegPowerline:
		return SegPowerline
	case SegPowerlineSafe:
		return SegPowerlineSafe
	case SegBrackets:
		return SegBrackets
	default:
		return SegInherit
	}
}

func normalizeLayoutAlignment(a LayoutAlignment) LayoutAlignment {
	switch LayoutAlignment(strings.ToLower(strings.TrimSpace(string(a)))) {
	case AlignSplit:
		return AlignSplit
	case AlignLeft:
		return AlignLeft
	case AlignThreeZone:
		return AlignThreeZone
	case AlignCenter:
		return AlignCenter
	default:
		return AlignInherit
	}
}

func normalizeLayoutDensity(d LayoutDensity) LayoutDensity {
	switch LayoutDensity(strings.ToLower(strings.TrimSpace(string(d)))) {
	case DensityCompact:
		return DensityCompact
	case DensityBalanced:
		return DensityBalanced
	case DensityAiry:
		return DensityAiry
	default:
		return DensityInherit
	}
}

func normalizeDividerStyle(d DividerStyle) DividerStyle {
	switch DividerStyle(strings.ToLower(strings.TrimSpace(string(d)))) {
	case DividerNone:
		return DividerNone
	case DividerThin:
		return DividerThin
	case DividerDashed:
		return DividerDashed
	case DividerHeader:
		return DividerHeader
	default:
		return DividerInherit
	}
}

func normalizeMeterFormat(m MeterFormat) MeterFormat {
	switch MeterFormat(strings.ToLower(strings.TrimSpace(string(m)))) {
	case MeterBarPct:
		return MeterBarPct
	case MeterPctOnly:
		return MeterPctOnly
	case MeterBarOnly:
		return MeterBarOnly
	case MeterPie:
		return MeterPie
	default:
		return MeterInherit
	}
}

func isValidWidgetID(w WidgetID) bool {
	switch w {
	case WidgetIdentity, WidgetQuota, WidgetContext, WidgetWorkspace,
		WidgetGit, WidgetActivity, WidgetCost, WidgetTime, WidgetTitle,
		WidgetFleet, WidgetFleetSummary, WidgetSwapBadge:
		return true
	default:
		return false
	}
}

func normalizeRowSpecs(rows []RowLayoutSpec) []RowLayoutSpec {
	if len(rows) == 0 {
		return nil
	}
	if len(rows) > 3 {
		rows = rows[:3]
	}
	out := make([]RowLayoutSpec, 0, len(rows))
	for _, r := range rows {
		nr := RowLayoutSpec{
			Left:   normalizeWidgetSlice(r.Left),
			Center: normalizeWidgetSlice(r.Center),
			Right:  normalizeWidgetSlice(r.Right),
		}
		if len(nr.Left) > 0 || len(nr.Center) > 0 || len(nr.Right) > 0 {
			out = append(out, nr)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeWidgetSlice(ws []WidgetID) []WidgetID {
	if len(ws) == 0 {
		return nil
	}
	seen := make(map[WidgetID]bool, len(ws))
	out := make([]WidgetID, 0, len(ws))
	for _, w := range ws {
		nw := WidgetID(strings.ToLower(strings.TrimSpace(string(w))))
		if !isValidWidgetID(nw) || seen[nw] {
			continue
		}
		seen[nw] = true
		out = append(out, nw)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneRowSpecs(rows []RowLayoutSpec) []RowLayoutSpec {
	if len(rows) == 0 {
		return nil
	}
	out := make([]RowLayoutSpec, len(rows))
	for i, r := range rows {
		if len(r.Left) > 0 {
			out[i].Left = append([]WidgetID(nil), r.Left...)
		}
		if len(r.Center) > 0 {
			out[i].Center = append([]WidgetID(nil), r.Center...)
		}
		if len(r.Right) > 0 {
			out[i].Right = append([]WidgetID(nil), r.Right...)
		}
	}
	return out
}

func equalRowSpecs(a, b []RowLayoutSpec) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !equalWidgetSlice(a[i].Left, b[i].Left) ||
			!equalWidgetSlice(a[i].Center, b[i].Center) ||
			!equalWidgetSlice(a[i].Right, b[i].Right) {
			return false
		}
	}
	return true
}

func equalWidgetSlice(a, b []WidgetID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
