package app

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// handoffModeState tracks sticky CLI/slash-command execution modes and detected
// user language across compaction checkpoints and account swaps.
type handoffModeState struct {
	PlanModeActive     bool     `json:"plan_mode_active"`
	ActiveSlashModes   []string `json:"active_slash_modes,omitempty"`
	UserLanguage       string   `json:"user_language,omitempty"`
	LastRealUserPrompt string   `json:"last_real_user_prompt,omitempty"`
}

func (s handoffModeState) hasSlashMode(mode string) bool {
	target := lowerASCII(strings.TrimSpace(mode))
	if target == "" {
		return false
	}
	for _, existing := range s.ActiveSlashModes {
		if lowerASCII(strings.TrimSpace(existing)) == target {
			return true
		}
	}
	return false
}

func (s handoffModeState) clone() handoffModeState {
	out := s
	if len(s.ActiveSlashModes) > 0 {
		out.ActiveSlashModes = append([]string(nil), s.ActiveSlashModes...)
	}
	return out
}

func (s *handoffModeState) addSlashMode(mode string) {
	if s == nil {
		return
	}
	norm := lowerASCII(strings.TrimSpace(mode))
	if norm == "" || s.hasSlashMode(norm) {
		return
	}
	s.ActiveSlashModes = append(s.ActiveSlashModes, norm)
}

func isSupportedSlashModeToken(tok string) bool {
	switch lowerASCII(tok) {
	case "/goal", "/boost", "/swarm", "/plan", "/planning", "/fast", "/teamwork":
		return true
	default:
		return false
	}
}

func isPaidOnlySlashMode(mode string) bool {
	switch lowerASCII(strings.TrimSpace(mode)) {
	case "/swarm", "/teamwork", "/boost":
		return true
	default:
		return false
	}
}

// detectSlashCommandToken detects leading slash mode tokens (/goal, /boost,
// /swarm, /plan, /planning, /fast, /teamwork) from real user input while
// ignoring synthetic auto-swap relaunch prompts.
func detectSlashCommandToken(text string) []string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || isSyntheticAutoSwapPrompt(trimmed) {
		return nil
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return nil
	}
	seen := make(map[string]bool, 4)
	var found []string
	for _, field := range fields {
		norm := lowerASCII(field)
		if !isSupportedSlashModeToken(norm) {
			break
		}
		if !seen[norm] {
			seen[norm] = true
			found = append(found, norm)
		}
	}
	return found
}

// stripLeadingSlashModeTokens returns the remaining user prompt body after
// removing leading supported slash mode commands.
func stripLeadingSlashModeTokens(text string) string {
	rest := strings.TrimSpace(text)
	for rest != "" {
		idx := strings.IndexAny(rest, " \t\r\n")
		tok := rest
		if idx >= 0 {
			tok = rest[:idx]
		}
		if !isSupportedSlashModeToken(tok) {
			break
		}
		if idx < 0 {
			return ""
		}
		rest = strings.TrimSpace(rest[idx+1:])
	}
	return rest
}

