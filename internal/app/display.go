package app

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

type palette struct {
	Orange, Green, Blue, Red, Yellow, Cyan, Gray, DarkGray, White, Bold, Reset string
	SelectionBg                                                                string
	TrackBg                                                                    string
	// Track draws the empty part of a meter and SelectBg tints the selected
	// row in the same gray as the 256-colour fallback, so a terminal and the
	// website frames agree; both are visible on a dark terminal, unlike
	// DarkGray and SelectionBg.
	Track, SelectBg string
	// Backdrop is the one colour the screen behind a modal is redrawn in.
	Backdrop string
	// BarBg fills the header and footer bars; KeyBg is a key chip on them.
	BarBg, KeyBg string
	// PanelBg fills a quota card; BodyBg paints the body black.
	PanelBg, BodyBg string
	// Horizon v7 extended obsidian surface ramp and subtle accents.
	StatBg, WellBg                string
	BorderStrong                  string
	TextSecondary, TextMuted      string
	Tick, ArchLeft, Peak, Shimmer string
}

func (p palette) secondary() string {
	if p.TextSecondary != "" {
		return p.TextSecondary
	}
	return p.White
}

func (p palette) muted() string {
	if p.TextMuted != "" {
		return p.TextMuted
	}
	return p.Gray
}

func isTrueColorSupported() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	if override, set := parseEnvBool("AGY_SWAP_TRUECOLOR"); set {
		return override
	}
	ct := strings.ToLower(os.Getenv("COLORTERM"))
	if ct == "truecolor" || ct == "24bit" {
		return true
	}
	term := strings.ToLower(os.Getenv("TERM"))
	for _, token := range []string{"-direct", "ghostty", "alacritty", "kitty", "iterm", "wezterm", "foot", "rio", "contour"} {
		if strings.Contains(term, token) {
			return true
		}
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("TERM_PROGRAM"))) {
	case "iterm.app", "wezterm", "ghostty", "vscode", "warpterminal", "hyper", "tabby", "rio", "alacritty", "kitty", "mintty":
		return true
	}
	if os.Getenv("WT_SESSION") != "" || os.Getenv("KONSOLE_VERSION") != "" || isHerdrTerminal() {
		return true
	}
	if vte, err := strconv.Atoi(strings.TrimSpace(os.Getenv("VTE_VERSION"))); err == nil && vte >= 3600 {
		return true
	}
	return false
}

