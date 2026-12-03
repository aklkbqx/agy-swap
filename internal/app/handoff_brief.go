package app

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// handoffBriefExtra carries optional v3.0 continuity inputs for
// buildCleanHandoffBriefWithChain while preserving 100% backward compatibility
// for buildCleanHandoffBrief, buildCleanHandoffBriefWithCheckpoint, and
// buildCleanHandoffBriefWithOptions.
type handoffBriefExtra struct {
	ForceActiveWork      bool
	RedactionSet         HandoffRedactionSet
	Chain                *HandoffChain
	PreScanned           *handoffTranscriptScan
	ModeHeader           string
	GoalAnchorSection    string
	GroundTruthSection   string
	OrchestrationTier1   string
	OrchestrationTier2   string
	ExtraContextSections []string
	ExtraStagedFiles     []string
	TargetConfirmedPaid  bool
	UnfinishedWorkers    int
}

func renderExchangeSection(turns []handoffTurn, stagedMedia []string, budget int) string {
	if len(turns) == 0 && len(stagedMedia) == 0 {
		return ""
	}
	start := 0
	if len(turns) > maxHandoffExchangeTurns {
		start = len(turns) - maxHandoffExchangeTurns
	}
	recent := turns[start:]

	var mediaBlock string
	if len(stagedMedia) > 0 {
		var mb strings.Builder
		mb.WriteString("\n- Uploaded Media:\n")
		for _, p := range stagedMedia {
			mb.WriteString("  - `" + p + "`\n")
		}
		mediaBlock = mb.String()
	}

	const header = "\n## Latest Request & Exchange\n"
	rem := budget - len(header) - len(mediaBlock)
	if rem < 80 {
		mediaBlock = ""
		rem = budget - len(header)
	}
	if rem <= 32 {
		return ""
	}

	selected := selectRecentExchangeEntries(recent, rem)
	if len(selected) == 0 && mediaBlock == "" {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(header)
	for i := len(selected) - 1; i >= 0; i-- {
		sb.WriteString(selected[i])
	}
	if mediaBlock != "" && sb.Len()+len(mediaBlock) <= budget {
		sb.WriteString(mediaBlock)
	}
	return sb.String()
}

func formatExchangeTurnEntry(turn handoffTurn, maxBytes int) string {
	label := "User"
	if turn.role == "assistant" {
		label = "Assistant"
	}
	body := truncateRunes(turn.text, maxHandoffTurnRunes)
	prefix := fmt.Sprintf("\n### %s\n", label)
	if maxBytes > 0 && len(prefix)+len(body)+1 > maxBytes {
		avail := maxBytes - len(prefix) - 1
		if avail <= 0 {
			return ""
		}
		body = truncateUTF8(body, avail)
	}
	return prefix + body + "\n"
}

func selectRecentExchangeEntries(recent []handoffTurn, rem int) []string {
	latestUserIdx := -1
	for i := len(recent) - 1; i >= 0; i-- {
		if recent[i].role == "user" {
			latestUserIdx = i
			break
		}
	}

	// Reserve guaranteed room for the newest User turn so a large trailing
	// Assistant reply can never crowd out the user's own prompt.
	userReserve := 0
	if latestUserIdx >= 0 && latestUserIdx < len(recent)-1 {
		fullUser := formatExchangeTurnEntry(recent[latestUserIdx], 0)
		userReserve = min(len(fullUser), max(rem/2, min(rem-64, 240)))
		if userReserve < 0 {
			userReserve = 0
		}
	}

	selected := make([]string, 0, len(recent))
	haveUser := false
	for idx := len(recent) - 1; idx >= 0; idx-- {
		turn := recent[idx]
		availRem := rem
		if !haveUser && latestUserIdx >= 0 && idx > latestUserIdx {
			availRem = rem - userReserve
		}
		entry := formatExchangeTurnEntry(turn, 0)
		if len(entry) <= availRem {
			selected = append(selected, entry)
			rem -= len(entry)
			if turn.role == "user" {
				haveUser = true
			}
			continue
		}
		// Never drop the latest User prompt: truncate it to fit remaining budget.
		if idx == latestUserIdx && rem > 48 {
			if fitted := formatExchangeTurnEntry(turn, rem); fitted != "" {
				selected = append(selected, fitted)
			}
			break
		}
		if len(selected) == 0 && availRem > 48 {
			if fitted := formatExchangeTurnEntry(turn, availRem); fitted != "" {
				selected = append(selected, fitted)
				rem -= len(fitted)
				if turn.role == "user" {
					haveUser = true
				}
			}
			if !haveUser && latestUserIdx >= 0 && idx > latestUserIdx {
				continue
			}
			break
		}
		if !haveUser && latestUserIdx >= 0 && idx > latestUserIdx {
			// Skip extra assistant turns to ensure we reach latestUserIdx with room.
			continue
		}
		break
	}
	return selected
}

// allocateBriefSectionBudgets partitions avail bytes across the 6 protected
// Tier-1 slots:
//   - [0] GoalAnchor (15%)
//   - [1] GroundTruthLedger / Workspace Git State (20%)
//   - [2] Live Progress & Active Plan (20%)
//   - [3] Latest Exchange & Delta (20%)
//   - [4] Checkpoint Digest (25%)
//   - [5] Optional OrchestrationSection (when non-empty, shares proportionally)
func allocateBriefSectionBudgets(avail int, rawLens [6]int) [6]int {
	weights := [6]int{15, 20, 20, 20, 25, 0}
	if rawLens[5] > 0 {
		weights = [6]int{13, 16, 15, 16, 20, 20}
	}
	var out [6]int
	if avail <= 0 {
		return out
	}
	used := 0
	for i := range out {
		if rawLens[i] <= 0 {
			continue
		}
		share := avail * weights[i] / 100
		if rawLens[i] <= share {
			out[i] = rawLens[i]
		} else {
			out[i] = share
		}
		used += out[i]
	}
	leftover := avail - used
	for _, i := range []int{0, 5, 3, 4, 2, 1} {
		if leftover <= 0 {
			break
		}
		need := rawLens[i] - out[i]
		if need <= 0 {
			continue
		}
		add := min(need, leftover)
		out[i] += add
		leftover -= add
	}
	return out
}

// buildCleanHandoffBrief builds a structured, bounded, redacted 2-tier handoff
// brief from transcript_full.jsonl (falling back to transcript.jsonl) along
// with any privately staged media or brain/scratch artifacts.
func buildCleanHandoffBrief(home, convID, cwd string, maxBytes int) (handoffBriefResult, error) {
	return buildCleanHandoffBriefWithOptions(home, convID, cwd, handoffBriefOptions{MaxBytes: maxBytes})
}

// buildCleanHandoffBriefWithCheckpoint behaves like buildCleanHandoffBrief and,
// when seedCheckpoint is non-empty, seeds the brief's Checkpoint Digest from
// the newly compacted checkpoint (discarding pre-checkpoint steps/plan/deltas).
func buildCleanHandoffBriefWithCheckpoint(home, convID, cwd string, maxBytes int, seedCheckpoint string) (handoffBriefResult, error) {
	return buildCleanHandoffBriefWithOptions(home, convID, cwd, handoffBriefOptions{
		MaxBytes:       maxBytes,
		SeedCheckpoint: seedCheckpoint,
	})
}

// buildCleanHandoffBriefWithOptions builds both the Tier-1 Hot Brief (48 KB
// default) and Tier-2 Redacted Context Bundle (192 KB default), accepting
// optional seedCheckpoint, fallback -i/-p prompt, and saved/active emails to
// redact.
func buildCleanHandoffBriefWithOptions(home, convID, cwd string, opts handoffBriefOptions) (handoffBriefResult, error) {
	return buildCleanHandoffBriefWithChain(home, convID, cwd, opts, handoffBriefExtra{})
}

// buildCleanHandoffBriefWithChain builds the v3.0 2-Tier clean handoff brief
// with full HandoffRedactionSet redaction, canonical GoalAnchor, recomputed
// GroundTruthLedger, session mode/language header, optional swarm/worktree
// orchestration sections, and post-compact activeWork continuity.
func buildCleanHandoffBriefWithChain(home, convID, cwd string, opts handoffBriefOptions, extra handoffBriefExtra) (handoffBriefResult, error) {
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultHandoffMaxBytes
	}
	contextMaxBytes := opts.ContextMaxBytes
	if contextMaxBytes <= 0 {
		contextMaxBytes = defaultHandoffContextMaxBytes
	}

	var scan *handoffTranscriptScan
	if extra.PreScanned != nil {
		scan = extra.PreScanned.clone()
	} else {
		scan = newHandoffTranscriptScan(cwd)
		scan.readTranscript(home, convID)
	}
	if trimmedSeed := strings.TrimSpace(opts.SeedCheckpoint); trimmedSeed != "" {
		if !scan.seenCheckpoint || strings.TrimSpace(scan.latestCheckpoint) != trimmedSeed {
			scan.resetForCheckpoint(trimmedSeed)
		}
	}
	if !scan.hasUserTurn() && strings.TrimSpace(opts.FallbackPrompt) != "" {
		cleaned, uploads := parseUserInputWithUploads(opts.FallbackPrompt)
		if cleaned != "" && !isSyntheticAutoSwapPrompt(cleaned) {
			scan.turns = append([]handoffTurn{{role: "user", text: cleaned, uploads: uploads}}, scan.turns...)
			if len(scan.turns) == 1 {
				scan.lastTurnInterrupted = true
			}
		}
	}

	activeSteps := scan.activeStepCount()
	activeWork := activeSteps > 0 ||
		scan.hasIncompletePreCheckpointSteps() ||
		scan.lastTurnInterrupted ||
		extra.ForceActiveWork ||
		(extra.Chain != nil && extra.Chain.HasUnattendedMode())
	recentEdits, totalEdited := scan.recentEdits()
	recentReads := scan.recentFilesRead()

	var baseUUIDs []string
	if strings.TrimSpace(convID) != "" {
		baseUUIDs = []string{convID}
	}
	redactionSet := extra.RedactionSet.Merge(HandoffRedactionSet{
		UUIDs:  baseUUIDs,
		Emails: opts.RedactEmails,
	})

	replacements, stagedMedia, stagedArtifacts, allStaged, _ := StageHandoffAssetsWithSet(
		home, convID, cwd, scan.turns, scan.referencedTexts(), redactionSet,
	)
	scan.rewriteForHandoffWithSet(replacements, redactionSet)
	allStaged = mergeUniqueStrings(allStaged, extra.ExtraStagedFiles, false)

	// Read slices after in-place redaction on scan fields.
	recentCmds := scan.recentCommands()
	recentQAs := scan.recentQAs()
	recentNonShell := scan.recentNonShellTools()
	interruptedTools := scan.interruptedTools()

	gitState := collectCompactGitStateForFiles(cwd, recentEdits)
	taskPointer := collectTaskTrackerPointer(cwd)

	header := renderBriefHeaderWithSet(scan.cleanCwd, gitState.branch, redactionSet, activeWork)
	if modeSec := resolveBriefModeHeader(extra, scan, activeWork, redactionSet); modeSec != "" {
		header += modeSec
	}

	goalSec := resolveBriefGoalAnchorSection(extra, redactionSet)
	ledgerSec := resolveBriefLedgerSection(cwd, gitState.body, extra, redactionSet)
	planSec := renderBriefPlanSectionWithSet(scan.latestSteps, interruptedTools, stagedArtifacts, scan.latestPlan, taskPointer, redactionSet)
	deltaSec := renderBriefDeltaSectionWithSet(scan.seenCheckpoint, recentEdits, recentCmds, recentQAs, recentReads, recentNonShell, redactionSet)
	cpSec := renderBriefCheckpointSection(scan.latestCheckpoint)
	orchSec := redactHandoffExtraSection(extra.OrchestrationTier1, redactionSet)

	avail := maxBytes - len(header) - 32
	fullExchange := renderExchangeSection(scan.turns, stagedMedia, max(avail, 256))
	result := assembleBriefMarkdownV3(
		header,
		scan.turns,
		stagedMedia,
		scan.latestCheckpoint,
		[6]string{goalSec, ledgerSec, planSec, fullExchange + deltaSec, cpSec, orchSec},
		fullExchange,
		deltaSec,
		extra.Chain != nil || strings.TrimSpace(extra.GroundTruthSection) != "",
		avail,
		maxBytes,
	)

	var extraCtx []string
	if strings.TrimSpace(extra.OrchestrationTier2) != "" {
		extraCtx = append(extraCtx, extra.OrchestrationTier2)
	}
	extraCtx = append(extraCtx, extra.ExtraContextSections...)
	contextMD := buildHandoffContextMarkdownWithSet(scan, gitState, redactionSet, extraCtx, contextMaxBytes)

	return handoffBriefResult{
		Markdown:        result,
		ContextMarkdown: contextMD,
		ActiveWork:      activeWork,
		StepCount:       len(scan.latestSteps),
		ActiveStepCount: activeSteps,
		EditedFileCount: totalEdited,
		StagedFiles:     allStaged,
	}, nil
}

