package colab

import (
	"fmt"
	"math"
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
	maxRenderWidth     = 108
	defaultRenderWidth = 104
)

const (
	ansiReset   = "\x1b[0m"
	ansiBold    = "\x1b[1m"
	ansiDim     = "\x1b[2m"
	ansiBoldDim = "\x1b[1;2m"
	ansiRed     = "\x1b[31m"
	ansiGreen   = "\x1b[32m"
	ansiYellow  = "\x1b[33m"
	ansiBlue    = "\x1b[34m"
	ansiMagenta = "\x1b[35m"
	ansiCyan    = "\x1b[36m"
	ansiBoldRed = "\x1b[1;31m"
	ansiBoldGrn = "\x1b[1;32m"
	ansiBoldYel = "\x1b[1;33m"
	ansiBoldMag = "\x1b[1;35m"
	ansiBoldCyn = "\x1b[1;36m"
	ansiDimRed  = "\x1b[2;31m"
	ansiDimCyn  = "\x1b[2;36m"
)

var (
	unixHomePathRe = regexp.MustCompile("/(?:Users|home)/[^/\\s\"'`,;:()\\[\\]{}]+")
	winHomePathRe  = regexp.MustCompile(`(?i)[A-Z]:\\Users\\[^\\\s]+`)
)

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
			return strings.TrimSpace(trimmed[7:])
		}
		return trimmed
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
		return strings.TrimSpace(raw)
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

