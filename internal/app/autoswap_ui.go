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
	ascii         bool
	lang          string
	p             palette
	live          *inlineCardWriter
	waitActive    bool
	waitTotal     time.Duration
	waitMeta      waitCardMeta
	lastWaitText  string
	lastTrigger   string
	lastFamily    string
}

func isAutoSwapReducedMotion() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AGY_SWAP_REDUCED_MOTION"))) {
	case "1", "true", "yes", "on":
		return true
	}
	return os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb"
}

func newAutoSwapTransitionUI(w io.Writer, color bool) *autoSwapTransitionUI {
	return newAutoSwapTransitionUIWithLang(w, color, "en")
}

func newAutoSwapTransitionUIWithLang(w io.Writer, color bool, lang string) *autoSwapTransitionUI {
	useColor := color && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	reduced := isAutoSwapReducedMotion() || !writerTerminal(w)
	return &autoSwapTransitionUI{
		w:             w,
		color:         useColor,
		reducedMotion: reduced,
		ascii:         tuiUseASCII(os.Getenv),
		lang:          normalizeTUILanguage(lang),
		p:             makePalette(useColor),
		live:          newInlineCardWriter(w, !reduced),
	}
}

func (u *autoSwapTransitionUI) uiWidth() int {
	if u == nil {
		return 80
	}
	return resolveRunTUIWidth(u.w)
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

func renderAutoSwapStartCard(trigger, family string, p palette, width int, lang string, ascii bool) []string {
	reasonLabel := autoSwapReasonLabel(trigger)
	if fam := strings.TrimSpace(family); fam != "" {
		reasonLabel += " (" + titleWord(fam) + ")"
	}
	innerW := maxInt(18, width-3)
	labelW := minInt(12, maxInt(8, innerW/6))
	rows := []string{
		renderRunKVRow(p, tuiT(lang, "run_lbl_trigger"), p.Yellow+reasonLabel+p.Reset, labelW, innerW),
		renderRunKVRow(p, tuiT(lang, "run_lbl_status"), p.secondary()+tuiT(lang, "run_draining")+p.Reset, labelW, innerW),
	}
	return renderRunCard(p, runCardSpec{
		Title: tuiT(lang, "run_title_autoswap"),
		Tone:  runToneAccent,
		Rows:  rows,
		Width: width,
		Lang:  lang,
	}, ascii)
}

func formatAutoSwapBanner(trigger, family string, color bool) string {
	p := makePalette(color)
	lines := renderAutoSwapStartCard(trigger, family, p, 76, "en", tuiUseASCII(os.Getenv))
	return strings.Join(lines, "\n") + "\n"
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
	headline := runWaitStatusHeadline("en", status)
	line := fmt.Sprintf(
		"%s%s%s %swaiting %s%s (%s · %s) · Ctrl+C to stop",
		p.Yellow, rail, p.Reset,
		p.White, countdown, p.Reset,
		headline,
		status,
	)
	if inline {
		return "\r\x1b[2K" + line
	}
	return line + "\n"
}

func renderAutoSwapWaitCard(p palette, lang string, remaining, total time.Duration, status string, meta waitCardMeta, width int, ascii bool) []string {
	innerW := maxInt(18, width-3)
	labelW := minInt(12, maxInt(8, innerW/6))
	headline := runWaitStatusHeadline(lang, status)
	if r := strings.TrimSpace(meta.Reason); r != "" && !strings.EqualFold(r, headline) {
		headline += " · " + cleanText(r)
	}
	rows := renderRunKVWrappedRows(p, tuiT(lang, "run_lbl_reason"), headline, p.Yellow, labelW, innerW)
	if strings.TrimSpace(meta.AccountEmail) != "" {
		nextVal := p.White + cleanText(meta.AccountEmail) + p.Reset
		if t := strings.TrimSpace(meta.AccountTier); t != "" {
			nextVal += " " + p.muted() + "[" + cleanText(t) + "]" + p.Reset
		}
		if !meta.ResumeAt.IsZero() {
			nextVal += " " + p.muted() + "· ~" + meta.ResumeAt.Local().Format("15:04") + p.Reset
		}
		rows = append(rows, renderRunKVRow(p, tuiT(lang, "run_lbl_next"), nextVal, labelW, innerW))
	}
	if total > 0 {
		elapsed := total - remaining
		if elapsed < 0 {
			elapsed = 0
		}
		pct := float64(elapsed) / float64(total) * 100
		if pct > 100 {
			pct = 100
		}
		barW := minInt(22, maxInt(8, innerW-labelW-12))
		rows = append(rows, renderRunKVRow(p, tuiT(lang, "run_lbl_progress"), renderRunQuotaMeter(p, pct, true, barW), labelW, innerW))
	}
	return renderRunCard(p, runCardSpec{
		Title:    tuiT(lang, "run_title_waiting"),
		RightTag: formatWaitCountdown(remaining),
		Tone:     runToneWarn,
		Rows:     rows,
		Footer: []keyHint{
			{"[Ctrl+C]", tuiT(lang, "run_act_stop"), 5},
			{"[·]", tuiT(lang, "run_watching_pool"), 3},
		},
		Width: width,
		Lang:  lang,
	}, ascii)
}

func renderAutoSwapSwitchedLines(mode, targetEmail, tierLabel string, pct float64, known bool, elapsed time.Duration, brief handoffBriefResult, handoffMode string, color bool) string {
	p := makePalette(color)
	return renderAutoSwapSwitchedReceipt(mode, targetEmail, tierLabel, pct, known, elapsed, brief, handoffMode, p, 80, tuiUseASCII(os.Getenv))
}

func renderAutoSwapSwitchedReceipt(mode, targetEmail, tierLabel string, pct float64, known bool, elapsed time.Duration, brief handoffBriefResult, handoffMode string, p palette, width int, ascii bool) string {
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
		if p.Reset != "" {
			details = append(details, renderRunQuotaMeter(p, pct, true, 8))
		} else {
			details = append(details, fmt.Sprintf("%.0f%%", pct))
		}
	}
	headline := fmt.Sprintf("%s %s", actionWord, targetEmail)
	if len(details) > 0 {
		headline += " (" + strings.Join(details, " · ") + ")"
	}

	var sub string
	if handoffMode == "resume" || handoffMode == "relaunch" {
		sub = fmt.Sprintf("handoff=%s · relaunching (%.1fs)...", handoffMode, elapsed.Seconds())
	} else {
		kb := float64(len(brief.Markdown)) / 1024.0
		statusWord := "READY"
		if brief.ActiveWork {
			statusWord = "RESUME"
		}
		modeLabel := ""
		if handoffMode == "clean+checkpoint" {
			modeLabel = " (clean+checkpoint)"
		}
		sub = fmt.Sprintf("handoff %s%s · %d steps (%d active) · %d files · %.1f KB · %.1fs -> relaunching...",
			statusWord,
			modeLabel,
			brief.StepCount,
			brief.ActiveStepCount,
			brief.EditedFileCount,
			kb,
			elapsed.Seconds(),
		)
	}
	return renderRunReceipt(p, runToneSuccess, headline, []string{sub}, width, ascii)
}