func resolveBriefModeHeader(extra handoffBriefExtra, scan *handoffTranscriptScan, activeWork bool, set HandoffRedactionSet) string {
	if strings.TrimSpace(extra.ModeHeader) != "" {
		return redactHandoffExtraSection(extra.ModeHeader, set)
	}
	if extra.Chain == nil {
		return ""
	}
	modeState := extra.Chain.GoalAnchor.ModeState.clone()
	updateModeStateFromScan(&modeState, scan)
	if scan != nil && scan.planModeExplicit {
		modeState.PlanModeActive = scan.planModeActive
	}
	prefix := selectRelaunchSlashPrefix(modeState, extra.UnfinishedWorkers, activeWork, extra.TargetConfirmedPaid)
	rendered := renderSessionModeHeader(modeState, prefix, extra.TargetConfirmedPaid)
	return redactHandoffExtraSection(rendered, set)
}

func resolveBriefGoalAnchorSection(extra handoffBriefExtra, set HandoffRedactionSet) string {
	if strings.TrimSpace(extra.GoalAnchorSection) != "" {
		return redactHandoffExtraSection(extra.GoalAnchorSection, set)
	}
	if extra.Chain == nil {
		return ""
	}
	return redactHandoffExtraSection(RenderCanonicalGoalAnchor(extra.Chain), set)
}