// updateModeStateFromText updates sticky mode flags and last real user prompt
// from a real user utterance, ignoring synthetic auto-swap prompts.
func updateModeStateFromText(state *handoffModeState, text string) {
	if state == nil {
		return
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || isSyntheticAutoSwapPrompt(trimmed) {
		return
	}
	tokens := detectSlashCommandToken(trimmed)
	for _, tok := range tokens {
		switch tok {
		case "/plan", "/planning":
			state.PlanModeActive = true
		case "/fast":
			state.PlanModeActive = false
		case "/goal", "/boost", "/swarm", "/teamwork":
			state.addSlashMode(tok)
		}
	}
	// Preserve the last substantive user prompt when the user types only a
	// bare mode toggle such as "/plan" or "/fast".
	if body := stripLeadingSlashModeTokens(trimmed); body != "" {
		state.LastRealUserPrompt = truncateRunes(trimmed, maxHandoffTurnRunes)
	}
}

// updateModeStateFromScan replays real user turns, sticky plan-mode state, and
// detected language from a transcript scan onto state.
func updateModeStateFromScan(state *handoffModeState, scan *handoffTranscriptScan) {
	if state == nil || scan == nil {
		return
	}
	for _, t := range scan.turns {
		if t.role != "user" {
			continue
		}
		updateModeStateFromText(state, t.text)
	}
	switch {
	case scan.planModeExplicit:
		state.PlanModeActive = scan.planModeActive
	case scan.planModeActive:
		state.PlanModeActive = true
	case strings.TrimSpace(scan.latestPlan) != "":
		state.PlanModeActive = false
	}
	if lang := detectUserLanguage(scan.turns); lang != "" {
		state.UserLanguage = lang
	}
}

var langDetectURLRE = regexp.MustCompile(`(?i)\b(?:https?|file|ftp|wss?)://[^\s<>()\[\]"']+`)

// detectUserLanguage inspects up to the last 3 real user turns (after stripping
// fenced code blocks, inline backticks, and URLs) and returns a human-readable
// response-language instruction when a non-ASCII script dominates, or "" for
// ASCII/English input.
func detectUserLanguage(turns []handoffTurn) string {
	var recentTexts []string
	for i := len(turns) - 1; i >= 0 && len(recentTexts) < 3; i-- {
		if turns[i].role != "user" {
			continue
		}
		trimmed := strings.TrimSpace(turns[i].text)
		if trimmed == "" || isSyntheticAutoSwapPrompt(trimmed) {
			continue
		}
		recentTexts = append(recentTexts, stripCodeAndURLsForLangDetect(trimmed))
	}
	if len(recentTexts) == 0 {
		return ""
	}

	var thaiCount, kanaCount, hangulCount, hanCount, cyrillicCount, arabicCount, devanagariCount, viCount int
	for _, sample := range recentTexts {
		for _, r := range sample {
			switch {
			case unicode.Is(unicode.Thai, r) && !unicode.IsDigit(r):
				thaiCount++
			case unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
				kanaCount++
			case unicode.Is(unicode.Hangul, r):
				hangulCount++
			case unicode.Is(unicode.Han, r):
				hanCount++
			case unicode.Is(unicode.Cyrillic, r):
				cyrillicCount++
			case unicode.Is(unicode.Arabic, r) && !unicode.IsDigit(r):
				arabicCount++
			case unicode.Is(unicode.Devanagari, r) && !unicode.IsDigit(r):
				devanagariCount++
			case isVietnameseSpecificRune(r):
				viCount++
			}
		}
	}

	type langCandidate struct {
		label string
		score int
	}
	var candidates []langCandidate
	if thaiCount >= 3 {
		candidates = append(candidates, langCandidate{
			label: "Thai (ภาษาไทย) — keep code/technical terms in English",
			score: thaiCount,
		})
	}
	if kanaCount >= 2 {
		candidates = append(candidates, langCandidate{
			label: "Japanese (日本語) — keep code/technical terms in English",
			score: kanaCount + hanCount,
		})
	} else if hanCount >= 2 {
		candidates = append(candidates, langCandidate{
			label: "Chinese (中文) — keep code/technical terms in English",
			score: hanCount,
		})
	}
	if hangulCount >= 2 {
		candidates = append(candidates, langCandidate{
			label: "Korean (한국어) — keep code/technical terms in English",
			score: hangulCount,
		})
	}
	if cyrillicCount >= 4 {
		candidates = append(candidates, langCandidate{
			label: "Russian (Русский) — keep code/technical terms in English",
			score: cyrillicCount,
		})
	}
	if arabicCount >= 4 {
		candidates = append(candidates, langCandidate{
			label: "Arabic (العربية) — keep code/technical terms in English",
			score: arabicCount,
		})
	}
	if devanagariCount >= 4 {
		candidates = append(candidates, langCandidate{
			label: "Hindi (हिन्दी) — keep code/technical terms in English",
			score: devanagariCount,
		})
	}
	if viCount >= 4 {
		candidates = append(candidates, langCandidate{
			label: "Vietnamese (Tiếng Việt) — keep code/technical terms in English",
			score: viCount,
		})
	}
	if len(candidates) == 0 {
		return ""
	}
	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.score > best.score {
			best = c
		}
	}
	return best.label
}

func stripCodeAndURLsForLangDetect(text string) string {
	lines := strings.Split(text, "\n")
	var proseLines []string
	inFence := false
	fenceChar := byte(0)
	for _, line := range lines {
		trim := strings.TrimSpace(line)
		if !inFence {
			if strings.HasPrefix(trim, "```") {
				inFence = true
				fenceChar = '`'
				continue
			}
			if strings.HasPrefix(trim, "~~~") {
				inFence = true
				fenceChar = '~'
				continue
			}
			proseLines = append(proseLines, stripInlineBackticks(line))
			continue
		}
		if (fenceChar == '`' && strings.HasPrefix(trim, "```")) ||
			(fenceChar == '~' && strings.HasPrefix(trim, "~~~")) {
			inFence = false
			fenceChar = 0
		}
	}
	joined := strings.Join(proseLines, "\n")
	return langDetectURLRE.ReplaceAllString(joined, " ")
}

