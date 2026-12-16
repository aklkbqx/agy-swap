package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

func renderSameAccountModelCard(summary sameAccountModelSummary, timeout time.Duration, selectedIdx int, p palette, width int, lang string, ascii bool) []string {
	if width <= 0 {
		width = 80
	}
	innerW := maxInt(18, width-3)
	labelW := minInt(11, maxInt(7, innerW/7))

	accountVal := p.White + cleanText(summary.AccountEmail) + p.Reset
	if t := strings.TrimSpace(summary.AccountTier); t != "" {
		accountVal += " " + p.muted() + "[" + cleanText(t) + "]" + p.Reset
	}

	trigMeta := titleWord(summary.FailingFamily)
	var trigParts []string
	if summary.FailingKnown {
		barW := minInt(10, maxInt(4, innerW/8))
		trigParts = append(trigParts, renderRunQuotaMeter(p, summary.FailingPct, true, barW))
	}
	var winMeta []string
	if w := strings.TrimSpace(summary.FailingWindow); w != "" {
		winMeta = append(winMeta, w)
	}
	if summary.FailingResetIn > 0 {
		winMeta = append(winMeta, "↺ "+formatDuration(summary.FailingResetIn.Seconds()))
	}
	if len(winMeta) > 0 {
		trigParts = append(trigParts, p.muted()+"("+strings.Join(winMeta, " · ")+")"+p.Reset)
	}
	triggerVal := p.Yellow + cleanText(trigMeta) + p.Reset
	if len(trigParts) > 0 {
		triggerVal += "  " + strings.Join(trigParts, " ")
	}

	var backupVal string
	if summary.BackupReady {
		backupVal = p.Green + cleanText(firstString(summary.BackupHint, "ready")) + p.Reset
	} else {
		reason := firstString(strings.TrimSpace(summary.BackupReason), tuiT(lang, "run_none_ready"))
		backupVal = p.muted() + cleanText(reason) + p.Reset
	}

	rows := []string{
		renderRunKVRow(p, tuiT(lang, "run_lbl_account"), accountVal, labelW, innerW),
		renderRunKVRow(p, tuiT(lang, "run_lbl_trigger"), triggerVal, labelW, innerW),
		renderRunKVRow(p, tuiT(lang, "run_lbl_backup"), backupVal, labelW, innerW),
		"",
		p.muted() + p.Bold + tuiT(lang, "run_sec_models") + p.Reset,
	}

	defIdx := 0
	if summary.BackupReady {
		defIdx = len(summary.Options)
	}
	barW := minInt(10, maxInt(4, innerW/8))
	for i, opt := range summary.Options {
		right := renderRunQuotaMeter(p, opt.RemainingPct, opt.Known, barW)
		if i == defIdx {
			right += "  " + firstString(p.Blue, p.Cyan) + p.Bold + tuiT(lang, "run_default_tag") + p.Reset
		}
		rows = append(rows, renderRunOptionRow(
			p,
			fmt.Sprintf("[%d]", i+1),
			opt.ModelID,
			titleWord(opt.Family),
			right,
			selectedIdx == i,
			false,
			innerW,
		))
	}

	swapIdx := len(summary.Options)
	swapPrimary := tuiT(lang, "run_act_swap_backup")
	swapMeta := ""
	swapRight := ""
	if summary.BackupReady {
		if summary.BackupHint != "" {
			if lang == "en" {
				swapPrimary = "Swap to " + summary.BackupHint
			} else {
				swapPrimary = tuiT(lang, "run_act_swap_backup") + ": " + summary.BackupHint
			}
		}
		if defIdx == swapIdx {
			swapRight = firstString(p.Blue, p.Cyan) + p.Bold + tuiT(lang, "run_default_tag") + p.Reset
		}
	} else {
		swapMeta = tuiT(lang, "run_none_ready")
	}
	rows = append(rows, renderRunOptionRow(
		p,
		"[s]",
		swapPrimary,
		swapMeta,
		swapRight,
		selectedIdx == swapIdx,
		!summary.BackupReady,
		innerW,
	))

	rightTag := fmt.Sprintf("%s %ds", tuiT(lang, "run_auto_in"), maxInt(1, int(timeout.Seconds())))
	pickKey := "[1]"
	if len(summary.Options) > 1 {
		pickKey = fmt.Sprintf("[1-%d]", len(summary.Options))
	}
	footer := []keyHint{
		{"[↑↓]", tuiT(lang, "key_move"), 2},
		{"[Enter]", tuiT(lang, "key_choose"), 3},
		{pickKey, tuiT(lang, "run_act_switch_model"), 4},
		{"[r]", tuiT(lang, "run_act_refresh"), 5},
		{"[q]", tuiT(lang, "run_act_stop"), 5},
	}

	return renderRunCard(p, runCardSpec{
		Title:    tuiT(lang, "run_title_model_switch"),
		RightTag: rightTag,
		Tone:     runToneWarn,
		Rows:     rows,
		Footer:   footer,
		Width:    width,
		Lang:     lang,
	}, ascii)
}