func makePalette(color bool) palette {
	if !color || os.Getenv("NO_COLOR") != "" {
		return palette{}
	}
	if isTrueColorSupported() {
		return palette{
			Orange:        "\x1b[38;2;255;137;26m",
			Green:         "\x1b[38;2;119;156;137m",
			Blue:          "\x1b[38;2;91;155;255m",
			Red:           "\x1b[38;2;189;126;122m",
			Yellow:        "\x1b[38;2;191;163;115m",
			Cyan:          "\x1b[38;2;91;155;255m",
			Gray:          "\x1b[38;2;136;149;176m",
			DarkGray:      "\x1b[38;2;52;62;87m",
			White:         "\x1b[38;2;243;246;252m",
			Bold:          "\x1b[1m",
			Reset:         "\x1b[0m",
			SelectionBg:   "\x1b[48;2;25;31;46m",
			TrackBg:       "\x1b[38;2;35;42;59m",
			WellBg:        "\x1b[48;2;8;10;15m",
			StatBg:        "\x1b[48;2;10;13;19m",
			BodyBg:        "\x1b[48;2;13;16;23m",
			BarBg:         "\x1b[48;2;19;23;34m",
			PanelBg:       "\x1b[48;2;19;23;34m",
			SelectBg:      "\x1b[48;2;25;31;46m",
			KeyBg:         "\x1b[48;2;35;42;59m",
			Track:         "\x1b[38;2;35;42;59m",
			BorderStrong:  "\x1b[38;2;52;62;87m",
			Backdrop:      "\x1b[38;2;68;78;99m",
			TextSecondary: "\x1b[38;2;180;191;212m",
			TextMuted:     "\x1b[38;2;123;136;163m",
			Tick:          "\x1b[38;2;75;86;110m",
			ArchLeft:      "\x1b[38;2;66;133;244m",
			Peak:          "\x1b[38;2;138;180;248m",
			Shimmer:       "\x1b[38;2;76;93;125m",
		}
	}
	return palette{
		Orange:        "\x1b[38;5;208m",
		Green:         "\x1b[38;5;108m",
		Blue:          "\x1b[38;5;75m",
		Red:           "\x1b[38;5;174m",
		Yellow:        "\x1b[38;5;179m",
		Cyan:          "\x1b[38;5;75m",
		Gray:          "\x1b[38;5;245m",
		DarkGray:      "\x1b[38;5;240m",
		White:         "\x1b[38;5;255m",
		Bold:          "\x1b[1m",
		Reset:         "\x1b[0m",
		SelectionBg:   "\x1b[48;5;235m",
		TrackBg:       "\x1b[38;5;238m",
		WellBg:        "\x1b[48;5;232m",
		StatBg:        "\x1b[48;5;232m",
		BodyBg:        "\x1b[48;5;233m",
		BarBg:         "\x1b[48;5;234m",
		PanelBg:       "\x1b[48;5;234m",
		SelectBg:      "\x1b[48;5;235m",
		KeyBg:         "\x1b[48;5;236m",
		Track:         "\x1b[38;5;238m",
		BorderStrong:  "\x1b[38;5;240m",
		Backdrop:      "\x1b[38;5;240m",
		TextSecondary: "\x1b[38;5;250m",
		TextMuted:     "\x1b[38;5;243m",
		Tick:          "\x1b[38;5;239m",
		ArchLeft:      "\x1b[38;5;33m",
		Peak:          "\x1b[38;5;111m",
		Shimmer:       "\x1b[38;5;60m",
	}
}

func formatDuration(seconds float64) string {
	minutes := int(math.Floor(seconds / 60))
	if minutes < 0 {
		minutes = 0
	}
	days := minutes / (24 * 60)
	minutes %= 24 * 60
	hours := minutes / 60
	minutes %= 60
	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, hours, minutes)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	return fmt.Sprintf("%dm", minutes)
}

var durationPattern = regexp.MustCompile(`^\s*(?:(\d+)\s*d)?\s*(?:(\d+)\s*h)?\s*(?:(\d+)\s*m)?\s*(?:(\d+)\s*s)?\s*$`)

func parseDuration(value string) (time.Duration, bool) {
	return parseDurationWithMax(value, maxLimitDuration)
}

func parseDurationWithMax(value string, maxDur time.Duration) (time.Duration, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if oneOf(value, "reset", "clear", "0", "none") {
		return 0, true
	}
	if value == "" {
		return 0, false
	}
	if allDigits(value) {
		return boundedDurationWithMax(value, time.Minute, maxDur)
	}
	match := durationPattern.FindStringSubmatch(value)
	if match == nil || strings.Join(match[1:], "") == "" {
		return 0, false
	}
	var total time.Duration
	for i, unit := range [4]time.Duration{24 * time.Hour, time.Hour, time.Minute, time.Second} {
		if match[i+1] == "" {
			continue
		}
		part, ok := boundedDurationWithMax(match[i+1], unit, maxDur)
		if !ok {
			return 0, false
		}
		total += part
	}
	return total, total <= maxDur
}