func resolveBriefLedgerSection(cwd, gitBody string, extra handoffBriefExtra, set HandoffRedactionSet) string {
	if strings.TrimSpace(extra.GroundTruthSection) != "" {
		return redactHandoffExtraSection(extra.GroundTruthSection, set)
	}
	if extra.Chain != nil {
		if ledger := BuildGroundTruthLedger(cwd, extra.Chain.BaseGitHead, extra.Chain); ledger != "" {
			return redactHandoffExtraSection(ledger, set)
		}
	}
	return renderBriefGitSectionWithSet(gitBody, set)
}

func renderBriefHeaderWithSet(cleanCwd, gitBranch string, set HandoffRedactionSet, activeWork bool) string {
	var header strings.Builder
	header.WriteString("# Clean Session Handoff\n\n")
	if activeWork {
		header.WriteString("Continue the active in-progress task cleanly without repeating completed steps. Verify any truncated details from the referenced context bundle line ranges or workspace files instead of guessing.\n")
	} else {
		header.WriteString("Continue the current task cleanly in this fresh session. Previous account and trajectory metadata have been omitted.\n")
	}
	if cleanCwd != "" {
		header.WriteString("\n## Workspace\n")
		header.WriteString("- Path: `" + cleanCwd + "`\n")
		if gitBranch != "" {
			header.WriteString("- Branch: `" + RedactHandoffTextWithSet(gitBranch, set) + "`\n")
		}
	}
	return header.String()
}

