package hud

import (
	"strconv"
	"strings"
	"sync"
)

type compiledTheme struct {
	fg     map[rgb]string
	fgBold map[rgb]string
	bgOnly map[rgb]string
}

var (
	compiledMu       sync.RWMutex
	compiledBuiltins = make(map[string]*compiledTheme, 4)
)

func lookupPalette(name string) (ThemePalette, bool) {
	if p, ok := builtinPalettes[name]; ok {
		return p, true
	}
	p, ok := extraPalettes[name]
	return p, ok
}

func getCompiledTheme(key string, pal ThemePalette) *compiledTheme {
	compiledMu.RLock()
	ct, ok := compiledBuiltins[key]
	compiledMu.RUnlock()
	if ok {
		return ct
	}
	compiledMu.Lock()
	defer compiledMu.Unlock()
	if existing, exists := compiledBuiltins[key]; exists {
		return existing
	}
	ct = compilePalette(pal)
	compiledBuiltins[key] = ct
	return ct
}

func compilePalette(pal ThemePalette) *compiledTheme {
	ct := &compiledTheme{
		fg:     make(map[rgb]string, 20),
		fgBold: make(map[rgb]string, 20),
		bgOnly: make(map[rgb]string, 5),
	}
	fgs := []rgb{
		pal.Text, pal.Muted, pal.Dim, pal.Track,
		pal.Orange, pal.Cyan, pal.Blue, pal.Green, pal.Amber, pal.Red, pal.Purple,
		pal.TipBlue, pal.TipGreen, pal.TipAmber, pal.TipRed,
	}
	bgs := []rgb{
		pal.BgActivePill, pal.BgWorkPill, pal.BgAlertPill, pal.BgSwapPill, pal.BgChipPill,
	}
	for _, c := range fgs {
		if pal.ANSI16 {
			ct.fg[c] = formatANSI16Style(c, false, false)
			ct.fgBold[c] = formatANSI16Style(c, true, false)
		} else {
			ct.fg[c] = formatTrueColorStyle(c, nil, false, false)
			ct.fgBold[c] = formatTrueColorStyle(c, nil, true, false)
		}
	}
	if !pal.ANSI16 {
		for _, bg := range bgs {
			if _, ok := ct.fg[bg]; !ok {
				ct.fg[bg] = formatTrueColorStyle(bg, nil, false, false)
				ct.fgBold[bg] = formatTrueColorStyle(bg, nil, true, false)
			}
			ct.bgOnly[bg] = formatTrueColorBg(bg)
		}
	}
	return ct
}

// BuiltinThemeNames returns the supported theme identifiers in display order.
func BuiltinThemeNames() []string {
	out := make([]string, len(builtinThemeOrder))
	copy(out, builtinThemeOrder)
	return out
}

// BuiltinThemes returns metadata for all built-in themes in display order.
func BuiltinThemes() []ThemeInfo {
	out := make([]ThemeInfo, 0, len(builtinThemeOrder))
	for _, name := range builtinThemeOrder {
		if p, ok := lookupPalette(name); ok {
			out = append(out, ThemeInfo{
				Name:        p.Name,
				Category:    p.Category,
				Description: p.Description,
			})
		}
	}
	return out
}

// IsValidThemeName resolves an explicit theme identifier or known alias.
func IsValidThemeName(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", false
	}
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	s = strings.ReplaceAll(s, "é", "e")
	if canonical, ok := themeAliases[s]; ok {
		return canonical, true
	}
	if _, ok := lookupPalette(s); ok {
		return s, true
	}
	return "", false
}

// NormalizeThemeName maps user/settings colorScheme labels to a canonical theme key.
func NormalizeThemeName(raw string) string {
	if canonical, ok := IsValidThemeName(raw); ok {
		return canonical
	}
	return "tokyo-night"
}

type theme struct {
	enabled bool
	noBlink bool
	gauge   GaugeStyle
	pill    PillStyle
	p       ThemePalette
	c       *compiledTheme
}

func newTheme(name string, enabled, noBlink bool) theme {
	return newThemeWithStyle(name, enabled, noBlink, GaugeLaser, PillSolid)
}

func newThemeWithStyle(name string, enabled, noBlink bool, gauge GaugeStyle, pill PillStyle) theme {
	key := NormalizeThemeName(name)
	pal, ok := lookupPalette(key)
	if !ok {
		key = "tokyo-night"
		pal, _ = lookupPalette(key)
	}
	var ct *compiledTheme
	if enabled {
		ct = getCompiledTheme(key, pal)
	}
	return theme{
		enabled: enabled,
		noBlink: noBlink,
		gauge:   normalizeGaugeStyle(gauge),
		pill:    normalizePillStyle(pill),
		p:       pal,
		c:       ct,
	}
}