// boundedDurationWithMax converts a digit string of units, rejecting any count
// beyond maxDur before multiplying so oversized input cannot overflow and wrap.
func boundedDurationWithMax(digits string, unit, maxDur time.Duration) (time.Duration, bool) {
	var count int64
	if _, err := fmt.Sscan(digits, &count); err != nil || count < 0 || count > int64(maxDur/unit) {
		return 0, false
	}
	return time.Duration(count) * unit, true
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

type ActiveLimit struct {
	Remaining time.Duration
	Limit     map[string]any
}

func activeLimits(account Account, now time.Time) []ActiveLimit {
	var result []ActiveLimit
	for _, raw := range getMap(account["quota_limits"]) {
		limit := getMap(raw)
		reset, err := parseUTC(getString(limit, "reset_at"))
		if err != nil {
			continue
		}
		remaining := reset.Sub(now)
		if remaining > 0 {
			result = append(result, ActiveLimit{remaining, limit})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Remaining < result[j].Remaining })
	return result
}

func quotaGroups(account Account) []any {
	snapshot := getMap(account["quota_snapshot"])
	return getSlice(snapshot["groups"])
}

func quotaWait(account Account, now time.Time, family string) (time.Duration, bool) {
	groups := quotaGroups(account)
	if len(groups) == 0 {
		return 0, false
	}
	matched := false
	var maxWait time.Duration
	for _, raw := range groups {
		group := getMap(raw)
		if !poolInFamily(account, getString(group, "id"), family) {
			continue
		}
		matched = true
		for _, rb := range getSlice(group["buckets"]) {
			b := getMap(rb)
			f, _ := getFloat(b["remaining_fraction"])
			if !isPoolFractionUsedUp(f) {
				continue
			}
			reset, e := parseUTC(confirmedQuotaReset(b))
			if e == nil && reset.Sub(now) > maxWait {
				maxWait = max(0, reset.Sub(now))
			}
		}
	}
	return maxWait, matched
}

func tierBadge(account Account, p palette) string {
	info := resolveAccountTier(account)
	switch info.Class {
	case tierClassUnknown:
		return p.Gray + "Unknown" + p.Reset
	case tierClassFree:
		if info.Source == "manual" {
			return p.Gray + "Free (manual)" + p.Reset
		}
		return p.Gray + "Free" + p.Reset
	}
	if info.Source == "manual" {
		label := titleWord(strings.ToLower(info.Name))
		if info.Paid {
			return p.Orange + label + " (manual)" + p.Reset
		}
		return p.Gray + label + " (manual · non-paid)" + p.Reset
	}
	label := firstString(info.Name, accountTierBadgeForWidth(account, 8))
	if info.Paid {
		return p.Orange + label + p.Reset
	}
	if info.Trial {
		return p.Yellow + accountTierFullLabel(account) + p.Reset
	}
	if info.UnifiedFallback {
		return p.Yellow + label + " · unified" + p.Reset
	}
	return p.Gray + label + " · non-paid" + p.Reset
}

type quotaGroupHealth struct {
	id                  string
	label               string
	bucket              string
	fraction            float64
	reportedFraction    float64
	resetAt             time.Time
	found               bool
	cooldownActive      bool
	cooldownReason      string
	cooldownUntil       time.Time
	fiveHourResetPassed bool
	weeklyResetPassed   bool
	reboundedToWeekly   bool
	stale               bool
}

func quotaGroupHealths(account Account) []quotaGroupHealth {
	return quotaGroupHealthsAt(account, time.Time{})
}

func quotaGroupHealthsAt(account Account, now time.Time) []quotaGroupHealth {
	states := effectivePoolResetStates(account, now)
	result := make([]quotaGroupHealth, 0, len(states))
	for _, st := range states {
		result = append(result, quotaGroupHealth{
			id:                  st.ID,
			label:               st.Label,
			bucket:              st.limitingName,
			fraction:            st.Limiting.fraction,
			reportedFraction:    st.ReportedFraction,
			resetAt:             st.Limiting.resetAt,
			found:               true,
			cooldownActive:      st.CooldownActive,
			cooldownReason:      st.CooldownReason,
			cooldownUntil:       st.CooldownUntil,
			fiveHourResetPassed: st.FiveHourResetPassed,
			weeklyResetPassed:   st.WeeklyResetPassed,
			reboundedToWeekly:   st.ReboundedToWeekly,
			stale:               st.Stale,
		})
	}
	return result
}

func quotaGroupLabel(group map[string]any) string {
	switch strings.ToLower(cleanText(getString(group, "id"))) {
	case poolGemini:
		return "Gemini"
	case poolArgon:
		return "Argon"
	case poolThirdParty:
		return "Claude/GPT"
	}
	name := cleanText(getString(group, "name"))
	name = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(name, " Models"), " models"))
	return firstString(name, "Quota")
}