func renderBriefPlanSectionWithSet(
	steps []handoffStep,
	interruptedTools []handoffToolAction,
	stagedArtifacts []string,
	latestPlan string,
	taskPointer string,
	set HandoffRedactionSet,
) string {
	if len(steps) == 0 && len(interruptedTools) == 0 && latestPlan == "" && len(stagedArtifacts) == 0 && taskPointer == "" {
		return ""
	}
	var planSB strings.Builder
	planSB.WriteString("\n## Live Progress & Active Plan\n")
	for _, s := range steps {
		mark := "[ ]"
		switch s.Status {
		case "done":
			mark = "[x]"
		case "in_progress":
			mark = "[>]"
		case "skipped":
			mark = "[-]"
		case "failed":
			mark = "[!]"
		}
		planSB.WriteString("- " + mark + " " + RedactHandoffTextWithSet(s.Title, set) + "\n")
	}
	if len(interruptedTools) > 0 {
		planSB.WriteString("\n### Interrupted In-Flight Tool Calls\n")
		for _, tc := range interruptedTools {
			line := "- `" + tc.Name + "`"
			if tc.KeyArgs != "" {
				line += " (" + tc.KeyArgs + ")"
			}
			planSB.WriteString(line + "\n")
		}
	}
	if taskPointer != "" {
		planSB.WriteString("\n### Active Task Tracker\n" + RedactHandoffTextWithSet(taskPointer, set) + "\n")
	}
	if len(stagedArtifacts) > 0 {
		planSB.WriteString("\n### Staged Artifacts\n")
		for _, aPath := range stagedArtifacts {
			planSB.WriteString("- `" + aPath + "`\n")
		}
	}
	if latestPlan != "" {
		planSB.WriteString("\n### Plan Summary\n" + latestPlan + "\n")
	}
	return planSB.String()
}

