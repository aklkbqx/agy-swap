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
	minRenderWidth     = 76
	maxRenderWidth     = 116
	defaultRenderWidth = 96
)

const (
	ansiReset   = "\x1b[0m"
	ansiBold    = "\x1b[1m"
	ansiDim     = "\x1b[2m"
	ansiRed     = "\x1b[31m"
	ansiGreen   = "\x1b[32m"
	ansiYellow  = "\x1b[33m"
	ansiBlue    = "\x1b[34m"
	ansiCyan    = "\x1b[36m"
	ansiGray    = "\x1b[90m"
	ansiBoldRed = "\x1b[1;31m"
	ansiBoldGrn = "\x1b[1;32m"
	ansiBoldYel = "\x1b[1;33m"
	ansiBoldCyn = "\x1b[1;36m"
)

var (
	unixHomePathRe = regexp.MustCompile(`/(?:Users|home)/[^/\s]+`)
	winHomePathRe  = regexp.MustCompile(`(?i)[A-Z]:\\Users\\[^\\\s]+`)
)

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

func boxTop(left string, right string, width int, color bool) string {
	border := func(s string) string { return paint(color, ansiGray, s) }
	if right == "" {
		maxLeft := width - 6
		if displayWidth(left) > maxLeft {
			left = truncateWidth(left, maxLeft)
		}
		dashes := width - 5 - displayWidth(left)
		if dashes < 1 {
			dashes = 1
		}
		return border("╭─ ") + left + border(" "+strings.Repeat("─", dashes)+"╮")
	}

	rightW := displayWidth(right)
	maxLeft := width - 9 - rightW
	if maxLeft < 4 {
		right = truncateWidth(right, width-13)
		rightW = displayWidth(right)
		maxLeft = width - 9 - rightW
	}
	if displayWidth(left) > maxLeft {
		left = truncateWidth(left, maxLeft)
	}
	dashes := width - 8 - displayWidth(left) - rightW
	if dashes < 1 {
		dashes = 1
	}
	return border("╭─ ") + left + border(" "+strings.Repeat("─", dashes)+" ") + right + border(" ─╮")
}

func boxCardTop(left string, mid string, right string, width int, color bool) string {
	border := func(s string) string { return paint(color, ansiGray, s) }
	if mid == "" {
		return boxTop(left, right, width, color)
	}
	rightW := displayWidth(right)
	// Fixed: "╭─ " (3) + " ── " (4) + " " (1) + " " (1) + " ─╮" (3) = 12, min 2 dashes -> 14
	avail := width - 14 - rightW
	if avail < 8 {
		right = truncateWidth(right, maxInt(4, width-22))
		rightW = displayWidth(right)
		avail = width - 14 - rightW
	}
	leftW := displayWidth(left)
	midW := displayWidth(mid)
	if leftW+midW > avail {
		minMid := 8
		if avail-leftW >= minMid {
			mid = truncateWidth(mid, avail-leftW)
		} else {
			maxLeft := maxInt(6, avail/2)
			left = truncateWidth(left, maxLeft)
			leftW = displayWidth(left)
			mid = truncateWidth(mid, maxInt(1, avail-leftW))
		}
	}
	leftW = displayWidth(left)
	midW = displayWidth(mid)
	dashes := width - 12 - leftW - midW - rightW
	if dashes < 2 {
		dashes = 2
	}
	return border("╭─ ") + left + border(" ── ") + mid + border(" "+strings.Repeat("─", dashes)+" ") + right + border(" ─╮")
}

func boxRow(content string, width int, color bool) string {
	border := func(s string) string { return paint(color, ansiGray, s) }
	inner := padRight(content, width-4)
	return border("│ ") + inner + border(" │")
}

func boxBottom(width int, color bool) string {
	return paint(color, ansiGray, "╰"+strings.Repeat("─", width-2)+"╯")
}

func maxInt(a int, b int) int {
	if a > b {
		return a
	}
	return b
}

