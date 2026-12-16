package colab

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	minRenderWidth     = 60
	maxRenderWidth     = 240
	defaultRenderWidth = 104
)

const (
	ansiReset   = "\x1b[0m"
	ansiDim     = "\x1b[2m"
	ansiBoldDim = "\x1b[1;2m"
	ansiRed     = "\x1b[31m"
	ansiGreen   = "\x1b[32m"
	ansiYellow  = "\x1b[33m"
	ansiMagenta = "\x1b[35m"
	ansiCyan    = "\x1b[36m"
	ansiBoldRed = "\x1b[1;31m"
	ansiBoldGrn = "\x1b[1;32m"
	ansiBoldYel = "\x1b[1;33m"
	ansiBoldMag = "\x1b[1;35m"
	ansiBoldCyn = "\x1b[1;36m"
)

var (
	unixHomePathRe = regexp.MustCompile("/(?:Users|home)/[^/\\s\"'`,;:()\\[\\]{}]+")
	winHomePathRe  = regexp.MustCompile(`(?i)[A-Z]:\\Users\\[^\\\s]+`)
)

type oledPalette struct {
	color         bool
	trueColor     bool
	fgPrimary     string
	fgPrimaryBold string
	fgSecondary   string
	fgMuted       string
	fgMutedBold   string
	fgSubtle      string
	fgTrack       string
	bgHeader      string
	emerald       string
	emeraldBold   string
	sky           string
	skyBold       string
	violet        string
	violetBold    string
	amber         string
	amberBold     string
	rose          string
	roseBold      string
}

func shouldUseTrueColor() bool {
	if os.Getenv("AGY_SWAP_ANSI_16") == "1" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return false
	}
	return true
}

func newOLEDPalette(color bool) oledPalette {
	if !color {
		return oledPalette{}
	}
	if !shouldUseTrueColor() {
		return oledPalette{
			color:         true,
			trueColor:     false,
			fgPrimary:     "\x1b[97m",
			fgPrimaryBold: "\x1b[1;97m",
			fgSecondary:   "\x1b[37m",
			fgMuted:       ansiDim,
			fgMutedBold:   ansiBoldDim,
			fgSubtle:      ansiDim,
			fgTrack:       ansiDim,
			bgHeader:      "\x1b[40m",
			emerald:       ansiGreen,
			emeraldBold:   ansiBoldGrn,
			sky:           ansiCyan,
			skyBold:       ansiBoldCyn,
			violet:        ansiMagenta,
			violetBold:    ansiBoldMag,
			amber:         ansiYellow,
			amberBold:     ansiBoldYel,
			rose:          ansiRed,
			roseBold:      ansiBoldRed,
		}
	}
	return oledPalette{
		color:         true,
		trueColor:     true,
		fgPrimary:     "\x1b[38;2;248;250;252m",
		fgPrimaryBold: "\x1b[1;38;2;248;250;252m",
		fgSecondary:   "\x1b[38;2;203;213;225m",
		fgMuted:       "\x1b[38;2;148;163;184m",
		fgMutedBold:   "\x1b[1;38;2;148;163;184m",
		fgSubtle:      "\x1b[38;2;71;85;105m",
		fgTrack:       "\x1b[38;2;51;65;85m",
		bgHeader:      "\x1b[48;2;30;41;59m",
		emerald:       "\x1b[38;2;34;197;94m",
		emeraldBold:   "\x1b[1;38;2;34;197;94m",
		sky:           "\x1b[38;2;56;189;248m",
		skyBold:       "\x1b[1;38;2;56;189;248m",
		violet:        "\x1b[38;2;167;139;250m",
		violetBold:    "\x1b[1;38;2;167;139;250m",
		amber:         "\x1b[38;2;245;158;11m",
		amberBold:     "\x1b[1;38;2;245;158;11m",
		rose:          "\x1b[38;2;244;63;94m",
		roseBold:      "\x1b[1;38;2;244;63;94m",
	}
}

func renderMicroPill(kind string, label string, pal oledPalette) string {
	if !pal.color {
		return label
	}
	if !pal.trueColor {
		switch kind {
		case "ultra":
			return "\x1b[35m" + label + ansiReset
		case "pro":
			return "\x1b[36m" + label + ansiReset
		case "free":
			return pal.fgMuted + label + ansiReset
		case "locked":
			return "\x1b[33m" + label + ansiReset
		case "foreign":
			return "\x1b[1;33m" + label + ansiReset
		case "ledger":
			return "\x1b[1;31m" + label + ansiReset
		default:
			return pal.fgMuted + label + ansiReset
		}
	}
	switch kind {
	case "ultra":
		return "\x1b[38;2;196;181;253;48;2;46;16;101m " + label + " " + ansiReset
	case "pro":
		return "\x1b[38;2;125;211;252;48;2;12;74;110m " + label + " " + ansiReset
	case "free":
		return pal.fgMuted + label + ansiReset
	case "locked":
		return "\x1b[38;2;252;211;77;48;2;69;26;3m " + label + " " + ansiReset
	case "foreign":
		return "\x1b[38;2;253;224;71;48;2;66;32;6m " + label + " " + ansiReset
	case "ledger":
		return "\x1b[38;2;253;164;175;48;2;76;5;25m " + label + " " + ansiReset
	default:
		return pal.fgMuted + label + ansiReset
	}
}

// RenderOptions configures terminal rendering for Colab fleet views.
type RenderOptions struct {
	Width   int
	Color   bool
	Verbose bool
}

func clampWidth(width int) int {
	if width <= 0 {
		return defaultRenderWidth
	}
	if width < minRenderWidth {
		return minRenderWidth
	}
	if width > maxRenderWidth {
		return maxRenderWidth
	}
	return width
}

type textToken struct {
	isANSI bool
	raw    string
	r      rune
	width  int
}

func tokenizeANSI(s string) []textToken {
	tokens := make([]textToken, 0, len(s))
	i := 0
	for i < len(s) {
		if s[i] == 0x1b {
			if i+1 < len(s) && s[i+1] == '[' {
				j := i + 2
				for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
					j++
				}
				if j < len(s) {
					j++
				}
				tokens = append(tokens, textToken{isANSI: true, raw: s[i:j]})
				i = j
				continue
			}
			if i+1 < len(s) && s[i+1] == ']' {
				j := i + 2
				for j < len(s) {
					if s[j] == 0x07 {
						j++
						break
					}
					if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
						j += 2
						break
					}
					j++
				}
				tokens = append(tokens, textToken{isANSI: true, raw: s[i:j]})
				i = j
				continue
			}
			if i+1 < len(s) {
				tokens = append(tokens, textToken{isANSI: true, raw: s[i : i+2]})
				i += 2
				continue
			}
			tokens = append(tokens, textToken{isANSI: true, raw: s[i : i+1]})
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		tokens = append(tokens, textToken{r: r, width: runeWidth(r)})
		i += size
	}
	return tokens
}

func runeWidth(r rune) int {
	if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
		return 0
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	if isWideRune(r) {
		return 2
	}
	return 1
}