func formatTrueColorStyle(fg rgb, bg *rgb, bold, blink bool) string {
	var buf [48]byte
	b := append(buf[:0], "\x1b["...)
	if bold {
		b = append(b, "1;"...)
	}
	if blink {
		b = append(b, "5;"...)
	}
	b = append(b, "38;2;"...)
	b = strconv.AppendInt(b, int64(fg.r), 10)
	b = append(b, ';')
	b = strconv.AppendInt(b, int64(fg.g), 10)
	b = append(b, ';')
	b = strconv.AppendInt(b, int64(fg.b), 10)
	if bg != nil {
		b = append(b, ";48;2;"...)
		b = strconv.AppendInt(b, int64(bg.r), 10)
		b = append(b, ';')
		b = strconv.AppendInt(b, int64(bg.g), 10)
		b = append(b, ';')
		b = strconv.AppendInt(b, int64(bg.b), 10)
	}
	b = append(b, 'm')
	return string(b)
}

func formatTrueColorBg(bg rgb) string {
	var buf [24]byte
	b := append(buf[:0], "\x1b[48;2;"...)
	b = strconv.AppendInt(b, int64(bg.r), 10)
	b = append(b, ';')
	b = strconv.AppendInt(b, int64(bg.g), 10)
	b = append(b, ';')
	b = strconv.AppendInt(b, int64(bg.b), 10)
	b = append(b, 'm')
	return string(b)
}

func formatANSI16Style(fg rgb, bold, blink bool) string {
	var buf [24]byte
	b := append(buf[:0], "\x1b["...)
	if bold {
		b = append(b, "1;"...)
	}
	if blink {
		b = append(b, "5;"...)
	}
	b = strconv.AppendInt(b, int64(fg.r), 10)
	b = append(b, 'm')
	return string(b)
}

func (t theme) style(fg rgb, bg *rgb, bold, blink bool) string {
	if !t.enabled {
		return ""
	}
	effBlink := blink && !t.noBlink
	if t.p.ANSI16 {
		if !effBlink {
			if bold {
				return t.fgBold(fg)
			}
			return t.fg(fg)
		}
		return formatANSI16Style(fg, bold, effBlink)
	}
	if bg == nil && !effBlink {
		if bold {
			return t.fgBold(fg)
		}
		return t.fg(fg)
	}
	return formatTrueColorStyle(fg, bg, bold, effBlink)
}

func (t theme) bgOnly(bg rgb) string {
	if !t.enabled || t.p.ANSI16 {
		return ""
	}
	if t.c != nil {
		if s, ok := t.c.bgOnly[bg]; ok {
			return s
		}
	}
	return formatTrueColorBg(bg)
}

func (t theme) reset() string {
	if !t.enabled {
		return ""
	}
	return "\x1b[0m"
}

func (t theme) fg(c rgb) string {
	if !t.enabled {
		return ""
	}
	if t.c != nil {
		if s, ok := t.c.fg[c]; ok {
			return s
		}
	}
	if t.p.ANSI16 {
		return formatANSI16Style(c, false, false)
	}
	return formatTrueColorStyle(c, nil, false, false)
}

func (t theme) fgBold(c rgb) string {
	if !t.enabled {
		return ""
	}
	if t.c != nil {
		if s, ok := t.c.fgBold[c]; ok {
			return s
		}
	}
	if t.p.ANSI16 {
		return formatANSI16Style(c, true, false)
	}
	return formatTrueColorStyle(c, nil, true, false)
}

type span struct {
	text  string
	style string
	raw   string
}

type group []span

const (
	barFull16      = "━━━━━━━━━━━━━━━━"
	barEmpty16     = "────────────────"
	blockFull16    = "████████████████"
	blockEmpty16   = "░░░░░░░░░░░░░░░░"
	dotsFull16     = "●●●●●●●●●●●●●●●●"
	dotsEmpty16    = "○○○○○○○○○○○○○○○○"
	brailleFull16  = "⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿⣿"
	brailleEmpty16 = "⣀⣀⣀⣀⣀⣀⣀⣀⣀⣀⣀⣀⣀⣀⣀⣀"
	slimFull16     = "▰▰▰▰▰▰▰▰▰▰▰▰▰▰▰▰"
	slimEmpty16    = "▱▱▱▱▱▱▱▱▱▱▱▱▱▱▱▱"
	asciiFull16    = "################"
	asciiEmpty16   = "----------------"
)