func renderSleekBar(pct float64, known bool, cells int, isVRAM bool, color bool) string {
	if cells <= 0 {
		return ""
	}
	if !known {
		return paint(color, ansiDim, strings.Repeat("·", cells))
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := int(math.Round((pct / 100.0) * float64(cells)))
	if filled < 0 {
		filled = 0
	}
	if filled > cells {
		filled = cells
	}
	var fillColor string
	if isVRAM {
		switch {
		case pct >= 90:
			fillColor = ansiRed
		case pct >= 70:
			fillColor = ansiYellow
		default:
			fillColor = ansiCyan
		}
	} else {
		switch {
		case pct >= 85:
			fillColor = ansiRed
		case pct >= 50:
			fillColor = ansiYellow
		default:
			fillColor = ansiGreen
		}
	}
	if pct > 0 && filled == 0 {
		var b strings.Builder
		b.WriteString(paint(color, fillColor, "╸"))
		if cells > 1 {
			b.WriteString(paint(color, ansiDim, strings.Repeat("─", cells-1)))
		}
		return b.String()
	}
	var b strings.Builder
	if filled > 0 {
		b.WriteString(paint(color, fillColor, strings.Repeat("━", filled)))
	}
	if cells-filled > 0 {
		b.WriteString(paint(color, ansiDim, strings.Repeat("─", cells-filled)))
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

func gpuSessionLabel(g GPURental) string {
	if s := sanitizeDisplayText(g.SessionName); s != "" {
		return s
	}
	if ep := sanitizeDisplayText(g.EndpointID); ep != "" {
		return ep
	}
	return "-"
}

func gpuTrailingTags(g GPURental, color bool) string {
	switch {
	case strings.EqualFold(strings.TrimSpace(g.Source), "ledger_only"):
		return paint(color, ansiRed, "ledger!")
	case g.IsForeign:
		return paint(color, ansiYellow, "foreign")
	case strings.EqualFold(strings.TrimSpace(g.SharingPolicy), "locked"):
		return paint(color, ansiYellow, "locked")
	default:
		return ""
	}
}

func renderFleetHeader(snap Snapshot, now time.Time, width int, color bool) []string {
	title := paint(color, ansiBold, "COLAB FLEET")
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

	cuText := ""
	burnText := ""
	if sum.TotalComputeUnits != nil {
		cuText = " · " + formatCompactFloat(*sum.TotalComputeUnits) + " CU"
		if sum.TotalUsageRatePerHr != nil && math.Abs(*sum.TotalUsageRatePerHr) > 0 {
			burnText = paint(color, ansiDim, fmt.Sprintf(" (-%s/h)", formatCompactFloat(math.Abs(*sum.TotalUsageRatePerHr))))
		}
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
	right := paint(color, ansiDim, fmt.Sprintf("%s · %s", syncSrc, syncTS.Local().Format("15:04")))

	baseLeft := title + "   " + readyText + " · " + gpusText + cuText
	fullLeft := baseLeft + burnText

	var line1 string
	switch {
	case displayWidth(fullLeft)+2+displayWidth(right) <= width:
		gap := width - displayWidth(fullLeft) - displayWidth(right)
		line1 = fullLeft + strings.Repeat(" ", gap) + right
	case burnText != "" && displayWidth(baseLeft)+2+displayWidth(right) <= width:
		gap := width - displayWidth(baseLeft) - displayWidth(right)
		line1 = baseLeft + strings.Repeat(" ", gap) + right
	case sum.TotalComputeUnits == nil:
		line1 = truncateWidth(fullLeft, width)
	default:
		line1 = truncateWidth(baseLeft, width)
	}

	hairline := paint(color, ansiDim, strings.Repeat("─", width))
	return []string{line1, hairline}
}

type fleetLayout struct {
	slotColW       int
	modelColW      int
	vramColW       int
	tempColW       int
	ageColW        int
	sessColW       int
	cuColW         int
	burnColW       int
	hasTempOrPower bool
	singleLine     bool
}

func computeFleetLayout(snap Snapshot, now time.Time, width int) fleetLayout {
	layout := fleetLayout{
		slotColW:  7,
		modelColW: 4,
		vramColW:  2,
		ageColW:   2,
	}

	maxSess := 8
	maxTagW := 0
	for _, s := range snap.Slots {
		layout.slotColW = maxInt(layout.slotColW, displayWidth(sanitizeDisplayText(s.Slot)))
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
			layout.modelColW = maxInt(layout.modelColW, displayWidth(gpuBadgeLabel(g)))
			layout.vramColW = maxInt(layout.vramColW, displayWidth(formatVRAMCompact(g)))
			if tp := formatTempPower(g); tp != "" {
				layout.hasTempOrPower = true
				layout.tempColW = maxInt(layout.tempColW, displayWidth(tp))
			}
			ts, _ := gpuLoadTimestamp(g)
			layout.ageColW = maxInt(layout.ageColW, displayWidth(formatCompactAge(now, ts)))
			maxSess = maxInt(maxSess, displayWidth(gpuSessionLabel(g)))
			if tag := gpuTrailingTags(g, false); tag != "" {
				maxTagW = maxInt(maxTagW, displayWidth(tag))
			}
		}
	}
	if layout.slotColW > 20 {
		layout.slotColW = 20
	}

	if width >= 86 {
		// "  ├─ " (5) + modelColW + "  " (2) + sessColW + "  GPU " (6) + bar (8) + " 100%" (5)
		// + "  VRAM " (7) + bar (8) + " " (1) + vramColW + tempPart + "  " (2) + ageColW + tagPart
		fixed := 5 + layout.modelColW + 2 + 2 + 17 + 2 + 14 + layout.vramColW + 2 + layout.ageColW
		if layout.hasTempOrPower {
			fixed += 2 + layout.tempColW
		}
		if maxTagW > 0 {
			fixed += 1 + maxTagW
		}
		avail := width - fixed
		if avail >= 6 {
			layout.singleLine = true
			if maxSess > avail {
				layout.sessColW = avail
			} else {
				layout.sessColW = maxSess
			}
		} else {
			layout.singleLine = false
			layout.sessColW = maxSess
		}
	} else {
		layout.sessColW = maxSess
	}

	return layout
}

func renderSlotHeaderLine(s SlotInfo, layout fleetLayout, width int, color bool) string {
	slotPart := padRight(paint(color, ansiBold, sanitizeDisplayText(s.Slot)), layout.slotColW)

	var glyph string
	switch s.AuthStatus {
	case "ready":
		glyph = paint(color, ansiGreen, "●")
	case "pending_auth":
		glyph = paint(color, ansiYellow, "◌")
	default:
		glyph = paint(color, ansiRed, "▲")
	}

	email := sanitizeDisplayText(s.Email)
	if email == "" && s.Account != nil {
		email = sanitizeDisplayText(s.Account.Email)
	}
	acctPart := email
	if acctPart != "" && s.Account != nil && s.Account.Active {
		acctPart = paint(color, ansiGreen, "★ ") + acctPart
	}
	if acctPart == "" {
		if s.AuthStatus == "pending_auth" {
			acctPart = paint(color, ansiDim, "pending auth")
		} else {
			acctPart = paint(color, ansiDim, "unidentified")
		}
	}

	tierPart := ""
	if s.Account != nil {
		if t := compactTier(s.Account.Tier); t != "" {
			tierPart = "  " + paint(color, ansiDim, t)
		}
	}

	left := slotPart + "  " + glyph + "  " + acctPart + tierPart

	right := ""
	if s.Usage.BalanceUnits != nil {
		cuStr := formatCompactFloat(*s.Usage.BalanceUnits) + " CU"
		cuPad := maxInt(0, layout.cuColW-displayWidth(cuStr))
		right = strings.Repeat(" ", cuPad) + paint(color, ansiCyan, cuStr)
		if layout.burnColW > 0 {
			if s.Usage.UsageRatePerHr != nil && math.Abs(*s.Usage.UsageRatePerHr) > 0 {
				burnStr := "-" + formatCompactFloat(math.Abs(*s.Usage.UsageRatePerHr)) + "/h"
				bPad := maxInt(0, layout.burnColW-displayWidth(burnStr))
				right += "  " + strings.Repeat(" ", bPad) + paint(color, ansiDim, burnStr)
			} else {
				right += "  " + strings.Repeat(" ", layout.burnColW)
			}
		}
	}
	if right == "" {
		return truncateWidth(left, width)
	}
	gap := width - displayWidth(left) - displayWidth(right)
	if gap >= 2 {
		return left + strings.Repeat(" ", gap) + right
	}
	maxLeft := width - displayWidth(right) - 2
	if maxLeft >= 8 {
		return truncateWidth(left, maxLeft) + "  " + right
	}
	return truncateWidth(left+"  "+right, width)
}

func renderGPUVerboseLine(g GPURental, width int, color bool) string {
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
	return truncateWidth("     "+paint(color, ansiDim, "↳ "+strings.Join(segs, " · ")), width)
}

func renderGPURowLines(g GPURental, isLast bool, now time.Time, layout fleetLayout, width int, color bool, verbose bool) []string {
	railGlyph := "├─"
	if isLast {
		railGlyph = "└─"
	}
	rail := "  " + paint(color, ansiDim, railGlyph) + " "
	badge := gpuBadgeLabel(g)
	modelColor := ansiDim
	switch {
	case strings.EqualFold(strings.TrimSpace(g.Source), "ledger_only"):
		modelColor = ansiDimRed
	case g.IsForeign:
		modelColor = ansiBoldYel
	default:
		switch strings.ToLower(strings.TrimSpace(g.Load.Status)) {
		case "busy":
			modelColor = ansiBoldMag
		case "warm", "active":
			modelColor = ansiBoldCyn
		case "idle":
			modelColor = ansiDimCyn
		}
	}
	modelCell := padRight(paint(color, modelColor, badge), layout.modelColW)
	if !color {
		modelCell = padRight(badge, layout.modelColW)
	}

	sess := gpuSessionLabel(g)
	ts, _ := gpuLoadTimestamp(g)
	ageStr := formatCompactAge(now, ts)
	tagStr := gpuTrailingTags(g, color)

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
	tempPwr := formatTempPower(g)

	prefix := rail + modelCell + "  "
	var lines []string

	renderedSingle := false
	if layout.singleLine {
		gpuBar := renderSleekBar(gpuPct, gpuKnown, 8, false, color)
		vramBar := renderSleekBar(vramPct, vramKnown, 8, true, color)
		gpuSeg := paint(color, ansiDim, "GPU") + " " + gpuBar + " " + gpuPctStr
		vramSeg := paint(color, ansiDim, "VRAM") + " " + vramBar + " " + padLeft(vramStr, layout.vramColW)

		suffix := gpuSeg + "  " + vramSeg
		if layout.hasTempOrPower {
			suffix += "  " + padRight(paint(color, ansiDim, tempPwr), layout.tempColW)
		}
		suffix += "  " + paint(color, ansiDim, padLeft(ageStr, layout.ageColW))
		if tagStr != "" {
			suffix += " " + tagStr
		}

		maxRowSess := width - displayWidth(prefix) - 2 - displayWidth(suffix)
		if maxRowSess >= 6 {
			sessW := layout.sessColW
			if sessW > maxRowSess {
				sessW = maxRowSess
			}
			row := prefix + padRight(sess, sessW) + "  " + suffix
			lines = append(lines, truncateWidth(row, width))
			renderedSingle = true
		}
	}
	if !renderedSingle {
		rightMeta := paint(color, ansiDim, ageStr)
		if tagStr != "" {
			rightMeta += " " + tagStr
		}
		availSess := width - displayWidth(prefix) - 2 - displayWidth(rightMeta)
		if availSess < 4 {
			availSess = 4
		}
		line1 := prefix + padRight(sess, availSess) + "  " + rightMeta
		lines = append(lines, truncateWidth(line1, width))

		gpuBar := renderSleekBar(gpuPct, gpuKnown, 6, false, color)
		vramBar := renderSleekBar(vramPct, vramKnown, 6, true, color)
		line2 := "          " +
			paint(color, ansiDim, "GPU") + " " + gpuBar + " " + gpuPctStr +
			"  " +
			paint(color, ansiDim, "VRAM") + " " + vramBar + " " + vramStr
		if tempPwr != "" {
			line2 += "  " + paint(color, ansiDim, tempPwr)
		}
		lines = append(lines, truncateWidth(line2, width))
	}

	if verbose {
		if sub := renderGPUVerboseLine(g, width, color); sub != "" {
			lines = append(lines, sub)
		}
	}
	return lines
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
	for _, word := range words {
		candidate := curLine
		if hasWord {
			candidate += " " + word
		} else {
			candidate += word
		}
		if hasWord && displayWidth(candidate) > maxW {
			out = append(out, curLine)
			curPrefix = contPrefix
			curLine = curPrefix + word
			if displayWidth(curLine) > maxW {
				curLine = truncateWidth(curLine, maxW)
			}
			hasWord = true
			continue
		}
		if !hasWord && displayWidth(candidate) > maxW {
			candidate = truncateWidth(candidate, maxW)
		}
		curLine = candidate
		hasWord = true
	}
	if curLine != "" {
		out = append(out, curLine)
	}
	return out
}

func renderUnboundFooter(unbound []AccountRef, slotColW int, width int, color bool) []string {
	if len(unbound) == 0 {
		return nil
	}
	label := padRight(paint(color, ansiBoldDim, "UNBOUND"), slotColW)
	indent := strings.Repeat(" ", slotColW+2)
	items := make([]string, 0, len(unbound))
	for _, acc := range unbound {
		item := sanitizeDisplayText(acc.Email)
		if acc.Active {
			item = paint(color, ansiGreen, "★ ") + item
		}
		if tier := compactTier(acc.Tier); tier != "" {
			item += paint(color, ansiDim, " ("+tier+")")
		}
		items = append(items, item)
	}

	var lines []string
	cur := label + "  "
	curEmpty := true
	for _, item := range items {
		sep := ""
		if !curEmpty {
			sep = " · "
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
	slot := strings.TrimSpace(a.Slot)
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

func renderAlertsFooter(alerts []AlertItem, slotColW int, width int, color bool) []string {
	if len(alerts) == 0 {
		return nil
	}
	labelColor := ansiBoldYel
	for _, a := range alerts {
		if strings.EqualFold(strings.TrimSpace(a.Level), "error") {
			labelColor = ansiBoldRed
			break
		}
	}
	label := padRight(paint(color, labelColor, "ALERTS"), slotColW)
	indent := strings.Repeat(" ", slotColW+2)
	contIndent := indent + "  "

	var lines []string
	for idx, a := range alerts {
		iconColor := ansiCyan
		switch strings.ToLower(strings.TrimSpace(a.Level)) {
		case "error":
			iconColor = ansiBoldRed
		case "warn":
			iconColor = ansiYellow
		}
		icon := paint(color, iconColor, "▲")
		prefix := indent + icon + " "
		if idx == 0 {
			prefix = label + "  " + icon + " "
		}
		wrapped := wrapWordsWithPrefixes(formatAlertMessage(a), prefix, contIndent, width)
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

// RenderFullWithOptions formats the Studio Minimalist TUI v2 Colab slots and GPU fleet dashboard.
func RenderFullWithOptions(snap Snapshot, opts RenderOptions) string {
	w := clampWidth(opts.Width)
	now := snapshotReferenceTime(snap)
	color := opts.Color

	var lines []string
	lines = append(lines, renderFleetHeader(snap, now, w, color)...)

	layout := computeFleetLayout(snap, now, w)
	if len(snap.Slots) == 0 {
		lines = append(lines, "  "+paint(color, ansiDim, "No Colab slots discovered."))
	} else {
		prevHadBody := false
		for idx, s := range snap.Slots {
			if idx > 0 && prevHadBody {
				lines = append(lines, "")
			}
			lines = append(lines, renderSlotHeaderLine(s, layout, w, color))

			hadBody := false
			if s.ProbeError != "" {
				hadBody = true
				errPrefix := "  " + paint(color, ansiRed, "▲") + " probe: "
				lines = append(lines, wrapWordsWithPrefixes(sanitizeDisplayText(s.ProbeError), errPrefix, "    ", w)...)
			}
			displayGPUs := make([]GPURental, 0, len(s.GPUs))
			for _, g := range s.GPUs {
				if shouldDisplayGPU(g) {
					displayGPUs = append(displayGPUs, g)
				}
			}
			for gIdx, g := range displayGPUs {
				hadBody = true
				isLast := gIdx == len(displayGPUs)-1
				lines = append(lines, renderGPURowLines(g, isLast, now, layout, w, color, opts.Verbose)...)
			}
			prevHadBody = hadBody
		}
	}

	unboundLines := renderUnboundFooter(snap.Unbound, layout.slotColW, w, color)
	alertLines := renderAlertsFooter(snap.Alerts, layout.slotColW, w, color)
	if len(unboundLines) > 0 || len(alertLines) > 0 {
		lines = append(lines, "")
		lines = append(lines, unboundLines...)
		lines = append(lines, alertLines...)
	}

	return strings.Join(lines, "\n") + "\n"
}

// RenderDoctor formats the diagnostic DoctorReport into a terminal report.
func RenderDoctor(report DoctorReport, color bool, width int) string {
	w := clampWidth(width)
	statusBadge := paint(color, ansiBoldGrn, "OK")
	if !report.Healthy || report.Errors > 0 {
		statusBadge = paint(color, ansiBoldRed, "ISSUES")
	} else if report.Warnings > 0 {
		statusBadge = paint(color, ansiBoldYel, "WARNINGS")
	}

	title := paint(color, ansiBold, "COLAB DOCTOR")
	kpi := fmt.Sprintf("%d/%d ready · %d checks",
		report.Snapshot.Summary.ReadySlots,
		report.Snapshot.Summary.TotalSlots,
		len(report.Checks),
	)
	if report.Errors > 0 || report.Warnings > 0 {
		kpi += fmt.Sprintf(" · %d err, %d warn", report.Errors, report.Warnings)
	}
	left := title + "   " + kpi
	var headerLine string
	if gap := w - displayWidth(left) - displayWidth(statusBadge); gap >= 2 {
		headerLine = left + strings.Repeat(" ", gap) + statusBadge
	} else {
		headerLine = truncateWidth(left+"  "+statusBadge, w)
	}

	lines := []string{
		headerLine,
		paint(color, ansiDim, strings.Repeat("─", w)),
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
			tag = paint(color, ansiGreen, "[OK]") + "  "
		case "warn":
			tag = paint(color, ansiYellow, "[WARN]")
		default:
			tag = paint(color, ansiRed, "[ERR]") + " "
		}
		firstPrefix := fmt.Sprintf("  %s  %s  ", tag, padRight(sanitizeDisplayText(c.Name), wName))
		contPrefix := strings.Repeat(" ", displayWidth(firstPrefix))
		lines = append(lines, wrapWordsWithPrefixes(sanitizeDisplayText(c.Message), firstPrefix, contPrefix, w)...)
	}

	lines = append(lines, "")
	if report.Healthy && report.Errors == 0 && report.Warnings == 0 {
		lines = append(lines, paint(color, ansiBoldGrn, "Health: OK"))
	} else {
		healthMsg := fmt.Sprintf("Health: %d errors, %d warnings", report.Errors, report.Warnings)
		if report.Errors > 0 {
			lines = append(lines, paint(color, ansiBoldRed, healthMsg))
		} else {
			lines = append(lines, paint(color, ansiBoldYel, healthMsg))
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
	timeStr := "--:--:--"
	if ts, ok := ParseTimestampUTC(ev.TimestampUTC, false); ok {
		timeStr = ts.Local().Format("15:04:05")
	}
	evColor := ansiCyan
	switch ev.EventType {
	case "SLOT_ADDED", "GPU_RENTED", "FOREIGN_GPU_CLEARED":
		evColor = ansiGreen
	case "SLOT_REMOVED", "FOREIGN_GPU_DETECTED":
		evColor = ansiBoldRed
	case "GPU_RELEASED", "SLOT_AUTH_CHANGED":
		evColor = ansiYellow
	case "GPU_UPDATED":
		evColor = ansiBlue
	}
	slot := sanitizeDisplayText(ev.Slot)
	if slot == "" {
		slot = "-"
	}
	return fmt.Sprintf("%s  %s  %s  %s",
		paint(color, ansiDim, timeStr),
		paint(color, evColor, padRight(ev.EventType, 20)),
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
	color := opts.Color
	base := strings.TrimRight(RenderFullWithOptions(snap, RenderOptions{
		Width:   w,
		Color:   color,
		Verbose: opts.Verbose,
	}), "\n")
	var lines []string
	lines = append(lines, base, "", paint(color, ansiBold, "RECENT EVENTS"))

	if len(events) == 0 {
		lines = append(lines, "  "+paint(color, ansiDim, "Waiting for state changes..."))
	} else {
		start := 0
		if len(events) > 6 {
			start = len(events) - 6
		}
		for _, ev := range events[start:] {
			lines = append(lines, truncateWidth("  "+RenderEventLine(ev, color), w))
		}
	}

	liveLabel := "off"
	if liveEnabled {
		liveLabel = "on"
	}
	hint := fmt.Sprintf("Watch · Live: %s · Ctrl+C to exit", liveLabel)
	lines = append(lines, "", truncateWidth(paint(color, ansiDim, hint), w))
	return strings.Join(lines, "\n") + "\n"
}