func isWideRune(r rune) bool {
	if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hangul, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) {
		return true
	}
	switch {
	case r >= 0x1100 && r <= 0x115f:
		return true
	case r == 0x231a || r == 0x231b || r == 0x2329 || r == 0x232a || (r >= 0x23e9 && r <= 0x23ec) || r == 0x23f0 || r == 0x23f3:
		return true
	case r == 0x25fd || r == 0x25fe:
		return true
	case r >= 0x2e80 && r <= 0x303e:
		return true
	case r >= 0x3041 && r <= 0x33ff:
		return true
	case r >= 0x3400 && r <= 0x4dbf:
		return true
	case r >= 0x4e00 && r <= 0x9fff:
		return true
	case r >= 0xa000 && r <= 0xa4cf:
		return true
	case r >= 0xa960 && r <= 0xa97f:
		return true
	case r >= 0xac00 && r <= 0xd7a3:
		return true
	case r >= 0xf900 && r <= 0xfaff:
		return true
	case r >= 0xfe10 && r <= 0xfe19:
		return true
	case r >= 0xfe30 && r <= 0xfe6f:
		return true
	case r >= 0xff01 && r <= 0xff60:
		return true
	case r >= 0xffe0 && r <= 0xffe6:
		return true
	case r >= 0x1f300 && r <= 0x1faff:
		return true
	case r >= 0x20000 && r <= 0x3fffd:
		return true
	default:
		return false
	}
}

func stripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, tok := range tokenizeANSI(s) {
		if !tok.isANSI {
			b.WriteRune(tok.r)
		}
	}
	return b.String()
}

func displayWidth(s string) int {
	w := 0
	for _, tok := range tokenizeANSI(s) {
		if !tok.isANSI {
			w += tok.width
		}
	}
	return w
}

func truncateWidth(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	tokens := tokenizeANSI(s)
	total := 0
	for _, tok := range tokens {
		if !tok.isANSI {
			total += tok.width
		}
	}
	if total <= maxW {
		return s
	}

	target := maxW - 1
	var b strings.Builder
	cur := 0
	hasANSI := false
	for _, tok := range tokens {
		if tok.isANSI {
			hasANSI = true
			b.WriteString(tok.raw)
			continue
		}
		if cur+tok.width > target {
			break
		}
		b.WriteRune(tok.r)
		cur += tok.width
	}
	b.WriteRune('…')
	if hasANSI {
		b.WriteString(ansiReset)
	}
	return b.String()
}

func padRight(s string, targetW int) string {
	if targetW <= 0 {
		return ""
	}
	fitted := truncateWidth(s, targetW)
	dw := displayWidth(fitted)
	if dw >= targetW {
		return fitted
	}
	return fitted + strings.Repeat(" ", targetW-dw)
}

func padLeft(s string, targetW int) string {
	if targetW <= 0 {
		return ""
	}
	fitted := truncateWidth(s, targetW)
	dw := displayWidth(fitted)
	if dw >= targetW {
		return fitted
	}
	return strings.Repeat(" ", targetW-dw) + fitted
}

func paint(color bool, code string, text string) string {
	if !color || text == "" || code == "" {
		return text
	}
	return code + text + ansiReset
}

func maxInt(a int, b int) int {
	if a > b {
		return a
	}
	return b
}

func formatFloatComma(val float64, decimals int) string {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return "--"
	}
	neg := val < 0
	absVal := math.Abs(val)
	raw := strconv.FormatFloat(absVal, 'f', decimals, 64)
	intPart := raw
	fracPart := ""
	if dot := strings.IndexByte(raw, '.'); dot >= 0 {
		intPart = raw[:dot]
		fracPart = raw[dot:]
	}
	if neg && strings.Trim(intPart+fracPart, "0.") == "" {
		neg = false
	}
	if len(intPart) > 3 {
		var b strings.Builder
		rem := len(intPart) % 3
		if rem > 0 {
			b.WriteString(intPart[:rem])
			if len(intPart) > rem {
				b.WriteByte(',')
			}
		}
		for i := rem; i < len(intPart); i += 3 {
			if i > rem {
				b.WriteByte(',')
			}
			b.WriteString(intPart[i : i+3])
		}
		intPart = b.String()
	}
	if neg {
		return "-" + intPart + fracPart
	}
	return intPart + fracPart
}

func formatCompactFloat(val float64) string {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return "--"
	}
	s := strings.TrimSuffix(formatFloatComma(val, 1), ".0")
	if s == "-0" {
		return "0"
	}
	if val > 0 && s == "0" {
		return formatFloatComma(val, 2)
	}
	return s
}

func snapshotReferenceTime(snap Snapshot) time.Time {
	if ts, ok := ParseTimestampUTC(snap.GeneratedAtUTC, false); ok {
		return ts
	}
	return time.Now().UTC()
}

func formatCompactAge(now time.Time, ts time.Time) string {
	if ts.IsZero() {
		return "--"
	}
	d := now.Sub(ts)
	if d < 0 {
		d = 0
	}
	if d < 10*time.Second {
		return "now"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func compactTier(tier string) string {
	trimmed := strings.TrimSpace(tier)
	if trimmed == "" {
		return ""
	}
	switch strings.ToLower(trimmed) {
	case "google ai pro", "ai pro", "pro":
		return "Pro"
	case "google ai ultra", "ai ultra", "ultra":
		return "Ultra"
	case "free":
		return "Free"
	default:
		if strings.HasPrefix(strings.ToLower(trimmed), "google ") {
			return sanitizeDisplayText(strings.TrimSpace(trimmed[7:]))
		}
		return sanitizeDisplayText(trimmed)
	}
}

func shortGPUBadgeName(raw string) string {
	upper := strings.ToUpper(strings.TrimSpace(raw))
	switch {
	case strings.Contains(upper, "A100"):
		return "A100"
	case strings.Contains(upper, "RTX PRO 6000") || upper == "G4":
		return "G4"
	case strings.Contains(upper, "L4"):
		return "L4"
	case strings.Contains(upper, "T4"):
		return "T4"
	case strings.Contains(upper, "V100"):
		return "V100"
	case strings.Contains(upper, "H100"):
		return "H100"
	case upper == "":
		return "GPU"
	default:
		return sanitizeDisplayText(strings.TrimSpace(raw))
	}
}

func gpuBadgeLabel(g GPURental) string {
	badge := shortGPUBadgeName(g.GPUType)
	if g.IsForeign && !strings.HasSuffix(badge, "[?]") {
		badge += "[?]"
	}
	return badge
}

func sanitizeDisplayText(s string) string {
	cleaned := stripANSI(s)
	cleaned = strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return ' '
		}
		if r == '\u200e' || r == '\u200f' || r == '\u061c' || (r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069') {
			return -1
		}
		return r
	}, cleaned)
	cleaned = unixHomePathRe.ReplaceAllString(cleaned, "~")
	cleaned = winHomePathRe.ReplaceAllString(cleaned, "~")
	return strings.Join(strings.Fields(cleaned), " ")
}

func shortenEndpoint(ep string) string {
	trimmed := sanitizeDisplayText(ep)
	r := []rune(trimmed)
	if len(r) <= 20 {
		return trimmed
	}
	return string(r[:10]) + "…" + string(r[len(r)-6:])
}

func shouldDisplayGPU(g GPURental) bool {
	if g.IsActiveGPU() {
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(g.Source), "ledger_only") {
		return false
	}
	gpu := strings.ToUpper(strings.TrimSpace(g.GPUType))
	variant := strings.ToUpper(strings.TrimSpace(g.Variant))
	if (gpu == "" && variant == "") || gpu == "CPU" || gpu == "NONE" || gpu == "TPU" || variant == "CPU" || variant == "DEFAULT" || variant == "TPU" {
		return false
	}
	return true
}