type gaugeGlyphSet struct {
	full16     string
	empty16    string
	full1      string
	half1      string
	empty1     string
	glyphBytes int
}

func gaugeGlyphsFor(style GaugeStyle) gaugeGlyphSet {
	switch style {
	case GaugeBlock:
		return gaugeGlyphSet{blockFull16, blockEmpty16, "█", "▌", "░", 3}
	case GaugeDots:
		return gaugeGlyphSet{dotsFull16, dotsEmpty16, "●", "◐", "○", 3}
	case GaugeBraille:
		return gaugeGlyphSet{brailleFull16, brailleEmpty16, "⣿", "⣶", "⣀", 3}
	case GaugeSlim:
		return gaugeGlyphSet{slimFull16, slimEmpty16, "▰", "▪", "▱", 3}
	case GaugeASCII:
		return gaugeGlyphSet{asciiFull16, asciiEmpty16, "#", "=", "-", 1}
	default:
		return gaugeGlyphSet{barFull16, barEmpty16, "━", "╸", "─", 3}
	}
}

func repeatGlyph(seq16, single string, glyphBytes, n int) string {
	if n <= 0 {
		return ""
	}
	if n <= 16 {
		return seq16[:n*glyphBytes]
	}
	return strings.Repeat(single, n)
}

func renderLaserBar(pct float64, cells int, fillColor rgb, working bool, th theme) group {
	return renderLaserBarOnBg(pct, cells, fillColor, nil, working, th)
}

func renderLaserBarOnBg(pct float64, cells int, fillColor rgb, bg *rgb, working bool, th theme) group {
	if cells <= 0 {
		return nil
	}
	halfSteps := int(clamp(pct, 0, 100)/100.0*float64(cells*2) + 0.5)
	if pct > 0 && halfSteps == 0 {
		halfSteps = 1
	}
	if halfSteps > cells*2 {
		halfSteps = cells * 2
	}
	fullCells := halfSteps / 2
	hasHalf := (halfSteps % 2) == 1
	emptyCells := cells - fullCells
	if hasHalf {
		emptyCells--
	}
	if emptyCells < 0 {
		emptyCells = 0
	}

	gs := gaugeGlyphsFor(th.gauge)
	tipColor := th.brightenTip(fillColor)
	litTip := working

	g := make(group, 0, 4)
	if fullCells > 0 {
		if litTip {
			if fullCells > 1 {
				g = append(g, span{
					text:  repeatGlyph(gs.full16, gs.full1, gs.glyphBytes, fullCells-1),
					style: th.style(fillColor, bg, false, false),
				})
			}
			if !hasHalf {
				g = append(g, span{text: gs.full1, style: th.style(tipColor, bg, true, false)})
			} else {
				g = append(g, span{text: gs.full1, style: th.style(fillColor, bg, false, false)})
			}
		} else {
			g = append(g, span{
				text:  repeatGlyph(gs.full16, gs.full1, gs.glyphBytes, fullCells),
				style: th.style(fillColor, bg, false, false),
			})
		}
	}
	if hasHalf {
		c := fillColor
		if litTip {
			c = tipColor
		}
		g = append(g, span{text: gs.half1, style: th.style(c, bg, litTip, false)})
	}
	if emptyCells > 0 {
		g = append(g, span{
			text:  repeatGlyph(gs.empty16, gs.empty1, gs.glyphBytes, emptyCells),
			style: th.style(th.p.Track, bg, false, false),
		})
	}
	return g
}

func (t theme) brightenTip(c rgb) rgb {
	switch c {
	case t.p.Blue:
		return t.p.TipBlue
	case t.p.Green:
		return t.p.TipGreen
	case t.p.Amber:
		return t.p.TipAmber
	case t.p.Red:
		return t.p.TipRed
	default:
		return t.p.Text
	}
}

// SamplePreview renders a short sample pill + laser gauges for the named theme.
func SamplePreview(name string, colorEnabled bool) string {
	return SamplePreviewStyled(name, GaugeLaser, PillSolid, colorEnabled)
}

// SamplePreviewWithDesc renders a sample pill + laser gauges followed by the theme description.
func SamplePreviewWithDesc(name string, colorEnabled bool) string {
	th := newTheme(name, colorEnabled, true)
	base := SamplePreview(name, colorEnabled)
	if th.p.Description == "" {
		return base
	}
	var b strings.Builder
	b.WriteString(base)
	b.WriteString("  ")
	if th.enabled {
		b.WriteString(th.fg(th.p.Dim))
		b.WriteString(th.p.Description)
		b.WriteString(th.reset())
	} else {
		b.WriteString(th.p.Description)
	}
	return b.String()
}
