package hudstudio

import (
	"io"
	"strings"
	"time"

	"github.com/aklkbqx/agy-swap/v3/internal/hud"
)

// TabID identifies one of the 6 Studio workspace tabs.
type TabID int

const (
	TabThemes TabID = iota
	TabLayouts
	TabCompose
	TabStyle
	TabWidgets
	TabSetup
	tabCount
)

var tabTitles = [tabCount]string{
	"1 Themes",
	"2 Layouts",
	"3 Compose",
	"4 Style",
	"5 Widgets",
	"6 Setup",
}

var tabShortTitles = [tabCount]string{
	"Themes",
	"Layouts",
	"Compose",
	"Style",
	"Widgets",
	"Setup",
}

// StudioView selects one of the 3 built-in TUI Studio workspace layouts (cycled with 'v').
type StudioView uint8

const (
	ViewAtelier   StudioView = iota // Split-pane luxury console (Master + Live Inspector)
	ViewWorkbench                   // Left-rail IDE sidebar + Live Stage + Workspace
	ViewCards                       // Multi-column visual card gallery & blueprint tiles
	studioViewCount
)

// Label returns the human-readable title of the Studio view.
func (v StudioView) Label() string {
	switch v {
	case ViewWorkbench:
		return "Workbench"
	case ViewCards:
		return "Cards"
	default:
		return "Atelier"
	}
}

// PreviewSource controls whether the sticky HUD preview uses live workspace/agy-swap data or demo fixture data.
type PreviewSource int

const (
	PreviewLive PreviewSource = iota
	PreviewDemo
)

// SettingsStatus summarizes Antigravity CLI settings.json statusLine integration.
type SettingsStatus struct {
	Path             string
	Exists           bool
	Valid            bool
	Installed        bool
	StackWithDefault bool
	FailOpenGuard    bool
	ColorScheme      string
	Command          string
}

// DoctorReport holds read-only diagnostics displayed in the Setup & Doctor tab.
type DoctorReport struct {
	BinaryPath        string
	ConfigPath        string
	StateDir          string
	OrphanedTemps     int
	AgyCLIPath        string
	GitPath           string
	ThemeName         string
	ThemeSource       string
	ColorTerm         string
	Term              string
	AgySwapConfigured bool
	AgySwapAccounts   int
	AgySwapReady      int
	AgySwapStale      int
	AgySwapOldestAge  string
	AgySwapDir        string
}

// Options configures a Studio TUI session.
type Options struct {
	Version string
	BuildID string
	In      io.Reader
	Out     io.Writer
	InFD    uintptr
	OutFD   uintptr
	CWD     string
	Getenv  func(string) string
	Now     func() time.Time
	NoMouse bool

	InspectSettings       func() SettingsStatus
	InstallSettings       func(stackWithDefault bool) (SettingsStatus, error)
	Uninstall             func() (SettingsStatus, error)
	RunDoctor             func() DoctorReport
	InstallClickHandler   func() (string, error)
	UninstallClickHandler func() (string, error)
	ClickHandlerStatus    func() (bool, string)
}

type tabBounds struct {
	tab    TabID
	startX int // 1-based inclusive column
	endX   int // 1-based inclusive column
	startY int // 1-based inclusive row
	endY   int // 1-based inclusive row
}

type actionHit struct {
	action string
	x1, x2 int // 1-based inclusive columns
	y1, y2 int // 1-based inclusive rows
}

type itemHit struct {
	index  int
	x1, x2 int // 1-based inclusive columns
	y1, y2 int // 1-based inclusive rows
}

// Model holds the complete state of the interactive TUI Studio.
type Model struct {
	opts Options

	cols int
	rows int

	saved      hud.UserConfig
	draft      hud.UserConfig
	activeTab  TabID
	activeView StudioView
	cursors    [tabCount]int
	scrolls    [tabCount]int
	items      []tabItem
	tabHits    []tabBounds
	actionHits []actionHit
	itemHits   []itemHit

	// Theme search filter
	searching   bool
	themeFilter string

	// Session-only preview controls
	previewSource PreviewSource
	previewState  string // "idle", "thinking", "confirm"
	previewWidth  int    // 0 => fit terminal, else 142/96/52

	// Cached diagnostics & settings for Setup tab
	settings SettingsStatus
	doctor   DoctorReport

	// Overlays & status
	showHelp       bool
	confirmQuit    bool
	statusMsg      string
	statusIsErr    bool
	statusExpires  time.Time
	shouldQuit     bool
	needsFullClear bool
}

