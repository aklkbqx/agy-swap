package app

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type autoSwapTransitionUI struct {
	w             io.Writer
	color         bool
	reducedMotion bool
	p             palette
	waitActive    bool
	lastWaitText  string
}

func isAutoSwapReducedMotion() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AGY_SWAP_REDUCED_MOTION"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb"
}

func newAutoSwapTransitionUI(w io.Writer, color bool) *autoSwapTransitionUI {
	useColor := color && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	reduced := isAutoSwapReducedMotion() || !writerTerminal(w)
	return &autoSwapTransitionUI{
		w:             w,
		color:         useColor,
		reducedMotion: reduced,
		p:             makePalette(useColor),
	}
}

func operatorRailGlyph(color bool) string {
	if color {
		return "┃"
	}
	return "|"
}

const proactiveLowQuotaTrigger = "proactive_low_quota"

// autoSwapReasonLabel names the error class that stopped the session.
func autoSwapReasonLabel(trigger string) string {
	if trigger == proactiveLowQuotaTrigger {
		return "Low quota"
	}
	switch agyErrorClass(trigger) {
	case agyErrClassAuth:
		return "Session expired"
	case agyErrClassRateLimit:
		return "Rate limited"
	case agyErrClassModelUnavailable:
		return "Model unavailable"
	case agyErrClassPermission:
		return "Permission denied"
	case agyErrClassVerify:
		return "Verification required"
	case agyErrClassTOS:
		return "Terms of service violation"
	case agyErrClassTransient:
		return "Upstream error"
	case agyErrClassUnknown:
		return "Agent error"
	case agyErrClassNotProvisioned:
		return "Not provisioned"
	case agyErrClassProactive:
		return "Low quota, compacted"
	case agyErrClassAuthMismatch:
		return "Account mismatch"
	case agyErrClassManualSwitch:
		return "Manual account switch"
	}
	return "Quota reached"
}

func formatAutoSwapBanner(trigger, family string, color bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	reasonLabel := autoSwapReasonLabel(trigger)
	if fam := strings.TrimSpace(family); fam != "" {
		reasonLabel += " (" + titleWord(fam) + ")"
	}
	return fmt.Sprintf(
		"%s%s%s %sagy-swap%s %s· auto-swap%s\n%s%s%s %s%s%s · draining session...\n",
		p.Orange, rail, p.Reset,
		p.Bold+p.White, p.Reset,
		p.Gray, p.Reset,
		p.Blue, rail, p.Reset,
		p.Yellow, reasonLabel, p.Reset,
	)
}

func formatWaitCountdown(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	sec := int((d + time.Second - 1) / time.Second)
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%dh %02dm %02ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func renderAutoSwapWaitLine(remaining time.Duration, status string, color bool, inline bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	countdown := formatWaitCountdown(remaining)
	line := fmt.Sprintf(
		"%s%s%s %swaiting %s%s (%s) · Ctrl+C to stop",
		p.Yellow, rail, p.Reset,
		p.White, countdown, p.Reset,
		status,
	)
	if inline {
		return "\r\x1b[2K" + line
	}
	return line + "\n"
}

func renderAutoSwapSwitchedLines(mode, targetEmail, tierLabel string, pct float64, known bool, elapsed time.Duration, brief handoffBriefResult, handoffMode string, color bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)

	actionWord := "switched to"
	switch mode {
	case "adopted":
		actionWord = "adopted"
	case "refreshed":
		actionWord = "refreshed session"
	case "retried":
		actionWord = "restarted on"
	case "restored":
		actionWord = "restored session"
	case "model_switched":
		actionWord = "switched model on"
	}

	details := make([]string, 0, 2)
	if strings.TrimSpace(tierLabel) != "" {
		details = append(details, tierLabel)
	}
	if known {
		details = append(details, fmt.Sprintf("%.0f%%", pct))
	}
	suffix := ""
	if len(details) > 0 {
		suffix = " (" + strings.Join(details, " · ") + ")"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s%s%s %s%s %s%s%s\n",
		p.Green, rail, p.Reset,
		p.Green, actionWord, targetEmail, p.Reset,
		suffix,
	)
	if handoffMode == "resume" || handoffMode == "relaunch" {
		fmt.Fprintf(&b, "%s%s%s handoff=%s · relaunching (%.1fs)...\n",
			p.Blue, rail, p.Reset,
			handoffMode,
			elapsed.Seconds(),
		)
		return b.String()
	}

	kb := float64(len(brief.Markdown)) / 1024.0
	statusWord := "READY"
	if brief.ActiveWork {
		statusWord = "RESUME"
	}
	modeLabel := ""
	if handoffMode == "clean+checkpoint" {
		modeLabel = " (clean+checkpoint)"
	}
	fmt.Fprintf(&b, "%s%s%s handoff %s%s · %d steps (%d active) · %d files · %.1f KB · %.1fs -> relaunching...\n",
		p.Blue, rail, p.Reset,
		statusWord,
		modeLabel,
		brief.StepCount,
		brief.ActiveStepCount,
		brief.EditedFileCount,
		kb,
		elapsed.Seconds(),
	)
	return b.String()
}