func renderSameAccountModelPrompt(summary sameAccountModelSummary, timeout time.Duration, color bool) string {
	p := makePalette(color)
	defIdx := 0
	if summary.BackupReady {
		defIdx = len(summary.Options)
	}
	lines := renderSameAccountModelCard(summary, timeout, defIdx, p, 80, "en", tuiUseASCII(os.Getenv))
	return strings.Join(lines, "\n") + "\n"
}

// defaultSameAccountModelChoice is used on Enter, timeout, EOF, or a stdin
// read error: swap to a backup when one is ready (the agreed default),
// otherwise stay on the account with the top-ranked other-pool model.
func defaultSameAccountModelChoice(summary sameAccountModelSummary) sameAccountModelChoice {
	if !summary.BackupReady && len(summary.Options) > 0 {
		top := summary.Options[0]
		return sameAccountModelChoice{Action: "switch_model", ModelID: top.ModelID, Family: top.Family, Defaulted: true}
	}
	return sameAccountModelChoice{Action: "swap_account", Defaulted: true}
}

func parseSameAccountModelInput(raw string, summary sameAccountModelSummary) (sameAccountModelChoice, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "":
		return defaultSameAccountModelChoice(summary), true
	case "s", "swap":
		return sameAccountModelChoice{Action: "swap_account"}, true
	case "r", "refresh":
		return sameAccountModelChoice{Action: "refresh"}, true
	case "q", "quit", "stop", "n":
		return sameAccountModelChoice{Action: "stop"}, true
	}
	if idx, err := strconv.Atoi(v); err == nil && idx >= 1 && idx <= len(summary.Options) {
		opt := summary.Options[idx-1]
		return sameAccountModelChoice{
			Action:  "switch_model",
			ModelID: opt.ModelID,
			Family:  opt.Family,
		}, true
	}
	return sameAccountModelChoice{}, false
}

func buildSameAccountPromptItems(summary sameAccountModelSummary) ([]inlinePromptItem, map[string]string, int) {
	items := make([]inlinePromptItem, 0, len(summary.Options)+1)
	hotkeys := map[string]string{
		"s": "s",
		"r": "r",
		"q": "q",
	}
	for i, opt := range summary.Options {
		hk := strconv.Itoa(i + 1)
		items = append(items, inlinePromptItem{
			ID:     "model:" + opt.ModelID,
			Hotkey: hk,
		})
		hotkeys[hk] = hk
	}
	items = append(items, inlinePromptItem{
		ID:       "swap_account",
		Hotkey:   "s",
		Disabled: !summary.BackupReady,
	})
	defIdx := 0
	if summary.BackupReady {
		defIdx = len(summary.Options)
	}
	return items, hotkeys, defIdx
}

func sameAccountChoiceFromPromptResult(res inlinePromptResult, summary sameAccountModelSummary) sameAccountModelChoice {
	switch res.Kind {
	case "cancel":
		return sameAccountModelChoice{Action: "stop"}
	case "timeout":
		return defaultSameAccountModelChoice(summary)
	case "hotkey":
		if ch, ok := parseSameAccountModelInput(res.Hotkey, summary); ok {
			return ch
		}
	case "item":
		if res.ItemID == "swap_account" {
			return sameAccountModelChoice{Action: "swap_account"}
		}
		if strings.HasPrefix(res.ItemID, "model:") {
			targetID := strings.TrimPrefix(res.ItemID, "model:")
			for _, opt := range summary.Options {
				if opt.ModelID == targetID {
					return sameAccountModelChoice{Action: "switch_model", ModelID: opt.ModelID, Family: opt.Family}
				}
			}
		}
	}
	return defaultSameAccountModelChoice(summary)
}