func renderResumeFallbackNotice(targetEmail, reason string, brief handoffBriefResult, color bool) string {
	p := makePalette(color)
	kb := float64(len(brief.Markdown)) / 1024.0
	target := firstString(strings.TrimSpace(targetEmail), "current account")
	why := firstString(strings.TrimSpace(reason), "early exit before first turn")
	headline := fmt.Sprintf("clean fallback (%s)", why)
	detail := fmt.Sprintf("retrying %s with 2-tier brief (%.1f KB) -> relaunching...", target, kb)
	return renderRunReceipt(p, runToneAccent, headline, []string{detail}, 80, tuiUseASCII(os.Getenv))
}

func renderAutoSwapSkippedReceipt(p palette, lang, status, reason string, width int, ascii bool) string {
	innerW := maxInt(18, width-3)
	labelW := minInt(12, maxInt(8, innerW/6))
	title := runSkippedHeadline(lang, status)
	rows := []string{
		renderRunKVRow(p, tuiT(lang, "run_lbl_status"), p.Red+cleanText(status)+p.Reset, labelW, innerW),
	}
	if r := strings.TrimSpace(reason); r != "" {
		rows = append(rows, renderRunKVWrappedRows(p, tuiT(lang, "run_lbl_reason"), r, p.secondary(), labelW, innerW)...)
	}
	if rem := runSkippedRemediation(status); rem != "" {
		rows = append(rows, renderRunKVWrappedRows(p, tuiT(lang, "run_lbl_action"), rem, p.Yellow, labelW, innerW)...)
	}
	tone := runToneError
	if status == "manual_switch_pause" {
		tone = runToneWarn
	}
	lines := renderRunCard(p, runCardSpec{
		Title: title,
		Tone:  tone,
		Rows:  rows,
		Width: width,
		Lang:  lang,
	}, ascii)
	return strings.Join(lines, "\n") + "\n"
}

func formatAutoSwapCircuitOpenWarning(state AutoSwapState, color bool) string {
	if !state.CircuitOpen {
		return ""
	}
	p := makePalette(color)
	reason := firstString(state.CircuitReason, "safety halt")
	rows := []string{
		renderRunKVRow(p, "Status", p.Red+"! Auto-swap paused (circuit breaker OPEN)"+p.Reset, 8, 77),
	}
	rows = append(rows, renderRunKVWrappedRows(p, "Reason", reason, p.secondary(), 8, 77)...)
	rows = append(rows, renderRunKVWrappedRows(p, "Action", "run 'agy-swap auto-swap reset'", p.Yellow, 8, 77)...)
	lines := renderRunCard(p, runCardSpec{
		Title: "circuit breaker OPEN",
		Tone:  runToneError,
		Rows:  rows,
		Width: 80,
		Lang:  "en",
	}, tuiUseASCII(os.Getenv))
	return strings.Join(lines, "\n") + "\n"
}