func renderResumeFallbackNotice(targetEmail, reason string, brief handoffBriefResult, color bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	kb := float64(len(brief.Markdown)) / 1024.0
	target := firstString(strings.TrimSpace(targetEmail), "current account")
	why := firstString(strings.TrimSpace(reason), "early exit before first turn")
	return fmt.Sprintf(
		"%s%s%s %sagy-swap%s %s· clean fallback%s\n%s%s%s %sresumed session failed (%s)%s · retrying %s with 2-tier brief (%.1f KB) -> relaunching...\n",
		p.Orange, rail, p.Reset,
		p.Bold+p.White, p.Reset,
		p.Gray, p.Reset,
		p.Blue, rail, p.Reset,
		p.Yellow, why, p.Reset,
		target,
		kb,
	)
}

func renderAutoSwapSkippedLine(status, reason string, color bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	return fmt.Sprintf("%s%s%s %sagy-swap: auto-swap skipped (%s): %s%s\n",
		p.Red, rail, p.Reset,
		p.Red, status, reason, p.Reset,
	)
}

func formatAutoSwapCircuitOpenWarning(state AutoSwapState, color bool) string {
	if !state.CircuitOpen {
		return ""
	}
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	reason := firstString(state.CircuitReason, "safety halt")
	return fmt.Sprintf("%s%s%s %s! Auto-swap paused (circuit breaker OPEN: %s)%s · run 'agy-swap auto-swap reset'\n",
		p.Red, rail, p.Reset,
		p.Red, reason, p.Reset,
	)
}

func (u *autoSwapTransitionUI) Start(trigger, family string) {
	if u == nil || u.w == nil {
		return
	}
	u.ClearWait()
	_, _ = io.WriteString(u.w, formatAutoSwapBanner(trigger, family, u.color))
}

func (u *autoSwapTransitionUI) UpdateWait(remaining time.Duration, status string) {
	if u == nil || u.w == nil {
		return
	}
	inline := !u.reducedMotion
	text := renderAutoSwapWaitLine(remaining, status, u.color, inline)
	if !inline {
		if text == u.lastWaitText {
			return
		}
		u.lastWaitText = text
	}
	u.waitActive = inline
	_, _ = io.WriteString(u.w, text)
}

func (u *autoSwapTransitionUI) ClearWait() {
	if u == nil || u.w == nil || !u.waitActive {
		return
	}
	_, _ = io.WriteString(u.w, "\r\x1b[2K")
	u.waitActive = false
}

func (u *autoSwapTransitionUI) Switched(mode, targetEmail, tierLabel string, pct float64, known bool, elapsed time.Duration, brief handoffBriefResult, handoffMode string) {
	if u == nil || u.w == nil {
		return
	}
	u.ClearWait()
	_, _ = io.WriteString(u.w, renderAutoSwapSwitchedLines(mode, targetEmail, tierLabel, pct, known, elapsed, brief, handoffMode, u.color))
}

func (u *autoSwapTransitionUI) ResumeFallback(targetEmail, reason string, brief handoffBriefResult) {
	if u == nil || u.w == nil {
		return
	}
	u.ClearWait()
	_, _ = io.WriteString(u.w, renderResumeFallbackNotice(targetEmail, reason, brief, u.color))
}

func (u *autoSwapTransitionUI) Skipped(status, reason string) {
	if u == nil || u.w == nil {
		return
	}
	u.ClearWait()
	_, _ = io.WriteString(u.w, renderAutoSwapSkippedLine(status, reason, u.color))
}