func renderBulletBar(pct float64, known bool, cells int, isVRAM bool, pal oledPalette) string {
	if cells <= 0 {
		return ""
	}
	if !known {
		return paint(pal.color, pal.fgSubtle, strings.Repeat("·", cells))
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}

	var fillColor string
	if isVRAM {
		switch {
		case pct >= 90:
			fillColor = pal.rose
		case pct >= 70:
			fillColor = pal.amber
		default:
			fillColor = pal.sky
		}
	} else {
		switch {
		case pct >= 85:
			fillColor = pal.rose
		case pct >= 50:
			fillColor = pal.amber
		default:
			fillColor = pal.emerald
		}
	}

	totalSteps := cells * 2
	steps := int(math.Round((pct / 100.0) * float64(totalSteps)))
	if steps < 0 {
		steps = 0
	}
	if steps > totalSteps {
		steps = totalSteps
	}
	if pct > 0 && steps == 0 {
		steps = 1
	}

	full := steps / 2
	half := steps % 2
	empty := cells - full - half

	var b strings.Builder
	if full > 0 || half > 0 {
		filledStr := strings.Repeat("━", full)
		if half > 0 {
			filledStr += "╸"
		}
		b.WriteString(paint(pal.color, fillColor, filledStr))
	}
	if empty > 0 {
		trackChar := "━"
		if !pal.color {
			trackChar = "─"
		}
		b.WriteString(paint(pal.color, pal.fgTrack, strings.Repeat(trackChar, empty)))
	}
	return b.String()
}

func latestUsageObservedTime(snap Snapshot) (time.Time, bool) {
	var latest time.Time
	for _, s := range snap.Slots {
		if s.Usage.ObservedAtUTC == "" {
			continue
		}
		if ts, ok := ParseTimestampUTC(s.Usage.ObservedAtUTC, false); ok {
			if latest.IsZero() || ts.After(latest) {
				latest = ts
			}
		}
	}
	return latest, !latest.IsZero()
}

func hasCachedUsage(snap Snapshot) bool {
	for _, s := range snap.Slots {
		if s.Usage.Source == "cache" {
			return true
		}
	}
	return false
}

func gpuLoadTimestamp(g GPURental) (time.Time, bool) {
	if ts, ok := ParseTimestampUTC(g.Load.ObservedAtUTC, false); ok {
		return ts, true
	}
	if ts, ok := ParseTimestampUTC(g.Load.LastActivityAtUTC, false); ok {
		return ts, true
	}
	if ts, ok := ParseTimestampUTC(g.LastExecAt, true); ok {
		return ts, true
	}
	return time.Time{}, false
}

func inferNominalVRAMMiB(gpuType string, gpuModel string) float64 {
	combined := strings.ToUpper(strings.TrimSpace(gpuModel) + " " + strings.TrimSpace(gpuType))
	badge := shortGPUBadgeName(gpuType)
	switch {
	case strings.Contains(combined, "A100") && (strings.Contains(combined, "80GB") || strings.Contains(combined, "80G")):
		return 81920
	case strings.Contains(combined, "A100") || badge == "A100":
		return 40960
	case strings.Contains(combined, "H100") || badge == "H100":
		return 81920
	case strings.Contains(combined, "RTX PRO 6000") || badge == "G4":
		return 98304
	case strings.Contains(combined, "L4") || badge == "L4":
		return 23034
	case strings.Contains(combined, "T4") || badge == "T4":
		return 15360
	case strings.Contains(combined, "V100") || badge == "V100":
		return 16384
	default:
		return 0
	}
}

func effectiveVRAMTotalMiB(g GPURental) (float64, bool) {
	if g.Load.VRAMTotalMiB != nil && *g.Load.VRAMTotalMiB > 0 {
		return *g.Load.VRAMTotalMiB, true
	}
	if g.Load.VRAMUsedMiB != nil {
		if nom := inferNominalVRAMMiB(g.GPUType, g.Load.GPUModel); nom > 0 {
			return nom, true
		}
	}
	return 0, false
}

func formatVRAMCompact(g GPURental) string {
	if g.Load.VRAMUsedMiB != nil {
		if totalMiB, ok := effectiveVRAMTotalMiB(g); ok {
			usedGB := max(0.0, *g.Load.VRAMUsedMiB) / 1024.0
			totalGB := totalMiB / 1024.0
			totalStr := strings.TrimSuffix(fmt.Sprintf("%.1f", totalGB), ".0")
			return fmt.Sprintf("%.1f/%sG", usedGB, totalStr)
		}
		usedGB := max(0.0, *g.Load.VRAMUsedMiB) / 1024.0
		return fmt.Sprintf("%.1fG", usedGB)
	}
	return "--"
}

func formatTempPower(g GPURental) string {
	hasT := g.Load.TempC != nil
	hasP := g.Load.PowerW != nil
	switch {
	case hasT && hasP:
		return fmt.Sprintf("%.0f°/%.0fW", *g.Load.TempC, *g.Load.PowerW)
	case hasT:
		return fmt.Sprintf("%.0f°C", *g.Load.TempC)
	case hasP:
		return fmt.Sprintf("%.0fW", *g.Load.PowerW)
	default:
		return ""
	}
}

func gpuThermalColor(g GPURental, pal oledPalette) string {
	if g.Load.TempC != nil {
		switch {
		case *g.Load.TempC >= 85:
			return pal.rose
		case *g.Load.TempC >= 75:
			return pal.amber
		}
	}
	return pal.fgMuted
}

func gpuSessionLabel(g GPURental) string {
	if s := sanitizeDisplayText(g.SessionName); s != "" {
		return s
	}
	if ep := sanitizeDisplayText(g.EndpointID); ep != "" {
		return ep
	}
	return "-"
}

func gpuTrailingTags(g GPURental, pal oledPalette) string {
	switch {
	case strings.EqualFold(strings.TrimSpace(g.Source), "ledger_only"):
		return renderMicroPill("ledger", "ledger!", pal)
	case g.IsForeign:
		return renderMicroPill("foreign", "foreign", pal)
	case strings.EqualFold(strings.TrimSpace(g.SharingPolicy), "locked"):
		return renderMicroPill("locked", "locked", pal)
	default:
		return ""
	}
}

type bannerSeg struct {
	fg   string
	bold bool
	text string
}

func bannerSegsWidth(segs []bannerSeg) int {
	w := 0
	for _, seg := range segs {
		w += displayWidth(seg.text)
	}
	return w
}

func writeBannerSegs(b *strings.Builder, segs []bannerSeg, maxW int, pal oledPalette) int {
	if maxW <= 0 {
		return 0
	}
	totalW := bannerSegsWidth(segs)
	truncate := totalW > maxW
	budget := maxW
	if truncate {
		budget = maxW - 1
	}
	written := 0
	for _, seg := range segs {
		if seg.text == "" {
			continue
		}
		text := seg.text
		tw := displayWidth(text)
		if written+tw > budget {
			rem := budget - written
			if rem > 0 {
				var cut strings.Builder
				cur := 0
				for _, r := range text {
					rw := runeWidth(r)
					if cur+rw > rem {
						break
					}
					cut.WriteRune(r)
					cur += rw
				}
				text = cut.String()
				tw = cur
			} else {
				text = ""
				tw = 0
			}
		}
		if text != "" {
			if pal.color {
				if seg.bold {
					b.WriteString("\x1b[1m")
				}
				b.WriteString(seg.fg)
				b.WriteString(text)
				if seg.bold {
					b.WriteString("\x1b[22m")
				}
			} else {
				b.WriteString(text)
			}
			written += tw
		}
		if written >= budget && truncate {
			break
		}
	}
	if truncate {
		if pal.color {
			b.WriteString(pal.fgMuted)
		}
		b.WriteRune('…')
		written++
	}
	return written
}