func renderBriefDeltaSectionWithSet(
	seenCheckpoint bool,
	recentEdits []string,
	cmds []handoffCmdOutcome,
	qas []handoffQAPair,
	filesRead []handoffFileRead,
	nonShell []handoffToolAction,
	set HandoffRedactionSet,
) string {
	if len(recentEdits) == 0 && len(cmds) == 0 && len(qas) == 0 && len(filesRead) == 0 && len(nonShell) == 0 {
		return ""
	}
	var deltaSB strings.Builder
	if seenCheckpoint {
		deltaSB.WriteString("\n## Post-Checkpoint Changes & Execution Ground Truth\n")
	} else {
		deltaSB.WriteString("\n## Recent Changes & Execution Ground Truth\n")
	}
	if len(qas) > 0 {
		deltaSB.WriteString("\n### User Decisions (ask_question)\n")
		for _, qa := range qas {
			if qa.Question != "" && qa.Answer != "" {
				deltaSB.WriteString("- **Q:** " + qa.Question + " -> **A:** " + qa.Answer + "\n")
			} else if qa.Answer != "" {
				deltaSB.WriteString("- **A:** " + qa.Answer + "\n")
			}
		}
	}
	if len(recentEdits) > 0 {
		deltaSB.WriteString("\n### Modified Files\n")
		for _, p := range recentEdits {
			deltaSB.WriteString("- `" + RedactHandoffTextWithSet(p, set) + "`\n")
		}
	}
	if len(cmds) > 0 {
		deltaSB.WriteString("\n### Recent Commands\n")
		for _, c := range cmds {
			line := "- `" + RedactHandoffTextWithSet(c.Command, set) + "`"
			if c.Summary != "" {
				summary := RedactHandoffTextWithSet(c.Summary, set)
				if c.Failed && strings.Contains(summary, "\n") {
					deltaSB.WriteString(line + " (failed):\n```text\n" + summary + "\n```\n")
					continue
				}
				line += " -> " + summary
			}
			deltaSB.WriteString(line + "\n")
		}
	}
	if len(filesRead) > 0 {
		deltaSB.WriteString("\n### Files Read\n")
		for _, fr := range filesRead {
			cleanPath := RedactHandoffTextWithSet(fr.Path, set)
			switch {
			case fr.StartLine > 0 && fr.EndLine >= fr.StartLine:
				fmt.Fprintf(&deltaSB, "- `%s` (L%d-L%d)\n", cleanPath, fr.StartLine, fr.EndLine)
			case fr.StartLine > 0:
				fmt.Fprintf(&deltaSB, "- `%s` (L%d+)\n", cleanPath, fr.StartLine)
			default:
				deltaSB.WriteString("- `" + cleanPath + "`\n")
			}
		}
	}
	if len(nonShell) > 0 {
		deltaSB.WriteString("\n### Non-Shell Tool Outcomes\n")
		for _, t := range nonShell {
			status := ""
			if t.Failed {
				status = " [failed]"
			}
			line := "- `" + t.Name + "`" + status
			if t.KeyArgs != "" {
				line += " (" + t.KeyArgs + ")"
			}
			if t.Outcome != "" {
				line += " -> " + truncateRunes(strings.ReplaceAll(t.Outcome, "\n", " | "), 240)
			}
			deltaSB.WriteString(line + "\n")
		}
	}
	return deltaSB.String()
}

func renderBriefCheckpointSection(latestCheckpoint string) string {
	return renderBriefCheckpointSectionWithBudget(latestCheckpoint, 0)
}

