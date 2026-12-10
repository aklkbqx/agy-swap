package hud

// BuiltinLayouts returns the 8 curated HUD layout archetypes in display order.
func BuiltinLayouts() []LayoutInfo {
	out := make([]LayoutInfo, len(builtinLayoutsCatalog))
	for i, info := range builtinLayoutsCatalog {
		info.Blueprint.Rows = cloneRowSpecs(info.Blueprint.Rows)
		out[i] = info
	}
	return out
}

// BuiltinLayoutNames returns the canonical IDs of all 8 built-in layouts.
func BuiltinLayoutNames() []string {
	out := make([]string, len(builtinLayoutsCatalog))
	for i, l := range builtinLayoutsCatalog {
		out[i] = string(l.ID)
	}
	return out
}

var builtinLayoutsCatalog = []LayoutInfo{
	{
		ID:          LayoutCockpit,
		Label:       "Classic Cockpit",
		RowsLabel:   "2R",
		Badge:       "Split · 2R",
		Description: "Responsive 2-row HUD: Row 1 identity/quota/context ↔ workspace/git/cost, Row 2 Fleet Deck (default)",
		Blueprint: LayoutBlueprint{
			ID:           LayoutCockpit,
			Alignment:    AlignSplit,
			SegmentStyle: SegPlain,
			Density:      DensityBalanced,
			Divider:      DividerNone,
			MeterFormat:  MeterBarPct,
			Rows: []RowLayoutSpec{
				{
					Left:  []WidgetID{WidgetIdentity, WidgetQuota, WidgetContext},
					Right: []WidgetID{WidgetTitle, WidgetWorkspace, WidgetGit, WidgetActivity, WidgetCost, WidgetTime},
				},
				{
					Left:  []WidgetID{WidgetFleet},
					Right: []WidgetID{WidgetFleetSummary},
				},
			},
		},
	},
	{
		ID:          LayoutPowerline,
		Label:       "Powerline Ribbon",
		RowsLabel:   "2R",
		Badge:       "Ribbon · 2R",
		Description: "Connected shaded ribbon segments with angled arrows (/; auto-safe in ANSI-16/NO_COLOR)",
		Blueprint: LayoutBlueprint{
			ID:           LayoutPowerline,
			Alignment:    AlignSplit,
			SegmentStyle: SegPowerline,
			Density:      DensityBalanced,
			Divider:      DividerNone,
			MeterFormat:  MeterBarPct,
			Rows: []RowLayoutSpec{
				{
					Left:  []WidgetID{WidgetIdentity, WidgetQuota, WidgetContext},
					Right: []WidgetID{WidgetWorkspace, WidgetGit, WidgetActivity, WidgetCost, WidgetTime},
				},
				{
					Left:  []WidgetID{WidgetFleet},
					Right: []WidgetID{WidgetFleetSummary},
				},
			},
		},
	},
	{
		ID:          LayoutPills,
		Label:       "Floating Capsules",
		RowsLabel:   "2R",
		Badge:       "Pills · 2R",
		Description: "Every telemetry group framed in its own shaded capsule pill for clean visual separation",
		Blueprint: LayoutBlueprint{
			ID:           LayoutPills,
			Alignment:    AlignSplit,
			SegmentStyle: SegPills,
			Density:      DensityBalanced,
			Divider:      DividerNone,
			MeterFormat:  MeterBarPct,
			Rows: []RowLayoutSpec{
				{
					Left:  []WidgetID{WidgetIdentity, WidgetQuota, WidgetContext},
					Right: []WidgetID{WidgetWorkspace, WidgetGit, WidgetActivity, WidgetCost, WidgetTime},
				},
				{
					Left:  []WidgetID{WidgetFleet},
					Right: []WidgetID{WidgetFleetSummary},
				},
			},
		},
	},
	{
		ID:          LayoutStacked,
		Label:       "Dev Header + Telemetry",
		RowsLabel:   "3R",
		Badge:       "Stacked · 2-3R",
		Description: "Row 1 identity/workspace/git/cost, Row 2 wide Quota + Context bars, Row 3 Fleet Deck — ideal for split panes",
		Blueprint: LayoutBlueprint{
			ID:           LayoutStacked,
			Alignment:    AlignSplit,
			SegmentStyle: SegPlain,
			Density:      DensityBalanced,
			Divider:      DividerNone,
			MeterFormat:  MeterBarPct,
			Rows: []RowLayoutSpec{
				{
					Left:  []WidgetID{WidgetIdentity, WidgetWorkspace, WidgetGit},
					Right: []WidgetID{WidgetTitle, WidgetActivity, WidgetCost, WidgetTime},
				},
				{
					Left:  []WidgetID{WidgetQuota},
					Right: []WidgetID{WidgetContext, WidgetSwapBadge},
				},
				{
					Left:  []WidgetID{WidgetFleet},
					Right: []WidgetID{WidgetFleetSummary},
				},
			},
		},
	},
	{
		ID:          LayoutCentered,
		Label:       "3-Column Balanced",
		RowsLabel:   "2R",
		Badge:       "3-Col · 2R",
		Description: "Left identity/workspace/git · Center Quota & Context meters · Right activity/cost/time",
		Blueprint: LayoutBlueprint{
			ID:           LayoutCentered,
			Alignment:    AlignThreeZone,
			SegmentStyle: SegPlain,
			Density:      DensityBalanced,
			Divider:      DividerNone,
			MeterFormat:  MeterBarPct,
			Rows: []RowLayoutSpec{
				{
					Left:   []WidgetID{WidgetIdentity, WidgetWorkspace, WidgetGit},
					Center: []WidgetID{WidgetQuota, WidgetContext},
					Right:  []WidgetID{WidgetActivity, WidgetCost, WidgetTime},
				},
				{
					Left:  []WidgetID{WidgetFleet},
					Right: []WidgetID{WidgetFleetSummary},
				},
			},
		},
	},
	{
		ID:          LayoutDashboard,
		Label:       "Framed Dashboard",
		RowsLabel:   "3R",
		Badge:       "Framed · 3R",
		Description: "Hairline header frame separating workspace/git header, pill telemetry deck, and Fleet strip",
		Blueprint: LayoutBlueprint{
			ID:           LayoutDashboard,
			Alignment:    AlignSplit,
			SegmentStyle: SegPills,
			Density:      DensityAiry,
			Divider:      DividerHeader,
			MeterFormat:  MeterBarPct,
			Rows: []RowLayoutSpec{
				{
					Left:  []WidgetID{WidgetIdentity, WidgetWorkspace, WidgetGit},
					Right: []WidgetID{WidgetTitle, WidgetActivity, WidgetCost, WidgetTime},
				},
				{
					Left:  []WidgetID{WidgetQuota},
					Right: []WidgetID{WidgetContext},
				},
				{
					Left:  []WidgetID{WidgetFleet},
					Right: []WidgetID{WidgetFleetSummary},
				},
			},
		},
	},
	{
		ID:          LayoutTicker,
		Label:       "Left-Flow Stream",
		RowsLabel:   "2R",
		Badge:       "Left · 2R",
		Description: "Continuous left-packed telemetry stream with zero empty center gap — great on ultrawide monitors",
		Blueprint: LayoutBlueprint{
			ID:           LayoutTicker,
			Alignment:    AlignLeft,
			SegmentStyle: SegPlain,
			Density:      DensityCompact,
			Divider:      DividerNone,
			MeterFormat:  MeterBarPct,
			Rows: []RowLayoutSpec{
				{
					Left: []WidgetID{WidgetIdentity, WidgetQuota, WidgetContext, WidgetWorkspace, WidgetGit, WidgetActivity, WidgetCost, WidgetTime},
				},
				{
					Left: []WidgetID{WidgetFleet, WidgetFleetSummary},
				},
			},
		},
	},
	{
		ID:          LayoutZen,
		Label:       "Zen Focus",
		RowsLabel:   "1R",
		Badge:       "Minimal · 1R",
		Description: "Ultra-clean single-line focus bar: minimal identity, pie/pct quota & context, branch, inline swap",
		Blueprint: LayoutBlueprint{
			ID:           LayoutZen,
			Alignment:    AlignSplit,
			SegmentStyle: SegPlain,
			Density:      DensityCompact,
			Divider:      DividerNone,
			MeterFormat:  MeterPie,
			SingleLine:   true,
			Rows: []RowLayoutSpec{
				{
					Left:  []WidgetID{WidgetIdentity, WidgetQuota, WidgetContext, WidgetSwapBadge},
					Right: []WidgetID{WidgetWorkspace, WidgetGit},
				},
			},
		},
	},
}