func renderElevatedBanner(leftSegs []bannerSeg, fallbackLeftSegs []bannerSeg, rightSeg bannerSeg, width int, pal oledPalette) string {
	rightText := rightSeg.text
	if pal.color && pal.bgHeader != "" {
		rightText += " "
	}
	rightW := displayWidth(rightText)

	chosenLeft := leftSegs
	leftW := bannerSegsWidth(chosenLeft)
	if leftW+2+rightW > width && len(fallbackLeftSegs) > 0 {
		fbW := bannerSegsWidth(fallbackLeftSegs)
		if fbW < leftW {
			chosenLeft = fallbackLeftSegs
			leftW = fbW
		}
	}

	var b strings.Builder
	if pal.color && pal.bgHeader != "" {
		b.WriteString(pal.bgHeader)
	}

	includeRight := rightW > 0 && (leftW+2+rightW <= width || width-rightW-2 >= 14)
	if includeRight {
		maxLeft := width - rightW - 2
		writtenLeft := writeBannerSegs(&b, chosenLeft, maxLeft, pal)
		gap := width - writtenLeft - rightW
		if gap < 0 {
			gap = 0
		}
		b.WriteString(strings.Repeat(" ", gap))
		if pal.color {
			if rightSeg.bold {
				b.WriteString("\x1b[1m")
			}
			b.WriteString(rightSeg.fg)
			b.WriteString(rightText)
			if rightSeg.bold {
				b.WriteString("\x1b[22m")
			}
		} else {
			b.WriteString(rightText)
		}
	} else {
		writtenLeft := writeBannerSegs(&b, chosenLeft, width, pal)
		if pal.color && pal.bgHeader != "" && writtenLeft < width {
			b.WriteString(strings.Repeat(" ", width-writtenLeft))
		}
	}

	if pal.color {
		b.WriteString(ansiReset)
	}
	return b.String()
}

func renderFleetHeader(snap Snapshot, now time.Time, width int, pal oledPalette) string {
	sum := snap.Summary

	readyText := fmt.Sprintf("%d/%d ready", sum.ReadySlots, sum.TotalSlots)
	if sum.TotalSlots == 0 || (sum.PendingSlots == 0 && sum.ReadySlots == sum.TotalSlots) {
		readyText = fmt.Sprintf("%d ready", sum.ReadySlots)
	}

	gpusText := "0 GPUs"
	if sum.TotalRentedGPUs > 0 {
		if len(sum.GPUCounts) > 0 {
			keys := make([]string, 0, len(sum.GPUCounts))
			for k := range sum.GPUCounts {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, fmt.Sprintf("%d×%s", sum.GPUCounts[k], shortGPUBadgeName(k)))
			}
			gpusText = fmt.Sprintf("%d GPUs (%s)", sum.TotalRentedGPUs, strings.Join(parts, ", "))
		} else {
			gpusText = fmt.Sprintf("%d GPUs", sum.TotalRentedGPUs)
		}
	}

	baseSegs := []bannerSeg{
		{fg: pal.emerald, text: "▌"},
		{fg: pal.fgPrimary, bold: true, text: " COLAB FLEET"},
		{fg: pal.fgSecondary, text: "   " + readyText + " · " + gpusText},
	}
	if sum.TotalComputeUnits != nil {
		baseSegs = append(baseSegs,
			bannerSeg{fg: pal.fgSecondary, text: " · "},
			bannerSeg{fg: pal.sky, text: formatCompactFloat(*sum.TotalComputeUnits) + " CU"},
		)
	}

	fullSegs := make([]bannerSeg, len(baseSegs))
	copy(fullSegs, baseSegs)
	if sum.TotalComputeUnits != nil && sum.TotalUsageRatePerHr != nil && math.Abs(*sum.TotalUsageRatePerHr) > 0 {
		fullSegs = append(fullSegs, bannerSeg{
			fg:   pal.fgMuted,
			text: fmt.Sprintf(" (-%s/h)", formatCompactFloat(math.Abs(*sum.TotalUsageRatePerHr))),
		})
	}

	syncSrc := "local"
	syncTS := now
	switch {
	case snap.LiveProbed:
		syncSrc = "live"
	case hasCachedUsage(snap):
		syncSrc = "cache"
		if obsTS, ok := latestUsageObservedTime(snap); ok {
			syncTS = obsTS
		}
	}
	rightSeg := bannerSeg{
		fg:   pal.fgMuted,
		text: fmt.Sprintf("%s · %s", syncSrc, syncTS.Local().Format("15:04")),
	}

	return renderElevatedBanner(fullSegs, baseSegs, rightSeg, width, pal)
}

type fleetLayout struct {
	col1W      int
	vramColW   int
	sessColW   int
	cuColW     int
	burnColW   int
	barW       int
	col3W      int
	col4W      int
	gutter     int
	singleLine bool
}

func formatGPUInfoWidth(g GPURental, now time.Time, pal oledPalette) int {
	ts, _ := gpuLoadTimestamp(g)
	ageStr := formatCompactAge(now, ts)
	tempPwr := formatTempPower(g)
	tagStr := gpuTrailingTags(g, pal)

	w := 0
	if tempPwr != "" {
		w += displayWidth(tempPwr) + 3 // " · "
	}
	w += displayWidth(ageStr)
	if tagStr != "" {
		w += 1 + displayWidth(tagStr)
	}
	return w
}

func computeFleetLayout(snap Snapshot, now time.Time, width int, pal oledPalette) fleetLayout {
	layout := fleetLayout{
		col1W:    12,
		vramColW: 2,
		barW:     8,
		gutter:   2,
	}

	maxSlotLen := 7
	maxSess := 8
	maxInfoW := 4 // "INFO"
	for _, s := range snap.Slots {
		maxSlotLen = maxInt(maxSlotLen, displayWidth(sanitizeDisplayText(s.Slot)))
		if s.Usage.BalanceUnits != nil {
			cuStr := formatCompactFloat(*s.Usage.BalanceUnits) + " CU"
			layout.cuColW = maxInt(layout.cuColW, displayWidth(cuStr))
			if s.Usage.UsageRatePerHr != nil && math.Abs(*s.Usage.UsageRatePerHr) > 0 {
				burnStr := "-" + formatCompactFloat(math.Abs(*s.Usage.UsageRatePerHr)) + "/h"
				layout.burnColW = maxInt(layout.burnColW, displayWidth(burnStr))
			}
		}
		for _, g := range s.GPUs {
			if !shouldDisplayGPU(g) {
				continue
			}
			layout.vramColW = maxInt(layout.vramColW, displayWidth(formatVRAMCompact(g)))
			maxSess = maxInt(maxSess, displayWidth(gpuSessionLabel(g)))
			maxInfoW = maxInt(maxInfoW, formatGPUInfoWidth(g, now, pal))
		}
	}

	layout.col1W = maxInt(12, maxSlotLen+4)
	if layout.col1W > 20 {
		layout.col1W = 20
	}

	if width >= 88 {
		barW := 8
		switch {
		case width >= 156:
			barW = 18
		case width >= 124:
			barW = 14
		case width >= 100:
			barW = 10
		}
		gutter := 2
		switch {
		case width >= 130:
			gutter = 4
		case width >= 96:
			gutter = 3
		}
		minInfoW := maxInt(14, maxInfoW)
		col2Start := 2 + layout.col1W + 2
		col3W := barW + 5                   // <bar> <100%>
		col4W := barW + 1 + layout.vramColW // <bar> <vram>
		fixed := col2Start + gutter + col3W + gutter + col4W + 2 + minInfoW
		availSess := width - fixed
		if availSess >= 12 {
			layout.singleLine = true
			layout.barW = barW
			layout.col3W = col3W
			layout.col4W = col4W
			layout.gutter = gutter

			sessCap := 26
			switch {
			case width >= 152:
				sessCap = 48
			case width >= 120:
				sessCap = 36
			}
			sessW := maxInt(18, maxSess)
			if width >= 120 {
				targetW := min(availSess, sessCap)
				smoothW := min(targetW, 26+(width-116)/2)
				sessW = maxInt(sessW, smoothW)
			}
			if sessW > sessCap {
				sessW = sessCap
			}
			if sessW > availSess {
				sessW = availSess
			}
			layout.sessColW = sessW
			return layout
		}
	}

	layout.singleLine = false
	layout.barW = 8
	layout.sessColW = maxSess
	return layout
}

