package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func renderSameAccountModelPrompt(summary sameAccountModelSummary, timeout time.Duration, color bool) string {
	p := makePalette(color)
	rail := operatorRailGlyph(color)
	var b strings.Builder
	fmt.Fprintf(&b, "\n%s%s%s %sagy-swap%s %s· same-account model switch%s\n",
		p.Yellow, rail, p.Reset, p.Bold+p.White, p.Reset, p.Gray, p.Reset)
	pctInfo := ""
	if summary.FailingKnown {
		pctInfo = fmt.Sprintf(" (%.0f%% left)", summary.FailingPct)
	}
	fmt.Fprintf(&b, "%s%s%s %s%s%s on %s%s%s%s; other model pools on this account still have quota:\n",
		p.Yellow, rail, p.Reset,
		p.Bold+p.White, titleWord(summary.FailingFamily), p.Reset,
		p.White, summary.AccountEmail, p.Reset,
		pctInfo,
	)
	for i, opt := range summary.Options {
		pctStr := ""
		if opt.Known {
			pctStr = fmt.Sprintf("%.0f%% left", opt.RemainingPct)
		}
		meta := strings.TrimSpace(strings.Join([]string{titleWord(opt.Family), pctStr}, " · "))
		fmt.Fprintf(&b, "%s%s%s   [%d] %s (%s)\n",
			p.Blue, rail, p.Reset, i+1, opt.ModelID, meta)
	}
	swapLabel := "[s] Swap to backup account (default)"
	defaultKey := "s"
	switch {
	case !summary.BackupReady:
		// Nothing to swap to right now, so the default keeps the session on
		// the top same-account model instead of stopping agy.
		swapLabel = "[s] Swap to backup account (none ready)"
		defaultKey = "1"
	case summary.BackupHint != "":
		swapLabel = fmt.Sprintf("[s] Swap to %s (default)", summary.BackupHint)
	}
	optsLine := []string{
		fmt.Sprintf("[1-%d] Switch model on %s", len(summary.Options), summary.AccountEmail),
		swapLabel,
		"[r] Refresh",
		"[q] Stop & keep handoff",
	}
	if len(summary.Options) == 1 {
		optsLine[0] = fmt.Sprintf("[1] Use %s on %s", summary.Options[0].ModelID, summary.AccountEmail)
	}
	fmt.Fprintf(&b, "%s%s%s %s\n", p.Blue, rail, p.Reset, strings.Join(optsLine, " · "))
	fmt.Fprintf(&b, "%s%s%s Choice [%s, auto in %ds]: ", p.Blue, rail, p.Reset, defaultKey, maxInt(1, int(timeout.Seconds())))
	return b.String()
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
				_, _ = fmt.Fprintf(a.Err, "\nagy-swap: no answer and no backup ready; switching %s to %s.\n", summary.AccountEmail, choice.ModelID)
			} else {
				_, _ = fmt.Fprintln(a.Err, "\nagy-swap: prompt timed out; swapping to backup account.")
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
	summary, ok := a.prepareSameAccountCrossPoolSummary(ctx, nil, s.settings, sessionEmail, need, nil, autoSwapNow())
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
			nextSummary, stillOK := a.prepareSameAccountCrossPoolSummary(ctx, nil, s.settings, sessionEmail, need, nil, autoSwapNow())
			if !stillOK || len(nextSummary.Options) == 0 {
				_, _ = fmt.Fprintln(a.Err, "agy-swap: no alternate model pool remaining on this account; checking backup accounts.")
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