func quotaGroupIsLimited(group quotaGroupHealth) bool {
	return isPoolFractionUsedUp(group.fraction) || group.cooldownActive
}

func bestAvailableQuotaGroup(groups []quotaGroupHealth) (quotaGroupHealth, bool) {
	var best quotaGroupHealth
	found := false
	for _, group := range groups {
		if quotaGroupIsLimited(group) {
			continue
		}
		if !found || group.fraction > best.fraction {
			best, found = group, true
		}
	}
	return best, found
}

func limitedQuotaGroupLabels(groups []quotaGroupHealth) []string {
	labels := make([]string, 0, len(groups))
	for _, group := range groups {
		if quotaGroupIsLimited(group) {
			labels = append(labels, group.label)
		}
	}
	return labels
}

func accountDisabledModelsNote(account Account, limit int) string {
	catalog, _, ok := storedModelCatalog(account)
	if !ok {
		return ""
	}
	raw := getSlice(catalog["disabled"])
	if len(raw) == 0 {
		return ""
	}
	short := make([]string, 0, len(raw))
	total := 0
	for _, item := range raw {
		id, ok := item.(string)
		if !ok || id == "" {
			continue
		}
		total++
		if limit <= 0 || len(short) < limit {
			short = append(short, shortCatalogModelName(id))
		}
	}
	if len(short) == 0 {
		return ""
	}
	text := "no " + strings.Join(short, ", ")
	if extra := total - len(short); extra > 0 {
		text += fmt.Sprintf(" +%d", extra)
	}
	return text
}

func shortCatalogModelName(id string) string {
	id = strings.TrimSpace(strings.ToLower(id))
	for _, prefix := range []string{"gemini-4-", "gemini-3-", "gemini-", "claude-"} {
		if trimmed, ok := strings.CutPrefix(id, prefix); ok && trimmed != "" {
			return trimmed
		}
	}
	return id
}

func accountStatus(account Account, p palette, now time.Time) string {
	tier := tierBadge(account, p)
	protectedTag := ""
	if accountIsProtected(account) {
		protectedTag = " · " + p.Cyan + "Protected" + p.Reset
	}
	disabledTag := ""
	if note := accountPositiveModelSummary(account); note != "" {
		disabledTag = " · " + p.Gray + note + p.Reset
	} else if note := accountDisabledModelsNote(account, 4); note != "" {
		disabledTag = " · " + p.Gray + note + p.Reset
	}
	if elig, ok := accountEligibility(account); ok {
		if elig.Suspended {
			return fmt.Sprintf("[%s] %sSuspended (ToS)%s · excluded from rotation%s", tier, p.Red, p.Reset, protectedTag)
		}
		return fmt.Sprintf("[%s] %sVerification required%s · agy-swap verify %s%s", tier, p.Yellow, p.Reset, getString(account, "email"), protectedTag)
	}
	if accountTokenReauthRequired(account) {
		return fmt.Sprintf("[%s] %sSign in required%s%s", tier, p.Red, p.Reset, protectedTag)
	}
	if unverifiedPlanQuota(account) {
		return fmt.Sprintf("[%s] %sQuota unverified%s%s", tier, p.Yellow, p.Reset, protectedTag)
	}
	if snapshot := getMap(account["quota_snapshot"]); snapshot != nil {
		if observed, err := parseUTC(getString(snapshot, "observed_at")); err == nil && observed.After(now.Add(quotaFutureTolerance)) {
			return fmt.Sprintf("[%s] Quota needs refresh%s", tier, protectedTag)
		}
	}
	groups := quotaGroupHealthsAt(account, now)
	if best, ok := bestAvailableQuotaGroup(groups); ok {
		color := p.Green
		if best.fraction <= .1 {
			color = p.Red
		} else if best.fraction <= .3 {
			color = p.Yellow
		}
		status := fmt.Sprintf("[%s] %sReady%s · %s %.2f%% available", tier, color, p.Reset, best.label, best.fraction*100)
		if limited := limitedQuotaGroupLabels(groups); len(limited) > 0 {
			status += " · " + strings.Join(limited, "/") + " limited"
		}
		return status + disabledTag + protectedTag
	}
	if len(groups) > 0 {
		effResetFor := func(g quotaGroupHealth) time.Time {
			if g.cooldownActive && !g.cooldownUntil.IsZero() && !isPoolFractionUsedUp(g.reportedFraction) {
				return g.cooldownUntil
			}
			r := g.resetAt
			if g.cooldownActive && !g.cooldownUntil.IsZero() && (r.IsZero() || g.cooldownUntil.After(r)) {
				r = g.cooldownUntil
			}
			return r
		}
		limited := groups[0]
		limReset := effResetFor(limited)
		for _, group := range groups[1:] {
			candReset := effResetFor(group)
			if !candReset.IsZero() && (limReset.IsZero() || candReset.Before(limReset)) {
				limited = group
				limReset = candReset
			}
		}
		reset := ""
		if !limReset.IsZero() && limReset.After(now) {
			if limited.cooldownActive && limited.cooldownReason != "" && (!isPoolFractionUsedUp(limited.reportedFraction) || limited.cooldownUntil.After(limited.resetAt)) {
				reset = fmt.Sprintf(" · %s · resets in %s", cooldownReasonLabel(limited.cooldownReason), formatDuration(limReset.Sub(now).Seconds()))
			} else {
				reset = fmt.Sprintf(" · %s resets in %s", limited.bucket, formatDuration(limReset.Sub(now).Seconds()))
			}
		} else if limited.weeklyResetPassed || limited.fiveHourResetPassed {
			reset = " · reset passed"
		}
		return fmt.Sprintf("[%s] %sLimited%s%s%s%s", tier, p.Red, p.Reset, reset, disabledTag, protectedTag)
	}
	limits := activeLimits(account, now)
	if len(limits) > 0 {
		parts := make([]string, 0, len(limits))
		for _, l := range limits {
			parts = append(parts, fmt.Sprintf("%s! %s (%s)%s", p.Red, getString(l.Limit, "model"), formatDuration(l.Remaining.Seconds()), p.Reset))
		}
		return "[" + tier + "] " + strings.Join(parts, " ") + protectedTag
	}
	return fmt.Sprintf("[%s] %sUsage unavailable · no recent cooldown error%s%s", tier, p.Gray, p.Reset, protectedTag)
}