func formatFloatComma(val float64, decimals int) string {
	neg := val < 0
	absVal := math.Abs(val)
	raw := strconv.FormatFloat(absVal, 'f', decimals, 64)
	intPart := raw
	fracPart := ""
	if dot := strings.IndexByte(raw, '.'); dot >= 0 {
		intPart = raw[:dot]
		fracPart = raw[dot:]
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

func snapshotReferenceTime(snap Snapshot) time.Time {
	if ts, ok := ParseTimestampUTC(snap.GeneratedAtUTC, false); ok {
		return ts
	}
	return time.Now().UTC()
}

func formatRelativeAge(now time.Time, ts time.Time) string {
	if ts.IsZero() {
		return "unknown"
	}
	d := now.Sub(ts)
	if d < 0 {
		d = 0
	}
	if d < 10*time.Second {
		return "just now"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func compactTier(tier string) string {
	trimmed := strings.TrimSpace(tier)
	if trimmed == "" {
		return "—"
	}
	switch strings.ToLower(trimmed) {
	case "google ai pro", "ai pro":
		return "AI Pro"
	case "google ai ultra", "ai ultra":
		return "AI Ultra"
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

func shortGPUCardModel(g GPURental) string {
	raw := strings.TrimSpace(g.Load.GPUModel)
	if raw == "" {
		raw = strings.TrimSpace(g.GPUType)
	}
	upper := strings.ToUpper(raw)
	gpuUpper := strings.ToUpper(strings.TrimSpace(g.GPUType))
	switch {
	case strings.Contains(upper, "A100") && strings.Contains(upper, "80GB"):
		return "A100-80GB"
	case strings.Contains(upper, "A100"):
		return "A100-40GB"
	case strings.Contains(upper, "RTX PRO 6000") || gpuUpper == "G4":
		return "G4 · RTX PRO 6000"
	case upper == "L4" || strings.Contains(upper, "NVIDIA L4"):
		return "L4-24GB"
	case upper == "T4" || strings.Contains(upper, "TESLA T4"):
		return "T4-16GB"
	case g.GPUType != "":
		return g.GPUType
	case raw != "":
		return raw
	default:
		return "GPU"
	}
}

func sanitizeDisplayText(s string) string {
	cleaned := strings.ReplaceAll(s, "\r", " ")
	cleaned = strings.ReplaceAll(cleaned, "\n", " ")
	cleaned = strings.ReplaceAll(cleaned, "\t", " ")
	cleaned = unixHomePathRe.ReplaceAllString(cleaned, "~")
	cleaned = winHomePathRe.ReplaceAllString(cleaned, "~")
	return strings.Join(strings.Fields(cleaned), " ")
}

func shortenEndpoint(ep string) string {
	trimmed := strings.TrimSpace(ep)
	if len(trimmed) <= 20 {
		return trimmed
	}
	return trimmed[:10] + "…" + trimmed[len(trimmed)-6:]
}

func renderBar(pct float64, known bool, cells int) string {
	if !known {
		return strings.Repeat("·", cells)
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
	return strings.Repeat("█", filled) + strings.Repeat("░", cells-filled)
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

func renderHeaderBox(snap Snapshot, now time.Time, width int, color bool) []string {
	timeStr := "--:--:--"
	if ts, ok := ParseTimestampUTC(snap.GeneratedAtUTC, false); ok {
		timeStr = ts.Local().Format("15:04:05")
	}
	title := paint(color, ansiBoldCyn, "COLAB SLOTS & GPU FLEET")
	clockLabel := paint(color, ansiDim, timeStr)

	sum := snap.Summary
	slotsPart := fmt.Sprintf("%d/%d Ready", sum.ReadySlots, sum.TotalSlots)
	if sum.PendingSlots > 0 {
		slotsPart += fmt.Sprintf(" · %d Pending", sum.PendingSlots)
	}

	buildRow1 := func(wide bool, includeActiveWord bool) string {
		kvSep := "  "
		barSep := "  |  "
		gpuJoin := ", "
		if !wide {
			kvSep = " "
			barSep = " | "
			gpuJoin = ","
		}
		gpusText := fmt.Sprintf("%d", sum.TotalRentedGPUs)
		if includeActiveWord {
			gpusText += " Active"
		}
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
			gpusText += " (" + strings.Join(parts, gpuJoin) + ")"
		}
		if sum.ForeignGPUs > 0 {
			gpusText += " · " + paint(color, ansiBoldRed, fmt.Sprintf("%d Foreign [?]", sum.ForeignGPUs))
		}
		return fmt.Sprintf("%s%s%s%s%s%s%s",
			paint(color, ansiDim, "Slots"),
			kvSep,
			slotsPart,
			paint(color, ansiGray, barSep),
			paint(color, ansiDim, "GPUs"),
			kvSep,
			gpusText,
		)
	}
	row1 := buildRow1(true, true)
	if displayWidth(row1) > width-4 {
		row1 = buildRow1(false, true)
	}
	if displayWidth(row1) > width-4 {
		row1 = buildRow1(false, false)
	}

	var unitsPart string
	if sum.TotalComputeUnits != nil {
		unitsPart = formatFloatComma(*sum.TotalComputeUnits, 2) + " CU"
		if sum.TotalUsageRatePerHr != nil {
			rate := math.Abs(*sum.TotalUsageRatePerHr)
			if rate > 0 {
				unitsPart += fmt.Sprintf(" (-%s/hr)", formatFloatComma(rate, 2))
			} else {
				unitsPart += " (0.00/hr)"
			}
		}
	} else {
		unitsPart = paint(color, ansiDim, "offline · run --live")
	}

	var syncPart string
	switch {
	case snap.LiveProbed:
		syncPart = paint(color, ansiGreen, "live") + " · " + formatRelativeAge(now, now)
	case hasCachedUsage(snap):
		obsTS, ok := latestUsageObservedTime(snap)
		if !ok {
			obsTS = now
		}
		syncPart = paint(color, ansiYellow, "cache") + " · " + formatRelativeAge(now, obsTS)
	default:
		syncPart = paint(color, ansiDim, "offline") + " · " + formatRelativeAge(now, now)
	}

	row2 := fmt.Sprintf("%s  %s  %s  %s  %s",
		paint(color, ansiDim, "Units"),
		unitsPart,
		paint(color, ansiGray, "|"),
		paint(color, ansiDim, "Sync"),
		syncPart,
	)

	return []string{
		boxTop(title, clockLabel, width, color),
		boxRow(row1, width, color),
		boxRow(row2, width, color),
		boxBottom(width, color),
	}
}

func renderSlotState(authStatus string, color bool) string {
	switch authStatus {
	case "ready":
		return paint(color, ansiGreen, "● Ready")
	case "pending_auth":
		return paint(color, ansiYellow, "◌ Auth")
	default:
		return paint(color, ansiRed, "✕ Uncfg")
	}
}

func formatSlotGPUsCell(slot SlotInfo, color bool) string {
	var active []GPURental
	for _, g := range slot.GPUs {
		if g.IsActiveGPU() {
			active = append(active, g)
		}
	}
	if len(active) == 0 {
		return paint(color, ansiDim, "—")
	}
	counts := make(map[string]int)
	foreignCounts := make(map[string]int)
	var keys []string
	for _, g := range active {
		lbl := shortGPUBadgeName(g.GPUType)
		if counts[lbl] == 0 {
			keys = append(keys, lbl)
		}
		counts[lbl]++
		if g.IsForeign {
			foreignCounts[lbl]++
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		item := fmt.Sprintf("%d×%s", counts[k], k)
		if foreignCounts[k] > 0 {
			item += paint(color, ansiBoldRed, " [?]")
		}
		parts = append(parts, item)
	}
	return strings.Join(parts, ", ")
}

func renderSlotsTable(slots []SlotInfo, width int, color bool) []string {
	lines := []string{paint(color, ansiBold, "SLOTS")}
	if len(slots) == 0 {
		lines = append(lines, "  "+paint(color, ansiDim, "No Colab slots discovered."))
		return lines
	}

	hasActive := false
	for _, s := range slots {
		if s.Account != nil && s.Account.Active {
			hasActive = true
			break
		}
	}

	accountHeader := "ACCOUNT"
	if hasActive {
		accountHeader = "  ACCOUNT"
	}

	type slotRow struct {
		slot    string
		state   string
		account string
		tier    string
		balance string
		burn    string
		gpus    string
	}

	rows := make([]slotRow, 0, len(slots))
	wSlot := displayWidth("SLOT")
	wState := displayWidth("STATE")
	wAccount := displayWidth(accountHeader)
	wTier := displayWidth("TIER")
	wBalance := displayWidth("BALANCE")
	wBurn := displayWidth("BURN")
	wGPUs := displayWidth("GPUS")

	for _, s := range slots {
		email := strings.TrimSpace(s.Email)
		if email == "" && s.Account != nil {
			email = strings.TrimSpace(s.Account.Email)
		}
		if email == "" {
			email = "—"
		}
		var acctCell string
		if hasActive {
			if s.Account != nil && s.Account.Active {
				acctCell = paint(color, ansiBoldYel, "★ ") + paint(color, ansiBold, email)
			} else {
				acctCell = "  " + email
			}
		} else {
			acctCell = email
		}

		tierRaw := ""
		if s.Account != nil {
			tierRaw = s.Account.Tier
		}
		tierCell := compactTier(tierRaw)

		balCell := "—"
		if s.Usage.BalanceUnits != nil {
			balCell = formatFloatComma(*s.Usage.BalanceUnits, 2) + " CU"
		}
		burnCell := "—"
		if s.Usage.UsageRatePerHr != nil {
			burnCell = formatFloatComma(*s.Usage.UsageRatePerHr, 2) + "/hr"
		}

		r := slotRow{
			slot:    s.Slot,
			state:   renderSlotState(s.AuthStatus, color),
			account: acctCell,
			tier:    tierCell,
			balance: balCell,
			burn:    burnCell,
			gpus:    formatSlotGPUsCell(s, color),
		}
		rows = append(rows, r)

		wSlot = maxInt(wSlot, displayWidth(r.slot))
		wState = maxInt(wState, displayWidth(r.state))
		wAccount = maxInt(wAccount, displayWidth(r.account))
		wTier = maxInt(wTier, displayWidth(r.tier))
		wBalance = maxInt(wBalance, displayWidth(r.balance))
		wBurn = maxInt(wBurn, displayWidth(r.burn))
		wGPUs = maxInt(wGPUs, displayWidth(r.gpus))
	}

	gap := 2
	indent := "  "
	totalNeeded := func(g int, ind string) int {
		return len(ind) + wSlot + g + wState + g + wAccount + g + wTier + g + wBalance + g + wBurn + g + wGPUs
	}
	if totalNeeded(gap, indent) > width {
		gap = 1
		if totalNeeded(gap, indent) > width {
			indent = " "
		}
	}
	fixedOthers := len(indent) + wSlot + gap + wState + gap + wTier + gap + wBalance + gap + wBurn + gap + wGPUs + gap
	maxAcct := width - fixedOthers
	if maxAcct < 14 {
		maxAcct = 14
	}
	if wAccount > maxAcct {
		wAccount = maxAcct
	}

	sep := strings.Repeat(" ", gap)
	header := indent +
		padRight("SLOT", wSlot) + sep +
		padRight("STATE", wState) + sep +
		padRight(accountHeader, wAccount) + sep +
		padRight("TIER", wTier) + sep +
		padLeft("BALANCE", wBalance) + sep +
		padLeft("BURN", wBurn) + sep +
		padRight("GPUS", wGPUs)
	lines = append(lines, truncateWidth(paint(color, ansiDim, header), width))

	for _, r := range rows {
		line := indent +
			padRight(r.slot, wSlot) + sep +
			padRight(r.state, wState) + sep +
			padRight(r.account, wAccount) + sep +
			padRight(r.tier, wTier) + sep +
			padLeft(r.balance, wBalance) + sep +
			padLeft(r.burn, wBurn) + sep +
			padRight(r.gpus, wGPUs)
		lines = append(lines, truncateWidth(line, width))
	}
	return lines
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

func gpuLastActivityTimestamp(g GPURental) (time.Time, bool) {
	if ts, ok := ParseTimestampUTC(g.Load.LastActivityAtUTC, false); ok {
		return ts, true
	}
	if ts, ok := ParseTimestampUTC(g.LastExecAt, true); ok {
		return ts, true
	}
	if ts, ok := ParseTimestampUTC(g.Load.ObservedAtUTC, false); ok {
		return ts, true
	}
	return time.Time{}, false
}

func formatGPUBadge(g GPURental, now time.Time, color bool) string {
	if g.IsForeign {
		return paint(color, ansiBoldRed, "[FOREIGN ?]")
	}
	ageSuffix := ""
	if ts, ok := gpuLoadTimestamp(g); ok {
		ageSuffix = " · " + formatRelativeAge(now, ts)
	}
	switch strings.ToLower(strings.TrimSpace(g.Load.Status)) {
	case "busy":
		if g.Load.GPUUtilPct != nil {
			return paint(color, ansiBoldGrn, fmt.Sprintf("[BUSY %.0f%%]", *g.Load.GPUUtilPct))
		}
		return paint(color, ansiBoldGrn, "[BUSY]")
	case "warm":
		if g.Load.VRAMUsedMiB != nil {
			return paint(color, ansiBoldYel, fmt.Sprintf("[WARM · %.1fG]", *g.Load.VRAMUsedMiB/1024.0))
		}
		return paint(color, ansiBoldYel, "[WARM]")
	case "active":
		return paint(color, ansiGreen, "[ACTIVE"+ageSuffix+"]")
	case "idle":
		return paint(color, ansiCyan, "[IDLE"+ageSuffix+"]")
	case "stale":
		return paint(color, ansiYellow, "[STALE"+ageSuffix+"]")
	default:
		return paint(color, ansiDim, "[NO TELEMETRY]")
	}
}

func renderGPUCard(g GPURental, now time.Time, width int, color bool) []string {
	innerW := width - 4
	leftTitle := paint(color, ansiBold, g.Slot) + paint(color, ansiGray, " · ") + paint(color, ansiBoldCyn, shortGPUCardModel(g))
	session := strings.TrimSpace(g.SessionName)
	if session == "" {
		session = strings.TrimSpace(g.EndpointID)
	}
	badge := formatGPUBadge(g, now, color)

	// Row 1: GPU bar + VRAM bar + Temp (+ Power if present and fits)
	gpuKnown := g.Load.GPUUtilPct != nil
	var gpuPct float64
	gpuValStr := " --%"
	if gpuKnown {
		gpuPct = max(0.0, min(100.0, *g.Load.GPUUtilPct))
		gpuValStr = fmt.Sprintf("%3.0f%%", gpuPct)
	}
	gpuBar := renderBar(gpuPct, gpuKnown, 12)
	gpuSeg := fmt.Sprintf("%s  [%s] %s", paint(color, ansiDim, "GPU"), gpuBar, gpuValStr)

	vramKnown := g.Load.VRAMUsedMiB != nil && g.Load.VRAMTotalMiB != nil && *g.Load.VRAMTotalMiB > 0
	var vramPct float64
	vramValStr := " -- / -- GB"
	if vramKnown {
		vramUsed := max(0.0, *g.Load.VRAMUsedMiB)
		vramPct = (vramUsed / *g.Load.VRAMTotalMiB) * 100.0
		vramValStr = fmt.Sprintf("%4.1f / %.1f GB", vramUsed/1024.0, *g.Load.VRAMTotalMiB/1024.0)
	} else if g.Load.VRAMUsedMiB != nil {
		vramUsed := max(0.0, *g.Load.VRAMUsedMiB)
		vramValStr = fmt.Sprintf("%4.1f GB", vramUsed/1024.0)
	}
	vramBar := renderBar(vramPct, vramKnown, 12)
	vramSeg := fmt.Sprintf("%s [%s] %s", paint(color, ansiDim, "VRAM"), vramBar, vramValStr)

	tempStr := "--°C"
	if g.Load.TempC != nil {
		tempStr = fmt.Sprintf("%.0f°C", *g.Load.TempC)
	}
	tempSeg := fmt.Sprintf("%s %s", paint(color, ansiDim, "Temp"), tempStr)

	gap := "   "
	row1 := gpuSeg + gap + vramSeg + gap + tempSeg
	if displayWidth(row1) > innerW {
		gap = "  "
		row1 = gpuSeg + gap + vramSeg + gap + tempSeg
	}
	if g.Load.PowerW != nil {
		powerSeg := fmt.Sprintf("%s %.0fW", paint(color, ansiDim, "Power"), *g.Load.PowerW)
		candidate := row1 + gap + powerSeg
		if displayWidth(candidate) <= innerW {
			row1 = candidate
		}
	}

	// Row 2: Task <project> · <shared|locked> · <purpose>
	var taskParts []string
	if proj := sanitizeDisplayText(g.Project); proj != "" {
		taskParts = append(taskParts, proj)
	} else if g.IsForeign {
		taskParts = append(taskParts, "unregistered")
	}
	if pol := strings.TrimSpace(g.SharingPolicy); pol != "" {
		taskParts = append(taskParts, pol)
	}
	if purp := sanitizeDisplayText(g.Purpose); purp != "" {
		taskParts = append(taskParts, purp)
	}
	taskBody := "—"
	if len(taskParts) > 0 {
		taskBody = strings.Join(taskParts, " · ")
	}
	row2 := paint(color, ansiDim, "Task") + " " + taskBody

	// Row 3: Last <sanitized_activity> (<local HH:MM>, <relative age>) · <short_endpoint>
	act := sanitizeDisplayText(g.Load.LastActivity)
	if act == "" {
		act = sanitizeDisplayText(g.LastExecTarget)
	}
	if act == "" {
		act = "—"
	}
	timeMeta := ""
	if ts, ok := gpuLastActivityTimestamp(g); ok {
		timeMeta = fmt.Sprintf(" (%s, %s)", ts.Local().Format("15:04"), formatRelativeAge(now, ts))
	}
	epPart := ""
	if ep := shortenEndpoint(g.EndpointID); ep != "" {
		epPart = " · " + paint(color, ansiDim, ep)
	}
	row3 := paint(color, ansiDim, "Last") + " " + act + timeMeta + epPart

	return []string{
		boxCardTop(leftTitle, session, badge, width, color),
		boxRow(row1, width, color),
		boxRow(row2, width, color),
		boxRow(row3, width, color),
		boxBottom(width, color),
	}
}

func renderUnboundAccounts(unbound []AccountRef, width int, color bool) []string {
	if len(unbound) == 0 {
		return nil
	}
	lines := []string{paint(color, ansiBold, fmt.Sprintf("UNBOUND ACCOUNTS (%d)", len(unbound)))}
	items := make([]string, 0, len(unbound))
	for _, acc := range unbound {
		label := acc.Email
		if acc.Active {
			label = paint(color, ansiBoldYel, "★ ") + paint(color, ansiBold, acc.Email)
		}
		if tier := compactTier(acc.Tier); tier != "—" {
			label += paint(color, ansiDim, " ("+tier+")")
		}
		items = append(items, label)
	}

	cur := "  "
	for idx, item := range items {
		sep := ""
		if idx > 0 && cur != "  " {
			sep = "  ·  "
		}
		if cur != "  " && displayWidth(cur+sep+item) > width {
			lines = append(lines, truncateWidth(cur, width))
			cur = "  " + item
		} else {
			cur += sep + item
		}
	}
	if cur != "  " {
		lines = append(lines, truncateWidth(cur, width))
	}
	return lines
}

func renderAlertsSection(alerts []AlertItem, width int, color bool) []string {
	if len(alerts) == 0 {
		return nil
	}
	lines := []string{paint(color, ansiBold, fmt.Sprintf("ALERTS (%d)", len(alerts)))}
	for _, a := range alerts {
		slot := strings.TrimSpace(a.Slot)
		if slot == "" {
			slot = "fleet"
		}
		icon := "▲"
		msg := sanitizeDisplayText(a.Message)
		switch strings.ToLower(strings.TrimSpace(a.Level)) {
		case "error":
			icon = paint(color, ansiBoldRed, icon)
		case "warn":
			icon = paint(color, ansiBoldYel, icon)
		default:
			icon = paint(color, ansiCyan, icon)
		}
		line := fmt.Sprintf("  %s %s  %s", icon, padRight(slot, 8), msg)
		lines = append(lines, truncateWidth(line, width))
	}
	return lines
}

// RenderFull formats the complete Colab slots and rented GPU dashboard.
func RenderFull(snap Snapshot, color bool, width int) string {
	w := clampWidth(width)
	now := snapshotReferenceTime(snap)

	var lines []string
	lines = append(lines, renderHeaderBox(snap, now, w, color)...)
	lines = append(lines, "")
	lines = append(lines, renderSlotsTable(snap.Slots, w, color)...)
	lines = append(lines, "")
	lines = append(lines, paint(color, ansiBold, "RENTED GPUS & LIVE LOAD"))

	var activeGPUs []GPURental
	for _, s := range snap.Slots {
		for _, g := range s.GPUs {
			if g.IsActiveGPU() {
				activeGPUs = append(activeGPUs, g)
			}
		}
	}
	if len(activeGPUs) == 0 {
		lines = append(lines, "  "+paint(color, ansiDim, "No GPUs currently rented."))
	} else {
		for i, g := range activeGPUs {
			if i > 0 {
				lines = append(lines, "")
			}
			lines = append(lines, renderGPUCard(g, now, w, color)...)
		}
	}

	if unboundLines := renderUnboundAccounts(snap.Unbound, w, color); len(unboundLines) > 0 {
		lines = append(lines, "")
		lines = append(lines, unboundLines...)
	}
	if alertLines := renderAlertsSection(snap.Alerts, w, color); len(alertLines) > 0 {
		lines = append(lines, "")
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

	summaryRow := fmt.Sprintf("%s %d/%d Ready  %s  %s %d  %s  %s %d  %s %d",
		paint(color, ansiDim, "Slots"),
		report.Snapshot.Summary.ReadySlots,
		report.Snapshot.Summary.TotalSlots,
		paint(color, ansiGray, "|"),
		paint(color, ansiDim, "Checks"),
		len(report.Checks),
		paint(color, ansiGray, "|"),
		paint(color, ansiDim, "Errors"),
		report.Errors,
		paint(color, ansiDim, "Warnings"),
		report.Warnings,
	)

	lines := []string{
		boxTop(paint(color, ansiBoldCyn, "COLAB DOCTOR"), statusBadge, w, color),
		boxRow(summaryRow, w, color),
		boxBottom(w, color),
		"",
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
		line := fmt.Sprintf("  %s  %s  %s", tag, padRight(c.Name, wName), sanitizeDisplayText(c.Message))
		lines = append(lines, truncateWidth(line, w))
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
	slot := strings.TrimSpace(ev.Slot)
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
	w := clampWidth(width)
	base := strings.TrimRight(RenderFull(snap, color, w), "\n")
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