func renderBriefCheckpointSectionWithBudget(latestCheckpoint string, budget int) string {
	const heading = "\n## Checkpoint Digest\n"
	bodyBudget := 0
	if budget > 0 {
		bodyBudget = budget - len(heading) - 2
		if bodyBudget <= 48 {
			return ""
		}
	}
	if digest := compactCheckpointDigestToBudget(latestCheckpoint, bodyBudget); digest != "" {
		return heading + digest + "\n"
	}
	return ""
}

func renderBriefGitSectionWithSet(gitBody string, set HandoffRedactionSet) string {
	if gitBody == "" {
		return ""
	}
	return "\n## Workspace Git State\n" + RedactHandoffTextWithSet(gitBody, set) + "\n"
}

func renderExchangeAndDeltaToBudget(turns []handoffTurn, stagedMedia []string, fullExchange, deltaSec string, budget int) string {
	if budget <= 0 || (fullExchange == "" && deltaSec == "") {
		return ""
	}
	if len(fullExchange)+len(deltaSec) <= budget {
		return fullExchange + deltaSec
	}
	if fullExchange == "" {
		if budget > 48 {
			return truncateUTF8(deltaSec, budget-2) + "\n"
		}
		return ""
	}
	if deltaSec == "" {
		return renderExchangeSection(turns, stagedMedia, budget)
	}

	exBudget := budget
	if budget > 160 {
		exBudget = min(len(fullExchange), max(budget/2, min(budget-64, 512)))
	}
	ex := renderExchangeSection(turns, stagedMedia, exBudget)
	remDelta := budget - len(ex)
	if remDelta <= 48 {
		return ex
	}
	if len(deltaSec) <= remDelta {
		return ex + deltaSec
	}
	return ex + truncateUTF8(deltaSec, remDelta-2) + "\n"
}

func assembleBriefMarkdownV3(
	header string,
	turns []handoffTurn,
	stagedMedia []string,
	latestCheckpoint string,
	rawSecs [6]string,
	fullExchange string,
	deltaSec string,
	ledgerFirst bool,
	avail, maxBytes int,
) string {
	var rawLens [6]int
	for i := range rawSecs {
		rawLens[i] = len(rawSecs[i])
	}
	budgets := allocateBriefSectionBudgets(avail, rawLens)

	order := []int{0, 3, 2, 5, 4, 1}
	if ledgerFirst {
		order = []int{0, 1, 2, 5, 3, 4}
	}

	var out strings.Builder
	out.WriteString(header)
	for _, idx := range order {
		if budgets[idx] <= 0 || rawSecs[idx] == "" {
			continue
		}
		switch idx {
		case 3:
			out.WriteString(renderExchangeAndDeltaToBudget(turns, stagedMedia, fullExchange, deltaSec, budgets[3]))
		case 4:
			if len(rawSecs[4]) > budgets[4] {
				// Priority-aware checkpoint truncation preserves Next Steps, Active Context,
				// and Commitments & Constraints by trimming Code Map / middle sections first.
				out.WriteString(renderBriefCheckpointSectionWithBudget(latestCheckpoint, budgets[4]))
			} else {
				out.WriteString(rawSecs[4])
			}
		default:
			if len(rawSecs[idx]) <= budgets[idx] {
				out.WriteString(rawSecs[idx])
			} else if budgets[idx] > 48 {
				out.WriteString(truncateUTF8(rawSecs[idx], budgets[idx]-2) + "\n")
			}
		}
	}
	result := out.String()
	if len(result) > maxBytes {
		result = truncateUTF8(result, maxBytes-16) + "\n[truncated]\n"
	}
	return result
}

// buildCleanHandoffMarkdown creates a bounded, redacted Markdown context brief.
func buildCleanHandoffMarkdown(home, convID, cwd string, maxBytes int) (string, error) {
	res, err := buildCleanHandoffBrief(home, convID, cwd, maxBytes)
	if err != nil {
		return "", err
	}
	return res.Markdown, nil
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	count := 0
	for idx := range s {
		if count == maxRunes {
			return strings.TrimRight(s[:idx], "\n ")
		}
		count++
	}
	return s
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	out := s[:maxBytes]
	for len(out) > 0 && (out[len(out)-1]&0xC0) == 0x80 {
		out = out[:len(out)-1]
	}
	return strings.TrimRight(out, "\n ")
}