func (a *Application) promptSameAccountModelWithTimeout(
	ctx context.Context,
	s *runNowSession,
	summary sameAccountModelSummary,
	timeout time.Duration,
) (sameAccountModelChoice, error) {
	if timeout <= 0 {
		timeoutSec := 60
		if s != nil && s.settings.AutoSwap.ModelPromptTimeoutSeconds > 0 {
			timeoutSec = s.settings.AutoSwap.ModelPromptTimeoutSeconds
		}
		timeout = time.Duration(timeoutSec) * time.Second
	}
	if a.sameAccountModelPrompter != nil {
		return a.sameAccountModelPrompter(ctx, summary, timeout)
	}
	if s != nil && s.waitStdinParked != nil {
		s.waitStdinParked()
	}

	lang := "en"
	if s != nil {
		lang = normalizeTUILanguage(s.settings.UI.Language)
	}
	reduced := isAutoSwapReducedMotion()
	if s != nil && s.ui != nil {
		reduced = s.ui.reducedMotion
	}
	if !reduced && readerIsTerminalFile(a.In) && writerTerminal(a.Err) {
		items, hotkeys, defIdx := buildSameAccountPromptItems(summary)
		p := makePalette(a.color)
		ascii := tuiUseASCII(os.Getenv)
		res, err := runInlinePrompt(ctx, inlinePromptConfig{
			In:           a.In,
			Out:          a.Err,
			Interactive:  true,
			Items:        items,
			DefaultIndex: defIdx,
			Timeout:      timeout,
			Hotkeys:      hotkeys,
			RenderFn: func(selected int, rem time.Duration, width int) []string {
				return renderSameAccountModelCard(summary, rem, selected, p, width, lang, ascii)
			},
		})
		if err == nil {
			choice := sameAccountChoiceFromPromptResult(res, summary)
			if res.Kind == "timeout" {
				if choice.Action == "switch_model" {
					a.emitRuntimeNotice(s, runToneInfo, fmt.Sprintf("No answer and no backup ready; switching %s to %s", summary.AccountEmail, choice.ModelID), "")
				} else {
					a.emitRuntimeNotice(s, runToneInfo, "Prompt timed out; swapping to backup account", "")
				}
			}
			return choice, nil
		}
		if !errors.Is(err, errInlinePromptNotTTY) {
			return sameAccountModelChoice{}, err
		}
	}

	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return defaultSameAccountModelChoice(summary), nil
		}
		_, _ = fmt.Fprint(a.Err, renderSameAccountModelPrompt(summary, rem, a.color))
		// A non-nil wake check keeps the timeout path active even when stdin is
		// not a terminal file (pipes would otherwise block until EOF).
		line, timedOut, _, err := readPromptLineWithWake(ctx, a.In, rem, func() bool { return false })
		if err != nil {
			if ctx.Err() != nil {
				return sameAccountModelChoice{}, ctx.Err()
			}
			// agy is already drained; a broken stdin must not end the
			// session, so treat it like an unattended timeout.
			timedOut = true
		}
		if timedOut {
			choice := defaultSameAccountModelChoice(summary)
			if choice.Action == "switch_model" {
				a.emitRuntimeNotice(s, runToneInfo, fmt.Sprintf("no answer and no backup ready; switching %s to %s.", summary.AccountEmail, choice.ModelID), "")
			} else {
				a.emitRuntimeNotice(s, runToneInfo, "prompt timed out; swapping to backup account.", "")
			}
			return choice, nil
		}
		if choice, ok := parseSameAccountModelInput(line, summary); ok {
			return choice, nil
		}
		_, _ = fmt.Fprintf(a.Err, "agy-swap: unrecognized choice; enter 1-%d, s, r, or q.\n", len(summary.Options))
	}
}

func (a *Application) resolveSameAccountModelSwitchInteractive(
	ctx context.Context,
	s *runNowSession,
	sessionEmail string,
	need autoSwapNeed,
) (choice sameAccountModelChoice, resolved, cancelled bool) {
	if a == nil || s == nil || !sameAccountPolicyAllowsCrossPool(s.settings.AutoSwap, s.interactiveTTY, need.LockedFamily) {
		return sameAccountModelChoice{}, false, false
	}
	summary, ok := a.prepareSameAccountCrossPoolSummaryWithProfile(ctx, nil, s.settings, sessionEmail, s.opts.Profile, need, nil, autoSwapNow())
	if !ok || len(summary.Options) == 0 {
		return sameAccountModelChoice{}, false, false
	}
	if strings.EqualFold(s.settings.AutoSwap.SameAccountModelPolicy, "auto") {
		top := summary.Options[0]
		return sameAccountModelChoice{
			Action:  "switch_model",
			ModelID: top.ModelID,
			Family:  top.Family,
		}, true, false
	}
	timeout := time.Duration(s.settings.AutoSwap.ModelPromptTimeoutSeconds) * time.Second
	for {
		s.ui.ClearWait()
		ch, err := a.promptSameAccountModelWithTimeout(ctx, s, summary, timeout)
		if err != nil {
			return sameAccountModelChoice{Action: "stop"}, false, true
		}
		switch ch.Action {
		case "switch_model":
			return ch, true, false
		case "swap_account":
			return withSameAccountFallback(ch, summary), false, false
		case "stop":
			return ch, true, false
		case "refresh":
			a.refreshSameAccountModelCatalog(ctx, nil, sessionEmail, true)
			nextSummary, stillOK := a.prepareSameAccountCrossPoolSummaryWithProfile(ctx, nil, s.settings, sessionEmail, s.opts.Profile, need, nil, autoSwapNow())
			if !stillOK || len(nextSummary.Options) == 0 {
				a.emitRuntimeNotice(s, runToneInfo, "No alternate model pool remaining on this account; checking backup accounts.", "")
				return sameAccountModelChoice{Action: "swap_account"}, false, false
			}
			summary = nextSummary
		default:
			return sameAccountModelChoice{Action: "swap_account"}, false, false
		}
	}
}

// withSameAccountFallback records the top same-account model on a defaulted
// (unattended) swap, so recovery can stay on this account if the swap then
// finds no backup after agy was already drained.
func withSameAccountFallback(ch sameAccountModelChoice, summary sameAccountModelSummary) sameAccountModelChoice {
	if ch.Defaulted && len(summary.Options) > 0 {
		ch.FallbackModelID = summary.Options[0].ModelID
		ch.FallbackFamily = summary.Options[0].Family
	}
	return ch
}