func writeTerminalText(w io.Writer, text string) {
	if w == nil || text == "" {
		return
	}
	if writerTerminal(w) {
		text = strings.ReplaceAll(text, "\r\n", "\n")
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	_, _ = io.WriteString(w, text)
}

func (u *autoSwapTransitionUI) Start(trigger, family string) {
	if u == nil || u.w == nil {
		return
	}
	u.lastTrigger = trigger
	u.lastFamily = family
	u.waitTotal = 0
	u.waitMeta = waitCardMeta{}
	u.waitActive = false
	if u.reducedMotion {
		u.ClearWait()
		writeTerminalText(u.w, formatAutoSwapBanner(trigger, family, u.color))
		return
	}
	u.live.Render(renderAutoSwapStartCard(trigger, family, u.p, u.uiWidth(), u.lang, u.ascii))
}

func (u *autoSwapTransitionUI) UpdateWait(remaining time.Duration, status string) {
	u.UpdateWaitDetail(remaining, u.waitTotal, status, u.waitMeta)
}

func (u *autoSwapTransitionUI) UpdateWaitDetail(remaining, total time.Duration, status string, meta waitCardMeta) {
	if u == nil || u.w == nil {
		return
	}
	if total > 0 {
		u.waitTotal = total
	} else if u.waitTotal == 0 && remaining > 0 {
		u.waitTotal = remaining
	}
	if meta != (waitCardMeta{}) {
		u.waitMeta = meta
	}
	if u.reducedMotion {
		text := renderAutoSwapWaitLine(remaining, status, u.color, false)
		if text == u.lastWaitText {
			return
		}
		u.lastWaitText = text
		writeTerminalText(u.w, text)
		return
	}
	u.waitActive = true
	u.live.Render(renderAutoSwapWaitCard(u.p, u.lang, remaining, u.waitTotal, status, u.waitMeta, u.uiWidth(), u.ascii))
}

func (u *autoSwapTransitionUI) ClearWait() {
	if u == nil || u.w == nil {
		return
	}
	if u.live != nil {
		u.live.Clear()
	}
	u.waitActive = false
}

func (u *autoSwapTransitionUI) Switched(mode, targetEmail, tierLabel string, pct float64, known bool, elapsed time.Duration, brief handoffBriefResult, handoffMode string) {
	if u == nil || u.w == nil {
		return
	}
	u.waitActive = false
	receipt := renderAutoSwapSwitchedReceipt(mode, targetEmail, tierLabel, pct, known, elapsed, brief, handoffMode, u.p, u.uiWidth(), u.ascii)
	if u.live != nil {
		u.live.Commit(receipt)
		return
	}
	writeTerminalText(u.w, receipt)
}

func (u *autoSwapTransitionUI) ResumeFallback(targetEmail, reason string, brief handoffBriefResult) {
	if u == nil || u.w == nil {
		return
	}
	u.waitActive = false
	receipt := renderResumeFallbackNotice(targetEmail, reason, brief, u.color)
	if u.live != nil {
		u.live.Commit(receipt)
		return
	}
	writeTerminalText(u.w, receipt)
}

func (u *autoSwapTransitionUI) Skipped(status, reason string) {
	if u == nil || u.w == nil {
		return
	}
	u.waitActive = false
	card := renderAutoSwapSkippedReceipt(u.p, u.lang, status, reason, u.uiWidth(), u.ascii)
	if u.live != nil {
		u.live.Commit(card)
		return
	}
	writeTerminalText(u.w, card)
}

func (u *autoSwapTransitionUI) Notice(tone runCardTone, title, detail string) {
	if u == nil || u.w == nil {
		return
	}
	u.waitActive = false
	var details []string
	if strings.TrimSpace(detail) != "" {
		details = []string{detail}
	}
	receipt := renderRunReceipt(u.p, tone, title, details, u.uiWidth(), u.ascii)
	if u.live != nil {
		u.live.Commit(receipt)
		return
	}
	writeTerminalText(u.w, receipt)
}

func (a *Application) emitRuntimeNotice(s *runNowSession, tone runCardTone, title, detail string) {
	if s != nil && s.ui != nil {
		if a == nil || a.Err == nil || s.ui.w == a.Err {
			s.ui.Notice(tone, title, detail)
			return
		}
		s.ui.ClearWait()
	}
	if a == nil || a.Err == nil {
		return
	}
	var details []string
	if strings.TrimSpace(detail) != "" {
		details = []string{detail}
	}
	writeTerminalText(a.Err, renderRunReceipt(
		makePalette(a.color),
		tone,
		title,
		details,
		resolveRunTUIWidth(a.Err),
		tuiUseASCII(os.Getenv),
	))
}