var fractionalBlocks = []string{"", "▏", "▎", "▍", "▌", "▋", "▊", "▉"}

func renderFractionalBar(fraction float64, width int, filledColor, emptyColor, reset string) string {
	width = maxInt(1, width)
	fraction = max(0, min(1, fraction))
	total := fraction * float64(width)
	full := int(math.Floor(total))
	if full >= width {
		return filledColor + strings.Repeat("█", width) + reset
	}
	fracIndex := int(math.Round((total - float64(full)) * 8))
	if fracIndex >= 8 {
		full++
		fracIndex = 0
	}
	if full >= width {
		return filledColor + strings.Repeat("█", width) + reset
	}

	var sb strings.Builder
	if full > 0 {
		sb.WriteString(filledColor)
		sb.WriteString(strings.Repeat("█", full))
	}
	if fracIndex > 0 && full < width {
		sb.WriteString(filledColor)
		sb.WriteString(fractionalBlocks[fracIndex])
		full++
	}
	if remaining := width - full; remaining > 0 {
		sb.WriteString(emptyColor)
		sb.WriteString(strings.Repeat("░", remaining))
	}
	sb.WriteString(reset)
	return sb.String()
}

func quotaBucketLabel(bucket map[string]any) string {
	switch getString(bucket, "window") {
	case "weekly":
		return "Weekly"
	case "5h":
		return "5-Hour"
	default:
		return getString(bucket, "name")
	}
}