// NewModel creates an initialized Studio Model from persistent config and callbacks.
func NewModel(opts Options, cols, rows int) *Model {
	if opts.Getenv == nil {
		opts.Getenv = func(string) string { return "" }
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	if cols <= 0 {
		cols = 100
	}
	if rows <= 0 {
		rows = 30
	}

	saved := hud.LoadUserConfig(opts.Getenv).Normalize()
	m := &Model{
		opts:         opts,
		cols:         cols,
		rows:         rows,
		saved:        saved.Clone(),
		draft:        saved.Clone(),
		activeTab:    TabThemes,
		previewState: "idle",
	}
	m.refreshDiagnostics()
	m.rebuildItems()
	m.focusInitialItem()
	return m
}

func (m *Model) now() time.Time {
	return m.opts.Now()
}

func (m *Model) colorEnabled() bool {
	return m.opts.Getenv("NO_COLOR") == "" && !strings.EqualFold(m.opts.Getenv("TERM"), "dumb")
}

// IsDirty reports whether draft differs from the last saved configuration.
func (m *Model) IsDirty() bool {
	return !m.draft.Equal(m.saved)
}

// EffectivePreviewTheme returns the theme name used to style the UI and sticky preview.
func (m *Model) EffectivePreviewTheme() string {
	// While browsing Themes tab, preview the hovered theme immediately.
	if m.activeTab == TabThemes {
		cur := m.currentItem()
		if cur != nil && cur.kind == itemTheme {
			if cur.value == "" {
				return hud.ResolveAutoThemeName(m.opts.Getenv)
			}
			return cur.value
		}
	}
	if m.draft.Theme != "" {
		return m.draft.Theme
	}
	return hud.ResolveAutoThemeName(m.opts.Getenv)
}

// EffectivePreviewConfig returns the UserConfig currently shown in the sticky HUD preview.
func (m *Model) EffectivePreviewConfig() hud.UserConfig {
	cfg := m.draft.Clone()
	switch m.activeTab {
	case TabThemes:
		cur := m.currentItem()
		if cur != nil && cur.kind == itemTheme {
			cfg.Theme = cur.value
		}
	case TabLayouts:
		cur := m.currentItem()
		if cur != nil && cur.kind == itemLayout {
			target := hud.LayoutID(cur.value)
			cfg.Layout = target
			if target != hud.LayoutCustom {
				cfg.CustomRows = nil
				cfg.SegmentStyle = hud.SegInherit
				cfg.Alignment = hud.AlignInherit
				cfg.Density = hud.DensityInherit
				cfg.Divider = hud.DividerInherit
				cfg.MeterFormat = hud.MeterInherit
			}
		}
	}
	return cfg
}

func (m *Model) previewInnerRows() int {
	cfg := m.EffectivePreviewConfig()
	bp := hud.ResolveLayoutBlueprint(cfg)
	if bp.SingleLine {
		return 2
	}
	n := len(bp.Rows)
	if n < 2 {
		n = 2
	}
	switch bp.Divider {
	case hud.DividerHeader:
		n++
	case hud.DividerThin, hud.DividerDashed:
		n = n*2 - 1
	}
	if n > 4 {
		n = 4
	}
	if m.rows <= 14 && n > 2 {
		n = 2
	}
	return n
}

func (m *Model) refreshDiagnostics() {
	if m.opts.InspectSettings != nil {
		m.settings = m.opts.InspectSettings()
	}
	if m.opts.RunDoctor != nil {
		m.doctor = m.opts.RunDoctor()
	}
}

func (m *Model) setStatus(msg string, isErr bool) {
	m.statusMsg = msg
	m.statusIsErr = isErr
	m.statusExpires = m.now().Add(5 * time.Second)
}

func (m *Model) resize(cols, rows int) {
	if cols > 0 {
		m.cols = cols
	}
	if rows > 0 {
		m.rows = rows
	}
	m.ensureCursorVisible()
}

func (m *Model) switchTab(t TabID) {
	if t < 0 || t >= tabCount {
		return
	}
	m.searching = false
	m.confirmQuit = false
	m.activeTab = t
	if t == TabSetup {
		m.refreshDiagnostics()
	}
	m.rebuildItems()
	if t == TabLayouts {
		m.focusActiveLayout()
	}
	m.ensureSelectableCursor()
	m.ensureCursorVisible()
}

func (m *Model) focusActiveLayout() {
	active := string(m.draft.EffectiveLayoutID())
	for i, it := range m.items {
		if it.kind == itemLayout && it.value == active {
			m.cursors[TabLayouts] = i
			return
		}
	}
}

func (m *Model) focusInitialItem() {
	if m.activeTab == TabThemes {
		for i, it := range m.items {
			if it.kind == itemTheme && it.value == m.draft.Theme {
				m.cursors[TabThemes] = i
				break
			}
		}
	}
	m.ensureSelectableCursor()
	m.ensureCursorVisible()
}

func (m *Model) requestQuit() {
	if m.IsDirty() {
		m.confirmQuit = true
		return
	}
	m.shouldQuit = true
}

func (m *Model) saveConfig() bool {
	path, err := hud.SaveUserConfig(m.draft, m.opts.Getenv)
	if err != nil {
		m.setStatus("Save failed: "+err.Error(), true)
		return false
	}
	norm := m.draft.Normalize()
	m.saved = norm.Clone()
	m.draft = norm.Clone()
	m.refreshDiagnostics()
	m.setStatus("Saved config to "+path, false)
	return true
}

func (m *Model) resetDraft() {
	m.draft = hud.DefaultUserConfig()
	if m.activeTab == TabCompose || m.activeTab == TabLayouts {
		m.rebuildItems()
		m.ensureSelectableCursor()
		m.ensureCursorVisible()
	}
	m.setStatus("Reset draft to defaults (press s to save)", false)
}

func (m *Model) revertDraft() {
	m.draft = m.saved.Clone()
	if m.activeTab == TabCompose || m.activeTab == TabLayouts {
		m.rebuildItems()
		m.ensureSelectableCursor()
		m.ensureCursorVisible()
	}
	m.setStatus("Reverted unsaved changes", false)
}

func (m *Model) cycleView() {
	m.activeView = (m.activeView + 1) % studioViewCount
	m.ensureCursorVisible()
	m.setStatus("Studio view: "+m.activeView.Label()+" (press v to switch)", false)
}

func (m *Model) listViewportHeight() int {
	g := m.computeGeom()
	if g.bodyH <= 2 {
		return maxInt(1, g.bodyH)
	}
	// Master card consumes top + bottom rounded borders (2 rows).
	return maxInt(1, g.bodyH-2)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