func stripInlineBackticks(line string) string {
	if !strings.ContainsRune(line, '`') {
		return line
	}
	var sb strings.Builder
	sb.Grow(len(line))
	for i := 0; i < len(line); {
		if line[i] != '`' {
			sb.WriteByte(line[i])
			i++
			continue
		}
		ticks := 0
		for i+ticks < len(line) && line[i+ticks] == '`' {
			ticks++
		}
		delim := line[i : i+ticks]
		closeRel := strings.Index(line[i+ticks:], delim)
		if closeRel < 0 {
			i += ticks
			continue
		}
		sb.WriteByte(' ')
		i += ticks + closeRel + ticks
	}
	return sb.String()
}

func isVietnameseSpecificRune(r rune) bool {
	if r >= 0x1EA0 && r <= 0x1EF9 {
		return true
	}
	switch r {
	case 'Ă', 'ă', 'Đ', 'đ', 'Ơ', 'ơ', 'Ư', 'ư':
		return true
	default:
		return false
	}
}

// extractModeFlagFromArgs returns the last --mode value present in args, if any.
func extractModeFlagFromArgs(args []string) string {
	val := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			return val
		case arg == "--mode":
			if i+1 < len(args) {
				i++
				if v := strings.TrimSpace(args[i]); v != "" {
					val = v
				}
			}
		case strings.HasPrefix(arg, "--mode="):
			if v := strings.TrimSpace(strings.TrimPrefix(arg, "--mode=")); v != "" {
				val = v
			}
		}
	}
	return val
}

// withModeFlag returns a copy of args with --mode replaced or appended cleanly,
// mirroring withModelFlag in run_model_preserve.go.
func withModeFlag(args []string, mode string) []string {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return append([]string(nil), args...)
	}
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			out = append(out, "--mode", mode)
			return append(out, args[i:]...)
		case arg == "--mode":
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(arg, "--mode="):
		default:
			out = append(out, arg)
		}
	}
	return append(out, "--mode", mode)
}

// selectRelaunchSlashPrefix chooses at most one leading slash command to
// auto-reengage on clean-summary relaunch. Returns "" whenever activeWork is
// false. Priority: /swarm (unfinishedWorkers >= 1 && targetConfirmedPaid) >
// /teamwork (targetConfirmedPaid) > /boost (targetConfirmedPaid) > /goal.
func selectRelaunchSlashPrefix(state handoffModeState, unfinishedWorkers int, activeWork bool, targetConfirmedPaid bool) string {
	if !activeWork {
		return ""
	}
	if unfinishedWorkers >= 1 && targetConfirmedPaid {
		return "/swarm "
	}
	if state.hasSlashMode("/teamwork") && targetConfirmedPaid {
		return "/teamwork "
	}
	if state.hasSlashMode("/boost") && targetConfirmedPaid {
		return "/boost "
	}
	if state.hasSlashMode("/goal") {
		return "/goal "
	}
	return ""
}