func renderColumnHeaderLines(layout fleetLayout, width int, pal oledPalette) []string {
	var headerLine string
	if layout.singleLine {
		col1Hdr := padRight("SLOT / GPU", layout.col1W)
		sessTitle := "SESSION / ACCOUNT"
		if layout.sessColW < displayWidth(sessTitle) {
			sessTitle = "SESSION"
		}
		col2Hdr := padRight(sessTitle, layout.sessColW)
		col3Hdr := padRight("COMPUTE", layout.col3W)
		col4Hdr := padRight("MEMORY", layout.col4W)
		gutter := strings.Repeat(" ", layout.gutter)
		leftHdr := "  " + col1Hdr + "  " + col2Hdr + gutter + col3Hdr + gutter + col4Hdr + "  "
		rem := width - displayWidth(leftHdr)
		rightHdr := "INFO"
		if rem > displayWidth("INFO") {
			rightHdr = padLeft("INFO", rem)
		}
		headerLine = truncateWidth(paint(pal.color, pal.fgMuted, leftHdr+rightHdr), width)
	} else {
		leftBase := "  " + padRight("SLOT / GPU", layout.col1W) + "  "
		sessTitle := "SESSION / ACCOUNT"
		rightTitle := "BALANCE / INFO"
		gap := width - displayWidth(leftBase) - displayWidth(sessTitle) - displayWidth(rightTitle)
		if gap < 2 {
			avail := width - displayWidth(leftBase) - displayWidth(rightTitle) - 2
			if avail >= 7 {
				sessTitle = truncateWidth(sessTitle, avail)
				gap = width - displayWidth(leftBase) - displayWidth(sessTitle) - displayWidth(rightTitle)
			} else {
				sessTitle = ""
				rightTitle = ""
				gap = 0
			}
		}
		var plainHdr string
		if rightTitle != "" {
			plainHdr = leftBase + sessTitle + strings.Repeat(" ", gap) + rightTitle
		} else {
			plainHdr = leftBase + "SESSION / ACCOUNT"
		}
		headerLine = truncateWidth(paint(pal.color, pal.fgMuted, plainHdr), width)
	}

	hairline := paint(pal.color, pal.fgTrack, strings.Repeat("─", width))
	return []string{headerLine, hairline}
}

func renderSlotHeaderLine(s SlotInfo, layout fleetLayout, width int, pal oledPalette) string {
	slotLabelW := layout.col1W - 3
	if slotLabelW < 6 {
		slotLabelW = 6
	}
	slotName := truncateWidth(sanitizeDisplayText(s.Slot), slotLabelW)
	slotPad := maxInt(0, slotLabelW-displayWidth(slotName))

	var dot string
	switch s.AuthStatus {
	case "ready":
		dot = paint(pal.color, pal.emerald, "●")
	case "pending_auth":
		dot = paint(pal.color, pal.amber, "◌")
	default:
		dot = paint(pal.color, pal.rose, "▲")
	}

	col1EndPad := maxInt(0, layout.col1W-slotLabelW-1)
	col1Part := paint(pal.color, pal.fgPrimaryBold, slotName) + strings.Repeat(" ", slotPad) + dot + strings.Repeat(" ", col1EndPad)

	email := sanitizeDisplayText(s.Email)
	if email == "" && s.Account != nil {
		email = sanitizeDisplayText(s.Account.Email)
	}
	var acctPart string
	if email != "" {
		if s.Account != nil && s.Account.Active {
			acctPart = paint(pal.color, pal.emerald, "★  ")
		}
		acctPart += paint(pal.color, pal.fgSecondary, email)
	} else {
		if s.AuthStatus == "pending_auth" {
			acctPart = paint(pal.color, pal.fgMuted, "pending auth")
		} else {
			acctPart = paint(pal.color, pal.fgMuted, "unidentified")
		}
	}

	tierPart := ""
	if s.Account != nil {
		switch compactTier(s.Account.Tier) {
		case "Ultra":
			tierPart = "  " + renderMicroPill("ultra", "Ultra", pal)
		case "Pro":
			tierPart = "  " + renderMicroPill("pro", "Pro", pal)
		case "Free":
			tierPart = "  " + renderMicroPill("free", "Free", pal)
		case "":
		default:
			tierPart = "  " + paint(pal.color, pal.fgMuted, compactTier(s.Account.Tier))
		}
	}

	leftNoTier := "  " + col1Part + "  " + acctPart
	left := leftNoTier + tierPart

	right := ""
	if s.Usage.BalanceUnits != nil {
		cuStr := formatCompactFloat(*s.Usage.BalanceUnits) + " CU"
		cuPad := maxInt(0, layout.cuColW-displayWidth(cuStr))
		right = strings.Repeat(" ", cuPad) + paint(pal.color, pal.sky, cuStr)
		if layout.burnColW > 0 {
			if s.Usage.UsageRatePerHr != nil && math.Abs(*s.Usage.UsageRatePerHr) > 0 {
				burnStr := "-" + formatCompactFloat(math.Abs(*s.Usage.UsageRatePerHr)) + "/h"
				bPad := maxInt(0, layout.burnColW-displayWidth(burnStr))
				right += "  " + strings.Repeat(" ", bPad) + paint(pal.color, pal.fgMuted, burnStr)
			} else {
				right += "  " + strings.Repeat(" ", layout.burnColW)
			}
		}
	}
	if right == "" {
		if displayWidth(left) > width && tierPart != "" && displayWidth(leftNoTier) <= width {
			return leftNoTier
		}
		return truncateWidth(left, width)
	}
	gap := width - displayWidth(left) - displayWidth(right)
	if gap >= 2 {
		return left + strings.Repeat(" ", gap) + right
	}
	if tierPart != "" {
		gapNoTier := width - displayWidth(leftNoTier) - displayWidth(right)
		if gapNoTier >= 2 {
			return leftNoTier + strings.Repeat(" ", gapNoTier) + right
		}
		left = leftNoTier
	}
	maxLeft := width - displayWidth(right) - 2
	if maxLeft >= 2+layout.col1W+2+8 {
		return padRight(left, maxLeft) + "  " + right
	}
	return truncateWidth(left+"  "+right, width)
}