func formatQuotaBar(bucket map[string]any, p palette, now time.Time, width int) string {
	fraction, _ := getFloat(bucket["remaining_fraction"])
	fraction = max(0, min(1, fraction))
	color := p.Green
	if fraction <= .1 {
		color = p.Red
	} else if fraction <= .3 {
		color = p.Yellow
	}
	bar := renderFractionalBar(fraction, width, color, p.DarkGray, p.Reset)
	reset := ""
	if at, err := parseUTC(getString(bucket, "reset_at")); err == nil {
		remaining := at.Sub(now)
		if remaining > 0 {
			reset = " · resets in " + formatDuration(remaining.Seconds())
		} else {
			reset = " · refresh due"
		}
		reset += " (" + at.In(now.Location()).Format("Mon 02 Jan 15:04 -0700") + ")"
		if est, _ := bucket["reset_estimated"].(bool); est {
			reset += " (est.)"
		}
	}
	return fmt.Sprintf("[%s] %6.2f%% remaining%s", bar, fraction*100, reset)
}

// formatQuotaBarResponsive keeps the value and reset window visible when a
// stacked/compact detail pane cannot fit the full desktop copy. The bar is
// still rendered with the same palette and fraction; only the copy gets
// progressively shorter.
func formatQuotaBarResponsive(bucket map[string]any, p palette, now time.Time, width, maxWidth int) string {
	width = maxInt(1, width)
	maxWidth = maxInt(1, maxWidth)
	fraction, _ := getFloat(bucket["remaining_fraction"])
	fraction = max(0, min(1, fraction))
	color := p.Green
	if fraction <= .1 {
		color = p.Red
	} else if fraction <= .3 {
		color = p.Yellow
	}
	bar := renderFractionalBar(fraction, width, color, p.DarkGray, p.Reset)
	remaining := ""
	if at, err := parseUTC(getString(bucket, "reset_at")); err == nil {
		if left := at.Sub(now); left > 0 {
			remaining = formatDuration(left.Seconds())
		} else {
			remaining = "due"
		}
	}
	full := fmt.Sprintf("[%s] %.2f%% remaining", bar, fraction*100)
	if remaining != "" {
		full += " · resets in " + remaining
		if bucket["reset_estimated"] == true {
			full += " (est.)"
			remaining = "~" + remaining
		}
	}
	if visibleWidth(full) <= maxWidth {
		return full
	}
	if remaining != "" {
		// Narrow frames keep the reset window by giving up the decimal and
		// then the minutes before they give up the window itself.
		fields := strings.Fields(remaining)
		short := remaining
		if len(fields) > 2 {
			short = strings.Join(fields[:2], " ")
		}
		for _, candidate := range []string{
			fmt.Sprintf("[%s] %.1f%% · %s", bar, fraction*100, short),
			fmt.Sprintf("[%s] %.0f%% · %s", bar, fraction*100, short),
			fmt.Sprintf("[%s] %.0f%% · %s", bar, fraction*100, fields[0]),
		} {
			if visibleWidth(candidate) <= maxWidth {
				return candidate
			}
		}
	}
	return fmt.Sprintf("[%s] %.0f%%", bar, fraction*100)
}

func formatCooldownBar(limit map[string]any, p palette, now time.Time, width int) string {
	observed, e1 := parseUTC(getString(limit, "observed_at"))
	reset, e2 := parseUTC(getString(limit, "reset_at"))
	if e1 != nil || e2 != nil || !reset.After(observed) {
		return ""
	}
	ratio := max(0, min(1, reset.Sub(now).Seconds()/reset.Sub(observed).Seconds()))
	bar := renderFractionalBar(ratio, width, p.Red, p.DarkGray, p.Reset)
	return fmt.Sprintf("[%s] %.1f%% time left", bar, ratio*100)
}

func avatar(name, email string, color bool) string {
	parts := strings.Fields(cleanText(name))
	initials := "GU"
	switch {
	case len(parts) >= 2:
		initials = strings.ToUpper(firstRune(parts[0]) + firstRune(parts[1]))
	case len(parts) == 1:
		r := []rune(parts[0])
		if len(r) > 2 {
			r = r[:2]
		}
		initials = strings.ToUpper(string(r))
	default:
		if r := []rune(cleanText(email)); len(r) >= 2 {
			initials = strings.ToUpper(string(r[:2]))
		}
	}
	label := "[" + initials + "]"
	if !color || os.Getenv("NO_COLOR") != "" {
		return label
	}
	colors := []int{166, 172, 64, 71, 133, 167, 31, 68}
	sum := 0
	for _, b := range []byte(email) {
		sum += int(b)
	}
	// Keep the avatar ASCII-shaped. Background-color blocks are attractive in
	// some terminals but are captured as replacement glyphs or bleed into the
	// next column in others, which makes the TUI table look corrupted.
	return fmt.Sprintf("\x1b[38;5;%dm\x1b[1m%s\x1b[0m", colors[sum%len(colors)], label)
}