// renderSessionModeHeader renders the Tier-1 "## Session Mode & Language"
// section listing primary/secondary active modes, Plan Mode, user language, and
// any paid-only mode downgrade on a non-paid target account.
func renderSessionModeHeader(state handoffModeState, selectedPrefix string, targetConfirmedPaid bool) string {
	trimmedPrefix := lowerASCII(strings.TrimSpace(selectedPrefix))
	userLang := strings.TrimSpace(state.UserLanguage)

	var secondary []string
	var downgraded []string
	for _, raw := range state.ActiveSlashModes {
		mode := lowerASCII(strings.TrimSpace(raw))
		if mode == "" {
			continue
		}
		if !targetConfirmedPaid && isPaidOnlySlashMode(mode) {
			downgraded = append(downgraded, "`"+mode+"`")
			continue
		}
		if mode != trimmedPrefix {
			secondary = append(secondary, "`"+mode+"`")
		}
	}

	if trimmedPrefix == "" && len(secondary) == 0 && len(downgraded) == 0 && !state.PlanModeActive && userLang == "" {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("\n## Session Mode & Language\n")
	if trimmedPrefix != "" {
		sb.WriteString("- Primary Slash Mode: `" + trimmedPrefix + "` (auto-reengaged)\n")
	}
	if len(secondary) > 0 {
		sb.WriteString("- Secondary Active Modes: " + strings.Join(secondary, ", ") + "\n")
	}
	if state.PlanModeActive {
		sb.WriteString("- Plan Mode: active (`--mode plan`)\n")
	}
	if userLang != "" {
		sb.WriteString("- User Language: " + userLang + "\n")
	}
	if len(downgraded) > 0 {
		sb.WriteString("- Paid-Tier Downgrade: skipped paid-only mode(s) " + strings.Join(downgraded, ", ") + " because target account is not confirmed paid; continue cleanly without paid-only slash commands.\n")
	}
	return sb.String()
}

// sessionResumeReviveHints carries lightweight runtime orchestration hints for
// same-account --resume recovery prompts.
type sessionResumeReviveHints struct {
	SwarmActive           bool
	CoordLastReadSeq      int
	MonitorName           string
	UnfinishedWorkers     []string
	AliveSubagents        int
	InterruptedTasks      int
	DirtyWorktreeBranches []string
	UndeliveredCount      int
}

func (h sessionResumeReviveHints) hasActivity() bool {
	return h.SwarmActive ||
		len(h.UnfinishedWorkers) > 0 ||
		strings.TrimSpace(h.MonitorName) != "" ||
		h.AliveSubagents > 0 ||
		h.InterruptedTasks > 0 ||
		len(h.DirtyWorktreeBranches) > 0 ||
		h.UndeliveredCount > 0
}

// buildSameAccountResumeRevivePrompt constructs the coordinator revival prompt
// for same-account --resume after interruption or post-reset recovery. It begins
// with the recognized synthetic auto-swap prefix so subsequent swaps never
// confuse it for a real user goal.
func buildSameAccountResumeRevivePrompt(hints sessionResumeReviveHints, userLanguage string) string {
	if !hints.hasActivity() {
		return ""
	}
	var parts []string
	parts = append(parts, "Session restarted on the same account.")

	stepNum := 1
	addStep := func(text string) {
		parts = append(parts, fmt.Sprintf("(%d) %s", stepNum, text))
		stepNum++
	}

	if hints.SwarmActive || len(hints.UnfinishedWorkers) > 0 || strings.TrimSpace(hints.MonitorName) != "" {
		sinceSeq := hints.CoordLastReadSeq
		if sinceSeq < 0 {
			sinceSeq = 0
		}
		addStep(fmt.Sprintf(`Call swarm{action:"status"} and read_board{since:%d} to recover swarm state and unread board messages.`, sinceSeq))

		if mon := strings.TrimSpace(hints.MonitorName); mon != "" {
			mon = strings.TrimPrefix(mon, "@")
			addStep(fmt.Sprintf("Post `@%s resume` on the board so the monitor resumes stall checks.", mon))
		}

		var mentions []string
		for _, w := range hints.UnfinishedWorkers {
			clean := strings.TrimPrefix(strings.TrimSpace(w), "@")
			if clean != "" {
				mentions = append(mentions, "@"+clean)
			}
		}
		if len(mentions) > 0 {
			addStep(fmt.Sprintf("Revive unfinished workers (%s) via board @mention without calling kill or re-adding them.", strings.Join(mentions, ", ")))
		} else {
			addStep("Revive any unfinished stopped/waiting workers via board @mention without calling kill or re-adding them.")
		}
	}

	if hints.AliveSubagents > 0 {
		addStep(fmt.Sprintf("Check %d previously active subagent(s) before spawning replacements.", hints.AliveSubagents))
	}
	if hints.InterruptedTasks > 0 {
		addStep(fmt.Sprintf("Inspect %d interrupted background task(s) and their logs before re-running commands.", hints.InterruptedTasks))
	}

	var dirtyBranches []string
	for _, b := range hints.DirtyWorktreeBranches {
		if trimmed := strings.TrimSpace(b); trimmed != "" {
			dirtyBranches = append(dirtyBranches, "`"+trimmed+"`")
		}
	}
	if len(dirtyBranches) > 0 {
		addStep(fmt.Sprintf("Inspect dirty worktree branch(es) %s before landing or deleting workspaces.", strings.Join(dirtyBranches, ", ")))
	}

	if hints.UndeliveredCount > 0 {
		addStep(fmt.Sprintf("Review %d undelivered message(s) queued before restart.", hints.UndeliveredCount))
	}

	if lang := strings.TrimSpace(userLanguage); lang != "" {
		lang = strings.TrimRight(lang, ".")
		parts = append(parts, "Respond in "+lang+".")
	}

	return strings.Join(parts, " ")
}