func renderGPUVerboseLine(g GPURental, isLast bool, layout fleetLayout, width int, pal oledPalette) string {
	var segs []string
	if ep := shortenEndpoint(g.EndpointID); ep != "" {
		segs = append(segs, ep)
	}
	proj := sanitizeDisplayText(g.Project)
	if proj == "" && g.IsForeign {
		proj = "unregistered"
	}
	pol := sanitizeDisplayText(g.SharingPolicy)
	switch {
	case proj != "" && pol != "":
		segs = append(segs, proj+"/"+pol)
	case proj != "":
		segs = append(segs, proj)
	case pol != "":
		segs = append(segs, pol)
	}
	lastAct := sanitizeDisplayText(g.Load.LastActivity)
	if lastAct == "" {
		lastAct = sanitizeDisplayText(g.LastExecTarget)
	}
	note := sanitizeDisplayText(g.Purpose)
	if lastAct != "" {
		if note != "" {
			lastAct = truncateWidth(lastAct, 36)
		}
		segs = append(segs, lastAct)
	}
	if note != "" {
		segs = append(segs, note)
	}
	if len(segs) == 0 {
		return ""
	}
	var prefix string
	if !isLast {
		prefix = "  " + paint(pal.color, pal.fgSubtle, "│") + strings.Repeat(" ", layout.col1W-1)
	} else {
		prefix = strings.Repeat(" ", 2+layout.col1W)
	}
	return truncateWidth(prefix+paint(pal.color, pal.fgMuted, "↳ "+strings.Join(segs, " · ")), width)
}

func renderGPUInfoCell(g GPURental, now time.Time, pal oledPalette) string {
	ts, _ := gpuLoadTimestamp(g)
	ageStr := formatCompactAge(now, ts)
	tempPwr := formatTempPower(g)
	tagStr := gpuTrailingTags(g, pal)

	var b strings.Builder
	if tempPwr != "" {
		b.WriteString(paint(pal.color, gpuThermalColor(g, pal), tempPwr))
		b.WriteString(paint(pal.color, pal.fgSubtle, " · "))
	}
	b.WriteString(paint(pal.color, pal.fgMuted, ageStr))
	if tagStr != "" {
		b.WriteByte(' ')
		b.WriteString(tagStr)
	}
	return b.String()
}

func renderGPURowLines(g GPURental, isLast bool, now time.Time, layout fleetLayout, width int, pal oledPalette, verbose bool) []string {
	railGlyph := "├─ "
	if isLast {
		railGlyph = "└─ "
	}
	rail := "  " + paint(pal.color, pal.fgSubtle, railGlyph)

	badge := gpuBadgeLabel(g)
	modelColor := pal.fgMuted
	switch {
	case strings.EqualFold(strings.TrimSpace(g.Source), "ledger_only"):
		modelColor = pal.rose
	case g.IsForeign:
		modelColor = pal.amberBold
	default:
		switch strings.ToLower(strings.TrimSpace(g.Load.Status)) {
		case "busy":
			modelColor = pal.violetBold
		case "warm", "active":
			modelColor = pal.skyBold
		case "idle":
			modelColor = pal.sky
		}
	}
	maxBadgeW := layout.col1W - 3
	if maxBadgeW < 1 {
		maxBadgeW = 1
	}
	badgeFitted := truncateWidth(badge, maxBadgeW)
	badgePad := maxInt(0, maxBadgeW-displayWidth(badgeFitted))
	modelCell := paint(pal.color, modelColor, badgeFitted) + strings.Repeat(" ", badgePad)

	sess := gpuSessionLabel(g)
	ts, _ := gpuLoadTimestamp(g)
	ageStr := formatCompactAge(now, ts)
	tagStr := gpuTrailingTags(g, pal)

	gpuKnown := g.Load.GPUUtilPct != nil
	var gpuPct float64
	gpuPctStr := " --%"
	if gpuKnown {
		gpuPct = max(0.0, min(100.0, *g.Load.GPUUtilPct))
		gpuPctStr = fmt.Sprintf("%3.0f%%", gpuPct)
	}

	vramTotalMiB, vramKnown := effectiveVRAMTotalMiB(g)
	vramKnown = vramKnown && g.Load.VRAMUsedMiB != nil && vramTotalMiB > 0
	var vramPct float64
	if vramKnown {
		vramPct = (max(0.0, *g.Load.VRAMUsedMiB) / vramTotalMiB) * 100.0
	}
	vramStr := formatVRAMCompact(g)
	vramStrPadded := padLeft(vramStr, layout.vramColW)

	pctColor := pal.fgMuted
	if gpuKnown {
		pctColor = pal.fgPrimary
	}
	vramColor := pal.fgMuted
	if vramKnown || g.Load.VRAMUsedMiB != nil {
		vramColor = pal.fgPrimary
	}

	prefix := rail + modelCell + "  "
	var lines []string

	renderedSingle := false
	if layout.singleLine {
		gpuBar := renderBulletBar(gpuPct, gpuKnown, layout.barW, false, pal)
		vramBar := renderBulletBar(vramPct, vramKnown, layout.barW, true, pal)
		col3 := gpuBar + " " + paint(pal.color, pctColor, gpuPctStr)
		col4 := vramBar + " " + paint(pal.color, vramColor, vramStrPadded)
		infoCell := renderGPUInfoCell(g, now, pal)

		sessFitted := truncateWidth(sess, layout.sessColW)
		sessPad := maxInt(0, layout.sessColW-displayWidth(sessFitted))
		col2 := paint(pal.color, pal.fgPrimary, sessFitted) + strings.Repeat(" ", sessPad)

		gutter := strings.Repeat(" ", layout.gutter)
		leftCols := prefix + col2 + gutter + col3 + gutter + col4 + "  "
		infoGap := width - displayWidth(leftCols) - displayWidth(infoCell)
		if infoGap >= 0 {
			lines = append(lines, truncateWidth(leftCols+strings.Repeat(" ", infoGap)+infoCell, width))
			renderedSingle = true
		}
	}
	if !renderedSingle {
		rightMeta := paint(pal.color, pal.fgMuted, ageStr)
		if tagStr != "" {
			rightMeta += " " + tagStr
		}
		availSess := width - displayWidth(prefix) - 2 - displayWidth(rightMeta)
		if availSess < 4 {
			availSess = 4
		}
		sessFitted := truncateWidth(sess, availSess)
		sessPad := maxInt(0, availSess-displayWidth(sessFitted))
		line1 := prefix + paint(pal.color, pal.fgPrimary, sessFitted) + strings.Repeat(" ", sessPad) + "  " + rightMeta
		lines = append(lines, truncateWidth(line1, width))

		gpuBar := renderBulletBar(gpuPct, gpuKnown, layout.barW, false, pal)
		vramBar := renderBulletBar(vramPct, vramKnown, layout.barW, true, pal)
		col2Indent := strings.Repeat(" ", 2+layout.col1W+2)
		buildNarrowLine2 := func(compLbl string, memLbl string) string {
			l := col2Indent +
				paint(pal.color, pal.fgMuted, compLbl) + gpuBar + " " + paint(pal.color, pctColor, gpuPctStr) +
				"  " +
				paint(pal.color, pal.fgMuted, memLbl) + vramBar + " " + paint(pal.color, vramColor, vramStr)
			if tempPwr := formatTempPower(g); tempPwr != "" {
				l += "  " + paint(pal.color, gpuThermalColor(g, pal), tempPwr)
			}
			return l
		}
		line2 := buildNarrowLine2("COMPUTE ", "MEMORY ")
		if displayWidth(line2) > width {
			line2 = buildNarrowLine2("COMP ", "MEM ")
		}
		lines = append(lines, truncateWidth(line2, width))
	}

	if verbose {
		if sub := renderGPUVerboseLine(g, isLast, layout, width, pal); sub != "" {
			lines = append(lines, sub)
		}
	}
	return lines
}