func firstRune(s string) string {
	for _, r := range s {
		return string(r)
	}
	return ""
}

var ansiPattern = regexp.MustCompile(`\x1B(?:[@-Z\\-_]|\[[0-?]*[ -/]*[@-~])`)

// ansiPrefixLen recognizes the same escape grammar as ansiPattern without scanning
// or allocating the rest of a terminal row.
// stripEscapes is s without its escape sequences.
func stripEscapes(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		if size := ansiPrefixLen(s); size > 0 {
			s = s[size:]
			continue
		}
		b.WriteByte(s[0])
		s = s[1:]
	}
	return b.String()
}

func ansiPrefixLen(s string) int {
	if len(s) < 2 || s[0] != '\x1b' {
		return 0
	}
	c := s[1]
	if c >= '@' && c <= 'Z' || c >= '\\' && c <= '_' {
		return 2
	}
	if c != '[' {
		return 0
	}
	i := 2
	for i < len(s) && s[i] >= '0' && s[i] <= '?' {
		i++
	}
	for i < len(s) && s[i] >= ' ' && s[i] <= '/' {
		i++
	}
	if i < len(s) && s[i] >= '@' && s[i] <= '~' {
		return i + 1
	}
	return 0
}

func terminalRuneWidth(r rune) int {
	if r < utf8.RuneSelf {
		return 1
	}
	if unicode.Is(unicode.Mn, r) {
		return 0
	}
	if isWide(r) {
		return 2
	}
	return 1
}

func visibleWidth(s string) int {
	n := 0
	for len(s) > 0 {
		if s[0] == '\x1b' {
			if size := ansiPrefixLen(s); size > 0 {
				s = s[size:]
				continue
			}
		}
		if s[0] < utf8.RuneSelf {
			n++
			s = s[1:]
			continue
		}
		r, size := utf8.DecodeRuneInString(s)
		n += terminalRuneWidth(r)
		s = s[size:]
	}
	return n
}
func isWide(r rune) bool {
	return r >= 0x1100 && (r <= 0x115f || r == 0x2329 || r == 0x232a || r >= 0x2e80 && r <= 0xa4cf || r >= 0xac00 && r <= 0xd7a3 || r >= 0xf900 && r <= 0xfaff || r >= 0xfe10 && r <= 0xfe19 || r >= 0xfe30 && r <= 0xfe6f || r >= 0xff00 && r <= 0xff60 || r >= 0xffe0 && r <= 0xffe6 || r >= 0x1f300)
}
func truncateVisible(s string, width int, p palette) string {
	if width <= 0 {
		return ""
	}
	if visibleWidth(s) <= width {
		return s
	}
	var b strings.Builder
	used := 0
	limit := maxInt(0, width-1)
	for len(s) > 0 {
		if s[0] == '\x1b' {
			if size := ansiPrefixLen(s); size > 0 {
				b.WriteString(s[:size])
				s = s[size:]
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s)
		if size == 0 {
			break
		}
		w := terminalRuneWidth(r)
		if w == 0 {
			if used > 0 {
				b.WriteString(s[:size])
			}
			s = s[size:]
			continue
		}
		if used+w > limit {
			break
		}
		b.WriteString(s[:size])
		used += w
		s = s[size:]
	}
	return b.String() + "…" + p.Reset
}

// titleWord upper-cases the first letter of each word the way the deprecated
// strings.Title did: a word starts after any character that is not a letter,
// digit, underscore, or apostrophe.
func titleWord(value string) string {
	prev := ' '
	return strings.Map(func(r rune) rune {
		start := !unicode.IsLetter(prev) && !unicode.IsDigit(prev) && prev != '_' && prev != '\''
		prev = r
		if start {
			return unicode.ToTitle(r)
		}
		return r
	}, value)
}