func updateActiveSGR(word string, active string) string {
	for i := 0; i < len(word); i++ {
		if word[i] == 0x1b && i+1 < len(word) && word[i+1] == '[' {
			j := i + 2
			for j < len(word) && (word[j] < 0x40 || word[j] > 0x7e) {
				j++
			}
			if j < len(word) {
				if word[j] == 'm' {
					seq := word[i : j+1]
					if seq == "\x1b[0m" || seq == "\x1b[m" {
						active = ""
					} else {
						active += seq
					}
				}
				i = j
			}
		}
	}
	return active
}

func wrapWordsWithPrefixes(text string, firstPrefix string, contPrefix string, maxW int) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return []string{truncateWidth(firstPrefix, maxW)}
	}
	var out []string
	curPrefix := firstPrefix
	curLine := curPrefix
	hasWord := false
	activeSGR := ""
	for _, word := range words {
		candidate := curLine
		if hasWord {
			candidate += " " + word
		} else {
			candidate += word
		}
		if hasWord && displayWidth(candidate) > maxW {
			if activeSGR != "" {
				curLine += ansiReset
			}
			out = append(out, curLine)
			curPrefix = contPrefix
			curLine = curPrefix + activeSGR + word
			if displayWidth(curLine) > maxW {
				curLine = truncateWidth(curLine, maxW)
			}
			activeSGR = updateActiveSGR(word, activeSGR)
			hasWord = true
			continue
		}
		if !hasWord && displayWidth(candidate) > maxW {
			candidate = truncateWidth(candidate, maxW)
		}
		curLine = candidate
		activeSGR = updateActiveSGR(word, activeSGR)
		hasWord = true
	}
	if curLine != "" {
		if activeSGR != "" && !strings.HasSuffix(curLine, ansiReset) {
			curLine += ansiReset
		}
		out = append(out, curLine)
	}
	return out
}

func wrapStyledWordsWithPrefixes(plainText string, firstPrefix string, contPrefix string, maxW int, color bool, fg string) []string {
	lines := wrapWordsWithPrefixes(plainText, firstPrefix, contPrefix, maxW)
	if !color || fg == "" {
		return lines
	}
	for i, line := range lines {
		pfx := contPrefix
		if i == 0 {
			pfx = firstPrefix
		}
		if strings.HasPrefix(line, pfx) && len(line) > len(pfx) {
			body := line[len(pfx):]
			lines[i] = pfx + paint(true, fg, body)
		}
	}
	return lines
}

func renderUnboundFooter(unbound []AccountRef, col1W int, width int, pal oledPalette) []string {
	if len(unbound) == 0 {
		return nil
	}
	label := "  " + padRight(paint(pal.color, pal.fgMutedBold, "UNBOUND"), col1W)
	indent := strings.Repeat(" ", 2+col1W+2)
	items := make([]string, 0, len(unbound))
	for _, acc := range unbound {
		email := sanitizeDisplayText(acc.Email)
		var item string
		if acc.Active {
			item = paint(pal.color, pal.emerald, "★  ")
		}
		item += paint(pal.color, pal.fgSecondary, email)
		if tier := compactTier(acc.Tier); tier != "" {
			item += paint(pal.color, pal.fgMuted, " ("+tier+")")
		}
		items = append(items, item)
	}

	var lines []string
	cur := label + "  "
	curEmpty := true
	for _, item := range items {
		sep := ""
		if !curEmpty {
			sep = paint(pal.color, pal.fgSubtle, " · ")
		}
		if !curEmpty && displayWidth(cur+sep+item) > width {
			lines = append(lines, truncateWidth(cur, width))
			cur = indent + item
			curEmpty = false
		} else {
			cur += sep + item
			curEmpty = false
		}
	}
	if !curEmpty {
		lines = append(lines, truncateWidth(cur, width))
	}
	return lines
}

func formatAlertMessage(a AlertItem) string {
	slot := sanitizeDisplayText(a.Slot)
	code := strings.ToLower(strings.TrimSpace(a.Code))
	msg := sanitizeDisplayText(a.Message)

	if code == "ledger_drift" && strings.TrimSpace(a.SessionName) != "" {
		sess := sanitizeDisplayText(a.SessionName)
		if strings.Contains(msg, "no longer active on server") {
			msg = fmt.Sprintf("%s active in ledger, not on server", sess)
		} else {
			msg = fmt.Sprintf("%s active in ledger, missing locally", sess)
		}
	}
	if slot != "" && !strings.EqualFold(slot, "fleet") {
		if !strings.HasPrefix(strings.ToLower(msg), strings.ToLower(slot)+":") {
			msg = slot + ": " + msg
		}
	}
	return msg
}

func renderAlertsFooter(alerts []AlertItem, col1W int, width int, pal oledPalette) []string {
	if len(alerts) == 0 {
		return nil
	}
	labelColor := pal.amberBold
	for _, a := range alerts {
		if strings.EqualFold(strings.TrimSpace(a.Level), "error") {
			labelColor = pal.roseBold
			break
		}
	}
	label := "  " + padRight(paint(pal.color, labelColor, "ALERTS"), col1W)
	indent := strings.Repeat(" ", 2+col1W+2)
	contIndent := indent + "   "

	var lines []string
	for idx, a := range alerts {
		iconColor := pal.sky
		switch strings.ToLower(strings.TrimSpace(a.Level)) {
		case "error":
			iconColor = pal.roseBold
		case "warn":
			iconColor = pal.amber
		}
		icon := paint(pal.color, iconColor, "▲")
		prefix := indent + icon + "  "
		if idx == 0 {
			prefix = label + "  " + icon + "  "
		}
		wrapped := wrapStyledWordsWithPrefixes(formatAlertMessage(a), prefix, contIndent, width, pal.color, pal.fgSecondary)
		lines = append(lines, wrapped...)
	}
	return lines
}

// RenderFull formats the complete Colab slots and rented GPU dashboard.
func RenderFull(snap Snapshot, color bool, width int) string {
	return RenderFullWithOptions(snap, RenderOptions{
		Width:   width,
		Color:   color,
		Verbose: false,
	})
}

// RenderFullWithOptions formats the TUI v3.0 Dark OLED Bullet-Chart Grid dashboard.
func RenderFullWithOptions(snap Snapshot, opts RenderOptions) string {
	w := clampWidth(opts.Width)
	now := snapshotReferenceTime(snap)
	pal := newOLEDPalette(opts.Color)

	layout := computeFleetLayout(snap, now, w, pal)

	var lines []string
	lines = append(lines, renderFleetHeader(snap, now, w, pal))
	lines = append(lines, renderColumnHeaderLines(layout, w, pal)...)

	if len(snap.Slots) == 0 {
		lines = append(lines, "  "+paint(pal.color, pal.fgMuted, "No Colab slots discovered."))
	} else {
		for idx, s := range snap.Slots {
			if idx > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, renderSlotHeaderLine(s, layout, w, pal))

			if s.ProbeError != "" {
				errPrefix := "  " + paint(pal.color, pal.rose, "▲") + "  probe: "
				lines = append(lines, wrapWordsWithPrefixes(sanitizeDisplayText(s.ProbeError), errPrefix, "     ", w)...)
			}
			displayGPUs := make([]GPURental, 0, len(s.GPUs))
			for _, g := range s.GPUs {
				if shouldDisplayGPU(g) {
					displayGPUs = append(displayGPUs, g)
				}
			}
			for gIdx, g := range displayGPUs {
				isLast := gIdx == len(displayGPUs)-1
				lines = append(lines, renderGPURowLines(g, isLast, now, layout, w, pal, opts.Verbose)...)
			}
		}
	}

	unboundLines := renderUnboundFooter(snap.Unbound, layout.col1W, w, pal)
	alertLines := renderAlertsFooter(snap.Alerts, layout.col1W, w, pal)
	if len(unboundLines) > 0 || len(alertLines) > 0 {
		lines = append(lines, paint(pal.color, pal.fgTrack, strings.Repeat("─", w)))
		lines = append(lines, unboundLines...)
		lines = append(lines, alertLines...)
	}

	return strings.Join(lines, "\n") + "\n"
}

// RenderDoctor formats the diagnostic DoctorReport into a terminal report.
func RenderDoctor(report DoctorReport, color bool, width int) string {
	w := clampWidth(width)
	pal := newOLEDPalette(color)

	badgeText := "OK"
	badgeColor := pal.emeraldBold
	if !report.Healthy || report.Errors > 0 {
		badgeText = "ISSUES"
		badgeColor = pal.roseBold
	} else if report.Warnings > 0 {
		badgeText = "WARNINGS"
		badgeColor = pal.amberBold
	}

	kpi := fmt.Sprintf("%d/%d ready · %d checks",
		report.Snapshot.Summary.ReadySlots,
		report.Snapshot.Summary.TotalSlots,
		len(report.Checks),
	)
	if report.Errors > 0 || report.Warnings > 0 {
		kpi += fmt.Sprintf(" · %d err, %d warn", report.Errors, report.Warnings)
	}

	leftSegs := []bannerSeg{
		{fg: pal.emerald, text: "▌"},
		{fg: pal.fgPrimary, bold: true, text: " COLAB DOCTOR"},
		{fg: pal.fgSecondary, text: "   " + kpi},
	}
	rightSeg := bannerSeg{fg: badgeColor, bold: true, text: badgeText}

	lines := []string{
		renderElevatedBanner(leftSegs, nil, rightSeg, w, pal),
		paint(pal.color, pal.fgTrack, strings.Repeat("─", w)),
	}

	wName := 0
	for _, c := range report.Checks {
		wName = maxInt(wName, displayWidth(c.Name))
	}
	if wName > 28 {
		wName = 28
	}

	for _, c := range report.Checks {
		var tag string
		switch strings.ToLower(strings.TrimSpace(c.Status)) {
		case "ok":
			tag = paint(pal.color, pal.emerald, "[OK]") + "  "
		case "warn":
			tag = paint(pal.color, pal.amber, "[WARN]")
		default:
			tag = paint(pal.color, pal.rose, "[ERR]") + " "
		}
		firstPrefix := fmt.Sprintf("  %s  %s  ", tag, padRight(paint(pal.color, pal.fgPrimary, sanitizeDisplayText(c.Name)), wName))
		contPrefix := strings.Repeat(" ", displayWidth(firstPrefix))
		lines = append(lines, wrapStyledWordsWithPrefixes(sanitizeDisplayText(c.Message), firstPrefix, contPrefix, w, pal.color, pal.fgSecondary)...)
	}

	lines = append(lines, "")
	if report.Healthy && report.Errors == 0 && report.Warnings == 0 {
		lines = append(lines, paint(pal.color, pal.emeraldBold, "Health: OK"))
	} else {
		healthMsg := fmt.Sprintf("Health: %d errors, %d warnings", report.Errors, report.Warnings)
		if report.Errors > 0 {
			lines = append(lines, paint(pal.color, pal.roseBold, healthMsg))
		} else {
			lines = append(lines, paint(pal.color, pal.amberBold, healthMsg))
		}
	}

	return strings.Join(lines, "\n") + "\n"
}

// RenderStatuslineSegment renders a compact GPU inventory badge for statuslines.
func RenderStatuslineSegment(snap Snapshot) string {
	total := 0
	slotParts := make([]string, 0, len(snap.Slots))
	for _, slot := range snap.Slots {
		var gpuLabels []string
		for _, g := range slot.GPUs {
			if !g.IsActiveGPU() {
				continue
			}
			total++
			label := sanitizeDisplayText(shortGPUBadgeName(g.GPUType))
			if g.IsForeign {
				label += "[?]"
			}
			gpuLabels = append(gpuLabels, label)
		}
		if len(gpuLabels) > 0 {
			slotParts = append(slotParts, fmt.Sprintf("%s:%s", sanitizeDisplayText(slot.Slot), strings.Join(gpuLabels, "+")))
		}
	}
	if total == 0 {
		return "GPUs 0"
	}
	return fmt.Sprintf("GPUs %d (%s)", total, strings.Join(slotParts, " "))
}

// RenderEventLine formats a single WatchEvent line.
func RenderEventLine(ev WatchEvent, color bool) string {
	pal := newOLEDPalette(color)
	timeStr := "--:--:--"
	if ts, ok := ParseTimestampUTC(ev.TimestampUTC, false); ok {
		timeStr = ts.Local().Format("15:04:05")
	}
	evColor := pal.sky
	switch ev.EventType {
	case "SLOT_ADDED", "GPU_RENTED", "FOREIGN_GPU_CLEARED":
		evColor = pal.emerald
	case "SLOT_REMOVED", "FOREIGN_GPU_DETECTED":
		evColor = pal.roseBold
	case "GPU_RELEASED", "SLOT_AUTH_CHANGED":
		evColor = pal.amber
	case "GPU_UPDATED":
		evColor = pal.violet
	}
	slot := sanitizeDisplayText(ev.Slot)
	if slot == "" {
		slot = "-"
	}
	return fmt.Sprintf("%s  %s  %s  %s",
		paint(pal.color, pal.fgMuted, timeStr),
		paint(pal.color, evColor, padRight(sanitizeDisplayText(ev.EventType), 20)),
		padRight(slot, 8),
		sanitizeDisplayText(ev.Summary),
	)
}

// RenderWatchScreen renders the full watch dashboard with recent events and a bottom hint bar.
func RenderWatchScreen(snap Snapshot, events []WatchEvent, liveEnabled bool, color bool, width int) string {
	return RenderWatchScreenWithOptions(snap, events, liveEnabled, RenderOptions{
		Width:   width,
		Color:   color,
		Verbose: false,
	})
}

// RenderWatchScreenWithOptions renders the watch dashboard using RenderOptions.
func RenderWatchScreenWithOptions(snap Snapshot, events []WatchEvent, liveEnabled bool, opts RenderOptions) string {
	w := clampWidth(opts.Width)
	pal := newOLEDPalette(opts.Color)
	base := strings.TrimRight(RenderFullWithOptions(snap, RenderOptions{
		Width:   w,
		Color:   opts.Color,
		Verbose: opts.Verbose,
	}), "\n")
	var lines []string
	lines = append(lines, base, "", paint(pal.color, pal.fgPrimaryBold, "RECENT EVENTS"))

	if len(events) == 0 {
		lines = append(lines, "  "+paint(pal.color, pal.fgMuted, "Waiting for state changes..."))
	} else {
		start := 0
		if len(events) > 6 {
			start = len(events) - 6
		}
		for _, ev := range events[start:] {
			lines = append(lines, truncateWidth("  "+RenderEventLine(ev, opts.Color), w))
		}
	}

	liveLabel := "off"
	if liveEnabled {
		liveLabel = "on"
	}
	hint := fmt.Sprintf("Watch · Live: %s · Ctrl+C to exit", liveLabel)
	lines = append(lines, "", truncateWidth(paint(pal.color, pal.fgMuted, hint), w))
	return strings.Join(lines, "\n") + "\n"
}
